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

package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const validYAML = `
github:
  url: https://github.example.com/org
  app: {clientID: Iv1.abc, installationID: 1, privateKeyFile: /key.pem}
  runnerGroup: farm-ci
cuebot:
  hosts: [cuebot:8443]
  facility: local
  show: gha
  user: ci-runner
  uid: 6100
defaults:
  entrypoint: /entrypoint.sh
  tags: [gha]
  timeout: 60m
  timeoutLLU: 20m
  startupTimeout: 10m
  idleTimeout: 5m
  maxSubmitPerTick: 10
profiles:
  - {name: small-4c16g, cores: 4, memory: 16Gi, maxRunners: 40}
`

func mustParse(t *testing.T, data string) *Config {
	t.Helper()
	cfg, err := parse([]byte(data))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

func TestLoadExample(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "config.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Profiles) != 3 {
		t.Fatalf("got %d profiles, want 3", len(cfg.Profiles))
	}
	gpu := cfg.Profiles[2]
	if gpu.GPUs != 2 || gpu.OverflowAfter != 2*time.Minute || gpu.Memory != 32*GiB ||
		!reflect.DeepEqual(gpu.ScaleSetLabels(), []string{"opencue-overflow-gpu", "self-hosted", "gpu"}) {
		t.Errorf("unexpected profile %+v", gpu)
	}
	if cfg.Server.Listen != ":9090" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
}

func TestRoute(t *testing.T) {
	profiles := []Profile{
		{Name: "by-name"},
		{Name: "overflow-gpu", Labels: []string{"self-hosted", "gpu"}},
		{Name: "overflow", Labels: []string{"self-hosted"}},
		{Name: "overflow-highmem", Labels: []string{"self-hosted", "highmem"}},
	}
	tests := []struct {
		labels []string
		want   string
	}{
		{[]string{"self-hosted"}, "overflow"},
		{[]string{"Self-Hosted"}, "overflow"},
		{[]string{"self-hosted", "gpu"}, "overflow-gpu"},
		{[]string{"self-hosted", "highmem"}, "overflow-highmem"},
		{[]string{"by-name"}, "by-name"},
		{[]string{"self-hosted", "overflow-gpu"}, "overflow-gpu"},
		{[]string{"self-hosted", "gpu", "highmem"}, ""},
		{[]string{"linux"}, ""},
	}
	for _, tt := range tests {
		got, ok := Route(profiles, tt.labels)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("Route(%v) = %q, %v; want %q", tt.labels, got, ok, tt.want)
		}
	}
	// Without a plain profile, a plain job goes to the first covering profile.
	if got, _ := Route(profiles[1:2], []string{"self-hosted"}); got != "overflow-gpu" {
		t.Errorf("Route without plain profile = %q, want overflow-gpu", got)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("missing file: want error")
	}
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte("github: {url: x}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("invalid config: got %v, want error naming %s", err, path)
	}
}

func TestDefaultsMerge(t *testing.T) {
	cfg := mustParse(t, validYAML+`
  - name: override-all
    cores: 1
    memory: 512Mi
    maxRunners: 1
    entrypoint: /other.sh
    tags: [big, gpu]
    timeout: 120m
    timeoutLLU: 30m
    startupTimeout: 1m
    idleTimeout: 30s
    maxSubmitPerTick: 2
    overflowAfter: 2m
  - {name: no-tags, cores: 1, memory: 1Gi, maxRunners: 1, tags: []}
server: {listen: "127.0.0.1:8080"}
`)
	inherited := RunnerSettings{
		Entrypoint: "/entrypoint.sh", Tags: []string{"gha"},
		Timeout: 60 * time.Minute, TimeoutLLU: 20 * time.Minute,
		StartupTimeout: 10 * time.Minute, IdleTimeout: 5 * time.Minute, MaxSubmitPerTick: 10,
	}
	overridden := RunnerSettings{
		Entrypoint: "/other.sh", Tags: []string{"big", "gpu"},
		Timeout: 120 * time.Minute, TimeoutLLU: 30 * time.Minute,
		StartupTimeout: time.Minute, IdleTimeout: 30 * time.Second, MaxSubmitPerTick: 2,
		OverflowAfter: 2 * time.Minute,
	}
	noTags := inherited
	noTags.Tags = []string{}

	want := []RunnerSettings{inherited, overridden, noTags}
	for i, w := range want {
		if got := cfg.Profiles[i].RunnerSettings; !reflect.DeepEqual(got, w) {
			t.Errorf("profile %s:\n got %+v\nwant %+v", cfg.Profiles[i].Name, got, w)
		}
	}
	if cfg.Server.Listen != "127.0.0.1:8080" {
		t.Errorf("listen = %q", cfg.Server.Listen)
	}
}

