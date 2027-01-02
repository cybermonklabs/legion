package topology_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

func denialOff(field string) reconcile.Difference {
	return reconcile.Difference{Stream: bus.Stream, Field: field, Declared: "true", Deployed: "false"}
}

func denialSet(field string) reconcile.Change {
	return reconcile.Change{Stream: bus.Stream, Field: field, From: "false", To: "true"}
}

func (h *hub) logWith(t *testing.T, denyDelete, denyPurge bool) {
	t.Helper()
	h.modernStreamMade(t, h.modern, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 3, Storage: jetstream.FileStorage, MaxBytes: 1 << 30, MaxAge: 72 * time.Hour,
		DenyDelete: denyDelete, DenyPurge: denyPurge, AllowAtomicPublish: true, AllowBatchPublish: true, Metadata: map[string]string{"fixture": "keep"},
	})
	testnats.AwaitStreamCopies(t, h.admin, bus.Stream, 3)
}

func TestApplyDenialsSetsBothAndChangesNothingElse(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	for _, row := range []struct {
		name                  string
		denyDelete, denyPurge bool
		off                   []reconcile.Difference
		set                   []reconcile.Change
	}{
		{"both_off", false, false, []reconcile.Difference{denialOff("deny_delete"), denialOff("deny_purge")}, []reconcile.Change{denialSet("deny_delete"), denialSet("deny_purge")}},
		{"only_purges_denied", false, true, []reconcile.Difference{denialOff("deny_delete")}, []reconcile.Change{denialSet("deny_delete")}},
		{"only_deletes_denied", true, false, []reconcile.Difference{denialOff("deny_purge")}, []reconcile.Change{denialSet("deny_purge")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h.clear(t)
			h.logWith(t, row.denyDelete, row.denyPurge)
			want, updates := h.logConfig(t), 0
			require.JSONEq(t, "true", string(want["allow_batched"]), "the log holds no setting that nats.StreamConfig lacks")

			_, _, err := reconcile.ApplyDenials(testwait.Context(t), h.ledFor(t, 59*time.Second, &updates), bus.Stream)
			require.True(t, reconcile.IsMomentary(err), "under a leader of 59 seconds: %v", err)
			require.Zero(t, updates)
			off, err := reconcile.CheckDenials(testwait.Context(t), h.api, bus.Stream)
			require.NoError(t, err)
			require.Equal(t, row.off, off)

			settled := h.ledFor(t, time.Minute, &updates)
			changes, found, err := reconcile.ApplyDenials(testwait.Context(t), settled, bus.Stream)
			require.NoError(t, err)
			require.True(t, found)
			require.Equal(t, row.set, changes)
			want["deny_delete"], want["deny_purge"] = json.RawMessage("true"), json.RawMessage("true")
			require.Equal(t, want, h.logConfig(t))

			changes, found, err = reconcile.ApplyDenials(testwait.Context(t), settled, bus.Stream)
			require.NoError(t, err)
			require.True(t, found)
			require.Empty(t, changes)
			require.Equal(t, 1, updates, "updates of the log")
			off, err = reconcile.CheckDenials(testwait.Context(t), h.api, bus.Stream)
			require.NoError(t, err)
			require.Empty(t, off)
		})
	}
	require.Equal(t, "stream ENVOY_NOTIFICATIONS: deny_delete is false, declared true", denialOff("deny_delete").String())
	require.Equal(t, "stream ENVOY_NOTIFICATIONS: set deny_purge from false to true", denialSet("deny_purge").String())

	for _, stamped := range []string{"a log of no generation", "a log of its own generation"} {
		listener, err := bus.ConnectOwningStream(h.cluster.URLs(), bus.WithReplicas(3))
		require.NoError(t, err, stamped)
		bustest.Close(t, listener)
		off, err := reconcile.CheckDenials(testwait.Context(t), h.api, bus.Stream)
		require.NoError(t, err)
		require.Empty(t, off, "after a listener started on %s", stamped)
	}
}

func TestDenialsOfALogThatCannotTakeThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	changes, found, err := reconcile.ApplyDenials(testwait.Context(t), h.api, bus.Stream)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, changes)
	off, err := reconcile.CheckDenials(testwait.Context(t), h.api, bus.Stream)
	require.NoError(t, err)
	require.Empty(t, off)

	unled := requestFunc(func(context.Context, string, []byte) (*nats.Msg, error) {
		answer := map[string]any{"config": map[string]any{"name": bus.Stream, "num_replicas": 3}}
		fromNoLeader(t, answer)
		data, err := json.Marshal(answer)
		return &nats.Msg{Data: data}, err
	})
	_, _, err = reconcile.ApplyDenials(testwait.Context(t), unled, bus.Stream)
	require.ErrorIs(t, err, bus.ErrNotFromLeader)
	_, err = reconcile.CheckDenials(testwait.Context(t), unled, bus.Stream)
	require.ErrorIs(t, err, bus.ErrNotFromLeader)

	h.logWith(t, false, false)
	updates := 0
	settled := h.ledFor(t, time.Minute, &updates)
	unanswered := requestFunc(func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.UPDATE."+bus.Stream {
			return &nats.Msg{Data: []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)}, nil
		}
		return settled(ctx, subject, body)
	})
	changes, _, err = reconcile.ApplyDenials(testwait.Context(t), unanswered, bus.Stream)
	require.Empty(t, changes)
	require.True(t, reconcile.IsMomentary(err), "%v", err)
	var write *reconcile.UnansweredWrite
	require.ErrorAs(t, err, &write)
	require.Equal(t, []reconcile.Change{denialSet("deny_delete"), denialSet("deny_purge")}, write.Changes)

	h.clear(t)
	h.modernStreamMade(t, h.modern, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 3, Storage: jetstream.FileStorage, AllowRollup: true,
	})
	testnats.AwaitStreamCopies(t, h.admin, bus.Stream, 3)
	_, _, err = reconcile.ApplyDenials(testwait.Context(t), settled, bus.Stream)
	require.ErrorContains(t, err, "roll-ups require the purge permission")
	require.False(t, reconcile.IsMomentary(err), "%v", err)
}
