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
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/actions/scaleset"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
)

// systemName identifies the scaler to GitHub in the scale set client's user agent.
const systemName = "cue-gha-scaler"

// ScalesetClient is a Client backed by the scale set API and the GitHub REST API.
type ScalesetClient struct {
	ss            *scaleset.Client
	rest          *restClient
	runnerGroupID int
	owner         string
	logger        *slog.Logger
}

var _ Client = (*ScalesetClient)(nil)

// New returns a client for the organization in cfg, authenticated as the
// GitHub App. It loads the App private key and the optional CA bundle, and
// resolves the runner group, failing if any of them is invalid.
func New(ctx context.Context, cfg config.GitHub, logger *slog.Logger) (*ScalesetClient, error) {
	key, err := loadPrivateKey(cfg.App.PrivateKeyFile)
	if err != nil {
		return nil, err
	}
	rootCAs, err := loadRootCAs(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	orgURL, err := url.Parse(strings.TrimSuffix(cfg.URL, "/"))
	if err != nil {
		return nil, fmt.Errorf("github.url: %w", err)
	}
	jwt := func() (string, error) { return appJWT(cfg.App.ClientID, key, time.Now()) }
	httpClient := scaleset.NewHTTPClient(scaleset.HTTPClientConfig{RootCAs: rootCAs})
	ss, err := scaleset.NewClientWithJWTProvider(
		scaleset.ClientWithJWTProviderConfig{
			GitHubConfigURL: orgURL.String(),
			InstallationID:  cfg.App.InstallationID,
			SystemInfo:      scaleset.SystemInfo{System: systemName},
		},
		scaleset.JWTProviderFunc(func(context.Context) (string, error) { return jwt() }),
		scaleset.WithHTTPClient(httpClient),
		scaleset.WithLogger(logger.With("component", "scaleset")),
	)
	if err != nil {
		return nil, fmt.Errorf("scale set client: %w", err)
	}
	owner, err := os.Hostname()
	if err != nil {
		owner = systemName
	}
	c := &ScalesetClient{
		ss: ss,
		rest: &restClient{
			http:           httpClient,
			baseURL:        apiBaseURL(orgURL),
			org:            strings.TrimPrefix(orgURL.Path, "/"),
			installationID: cfg.App.InstallationID,
			jwt:            jwt,
		},
		owner:  owner,
		logger: logger,
	}
	if c.runnerGroupID, err = c.resolveRunnerGroup(ctx, cfg.RunnerGroup); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *ScalesetClient) resolveRunnerGroup(ctx context.Context, name string) (int, error) {
	// The default runner group always has ID 1.
	if strings.EqualFold(name, scaleset.DefaultRunnerGroup) {
		return 1, nil
	}
	g, err := c.ss.GetRunnerGroupByName(ctx, name)
	if err != nil {
		return 0, fmt.Errorf("github.runnerGroup %q: %w", name, err)
	}
	return g.ID, nil
}

// EnsureScaleSet implements Client.
func (c *ScalesetClient) EnsureScaleSet(ctx context.Context, name string, labels []string) (ScaleSet, error) {
	want := scaleset.RunnerScaleSet{
		Name:          name,
		RunnerGroupID: c.runnerGroupID,
		Labels:        []scaleset.Label{{Name: name, Type: "System"}},
		// Ephemeral runners must not spend their single job self-updating.
		RunnerSetting: scaleset.RunnerSetting{DisableUpdate: true},
	}
	for _, l := range labels {
		want.Labels = append(want.Labels, scaleset.Label{Name: l, Type: "System"})
	}
	got, err := c.ss.GetRunnerScaleSet(ctx, c.runnerGroupID, name)
	switch {
	case err != nil:
		return ScaleSet{}, fmt.Errorf("getting scale set %q: %w", name, err)
	case got == nil:
		if got, err = c.ss.CreateRunnerScaleSet(ctx, &want); err != nil {
			return ScaleSet{}, fmt.Errorf("creating scale set %q: %w", name, err)
		}
		c.logger.Info("created scale set", "name", name, "id", got.ID)
	case drifted(got, &want):
		id := got.ID
		if got, err = c.ss.UpdateRunnerScaleSet(ctx, id, &want); err != nil {
			return ScaleSet{}, fmt.Errorf("updating scale set %q: %w", name, err)
		}
		c.logger.Info("updated scale set", "name", name, "id", id)
	}
	// GitHub versions without multi-label scale sets drop extra labels silently.
	if !sameLabels(got.Labels, want.Labels) {
		return ScaleSet{}, fmt.Errorf("scale set %q: GitHub kept labels %v, want %v; it may not support extra scale set labels",
			name, labelNames(got.Labels), labelNames(want.Labels))
	}
	return ScaleSet{ID: got.ID, Name: name, RunnerGroupID: c.runnerGroupID}, nil
}

// drifted reports whether got differs from want in any setting the scaler owns.
func drifted(got, want *scaleset.RunnerScaleSet) bool {
	return got.RunnerGroupID != want.RunnerGroupID || got.RunnerSetting != want.RunnerSetting ||
		!sameLabels(got.Labels, want.Labels)
}

// sameLabels reports whether got and want have the same label names. GitHub
// matches labels case-insensitively and doesn't keep their order.
func sameLabels(got, want []scaleset.Label) bool {
	norm := func(labels []scaleset.Label) []string {
		names := labelNames(labels)
		for i, n := range names {
			names[i] = strings.ToLower(n)
		}
		slices.Sort(names)
		return names
	}
	return slices.Equal(norm(got), norm(want))
}

func labelNames(labels []scaleset.Label) []string {
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = l.Name
	}
	return names
}

// GenerateJIT implements Client.
func (c *ScalesetClient) GenerateJIT(ctx context.Context, scaleSetID int, runnerName string) (JIT, error) {
	cfg, err := c.ss.GenerateJitRunnerConfig(ctx, &scaleset.RunnerScaleSetJitRunnerSetting{Name: runnerName}, scaleSetID)
	if err != nil {
		return JIT{}, fmt.Errorf("generating JIT config for %s: %w", runnerName, err)
	}
	if cfg.Runner == nil || cfg.EncodedJITConfig == "" {
		return JIT{}, fmt.Errorf("generating JIT config for %s: incomplete response", runnerName)
	}
	return JIT{RunnerID: int64(cfg.Runner.ID), EncodedConfig: cfg.EncodedJITConfig}, nil
}

// ListRunners implements Client.
func (c *ScalesetClient) ListRunners(ctx context.Context, scaleSet ScaleSet) ([]Runner, error) {
	return c.rest.listRunners(ctx, scaleSet)
}

// RemoveRunner implements Client.
func (c *ScalesetClient) RemoveRunner(ctx context.Context, runnerID int64) error {
	err := c.ss.RemoveRunner(ctx, runnerID)
	switch {
	case errors.Is(err, scaleset.JobStillRunningError):
		return fmt.Errorf("removing runner %d: %w", runnerID, ErrBusy)
	case err == nil, errors.Is(err, scaleset.RunnerNotFoundError), errors.Is(err, scaleset.NotFoundError):
		return nil
	default:
		return fmt.Errorf("removing runner %d: %w", runnerID, err)
	}
}

// RemoveRunnerByName implements Client.
func (c *ScalesetClient) RemoveRunnerByName(ctx context.Context, runnerName string) error {
	r, err := c.ss.GetRunnerByName(ctx, runnerName)
	if err != nil {
		return fmt.Errorf("looking up runner %s: %w", runnerName, err)
	}
	if r == nil {
		return nil
	}
	return c.RemoveRunner(ctx, int64(r.ID))
}
