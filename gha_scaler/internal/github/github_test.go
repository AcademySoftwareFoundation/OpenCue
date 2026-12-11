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

package github

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

const (
	org            = "test-org"
	clientID       = "Iv1.test"
	installationID = 42
	groupName      = "farm-ci"
	groupID        = 7
	profile        = "linux-4c"
	sessionID      = "6f0b4a4e-2f0e-4c39-9a51-6c1f3c1e9b10"
)

var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// fakeGitHub serves the GitHub REST, runner registration and Actions service
// endpoints the client uses, on one host as GHES does.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	groups      []scaleset.RunnerGroup
	scaleSets   map[string]*scaleset.RunnerScaleSet
	created     []scaleset.RunnerScaleSet
	updated     []scaleset.RunnerScaleSet
	agents      map[int64]string // registered runners by ID
	busy        map[int64]bool
	removed     []int64
	restRunners []restRunner
	pages       []int
	session     int // status for session creation, 0 means OK
	sessionOpen bool
	messages    []string // message queue bodies, served once each
	acked       []int
	acquired    []int64
	// dropLabels makes created scale sets keep only their first label, like
	// GitHub versions without multi-label scale sets.
	dropLabels bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := unstartedFakeGitHub(t)
	f.srv.Start()
	return f
}

// newTLSFakeGitHub is newFakeGitHub over HTTPS with a certificate from a
// private CA.
func newTLSFakeGitHub(t *testing.T) *fakeGitHub {
	f := unstartedFakeGitHub(t)
	f.srv.StartTLS()
	return f
}

func unstartedFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{
		t:         t,
		groups:    []scaleset.RunnerGroup{{ID: groupID, Name: groupName}},
		scaleSets: make(map[string]*scaleset.RunnerScaleSet),
		agents:    make(map[int64]string),
		busy:      make(map[int64]bool),
	}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeGitHub) orgURL() string { return f.srv.URL + "/" + org }

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := strings.TrimSuffix(r.URL.Path, "/")
	q := r.URL.Query()
	route := r.Method + " " + path

	switch {
	case route == fmt.Sprintf("POST /api/v3/app/installations/%d/access_tokens", installationID):
		if err := verifyAppJWT(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")); err != nil {
			f.t.Errorf("access token request: %v", err)
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		reply(w, http.StatusCreated, map[string]any{"token": "ghs_test", "expires_at": time.Now().Add(time.Hour)})

	case route == "POST /api/v3/orgs/"+org+"/actions/runners/registration-token":
		if !f.installationAuth(w, r) {
			return
		}
		reply(w, http.StatusCreated, map[string]any{"token": "registration"})

	case route == "POST /api/v3/actions/runner-registration":
		token, _ := appJWT("actions", testKey(), time.Now())
		reply(w, http.StatusCreated, map[string]any{"url": f.srv.URL + "/tenant/", "token": token})

	case route == "GET /api/v3/orgs/"+org+"/actions/runners":
		if !f.installationAuth(w, r) {
			return
		}
		perPage, _ := strconv.Atoi(q.Get("per_page"))
		page, _ := strconv.Atoi(q.Get("page"))
		f.pages = append(f.pages, page)
		lo := min((page-1)*perPage, len(f.restRunners))
		hi := min(lo+perPage, len(f.restRunners))
		reply(w, http.StatusOK, map[string]any{"total_count": len(f.restRunners), "runners": f.restRunners[lo:hi]})

	case route == "GET /tenant/_apis/runtime/runnergroups":
		var found []scaleset.RunnerGroup
		for _, g := range f.groups {
			if g.Name == q.Get("groupName") {
				found = append(found, g)
			}
		}
		reply(w, http.StatusOK, scaleset.RunnerGroupList{Count: len(found), RunnerGroups: found})

	case route == "GET /tenant/_apis/runtime/runnerscalesets":
		var found []scaleset.RunnerScaleSet
		if s := f.scaleSets[q.Get("name")]; s != nil && strconv.Itoa(s.RunnerGroupID) == q.Get("runnerGroupId") {
			found = append(found, *s)
		}
		reply(w, http.StatusOK, map[string]any{"count": len(found), "value": found})

	case route == "POST /tenant/_apis/runtime/runnerscalesets":
		var s scaleset.RunnerScaleSet
		decode(f.t, r, &s)
		s.ID = 100 + len(f.scaleSets)
		if f.dropLabels {
			s.Labels = s.Labels[:1]
		}
		f.scaleSets[s.Name] = &s
		f.created = append(f.created, s)
		reply(w, http.StatusOK, s)

	case r.Method == http.MethodPatch && strings.HasPrefix(path, "/tenant/_apis/runtime/runnerscalesets/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "/tenant/_apis/runtime/runnerscalesets/"))
		var s scaleset.RunnerScaleSet
		decode(f.t, r, &s)
		s.ID = id
		f.scaleSets[s.Name] = &s
		f.updated = append(f.updated, s)
		reply(w, http.StatusOK, s)

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/generatejitconfig"):
		var setting scaleset.RunnerScaleSetJitRunnerSetting
		decode(f.t, r, &setting)
		id := int64(1000 + len(f.agents))
		f.agents[id] = setting.Name
		reply(w, http.StatusOK, scaleset.RunnerScaleSetJitRunnerConfig{
			Runner:           &scaleset.RunnerReference{ID: int(id), Name: setting.Name},
			EncodedJITConfig: "jit-" + setting.Name,
		})

	case route == "GET /tenant/_apis/distributedtask/pools/0/agents":
		var found []scaleset.RunnerReference
		for id, name := range f.agents {
			if name == q.Get("agentName") {
				found = append(found, scaleset.RunnerReference{ID: int(id), Name: name})
			}
		}
		reply(w, http.StatusOK, scaleset.RunnerReferenceList{Count: len(found), RunnerReferences: found})

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/tenant/_apis/distributedtask/pools/0/agents/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/tenant/_apis/distributedtask/pools/0/agents/"), 10, 64)
		switch {
		case f.busy[id]:
			reply(w, http.StatusBadRequest, map[string]string{"typeName": "GitHub.DistributedTask.WebApi.JobStillRunningException", "message": "busy"})
		case f.agents[id] == "":
			reply(w, http.StatusNotFound, map[string]string{"typeName": "GitHub.DistributedTask.WebApi.AgentNotFoundException", "message": "gone"})
		default:
			delete(f.agents, id)
			f.removed = append(f.removed, id)
			w.WriteHeader(http.StatusNoContent)
		}

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/sessions"):
		if f.session != 0 {
			reply(w, f.session, map[string]string{"typeName": "GitHub.DistributedTask.WebApi.TaskAgentSessionConflictException", "message": "session exists"})
			return
		}
		f.sessionOpen = true
		reply(w, http.StatusOK, map[string]any{
			"sessionId":               sessionID,
			"ownerName":               "test",
			"messageQueueUrl":         f.srv.URL + "/queue",
			"messageQueueAccessToken": "queue-token",
			"statistics":              scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 1},
		})

	case r.Method == http.MethodDelete && strings.HasSuffix(path, "/sessions/"+sessionID):
		f.sessionOpen = false
		w.WriteHeader(http.StatusNoContent)

	case route == "GET /queue":
		if len(f.messages) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		body := f.messages[0]
		f.messages = f.messages[1:]
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)

	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/queue/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "/queue/"))
		f.acked = append(f.acked, id)
		w.WriteHeader(http.StatusNoContent)

	case r.Method == http.MethodPost && strings.HasSuffix(path, "/acquirejobs"):
		var ids []int64
		decode(f.t, r, &ids)
		f.acquired = append(f.acquired, ids...)
		reply(w, http.StatusOK, map[string]any{"count": len(ids), "value": ids})

	default:
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

