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
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/oklog/ulid/v2"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

var (
	epoch   = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ident   = config.Cuebot{Facility: "local", Show: "gha", User: "ci-runner", UID: 6100}
	profile = config.Profile{
		Name:       "linux-4c",
		Cores:      4,
		Memory:     16 << 30,
		MaxRunners: 10,
		RunnerSettings: config.RunnerSettings{
			Entrypoint:       "/entrypoint.sh",
			Timeout:          60 * time.Minute,
			TimeoutLLU:       20 * time.Minute,
			StartupTimeout:   10 * time.Minute,
			IdleTimeout:      5 * time.Minute,
			MaxSubmitPerTick: 10,
		},
	}
)

// runnerName returns a runner name created at t, so names sort by t.
func runnerName(t time.Time) string {
	id := ulid.MustNew(ulid.Timestamp(t), rand.Reader)
	return profile.Name + "-" + strings.ToLower(id.String())
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// callLog records calls across fakes in order.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, fmt.Sprintf(format, args...))
}

func (l *callLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

var jobNameRE = regexp.MustCompile(`<job name="([^"]+)"`)

type fakeCue struct {
	log *callLog
	mu  sync.Mutex

	jobs      []cue.RunnerJob
	launched  []string // runner names
	listErr   error
	launchErr error
	killErr   error

	// active detects overlapping calls.
	active, overlapped atomic.Int32
}

func (f *fakeCue) enter() func() {
	if f.active.Add(1) > 1 {
		f.overlapped.Add(1)
	}
	time.Sleep(time.Microsecond)
	return func() { f.active.Add(-1) }
}

func (f *fakeCue) Launch(_ context.Context, spec string) ([]string, error) {
	defer f.enter()()
	f.mu.Lock()
	defer f.mu.Unlock()
	m := jobNameRE.FindStringSubmatch(spec)
	if m == nil {
		return nil, fmt.Errorf("no job name in spec")
	}
	name, err := naming.ParseJobName(ident.Show, ident.User, m[1])
	if err != nil {
		return nil, err
	}
	f.log.add("launch %s", name)
	if f.launchErr != nil {
		return nil, f.launchErr
	}
	f.launched = append(f.launched, name)
	return []string{m[1]}, nil
}

func (f *fakeCue) ListRunnerJobs(context.Context, string) ([]cue.RunnerJob, error) {
	defer f.enter()()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]cue.RunnerJob(nil), f.jobs...), nil
}

func (f *fakeCue) Kill(_ context.Context, j cue.RunnerJob, _ string) error {
	defer f.enter()()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.add("kill %s", j.RunnerName)
	return f.killErr
}

// setJobs replaces the listed jobs.
func (f *fakeCue) setJobs(jobs ...cue.RunnerJob) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobs = jobs
}

type fakeGitHub struct {
	github.Client
	log *callLog
	mu  sync.Mutex

	runners   []github.Runner
	nextID    int64
	jitConfig string
	jitErr    error
	listErr   error
	// removeErr fails removals of the runner with that ID or name.
	removeErr map[any]error
}

func (f *fakeGitHub) GenerateJIT(_ context.Context, _ int, name string) (github.JIT, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.add("jit %s", name)
	if f.jitErr != nil {
		return github.JIT{}, f.jitErr
	}
	f.nextID++
	cfg := f.jitConfig
	if cfg == "" {
		cfg = "jit-config"
	}
	return github.JIT{RunnerID: 1000 + f.nextID, EncodedConfig: cfg}, nil
}

func (f *fakeGitHub) ListRunners(context.Context, github.ScaleSet) ([]github.Runner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]github.Runner(nil), f.runners...), nil
}

func (f *fakeGitHub) RemoveRunner(_ context.Context, id int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.add("remove %d", id)
	return f.removeErr[id]
}

func (f *fakeGitHub) RemoveRunnerByName(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log.add("remove %s", name)
	return f.removeErr[name]
}

