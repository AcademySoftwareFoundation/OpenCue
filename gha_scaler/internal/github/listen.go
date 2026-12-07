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
	"time"

	"github.com/actions/scaleset"
	"github.com/actions/scaleset/listener"
)

// closeTimeout bounds deleting the message session on shutdown.
const closeTimeout = 30 * time.Second

// Listen implements Client.
func (c *ScalesetClient) Listen(ctx context.Context, scaleSet ScaleSet, maxRunners int, s Scaler) error {
	logger := c.logger.With("scaleSet", scaleSet.Name)
	session, err := c.ss.MessageSessionClient(ctx, scaleSet.ID, c.owner)
	if err != nil {
		if errors.Is(err, scaleset.ConflictError) {
			return fmt.Errorf("scale set %q: %w: %w", scaleSet.Name, ErrSessionConflict, err)
		}
		return fmt.Errorf("scale set %q: opening message session: %w", scaleSet.Name, err)
	}
	// Deleting the session lets a restarted scaler attach immediately.
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		if err := session.Close(closeCtx); err != nil {
			logger.Warn("closing message session", "err", err)
		}
	}()

	l, err := listener.New(session, listener.Config{
		ScaleSetID: scaleSet.ID,
		MaxRunners: maxRunners,
		// The listener logs every poll at info.
		Logger: slog.New(demoteInfo{logger.Handler()}).With("component", "listener"),
	})
	if err != nil {
		return fmt.Errorf("scale set %q: %w", scaleSet.Name, err)
	}
	err = l.Run(ctx, &acquiringScaler{scaler: s, session: session})
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("scale set %q: listener: %w", scaleSet.Name, err)
}

// acquiringScaler adapts a Scaler to the listener: it acquires every available
// job and replaces empty polls with the last statistics.
type acquiringScaler struct {
	scaler  Scaler
	session listener.Client
	stats   *scaleset.RunnerScaleSetStatistic
}

func (a *acquiringScaler) Scale(ctx context.Context, msg *scaleset.RunnerScaleSetMessage) error {
	if msg == nil {
		if a.stats == nil {
			return nil
		}
		msg = &scaleset.RunnerScaleSetMessage{MessageID: EmptyPollMessageID}
	}
	if msg.Statistics != nil {
		a.stats = msg.Statistics
	} else if a.stats == nil {
		return errors.New("message without statistics")
	}
	m := *msg
	m.Statistics = a.stats

	if len(m.JobAvailableMessages) > 0 {
		ids := make([]int64, len(m.JobAvailableMessages))
		for i, j := range m.JobAvailableMessages {
			ids[i] = j.RunnerRequestID
		}
		if _, err := a.session.AcquireJobs(ctx, ids); err != nil {
			return fmt.Errorf("acquiring jobs: %w", err)
		}
	}
	return a.scaler.Scale(ctx, &m)
}

// demoteInfo is a slog handler that logs info records at debug.
type demoteInfo struct{ slog.Handler }

func (h demoteInfo) Enabled(ctx context.Context, level slog.Level) bool {
	if level == slog.LevelInfo {
		level = slog.LevelDebug
	}
	return h.Handler.Enabled(ctx, level)
}

func (h demoteInfo) Handle(ctx context.Context, r slog.Record) error {
	if r.Level == slog.LevelInfo {
		r.Level = slog.LevelDebug
	}
	return h.Handler.Handle(ctx, r)
}

func (h demoteInfo) WithAttrs(attrs []slog.Attr) slog.Handler {
	return demoteInfo{h.Handler.WithAttrs(attrs)}
}

func (h demoteInfo) WithGroup(name string) slog.Handler {
	return demoteInfo{h.Handler.WithGroup(name)}
}