func (f *fakeGitHub) installationAuth(w http.ResponseWriter, r *http.Request) bool {
	if got := r.Header.Get("Authorization"); got != "Bearer ghs_test" {
		f.t.Errorf("%s %s: Authorization %q, want the installation token", r.Method, r.URL.Path, got)
		http.Error(w, "bad credentials", http.StatusUnauthorized)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func decode(t *testing.T, r *http.Request, v any) {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		t.Errorf("%s %s: decoding body: %v", r.Method, r.URL.Path, err)
	}
}

// verifyAppJWT checks a JWT was signed by testKey for clientID and is valid now.
func verifyAppJWT(token string) error {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return fmt.Errorf("malformed JWT %q", token)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&testKey().PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		return fmt.Errorf("JWT signature: %w", err)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return err
	}
	now := time.Now().Unix()
	if claims.Iss != clientID || claims.Iat > now || claims.Exp <= now || claims.Exp-claims.Iat > 600 {
		return fmt.Errorf("bad JWT claims %+v", claims)
	}
	return nil
}

func writeKey(t *testing.T, block *pem.Block) string {
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pkcs8Key(t *testing.T) string {
	der, err := x509.MarshalPKCS8PrivateKey(testKey())
	if err != nil {
		t.Fatal(err)
	}
	return writeKey(t, &pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func testConfig(f *fakeGitHub, keyFile string) config.GitHub {
	return config.GitHub{
		URL:         f.orgURL(),
		RunnerGroup: groupName,
		App: config.GitHubApp{
			ClientID:       clientID,
			InstallationID: installationID,
			PrivateKeyFile: keyFile,
		},
	}
}

func newTestClient(t *testing.T, f *fakeGitHub) *ScalesetClient {
	t.Helper()
	c, err := New(context.Background(), testConfig(f, pkcs8Key(t)), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestNewResolvesRunnerGroup(t *testing.T) {
	f := newFakeGitHub(t)
	if c := newTestClient(t, f); c.runnerGroupID != groupID {
		t.Errorf("runner group ID = %d, want %d", c.runnerGroupID, groupID)
	}
}

func TestNewDefaultRunnerGroup(t *testing.T) {
	f := newFakeGitHub(t)
	f.groups = nil
	cfg := testConfig(f, pkcs8Key(t))
	cfg.RunnerGroup = "Default"
	c, err := New(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if c.runnerGroupID != 1 {
		t.Errorf("runner group ID = %d, want 1", c.runnerGroupID)
	}
}

func TestNewRunnerGroupNotFound(t *testing.T) {
	f := newFakeGitHub(t)
	cfg := testConfig(f, pkcs8Key(t))
	cfg.RunnerGroup = "missing"
	_, err := New(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), `github.runnerGroup "missing"`) || !strings.Contains(err.Error(), "no runner group found") {
		t.Errorf("New() error = %v, want runner group not found", err)
	}
}

func TestNewPrivateKey(t *testing.T) {
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		keyFile func(t *testing.T) string
		wantErr string
	}{
		{"pkcs8", pkcs8Key, ""},
		{"pkcs1", func(t *testing.T) string {
			return writeKey(t, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(testKey())})
		}, ""},
		{"missing", func(t *testing.T) string { return filepath.Join(t.TempDir(), "nope.pem") }, "no such file"},
		{"not pem", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "key.pem")
			os.WriteFile(path, []byte("not a key"), 0o600)
			return path
		}, "no PEM data"},
		{"garbage", func(t *testing.T) string {
			return writeKey(t, &pem.Block{Type: "PRIVATE KEY", Bytes: []byte("garbage")})
		}, "not an RSA private key"},
		{"ecdsa", func(t *testing.T) string {
			return writeKey(t, &pem.Block{Type: "PRIVATE KEY", Bytes: ecDER})
		}, "not an RSA private key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeGitHub(t)
			_, err := New(context.Background(), testConfig(f, tt.keyFile(t)), slog.New(slog.DiscardHandler))
			switch {
			case tt.wantErr == "" && err != nil:
				t.Errorf("New() error = %v", err)
			case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
				t.Errorf("New() error = %v, want %q", err, tt.wantErr)
			case tt.wantErr != "" && !strings.Contains(err.Error(), "github.app.privateKeyFile"):
				t.Errorf("New() error = %v, want it to name the config field", err)
			}
		})
	}
}

func wantScaleSet(name string, id int) scaleset.RunnerScaleSet {
	return scaleset.RunnerScaleSet{
		ID:            id,
		Name:          name,
		RunnerGroupID: groupID,
		Labels:        []scaleset.Label{{Name: name, Type: "System"}, {Name: "self-hosted", Type: "System"}},
		RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
	}
}

