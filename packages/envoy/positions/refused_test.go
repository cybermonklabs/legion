package positions_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/positions"
)

func TestEachWriteRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	legacy := native.LegacyPosition{SourceStreamID: "n7Kd2pQwZr9xLmTa", SourceSeq: 1187}
	refusedBeforeSending := func(t *testing.T, err error, what string) {
		t.Helper()
		require.Error(t, err, what)
		var refused *positions.Refused
		require.ErrorAs(t, err, &refused, what)
	}
	refusedBeforeSending(t, positions.DeleteLegacy(ctx, nil, "ses_a", 0), "a delete at revision 0")
	refusedBeforeSending(t, positions.DeleteLegacy(ctx, nil, "ses.a", 4), "a delete under a session id with a dot")
	_, err := positions.UpdateLegacy(ctx, nil, "ses.a", legacy, 0)
	refusedBeforeSending(t, err, "a write under a session id with a dot")
	_, err = positions.UpdateLegacy(ctx, nil, "ses_a", native.LegacyPosition{SourceStreamID: "m4Hs 8vBn", SourceSeq: 1}, 4)
	refusedBeforeSending(t, err, "a write of a stream identity with a space")
	_, err = positions.UpdateNative(ctx, nil, native.NativePosition{
		MailboxStreamID: "m4Hs8vBnYe2cXqRu", MailboxSubject: "notifications.envoy.mailbox.role.INFRA.legion-infra-controller",
		SourceStreamID: "n7Kd2pQwZr9xLmTa", SourceSeq: 1203, Outcome: native.OutcomeGap,
	}, 0)
	refusedBeforeSending(t, err, "a write of a role mailbox's position")
	_, err = positions.UpdateNative(ctx, nil, native.NativePosition{
		MailboxStreamID: "m4Hs8vBnYe2cXqRu",
		MailboxSubject:  "notifications.envoy.mailbox.session.ses_a.c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace",
		SourceSeq:       1203, Outcome: native.OutcomeHandled,
	}, 4)
	refusedBeforeSending(t, err, "a write of a source sequence with no source stream identity")
}
