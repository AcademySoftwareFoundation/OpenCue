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

package jobspec

import (
	"encoding/xml"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
)

var update = flag.Bool("update", false, "rewrite golden files in testdata/")

const runnerName = "opencue-linux-4c16g-01jf0000000000000000000000"

func testRunner() Runner {
	return Runner{
		Facility: "local",
		Show:     "gha",
		User:     "ci-runner",
		UID:      6100,
		Name:     runnerName,
		Profile: config.Profile{
			Name:       "opencue-linux-4c16g",
			Cores:      4,
			Memory:     16 * config.GiB,
			MaxRunners: 40,
			RunnerSettings: config.RunnerSettings{
				Image:      "registry.example.internal/ci/actions-runner:2.330",
				Entrypoint: "/opt/gha-runner/entrypoint.sh",
				Tags:       []string{"gha", "rootless"},
				Timeout:    60 * time.Minute,
				TimeoutLLU: 20 * time.Minute,
			},
		},
		JITConfig: "eyJydW5uZXIiOiJ4In0=",
	}
}

func TestRenderGolden(t *testing.T) {
	noTags := testRunner()
	noTags.Profile.Tags = nil
	noTags.Profile.Memory = 1536 * config.MiB

	multiChunk := testRunner()
	multiChunk.JITConfig = strings.Repeat("A", MaxEnvValueLen) + strings.Repeat("B", MaxEnvValueLen) + "C"

	for name, r := range map[string]Runner{
		"runner.xml":             testRunner(),
		"runner_no_tags.xml":     noTags,
		"runner_multi_chunk.xml": multiChunk,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Render(r)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", name)
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update to create)", err)
			}
			if got != string(want) {
				t.Errorf("Render mismatch for %s (run with -update to accept):\n%s", path, got)
			}
			validateDTD(t, got)
		})
	}
}

// parseEnv renders r and returns the job env parsed back from the XML.
func parseEnv(t *testing.T, r Runner) map[string]string {
	t.Helper()
	got, err := Render(r)
	if err != nil {
		t.Fatal(err)
	}
	var parsed spec
	if err := xml.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, k := range parsed.Job.Env {
		env[k.Name] = k.Value
	}
	return env
}

// reassemble joins the JIT config chunks the way the runner frame does.
func reassemble(t *testing.T, env map[string]string) (string, int) {
	t.Helper()
	n, err := strconv.Atoi(env[EnvJITConfigCount])
	if err != nil {
		t.Fatalf("%s: %v", EnvJITConfigCount, err)
	}
	var sb strings.Builder
	for i := range n {
		chunk, ok := env[EnvJITConfigPrefix+strconv.Itoa(i)]
		if !ok {
			t.Fatalf("missing chunk %d of %d", i, n)
		}
		if len(chunk) > MaxEnvValueLen {
			t.Errorf("chunk %d is %d bytes", i, len(chunk))
		}
		sb.WriteString(chunk)
	}
	return sb.String(), n
}

func TestRenderEscapesEnv(t *testing.T) {
	r := testRunner()
	r.JITConfig = `a<b>c&d"e'f]]>`
	r.Profile.Image = `img:"1"&<2>`
	got, err := Render(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, r.JITConfig) || strings.Contains(got, r.Profile.Image) {
		t.Fatalf("raw values leaked into spec:\n%s", got)
	}
	validateDTD(t, got)

	env := parseEnv(t, r)
	if jit, _ := reassemble(t, env); jit != r.JITConfig || env[EnvRunnerImage] != r.Profile.Image {
		t.Errorf("env did not round-trip: %q", env)
	}
}

func TestRenderSplitsJITConfig(t *testing.T) {
	for _, tc := range []struct {
		size, chunks int
	}{
		{1, 1},
		{MaxEnvValueLen, 1},
		{MaxEnvValueLen + 1, 2},
		{MaxJITConfigChunks * MaxEnvValueLen, MaxJITConfigChunks},
	} {
		r := testRunner()
		var sb strings.Builder
		for i := range tc.size {
			sb.WriteByte("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/="[i%39])
		}
		r.JITConfig = sb.String()
		jit, n := reassemble(t, parseEnv(t, r))
		if n != tc.chunks || jit != r.JITConfig {
			t.Errorf("%d bytes: got %d chunks (reassembled equal: %v), want %d", tc.size, n, jit == r.JITConfig, tc.chunks)
		}
	}
}

func TestRenderRejects(t *testing.T) {
	for name, mutate := range map[string]func(*Runner){
		"empty JIT config":     func(r *Runner) { r.JITConfig = "" },
		"non-ASCII JIT config": func(r *Runner) { r.JITConfig = "abcé" },
		"JIT config over cap":  func(r *Runner) { r.JITConfig = strings.Repeat("x", MaxJITConfigChunks*MaxEnvValueLen+1) },
		"long image":           func(r *Runner) { r.Profile.Image = strings.Repeat("x", MaxEnvValueLen+1) },
	} {
		r := testRunner()
		mutate(&r)
		if _, err := Render(r); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// validateDTD checks spec against Cuebot's DTD with xmllint, as Cuebot's
// validating parser would.
func validateDTD(t *testing.T, spec string) {
	t.Helper()
	xmllint, err := exec.LookPath("xmllint")
	if err != nil {
		t.Log("xmllint not found, skipping DTD validation")
		return
	}
	dtd := filepath.Join("..", "..", "..", "cuebot", "src", "main", "resources", "public", "dtd",
		"cjsl-"+DTDVersion+".dtd")
	if _, err := os.Stat(dtd); err != nil {
		t.Logf("DTD not found, skipping DTD validation: %v", err)
		return
	}
	cmd := exec.Command(xmllint, "--noout", "--nonet", "--dtdvalid", dtd, "-")
	cmd.Stdin = strings.NewReader(spec)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("spec is not valid against %s: %v\n%s", dtd, err, out)
	}
}
