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
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/naming"
)

const (
	// restTimeout bounds every REST call.
	restTimeout = 30 * time.Second
	// runnersPerPage is the largest page GitHub serves.
	runnersPerPage = 100
	// tokenRefreshMargin renews installation tokens this long before they expire.
	tokenRefreshMargin = 5 * time.Minute
)

// loadPrivateKey reads the GitHub App RSA private key from a PEM file.
func loadPrivateKey(path string) (*rsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("github.app.privateKeyFile: %w", err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("github.app.privateKeyFile %s: no PEM data", path)
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("github.app.privateKeyFile %s: not an RSA private key", path)
	}
	k, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("github.app.privateKeyFile %s: %T is not an RSA private key", path, parsed)
	}
	return k, nil
}

// loadRootCAs returns the system roots plus the certificates in the PEM file
// at path, or nil for the system roots alone when path is empty.
func loadRootCAs(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("github.caFile: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("github.caFile %s: no PEM certificates", path)
	}
	return pool, nil
}

// appJWT returns a GitHub App JWT valid for nine minutes, backdated to absorb
// clock skew.
func appJWT(clientID string, key *rsa.PrivateKey, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iat": now.Add(-time.Minute).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": clientID,
	})
	if err != nil {
		return "", err
	}
	signed := header + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signed + "." + enc.EncodeToString(sig), nil
}

// apiBaseURL returns the REST API root for an organization URL: api.github.com
// (or api.<tenant>.ghe.com) for GitHub-hosted, /api/v3 on the same host for GHES.
func apiBaseURL(orgURL *url.URL) string {
	host := strings.ToLower(orgURL.Host)
	switch {
	case host == "github.com" || host == "www.github.com":
		return "https://api.github.com"
	case strings.HasSuffix(host, ".ghe.com"):
		return "https://api." + orgURL.Host
	default:
		return orgURL.Scheme + "://" + orgURL.Host + "/api/v3"
	}
}

// restClient calls the GitHub REST API as a GitHub App installation.
type restClient struct {
	http           *http.Client
	baseURL        string
	org            string
	installationID int64
	jwt            func() (string, error)

	mu          sync.Mutex
	token       string
	tokenExpiry time.Time
}

// installationToken returns a cached installation access token, minting a new
// one when it is close to expiry.
func (c *restClient) installationToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.token != "" && now.Add(tokenRefreshMargin).Before(c.tokenExpiry) {
		return c.token, nil
	}
	jwt, err := c.jwt()
	if err != nil {
		return "", fmt.Errorf("signing app JWT: %w", err)
	}
	var tok struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", c.installationID)
	if err := c.do(ctx, http.MethodPost, path, "Bearer "+jwt, http.StatusCreated, &tok); err != nil {
		return "", fmt.Errorf("creating installation token: %w", err)
	}
	c.token, c.tokenExpiry = tok.Token, tok.ExpiresAt
	return c.token, nil
}

// do sends a REST request and decodes a JSON response with status want into out.
func (c *restClient) do(ctx context.Context, method, path, auth string, want int, out any) error {
	ctx, cancel := context.WithTimeout(ctx, restTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Authorization", auth)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("%s %s: %s: %s", method, req.URL.Path, resp.Status, strings.TrimSpace(string(body)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// restRunner is a runner as GET /orgs/{org}/actions/runners returns it.
type restRunner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Busy   bool   `json:"busy"`
	// RunnerGroupID is missing from older GHES releases.
	RunnerGroupID int `json:"runner_group_id"`
}

// listRunners returns the org runners named after scaleSet that are in its
// runner group.
func (c *restClient) listRunners(ctx context.Context, scaleSet ScaleSet) ([]Runner, error) {
	token, err := c.installationToken(ctx)
	if err != nil {
		return nil, err
	}
	var runners []Runner
	for page := 1; ; page++ {
		var resp struct {
			Runners []restRunner `json:"runners"`
		}
		path := fmt.Sprintf("/orgs/%s/actions/runners?per_page=%d&page=%d", url.PathEscape(c.org), runnersPerPage, page)
		if err := c.do(ctx, http.MethodGet, path, "Bearer "+token, http.StatusOK, &resp); err != nil {
			return nil, fmt.Errorf("listing runners: %w", err)
		}
		for _, r := range resp.Runners {
			if r.RunnerGroupID != 0 && r.RunnerGroupID != scaleSet.RunnerGroupID {
				continue
			}
			profile, id, err := naming.ParseRunnerName(r.Name)
			if err != nil || profile != scaleSet.Name {
				continue
			}
			runners = append(runners, Runner{
				ID:        r.ID,
				Name:      r.Name,
				Online:    r.Status == "online",
				Busy:      r.Busy,
				CreatedAt: id.Timestamp(),
			})
		}
		if len(resp.Runners) < runnersPerPage {
			return runners, nil
		}
	}
}
