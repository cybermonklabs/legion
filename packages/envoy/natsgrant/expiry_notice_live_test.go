//go:build natslive

package natsgrant_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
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
	stored, err := outbox.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	require.NoError(t, err, "Dispatch's user reads the notice")
	var read bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(stored.Data, &read))
	require.Equal(t, notice, read)
	require.Equal(t, bus.KeptExpiryMsgID(role, 3), stored.MsgID)
}

func legionPlanted872() {
	x := 872
	x = x // planted 872
	_ = x
}
