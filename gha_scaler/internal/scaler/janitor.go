// Copyright Contributors to the OpenCue Project
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//   http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package scaler

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
)

// RunJanitor runs Janitor every interval until ctx is canceled.
func (s *ProfileScaler) RunJanitor(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Janitor(ctx)
		}
	}
}

// Janitor runs one cleanup pass over the profile's runner jobs and
// registrations. Failures are logged and reported to the Observer, and the
// next pass retries. In order, it:
//
//   - kills dead jobs and removes their registrations;
//   - kills running jobs older than StartupTimeout whose runner was never
//     seen online and is not online now;
//   - while in-flight runners exceed the desired count of the last Scale
//     call, removes and kills runners online and idle longer than
//     IdleTimeout, longest idle first;
//   - removes registrations older than OrphanGrace with neither a job nor a
//     recent launch.
//
// Registrations are removed before their jobs are killed, and a busy runner
// is never killed. The idle rule waits for the first Scale call.
func (s *ProfileScaler) Janitor(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()

	jobs, ok := s.listJobs(ctx)
	if !ok {
		return
	}
	runners, ok := s.listRunners(ctx)
	if !ok {
		return
	}
	byName := make(map[string]github.Runner, len(runners))
	for _, r := range runners {
		byName[r.Name] = r
	}
	listed := make(map[string]bool, len(jobs))
	for _, j := range jobs {
		listed[j.RunnerName] = true
		if r, ok := byName[j.RunnerName]; ok && (r.Online || r.Busy) {
			s.markOnline(r.Name, r.CreatedAt)
		}
	}
	maps.DeleteFunc(s.seenOnline, func(name string, _ bool) bool { return !listed[name] })
	maps.DeleteFunc(s.idleSince, func(name string, _ time.Time) bool { return !listed[name] })

	now := s.now()
	inflight := s.countInflight(jobs).Total()
	var idle []cue.RunnerJob
	for _, j := range jobs {
		r, registered := byName[j.RunnerName]
		remove := s.removeByID(r, registered)
		switch {
		case j.State == cue.FrameDead:
			s.retire(ctx, j, ReasonDead, remove)
		case j.State != cue.FrameRunning:
		case registered && r.Busy:
			delete(s.idleSince, j.RunnerName)
		case registered && r.Online:
			if _, ok := s.idleSince[j.RunnerName]; !ok {
				s.idleSince[j.RunnerName] = now
			}
			if now.Sub(s.idleSince[j.RunnerName]) > s.profile.IdleTimeout {
				idle = append(idle, j)
			}
		default:
			delete(s.idleSince, j.RunnerName)
			if !s.seenOnline[j.RunnerName] && now.Sub(j.StartedAt) > s.profile.StartupTimeout &&
				s.retire(ctx, j, ReasonStartup, remove) {
				inflight--
			}
		}
	}

	slices.SortFunc(idle, func(a, b cue.RunnerJob) int {
		return cmp.Or(s.idleSince[a.RunnerName].Compare(s.idleSince[b.RunnerName]), cmp.Compare(a.RunnerName, b.RunnerName))
	})
	for _, j := range idle {
		if !s.haveDesired || inflight <= s.desired {
			break
		}
		if s.retire(ctx, j, ReasonIdle, s.removeByID(byName[j.RunnerName], true)) {
			inflight--
		}
	}

	for _, r := range runners {
		_, launching := s.launched[r.Name]
		if listed[r.Name] || launching || r.Busy || now.Sub(r.CreatedAt) <= OrphanGrace {
			continue
		}
		s.removeOrphan(ctx, r)
	}
}

func (s *ProfileScaler) listRunners(ctx context.Context) ([]github.Runner, bool) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	runners, err := s.gh.ListRunners(ctx, s.scaleSet)
	if err != nil {
		s.apiError(TargetGitHub, "list_runners", err)
		return nil, false
	}
	return runners, true
}

// removeByID returns the retire removal for runner r, or nil if r is not
// registered.
func (s *ProfileScaler) removeByID(r github.Runner, registered bool) func(context.Context) error {
	if !registered {
		return nil
	}
	return func(ctx context.Context) error { return s.gh.RemoveRunner(ctx, r.ID) }
}

func (s *ProfileScaler) removeOrphan(ctx context.Context, r github.Runner) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	err := s.gh.RemoveRunner(ctx, r.ID)
	switch {
	case errors.Is(err, github.ErrBusy):
		s.logger.Info("orphan runner is busy, not removing it", "runner", r.Name)
	case err != nil:
		s.apiError(TargetGitHub, "remove_runner", err)
	default:
		s.obs.RunnerKilled(s.profile.Name, ReasonOrphan)
		s.logger.Info("removed orphan runner registration", "runner", r.Name)
	}
}
