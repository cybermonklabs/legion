package positions_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
)

// Each write refuses, before it sends anything, what names no one key or no record the codec
// takes: the writes are handed no connection, so a request would fail as an *Outage
// (nats.ErrInvalidConnection), never as the *Refused each row requires. A delete at revision 0,
// which would name a key whose subject holds nothing, is refused, and so are a session id that is
// no one subject token, a legacy position the codec refuses and a native position whose mailbox
// subject is no session context's.
func TestEachWriteRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	legacy := native.LegacyPosition{SourceStreamID: "n7Kd2pQwZr9xLmTa", SourceSeq: 1187}
	// refusedBeforeSending requires err to be the refusal of a write this package made before
	// sending it.
	refusedBeforeSending := func(t *testing.T, err error, what string) {
		t.Helper()
		require.Error(t, err, what)
		var refused *positions.Refused
		require.ErrorAs(t, err, &refused, what)
	}
	refusedBeforeSending(t, positions.DeleteLegacy(ctx, nil, "ses_a", 0), "a delete at revision 0")
	refusedBeforeSending(t, positions.DeleteLegacy(ctx, nil, "ses.a", 4), "a delete under a session id with a dot")
	_, err := positions.WriteLegacy(ctx, nil, "ses.a", legacy)
	refusedBeforeSending(t, err, "a write under a session id with a dot")
	_, err = positions.UpdateLegacy(ctx, nil, "ses_a", native.LegacyPosition{SourceStreamID: "m4Hs 8vBn", SourceSeq: 1}, 4)
	refusedBeforeSending(t, err, "a write of a stream identity with a space")
	_, err = positions.WriteNative(ctx, nil, native.NativePosition{
		MailboxStreamID: "m4Hs8vBnYe2cXqRu", MailboxSubject: "notifications.envoy.mailbox.role.INFRA.legion-infra-controller",
		SourceStreamID: "n7Kd2pQwZr9xLmTa", Outcome: native.OutcomeGap,
	})
	refusedBeforeSending(t, err, "a write of a role mailbox's position")
}
