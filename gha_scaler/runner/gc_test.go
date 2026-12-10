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

package runner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// liveOwner returns the owner id of this test process, as entrypoint.sh
// writes it.
func liveOwner(t *testing.T) string {
	t.Helper()
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	s := string(stat)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
	return fmt.Sprintf("%d:%s", os.Getpid(), fields[19])
}

func mkdirAt(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}

func TestGC(t *testing.T) {
	dir, fake, env := newEnv(t)
	live := liveOwner(t)
	pid := live[:strings.IndexByte(live, ':')]
	deadOwners := []string{"999999999:1", pid + ":0"} // gone, and a reused pid

	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(fake, "containers"), fmt.Sprintf("c-live %s\nc-dead %s\nc-reused %s\n", live, deadOwners[0], deadOwners[1]))
	write(filepath.Join(fake, "networks"), fmt.Sprintf("n-live %s\nn-dead %s\n", live, deadOwners[0]))

	now := time.Now()
	root := filepath.Join(dir, "frames")
	for name, owner := range map[string]string{"live": live, "dead": deadOwners[0]} {
		mkdirAt(t, filepath.Join(root, name), now)
		write(filepath.Join(root, name, ".gha-owner"), owner+"\n")
	}
	mkdirAt(t, filepath.Join(root, "unowned-new"), now)
	mkdirAt(t, filepath.Join(root, "unowned-old"), now.Add(-2*time.Hour))

	jobs := filepath.Join(dir, "jobs")
	mkdirAt(t, filepath.Join(jobs, "run-old"), now.Add(-4*24*time.Hour))
	mkdirAt(t, filepath.Join(jobs, "run-new"), now.Add(-time.Hour))

	cmd := exec.Command("bash", "gc.sh")
	cmd.Env = append(env, "GHA_RUNNER_ROOT="+root, "GHA_SPHUB_JOBS_DIR="+jobs)
	out, err := cmd.CombinedOutput()
	t.Logf("gc.sh output:\n%s", out)
	if err != nil {
		t.Fatal(err)
	}

	calls := read(t, fake, "calls")
	for _, want := range []string{
		"rm -f c-dead", "rm -f c-reused", "network rm n-dead",
		"image prune -af --filter until=168h", "builder prune -af --filter until=168h",
	} {
		if !strings.Contains(calls, want+"\n") {
			t.Errorf("docker calls lack %q:\n%s", want, calls)
		}
	}
	for _, unwanted := range []string{"c-live", "n-live"} {
		if strings.Contains(calls, "rm -f "+unwanted) || strings.Contains(calls, "network rm "+unwanted) {
			t.Errorf("removed %s of a live owner:\n%s", unwanted, calls)
		}
	}

	for path, want := range map[string]bool{
		filepath.Join(root, "live"):        true,
		filepath.Join(root, "dead"):        false,
		filepath.Join(root, "unowned-new"): true,
		filepath.Join(root, "unowned-old"): false,
		filepath.Join(jobs, "run-new"):     true,
		filepath.Join(jobs, "run-old"):     false,
	} {
		if got := exists(path); got != want {
			t.Errorf("%s exists = %v, want %v", path, got, want)
		}
	}
}
