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

// Command cue-gha-scaler launches ephemeral GitHub Actions runners as OpenCue
// jobs, matching the demand of one GitHub scale set per configured profile.
//
// Usage:
//
//	cue-gha-scaler -config <path> [-log-level info] [-log-format json]
//
// It stops on SIGINT or SIGTERM, closing its listener sessions and leaving
// running runners to finish their jobs.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/app"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/config"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/cue"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/github"
	"github.com/AcademySoftwareFoundation/OpenCue/gha_scaler/internal/metrics"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("cue-gha-scaler", flag.ContinueOnError)
	configPath := fs.String("config", "", "path to the YAML configuration (required)")
	logLevel := fs.String("log-level", "info", "log level: debug, info, warn or error")
	logFormat := fs.String("log-format", "json", "log format: text or json")
	showVersion := fs.Bool("version", false, "print the version and exit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Println(version)
		return 0
	}
	if *configPath == "" {
		fmt.Fprintln(os.Stderr, "-config is required")
		fs.Usage()
		return 2
	}
	logger, err := newLogger(os.Stderr, *logLevel, *logFormat)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	slog.SetDefault(logger)

	if err := serve(*configPath, logger); err != nil {
		logger.Error("fatal", "err", err)
		return 1
	}
	logger.Info("stopped")
	return 0
}

// serve runs the scaler until SIGINT or SIGTERM. Startup failures are returned
// rather than retried: they are configuration errors or GitHub outages, and
// the supervisor restarts the process with its own backoff.
func serve(configPath string, logger *slog.Logger) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal terminates immediately.
	context.AfterFunc(ctx, stop)

	cueClient, err := cue.Dial(cfg.Cuebot)
	if err != nil {
		return fmt.Errorf("cuebot: %w", err)
	}
	defer cueClient.Close()
	gh, err := github.New(ctx, cfg.GitHub, logger)
	if err != nil {
		return fmt.Errorf("github: %w", err)
	}
	a, err := app.New(ctx, app.Options{
		Config:  cfg,
		GitHub:  gh,
		Cue:     cueClient,
		Metrics: metrics.New(version),
		Logger:  logger,
	})
	if err != nil {
		return err
	}
	logger.Info("starting", "version", version, "profiles", len(cfg.Profiles))
	return a.Run(ctx)
}

func newLogger(w io.Writer, level, format string) (*slog.Logger, error) {
	var lvl slog.Level
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("-log-level: unknown level %q", level)
	}
	opts := &slog.HandlerOptions{Level: lvl}
	switch format {
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("-log-format: unknown format %q", format)
	}
}
