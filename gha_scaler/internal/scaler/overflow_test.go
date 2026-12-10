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
	"testing"
	"time"

	"github.com/actions/scaleset"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
)

const overflowAfter = 2 * time.Minute

func overflowProfile() config.Profile {
	p := profile
	p.Labels = []string{"self-hosted"}
	p.OverflowAfter = overflowAfter
	return p
}

// offer is a JobAvailable for request id, queued at queued.
func offer(id int64, queued time.Time, labels ...string) *scaleset.JobAvailable {
	return &scaleset.JobAvailable{JobMessageBase: scaleset.JobMessageBase{
		RunnerRequestID: id, QueueTime: queued, RequestLabels: labels,
	}}
}

type msgOpt func(*scaleset.RunnerScaleSetMessage)

func offers(o ...*scaleset.JobAvailable) msgOpt {
	return func(m *scaleset.RunnerScaleSetMessage) { m.JobAvailableMessages = o }
}

func started(id int64, runner string) msgOpt {
	return func(m *scaleset.RunnerScaleSetMessage) {
		m.JobStartedMessages = append(m.JobStartedMessages, &scaleset.JobStarted{
			RunnerName: runner, JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: id},
		})
	}
}

func completed(id int64) msgOpt {
	return func(m *scaleset.RunnerScaleSetMessage) {
		m.JobCompletedMessages = append(m.JobCompletedMessages, &scaleset.JobCompleted{
			JobMessageBase: scaleset.JobMessageBase{RunnerRequestID: id},
		})
	}
}

// message calls Scale with a new message carrying stats and opts.
func (h *harness) message(t *testing.T, id int, stats scaleset.RunnerScaleSetStatistic, opts ...msgOpt) error {
	t.Helper()
	m := &scaleset.RunnerScaleSetMessage{MessageID: id, Statistics: &stats}
	for _, o := range opts {
		o(m)
	}
	return h.s.Scale(t.Context(), m, h.acq)
}

func available(n int) scaleset.RunnerScaleSetStatistic {
	return scaleset.RunnerScaleSetStatistic{TotalAvailableJobs: n}
}

func TestImmediateProfileAcquiresOwnOffers(t *testing.T) {
	h := newHarness(t, profile)
	h.s.route = func(labels []string) (string, bool) {
		if slices.Contains(labels, "gpu") {
			return "other", true
		}
		if slices.Contains(labels, "unknown") {
			return "", false
		}
		return profile.Name, true
	}
	err := h.message(t, 1, available(3), offers(
		offer(1, epoch, profile.Name), offer(2, epoch, "gpu"), offer(3, epoch, "unknown"),
	))
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 3}; !slices.Equal(h.acq.acquired, want) {
		t.Errorf("acquired %v, want %v", h.acq.acquired, want)
	}
	if len(h.obs.acquired) != 2 {
		t.Errorf("acquire latency observed %d times, want 2", len(h.obs.acquired))
	}
}

func TestImmediateAcquireErrorFailsScale(t *testing.T) {
	h := newHarness(t, profile)
	h.acq.err = errors.New("boom")
	if err := h.message(t, 1, available(1), offers(offer(1, epoch))); err == nil {
		t.Fatal("Scale succeeded, want the acquire error so the message is redelivered")
	}
	if h.obs.apiErrors["github/acquire_jobs"] != 1 {
		t.Errorf("api errors = %v", h.obs.apiErrors)
	}
}

func TestOverflowHoldsOffersUntilAged(t *testing.T) {
	h := newHarness(t, overflowProfile())
	if err := h.message(t, 1, available(2), offers(offer(1, epoch), offer(2, epoch.Add(time.Minute)))); err != nil {
		t.Fatal(err)
	}
	if len(h.acq.acquired) != 0 || len(h.cue.launched) != 0 {
		t.Fatalf("acquired %v, launched %v; want nothing before overflowAfter", h.acq.acquired, h.cue.launched)
	}
	if h.obs.held != 2 || h.obs.desired != 0 {
		t.Errorf("held = %d, desired = %d; want 2, 0", h.obs.held, h.obs.desired)
	}

	// The first offer ages; no runner is online, so nothing is acquired.
	h.clock.Advance(overflowAfter)
	h.s.Overflow(t.Context())
	if h.obs.desired != 1 || len(h.cue.launched) != 1 {
		t.Errorf("desired = %d, launched %d; want 1, 1", h.obs.desired, len(h.cue.launched))
	}
	if len(h.acq.acquired) != 0 {
		t.Errorf("acquired %v without an idle runner", h.acq.acquired)
	}

	h.clock.Advance(time.Minute)
	h.s.Overflow(t.Context())
	if h.obs.desired != 2 || len(h.cue.launched) != 2 {
		t.Errorf("desired = %d, launched %d; want 2, 2", h.obs.desired, len(h.cue.launched))
	}
}