func TestDefaultListen(t *testing.T) {
	if got := mustParse(t, validYAML).Server.Listen; got != DefaultListen {
		t.Errorf("listen = %q, want %q", got, DefaultListen)
	}
}

func TestDecodeErrors(t *testing.T) {
	tests := map[string]string{
		"unknown field":     validYAML + "extra: 1\n",
		"typo in profile":   validYAML + "  - {name: abc, coers: 4}\n",
		"bad duration":      strings.Replace(validYAML, "timeout: 60m", "timeout: 1hour", 1),
		"integer duration":  strings.Replace(validYAML, "timeout: 60m", "timeout: 60", 1),
		"bad memory":        strings.Replace(validYAML, "16Gi", "16GB", 1),
		"memory no suffix":  strings.Replace(validYAML, "16Gi", "16", 1),
		"not a mapping":     "- a\n",
		"wrong scalar type": strings.Replace(validYAML, "uid: 6100", "uid: abc", 1),
	}
	for name, data := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := parse([]byte(data)); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"github url missing", func(c *Config) { c.GitHub.URL = "" }, "github.url"},
		{"github url scheme", func(c *Config) { c.GitHub.URL = "ftp://h/org" }, "github.url"},
		{"github url no org", func(c *Config) { c.GitHub.URL = "https://h/" }, "github.url"},
		{"github url no path", func(c *Config) { c.GitHub.URL = "https://h" }, "github.url"},
		{"github url repo", func(c *Config) { c.GitHub.URL = "https://h/org/repo" }, "github.url"},
		{"github url empty segment", func(c *Config) { c.GitHub.URL = "https://h//org" }, "github.url"},
		{"client id", func(c *Config) { c.GitHub.App.ClientID = "" }, "github.app.clientID"},
		{"installation id", func(c *Config) { c.GitHub.App.InstallationID = 0 }, "github.app.installationID"},
		{"private key", func(c *Config) { c.GitHub.App.PrivateKeyFile = "" }, "github.app.privateKeyFile"},
		{"runner group", func(c *Config) { c.GitHub.RunnerGroup = "" }, "github.runnerGroup"},
		{"blank CA file", func(c *Config) { c.GitHub.CAFile = " " }, "github.caFile"},
		{"no hosts", func(c *Config) { c.Cuebot.Hosts = nil }, "cuebot.hosts"},
		{"host no port", func(c *Config) { c.Cuebot.Hosts = []string{"cuebot"} }, "cuebot.hosts[0]"},
		{"host empty", func(c *Config) { c.Cuebot.Hosts = []string{":8443"} }, "cuebot.hosts[0]"},
		{"facility", func(c *Config) { c.Cuebot.Facility = "" }, "cuebot.facility"},
		{"show too short", func(c *Config) { c.Cuebot.Show = "ci" }, "cuebot.show"},
		{"show dash", func(c *Config) { c.Cuebot.Show = "ci-gha" }, "cuebot.show"},
		{"user root", func(c *Config) { c.Cuebot.User = "root" }, "cuebot.user"},
		{"user empty", func(c *Config) { c.Cuebot.User = "" }, "cuebot.user"},
		{"uid root", func(c *Config) { c.Cuebot.UID = 0 }, "cuebot.uid"},
		{"no profiles", func(c *Config) { c.Profiles = nil }, "profiles: at least one"},
		{"profile name", func(c *Config) { c.Profiles[0].Name = "Bad_Name" }, "profiles[0] (Bad_Name): profile name"},
		{"duplicate profile", func(c *Config) { c.Profiles = append(c.Profiles, c.Profiles[0]) }, "profiles[1] (small-4c16g): duplicate"},
		{"cores", func(c *Config) { c.Profiles[0].Cores = 0 }, "cores"},
		{"memory", func(c *Config) { c.Profiles[0].Memory = 0 }, "memory"},
		{"max runners", func(c *Config) { c.Profiles[0].MaxRunners = -1 }, "maxRunners"},
		{"gpus", func(c *Config) { c.Profiles[0].GPUs = -1 }, "gpus"},
		{"empty label", func(c *Config) { c.Profiles[0].Labels = []string{""} }, "labels"},
		{"label with comma", func(c *Config) { c.Profiles[0].Labels = []string{"a,b"} }, "labels"},
		{"repeated label", func(c *Config) { c.Profiles[0].Labels = []string{"gpu", "GPU"} }, "repeated"},
		{"label is the name", func(c *Config) { c.Profiles[0].Labels = []string{"small-4c16g"} }, "repeated"},
		{"same label set", func(c *Config) {
			c.Profiles[0].Labels = []string{"self-hosted", "gpu"}
			other := c.Profiles[0]
			other.Name, other.Labels = "other", []string{"GPU", "self-hosted"}
			c.Profiles = append(c.Profiles, other)
		}, "profiles[1] (other): same labels as profile small-4c16g"},
		{"overflowAfter", func(c *Config) { c.Profiles[0].OverflowAfter = -time.Second }, "overflowAfter"},
		{"entrypoint", func(c *Config) { c.Profiles[0].Entrypoint = "" }, "entrypoint"},
		{"tag too short", func(c *Config) { c.Profiles[0].Tags = []string{"ci"} }, "tags"},
		{"tag with pipe", func(c *Config) { c.Profiles[0].Tags = []string{"gha|big"} }, "tags"},
		{"timeout zero", func(c *Config) { c.Profiles[0].Timeout = 0 }, "timeout:"},
		{"timeout seconds", func(c *Config) { c.Profiles[0].Timeout = 90 * time.Second }, "timeout:"},
		{"timeoutLLU zero", func(c *Config) { c.Profiles[0].TimeoutLLU = 0 }, "timeoutLLU"},
		{"timeoutLLU seconds", func(c *Config) { c.Profiles[0].TimeoutLLU = time.Minute + time.Second }, "timeoutLLU"},
		{"startup timeout", func(c *Config) { c.Profiles[0].StartupTimeout = 0 }, "startupTimeout"},
		{"idle timeout", func(c *Config) { c.Profiles[0].IdleTimeout = -time.Second }, "idleTimeout"},
		{"startup timeout not below timeout", func(c *Config) { c.Profiles[0].StartupTimeout = c.Profiles[0].Timeout }, "startupTimeout"},
		{"idle timeout above timeout", func(c *Config) { c.Profiles[0].IdleTimeout = 2 * c.Profiles[0].Timeout }, "idleTimeout"},
		{"max submit", func(c *Config) { c.Profiles[0].MaxSubmitPerTick = 0 }, "maxSubmitPerTick"},
		{"listen", func(c *Config) { c.Server.Listen = "9090" }, "server.listen"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mustParse(t, validYAML)
			tt.mutate(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate() = %v, want error containing %q", err, tt.want)
			}
		})
	}
}

func TestValidateOrgURL(t *testing.T) {
	for _, u := range []string{"https://h/org", "https://h/org/", "http://h:8080/org"} {
		cfg := mustParse(t, validYAML)
		cfg.GitHub.URL = u
		if err := cfg.Validate(); err != nil {
			t.Errorf("url %q: %v", u, err)
		}
	}
}

func TestValidateJoinsAllErrors(t *testing.T) {
	_, err := parse([]byte("profiles: [{name: x}]\n"))
	if err == nil {
		t.Fatal("want error")
	}
	for _, want := range []string{"github.url", "cuebot.hosts", "cuebot.show", "profile name", "cores", "timeout:"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q:\n%v", want, err)
		}
	}
	if n := len(strings.Split(err.Error(), "\n")); n < 10 {
		t.Errorf("got %d errors, want all of them:\n%v", n, err)
	}
}
