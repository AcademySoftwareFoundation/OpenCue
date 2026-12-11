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

// Package config loads and validates the cue-gha-scaler YAML configuration.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

// DefaultListen is the metrics and health listen address when server.listen is unset.
const DefaultListen = ":9090"

// Config is the full scaler configuration.
type Config struct {
	GitHub GitHub `yaml:"github"`
	Cuebot Cuebot `yaml:"cuebot"`
	// Defaults applies to every profile field the profile leaves unset.
	Defaults RunnerSettings `yaml:"defaults"`
	Profiles []Profile      `yaml:"profiles"`
	Server   Server         `yaml:"server"`
}

// GitHub configures access to the GitHub organization hosting the scale sets.
type GitHub struct {
	// URL is the organization URL, e.g. https://github.example.com/my-org.
	URL         string    `yaml:"url"`
	App         GitHubApp `yaml:"app"`
	RunnerGroup string    `yaml:"runnerGroup"`
	// CAFile is an optional PEM bundle of extra CAs trusted for GitHub, on top
	// of the system roots.
	CAFile string `yaml:"caFile"`
}

// GitHubApp holds the GitHub App credentials used to manage runners.
type GitHubApp struct {
	ClientID       string `yaml:"clientID"`
	InstallationID int64  `yaml:"installationID"`
	PrivateKeyFile string `yaml:"privateKeyFile"`
}

// Cuebot configures the Cuebot connection and the identity of runner jobs.
type Cuebot struct {
	// Hosts are Cuebot gRPC addresses as host:port.
	Hosts    []string `yaml:"hosts"`
	Facility string   `yaml:"facility"`
	Show     string   `yaml:"show"`
	User     string   `yaml:"user"`
	UID      int      `yaml:"uid"`
}

// RunnerSettings are the per-profile settings that can be inherited from defaults.
type RunnerSettings struct {
	// Entrypoint is the frame command that launches the runner.
	Entrypoint string `yaml:"entrypoint"`
	// Tags are OpenCue host tags the runner layer requires.
	Tags []string `yaml:"tags"`
	// Timeout is the OpenCue layer timeout, in whole minutes.
	Timeout time.Duration `yaml:"timeout"`
	// TimeoutLLU is the OpenCue layer last-log-update timeout, in whole minutes.
	TimeoutLLU time.Duration `yaml:"timeoutLLU"`
	// StartupTimeout bounds how long a running frame may take for its runner to come online.
	StartupTimeout time.Duration `yaml:"startupTimeout"`
	// IdleTimeout bounds how long an online runner may sit idle while over demand.
	IdleTimeout time.Duration `yaml:"idleTimeout"`
	// MaxSubmitPerTick caps the jobs submitted per scale event.
	MaxSubmitPerTick int `yaml:"maxSubmitPerTick"`
	// OverflowAfter, when set, makes the profile overflow capacity: it holds
	// job offers instead of acquiring them, launches a runner for an offer
	// still queued after OverflowAfter, and acquires it only once a runner is
	// online and idle. Zero acquires every offer immediately.
	OverflowAfter time.Duration `yaml:"overflowAfter"`
}

// Profile is a runner resource shape, backed by one GitHub scale set.
type Profile struct {
	// Name is the scale set name, used as runs-on label and OpenCue shot.
	Name string `yaml:"name"`
	// Labels are extra scale set labels on top of Name, e.g. self-hosted.
	Labels     []string `yaml:"labels"`
	Cores      int      `yaml:"cores"`
	Memory     Memory   `yaml:"memory"`
	GPUs       int      `yaml:"gpus"`
	MaxRunners int      `yaml:"maxRunners"`

	RunnerSettings `yaml:",inline"`
}

// Server configures the metrics and health HTTP listener.
type Server struct {
	Listen string `yaml:"listen"`
}

// Load reads, defaults and validates the configuration at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cfg, err := parse(data)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

func parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = DefaultListen
	}
	d := c.Defaults
	for i := range c.Profiles {
		p := &c.Profiles[i].RunnerSettings
		setDefault(&p.Entrypoint, d.Entrypoint)
		setDefault(&p.Timeout, d.Timeout)
		setDefault(&p.TimeoutLLU, d.TimeoutLLU)
		setDefault(&p.StartupTimeout, d.StartupTimeout)
		setDefault(&p.IdleTimeout, d.IdleTimeout)
		setDefault(&p.MaxSubmitPerTick, d.MaxSubmitPerTick)
		setDefault(&p.OverflowAfter, d.OverflowAfter)
		// An explicit empty list ("tags: []") clears the default tags.
		if p.Tags == nil {
			p.Tags = d.Tags
		}
	}
}

func setDefault[T comparable](v *T, def T) {
	var zero T
	if *v == zero {
		*v = def
	}
}

// tagRE matches the host tags Cuebot accepts in a layer.
var tagRE = regexp.MustCompile(`^[\w.-]{3,}$`)

// Validate reports every problem in the configuration, joined into one error.
// It expects defaults to have been applied.
func (c *Config) Validate() error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if !isOrgURL(c.GitHub.URL) {
		fail("github.url: %q must be an http(s) organization URL like https://host/org", c.GitHub.URL)
	}
	if c.GitHub.App.ClientID == "" {
		fail("github.app.clientID: required")
	}
	if c.GitHub.App.InstallationID <= 0 {
		fail("github.app.installationID: must be positive")
	}
	if c.GitHub.App.PrivateKeyFile == "" {
		fail("github.app.privateKeyFile: required")
	}
	if c.GitHub.RunnerGroup == "" {
		fail("github.runnerGroup: required")
	}
	if c.GitHub.CAFile != "" && strings.TrimSpace(c.GitHub.CAFile) == "" {
		fail("github.caFile: must be a path when set")
	}

	if len(c.Cuebot.Hosts) == 0 {
		fail("cuebot.hosts: at least one host required")
	}
	for i, h := range c.Cuebot.Hosts {
		if err := validateAddr(h, true); err != nil {
			fail("cuebot.hosts[%d]: %w", i, err)
		}
	}
	if c.Cuebot.Facility == "" {
		fail("cuebot.facility: required")
	}
	if err := naming.ValidateShow(c.Cuebot.Show); err != nil {
		fail("cuebot.show: %w", err)
	}
	if err := naming.ValidateUser(c.Cuebot.User); err != nil {
		fail("cuebot.user: %w", err)
	}
	if c.Cuebot.UID <= 0 {
		fail("cuebot.uid: must be positive (jobs cannot run as root)")
	}

	if len(c.Profiles) == 0 {
		fail("profiles: at least one profile required")
	}
	seen := make(map[string]bool)
	labelSets := make(map[string]string)
	for i, p := range c.Profiles {
		field := fmt.Sprintf("profiles[%d] (%s)", i, p.Name)
		if err := naming.ValidateProfile(p.Name); err != nil {
			fail("%s: %w", field, err)
		}
		if seen[p.Name] {
			fail("%s: duplicate profile name", field)
		}
		seen[p.Name] = true
		if len(p.Labels) > 0 {
			key := strings.Join(normalizeLabels(p.Labels), ",")
			if other, ok := labelSets[key]; ok {
				fail("%s: same labels as profile %s", field, other)
			}
			labelSets[key] = p.Name
		}
		for _, err := range p.validate() {
			errs = append(errs, fmt.Errorf("%s: %w", field, err))
		}
	}

	if err := validateAddr(c.Server.Listen, false); err != nil {
		fail("server.listen: %w", err)
	}
	return errors.Join(errs...)
}

