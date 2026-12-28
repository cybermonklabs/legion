//go:build natslive

package natsgrant_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func checkExpiryNoticeReadBack(t *testing.T, hub expiryGrantHub) {
	t.Helper()
	ctx := testnats.Context(t)
	const role = "typed-expiry-grant"
	notice := bus.KeptCopyExpiry{EventID: "dispatch-7", SourceEventID: "7", Role: role, Attempt: 1, DedupeKey: "dispatch-7", Sequence: 3, KeptAt: 1, DroppedAt: 2}
	require.NoError(t, hub.owner.PublishKeptCopyExpiry(ctx, notice))
	outbox, err := bus.Connect([]string{hub.uri}, bus.WithName("dispatch"), seedEnvironment(hub.dispatch))
	require.NoError(t, err, "Dispatch's user connects")
	t.Cleanup(outbox.Close)
	stored, err := bustest.NextStored(ctx, outbox, bus.KeptExpiredSubject(role), 1)
	require.NoError(t, err, "Dispatch's user reads the notice on the subject the previous release reads")
	var read bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(stored.Data, &read))
	require.Equal(t, notice, read)
	require.Equal(t, bus.KeptExpiryMsgID(role, 3, notice.EventID), stored.MsgID)
	taken, err := outbox.TakeKeptNotices(ctx, 2)
	require.NoError(t, err, "Dispatch's user pulls the notice from its durable")
	require.Len(t, taken, 1, "Dispatch's durable holds the one notice")
	require.Equal(t, bus.KeptNoticeExpiredSubject(role), taken[0].Subject)
	var pulled bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(taken[0].Data, &pulled))
	require.Equal(t, notice, pulled)
	require.NoError(t, taken[0].Ack(), "Dispatch's user acknowledges the notice")
}
