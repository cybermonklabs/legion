package positions_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/positions"
)

// Each write refuses, before it sends anything, what names no one key or no record the codec
// takes: the writes are handed no bucket, so any request would panic. A delete at revision 0, which
// nats.go would send as a delete at any revision, is refused, and so are a session id that is no one
// subject token, a legacy position the codec refuses and a native position whose mailbox subject
// is no session context's.
func TestEachWriteRefusesWhatNamesNoOneKeyBeforeAnyRequest(t *testing.T) {
	ctx := context.Background()
	legacy := native.LegacyPosition{SourceStreamID: "n7Kd2pQwZr9xLmTa", SourceSeq: 1187}
	require.Error(t, positions.DeleteLegacy(ctx, nil, "ses_a", 0), "a delete at revision 0")
	require.Error(t, positions.DeleteLegacy(ctx, nil, "ses.a", 4), "a delete under a session id with a dot")
	_, err := positions.WriteLegacy(ctx, nil, "ses.a", legacy)
	require.Error(t, err, "a write under a session id with a dot")
	_, err = positions.UpdateLegacy(ctx, nil, "ses_a", native.LegacyPosition{SourceStreamID: "m4Hs 8vBn", SourceSeq: 1}, 4)
	require.Error(t, err, "a write of a stream identity with a space")
	_, err = positions.WriteNative(ctx, nil, native.NativePosition{
		MailboxStreamID: "m4Hs8vBnYe2cXqRu", MailboxSubject: "notifications.envoy.mailbox.role.INFRA.legion-infra-controller",
		SourceStreamID: "n7Kd2pQwZr9xLmTa", Outcome: native.OutcomeGap,
	})
	require.Error(t, err, "a write of a role mailbox's position")
}
