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

package naming

import (
	"regexp"
	"strings"
	"testing"
)

var cuebotNameRE = regexp.MustCompile(`^[\w.-]{3,}$`)

// conformJobName mirrors Cuebot's JobSpec.conformJobName, with shot already
// conformed by conformShot.
func conformJobName(t *testing.T, show, shot, user, name string) string {
	t.Helper()
	prefix := show + "-" + shot + "-" + user + "_"
	suffix := name
	if strings.HasPrefix(suffix, prefix) {
		suffix = suffix[len(prefix)-1:]
	}
	suffix = strings.ToLower(suffix)
	suffix = regexp.MustCompile(`_{2,}`).ReplaceAllString(suffix, "_")
	suffix = strings.ReplaceAll(suffix, "-", "_")
	if !cuebotNameRE.MatchString(suffix) {
		t.Fatalf("cuebot rejects job name suffix %q", suffix)
	}
	suffix = regexp.MustCompile(`^_+`).ReplaceAllString(suffix, "")
	prefix = regexp.MustCompile(`_+$`).ReplaceAllString(prefix, "")
	return strings.ToLower(prefix + "_" + suffix)
}

// conformShot mirrors Cuebot's JobSpec.conformShotName.
func conformShot(t *testing.T, name string) string {
	t.Helper()
	conformed := strings.ToLower(strings.ReplaceAll(name, "-", "_"))
	if len(name) < 3 || !cuebotNameRE.MatchString(conformed) {
		t.Fatalf("cuebot rejects shot %q", name)
	}
	return conformed
}

func TestJobNameRoundTrip(t *testing.T) {
	tests := []struct {
		show, user, profile string
	}{
		{"gha", "ci-runner", "opencue-linux-4c16g"},
		{"ci_farm", "ci_runner", "abc"},
		{"ci.test", "runner", "a-b-c"},
		{"gha", "ci-runner", strings.Repeat("a", MaxProfileLen)},
	}
	for _, tt := range tests {
		t.Run(tt.profile, func(t *testing.T) {
			runner := NewRunnerName(tt.profile)
			if len(runner) > MaxRunnerNameLen {
				t.Fatalf("runner name %q longer than %d", runner, MaxRunnerNameLen)
			}
			gotProfile, _, err := ParseRunnerName(runner)
			if err != nil || gotProfile != tt.profile {
				t.Fatalf("ParseRunnerName(%q) = %q, %v; want %q", runner, gotProfile, err, tt.profile)
			}

			job := JobName(tt.show, tt.user, runner)
			shot := conformShot(t, tt.profile)
			if shot != Shot(tt.profile) {
				t.Errorf("Shot(%q) = %q, cuebot stores %q", tt.profile, Shot(tt.profile), shot)
			}
			// Cuebot must produce the same name from the bare runner name and
			// leave our full name unchanged.
			for _, submitted := range []string{runner, job} {
				if got := conformJobName(t, tt.show, shot, tt.user, submitted); got != job {
					t.Errorf("cuebot conforms %q to %q, want %q", submitted, got, job)
				}
			}

			got, err := ParseJobName(tt.show, tt.user, job)
			if err != nil || got != runner {
				t.Errorf("ParseJobName(%q) = %q, %v; want %q", job, got, err, runner)
			}
		})
	}
}

func TestNewRunnerNameUniqueAndSorted(t *testing.T) {
	prev := ""
	for range 1000 {
		name := NewRunnerName("abc")
		if name <= prev {
			t.Fatalf("runner names not increasing: %q after %q", name, prev)
		}
		prev = name
	}
}

func TestParseRunnerNameRejects(t *testing.T) {
	const id = "01jf0000000000000000000000"
	tests := map[string]string{
		"no dash":         "abc" + id,
		"empty profile":   "-" + id,
		"short profile":   "ab-" + id,
		"bad profile":     "Abc-" + id,
		"underscore":      "a_c-" + id,
		"uppercase id":    "abc-01JF0000000000000000000000",
		"short id":        "abc-01jf",
		"invalid id char": "abc-01jf000000000000000000000u",
		"empty":           "",
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			if p, _, err := ParseRunnerName(in); err == nil {
				t.Errorf("ParseRunnerName(%q) = %q, want error", in, p)
			}
		})
	}
}

func TestParseJobNameRejects(t *testing.T) {
	const (
		show = "gha"
		user = "ci-runner"
		id   = "01jf0000000000000000000000"
	)
	tests := map[string]string{
		"other show":       "render-abc-ci-runner_abc_" + id,
		"show prefix only": "ghax-abc-ci-runner_abc_" + id,
		"other user":       "gha-abc-bob_abc_" + id,
		"user prefix":      "gha-abc-ci-runnerx_abc_" + id,
		"no shot":          "gha_abc",
		"shot mismatch":    "gha-xyz-ci-runner_abc_" + id,
		"plain render job": "gha-abc-ci-runner_comp_v001",
		"bad id":           "gha-abc-ci-runner_abc_notaulid",
		"empty suffix":     "gha-abc-ci-runner_",
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			if got, err := ParseJobName(show, user, in); err == nil {
				t.Errorf("ParseJobName(%q) = %q, want error", in, got)
			}
		})
	}
}

func TestValidateProfile(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"opencue-linux-4c16g", true},
		{"abc", true},
		{strings.Repeat("a", MaxProfileLen), true},
		{strings.Repeat("a", MaxProfileLen+1), false},
		{"ab", false},
		{"-abc", false},
		{"abc-", false},
		{"a--bc", false},
		{"ABC", false},
		{"a_bc", false},
		{"a.bc", false},
		{"a bc", false},
	}
	for _, tt := range tests {
		if err := ValidateProfile(tt.name); (err == nil) != tt.ok {
			t.Errorf("ValidateProfile(%q) = %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}

func TestValidateShow(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"gha", true},
		{"ci_farm", true},
		{"ci.farm", true},
		{"ci", false},
		{strings.Repeat("a", MaxShowLen), true},
		{strings.Repeat("a", MaxShowLen+1), false},
		{"ci-farm", false},
		{"GHA", false},
	}
	for _, tt := range tests {
		if err := ValidateShow(tt.name); (err == nil) != tt.ok {
			t.Errorf("ValidateShow(%q) = %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}

func TestValidateUser(t *testing.T) {
	tests := []struct {
		name string
		ok   bool
	}{
		{"ci-runner", true},
		{"ci_runner", true},
		{"_ci", true},
		{"root", false},
		{"ci_", false},
		{"CI", false},
		{"1ci", false},
		{"c", false},
		{strings.Repeat("a", MaxUserLen+1), false},
	}
	for _, tt := range tests {
		if err := ValidateUser(tt.name); (err == nil) != tt.ok {
			t.Errorf("ValidateUser(%q) = %v, want ok=%v", tt.name, err, tt.ok)
		}
	}
}
