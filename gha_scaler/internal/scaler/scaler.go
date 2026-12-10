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

// Package scaler matches the OpenCue runner jobs of each profile to the
// demand of its GitHub scale set.
//
// A ProfileScaler reconciles one profile in two ways, serialized with each
// other: Scale submits or kills waiting jobs to meet the demand of every
// listener message, and Janitor periodically retires runners that are dead,
// stuck starting, idle above demand, or registered without a job.
//
// A profile with OverflowAfter set is overflow capacity for other runners
// matching the same labels. It holds the jobs offered to its scale set instead
// of acquiring them, launches a runner for each offer still queued after
// OverflowAfter, and acquires offers only once its runners are online and
// idle, so a job never waits for a farm runner it would not otherwise have
// waited for. Overflow runs on every listener message and every
// Overflow call in between, since offers age without new messages.
//
// Decisions are recomputed from Cuebot and GitHub on every call. The only
// in-memory state is the set of recently launched runners not yet listed by
// Cuebot, how long running runners have been idle, which runners have been
// seen online, and the held and recently acquired offers. Losing it on restart
// delays some kills at worst, and for overflow profiles forgets held offers.
package scaler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/actions/scaleset"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/jobspec"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

const (
	// LaunchTTL is how long a launched runner counts as in flight before
	// Cuebot lists its job. Cuebot creates launched jobs asynchronously.
	LaunchTTL = 2 * time.Minute
	// OrphanGrace is the minimum age of a runner registration without a job
	// before the janitor removes it. It exceeds LaunchTTL so a registration is
	// never removed while its job may still be on the way.
	OrphanGrace = LaunchTTL + time.Minute
	// CallTimeout bounds each GitHub or Cuebot call.
	CallTimeout = 30 * time.Second
	// MaxOfferAge is how long an offer is held at most. GitHub fails jobs
	// queued for 24 hours.
	MaxOfferAge = 24 * time.Hour
)

// Options configures a ProfileScaler.
type Options struct {
	Profile config.Profile
	// Cuebot supplies the job identity: facility, show, user and uid.
	Cuebot   config.Cuebot
	ScaleSet github.ScaleSet
	GitHub   github.Client
	Cue      cue.Client
	// Route returns the profile a job requesting labels belongs to (see
	// config.Route). The scaler ignores offers routed to another profile; an
	// offer no profile covers is taken, since GitHub matched it to this scale
	// set. Nil takes every offer.
	Route func(labels []string) (profile string, ok bool)
	// Logger defaults to slog.Default.
	Logger *slog.Logger
	// Observer defaults to NopObserver.
	Observer Observer
	// Now defaults to time.Now.
	Now func() time.Time
}

// ProfileScaler reconciles the runner jobs of one profile. It implements
// github.Scaler.
type ProfileScaler struct {
	profile  config.Profile
	ident    config.Cuebot
	scaleSet github.ScaleSet
	gh       github.Client
	cue      cue.Client
	route    func([]string) (string, bool)
	logger   *slog.Logger
	obs      Observer
	now      func() time.Time
	// started filters out runners created before this process from RunnerOnline.
	started time.Time

	mu sync.Mutex
	// desired is the desired count of the last reconcile; valid once haveDesired.
	desired     int
	haveDesired bool
	// stats are the scale set statistics of the last Scale call.
	stats scaleset.RunnerScaleSetStatistic
	// acq acquires jobs through the listener's current session.
	acq github.Acquirer
	// offers maps the request IDs of held offers to their queue time.
	offers map[int64]time.Time
	// acquired maps the request IDs of offers acquired against idle runners
	// to when, until a runner starts the job or LaunchTTL passes.
	acquired map[int64]time.Time
	// lastMessageID is the highest listener message ID seen, to skip redeliveries.
	lastMessageID int
	// launched maps recently launched runner names not yet listed by Cuebot
	// to their launch time.
	launched map[string]time.Time
	// idleSince maps running runners last seen online and idle to when they
	// were first seen so.
	idleSince map[string]time.Time
	// seenOnline holds the listed runners seen online or busy at least once.
	seenOnline map[string]bool
}

