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
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
)

// step is one janitor tick: advance the clock, optionally replace the
// registered runners, run the janitor and check the calls it made.
type step struct {
	advance time.Duration
	runners []github.Runner
	want    []string
}

type janitorTest struct {
	name string
	// assigned, if not negative, is passed to Scale before the first step.
	assigned int
	jobs     []cue.RunnerJob
	busy     []int64
	steps    []step
	killed   map[KillReason]int
}

func runJanitorTests(t *testing.T, tests []janitorTest) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, profile)
			h.cue.setJobs(tt.jobs...)
			for _, id := range tt.busy {
				h.gh.removeErr[id] = github.ErrBusy
			}
			if tt.assigned >= 0 {
				h.scale(t, tt.assigned)
			}
			for i, st := range tt.steps {
				h.clock.Advance(st.advance)
				if st.runners != nil {
					h.gh.setRunners(st.runners...)
				}
				before := len(h.log.get())
				h.s.Janitor(t.Context())
				if got := h.log.get()[before:]; !slices.Equal(got, st.want) {
					t.Errorf("step %d: calls = %v, want %v", i, got, st.want)
				}
			}
			for _, r := range []KillReason{ReasonSurplus, ReasonIdle, ReasonStartup, ReasonDead, ReasonOrphan} {
				if h.obs.killed[r] != tt.killed[r] {
					t.Errorf("killed = %v, want %v", h.obs.killed, tt.killed)
					break
				}
			}
		})
	}
}

func rn(id int64, name string, online, busy bool) github.Runner {
	return github.Runner{ID: id, Name: name, Online: online, Busy: busy, CreatedAt: epoch.Add(-time.Hour)}
}

func TestJanitorDead(t *testing.T) {
	d := runnerName(epoch.Add(-time.Hour))
	runJanitorTests(t, []janitorTest{
		{
			name: "registered", assigned: -1,
			jobs:   []cue.RunnerJob{job(d, cue.FrameDead)},
			steps:  []step{{runners: []github.Runner{rn(1, d, false, false)}, want: []string{"remove 1", "kill " + d}}},
			killed: map[KillReason]int{ReasonDead: 1},
		},
		{
			name: "unregistered", assigned: -1,
			jobs:   []cue.RunnerJob{job(d, cue.FrameDead)},
			steps:  []step{{want: []string{"kill " + d}}},
			killed: map[KillReason]int{ReasonDead: 1},
		},
	})
}

func TestJanitorStartup(t *testing.T) {
	r := runnerName(epoch.Add(-time.Hour))
	late := running(r, epoch.Add(-profile.StartupTimeout-time.Second))
	early := running(r, epoch.Add(-profile.StartupTimeout/2))
	runJanitorTests(t, []janitorTest{
		{
			name: "offline", assigned: -1,
			jobs:   []cue.RunnerJob{late},
			steps:  []step{{runners: []github.Runner{rn(1, r, false, false)}, want: []string{"remove 1", "kill " + r}}},
			killed: map[KillReason]int{ReasonStartup: 1},
		},
		{
			name: "missing", assigned: -1,
			jobs:   []cue.RunnerJob{late},
			steps:  []step{{want: []string{"kill " + r}}},
			killed: map[KillReason]int{ReasonStartup: 1},
		},
		{
			name: "within startup timeout", assigned: -1,
			jobs:  []cue.RunnerJob{early},
			steps: []step{{runners: []github.Runner{rn(1, r, false, false)}}},
		},
		{
			name: "offline but busy", assigned: -1,
			jobs:  []cue.RunnerJob{late},
			steps: []step{{runners: []github.Runner{rn(1, r, false, true)}}},
		},
		{
			name: "was online", assigned: -1,
			jobs: []cue.RunnerJob{early},
			steps: []step{
				{runners: []github.Runner{rn(1, r, true, true)}},
				{advance: profile.StartupTimeout, runners: []github.Runner{}},
			},
		},
	})
}

