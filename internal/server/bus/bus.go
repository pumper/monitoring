// Package bus wraps the monitoring JetStream instance (never the PBX's NATS).
package bus

import (
	"context"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Stream and subjects.
const (
	Stream          = "MONITORING_EVENTS"
	SubjectPrefix   = "mon.events."
	SubjLifecycle   = SubjectPrefix + "lifecycle"
	SubjSystem      = SubjectPrefix + "system"
	SubjHealth      = SubjectPrefix + "health"
	SubjGap         = SubjectPrefix + "gap"
	ConsumerProcess = "processor"
)

// Config for the stream.
type Config struct {
	URL             string
	MaxBytes        int64         // default 20 GiB
	MaxAge          time.Duration // default 48h
	DuplicateWindow time.Duration // default 30m (> agent retry horizon)
	Replicas        int           // default 1
}

// Connect connects and ensures the stream exists with the configured limits.
func Connect(ctx context.Context, c Config, name string) (*nats.Conn, jetstream.JetStream, error) {
	if c.MaxBytes == 0 {
		c.MaxBytes = 20 << 30
	}
	if c.MaxAge == 0 {
		c.MaxAge = 48 * time.Hour
	}
	if c.DuplicateWindow == 0 {
		c.DuplicateWindow = 30 * time.Minute
	}
	if c.Replicas == 0 {
		c.Replicas = 1
	}
	nc, err := nats.Connect(c.URL, nats.Name(name), nats.MaxReconnects(-1), nats.ReconnectWait(time.Second),
		nats.RetryOnFailedConnect(true))
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	_, err = js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       Stream,
		Subjects:   []string{SubjectPrefix + ">"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxBytes:   c.MaxBytes,
		MaxAge:     c.MaxAge,
		Duplicates: c.DuplicateWindow,
		Replicas:   c.Replicas,
		Discard:    jetstream.DiscardOld,
	})
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream stream: %w", err)
	}
	return nc, js, nil
}

// SubjectFor maps an event kind to its subject.
func SubjectFor(kind string) string { return SubjectPrefix + kind }
