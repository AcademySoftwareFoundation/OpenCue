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

// Package runner tests entrypoint.sh, the runner frame command, against a
// fake podman.
package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakePodman logs each call's arguments to $FAKE_DIR/calls, one per line, and
// plays the containers: the runner container saves its environment to
// $FAKE_DIR/runner.env, then exits with $FAKE_RUNNER_RC, or with
// $FAKE_RUNNER_BLOCK set, blocks until `podman rm`.
const fakePodman = `#!/bin/bash
printf '%s\n' "$*" >> "${FAKE_DIR}/calls"
case "$1" in
  run)
    case " $* " in
      *" -d "*|*" --entrypoint cp "*) exit 0 ;;
    esac
    env > "${FAKE_DIR}/runner.env"
    if [[ -n "${FAKE_RUNNER_BLOCK:-}" ]]; then
      sleep 30 &
      echo $! > "${FAKE_DIR}/runner.pid"
      touch "${FAKE_DIR}/runner.started"
      wait
    fi
    exit "${FAKE_RUNNER_RC:-0}"
    ;;
  container)
    case "$*" in
      *Pid*) echo "$PPID" ;;
      *) echo true ;;
    esac
    ;;
  rm)
    [[ -f "${FAKE_DIR}/runner.pid" ]] && kill "$(cat "${FAKE_DIR}/runner.pid")" 2>/dev/null
    exit 0
    ;;
  unshare)
    shift
    exec "$@"
    ;;
esac
exit 0
`

type frame struct {
	t      *testing.T
	fake   string
	tmp    string
	cmd    *exec.Cmd
	env    []string
	stderr strings.Builder
}

func newFrame(t *testing.T, env ...string) *frame {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	f := &frame{t: t, fake: filepath.Join(dir, "fake"), tmp: filepath.Join(dir, "tmp")}
	for _, d := range []string{bin, f.fake, f.tmp} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(fakePodman), 0o755); err != nil {
		t.Fatal(err)
	}
	f.env = append([]string{
		"PATH=" + bin + ":/usr/bin:/bin",
		"TMPDIR=" + f.tmp,
		"FAKE_DIR=" + f.fake,
		"GHA_RUNNER_IMAGE=example.com/runner:1",
		"CUE_THREADS=4",
		"CUE_MEMORY=16777216",
	}, env...)
	return f
}

func (f *frame) start() {
	f.t.Helper()
	f.cmd = exec.Command("bash", "entrypoint.sh")
	f.cmd.Env = f.env
	f.cmd.Stderr = &f.stderr
	// After a SIGKILL, the fake runner holds stderr open until the reaper removes it.
	f.cmd.WaitDelay = 10 * time.Second
	if err := f.cmd.Start(); err != nil {
		f.t.Fatal(err)
	}
}

// wait returns the entrypoint's exit code.
func (f *frame) wait() int {
	f.t.Helper()
	err := f.cmd.Wait()
	f.t.Logf("entrypoint stderr:\n%s", f.stderr.String())
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		return exitErr.ExitCode()
	default:
		f.t.Fatal(err)
		return -1
	}
}

func (f *frame) run() int {
	f.start()
	return f.wait()
}

func (f *frame) read(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.fake, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	return string(b)
}

// assertCleanedUp checks that the containers were removed and the scratch
// dir deleted.
func (f *frame) assertCleanedUp() {
	f.t.Helper()
	if !strings.Contains(f.read("calls"), "rm --force") {
		f.t.Errorf("containers not removed; podman calls:\n%s", f.read("calls"))
	}
	left, err := os.ReadDir(f.tmp)
	if err != nil {
		f.t.Fatal(err)
	}
	if len(left) != 0 {
		f.t.Errorf("scratch dir left behind: %v", left)
	}
}

