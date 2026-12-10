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
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/jobspec"
)

func TestScaleUp(t *testing.T) {
	names := make([]string, 5)
	for i := range names {
		names[i] = runnerName(epoch.Add(time.Duration(i) * time.Second))
	}
	tests := []struct {
		name       string
		maxRunners int
		perTick    int
		jobs       []cue.RunnerJob
		assigned   int
		want       int
	}{
		{name: "from zero", maxRunners: 10, perTick: 10, assigned: 3, want: 3},
		{name: "clamped to max runners", maxRunners: 4, perTick: 10, assigned: 50, want: 4},
		{name: "capped per tick", maxRunners: 10, perTick: 2, assigned: 10, want: 2},
		{
			name: "counts waiting and running", maxRunners: 10, perTick: 10, assigned: 5, want: 2,
			jobs: []cue.RunnerJob{job(names[0], cue.FrameWaiting), job(names[1], cue.FrameWaiting), running(names[2], epoch)},
		},
		{
			name: "ignores dead and other", maxRunners: 10, perTick: 10, assigned: 2, want: 2,
			jobs: []cue.RunnerJob{job(names[3], cue.FrameDead), job(names[4], cue.FrameOther)},
		},
		{
			name: "at desired", maxRunners: 10, perTick: 10, assigned: 1, want: 0,
			jobs: []cue.RunnerJob{running(names[2], epoch)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := profile
			p.MaxRunners, p.MaxSubmitPerTick = tt.maxRunners, tt.perTick
			h := newHarness(t, p)
			h.cue.setJobs(tt.jobs...)
			h.scale(t, tt.assigned)

			if got := len(h.cue.launched); got != tt.want {
				t.Errorf("launched %d runners, want %d", got, tt.want)
			}
			if got := h.obs.submitted[SubmitOK]; got != tt.want {
				t.Errorf("submitted ok = %d, want %d", got, tt.want)
			}
			if want := min(tt.assigned, tt.maxRunners); h.obs.desired != want {
				t.Errorf("desired = %d, want %d", h.obs.desired, want)
			}
			for _, name := range h.cue.launched {
				if !strings.HasPrefix(name, p.Name+"-") {
					t.Errorf("runner %q is not named after profile %q", name, p.Name)
				}
			}
		})
	}
}

func TestScaleCountsLaunchedUntilListed(t *testing.T) {
	h := newHarness(t, profile)
	h.scale(t, 2)
	if len(h.cue.launched) != 2 {
		t.Fatalf("launched %d runners, want 2", len(h.cue.launched))
	}
	first, second := h.cue.launched[0], h.cue.launched[1]

	// Not listed yet: both still in flight.
	h.scale(t, 2)
	if len(h.cue.launched) != 2 {
		t.Fatalf("relaunched before jobs were listed: %v", h.cue.launched)
	}
	if want := (Inflight{Launching: 2}); h.obs.inflight != want {
		t.Errorf("inflight = %+v, want %+v", h.obs.inflight, want)
	}

	// The first shows up in Cuebot; the second is still launching.
	h.cue.setJobs(job(first, cue.FrameWaiting))
	h.clock.Advance(LaunchTTL / 2)
	h.scale(t, 2)
	if want := (Inflight{Waiting: 1, Launching: 1}); h.obs.inflight != want {
		t.Errorf("inflight = %+v, want %+v", h.obs.inflight, want)
	}
	if len(h.cue.launched) != 2 {
		t.Fatalf("relaunched while second was launching: %v", h.cue.launched)
	}

	// The second never shows up: it stops counting after LaunchTTL.
	h.clock.Advance(LaunchTTL)
	h.scale(t, 2)
	if len(h.cue.launched) != 3 {
		t.Fatalf("launched %d runners after LaunchTTL, want 3", len(h.cue.launched))
	}
	if slices.Contains(h.cue.launched[2:], second) {
		t.Errorf("reused runner name %s", second)
	}
}

func TestScaleSubmitFailures(t *testing.T) {
	tests := []struct {
		name       string
		setup      func(h *harness)
		result     SubmitResult
		apiError   string
		wantRemove bool
	}{
		{
			name:     "jit",
			setup:    func(h *harness) { h.gh.jitErr = errors.New("github down") },
			result:   SubmitJITError,
			apiError: "github/generate_jit",
		},
		{
			name: "render",
			setup: func(h *harness) {
				h.gh.jitConfig = strings.Repeat("a", jobspec.MaxJITConfigChunks*jobspec.MaxEnvValueLen+1)
			},
			result:     SubmitRenderError,
			wantRemove: true,
		},
		{
			name:       "launch",
			setup:      func(h *harness) { h.cue.launchErr = errors.New("cuebot down") },
			result:     SubmitLaunchError,
			apiError:   "cuebot/launch",
			wantRemove: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, profile)
			tt.setup(h)
			h.scale(t, 3)

			calls := h.log.get()
			jits := 0
			for _, c := range calls {
				if strings.HasPrefix(c, "jit ") {
					jits++
				}
			}
			if jits != 1 {
				t.Errorf("generated %d JIT configs, want 1 (stop at first failure): %v", jits, calls)
			}
			if len(h.cue.launched) != 0 {
				t.Errorf("launched %v", h.cue.launched)
			}
			if h.obs.submitted[tt.result] != 1 || h.obs.submitted[SubmitOK] != 0 {
				t.Errorf("submitted = %v, want one %s", h.obs.submitted, tt.result)
			}
			if tt.apiError != "" && h.obs.apiErrors[tt.apiError] != 1 {
				t.Errorf("api errors = %v, want %s", h.obs.apiErrors, tt.apiError)
			}
			if got := slices.Contains(calls, "remove 1001"); got != tt.wantRemove {
				t.Errorf("removed registration = %v, want %v: %v", got, tt.wantRemove, calls)
			}
		})
	}
}