var _ github.Scaler = (*ProfileScaler)(nil)

// New returns a scaler for o.Profile.
func New(o Options) *ProfileScaler {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Observer == nil {
		o.Observer = NopObserver{}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &ProfileScaler{
		profile:    o.Profile,
		ident:      o.Cuebot,
		scaleSet:   o.ScaleSet,
		gh:         o.GitHub,
		cue:        o.Cue,
		route:      o.Route,
		logger:     o.Logger.With("profile", o.Profile.Name),
		obs:        o.Observer,
		now:        o.Now,
		started:    o.Now(),
		launched:   make(map[string]time.Time),
		idleSince:  make(map[string]time.Time),
		seenOnline: make(map[string]bool),
		offers:     make(map[int64]time.Time),
		acquired:   make(map[int64]time.Time),
	}
}

// Scale implements github.Scaler. It takes the offers routed to this profile:
// it acquires them right away, or for an overflow profile holds them. Then it
// reconciles: it sets the desired runner count to the scale set's assigned
// jobs, plus for an overflow profile the held offers past OverflowAfter,
// capped at the profile's MaxRunners, and submits runners up to it, at most
// MaxSubmitPerTick per call, or kills the newest waiting jobs above it.
// Running jobs are left to the janitor.
//
// A Scale error stops the listener, so Scale fails only for a malformed
// message or failing to acquire offers right away, which redelivers them.
// Other GitHub and Cuebot failures are logged and reported to the Observer
// instead: the next poll, at most a long poll away, reconciles again.
func (s *ProfileScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage, acq github.Acquirer) error {
	if msg == nil || msg.Statistics == nil {
		return errors.New("scale message without statistics")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// An empty poll repeats the last statistics, which lack the jobs acquired
	// since; keep the scaler's own copy then.
	if msg.MessageID != github.EmptyPollMessageID || !s.haveDesired {
		s.stats = *msg.Statistics
	}
	s.acq = acq
	s.observeJobsStarted(msg)
	s.forgetOffers(msg)
	if err := s.takeOffers(ctx, msg); err != nil {
		return err
	}
	s.reconcile(ctx)
	return nil
}

// Overflow reconciles an overflow profile between listener messages, as its
// held offers age: it acquires aged offers against idle runners and launches
// runners for the rest. It does nothing before the first Scale call, for a
// profile without OverflowAfter, or without held offers.
func (s *ProfileScaler) Overflow(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.haveDesired || !s.overflow() || len(s.offers) == 0 {
		return
	}
	s.reconcile(ctx)
}

// RunOverflow runs Overflow every interval until ctx is canceled.
func (s *ProfileScaler) RunOverflow(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Overflow(ctx)
		}
	}
}

func (s *ProfileScaler) overflow() bool { return s.profile.OverflowAfter > 0 }

// reconcile acquires aged offers against idle runners, then submits or kills
// waiting jobs to meet the desired count.
func (s *ProfileScaler) reconcile(ctx context.Context) {
	if s.overflow() {
		s.expireOffers()
		s.acquireForIdle(ctx)
	}
	desired := min(s.stats.TotalAssignedJobs+s.agedOffers(), s.profile.MaxRunners)
	s.desired, s.haveDesired = desired, true
	s.obs.SetDesired(s.profile.Name, desired)
	s.obs.SetHeldOffers(s.profile.Name, len(s.offers))

	// Without the in-flight count, any submission could overshoot.
	jobs, ok := s.listJobs(ctx)
	if !ok {
		return
	}
	switch inflight := s.countInflight(jobs).Total(); {
	case desired > inflight:
		s.scaleUp(ctx, min(desired-inflight, s.profile.MaxSubmitPerTick))
	case desired < inflight:
		s.scaleDown(ctx, jobs, inflight-desired)
	}
}

// owns reports whether an offer requesting labels belongs to this profile.
func (s *ProfileScaler) owns(labels []string) bool {
	if s.route == nil {
		return true
	}
	name, ok := s.route(labels)
	return !ok || name == s.profile.Name
}