func TestOverflowCapsAgedOffersAtAvailableJobs(t *testing.T) {
	h := newHarness(t, overflowProfile())
	if err := h.message(t, 1, available(3), offers(offer(1, epoch), offer(2, epoch), offer(3, epoch))); err != nil {
		t.Fatal(err)
	}
	// Two of the jobs went to other runners in the meantime.
	h.clock.Advance(overflowAfter)
	if err := h.message(t, 2, available(1)); err != nil {
		t.Fatal(err)
	}
	if h.obs.desired != 1 || len(h.cue.launched) != 1 {
		t.Errorf("desired = %d, launched %d; want 1, 1", h.obs.desired, len(h.cue.launched))
	}
}

func TestOverflowAcquiresForIdleRunners(t *testing.T) {
	h := newHarness(t, overflowProfile())
	err := h.message(t, 1, available(3), offers(
		offer(3, epoch.Add(2*time.Second)), offer(1, epoch), offer(2, epoch.Add(time.Second)),
	))
	if err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(overflowAfter + 2*time.Second)
	h.s.Overflow(t.Context())
	if len(h.cue.launched) != 3 {
		t.Fatalf("launched %d runners, want 3", len(h.cue.launched))
	}
	names := h.cue.launched
	h.cue.setJobs(running(names[0], h.clock.Now()), running(names[1], h.clock.Now()), job(names[2], cue.FrameWaiting))

	// Two runners come online; the oldest two offers go to them.
	h.gh.setRunners(
		github.Runner{ID: 1, Name: names[0], Online: true},
		github.Runner{ID: 2, Name: names[1], Online: true},
	)
	h.s.Overflow(t.Context())
	if want := []int64{1, 2}; !slices.Equal(h.acq.acquired, want) {
		t.Fatalf("acquired %v, want %v", h.acq.acquired, want)
	}
	if h.obs.held != 1 || len(h.obs.acquired) != 2 {
		t.Errorf("held = %d, acquire latencies = %v; want 1 held, 2 latencies", h.obs.held, h.obs.acquired)
	}
	// Desired still counts the acquired jobs until the next message's
	// statistics do, even across an empty poll repeating the old ones.
	if h.obs.desired != 3 {
		t.Errorf("desired = %d, want 3", h.obs.desired)
	}
	if err := h.message(t, github.EmptyPollMessageID, available(3)); err != nil {
		t.Fatal(err)
	}
	if h.obs.desired != 3 {
		t.Errorf("desired after an empty poll = %d, want 3", h.obs.desired)
	}

	// The runners have not started their jobs yet: they are promised, so the
	// third offer is not acquired for them.
	h.s.Overflow(t.Context())
	if len(h.acq.acquired) != 2 {
		t.Fatalf("acquired %v for runners already promised a job", h.acq.acquired)
	}

	// One runner starts its job; the other is still promised job 2.
	h.gh.setRunners(
		github.Runner{ID: 1, Name: names[0], Online: true, Busy: true},
		github.Runner{ID: 2, Name: names[1], Online: true},
	)
	err = h.message(t, 2, scaleset.RunnerScaleSetStatistic{TotalAvailableJobs: 1, TotalAssignedJobs: 2}, started(1, names[0]))
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{1, 2}; !slices.Equal(h.acq.acquired, want) {
		t.Fatalf("acquired %v, want %v: runner 2 is still promised job 2", h.acq.acquired, want)
	}
	err = h.message(t, 3, scaleset.RunnerScaleSetStatistic{TotalAvailableJobs: 1, TotalAssignedJobs: 2}, started(2, names[1]))
	if err != nil {
		t.Fatal(err)
	}
	h.gh.setRunners(
		github.Runner{ID: 1, Name: names[0], Online: true, Busy: true},
		github.Runner{ID: 2, Name: names[1], Online: true, Busy: true},
		github.Runner{ID: 3, Name: names[2], Online: true},
	)
	h.s.Overflow(t.Context())
	if want := []int64{1, 2, 3}; !slices.Equal(h.acq.acquired, want) {
		t.Errorf("acquired %v, want %v", h.acq.acquired, want)
	}
}

