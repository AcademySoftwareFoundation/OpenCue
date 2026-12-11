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

import "time"

// Observer receives the scaler's metrics. Implementations must be safe for
// concurrent use, since every profile reports to the same Observer.
type Observer interface {
	// SetDesired reports the desired runner count of profile.
	SetDesired(profile string, n int)
	// SetInflight reports the in-flight runners of profile by state.
	SetInflight(profile string, n Inflight)
	// RunnerSubmitted counts a runner submission attempt.
	RunnerSubmitted(profile string, result SubmitResult)
	// RunnerKilled counts a runner job killed, or for ReasonOrphan a runner
	// registration removed.
	RunnerKilled(profile string, reason KillReason)
	// RunnerOnline reports the time from generating a runner's name to first
	// seeing it online. It is sampled on janitor ticks and job started
	// messages, so its resolution is coarse.
	RunnerOnline(profile string, sinceSubmit time.Duration)
	// JobStarted reports how long a GitHub job waited from being queued to
	// being assigned a runner.
	JobStarted(profile string, wait time.Duration)
	// SetHeldOffers reports the job offers an overflow profile holds without
	// having acquired them.
	SetHeldOffers(profile string, n int)
	// OffersLost counts held offers that another runner took before the
	// profile could acquire them.
	OffersLost(profile string, n int)
	// JobAcquired reports how long a GitHub job was queued before the profile
	// acquired it.
	JobAcquired(profile string, wait time.Duration)
	// APIError counts a failed call to target.
	APIError(target Target, op string)
}

// Inflight counts the runners of a profile that are, or will soon be, holding
// or waiting for farm resources.
type Inflight struct {
	// Waiting jobs have not been dispatched yet.
	Waiting int
	// Running jobs have a running frame.
	Running int
	// Launching jobs were launched recently but are not listed by Cuebot yet.
	Launching int
}

// Total is the number of in-flight runners.
func (n Inflight) Total() int {
	return n.Waiting + n.Running + n.Launching
}

// SubmitResult is the outcome of a runner submission.
type SubmitResult string

// Submission outcomes.
const (
	SubmitOK          SubmitResult = "ok"
	SubmitJITError    SubmitResult = "jit_error"
	SubmitRenderError SubmitResult = "render_error"
	SubmitLaunchError SubmitResult = "launch_error"
)

// KillReason is why a runner was retired.
type KillReason string

// Kill reasons.
const (
	// ReasonSurplus is a waiting job above the desired count.
	ReasonSurplus KillReason = "surplus"
	// ReasonIdle is a running runner idle too long while above the desired count.
	ReasonIdle KillReason = "idle"
	// ReasonStartup is a running frame whose runner never came online.
	ReasonStartup KillReason = "startup"
	// ReasonDead is a job whose frame failed.
	ReasonDead KillReason = "dead"
	// ReasonOrphan is a runner registration without a job.
	ReasonOrphan KillReason = "orphan"
)

// Target is a remote API the scaler calls.
type Target string

// API targets.
const (
	TargetGitHub Target = "github"
	TargetCuebot Target = "cuebot"
)

// NopObserver is an Observer that discards everything.
type NopObserver struct{}

var _ Observer = NopObserver{}

// SetDesired implements Observer.
func (NopObserver) SetDesired(string, int) {}

// SetInflight implements Observer.
func (NopObserver) SetInflight(string, Inflight) {}

// RunnerSubmitted implements Observer.
func (NopObserver) RunnerSubmitted(string, SubmitResult) {}

// RunnerKilled implements Observer.
func (NopObserver) RunnerKilled(string, KillReason) {}

// RunnerOnline implements Observer.
func (NopObserver) RunnerOnline(string, time.Duration) {}

// JobStarted implements Observer.
func (NopObserver) JobStarted(string, time.Duration) {}

// SetHeldOffers implements Observer.
func (NopObserver) SetHeldOffers(string, int) {}

// OffersLost implements Observer.
func (NopObserver) OffersLost(string, int) {}

// JobAcquired implements Observer.
func (NopObserver) JobAcquired(string, time.Duration) {}

// APIError implements Observer.
func (NopObserver) APIError(Target, string) {}
