package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func TestRenew(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	recovery := reconcile.Recovery{Before: "before", Through: 7, At: time.Date(2026, 12, 30, 10, 0, 0, 5, time.UTC)}
	made := func(t *testing.T, metadata map[string]string) map[string]json.RawMessage {
		t.Helper()
		if err := h.js.DeleteStream(bus.Stream); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatal(err)
		}
		_, err := h.js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.envoy.issue.>"}, MaxAge: 72 * time.Hour, Duplicates: time.Hour, Metadata: metadata})
		require.NoError(t, err)
		return h.logConfig(t)
	}
	metadataOf := func(t *testing.T, config map[string]json.RawMessage) (metadata map[string]string) {
		t.Helper()
		require.NoError(t, json.Unmarshal(config["metadata"], &metadata))
		return metadata
	}
	read := func(t *testing.T, conn reconcile.Requester) reconcile.Identity {
		t.Helper()
		identity, err := reconcile.ReadIdentity(testwait.Context(t), conn, bus.Stream)
		require.NoError(t, err)
		return identity
	}

	t.Run("changes-the-four-values-alone", func(t *testing.T) {
		want := made(t, map[string]string{bus.StreamIDMetadataKey: "before", "fixture": "keep", topology.RecoveryMetadataPrefix + "before": "long before", topology.RecoveryMetadataPrefix + "through": "3", topology.RecoveryMetadataPrefix + "at": "2026-12-01T00:00:00Z"})
		identity := read(t, h.api)
		require.Equal(t, reconcile.Recovery{Before: "long before", Through: 3, At: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}, identity.Recovery)
		require.NoError(t, identity.Renew(testwait.Context(t), h.api, "after", recovery))
		got := h.logConfig(t)
		metadata := metadataOf(t, want)
		metadata[bus.StreamIDMetadataKey] = "after"
		metadata[topology.RecoveryMetadataPrefix+"before"] = "before"
		metadata[topology.RecoveryMetadataPrefix+"through"] = "7"
		metadata[topology.RecoveryMetadataPrefix+"at"] = "2026-12-30T10:00:00.000000005Z"
		require.Equal(t, metadata, metadataOf(t, got))
		delete(want, "metadata")
		delete(got, "metadata")
		require.Equal(t, want, got)
	})

	t.Run("holds-though-the-answer-is-lost", func(t *testing.T) {
		made(t, map[string]string{bus.StreamIDMetadataKey: "before"})
		deaf := requestFunc(func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
			reply, err := h.api.RequestWithContext(ctx, subject, body)
			if subject == "$JS.API.STREAM.UPDATE."+bus.Stream {
				return nil, nats.ErrTimeout
			}
			return reply, err
		})
		require.NoError(t, read(t, h.api).Renew(testwait.Context(t), deaf, "after", recovery))
		require.Equal(t, "after", metadataOf(t, h.logConfig(t))[bus.StreamIDMetadataKey])
	})

	t.Run("leaves-changed-settings", func(t *testing.T) {
		made(t, map[string]string{bus.StreamIDMetadataKey: "before"})
		identity := read(t, h.api)
		h.updateStream(t, bus.Stream, func(c *nats.StreamConfig) { c.MaxAge = 71 * time.Hour })
		want := h.logConfig(t)
		require.ErrorIs(t, identity.Renew(testwait.Context(t), h.api, "after", recovery), reconcile.ErrSettingsChanged)
		require.Equal(t, want, h.logConfig(t))
	})

	t.Run("trusts-no-young-leader", func(t *testing.T) {
		want := made(t, map[string]string{bus.StreamIDMetadataKey: "before"})
		updates := 0
		_, err := reconcile.ReadIdentity(testwait.Context(t), h.ledFor(t, 59*time.Second, &updates), bus.Stream)
		require.ErrorContains(t, err, "has led it for less than 1m0s")
		require.True(t, reconcile.IsMomentary(err))
		err = read(t, h.ledFor(t, time.Minute, &updates)).Renew(testwait.Context(t), h.ledFor(t, 59*time.Second, &updates), "after", recovery)
		require.ErrorContains(t, err, "has led it for less than 1m0s")
		require.Zero(t, updates)
		require.Equal(t, want, h.logConfig(t))
	})

	t.Run("needs-an-identity", func(t *testing.T) {
		made(t, nil)
		_, err := reconcile.ReadIdentity(testwait.Context(t), h.api, bus.Stream)
		require.ErrorIs(t, err, bus.ErrNoStreamID)
	})

	t.Run("needs-the-stream", func(t *testing.T) {
		made(t, nil)
		require.NoError(t, h.js.DeleteStream(bus.Stream))
		_, err := reconcile.ReadIdentity(testwait.Context(t), h.api, bus.Stream)
		require.ErrorIs(t, err, nats.ErrStreamNotFound)
	})
}
