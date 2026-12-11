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

// Package runner tests entrypoint.sh, the runner frame command, and gc.sh,
// the host's cleanup, against a fake docker and a fake runner install.
package runner

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeDocker logs each call's arguments to $FAKE_DIR/calls, one per line.
// Listing the frame's containers or networks prints one id each, and listing
// owned containers or networks prints $FAKE_DIR/containers or networks.
const fakeDocker = `#!/bin/bash
printf '%s\n' "$*" >> "${FAKE_DIR}/calls"
case "$*" in
  "ps -aq --filter label=org.opencue.gha.frame="*) echo c1 ;;
  "network ls -q --filter label=org.opencue.gha.frame="*) echo n1 ;;
  "container ls -a --filter label=org.opencue.gha.owner "*) cat "${FAKE_DIR}/containers" 2>/dev/null ;;
  "network ls --filter label=org.opencue.gha.owner "*) cat "${FAKE_DIR}/networks" 2>/dev/null ;;
esac
exit 0
`

// fakeRunSh plays the runner: it saves its environment, working dir and hard
// link count, runs docker the way the runner does, then exits with
// $FAKE_RUNNER_RC, or with $FAKE_RUNNER_BLOCK set, blocks until SIGTERM.
const fakeRunSh = `#!/bin/bash
env > "${FAKE_DIR}/runner.env"
pwd > "${FAKE_DIR}/runner.cwd"
stat -c %h run.sh > "${FAKE_DIR}/runner.links"
docker create --name job image:1 bash
docker network create net1
docker version
if [[ -n "${FAKE_RUNNER_BLOCK:-}" ]]; then
  sleep 30 &
  trap 'kill $!; exit 143' TERM
  echo $$ > "${FAKE_DIR}/runner.pid"
  wait
fi
exit "${FAKE_RUNNER_RC:-0}"
`

const frameID = "0f1e2d3c-frame"

type frame struct {
	t      *testing.T
	fake   string
	root   string
	cmd    *exec.Cmd
	env    []string
	stderr strings.Builder
}

// newEnv creates a fake docker on PATH and returns the dir it logs to and the
// base environment.
func newEnv(t *testing.T) (dir, fake string, env []string) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir = t.TempDir()
	bin := filepath.Join(dir, "bin")
	fake = filepath.Join(dir, "fake")
	for _, d := range []string{bin, fake} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeExec(t, filepath.Join(bin, "docker"), fakeDocker)
	return dir, fake, []string{"PATH=" + bin + ":/usr/bin:/bin", "FAKE_DIR=" + fake}
}

