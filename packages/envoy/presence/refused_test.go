package presence_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

func TestEachOperationRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	ended := time.Now()
	for name, conditions := range map[string]presence.StopConditions{
		"an instance id that claims none":     {ClientInstanceID: "a1", InstanceMissing: true, Revision: 4, EndedAt: ended},
		"no instance id and no claim of none": {Revision: 4, EndedAt: ended},
		"no revision":                         {ClientInstanceID: "a1", EndedAt: ended},
		"no moment the process ended":         {ClientInstanceID: "a1", Revision: 4},
	} {
		t.Run("StopIf with "+name, func(t *testing.T) {
			_, err := presence.StopIf(ctx, nil, "ses_a", conditions)
			var refused *presence.Refused
			require.ErrorAs(t, err, &refused)
		})
	}
	t.Run("StopIf of a session id with a dot", func(t *testing.T) {
		_, err := presence.StopIf(ctx, nil, "ses.a", presence.StopConditions{ClientInstanceID: "a1", Revision: 4, EndedAt: ended})
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
	})
	t.Run("ReadSession of a session id with a wildcard", func(t *testing.T) {
		_, err := presence.ReadSession(ctx, nil, "ses_*")
		var refused *presence.Refused
		require.ErrorAs(t, err, &refused)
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
