//go:build natslive

package natsgrant_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The grant rows (TestOnlyUsersOnTheListenersGrantWriteOrReadAnExpiryNotice) spell the expiry
// subject out so they run at a tree with no expiry notice too; these hold those strings to the
// subject and the filter bus writes and reads the notices by, so the grant rows test the subject
// the listener writes.
func TestTheGrantRowsNameTheExpirySubjectBusWrites(t *testing.T) {
	require.Equal(t, bus.KeptExpiredSubject(expiryNoticeRole), expiryNoticeSubject)
	require.Equal(t, bus.KeptExpiredSubjectPrefix+">", expiryNoticeSubjects)
}

// The listener's user stores an expiry notice the way its walk does (bus.Client.PublishKeptCopyExpiry),
// under the copy's own message id (bus.KeptExpiryMsgID), and Dispatch's user reads the same notice
// back with the stored-message read its outbox makes, on the hub's image with the grant rows' users.
func TestAListenersUserStoresAnExpiryNoticeDispatchReadsBack(t *testing.T) {
	hub := startExpiryGrantHub(t)
	ctx := testnats.Context(t)
	notice := bus.KeptCopyExpiry{
		NoticedCopy: bus.NoticedCopy{EventID: "dispatch-7", SourceEventID: "7", Role: expiryNoticeRole, DedupeKey: "dispatch-7", Sequence: 3, KeptAt: 1},
		Attempt:     1, DroppedAt: 2,
	}
	require.NoError(t, hub.owner.PublishKeptCopyExpiry(ctx, notice))
	outbox, err := bus.Connect([]string{hub.uri}, bus.WithName("dispatch"), seedEnvironment(hub.dispatch))
	require.NoError(t, err, "Dispatch's user connects")
	t.Cleanup(outbox.Close)
	stored, err := outbox.NextStoredMessage(ctx, bus.KeptExpiredSubjectPrefix+">", 1)
	require.NoError(t, err, "Dispatch's user reads the notice")
	var read bus.KeptCopyExpiry
	require.NoError(t, json.Unmarshal(stored.Data, &read))
	require.Equal(t, notice, read)
	require.Equal(t, bus.KeptExpiryMsgID(expiryNoticeRole, 3), stored.MsgID)
}

// The listener's user stores a forward notice the way its walk does (bus.Client.PublishKeptCopyForwarded),
// under the copy's own message id (bus.KeptForwardedMsgID), and Dispatch's user reads the same
// notice back with the stored-message read its outbox makes (readKeptForwards), on the hub's image
// with the grant rows' users: the forward subject lies under the kept prefix the expiry subject
// does, so the grants that let the two users write and read an expiry notice serve it unchanged.
func TestAListenersUserStoresAForwardNoticeDispatchReadsBack(t *testing.T) {
	hub := startExpiryGrantHub(t)
	ctx := testnats.Context(t)
	notice := bus.KeptCopyForwarded{
		NoticedCopy: bus.NoticedCopy{EventID: "evt_forwarded", SourceEventID: "dispatch-post:message:6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c",
			Role: expiryNoticeRole, DedupeKey: bus.PublishDedupePrefix + "k1", Sequence: 3, KeptAt: 1},
		Session: "ses_holder", ForwardedAt: 2,
	}
	require.NoError(t, hub.owner.PublishKeptCopyForwarded(ctx, notice))
	outbox, err := bus.Connect([]string{hub.uri}, bus.WithName("dispatch"), seedEnvironment(hub.dispatch))
	require.NoError(t, err, "Dispatch's user connects")
	t.Cleanup(outbox.Close)
	stored, err := outbox.NextStoredMessage(ctx, bus.KeptForwardedSubjectPrefix+">", 1)
	require.NoError(t, err, "Dispatch's user reads the notice")
	var read bus.KeptCopyForwarded
	require.NoError(t, json.Unmarshal(stored.Data, &read))
	require.Equal(t, notice, read)
	require.Equal(t, bus.KeptForwardedMsgID(expiryNoticeRole, 3), stored.MsgID)
}
