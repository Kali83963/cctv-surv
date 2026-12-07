// Package bus wraps NATS / JetStream connection setup (REQ-001-7).
package bus

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"campusvision/internal/events"
)

// Connect opens a NATS connection that reconnects forever, plus a JetStream handle.
func Connect(url, name string) (*nats.Conn, jetstream.JetStream, error) {
	nc, err := nats.Connect(url,
		nats.Name(name),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { slog.Warn("nats disconnected", "err", err) }),
		nats.ReconnectHandler(func(c *nats.Conn) { slog.Info("nats reconnected", "url", c.ConnectedUrl()) }),
	)
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(nc,
		jetstream.WithPublishAsyncMaxPending(1024),
		jetstream.WithPublishAsyncErrHandler(func(_ jetstream.JetStream, m *nats.Msg, err error) {
			slog.Warn("async publish failed", "subject", m.Subject, "err", err)
		}),
	)
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	return nc, js, nil
}

// DetectionStreamConfig is the DETECTIONS stream definition (REQ-001-7 r2).
// Interest retention: a message is removed once every consumer has acked it, so the
// stream only holds the unprocessed backlog. MaxAge/MaxBytes are safety caps.
func DetectionStreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:        events.DetectionStream,
		Description: "Per-frame person detections from vision workers (SPEC-004)",
		Subjects:    []string{events.DetectionWildcard},
		Storage:     jetstream.FileStorage,
		Retention:   jetstream.InterestPolicy,
		MaxAge:      24 * time.Hour,
		MaxBytes:    4 << 30,
		Discard:     jetstream.DiscardOld,
	}
}

// EnsureStreams creates or updates the DETECTIONS stream idempotently.
// NATS cannot change an existing stream's retention policy in place; a stream created
// with another policy must be deleted once (see README, "Upgrading the dev stream").
func EnsureStreams(ctx context.Context, js jetstream.JetStream) error {
	_, err := js.CreateOrUpdateStream(ctx, DetectionStreamConfig())
	if err != nil {
		return fmt.Errorf("stream %s: %w", events.DetectionStream, err)
	}
	return nil
}
