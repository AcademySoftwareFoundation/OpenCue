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

// Package metrics exports the scaler's Prometheus metrics.
package metrics

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/scaler"
)

const namespace = "gha_scaler"

// Metrics is a scaler.Observer that records to its own Prometheus registry,
// along with the Go runtime and process collectors.
type Metrics struct {
	reg              *prometheus.Registry
	desired          *prometheus.GaugeVec
	inflight         *prometheus.GaugeVec
	submitted        *prometheus.CounterVec
	killed           *prometheus.CounterVec
	dispatchLatency  *prometheus.HistogramVec
	jobWait          *prometheus.HistogramVec
	heldOffers       *prometheus.GaugeVec
	offersLost       *prometheus.CounterVec
	acquireLatency   *prometheus.HistogramVec
	apiErrors        *prometheus.CounterVec
	listenerRestarts *prometheus.CounterVec
}

var _ scaler.Observer = (*Metrics)(nil)

// New returns Metrics with a fresh registry. version is exported as the
// version label of gha_scaler_build_info.
func New(version string) *Metrics {
	m := &Metrics{
		reg: prometheus.NewRegistry(),
		desired: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "desired_runners",
			Help:      "Desired runner count of the last scale event.",
		}, []string{"profile"}),
		inflight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "inflight_runners",
			Help:      "Runners holding or waiting for farm resources, by state.",
		}, []string{"profile", "state"}),
		submitted: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "runners_submitted_total",
			Help:      "Runner submission attempts, by result.",
		}, []string{"profile", "result"}),
		killed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "runners_killed_total",
			Help:      "Runner jobs killed, or orphan registrations removed, by reason.",
		}, []string{"profile", "reason"}),
		dispatchLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "dispatch_latency_seconds",
			Help:      "Time from creating a runner to first seeing it online.",
			Buckets:   []float64{10, 20, 30, 45, 60, 90, 120, 180, 300, 450, 600, 900, 1200, 1800},
		}, []string{"profile"}),
		jobWait: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "job_wait_seconds",
			Help:      "Time a GitHub job waited from being queued to being assigned a runner.",
			Buckets:   []float64{5, 10, 20, 30, 60, 90, 120, 180, 300, 600, 900, 1200, 1800, 2700, 3600},
		}, []string{"profile"}),
		heldOffers: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Namespace: namespace,
			Name:      "held_offers",
			Help:      "Job offers an overflow profile holds without having acquired them.",
		}, []string{"profile"}),
		offersLost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "offers_lost_total",
			Help:      "Held job offers another runner took before the profile acquired them.",
		}, []string{"profile"}),
		acquireLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Namespace: namespace,
			Name:      "acquire_latency_seconds",
			Help:      "Time a GitHub job was queued before the profile acquired it.",
			Buckets:   []float64{1, 5, 10, 30, 60, 90, 120, 180, 300, 600, 900, 1200, 1800, 2700, 3600},
		}, []string{"profile"}),
		apiErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "api_errors_total",
			Help:      "Failed calls to GitHub or Cuebot, by target and operation.",
		}, []string{"target", "op"}),
		listenerRestarts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: namespace,
			Name:      "listener_restarts_total",
			Help:      "Scale set listener restarts, by reason (error|session_conflict).",
		}, []string{"profile", "reason"}),
	}
	buildInfo := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace:   namespace,
		Name:        "build_info",
		Help:        "Always 1; labeled with the scaler version.",
		ConstLabels: prometheus.Labels{"version": version},
	})
	buildInfo.Set(1)
	m.reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		buildInfo,
		m.desired, m.inflight, m.submitted, m.killed,
		m.dispatchLatency, m.jobWait, m.heldOffers, m.offersLost, m.acquireLatency,
		m.apiErrors, m.listenerRestarts,
	)
	return m
}

// Handler returns an HTTP handler serving the registry in the Prometheus
// exposition format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.reg, promhttp.HandlerOpts{Registry: m.reg})
}

// SetDesired implements scaler.Observer.
func (m *Metrics) SetDesired(profile string, n int) {
	m.desired.WithLabelValues(profile).Set(float64(n))
}

// SetInflight implements scaler.Observer.
func (m *Metrics) SetInflight(profile string, n scaler.Inflight) {
	m.inflight.WithLabelValues(profile, "waiting").Set(float64(n.Waiting))
	m.inflight.WithLabelValues(profile, "running").Set(float64(n.Running))
	m.inflight.WithLabelValues(profile, "launching").Set(float64(n.Launching))
}

// RunnerSubmitted implements scaler.Observer.
func (m *Metrics) RunnerSubmitted(profile string, result scaler.SubmitResult) {
	m.submitted.WithLabelValues(profile, string(result)).Inc()
}

// RunnerKilled implements scaler.Observer.
func (m *Metrics) RunnerKilled(profile string, reason scaler.KillReason) {
	m.killed.WithLabelValues(profile, string(reason)).Inc()
}

// RunnerOnline implements scaler.Observer.
func (m *Metrics) RunnerOnline(profile string, sinceSubmit time.Duration) {
	m.dispatchLatency.WithLabelValues(profile).Observe(sinceSubmit.Seconds())
}

// JobStarted implements scaler.Observer.
func (m *Metrics) JobStarted(profile string, wait time.Duration) {
	m.jobWait.WithLabelValues(profile).Observe(wait.Seconds())
}

// SetHeldOffers implements scaler.Observer.
func (m *Metrics) SetHeldOffers(profile string, n int) {
	m.heldOffers.WithLabelValues(profile).Set(float64(n))
}

// OffersLost implements scaler.Observer.
func (m *Metrics) OffersLost(profile string, n int) {
	m.offersLost.WithLabelValues(profile).Add(float64(n))
}

// JobAcquired implements scaler.Observer.
func (m *Metrics) JobAcquired(profile string, wait time.Duration) {
	m.acquireLatency.WithLabelValues(profile).Observe(wait.Seconds())
}

// APIError implements scaler.Observer.
func (m *Metrics) APIError(target scaler.Target, op string) {
	m.apiErrors.WithLabelValues(string(target), op).Inc()
}

// ListenerRestarted counts a restart of profile's listener for reason.
func (m *Metrics) ListenerRestarted(profile, reason string) {
	m.listenerRestarts.WithLabelValues(profile, reason).Inc()
}