func TestOverflowDropsOffersTakenElsewhere(t *testing.T) {
	h := newHarness(t, overflowProfile())
	if err := h.message(t, 1, available(2), offers(offer(1, epoch), offer(2, epoch.Add(time.Second)))); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(overflowAfter + time.Second)
	h.s.Overflow(t.Context())
	names := h.cue.launched
	h.cue.setJobs(running(names[0], h.clock.Now()), running(names[1], h.clock.Now()))
	h.gh.setRunners(
		github.Runner{ID: 1, Name: names[0], Online: true},
		github.Runner{ID: 2, Name: names[1], Online: true},
	)

	h.acq.taken[1] = true
	h.s.Overflow(t.Context())
	if h.obs.lost != 1 || h.obs.held != 0 {
		t.Errorf("lost = %d, held = %d; want 1, 0", h.obs.lost, h.obs.held)
	}
	// Only the acquired job is wanted now; the janitor retires the idle runner.
	if h.obs.desired != 1 {
		t.Errorf("desired = %d, want 1", h.obs.desired)
	}
}

func TestOverflowIgnoresOffersOfOtherProfiles(t *testing.T) {
	h := newHarness(t, overflowProfile())
	h.s.route = func(labels []string) (string, bool) {
		if slices.Contains(labels, "gpu") {
			return "overflow-gpu", true
		}
		return profile.Name, true
	}
	err := h.message(t, 1, available(2), offers(offer(1, epoch, "self-hosted"), offer(2, epoch, "self-hosted", "gpu")))
	if err != nil {
		t.Fatal(err)
	}
	if h.obs.held != 1 {
		t.Errorf("held = %d, want 1", h.obs.held)
	}
	if _, ok := h.s.offers[1]; !ok {
		t.Errorf("held offers %v, want request 1", h.s.offers)
	}
}

func TestOverflowForgetsFinishedOffers(t *testing.T) {
	h := newHarness(t, overflowProfile())
	if err := h.message(t, 1, available(2), offers(offer(1, epoch), offer(2, epoch))); err != nil {
		t.Fatal(err)
	}
	// A redelivered offer is not held twice.
	if err := h.message(t, 1, available(2), offers(offer(1, epoch))); err != nil {
		t.Fatal(err)
	}
	if h.obs.held != 2 {
		t.Errorf("held = %d, want 2", h.obs.held)
	}
	if err := h.message(t, 2, available(1), completed(2)); err != nil {
		t.Fatal(err)
	}
	if h.obs.held != 1 {
		t.Errorf("held = %d after completion, want 1", h.obs.held)
	}
}

func TestOverflowExpiresOldOffers(t *testing.T) {
	h := newHarness(t, overflowProfile())
	if err := h.message(t, 1, available(1), offers(offer(1, epoch))); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(MaxOfferAge + time.Second)
	h.s.Overflow(t.Context())
	if h.obs.held != 0 || h.obs.desired != 0 {
		t.Errorf("held = %d, desired = %d; want 0, 0", h.obs.held, h.obs.desired)
	}
}

func TestOverflowNoopWithoutOffers(t *testing.T) {
	h := newHarness(t, overflowProfile())
	h.s.Overflow(t.Context()) // before the first message
	if err := h.message(t, 1, available(0)); err != nil {
		t.Fatal(err)
	}
	before := len(h.log.get())
	h.s.Overflow(t.Context())
	if got := h.log.get()[before:]; len(got) != 0 {
		t.Errorf("Overflow without offers made calls: %v", got)
	}
}