func TestScaleListFailureSubmitsNothing(t *testing.T) {
	h := newHarness(t, profile)
	h.cue.listErr = errors.New("cuebot down")
	h.scale(t, 3)
	if calls := h.log.get(); len(calls) != 0 {
		t.Errorf("calls = %v, want none", calls)
	}
	if h.obs.apiErrors["cuebot/list_jobs"] != 1 {
		t.Errorf("api errors = %v", h.obs.apiErrors)
	}
}

func TestScaleDown(t *testing.T) {
	w := make([]string, 3)
	for i := range w {
		w[i] = runnerName(epoch.Add(time.Duration(i) * time.Minute))
	}
	r := runnerName(epoch.Add(time.Hour))
	jobs := []cue.RunnerJob{job(w[1], cue.FrameWaiting), running(r, epoch), job(w[0], cue.FrameWaiting), job(w[2], cue.FrameWaiting)}

	tests := []struct {
		name     string
		assigned int
		busy     string
		want     []string
		killed   int
	}{
		{name: "newest waiting first", assigned: 2, want: []string{"remove " + w[2], "kill " + w[2], "remove " + w[1], "kill " + w[1]}, killed: 2},
		{name: "never running", assigned: 0, want: []string{"remove " + w[2], "kill " + w[2], "remove " + w[1], "kill " + w[1], "remove " + w[0], "kill " + w[0]}, killed: 3},
		{name: "busy runner kept", assigned: 3, busy: w[2], want: []string{"remove " + w[2]}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, profile)
			h.cue.setJobs(jobs...)
			if tt.busy != "" {
				h.gh.removeErr[tt.busy] = github.ErrBusy
			}
			h.scale(t, tt.assigned)
			if got := h.log.get(); !slices.Equal(got, tt.want) {
				t.Errorf("calls = %v, want %v", got, tt.want)
			}
			if h.obs.killed[ReasonSurplus] != tt.killed {
				t.Errorf("killed = %v, want %d surplus", h.obs.killed, tt.killed)
			}
		})
	}
}

func TestScaleTransientErrorsReturnNil(t *testing.T) {
	w := runnerName(epoch)
	h := newHarness(t, profile)
	h.cue.setJobs(job(w, cue.FrameWaiting))
	h.cue.killErr = errors.New("cuebot down")
	h.scale(t, 0)
	if h.obs.apiErrors["cuebot/kill"] != 1 || h.obs.killed[ReasonSurplus] != 0 {
		t.Errorf("api errors = %v, killed = %v", h.obs.apiErrors, h.obs.killed)
	}

	h.gh.removeErr[w] = errors.New("github down")
	h.scale(t, 0)
	if h.obs.apiErrors["github/remove_runner"] != 1 {
		t.Errorf("api errors = %v", h.obs.apiErrors)
	}
	if got := h.log.get(); got[len(got)-1] != "remove "+w {
		t.Errorf("killed after failed removal: %v", got)
	}
}

func TestScaleRejectsMessageWithoutStatistics(t *testing.T) {
	h := newHarness(t, profile)
	if err := h.s.Scale(t.Context(), &scaleset.RunnerScaleSetMessage{MessageID: 1}, h.acq); err == nil {
		t.Error("Scale succeeded without statistics")
	}
}

func TestScaleObservesJobsStartedOnce(t *testing.T) {
	h := newHarness(t, profile)
	r := runnerName(epoch.Add(time.Second))
	h.clock.Advance(time.Minute)
	msg := &scaleset.RunnerScaleSetMessage{
		MessageID:  5,
		Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 0},
		JobStartedMessages: []*scaleset.JobStarted{{
			RunnerName: r,
			JobMessageBase: scaleset.JobMessageBase{
				QueueTime:        epoch,
				RunnerAssignTime: epoch.Add(30 * time.Second),
			},
		}},
	}
	for range 2 {
		if err := h.s.Scale(t.Context(), msg, h.acq); err != nil {
			t.Fatal(err)
		}
	}
	if want := []time.Duration{30 * time.Second}; !slices.Equal(h.obs.jobWaits, want) {
		t.Errorf("job waits = %v, want %v", h.obs.jobWaits, want)
	}
	if want := []time.Duration{59 * time.Second}; !slices.Equal(h.obs.online, want) {
		t.Errorf("online = %v, want %v", h.obs.online, want)
	}
}

func TestScaleAndJanitorSerialized(t *testing.T) {
	h := newHarness(t, profile)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if i%2 == 0 {
				msg := &scaleset.RunnerScaleSetMessage{Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: i % 5}}
				if err := h.s.Scale(t.Context(), msg, h.acq); err != nil {
					t.Error(err)
				}
			} else {
				h.s.Janitor(t.Context())
			}
		})
	}
	wg.Wait()
	if n := h.cue.overlapped.Load(); n != 0 {
		t.Errorf("%d overlapping Cuebot calls", n)
	}
}