func TestEnsureScaleSet(t *testing.T) {
	tests := []struct {
		name                 string
		existing             *scaleset.RunnerScaleSet
		wantCreate, wantUpdt bool
	}{
		{name: "create", wantCreate: true},
		{name: "existing", existing: &scaleset.RunnerScaleSet{
			ID: 5, Name: profile, RunnerGroupID: groupID,
			Labels:        []scaleset.Label{{Name: profile, Type: "System"}, {Name: "self-hosted", Type: "System"}},
			RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
		}},
		{name: "missing label", wantUpdt: true, existing: &scaleset.RunnerScaleSet{
			ID: 5, Name: profile, RunnerGroupID: groupID,
			Labels:        []scaleset.Label{{Name: profile, Type: "System"}},
			RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
		}},
		// GitHub returns labels in its own order and case.
		{name: "reordered labels", existing: &scaleset.RunnerScaleSet{
			ID: 5, Name: profile, RunnerGroupID: groupID,
			Labels:        []scaleset.Label{{Name: "Self-Hosted", Type: "System"}, {Name: profile, Type: "System"}},
			RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
		}},
		{name: "drifted labels", wantUpdt: true, existing: &scaleset.RunnerScaleSet{
			ID: 5, Name: profile, RunnerGroupID: groupID,
			Labels:        []scaleset.Label{{Name: profile, Type: "System"}, {Name: "gpu", Type: "User"}},
			RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
		}},
		{name: "drifted settings", wantUpdt: true, existing: &scaleset.RunnerScaleSet{
			ID: 5, Name: profile, RunnerGroupID: groupID,
			Labels: []scaleset.Label{{Name: profile, Type: "System"}, {Name: "self-hosted", Type: "System"}},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFakeGitHub(t)
			if tt.existing != nil {
				f.scaleSets[profile] = tt.existing
			}
			c := newTestClient(t, f)
			got, err := c.EnsureScaleSet(context.Background(), profile, []string{"self-hosted"})
			if err != nil {
				t.Fatal(err)
			}
			id := 5
			if tt.wantCreate {
				id = 100
			}
			if want := (ScaleSet{ID: id, Name: profile, RunnerGroupID: groupID}); got != want {
				t.Errorf("EnsureScaleSet() = %+v, want %+v", got, want)
			}
			if gotCreate := len(f.created) > 0; gotCreate != tt.wantCreate {
				t.Errorf("created = %v, want %v", f.created, tt.wantCreate)
			}
			if gotUpdt := len(f.updated) > 0; gotUpdt != tt.wantUpdt {
				t.Errorf("updated = %v, want %v", f.updated, tt.wantUpdt)
			}
			if sent := slices.Concat(f.created, f.updated); len(sent) == 1 {
				want := wantScaleSet(profile, sent[0].ID)
				if !scaleSetEqual(sent[0], want) {
					t.Errorf("sent scale set %+v, want %+v", sent[0], want)
				}
			}
		})
	}
}

func TestEnsureScaleSetDroppedLabels(t *testing.T) {
	f := newFakeGitHub(t)
	f.dropLabels = true
	c := newTestClient(t, f)
	if _, err := c.EnsureScaleSet(context.Background(), profile, []string{"self-hosted"}); err == nil ||
		!strings.Contains(err.Error(), "extra scale set labels") {
		t.Errorf("EnsureScaleSet() = %v, want an error about dropped labels", err)
	}
}

func scaleSetEqual(a, b scaleset.RunnerScaleSet) bool {
	return a.ID == b.ID && a.Name == b.Name && a.RunnerGroupID == b.RunnerGroupID &&
		slices.Equal(a.Labels, b.Labels) && a.RunnerSetting == b.RunnerSetting
}

func TestGenerateJIT(t *testing.T) {
	f := newFakeGitHub(t)
	c := newTestClient(t, f)
	name := naming.NewRunnerName(profile)
	jit, err := c.GenerateJIT(context.Background(), 100, name)
	if err != nil {
		t.Fatal(err)
	}
	if want := (JIT{RunnerID: 1000, EncodedConfig: "jit-" + name}); jit != want {
		t.Errorf("GenerateJIT() = %+v, want %+v", jit, want)
	}
	if f.agents[1000] != name {
		t.Errorf("registered runners = %v, want %s", f.agents, name)
	}
}