func (p *Profile) validate() []error {
	var errs []error
	fail := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}
	if p.Cores <= 0 {
		fail("cores: must be positive")
	}
	if p.Memory <= 0 {
		fail("memory: must be positive")
	}
	if p.MaxRunners <= 0 {
		fail("maxRunners: must be positive")
	}
	if p.GPUs < 0 {
		fail("gpus: must not be negative")
	}
	seen := map[string]bool{p.Name: true}
	for _, l := range normalizeLabels(p.Labels) {
		switch {
		case !labelRE.MatchString(l):
			fail("labels: %q must be non-empty without spaces or commas", l)
		case seen[l]:
			fail("labels: %q is repeated or the profile name", l)
		}
		seen[l] = true
	}
	if p.Entrypoint == "" {
		fail("entrypoint: required")
	}
	for _, t := range p.Tags {
		if !tagRE.MatchString(t) {
			fail("tags: %q must be at least 3 alphanumerics, underscores, periods or dashes", t)
		}
	}
	if p.Timeout <= 0 || p.Timeout%time.Minute != 0 {
		fail("timeout: %v must be a positive whole number of minutes", p.Timeout)
	}
	if p.TimeoutLLU <= 0 || p.TimeoutLLU%time.Minute != 0 {
		fail("timeoutLLU: %v must be a positive whole number of minutes", p.TimeoutLLU)
	}
	// Both must fire before the OpenCue layer timeout to have any effect.
	if p.StartupTimeout <= 0 || p.StartupTimeout >= p.Timeout {
		fail("startupTimeout: %v must be positive and less than timeout (%v)", p.StartupTimeout, p.Timeout)
	}
	if p.IdleTimeout <= 0 || p.IdleTimeout >= p.Timeout {
		fail("idleTimeout: %v must be positive and less than timeout (%v)", p.IdleTimeout, p.Timeout)
	}
	if p.MaxSubmitPerTick <= 0 {
		fail("maxSubmitPerTick: must be positive")
	}
	if p.OverflowAfter < 0 {
		fail("overflowAfter: must not be negative")
	}
	return errs
}

// labelRE matches the runner labels the scaler accepts.
var labelRE = regexp.MustCompile(`^[^\s,]+$`)

// ScaleSetLabels returns the labels of the profile's scale set: its name,
// then Labels.
func (p *Profile) ScaleSetLabels() []string {
	return append([]string{p.Name}, p.Labels...)
}

// normalizeLabels returns labels lowercased and sorted. GitHub matches labels
// case-insensitively.
func normalizeLabels(labels []string) []string {
	out := make([]string, len(labels))
	for i, l := range labels {
		out[i] = strings.ToLower(l)
	}
	slices.Sort(out)
	return out
}

// Route returns the name of the profile a job requesting labels belongs to:
// of the profiles whose scale set labels include every requested label, the
// one with the fewest labels, the first listed on a tie. It reports false if
// no profile covers the request.
func Route(profiles []Profile, labels []string) (string, bool) {
	best, bestLen := -1, 0
	for i := range profiles {
		have := normalizeLabels(profiles[i].ScaleSetLabels())
		covers := true
		for _, l := range labels {
			if _, found := slices.BinarySearch(have, strings.ToLower(l)); !found {
				covers = false
				break
			}
		}
		if covers && (best < 0 || len(have) < bestLen) {
			best, bestLen = i, len(have)
		}
	}
	if best < 0 {
		return "", false
	}
	return profiles[best].Name, true
}

// isOrgURL reports whether s is an http(s) URL whose path is a single
// organization segment, optionally followed by a slash.
func isOrgURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return false
	}
	org := strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/")
	return org != "" && !strings.Contains(org, "/")
}

// validateAddr checks a host:port address; the host may be empty for listen addresses.
func validateAddr(addr string, needHost bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if needHost && host == "" {
		return fmt.Errorf("%q: missing host", addr)
	}
	if port == "" {
		return fmt.Errorf("%q: missing port", addr)
	}
	return nil
}