// forgetOffers drops held and acquired offers whose job the message reports
// assigned, started or finished.
func (s *ProfileScaler) forgetOffers(msg *scaleset.RunnerScaleSetMessage) {
	for _, j := range msg.JobAssignedMessages {
		delete(s.offers, j.RunnerRequestID)
	}
	for _, j := range msg.JobStartedMessages {
		delete(s.offers, j.RunnerRequestID)
		delete(s.acquired, j.RunnerRequestID)
	}
	for _, j := range msg.JobCompletedMessages {
		delete(s.offers, j.RunnerRequestID)
		delete(s.acquired, j.RunnerRequestID)
	}
}

// takeOffers acquires the offers in msg that belong to this profile, or for
// an overflow profile holds them. It is idempotent, since a message whose
// Scale failed is redelivered.
func (s *ProfileScaler) takeOffers(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	var now []*scaleset.JobAvailable
	for _, j := range msg.JobAvailableMessages {
		if !s.owns(j.RequestLabels) {
			continue
		}
		if !s.overflow() {
			now = append(now, j)
			continue
		}
		if _, ok := s.acquired[j.RunnerRequestID]; ok {
			continue
		}
		if _, ok := s.offers[j.RunnerRequestID]; !ok {
			queued := j.QueueTime
			if queued.IsZero() {
				queued = s.now()
			}
			s.offers[j.RunnerRequestID] = queued
		}
	}
	if len(now) == 0 {
		return nil
	}
	ids := make([]int64, len(now))
	for i, j := range now {
		ids[i] = j.RunnerRequestID
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	got, err := s.acq.AcquireJobs(ctx, ids)
	if err != nil {
		s.obs.APIError(TargetGitHub, "acquire_jobs")
		return fmt.Errorf("acquiring jobs: %w", err)
	}
	acquired := make(map[int64]bool, len(got))
	for _, id := range got {
		acquired[id] = true
	}
	for _, j := range now {
		if acquired[j.RunnerRequestID] && !j.QueueTime.IsZero() {
			s.obs.JobAcquired(s.profile.Name, s.now().Sub(j.QueueTime))
		}
	}
	return nil
}

// agedOffers counts the held offers queued for at least OverflowAfter, capped
// at the scale set's available jobs: an offer another runner took no longer
// counts there, even though the scaler only learns it when acquiring fails.
func (s *ProfileScaler) agedOffers() int {
	if !s.overflow() {
		return 0
	}
	return min(len(s.agedOfferIDs()), s.stats.TotalAvailableJobs)
}

// agedOfferIDs returns the held offers queued for at least OverflowAfter,
// oldest first.
func (s *ProfileScaler) agedOfferIDs() []int64 {
	now := s.now()
	var ids []int64
	for id, queued := range s.offers {
		if now.Sub(queued) >= s.profile.OverflowAfter {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b int64) int {
		return cmp.Or(s.offers[a].Compare(s.offers[b]), cmp.Compare(a, b))
	})
	return ids
}

// expireOffers drops held offers past MaxOfferAge, and acquired offers no
// runner started within LaunchTTL.
func (s *ProfileScaler) expireOffers() {
	now := s.now()
	maps.DeleteFunc(s.offers, func(_ int64, queued time.Time) bool { return now.Sub(queued) > MaxOfferAge })
	maps.DeleteFunc(s.acquired, func(_ int64, at time.Time) bool { return now.Sub(at) > LaunchTTL })
}

// acquireForIdle acquires aged offers, oldest first, at most one per online
// idle runner not already promised an acquired job. Offers GitHub no longer
// returns were taken by another runner and are dropped.
func (s *ProfileScaler) acquireForIdle(ctx context.Context) {
	aged := s.agedOfferIDs()
	if len(aged) == 0 || s.acq == nil {
		return
	}
	runners, ok := s.listRunners(ctx)
	if !ok {
		return
	}
	idle := -len(s.acquired)
	for _, r := range runners {
		if r.Online && !r.Busy {
			idle++
		}
	}
	if idle <= 0 {
		return
	}
	ids := aged[:min(idle, len(aged))]
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	got, err := s.acq.AcquireJobs(callCtx, ids)
	cancel()
	if err != nil {
		s.apiError(TargetGitHub, "acquire_jobs", err)
		return
	}
	now := s.now()
	for _, id := range got {
		if queued, ok := s.offers[id]; ok {
			s.obs.JobAcquired(s.profile.Name, now.Sub(queued))
		}
		delete(s.offers, id)
		s.acquired[id] = now
	}
	lost := 0
	for _, id := range ids {
		if _, ok := s.offers[id]; ok {
			delete(s.offers, id)
			lost++
		}
	}
	if lost > 0 {
		s.obs.OffersLost(s.profile.Name, lost)
	}
	// The next message's statistics count them; until then the runners they
	// went to are still wanted.
	s.stats.TotalAssignedJobs += len(got)
	s.stats.TotalAvailableJobs = max(s.stats.TotalAvailableJobs-len(ids), 0)
	s.logger.Info("acquired held offers", "acquired", len(got), "lost", lost)
}

// observeJobsStarted reports job wait times and marks the runners that started
// jobs as online, once per message.
func (s *ProfileScaler) observeJobsStarted(msg *scaleset.RunnerScaleSetMessage) {
	if msg.MessageID <= s.lastMessageID {
		return
	}
	s.lastMessageID = msg.MessageID
	for _, j := range msg.JobStartedMessages {
		if !j.QueueTime.IsZero() && !j.RunnerAssignTime.IsZero() {
			s.obs.JobStarted(s.profile.Name, j.RunnerAssignTime.Sub(j.QueueTime))
		}
		if _, id, err := naming.ParseRunnerName(j.RunnerName); err == nil {
			s.markOnline(j.RunnerName, id.Timestamp())
		}
	}
}

// markOnline records that a runner was seen online, reporting its startup
// latency the first time.
func (s *ProfileScaler) markOnline(name string, createdAt time.Time) {
	if s.seenOnline[name] {
		return
	}
	s.seenOnline[name] = true
	if !createdAt.Before(s.started) {
		s.obs.RunnerOnline(s.profile.Name, s.now().Sub(createdAt))
	}
}

func (s *ProfileScaler) listJobs(ctx context.Context) ([]cue.RunnerJob, bool) {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	jobs, err := s.cue.ListRunnerJobs(ctx, s.profile.Name)
	if err != nil {
		s.apiError(TargetCuebot, "list_jobs", err)
		return nil, false
	}
	return jobs, true
}

// countInflight counts the waiting, running and launching runners, forgetting
// launched runners that are now listed or past LaunchTTL, and reports the
// counts to the Observer. Dead and other jobs hold no farm resources and are
// not counted.
func (s *ProfileScaler) countInflight(jobs []cue.RunnerJob) Inflight {
	var n Inflight
	for _, j := range jobs {
		delete(s.launched, j.RunnerName)
		switch j.State {
		case cue.FrameWaiting:
			n.Waiting++
		case cue.FrameRunning:
			n.Running++
		}
	}
	now := s.now()
	for name, at := range s.launched {
		if now.Sub(at) > LaunchTTL {
			s.logger.Warn("launched runner job not listed by Cuebot in time", "runner", name, "launchTTL", LaunchTTL)
			delete(s.launched, name)
		}
	}
	n.Launching = len(s.launched)
	s.obs.SetInflight(s.profile.Name, n)
	return n
}

// scaleUp submits up to n runners, stopping at the first failure since the
// rest would most likely fail the same way.
func (s *ProfileScaler) scaleUp(ctx context.Context, n int) {
	for range n {
		if !s.submit(ctx) {
			return
		}
	}
}

// submit registers a runner and launches its job, removing the registration
// if the job cannot be launched.
func (s *ProfileScaler) submit(ctx context.Context) bool {
	name := naming.NewRunnerName(s.profile.Name)
	log := s.logger.With("runner", name)

	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	jit, err := s.gh.GenerateJIT(callCtx, s.scaleSet.ID, name)
	cancel()
	if err != nil {
		s.obs.RunnerSubmitted(s.profile.Name, SubmitJITError)
		s.apiError(TargetGitHub, "generate_jit", err)
		return false
	}

	spec, err := jobspec.Render(jobspec.Runner{
		Facility:  s.ident.Facility,
		Show:      s.ident.Show,
		User:      s.ident.User,
		UID:       s.ident.UID,
		Name:      name,
		Profile:   s.profile,
		JITConfig: jit.EncodedConfig,
	})
	if err != nil {
		s.obs.RunnerSubmitted(s.profile.Name, SubmitRenderError)
		log.Error("rendering runner job spec", "err", err)
		s.removeFailed(ctx, jit.RunnerID, name)
		return false
	}

	callCtx, cancel = context.WithTimeout(ctx, CallTimeout)
	_, err = s.cue.Launch(callCtx, spec)
	cancel()
	if err != nil {
		s.obs.RunnerSubmitted(s.profile.Name, SubmitLaunchError)
		s.apiError(TargetCuebot, "launch", err)
		s.removeFailed(ctx, jit.RunnerID, name)
		return false
	}
	s.launched[name] = s.now()
	s.obs.RunnerSubmitted(s.profile.Name, SubmitOK)
	log.Info("submitted runner")
	return true
}

// removeFailed removes the registration of a runner whose job was never
// launched. It runs even if ctx is canceled, so shutting down mid-submit does
// not leave the registration to the janitor.
func (s *ProfileScaler) removeFailed(ctx context.Context, runnerID int64, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CallTimeout)
	defer cancel()
	if err := s.gh.RemoveRunner(ctx, runnerID); err != nil {
		s.apiError(TargetGitHub, "remove_runner", err)
		return
	}
	s.logger.Info("removed registration of unlaunched runner", "runner", name)
}

