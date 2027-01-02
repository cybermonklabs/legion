package topology_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The move of the log lets a store take no message, or fills a mirror of it. An apply on the declared table
// leaves both as they are and says so, and a check finds no difference. Without the move's mark the same
// limit is raised and the same mirror becomes a store of its own.
func TestApplyLeavesAStoreOfTheMoveAsItIs(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	held, mirror := rowNamed(t, topology.CICopiesStream), rowNamed(t, topology.CIReceiptsStream)
	rows := []topology.Store{held, mirror}
	h.applied(t, []topology.Store{held})
	h.cluster.CreateStream(t, nats.StreamConfig{Name: "ORIGIN", Subjects: []string{"origin.>"}, Storage: nats.FileStorage, Replicas: 3})
	marked := map[string]string{topology.LogMoveMetadataKey: "the move"}

	limited := held.Config()
	limited.MaxMsgs, limited.Metadata = 1, marked
	_, err := h.admin.UpdateStream(&limited)
	require.NoError(t, err)
	filling := mirror.Config()
	filling.Subjects, filling.Duplicates, filling.Metadata, filling.Mirror = nil, 0, marked, &nats.StreamSource{Name: "ORIGIN"}
	h.cluster.CreateStream(t, filling)

	changes, err := h.apply(t, rows)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Change{{Stream: held.Name(), Moving: true}, {Stream: mirror.Name(), Moving: true}}, changes)
	require.Contains(t, changes[0].String(), "left as it is")
	require.Empty(t, h.check(t, rows))
	info, err := h.admin.StreamInfo(held.Name())
	require.NoError(t, err)
	require.EqualValues(t, 1, info.Config.MaxMsgs)
	info, err = h.admin.StreamInfo(mirror.Name())
	require.NoError(t, err)
	require.NotNil(t, info.Config.Mirror)

	limited.Metadata, filling.Metadata = nil, nil
	for _, config := range []*nats.StreamConfig{&limited, &filling} {
		_, err := h.admin.UpdateStream(config)
		require.NoError(t, err)
	}
	require.NotEmpty(t, h.check(t, rows), "without the mark")
	h.applied(t, rows)
	info, err = h.admin.StreamInfo(held.Name())
	require.NoError(t, err)
	require.EqualValues(t, -1, info.Config.MaxMsgs)
	info, err = h.admin.StreamInfo(mirror.Name())
	require.NoError(t, err)
	require.Nil(t, info.Config.Mirror)
}

// The move fills a mirror of the log. A run turns on neither of its two locks, which nobody can turn off again, and adds
// no lane to it, and a check finds no difference. Without the move's mark it turns on both locks.
func TestALogOfTheMoveGetsNoLockAndNoLane(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.cluster.CreateStream(t, nats.StreamConfig{Name: "ORIGIN", Subjects: []string{"origin.>"}, Storage: nats.FileStorage, Replicas: 3})
	filling := nats.StreamConfig{
		Name: bus.Stream, Storage: nats.FileStorage, Replicas: 3, Discard: nats.DiscardNew, Mirror: &nats.StreamSource{Name: "ORIGIN"},
		Metadata: map[string]string{topology.LogMoveMetadataKey: "the move"},
	}
	h.cluster.CreateStream(t, filling)
	updates := 0
	settled := h.ledFor(t, time.Hour, &updates)
	lanes := []string{"notifications.lane.>"}
	left := []reconcile.Change{{Stream: bus.Stream, Moving: true}}

	changes, found, err := reconcile.ApplyDenials(testwait.Context(t), settled, bus.Stream)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, left, changes)
	changes, found, err = reconcile.ApplyLanes(testwait.Context(t), settled, bus.Stream, lanes)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, left, changes)
	off, err := reconcile.CheckDenials(testwait.Context(t), h.api, bus.Stream)
	require.NoError(t, err)
	require.Empty(t, off)
	off, err = reconcile.CheckLanes(testwait.Context(t), h.api, bus.Stream, lanes)
	require.NoError(t, err)
	require.Empty(t, off)
	info, err := h.admin.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.False(t, info.Config.DenyDelete || info.Config.DenyPurge)
	require.Zero(t, updates)

	filling.Metadata = nil
	_, err = h.admin.UpdateStream(&filling)
	require.NoError(t, err)
	changes, _, err = reconcile.ApplyDenials(testwait.Context(t), settled, bus.Stream)
	require.NoError(t, err)
	require.Len(t, changes, 2, "without the mark")
}
