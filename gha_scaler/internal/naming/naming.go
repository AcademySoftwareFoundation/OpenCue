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

// Package naming encodes and parses GitHub runner names and the OpenCue job
// names that carry them, so the scaler can rebuild its state from Cuebot alone.
//
// A runner name is "<profile>-<ulid>" with a lowercase ULID. The runner's
// OpenCue job is named the way Cuebot conforms it on launch
// (JobSpec.conformJobName): "<show>-<shot>-<user>_<suffix>", where shot is the
// profile and suffix is the runner name, both with "-" replaced by "_".
// Profiles never contain "_", so the mapping back to the runner name is exact.
package naming

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/oklog/ulid/v2"
)

const (
	// MaxRunnerNameLen is a conservative cap on runner name length, kept short
	// enough for GitHub runner names.
	MaxRunnerNameLen = 64
	// MaxProfileLen leaves room in a runner name for the "-<ulid>" suffix.
	MaxProfileLen = MaxRunnerNameLen - 1 - ulid.EncodedSize
	// MinNameLen is Cuebot's minimum length for shot, show and tag names.
	MinNameLen = 3
	// MaxShowLen is the width of Cuebot's show.str_name column.
	MaxShowLen = 512
	// MaxUserLen is the width of Cuebot's job.str_user column.
	MaxUserLen = 32
)

var (
	// Consecutive dashes would be collapsed by Cuebot once a job name is resubmitted.
	profileRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	showRE    = regexp.MustCompile(`^[a-z0-9_.]+$`)
	// A trailing "_" would be stripped from the job-name prefix by Cuebot.
	userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]*[a-z0-9-]$`)
)

// ValidateProfile reports whether name can be used both as a GitHub scale set
// name (the runs-on label) and as an OpenCue shot.
func ValidateProfile(name string) error {
	switch {
	case len(name) < MinNameLen || len(name) > MaxProfileLen:
		return fmt.Errorf("profile name %q must be %d to %d characters", name, MinNameLen, MaxProfileLen)
	case !profileRE.MatchString(name):
		return fmt.Errorf("profile name %q must be lowercase alphanumeric words separated by single dashes", name)
	}
	return nil
}

// ValidateShow reports whether name is a show name as Cuebot stores it.
func ValidateShow(name string) error {
	if len(name) < MinNameLen || len(name) > MaxShowLen || !showRE.MatchString(name) {
		return fmt.Errorf("show name %q must be %d to %d lowercase alphanumerics, underscores or periods", name, MinNameLen, MaxShowLen)
	}
	return nil
}

// ValidateUser reports whether name is a job user that Cuebot keeps unchanged
// in job names.
func ValidateUser(name string) error {
	switch {
	case name == "root":
		return errors.New("user must not be root")
	case len(name) > MaxUserLen:
		return fmt.Errorf("user %q must be at most %d characters", name, MaxUserLen)
	case !userRE.MatchString(name):
		return fmt.Errorf("user %q must be a lowercase POSIX user name not ending in an underscore", name)
	}
	return nil
}

// NewRunnerName returns a new unique, time-sortable runner name for profile.
// The profile is assumed valid (see ValidateProfile).
func NewRunnerName(profile string) string {
	return profile + "-" + strings.ToLower(ulid.Make().String())
}

// ParseRunnerName splits a runner name into its profile and ULID.
func ParseRunnerName(name string) (profile string, id ulid.ULID, err error) {
	i := strings.LastIndexByte(name, '-')
	if i < 0 {
		return "", ulid.ULID{}, fmt.Errorf("runner name %q: missing profile", name)
	}
	profile, enc := name[:i], name[i+1:]
	if err := ValidateProfile(profile); err != nil {
		return "", ulid.ULID{}, fmt.Errorf("runner name %q: %w", name, err)
	}
	if enc != strings.ToLower(enc) {
		return "", ulid.ULID{}, fmt.Errorf("runner name %q: id must be lowercase", name)
	}
	id, err = ulid.ParseStrict(enc)
	if err != nil {
		return "", ulid.ULID{}, fmt.Errorf("runner name %q: %w", name, err)
	}
	return profile, id, nil
}

// Shot returns the OpenCue shot name Cuebot stores for profile.
func Shot(profile string) string {
	return strings.ReplaceAll(profile, "-", "_")
}

// JobName returns the full OpenCue job name Cuebot assigns to the runner's job
// in show, launched as user. Submitting this name is a no-op for Cuebot's
// conforming, so it can also be used as the spec's job name. The runner name
// is assumed to come from NewRunnerName.
func JobName(show, user, runnerName string) string {
	profile := runnerName[:max(strings.LastIndexByte(runnerName, '-'), 0)]
	return fmt.Sprintf("%s-%s-%s_%s", show, Shot(profile), user, Shot(runnerName))
}

// ParseJobName returns the runner name encoded in an OpenCue job name from
// show and user. It fails for any job not created by JobName.
func ParseJobName(show, user, jobName string) (runnerName string, err error) {
	rest, ok := strings.CutPrefix(jobName, show+"-")
	if !ok {
		return "", fmt.Errorf("job %q is not in show %q", jobName, show)
	}
	shot, rest, ok := strings.Cut(rest, "-")
	if !ok {
		return "", fmt.Errorf("job %q: missing shot", jobName)
	}
	suffix, ok := strings.CutPrefix(rest, user+"_")
	if !ok {
		return "", fmt.Errorf("job %q is not owned by user %q", jobName, user)
	}
	runnerName = strings.ReplaceAll(suffix, "_", "-")
	profile, _, err := ParseRunnerName(runnerName)
	if err != nil {
		return "", fmt.Errorf("job %q: %w", jobName, err)
	}
	if Shot(profile) != shot {
		return "", fmt.Errorf("job %q: shot %q does not match runner profile %q", jobName, shot, profile)
	}
	return runnerName, nil
}