// scaleDown kills up to surplus waiting jobs, newest first.
func (s *ProfileScaler) scaleDown(ctx context.Context, jobs []cue.RunnerJob, surplus int) {
	var waiting []cue.RunnerJob
	for _, j := range jobs {
		if j.State == cue.FrameWaiting {
			waiting = append(waiting, j)
		}
	}
	// Runner names of a profile sort by their ULID, i.e. by creation time.
	slices.SortFunc(waiting, func(a, b cue.RunnerJob) int { return cmp.Compare(b.RunnerName, a.RunnerName) })
	for _, j := range waiting[:min(surplus, len(waiting))] {
		s.retire(ctx, j, ReasonSurplus, func(ctx context.Context) error {
			return s.gh.RemoveRunnerByName(ctx, j.RunnerName)
		})
	}
}

// retire removes a runner's registration with remove, if not nil, then kills
// its job. The registration goes first so that GitHub assigns no job to a
// runner about to be killed; a busy runner is left alone. It reports whether
// the job was killed.
func (s *ProfileScaler) retire(ctx context.Context, j cue.RunnerJob, reason KillReason, remove func(context.Context) error) bool {
	log := s.logger.With("runner", j.RunnerName, "reason", reason)
	if remove != nil {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		err := remove(callCtx)
		cancel()
		switch {
		case errors.Is(err, github.ErrBusy):
			delete(s.idleSince, j.RunnerName)
			log.Info("runner is busy, not killing its job")
			return false
		case err != nil:
			s.apiError(TargetGitHub, "remove_runner", err)
			return false
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	err := s.cue.Kill(callCtx, j, fmt.Sprintf("cue-gha-scaler: %s runner", reason))
	cancel()
	if err != nil {
		s.apiError(TargetCuebot, "kill", err)
		return false
	}
	delete(s.idleSince, j.RunnerName)
	s.obs.RunnerKilled(s.profile.Name, reason)
	log.Info("killed runner job")
	return true
}

func (s *ProfileScaler) apiError(target Target, op string, err error) {
	s.obs.APIError(target, op)
	s.logger.Warn("API call failed", "target", target, "op", op, "err", err)
}