func TestRemoveRunner(t *testing.T) {
	f := newFakeGitHub(t)
	f.agents[1] = "a"
	f.agents[2] = "b"
	f.busy[2] = true
	c := newTestClient(t, f)
	ctx := context.Background()

	if err := c.RemoveRunner(ctx, 1); err != nil {
		t.Errorf("RemoveRunner(registered) = %v", err)
	}
	if err := c.RemoveRunner(ctx, 1); err != nil {
		t.Errorf("RemoveRunner(gone) = %v, want nil", err)
	}
	if err := c.RemoveRunner(ctx, 2); !errors.Is(err, ErrBusy) {
		t.Errorf("RemoveRunner(busy) = %v, want ErrBusy", err)
	}
	if !slices.Equal(f.removed, []int64{1}) {
		t.Errorf("removed = %v, want [1]", f.removed)
	}
}

func TestRemoveRunnerByName(t *testing.T) {
	f := newFakeGitHub(t)
	f.agents[1] = "a"
	c := newTestClient(t, f)
	ctx := context.Background()

	if err := c.RemoveRunnerByName(ctx, "a"); err != nil {
		t.Errorf("RemoveRunnerByName(registered) = %v", err)
	}
	if err := c.RemoveRunnerByName(ctx, "a"); err != nil {
		t.Errorf("RemoveRunnerByName(gone) = %v, want nil", err)
	}
	if !slices.Equal(f.removed, []int64{1}) {
		t.Errorf("removed = %v, want [1]", f.removed)
	}
}

func TestListRunners(t *testing.T) {
	f := newFakeGitHub(t)
	var want []Runner
	// Enough runners for two pages, with this scale set's spread across both.
	for i := range 150 {
		var r restRunner
		switch i % 5 {
		case 0, 1: // ours; status and busy vary
			r = restRunner{Name: naming.NewRunnerName(profile), Status: "online", Busy: i%2 == 0, RunnerGroupID: groupID}
			if i%3 == 0 {
				r.Status, r.Busy = "offline", false
			}
		case 2: // another profile, sharing a name prefix
			r = restRunner{Name: naming.NewRunnerName(profile + "-gpu"), Status: "online", RunnerGroupID: groupID}
		case 3: // our name pattern in another runner group
			r = restRunner{Name: naming.NewRunnerName(profile), Status: "online", RunnerGroupID: groupID + 1}
		case 4: // not created by the scaler; ours without a group ID (older GHES)
			r = restRunner{Name: "vm-runner-" + strconv.Itoa(i), Status: "online", RunnerGroupID: groupID}
			if i%2 == 0 {
				r = restRunner{Name: naming.NewRunnerName(profile), Status: "offline"}
			}
		}
		r.ID = int64(i + 1)
		f.restRunners = append(f.restRunners, r)
		if p, id, err := naming.ParseRunnerName(r.Name); err == nil && p == profile && (r.RunnerGroupID == 0 || r.RunnerGroupID == groupID) {
			want = append(want, Runner{ID: r.ID, Name: r.Name, Online: r.Status == "online", Busy: r.Busy, CreatedAt: id.Timestamp()})
		}
	}
	c := newTestClient(t, f)

	got, err := c.ListRunners(context.Background(), ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("ListRunners() = %d runners %+v\nwant %d %+v", len(got), got, len(want), want)
	}
	if !slices.Equal(f.pages, []int{1, 2}) {
		t.Errorf("pages fetched = %v, want [1 2]", f.pages)
	}
}

func TestListRunnersEmpty(t *testing.T) {
	f := newFakeGitHub(t)
	c := newTestClient(t, f)
	got, err := c.ListRunners(context.Background(), ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID})
	if err != nil || len(got) != 0 {
		t.Errorf("ListRunners() = %v, %v; want none", got, err)
	}
}

