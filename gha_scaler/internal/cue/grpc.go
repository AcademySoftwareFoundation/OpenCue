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

package cue

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"

	pb "github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/gen/opencue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

const (
	// CallTimeout bounds every Cuebot RPC, including its retries.
	CallTimeout = 10 * time.Second
	// MaxMessageBytes is the largest message sent or received.
	MaxMessageBytes = 100 << 20
)

// serviceConfig balances calls over all configured Cuebots and retries the
// ones that never reached a server.
const serviceConfig = `{
  "loadBalancingConfig": [{"round_robin": {}}],
  "methodConfig": [{
    "name": [{"service": "job.JobInterface"}],
    "retryPolicy": {
      "maxAttempts": 4,
      "initialBackoff": "0.1s",
      "maxBackoff": "1.6s",
      "backoffMultiplier": 2,
      "retryableStatusCodes": ["UNAVAILABLE"]
    }
  }]
}`

// GRPCClient is a Client backed by Cuebot's gRPC API.
type GRPCClient struct {
	conn     *grpc.ClientConn
	jobs     pb.JobInterfaceClient
	show     string
	user     string
	pid      string
	hostname string
}

var _ Client = (*GRPCClient)(nil)

// Dial returns a client for the Cuebots in cfg. It does not wait for a
// connection; calls fail over between hosts as they become unavailable.
// Extra options are appended to the defaults.
func Dial(cfg config.Cuebot, opts ...grpc.DialOption) (*GRPCClient, error) {
	addrs := make([]resolver.Address, len(cfg.Hosts))
	for i, h := range cfg.Hosts {
		addrs[i] = resolver.Address{Addr: h}
	}
	r := manual.NewBuilderWithScheme("cuebot")
	r.InitialState(resolver.State{Addresses: addrs})

	opts = append([]grpc.DialOption{
		grpc.WithResolvers(r),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultServiceConfig(serviceConfig),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(MaxMessageBytes),
			grpc.MaxCallSendMsgSize(MaxMessageBytes),
		),
		grpc.WithChainUnaryInterceptor(timeoutInterceptor(CallTimeout)),
	}, opts...)
	conn, err := grpc.NewClient(r.Scheme()+":///cuebot", opts...)
	if err != nil {
		return nil, fmt.Errorf("cuebot client: %w", err)
	}
	hostname, _ := os.Hostname()
	return &GRPCClient{
		conn:     conn,
		jobs:     pb.NewJobInterfaceClient(conn),
		show:     cfg.Show,
		user:     cfg.User,
		pid:      strconv.Itoa(os.Getpid()),
		hostname: hostname,
	}, nil
}

// Close closes the connection to Cuebot.
func (c *GRPCClient) Close() error {
	return c.conn.Close()
}

// Launch implements Client.
func (c *GRPCClient) Launch(ctx context.Context, spec string) ([]string, error) {
	resp, err := c.jobs.LaunchSpec(ctx, &pb.JobLaunchSpecRequest{Spec: spec})
	if err != nil {
		return nil, fmt.Errorf("launch spec: %w", err)
	}
	return resp.GetNames(), nil
}

// ListRunnerJobs implements Client.
func (c *GRPCClient) ListRunnerJobs(ctx context.Context, profile string) ([]RunnerJob, error) {
	resp, err := c.jobs.GetJobs(ctx, &pb.JobGetJobsRequest{R: &pb.JobSearchCriteria{
		Shows: []string{c.show},
		Users: []string{c.user},
		Shots: []string{naming.Shot(profile)},
	}})
	if err != nil {
		return nil, fmt.Errorf("get jobs: %w", err)
	}

	var jobs []RunnerJob
	for _, j := range resp.GetJobs().GetJobs() {
		runner, err := naming.ParseJobName(c.show, c.user, j.GetName())
		if err != nil {
			continue
		}
		rj := RunnerJob{
			ID:         j.GetId(),
			Name:       j.GetName(),
			RunnerName: runner,
			State:      stateFromStats(j.GetJobStats()),
		}
		if rj.State == FrameRunning {
			if err := c.fillRunningFrame(ctx, j, &rj); err != nil {
				return nil, err
			}
		}
		jobs = append(jobs, rj)
	}
	return jobs, nil
}

// fillRunningFrame sets the frame start time of a running job, refreshing its
// state in case the frame changed since the job was listed.
func (c *GRPCClient) fillRunningFrame(ctx context.Context, j *pb.Job, rj *RunnerJob) error {
	resp, err := c.jobs.GetFrames(ctx, &pb.JobGetFramesRequest{
		Job: j,
		// Cuebot returns no frames unless a page and limit are set.
		Req: &pb.FrameSearchCriteria{Page: 1, Limit: 1},
	})
	if err != nil {
		return fmt.Errorf("get frames of %s: %w", j.GetName(), err)
	}
	frames := resp.GetFrames().GetFrames()
	if len(frames) == 0 {
		rj.State = FrameOther
		return nil
	}
	f := frames[0]
	rj.State = stateFromFrame(f.GetState())
	if rj.State == FrameRunning {
		rj.StartedAt = time.Unix(int64(f.GetStartTime()), 0)
	}
	return nil
}

// Kill implements Client. Like pycue, it identifies the caller's process and
// host to Cuebot.
func (c *GRPCClient) Kill(ctx context.Context, job RunnerJob, reason string) error {
	_, err := c.jobs.Kill(ctx, &pb.JobKillRequest{
		Job:      &pb.Job{Id: job.ID, Name: job.Name},
		Username: c.user,
		Pid:      c.pid,
		HostKill: c.hostname,
		Reason:   reason,
	})
	if err != nil {
		return fmt.Errorf("kill %s: %w", job.Name, err)
	}
	return nil
}

func stateFromStats(s *pb.JobStats) FrameState {
	switch {
	case s.GetRunningFrames() > 0:
		return FrameRunning
	case s.GetWaitingFrames() > 0:
		return FrameWaiting
	case s.GetDeadFrames() > 0:
		return FrameDead
	default:
		return FrameOther
	}
}

func stateFromFrame(s pb.FrameState) FrameState {
	switch s {
	case pb.FrameState_WAITING:
		return FrameWaiting
	case pb.FrameState_RUNNING:
		return FrameRunning
	case pb.FrameState_DEAD:
		return FrameDead
	default:
		return FrameOther
	}
}

func timeoutInterceptor(d time.Duration) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}