func TestJanitorIdle(t *testing.T) {
	r1 := runnerName(epoch.Add(-2 * time.Hour))
	r2 := runnerName(epoch.Add(-time.Hour))
	idle := []github.Runner{rn(1, r1, true, false)}
	busy := []github.Runner{rn(1, r1, true, true)}
	timeout := profile.IdleTimeout + time.Second
	jobs := []cue.RunnerJob{running(r1, epoch)}
	runJanitorTests(t, []janitorTest{
		{
			name: "over desired", assigned: 0, jobs: jobs,
			steps: []step{
				{runners: idle},
				{advance: timeout, want: []string{"remove 1", "kill " + r1}},
			},
			killed: map[KillReason]int{ReasonIdle: 1},
		},
		{
			name: "at desired", assigned: 1, jobs: jobs,
			steps: []step{{runners: idle}, {advance: timeout}},
		},
		{
			name: "before first scale", assigned: -1, jobs: jobs,
			steps: []step{{runners: idle}, {advance: timeout}},
		},
		{
			name: "busy on removal", assigned: 0, jobs: jobs, busy: []int64{1},
			steps: []step{
				{runners: idle},
				{advance: timeout, want: []string{"remove 1"}},
				// The idle timer restarts after the busy removal.
				{advance: time.Minute},
				{advance: timeout, want: []string{"remove 1"}},
			},
		},
		{
			name: "timer resets when busy", assigned: 0, jobs: jobs,
			steps: []step{
				{runners: idle},
				{advance: profile.IdleTimeout - time.Minute, runners: busy},
				{advance: 2 * time.Minute, runners: idle},
				{advance: profile.IdleTimeout - time.Minute},
				{advance: 2 * time.Minute, want: []string{"remove 1", "kill " + r1}},
			},
			killed: map[KillReason]int{ReasonIdle: 1},
		},
		{
			name: "surplus only, longest idle first", assigned: 1,
			jobs: []cue.RunnerJob{running(r1, epoch), running(r2, epoch)},
			steps: []step{
				{runners: []github.Runner{rn(1, r1, true, true), rn(2, r2, true, false)}},
				{advance: time.Minute, runners: []github.Runner{rn(1, r1, true, false), rn(2, r2, true, false)}},
				{advance: timeout, want: []string{"remove 2", "kill " + r2}},
			},
			killed: map[KillReason]int{ReasonIdle: 1},
		},
	})
}

func TestJanitorOrphans(t *testing.T) {
	old := func(id int64, busy bool) github.Runner {
		r := rn(id, runnerName(epoch.Add(-time.Hour)), false, busy)
		r.CreatedAt = epoch.Add(-OrphanGrace - time.Second)
		return r
	}
	young := rn(2, runnerName(epoch), false, false)
	young.CreatedAt = epoch.Add(-OrphanGrace / 2)
	withJob := old(3, false)
	orphan, busyOrphan := old(1, false), old(4, true)

	h := newHarness(t, profile)
	h.cue.setJobs(job(withJob.Name, cue.FrameWaiting))
	// A launched runner not yet listed by Cuebot is not an orphan, even if old.
	h.scale(t, 2)
	launching := old(5, false)
	launching.Name = h.cue.launched[0]
	h.gh.setRunners(orphan, young, withJob, busyOrphan, launching)

	before := len(h.log.get())
	h.s.Janitor(t.Context())
	if got, want := h.log.get()[before:], []string{"remove 1"}; !slices.Equal(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if h.obs.killed[ReasonOrphan] != 1 {
		t.Errorf("killed = %v", h.obs.killed)
	}
}

func TestJanitorListFailures(t *testing.T) {
	r := runnerName(epoch.Add(-time.Hour))
	for _, target := range []string{"cuebot/list_jobs", "github/list_runners"} {
		t.Run(target, func(t *testing.T) {
			h := newHarness(t, profile)
			h.cue.setJobs(job(r, cue.FrameDead))
			if target == "cuebot/list_jobs" {
				h.cue.listErr = errors.New("down")
			} else {
				h.gh.listErr = errors.New("down")
			}
			h.s.Janitor(t.Context())
			if calls := h.log.get(); len(calls) != 0 {
				t.Errorf("calls = %v, want none", calls)
			}
			if h.obs.apiErrors[target] != 1 {
				t.Errorf("api errors = %v, want %s", h.obs.apiErrors, target)
			}
		})
	}
}

func TestJanitorObservesRunnerOnline(t *testing.T) {
	h := newHarness(t, profile)
	fresh := runnerName(epoch.Add(time.Second))
	stale := runnerName(epoch.Add(-time.Minute))
	h.cue.setJobs(running(fresh, epoch), running(stale, epoch))
	r1, r2 := rn(1, fresh, true, false), rn(2, stale, true, true)
	r1.CreatedAt, r2.CreatedAt = epoch.Add(time.Second), epoch.Add(-time.Minute)
	h.gh.setRunners(r1, r2)

	h.clock.Advance(time.Minute)
	h.s.Janitor(t.Context())
	h.s.Janitor(t.Context())
	if want := []time.Duration{59 * time.Second}; !slices.Equal(h.obs.online, want) {
		t.Errorf("online = %v, want %v", h.obs.online, want)
	}
}

func TestRunJanitor(t *testing.T) {
	h := newHarness(t, profile)
	h.cue.listErr = errors.New("down")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		h.s.RunJanitor(ctx, time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.obs.mu.Lock()
		n := h.obs.apiErrors["cuebot/list_jobs"]
		h.obs.mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("janitor ran %d times", n)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
}