func (f *fakeGitHub) setRunners(rs ...github.Runner) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runners = rs
}

type fakeObserver struct {
	mu        sync.Mutex
	desired   int
	inflight  Inflight
	submitted map[SubmitResult]int
	killed    map[KillReason]int
	apiErrors map[string]int
	online    []time.Duration
	jobWaits  []time.Duration
	held      int
	lost      int
	acquired  []time.Duration
}

func newFakeObserver() *fakeObserver {
	return &fakeObserver{
		submitted: map[SubmitResult]int{},
		killed:    map[KillReason]int{},
		apiErrors: map[string]int{},
	}
}

func (o *fakeObserver) SetDesired(_ string, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.desired = n
}

func (o *fakeObserver) SetInflight(_ string, n Inflight) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.inflight = n
}

func (o *fakeObserver) RunnerSubmitted(_ string, r SubmitResult) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.submitted[r]++
}

func (o *fakeObserver) RunnerKilled(_ string, r KillReason) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.killed[r]++
}

func (o *fakeObserver) RunnerOnline(_ string, d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.online = append(o.online, d)
}

func (o *fakeObserver) JobStarted(_ string, d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.jobWaits = append(o.jobWaits, d)
}

func (o *fakeObserver) SetHeldOffers(_ string, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.held = n
}

func (o *fakeObserver) OffersLost(_ string, n int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lost += n
}

func (o *fakeObserver) JobAcquired(_ string, d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.acquired = append(o.acquired, d)
}

func (o *fakeObserver) APIError(t Target, op string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.apiErrors[string(t)+"/"+op]++
}

// fakeAcquirer acquires the requested jobs, except those in taken, which
// another runner got first.
type fakeAcquirer struct {
	log *callLog
	mu  sync.Mutex

	taken    map[int64]bool
	acquired []int64
	err      error
}

func (a *fakeAcquirer) AcquireJobs(_ context.Context, ids []int64) ([]int64, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log.add("acquire %v", ids)
	if a.err != nil {
		return nil, a.err
	}
	var got []int64
	for _, id := range ids {
		if !a.taken[id] {
			got = append(got, id)
		}
	}
	a.acquired = append(a.acquired, got...)
	return got, nil
}

type harness struct {
	s     *ProfileScaler
	cue   *fakeCue
	gh    *fakeGitHub
	acq   *fakeAcquirer
	obs   *fakeObserver
	clock *fakeClock
	log   *callLog
}

func newHarness(t *testing.T, p config.Profile) *harness {
	t.Helper()
	log := &callLog{}
	h := &harness{
		cue:   &fakeCue{log: log},
		gh:    &fakeGitHub{log: log, removeErr: map[any]error{}},
		acq:   &fakeAcquirer{log: log, taken: map[int64]bool{}},
		obs:   newFakeObserver(),
		clock: &fakeClock{t: epoch},
		log:   log,
	}
	h.s = New(Options{
		Profile:  p,
		Cuebot:   ident,
		ScaleSet: github.ScaleSet{ID: 7, Name: p.Name},
		GitHub:   h.gh,
		Cue:      h.cue,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observer: h.obs,
		Now:      h.clock.Now,
	})
	return h
}

// scale calls Scale with assigned jobs on an empty poll.
func (h *harness) scale(t *testing.T, assigned int) {
	t.Helper()
	err := h.s.Scale(t.Context(), &scaleset.RunnerScaleSetMessage{
		MessageID:  github.EmptyPollMessageID,
		Statistics: &scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: assigned},
	}, h.acq)
	if err != nil {
		t.Fatalf("Scale: %v", err)
	}
}

func job(name string, state cue.FrameState) cue.RunnerJob {
	return cue.RunnerJob{ID: "id-" + name, Name: naming.JobName(ident.Show, ident.User, name), RunnerName: name, State: state}
}

func running(name string, startedAt time.Time) cue.RunnerJob {
	j := job(name, cue.FrameRunning)
	j.StartedAt = startedAt
	return j
}
