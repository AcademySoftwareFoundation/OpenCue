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

// Package cue is the scaler's Cuebot client: it launches runner jobs, lists
// the in-flight ones and kills them.
package cue

import (
	"context"
	"time"
)

// Client is the subset of Cuebot the scaler uses.
type Client interface {
	// Launch submits a job spec and returns the names of the jobs it creates.
	// Cuebot creates the jobs asynchronously, so they may not be listed yet
	// when Launch returns.
	Launch(ctx context.Context, spec string) (jobNames []string, err error)
	// ListRunnerJobs returns the unfinished runner jobs of profile. Jobs in
	// the show that the scaler did not create are skipped.
	ListRunnerJobs(ctx context.Context, profile string) ([]RunnerJob, error)
	// Kill kills a runner job, recording reason in Cuebot.
	Kill(ctx context.Context, job RunnerJob, reason string) error
}

// FrameState is the state of a runner job's single frame.
type FrameState int

const (
	// FrameOther covers transient states such as setup or checkpoint.
	FrameOther FrameState = iota
	// FrameWaiting means the frame has not been dispatched yet.
	FrameWaiting
	// FrameRunning means the frame is running on a host.
	FrameRunning
	// FrameDead means the frame failed. With no retries and no auto-eat, the
	// job stays unfinished until it is killed.
	FrameDead
)

func (s FrameState) String() string {
	switch s {
	case FrameWaiting:
		return "waiting"
	case FrameRunning:
		return "running"
	case FrameDead:
		return "dead"
	default:
		return "other"
	}
}

// RunnerJob is an unfinished OpenCue job running a GitHub runner.
type RunnerJob struct {
	// ID is the OpenCue job ID.
	ID string
	// Name is the OpenCue job name.
	Name string
	// RunnerName is the GitHub runner name encoded in Name.
	RunnerName string
	State      FrameState
	// StartedAt is when the running frame started; zero unless State is FrameRunning.
	StartedAt time.Time
}
