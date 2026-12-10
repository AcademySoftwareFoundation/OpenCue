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

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/metrics"
)

// listenFunc is one scripted Listen call.
type listenFunc func(ctx context.Context, s github.Scaler) error

// openSession calls Scale with the initial statistics, as Listen does on
// opening a session, then blocks until ctx is canceled.
func openSession(ctx context.Context, s github.Scaler) error {
	err := s.Scale(ctx, &scaleset.RunnerScaleSetMessage{
		MessageID:  listener.InitialMessageID,
		Statistics: &scaleset.RunnerScaleSetStatistic{},
	}, nil)
	if err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

func fail(err error) listenFunc {
	return func(context.Context, github.Scaler) error { return err }
}

// fakeGitHub plays a script of Listen calls per scale set; once a script runs
// out, Listen calls the scale set's fallback, or opens a session.
type fakeGitHub struct {
	github.Client
	ensureErr error
	fallback  map[string]listenFunc

	mu      sync.Mutex
	scripts map[string][]listenFunc
	calls   map[string]int
	labels  map[string][]string
}

func (f *fakeGitHub) EnsureScaleSet(_ context.Context, name string, labels []string) (github.ScaleSet, error) {
	if f.ensureErr != nil {
		return github.ScaleSet{}, f.ensureErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.labels == nil {
		f.labels = make(map[string][]string)
	}
	f.labels[name] = labels
	return github.ScaleSet{ID: len(name), Name: name}, nil
}

func (f *fakeGitHub) Listen(ctx context.Context, ss github.ScaleSet, _ int, s github.Scaler) error {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[ss.Name]++
	fn := listenFunc(openSession)
	if f.fallback[ss.Name] != nil {
		fn = f.fallback[ss.Name]
	}
	if script := f.scripts[ss.Name]; len(script) > 0 {
		fn, f.scripts[ss.Name] = script[0], script[1:]
	}
	f.mu.Unlock()
	return fn(ctx, s)
}

func (f *fakeGitHub) Calls(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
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

// conflictAfter advances clock by d, then fails with a session conflict.
func conflictAfter(clock *fakeClock, d time.Duration) listenFunc {
	return func(context.Context, github.Scaler) error {
		clock.Advance(d)
		return fmt.Errorf("scale set: %w", github.ErrSessionConflict)
	}
}

// fakeCue has no runner jobs.
type fakeCue struct{ cue.Client }

func (fakeCue) ListRunnerJobs(context.Context, string) ([]cue.RunnerJob, error) { return nil, nil }

// testWindow is the conflict window of test apps, measured on a fakeClock.
const testWindow = time.Minute

func testConfig(profiles ...string) *config.Config {
	cfg := &config.Config{Server: config.Server{Listen: "127.0.0.1:0"}}
	for _, name := range profiles {
		cfg.Profiles = append(cfg.Profiles, config.Profile{Name: name, MaxRunners: 4})
	}
	return cfg
}

func newTestApp(t *testing.T, gh *fakeGitHub, profiles ...string) (*App, *metrics.Metrics) {
	t.Helper()
	m := metrics.New("test")
	a, err := New(t.Context(), Options{
		Config:          testConfig(profiles...),
		GitHub:          gh,
		Cue:             fakeCue{},
		Metrics:         m,
		Logger:          slog.New(slog.NewTextHandler(io.Discard, nil)),
		JanitorInterval: time.Hour,
		MinBackoff:      time.Millisecond,
		MaxBackoff:      4 * time.Millisecond,
		ConflictWindow:  testWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a, m
}

// start runs a until the returned stop is called, which returns Run's error.
func start(t *testing.T, a *App) (stop func() error, done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx) }()
	stop = func() error {
		cancel()
		select {
		case err := <-errc:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return after cancel")
			return nil
		}
	}
	t.Cleanup(func() { cancel() })
	return stop, errc
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func status(a *App, path string) int {
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

func TestNewEnsureScaleSetError(t *testing.T) {
	_, err := New(t.Context(), Options{
		Config: testConfig("p"),
		GitHub: &fakeGitHub{ensureErr: errors.New("boom")},
	})
	if err == nil || !strings.Contains(err.Error(), `profile "p"`) {
		t.Fatalf("New error = %v, want a profile p error", err)
	}
}

func TestNewEnsuresScaleSetLabels(t *testing.T) {
	cfg := testConfig("plain", "overflow")
	cfg.Profiles[1].Labels = []string{"self-hosted"}
	gh := &fakeGitHub{}
	if _, err := New(t.Context(), Options{Config: cfg, GitHub: gh}); err != nil {
		t.Fatal(err)
	}
	if got := gh.labels["overflow"]; !slices.Equal(got, []string{"self-hosted"}) {
		t.Errorf("overflow labels = %v, want [self-hosted]", got)
	}
	if got := gh.labels["plain"]; len(got) != 0 {
		t.Errorf("plain labels = %v, want none", got)
	}
}

func TestReadinessAndShutdown(t *testing.T) {
	block := make(chan struct{})
	gh := &fakeGitHub{scripts: map[string][]listenFunc{
		"b": {func(ctx context.Context, s github.Scaler) error {
			<-block
			return openSession(ctx, s)
		}},
	}}
	a, _ := newTestApp(t, gh, "a", "b")
	if got := status(a, "/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("readyz before Run = %d, want 503", got)
	}
	if got := status(a, "/healthz"); got != http.StatusOK {
		t.Errorf("healthz = %d, want 200", got)
	}

	stop, _ := start(t, a)
	waitFor(t, "profile a ready", func() bool { return a.profiles[0].ready.Load() })
	if got := status(a, "/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("readyz with b not listening = %d, want 503", got)
	}
	close(block)
	waitFor(t, "ready", a.Ready)
	if got := status(a, "/readyz"); got != http.StatusOK {
		t.Errorf("readyz = %d, want 200", got)
	}

	if err := stop(); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
	if a.Ready() {
		t.Error("ready after shutdown")
	}
}

func TestListenerRestarts(t *testing.T) {
	gh := &fakeGitHub{scripts: map[string][]listenFunc{
		"a": {fail(errors.New("network")), fail(errors.New("network")), fail(nil)},
	}}
	a, m := newTestApp(t, gh, "a", "b")
	stop, _ := start(t, a)

	waitFor(t, "ready", a.Ready)
	if got := gh.Calls("a"); got != 4 {
		t.Errorf("profile a Listen calls = %d, want 4", got)
	}
	if got := gh.Calls("b"); got != 1 {
		t.Errorf("profile b Listen calls = %d, want 1", got)
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `gha_scaler_listener_restarts_total{profile="a",reason="error"} 3`; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("metrics lack %q", want)
	}
	if err := stop(); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestSessionConflictRetriedWithinWindow(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	gh := &fakeGitHub{scripts: map[string][]listenFunc{
		"a": {conflictAfter(clock, 0), conflictAfter(clock, testWindow/2), conflictAfter(clock, testWindow/3)},
	}}
	a, m := newTestApp(t, gh, "a")
	a.now = clock.Now
	stop, done := start(t, a)

	waitFor(t, "ready", a.Ready)
	select {
	case err := <-done:
		t.Fatalf("Run returned %v within the conflict window", err)
	default:
	}
	if got := gh.Calls("a"); got != 4 {
		t.Errorf("Listen calls = %d, want 4", got)
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if want := `gha_scaler_listener_restarts_total{profile="a",reason="session_conflict"} 3`; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("metrics lack %q", want)
	}
	if err := stop(); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestSessionConflictFatalAfterWindow(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	gh := &fakeGitHub{fallback: map[string]listenFunc{"a": conflictAfter(clock, testWindow/4)}}
	a, _ := newTestApp(t, gh, "a", "b")
	a.now = clock.Now
	_, done := start(t, a)

	select {
	case err := <-done:
		if !errors.Is(err, github.ErrSessionConflict) || !strings.Contains(err.Error(), "single replica") {
			t.Fatalf("Run = %v, want a single replica ErrSessionConflict", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return on a lasting session conflict")
	}
	if a.Ready() {
		t.Error("ready after a session conflict")
	}
	// The first conflict starts the window at 0, and the fourth ends at testWindow.
	if got := gh.Calls("a"); got != 4 {
		t.Errorf("profile a Listen calls = %d, want 4", got)
	}
}

func TestSessionConflictWindowReset(t *testing.T) {
	clock := &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	gh := &fakeGitHub{scripts: map[string][]listenFunc{
		"a": {
			conflictAfter(clock, 0),
			conflictAfter(clock, testWindow*9/10),
			fail(errors.New("network")),
			// Past the first conflict's window, but the error started a new
			// one: these fail at 0.5 and 0.75 windows from its start.
			conflictAfter(clock, testWindow/2),
			conflictAfter(clock, testWindow/4),
		},
	}}
	a, _ := newTestApp(t, gh, "a")
	a.now = clock.Now
	stop, done := start(t, a)

	waitFor(t, "ready", a.Ready)
	select {
	case err := <-done:
		t.Fatalf("Run returned %v after the window reset", err)
	default:
	}
	if err := stop(); err != nil {
		t.Errorf("Run = %v, want nil", err)
	}
}

func TestRunListenError(t *testing.T) {
	gh := &fakeGitHub{}
	a, _ := newTestApp(t, gh, "a")
	a.opts.Config.Server.Listen = "256.0.0.1:0"
	if err := a.Run(t.Context()); err == nil {
		t.Fatal("Run with a bad listen address succeeded")
	}
}

func TestBackoff(t *testing.T) {
	b := backoff{min: 100 * time.Millisecond, max: 400 * time.Millisecond}
	for i, max := range []time.Duration{100, 200, 400, 400, 400} {
		max *= time.Millisecond
		if d := b.next(); d < max/2 || d >= max {
			t.Errorf("delay %d = %v, want in [%v, %v)", i, d, max/2, max)
		}
	}
	b.reset()
	if d := b.next(); d >= 100*time.Millisecond {
		t.Errorf("delay after reset = %v, want < 100ms", d)
	}
}