// recordingScaler records messages, acquires every offered job and, on the
// nth message, cancels listening or fails if there is no cancel func.
type recordingScaler struct {
	n        int
	cancel   context.CancelFunc
	msgs     []*scaleset.RunnerScaleSetMessage
	acquired []int64
}

func (s *recordingScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage, acq Acquirer) error {
	s.msgs = append(s.msgs, msg)
	if len(msg.JobAvailableMessages) > 0 {
		var ids []int64
		for _, j := range msg.JobAvailableMessages {
			ids = append(ids, j.RunnerRequestID)
		}
		got, err := acq.AcquireJobs(ctx, ids)
		if err != nil {
			return err
		}
		s.acquired = append(s.acquired, got...)
	}
	if len(s.msgs) == s.n {
		if s.cancel == nil {
			return errScale
		}
		s.cancel()
	}
	return nil
}

var errScale = errors.New("scale failed")

func queueMessage(t *testing.T, id int, stats scaleset.RunnerScaleSetStatistic, jobs ...any) string {
	body, err := json.Marshal(jobs)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := json.Marshal(map[string]any{
		"messageId":   id,
		"messageType": "RunnerScaleSetJobMessages",
		"body":        string(body),
		"statistics":  stats,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(msg)
}

func TestListen(t *testing.T) {
	f := newFakeGitHub(t)
	stats := scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 3, TotalRunningJobs: 1}
	f.messages = []string{queueMessage(t, 9, stats,
		scaleset.JobAvailable{JobMessageBase: scaleset.JobMessageBase{
			JobMessageType: scaleset.JobMessageType{MessageType: scaleset.MessageTypeJobAvailable}, RunnerRequestID: 11,
		}},
		scaleset.JobStarted{RunnerName: "r1", JobMessageBase: scaleset.JobMessageBase{
			JobMessageType: scaleset.JobMessageType{MessageType: scaleset.MessageTypeJobStarted}, RunnerRequestID: 12,
		}},
		scaleset.JobCompleted{RunnerName: "r0", Result: "succeeded", JobMessageBase: scaleset.JobMessageBase{
			JobMessageType: scaleset.JobMessageType{MessageType: scaleset.MessageTypeJobCompleted}, RunnerRequestID: 10,
		}},
	)}
	c := newTestClient(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The session statistics, the queued message, then an empty poll.
	s := &recordingScaler{n: 3, cancel: cancel}

	if err := c.Listen(ctx, ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID}, 10, s); err != nil {
		t.Fatalf("Listen() = %v, want nil on cancel", err)
	}

	if len(s.msgs) != 3 {
		t.Fatalf("got %d messages, want 3", len(s.msgs))
	}
	var ids []int
	for _, m := range s.msgs {
		ids = append(ids, m.MessageID)
	}
	if want := []int{listener.InitialMessageID, 9, EmptyPollMessageID}; !slices.Equal(ids, want) {
		t.Errorf("message IDs = %v, want %v", ids, want)
	}
	if got := s.msgs[0].Statistics.TotalAssignedJobs; got != 1 {
		t.Errorf("initial TotalAssignedJobs = %d, want 1", got)
	}
	m := s.msgs[1]
	if *m.Statistics != stats {
		t.Errorf("message statistics = %+v, want %+v", *m.Statistics, stats)
	}
	if len(m.JobStartedMessages) != 1 || m.JobStartedMessages[0].RunnerName != "r1" ||
		len(m.JobCompletedMessages) != 1 || m.JobCompletedMessages[0].RunnerName != "r0" {
		t.Errorf("message jobs = started %v, completed %v", m.JobStartedMessages, m.JobCompletedMessages)
	}
	if idle := s.msgs[2]; *idle.Statistics != stats || len(idle.JobStartedMessages)+len(idle.JobCompletedMessages) != 0 {
		t.Errorf("empty poll message = %+v, want last statistics and no jobs", idle)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.acquired, []int64{11}) || !slices.Equal(s.acquired, []int64{11}) {
		t.Errorf("acquired jobs = %v, returned %v, want [11] through the session", f.acquired, s.acquired)
	}
	if !slices.Equal(f.acked, []int{9}) {
		t.Errorf("acked messages = %v, want [9]", f.acked)
	}
	if f.sessionOpen {
		t.Error("message session left open")
	}
}

func TestListenScaleError(t *testing.T) {
	f := newFakeGitHub(t)
	f.messages = []string{queueMessage(t, 9, scaleset.RunnerScaleSetStatistic{TotalAssignedJobs: 2})}
	c := newTestClient(t, f)
	s := &recordingScaler{n: 2}

	err := c.Listen(context.Background(), ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID}, 10, s)
	if !errors.Is(err, errScale) {
		t.Errorf("Listen() = %v, want the Scale error", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.acked) != 0 {
		t.Errorf("acked messages = %v, want none after a failed Scale", f.acked)
	}
	if f.sessionOpen {
		t.Error("message session left open")
	}
}

func TestListenSessionConflict(t *testing.T) {
	f := newFakeGitHub(t)
	f.session = http.StatusConflict
	c := newTestClient(t, f)
	err := c.Listen(context.Background(), ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID}, 10, &recordingScaler{})
	if !errors.Is(err, ErrSessionConflict) {
		t.Errorf("Listen() = %v, want ErrSessionConflict", err)
	}
}

