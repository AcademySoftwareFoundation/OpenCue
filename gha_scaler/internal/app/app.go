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

// Package app wires the scaler together: it runs one listener and one janitor
// per profile, plus an overflow loop for overflow profiles, and serves
// metrics and health checks over HTTP.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/actions/scaleset"
	"golang.org/x/sync/errgroup"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/metrics"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/scaler"
)

const (
	// JanitorInterval is the default time between janitor passes. The
	// janitor's timeouts are minutes, so a minute's resolution is enough.
	JanitorInterval = time.Minute
	// OverflowInterval is the default time between overflow passes, which age
	// held offers and acquire them for idle runners between listener messages.
	OverflowInterval = 10 * time.Second
	// MinBackoff and MaxBackoff are the default bounds of the delay before
	// restarting a failed listener.
	MinBackoff = time.Second
	MaxBackoff = 2 * time.Minute
	// ConflictWindow is the default time a listener keeps retrying session
	// conflicts before giving up. A conflict is usually this process's own
	// session left behind by a failed close or a crash, which GitHub expires
	// within minutes; ARC's listener retries conflicts for a similar time (10
	// tries 30s apart). A conflict lasting longer is another replica.
	ConflictWindow = 5 * time.Minute
	// ShutdownTimeout bounds draining the HTTP server on shutdown.
	ShutdownTimeout = 5 * time.Second
)

// Reasons for a listener restart, as counted in metrics.
const (
	restartError    = "error"
	restartConflict = "session_conflict"
)

// Options configures an App.
type Options struct {
	Config  *config.Config
	GitHub  github.Client
	Cue     cue.Client
	Metrics *metrics.Metrics
	// Logger defaults to slog.Default.
	Logger *slog.Logger

	// JanitorInterval defaults to JanitorInterval.
	JanitorInterval time.Duration
	// OverflowInterval defaults to OverflowInterval.
	OverflowInterval time.Duration
	// MinBackoff defaults to MinBackoff.
	MinBackoff time.Duration
	// MaxBackoff defaults to MaxBackoff.
	MaxBackoff time.Duration
	// ConflictWindow defaults to ConflictWindow.
	ConflictWindow time.Duration
}

// App is the running scaler.
type App struct {
	opts     Options
	logger   *slog.Logger
	profiles []*profile
	now      func() time.Time
}

type profile struct {
	name       string
	maxRunners int
	overflow   bool
	scaleSet   github.ScaleSet
	scaler     *scaler.ProfileScaler
	// ready is set while the profile's listener holds an open session.
	ready atomic.Bool
}

// New ensures the scale set of every profile and returns an App ready to
// Run. It fails on the first scale set it cannot ensure.
func New(ctx context.Context, o Options) (*App, error) {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	setDefault(&o.JanitorInterval, JanitorInterval)
	setDefault(&o.OverflowInterval, OverflowInterval)
	setDefault(&o.MinBackoff, MinBackoff)
	setDefault(&o.MaxBackoff, MaxBackoff)
	setDefault(&o.ConflictWindow, ConflictWindow)

	a := &App{opts: o, logger: o.Logger, now: time.Now}
	profiles := o.Config.Profiles
	route := func(labels []string) (string, bool) { return config.Route(profiles, labels) }
	for _, p := range profiles {
		ss, err := o.GitHub.EnsureScaleSet(ctx, p.Name, p.Labels)
		if err != nil {
			return nil, fmt.Errorf("profile %q: ensuring scale set: %w", p.Name, err)
		}
		a.logger.Info("scale set ready", "profile", p.Name, "scaleSetID", ss.ID)
		a.profiles = append(a.profiles, &profile{
			name:       p.Name,
			maxRunners: p.MaxRunners,
			overflow:   p.OverflowAfter > 0,
			scaleSet:   ss,
			scaler: scaler.New(scaler.Options{
				Profile:  p,
				Cuebot:   o.Config.Cuebot,
				ScaleSet: ss,
				GitHub:   o.GitHub,
				Cue:      o.Cue,
				Route:    route,
				Logger:   o.Logger,
				Observer: o.Metrics,
			}),
		})
	}
	return a, nil
}

func setDefault(d *time.Duration, def time.Duration) {
	if *d <= 0 {
		*d = def
	}
}

