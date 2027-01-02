package topology_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	reconcile "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
)

const (
	listLane   = "notifications.envoy.list.*"
	noticeLane = "notifications.envoy.notice.>"
)

// ledFor answers the log's info as a leader of that term would, and counts the updates that pass.
func (h *hub) ledFor(t *testing.T, term time.Duration, updates *int) requestFunc {
	return func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		if subject == "$JS.API.STREAM.UPDATE."+bus.Stream {
			*updates++
		}
		reply, err := h.api.RequestWithContext(ctx, subject, body)
		if err != nil || subject != "$JS.API.STREAM.INFO."+bus.Stream {
			return reply, err
		}
		var answer map[string]any
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return nil, err
		}
		fromLeaderOf(term)(t, answer)
		data, err := json.Marshal(answer)
		return &nats.Msg{Subject: subject, Data: data}, err
	}
}

func (h *hub) logConfig(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	answer, err := h.api.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
	require.NoError(t, err)
	var body struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	require.NoError(t, json.Unmarshal(answer.Data, &body))
	return body.Config
}

func TestApplyLanesAddsTheLanesAndChangesNothingElse(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	own := bus.StreamCarriedSubjects()
	h.modernStreamMade(t, h.modern, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: own, Replicas: 3, Storage: jetstream.FileStorage, MaxBytes: 1 << 30, MaxAge: 72 * time.Hour,
		AllowMsgTTL: true, AllowAtomicPublish: true, AllowBatchPublish: true, Metadata: map[string]string{"fixture": "keep"},
	})
	testnats.AwaitStreamCopies(t, h.admin, bus.Stream, 3)
	before := h.logConfig(t)
	require.JSONEq(t, "true", string(before["allow_batched"]), "the log holds no setting that nats.StreamConfig lacks")
	lanes, updates := []string{listLane, noticeLane}, 0

	_, _, err := reconcile.ApplyLanes(testwait.Context(t), h.ledFor(t, 59*time.Second, &updates), bus.Stream, lanes)
	require.True(t, reconcile.IsMomentary(err), "under a leader of 59 seconds: %v", err)
	require.Zero(t, updates)

	differences, err := reconcile.CheckLanes(testwait.Context(t), h.api, bus.Stream, lanes)
	require.NoError(t, err)
	require.Equal(t, []reconcile.Difference{{Stream: bus.Stream, Lane: listLane}, {Stream: bus.Stream, Lane: noticeLane}}, differences)
	require.Equal(t, "stream ENVOY_NOTIFICATIONS lacks the lane "+listLane, differences[0].String())

	settled := h.ledFor(t, time.Minute, &updates)
	changes, found, err := reconcile.ApplyLanes(testwait.Context(t), settled, bus.Stream, lanes)
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, changes, 1)
	require.Equal(t, "subjects", changes[0].Field)
	after := h.logConfig(t)
	wanted, err := json.Marshal(append(own, lanes...))
	require.NoError(t, err)
	require.JSONEq(t, string(wanted), string(after["subjects"]))
	delete(before, "subjects")
	delete(after, "subjects")
	require.Equal(t, before, after)

	changes, _, err = reconcile.ApplyLanes(testwait.Context(t), settled, bus.Stream, []string{noticeLane, listLane, listLane})
	require.NoError(t, err)
	require.Empty(t, changes)
	require.Equal(t, 1, updates, "updates of the log")

	generation := func() string { return h.stream(t, bus.Stream).Metadata["dispatch.stream-generation"] }
	require.Empty(t, generation())
	for _, stamped := range []string{"a log of no generation", "a log of its own generation"} {
		listener, err := bus.ConnectOwningStream(h.cluster.URLs(), bus.WithReplicas(3))
		require.NoError(t, err, stamped)
		bustest.Close(t, listener)
		require.NotEmpty(t, generation(), "the start of the listener left the log as it was")
		differences, err = reconcile.CheckLanes(testwait.Context(t), h.api, bus.Stream, lanes)
		require.NoError(t, err)
		require.Empty(t, differences, "after a listener started on %s", stamped)
	}
}

func TestLanesOfALogThatCannotTakeThem(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	lanes := []string{listLane, noticeLane}
	missing := []reconcile.Difference{{Stream: bus.Stream, Lane: listLane}, {Stream: bus.Stream, Lane: noticeLane}}

	changes, found, err := reconcile.ApplyLanes(testwait.Context(t), h.api, bus.Stream, lanes)
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, changes)
	differences, err := reconcile.CheckLanes(testwait.Context(t), h.api, bus.Stream, lanes)
	require.NoError(t, err)
	require.Equal(t, missing, differences)

	led := requestFunc(func(context.Context, string, []byte) (*nats.Msg, error) {
		answer := map[string]any{"config": map[string]any{"name": bus.Stream, "num_replicas": 3}}
		fromNoLeader(t, answer)
		data, err := json.Marshal(answer)
		return &nats.Msg{Data: data}, err
	})
	_, _, err = reconcile.ApplyLanes(testwait.Context(t), led, bus.Stream, lanes)
	require.ErrorIs(t, err, bus.ErrNotFromLeader)
	_, err = reconcile.CheckLanes(testwait.Context(t), led, bus.Stream, lanes)
	require.ErrorIs(t, err, bus.ErrNotFromLeader)
	require.ErrorContains(t, err, bus.Stream)

	h.modernStreamMade(t, h.modern, jetstream.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 3, Storage: jetstream.FileStorage, Retention: jetstream.InterestPolicy,
	})
	testnats.AwaitStreamCopies(t, h.admin, bus.Stream, 3)
	updates := 0
	_, _, err = reconcile.ApplyLanes(testwait.Context(t), h.ledFor(t, time.Minute, &updates), bus.Stream, lanes)
	require.ErrorContains(t, err, bus.NotificationsRetentionEnvVar)
	require.False(t, reconcile.IsMomentary(err), "%v", err)
	require.Zero(t, updates)
}
