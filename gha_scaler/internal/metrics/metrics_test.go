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

package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/scaler"
)

func TestGauges(t *testing.T) {
	m := New("test")
	m.SetDesired("p", 3)
	m.SetDesired("p", 5)
	m.SetInflight("p", scaler.Inflight{Waiting: 1, Running: 2, Launching: 3})

	want := `
# HELP gha_scaler_desired_runners Desired runner count of the last scale event.
# TYPE gha_scaler_desired_runners gauge
gha_scaler_desired_runners{profile="p"} 5
# HELP gha_scaler_inflight_runners Runners holding or waiting for farm resources, by state.
# TYPE gha_scaler_inflight_runners gauge
gha_scaler_inflight_runners{profile="p",state="launching"} 3
gha_scaler_inflight_runners{profile="p",state="running"} 2
gha_scaler_inflight_runners{profile="p",state="waiting"} 1
`
	if err := testutil.GatherAndCompare(m.reg, strings.NewReader(want),
		"gha_scaler_desired_runners", "gha_scaler_inflight_runners"); err != nil {
		t.Error(err)
	}
}

func TestCounters(t *testing.T) {
	m := New("test")
	m.RunnerSubmitted("p", scaler.SubmitOK)
	m.RunnerSubmitted("p", scaler.SubmitOK)
	m.RunnerSubmitted("p", scaler.SubmitJITError)
	m.RunnerKilled("p", scaler.ReasonIdle)
	m.RunnerKilled("q", scaler.ReasonOrphan)
	m.APIError(scaler.TargetCuebot, "list_jobs")
	m.APIError(scaler.TargetGitHub, "generate_jit")
	m.APIError(scaler.TargetGitHub, "generate_jit")
	m.ListenerRestarted("p", "session_conflict")
	m.OffersLost("p", 2)
	m.OffersLost("p", 1)
	m.SetHeldOffers("p", 4)

	for _, tc := range []struct {
		name string
		got  float64
		want float64
	}{
		{"submitted ok", testutil.ToFloat64(m.submitted.WithLabelValues("p", "ok")), 2},
		{"submitted jit_error", testutil.ToFloat64(m.submitted.WithLabelValues("p", "jit_error")), 1},
		{"killed idle", testutil.ToFloat64(m.killed.WithLabelValues("p", "idle")), 1},
		{"killed orphan", testutil.ToFloat64(m.killed.WithLabelValues("q", "orphan")), 1},
		{"api cuebot", testutil.ToFloat64(m.apiErrors.WithLabelValues("cuebot", "list_jobs")), 1},
		{"api github", testutil.ToFloat64(m.apiErrors.WithLabelValues("github", "generate_jit")), 2},
		{"restarts", testutil.ToFloat64(m.listenerRestarts.WithLabelValues("p", "session_conflict")), 1},
		{"offers lost", testutil.ToFloat64(m.offersLost.WithLabelValues("p")), 3},
		{"held offers", testutil.ToFloat64(m.heldOffers.WithLabelValues("p")), 4},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if n := testutil.CollectAndCount(m.submitted); n != 2 {
		t.Errorf("submitted series = %d, want 2", n)
	}
}

func TestHistograms(t *testing.T) {
	m := New("test")
	m.RunnerOnline("p", 25*time.Second)
	m.RunnerOnline("p", 2*time.Minute)
	m.JobStarted("p", 40*time.Minute)
	m.JobAcquired("p", 150*time.Second)

	h := histogram(t, m, "gha_scaler_dispatch_latency_seconds")
	if h.GetSampleCount() != 2 || h.GetSampleSum() != 145 {
		t.Errorf("dispatch latency count, sum = %d, %v, want 2, 145", h.GetSampleCount(), h.GetSampleSum())
	}
	if h := histogram(t, m, "gha_scaler_acquire_latency_seconds"); h.GetSampleCount() != 1 || h.GetSampleSum() != 150 {
		t.Errorf("acquire latency count, sum = %d, %v, want 1, 150", h.GetSampleCount(), h.GetSampleSum())
	}
	want := `
# HELP gha_scaler_job_wait_seconds Time a GitHub job waited from being queued to being assigned a runner.
# TYPE gha_scaler_job_wait_seconds histogram
gha_scaler_job_wait_seconds_bucket{profile="p",le="5"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="10"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="20"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="30"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="60"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="90"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="120"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="180"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="300"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="600"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="900"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="1200"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="1800"} 0
gha_scaler_job_wait_seconds_bucket{profile="p",le="2700"} 1
gha_scaler_job_wait_seconds_bucket{profile="p",le="3600"} 1
gha_scaler_job_wait_seconds_bucket{profile="p",le="+Inf"} 1
gha_scaler_job_wait_seconds_sum{profile="p"} 2400
gha_scaler_job_wait_seconds_count{profile="p"} 1
`
	if err := testutil.GatherAndCompare(m.reg, strings.NewReader(want), "gha_scaler_job_wait_seconds"); err != nil {
		t.Error(err)
	}

}

// histogram returns the only histogram of the family name.
func histogram(t *testing.T, m *Metrics, name string) *dto.Histogram {
	t.Helper()
	families, err := m.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == name && len(f.GetMetric()) == 1 {
			return f.GetMetric()[0].GetHistogram()
		}
	}
	t.Fatalf("no single histogram %s", name)
	return nil
}

func TestHandler(t *testing.T) {
	m := New("v1.2.3")
	m.SetDesired("p", 1)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`gha_scaler_build_info{version="v1.2.3"} 1`,
		`gha_scaler_desired_runners{profile="p"} 1`,
		"go_goroutines",
		"process_",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics output lacks %q", want)
		}
	}
}