func jitEnv(chunks ...string) []string {
	env := []string{"GHA_JITCONFIG_COUNT=" + strconv.Itoa(len(chunks))}
	for i, c := range chunks {
		env = append(env, "GHA_JITCONFIG_"+strconv.Itoa(i)+"="+c)
	}
	return env
}

func TestRunsRunnerWithJITConfigInEnvOnly(t *testing.T) {
	chunks := []string{"c2VjcmV0LWNodW5rLTA", "c2VjcmV0LWNodW5rLTE", "c2VjcmV0LTI"}
	f := newFrame(t, jitEnv(chunks...)...)
	if rc := f.run(); rc != 0 {
		t.Fatalf("exit code = %d, want 0", rc)
	}

	calls := f.read("calls")
	for _, c := range chunks {
		if strings.Contains(calls, c) || strings.Contains(f.stderr.String(), c) {
			t.Errorf("JIT config chunk %q in podman arguments or the frame log", c)
		}
	}
	env := f.read("runner.env")
	if want := "ACTIONS_RUNNER_INPUT_JITCONFIG=" + strings.Join(chunks, ""); !strings.Contains(env, want+"\n") {
		t.Errorf("runner podman env lacks %q:\n%s", want, env)
	}
	if strings.Contains(env, "GHA_JITCONFIG") {
		t.Errorf("runner podman env still has the JIT config chunks:\n%s", env)
	}
	for _, want := range []string{"--cgroups=split", "--env ACTIONS_RUNNER_INPUT_JITCONFIG", "example.com/runner:1 /home/runner/run.sh"} {
		if !strings.Contains(calls, want) {
			t.Errorf("podman calls lack %q:\n%s", want, calls)
		}
	}
	f.assertCleanedUp()
}

func TestExitsWithRunnerExitCode(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "FAKE_RUNNER_RC=3")...)
	if rc := f.run(); rc != 3 {
		t.Fatalf("exit code = %d, want 3", rc)
	}
	f.assertCleanedUp()
}

func TestRejectsBadJITConfig(t *testing.T) {
	for name, env := range map[string][]string{
		"no count":      {"GHA_JITCONFIG_0=abc"},
		"bad count":     {"GHA_JITCONFIG_COUNT=x", "GHA_JITCONFIG_0=abc"},
		"zero count":    {"GHA_JITCONFIG_COUNT=0"},
		"missing chunk": {"GHA_JITCONFIG_COUNT=2", "GHA_JITCONFIG_0=abc"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFrame(t, env...)
			if rc := f.run(); rc != 1 {
				t.Fatalf("exit code = %d, want 1", rc)
			}
			if calls := f.read("calls"); calls != "" {
				t.Errorf("podman called:\n%s", calls)
			}
		})
	}
}

// waitFor polls cond for up to 10s.
func waitFor(cond func() bool) bool {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return false
}

// startBlocked starts the entrypoint and waits for its runner container.
func (f *frame) startBlocked() {
	f.t.Helper()
	f.start()
	started := filepath.Join(f.fake, "runner.started")
	if !waitFor(func() bool { _, err := os.Stat(started); return err == nil }) {
		f.cmd.Process.Kill()
		f.wait()
		f.t.Fatal("runner container never started")
	}
}

func TestSIGTERMTearsDownContainers(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "FAKE_RUNNER_BLOCK=1")...)
	f.startBlocked()
	if err := f.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rc := f.wait(); rc != 143 {
		t.Fatalf("exit code = %d, want 143", rc)
	}
	f.assertCleanedUp()
}

func TestReaperCleansUpAfterSIGKILL(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "FAKE_RUNNER_BLOCK=1")...)
	f.startBlocked()
	if err := f.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if rc := f.wait(); rc != -1 {
		t.Fatalf("exit code = %d, want -1 (killed)", rc)
	}
	if !waitFor(func() bool {
		left, err := os.ReadDir(f.tmp)
		return err == nil && len(left) == 0
	}) {
		t.Fatal("reaper did not remove the scratch dir")
	}
	f.assertCleanedUp()
}