func writeCA(t *testing.T, f *fakeGitHub) string {
	path := filepath.Join(t.TempDir(), "ca.pem")
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw})
	if err := os.WriteFile(path, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrivateCA(t *testing.T) {
	f := newTLSFakeGitHub(t)
	cfg := testConfig(f, pkcs8Key(t))
	cfg.CAFile = writeCA(t, f)
	c, err := New(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("New() with caFile: %v", err)
	}
	// ListRunners goes through the REST client rather than the scaleset one.
	if _, err := c.ListRunners(context.Background(), ScaleSet{ID: 100, Name: profile, RunnerGroupID: groupID}); err != nil {
		t.Errorf("ListRunners() with caFile: %v", err)
	}
}

func TestPrivateCAUntrusted(t *testing.T) {
	f := newTLSFakeGitHub(t)
	// The TLS handshake fails before any request reaches the handler.
	_, err := New(context.Background(), testConfig(f, pkcs8Key(t)), slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("New() without caFile = %v, want a certificate error", err)
	}
}

func TestCAFileErrors(t *testing.T) {
	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct{ path, want string }{
		"missing": {filepath.Join(t.TempDir(), "nope.pem"), "no such file"},
		"not pem": {notPEM, "no PEM certificates"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			f := newFakeGitHub(t)
			cfg := testConfig(f, pkcs8Key(t))
			cfg.CAFile = tt.path
			_, err := New(context.Background(), cfg, slog.New(slog.DiscardHandler))
			if err == nil || !strings.Contains(err.Error(), "github.caFile") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("New() = %v, want github.caFile error %q", err, tt.want)
			}
		})
	}
}

func TestDemoteInfo(t *testing.T) {
	var buf strings.Builder
	logger := slog.New(demoteInfo{slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})}).With("k", "v")
	logger.Info("poll")
	logger.Warn("trouble")
	if got := buf.String(); !strings.Contains(got, "level=DEBUG msg=poll k=v") || !strings.Contains(got, "level=WARN msg=trouble") {
		t.Errorf("log output = %q", got)
	}
	buf.Reset()
	slog.New(demoteInfo{slog.NewTextHandler(&buf, nil)}).Info("poll")
	if buf.Len() != 0 {
		t.Errorf("info logged at the default info level: %q", buf.String())
	}
}

func TestAPIBaseURL(t *testing.T) {
	tests := map[string]string{
		"https://github.com/org":            "https://api.github.com",
		"https://www.github.com/org":        "https://api.github.com",
		"https://acme.ghe.com/org":          "https://api.acme.ghe.com",
		"https://github.example.com/org":    "https://github.example.com/api/v3",
		"http://ghes.internal:8080/org":     "http://ghes.internal:8080/api/v3",
		"https://GitHub.com/org-with-dash/": "https://api.github.com",
	}
	for in, want := range tests {
		u, err := url.Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got := apiBaseURL(u); got != want {
			t.Errorf("apiBaseURL(%s) = %s, want %s", in, got, want)
		}
	}
}
