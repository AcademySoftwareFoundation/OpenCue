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

// Package github is the scaler's GitHub client: it manages the runner scale
// sets, mints JIT runner configs, lists and removes runners, and listens for
// scale set demand.
//
// Scale set and runner management go through github.com/actions/scaleset.
// Listing runners with their online and busy status is not part of the scale
// set API, so it uses the GitHub REST API with the same App installation.
package github

import (
	"context"
	"errors"
	"time"

	"github.com/actions/scaleset"
)

// Client is the subset of GitHub the scaler uses.
type Client interface {
	// EnsureScaleSet returns the scale set called name in the configured
	// runner group, creating it or updating its settings as needed. Its labels
	// are name followed by labels.
	EnsureScaleSet(ctx context.Context, name string, labels []string) (ScaleSet, error)
	// GenerateJIT registers an offline runner called runnerName in the scale
	// set and returns its single-use JIT config.
	GenerateJIT(ctx context.Context, scaleSetID int, runnerName string) (JIT, error)
	// ListRunners returns the registered runners of the scale set, recognized
	// by their names (see naming.NewRunnerName).
	ListRunners(ctx context.Context, scaleSet ScaleSet) ([]Runner, error)
	// RemoveRunner deregisters a runner. A runner that no longer exists is not
	// an error; a runner running a job fails with ErrBusy.
	RemoveRunner(ctx context.Context, runnerID int64) error
	// RemoveRunnerByName is RemoveRunner for a runner known only by name.
	RemoveRunnerByName(ctx context.Context, runnerName string) error
	// Listen opens a message session on the scale set and feeds its demand to
	// s until ctx is canceled, then closes the session and returns nil. It
	// fails with ErrSessionConflict if another listener holds the session.
	Listen(ctx context.Context, scaleSet ScaleSet, maxRunners int, s Scaler) error
}

// Scaler receives the demand of a scale set.
type Scaler interface {
	// Scale is called once with the session statistics when listening starts
	// (MessageID listener.InitialMessageID), then once per long poll: with the
	// queued message, or after an empty poll with the last statistics and
	// MessageID EmptyPollMessageID. msg and msg.Statistics are never nil.
	// Calls are never concurrent for one scale set.
	//
	// Offered jobs (msg.JobAvailableMessages) are not acquired: the Scaler
	// acquires the ones it wants through acq, during the call or later. acq
	// is the listener's message session; it is safe for concurrent use and
	// stops working once Listen returns.
	//
	// A message is acked only after Scale returns nil. An error stops Listen
	// without acking, so the message is redelivered when a listener polls
	// again; Scale must tolerate seeing a message twice. ctx is Listen's and
	// is canceled on shutdown.
	Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage, acq Acquirer) error
}

// Acquirer acquires jobs offered to a scale set.
type Acquirer interface {
	// AcquireJobs binds the jobs with the given runner request IDs to the
	// scale set and returns the IDs it acquired. A job missing from the
	// result is no longer available, e.g. another runner took it.
	AcquireJobs(ctx context.Context, requestIDs []int64) ([]int64, error)
}

// EmptyPollMessageID is the MessageID of the message passed to Scaler.Scale
// when a long poll returns nothing.
const EmptyPollMessageID = -2

// ScaleSet identifies a runner scale set.
type ScaleSet struct {
	ID            int
	Name          string
	RunnerGroupID int
}

// JIT is a pre-registered runner and its single-use config.
type JIT struct {
	RunnerID int64
	// EncodedConfig is the blob passed to the runner's --jitconfig flag.
	EncodedConfig string
}

// Runner is a runner registration in a scale set.
type Runner struct {
	ID   int64
	Name string
	// Online means the runner is connected to GitHub.
	Online bool
	// Busy means the runner is running a job.
	Busy bool
	// CreatedAt is when the runner name was generated, which precedes its
	// registration by at most one GenerateJIT call.
	CreatedAt time.Time
}

var (
	// ErrBusy means a runner cannot be removed while it runs a job.
	ErrBusy = errors.New("runner is running a job")
	// ErrSessionConflict means another listener holds the scale set's message
	// session, such as a second scaler replica.
	ErrSessionConflict = errors.New("scale set message session is held by another listener")
)
