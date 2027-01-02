package presence_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestEachOperationRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	t.Run("ReadSession of a session id with a wildcard", func(t *testing.T) {
		_, err := presence.ReadSession(ctx, nil, "ses_*")
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	t.Run("ReadSessions of more ids than one query may name", func(t *testing.T) {
		sids := make([]string, listenerwire.MaxSessionQueryIDs+1)
		for i := range sids {
			sids[i] = fmt.Sprintf("ses_%d", i)
		}
		sessions, err := presence.ReadSessions(ctx, nil, sids)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
		require.Nil(t, sessions)
	})
	record := native.Presence{SessionID: "ses_a", ClientInstanceID: "a1", Plugin: "@sjawhar/pi-envoy", PluginVersion: "0.42.0", Host: "devbox", Dir: "/work"}
	t.Run("Write of another session's record", func(t *testing.T) {
		_, err := presence.Write(ctx, nil, "ses_b", record)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	t.Run("End of a session id with a dot", func(t *testing.T) {
		var refused *presence.Refused
		require.ErrorAs(t, presence.End(ctx, nil, "ses.a", "a1"), &refused)
	})
	t.Run("End of a process with no instance id", func(t *testing.T) {
		var refused *presence.Refused
		require.ErrorAs(t, presence.End(ctx, nil, "ses_a", ""), &refused)
	})
	t.Run("Write of a record the codec refuses", func(t *testing.T) {
		bad := record
		bad.Capabilities = []string{"Aside"}
		_, err := presence.Write(ctx, nil, "ses_a", bad)
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
}
