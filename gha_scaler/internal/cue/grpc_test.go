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
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	pb "github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/gen/opencue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

const (
	show    = "gha"
	user    = "ci-runner"
	profile = "linux-4c"
)

// fakeJob is a job held by fakeCuebot, with its single frame.
type fakeJob struct {
	job   *pb.Job
	frame *pb.Frame
}

// fakeCuebot implements the JobInterface calls the client uses, filtering
// jobs the way Cuebot's JobSearch does.
type fakeCuebot struct {
	pb.UnimplementedJobInterfaceServer

	mu       sync.Mutex
	jobs     []fakeJob
	launched []string
	killed   []*pb.JobKillRequest
}

func (f *fakeCuebot) LaunchSpec(_ context.Context, req *pb.JobLaunchSpecRequest) (*pb.JobLaunchSpecResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.launched = append(f.launched, req.GetSpec())
	return &pb.JobLaunchSpecResponse{Names: []string{"launched_job"}}, nil
}

func (f *fakeCuebot) GetJobs(_ context.Context, req *pb.JobGetJobsRequest) (*pb.JobGetJobsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := req.GetR()
	match := func(list []string, v string) bool { return len(list) == 0 || slices.Contains(list, v) }
	seq := &pb.JobSeq{}
	for _, fj := range f.jobs {
		j := fj.job
		if match(r.GetShows(), j.GetShow()) && match(r.GetUsers(), j.GetUser()) &&
			match(r.GetShots(), j.GetShot()) &&
			(r.GetIncludeFinished() || j.GetState() == pb.JobState_PENDING) {
			seq.Jobs = append(seq.Jobs, j)
		}
	}
	return &pb.JobGetJobsResponse{Jobs: seq}, nil
}

func (f *fakeCuebot) GetFrames(_ context.Context, req *pb.JobGetFramesRequest) (*pb.JobGetFramesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.GetReq().GetLimit() <= 0 {
		return &pb.JobGetFramesResponse{Frames: &pb.FrameSeq{}}, nil
	}
	for _, fj := range f.jobs {
		if fj.job.GetId() == req.GetJob().GetId() {
			return &pb.JobGetFramesResponse{Frames: &pb.FrameSeq{Frames: []*pb.Frame{fj.frame}}}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "Job not found")
}

func (f *fakeCuebot) Kill(_ context.Context, req *pb.JobKillRequest) (*pb.JobKillResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, req)
	return &pb.JobKillResponse{}, nil
}

// newTestClient serves fake on an in-memory listener reachable as host "up".
// Dialing any other host fails.
func newTestClient(t *testing.T, fake *fakeCuebot, hosts ...string) *GRPCClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	pb.RegisterJobInterfaceServer(srv, fake)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	dialer := func(ctx context.Context, addr string) (net.Conn, error) {
		if host, _, _ := net.SplitHostPort(addr); host != "up" {
			return nil, errors.New("connection refused")
		}
		return lis.DialContext(ctx)
	}
	if len(hosts) == 0 {
		hosts = []string{"up:8443"}
	}
	c, err := Dial(config.Cuebot{Hosts: hosts, Show: show, User: user}, grpc.WithContextDialer(dialer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func runnerJob(id, runnerName string, state pb.JobState, stats *pb.JobStats, frame *pb.Frame) fakeJob {
	p, _, _ := naming.ParseRunnerName(runnerName)
	return fakeJob{
		job: &pb.Job{
			Id: id, Name: naming.JobName(show, user, runnerName),
			Show: show, User: user, Shot: naming.Shot(p),
			State: state, JobStats: stats,
		},
		frame: frame,
	}
}

func TestLaunch(t *testing.T) {
	fake := &fakeCuebot{}
	c := newTestClient(t, fake)
	names, err := c.Launch(t.Context(), "<spec/>")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(names, []string{"launched_job"}) || !slices.Equal(fake.launched, []string{"<spec/>"}) {
		t.Errorf("names = %v, launched = %v", names, fake.launched)
	}
}

func TestListRunnerJobs(t *testing.T) {
	waiting := naming.NewRunnerName(profile)
	running := naming.NewRunnerName(profile)
	dead := naming.NewRunnerName(profile)
	finished := naming.NewRunnerName(profile)
	other := naming.NewRunnerName("linux-16c")
	started := time.Unix(1_700_000_000, 0)

	foreign := runnerJob("foreign", waiting, pb.JobState_PENDING, &pb.JobStats{WaitingFrames: 1}, nil)
	foreign.job.Name = show + "-" + naming.Shot(profile) + "-" + user + "_hand_made"

	fake := &fakeCuebot{jobs: []fakeJob{
		runnerJob("w", waiting, pb.JobState_PENDING, &pb.JobStats{WaitingFrames: 1}, nil),
		runnerJob("r", running, pb.JobState_PENDING, &pb.JobStats{RunningFrames: 1},
			&pb.Frame{State: pb.FrameState_RUNNING, StartTime: int32(started.Unix())}),
		runnerJob("d", dead, pb.JobState_PENDING, &pb.JobStats{DeadFrames: 1}, nil),
		runnerJob("f", finished, pb.JobState_FINISHED, &pb.JobStats{SucceededFrames: 1}, nil),
		runnerJob("o", other, pb.JobState_PENDING, &pb.JobStats{WaitingFrames: 1}, nil),
		foreign,
	}}
	c := newTestClient(t, fake)

	got, err := c.ListRunnerJobs(t.Context(), profile)
	if err != nil {
		t.Fatal(err)
	}
	want := []RunnerJob{
		{ID: "w", Name: naming.JobName(show, user, waiting), RunnerName: waiting, State: FrameWaiting},
		{ID: "r", Name: naming.JobName(show, user, running), RunnerName: running, State: FrameRunning, StartedAt: started},
		{ID: "d", Name: naming.JobName(show, user, dead), RunnerName: dead, State: FrameDead},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ListRunnerJobs:\n got %+v\nwant %+v", got, want)
	}
}

func TestListRunnerJobsFrameMovedOn(t *testing.T) {
	name := naming.NewRunnerName(profile)
	fake := &fakeCuebot{jobs: []fakeJob{
		runnerJob("r", name, pb.JobState_PENDING, &pb.JobStats{RunningFrames: 1},
			&pb.Frame{State: pb.FrameState_DEAD, StartTime: 1}),
	}}
	got, err := newTestClient(t, fake).ListRunnerJobs(t.Context(), profile)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != FrameDead || !got[0].StartedAt.IsZero() {
		t.Errorf("got %+v, want one dead job without start time", got)
	}
}

func TestKill(t *testing.T) {
	fake := &fakeCuebot{}
	c := newTestClient(t, fake)
	job := RunnerJob{ID: "job-id", Name: "job-name"}
	if err := c.Kill(t.Context(), job, "surplus"); err != nil {
		t.Fatal(err)
	}
	hostname, _ := os.Hostname()
	want := &pb.JobKillRequest{
		Job:      &pb.Job{Id: "job-id", Name: "job-name"},
		Username: user,
		Pid:      strconv.Itoa(os.Getpid()),
		HostKill: hostname,
		Reason:   "surplus",
	}
	if len(fake.killed) != 1 || !proto.Equal(fake.killed[0], want) {
		t.Errorf("kill requests = %v, want [%v]", fake.killed, want)
	}
}

func TestFailover(t *testing.T) {
	c := newTestClient(t, &fakeCuebot{}, "down:8443", "up:8443")
	for range 3 {
		if _, err := c.ListRunnerJobs(t.Context(), profile); err != nil {
			t.Fatalf("with one host down: %v", err)
		}
	}
}
