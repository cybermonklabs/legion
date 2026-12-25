//go:build natslive

package natsgrant_test

import (
	"encoding/json"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func checkExpiryNoticeReadBack(t *testing.T, hub expiryGrantHub) {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := hub.owner.Conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	require.NoError(t, err)
	notice := bus.KeptCopyExpiry{EventID: "dispatch-7", SourceEventID: "7", Role: expiryNoticeRole, Attempt: 1, DedupeKey: "dispatch-7", Sequence: 3, KeptAt: 1, DroppedAt: 2}
	require.NoError(t, hub.owner.PublishKeptCopyExpiry(ctx, notice))
	outbox, err := bus.Connect([]string{hub.uri}, bus.WithName("dispatch"), seedEnvironment(hub.dispatch))
	require.NoError(t, err, "Dispatch's user connects")
	t.Cleanup(outbox.Close)
	stored, err := outbox.NextStoredMessage(ctx, expiryNoticeSubjects, info.State.LastSeq+1)
	require.NoError(t, err, "Dispatch's user reads the notice")
	var read bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(stored.Data, &read))
	require.Equal(t, notice, read)
	require.Equal(t, bus.KeptExpiryMsgID(expiryNoticeRole, 3), stored.MsgID)
}