// Ready reports whether every profile's listener holds an open session.
func (a *App) Ready() bool {
	for _, p := range a.profiles {
		if !p.ready.Load() {
			return false
		}
	}
	return true
}

// Handler serves /metrics, /healthz and /readyz.
func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", a.opts.Metrics.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !a.Ready() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return mux
}

// Run serves HTTP on the configured listen address and runs every profile's
// listener and janitor until ctx is canceled, then stops them and the HTTP
// server and returns nil. Runner jobs are left running.
//
// A failed listener is restarted with backoff. Session conflicts are retried
// the same way, but once a listener has seen only conflicts for
// Options.ConflictWindow, Run stops everything and returns the conflict.
func (a *App) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", a.opts.Config.Server.Listen)
	if err != nil {
		return fmt.Errorf("http server: %w", err)
	}
	srv := &http.Server{Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	a.logger.Info("serving metrics and health checks", "addr", ln.Addr().String())

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	})
	g.Go(func() error {
		err := a.runProfiles(ctx)
		// Keep serving metrics until the listeners have closed their sessions.
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ShutdownTimeout)
		defer cancel()
		if serr := srv.Shutdown(shutdownCtx); serr != nil {
			a.logger.Warn("shutting down http server", "err", serr)
		}
		return err
	})
	return g.Wait()
}

func (a *App) runProfiles(ctx context.Context) error {
	g, ctx := errgroup.WithContext(ctx)
	for _, p := range a.profiles {
		g.Go(func() error { return a.listen(ctx, p) })
		g.Go(func() error {
			p.scaler.RunJanitor(ctx, a.opts.JanitorInterval)
			return nil
		})
		if p.overflow {
			g.Go(func() error {
				p.scaler.RunOverflow(ctx, a.opts.OverflowInterval)
				return nil
			})
		}
	}
	return g.Wait()
}

// listen runs p's listener until ctx is canceled, restarting it with backoff
// when it fails. It returns the session conflict that ends a run of
// conflicts lasting ConflictWindow.
func (a *App) listen(ctx context.Context, p *profile) error {
	logger := a.logger.With("profile", p.name)
	b := backoff{min: a.opts.MinBackoff, max: a.opts.MaxBackoff}
	s := readyScaler{Scaler: p.scaler, ready: &p.ready}
	// conflictSince is when the current run of consecutive conflicts began.
	var conflictSince time.Time
	for {
		started := a.now()
		err := a.opts.GitHub.Listen(ctx, p.scaleSet, p.maxRunners, s)
		p.ready.Store(false)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			err = errors.New("listener stopped")
		}
		reason := restartError
		if errors.Is(err, github.ErrSessionConflict) {
			reason = restartConflict
			if conflictSince.IsZero() {
				conflictSince = started
			}
			if a.now().Sub(conflictSince) >= a.opts.ConflictWindow {
				return fmt.Errorf("profile %q: %w for %v; is another cue-gha-scaler running? Run a single replica",
					p.name, err, a.opts.ConflictWindow)
			}
		} else {
			conflictSince = time.Time{}
		}
		// A listener that ran longer than the longest delay was healthy.
		if a.now().Sub(started) > b.max {
			b.reset()
		}
		delay := b.next()
		logger.Warn("listener failed, restarting", "err", err, "reason", reason, "delay", delay)
		a.opts.Metrics.ListenerRestarted(p.name, reason)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

// readyScaler marks its profile ready on every Scale call. Listen calls Scale
// as soon as it opens the session, then once per poll.
type readyScaler struct {
	github.Scaler
	ready *atomic.Bool
}

func (s readyScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage, acq github.Acquirer) error {
	s.ready.Store(true)
	return s.Scaler.Scale(ctx, msg, acq)
}

// backoff is a capped exponential backoff with jitter.
type backoff struct {
	min, max time.Duration
	cur      time.Duration
}

// next returns a delay in [d/2, d), where d starts at min and doubles on each
// call up to max.
func (b *backoff) next() time.Duration {
	if b.cur == 0 {
		b.cur = b.min
	}
	d := b.cur
	b.cur = min(2*b.cur, b.max)
	return d/2 + rand.N(d-d/2)
}

func (b *backoff) reset() { b.cur = 0 }