func writeExec(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func newFrame(t *testing.T, env ...string) *frame {
	t.Helper()
	dir, fake, base := newEnv(t)
	dist := filepath.Join(dir, "dist")
	if err := os.MkdirAll(filepath.Join(dist, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeExec(t, filepath.Join(dist, "run.sh"), fakeRunSh)
	f := &frame{t: t, fake: fake, root: filepath.Join(dir, "frames")}
	f.env = append(base,
		"GHA_RUNNER_DIST="+dist,
		"GHA_RUNNER_ROOT="+f.root,
		"GHA_STOP_TIMEOUT=2",
		"CUE_FRAME_ID="+frameID,
		"CUE_THREADS=4",
		"CUE_MEMORY=16777216",
	)
	f.env = append(f.env, env...)
	return f
}

func (f *frame) start() {
	f.t.Helper()
	f.cmd = exec.Command("bash", "entrypoint.sh")
	f.cmd.Env = f.env
	f.cmd.Stderr = &f.stderr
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

func read(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func (f *frame) read(name string) string { return read(f.t, f.fake, name) }

// assertCleanedUp checks that the frame's containers and networks were
// removed and its dir deleted.
func (f *frame) assertCleanedUp() {
	f.t.Helper()
	calls := f.read("calls")
	for _, want := range []string{"rm -f c1", "network rm n1"} {
		if !strings.Contains(calls, want+"\n") {
			f.t.Errorf("docker calls lack %q:\n%s", want, calls)
		}
	}
	if _, err := os.Stat(filepath.Join(f.root, frameID)); !errors.Is(err, os.ErrNotExist) {
		f.t.Errorf("frame dir left behind: %v", err)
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
			t.Errorf("JIT config chunk %q in docker arguments or the frame log", c)
		}
	}
	env := f.read("runner.env")
	if want := "ACTIONS_RUNNER_INPUT_JITCONFIG=" + strings.Join(chunks, ""); !strings.Contains(env, want+"\n") {
		t.Errorf("runner env lacks %q:\n%s", want, env)
	}
	if strings.Contains(env, "GHA_JITCONFIG") {
		t.Errorf("runner env still has the JIT config chunks:\n%s", env)
	}
	if got, want := strings.TrimSpace(f.read("runner.cwd")), filepath.Join(f.root, frameID); got != want {
		t.Errorf("runner ran in %q, want %q", got, want)
	}
	if got := strings.TrimSpace(f.read("runner.links")); got != "2" {
		t.Errorf("run.sh has %s links, want 2 (hard linked from the install)", got)
	}
	f.assertCleanedUp()
}

func TestDockerShim(t *testing.T) {
	f := newFrame(t, jitEnv("abc")...)
	if rc := f.run(); rc != 0 {
		t.Fatalf("exit code = %d, want 0", rc)
	}
	calls := f.read("calls")
	labels := `--label org\.opencue\.gha\.frame=` + frameID + ` --label org\.opencue\.gha\.owner=\d+:\d+`
	for _, want := range []string{
		`(?m)^create ` + labels + ` --cpus 4 --memory 16777216k --name job image:1 bash$`,
		`(?m)^network create ` + labels + ` net1$`,
		`(?m)^version$`,
	} {
		if !regexp.MustCompile(want).MatchString(calls) {
			t.Errorf("docker calls lack %s:\n%s", want, calls)
		}
	}
}

func TestDockerShimWithoutReservation(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "CUE_THREADS=", "CUE_MEMORY=")...)
	if rc := f.run(); rc != 0 {
		t.Fatalf("exit code = %d, want 0", rc)
	}
	if calls := f.read("calls"); !regexp.MustCompile(`(?m)^create --label \S+ --label \S+ --name job`).MatchString(calls) {
		t.Errorf("docker create should have labels and no limits:\n%s", calls)
	}
}

func TestExitsWithRunnerExitCode(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "FAKE_RUNNER_RC=3")...)
	if rc := f.run(); rc != 3 {
		t.Fatalf("exit code = %d, want 3", rc)
	}
	f.assertCleanedUp()
}

func TestRejectsBadEnvironment(t *testing.T) {
	for name, env := range map[string][]string{
		"no count":      {"GHA_JITCONFIG_0=abc"},
		"bad count":     {"GHA_JITCONFIG_COUNT=x", "GHA_JITCONFIG_0=abc"},
		"zero count":    {"GHA_JITCONFIG_COUNT=0"},
		"missing chunk": {"GHA_JITCONFIG_COUNT=2", "GHA_JITCONFIG_0=abc"},
		"no frame id":   append(jitEnv("abc"), "CUE_FRAME_ID="),
		"bad frame id":  append(jitEnv("abc"), "CUE_FRAME_ID=../x"),
		"no install":    append(jitEnv("abc"), "GHA_RUNNER_DIST=/nonexistent"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFrame(t, env...)
			if rc := f.run(); rc != 1 {
				t.Fatalf("exit code = %d, want 1", rc)
			}
			if calls := f.read("calls"); calls != "" {
				t.Errorf("docker called:\n%s", calls)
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

func TestSIGTERMStopsRunnerAndCleansUp(t *testing.T) {
	f := newFrame(t, append(jitEnv("abc"), "FAKE_RUNNER_BLOCK=1")...)
	f.start()
	if !waitFor(func() bool { return f.read("runner.pid") != "" }) {
		f.cmd.Process.Kill()
		f.wait()
		t.Fatal("runner never started")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(f.read("runner.pid")))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if rc := f.wait(); rc != 143 {
		t.Fatalf("exit code = %d, want 143", rc)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("runner %d still running after the entrypoint exited: %v", pid, err)
	}
	f.assertCleanedUp()
}
