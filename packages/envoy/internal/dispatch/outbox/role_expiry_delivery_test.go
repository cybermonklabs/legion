package outbox

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testnatsstream"
)

func deliveryReceiptCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where type in ('comment.delivery', 'message.delivery')`).Scan(&count); err != nil {
		t.Fatalf("count the delivery receipts: %v", err)
	}
	return count
}

func checkKeptDeliverySettled(t *testing.T, rig *roleRig, subscription <-chan model.Event, post listenerwire.DispatchPost, role string, want, settled []roleAttempt) {
	t.Helper()
	checkKeptDeliverySettledWith(t, rig, subscription, post, role, want, settled, hourEndedFailure(role))
}

func checkKeptDeliverySettledWith(t *testing.T, rig *roleRig, subscription <-chan model.Event, post listenerwire.DispatchPost, role string, want, settled []roleAttempt, failure string) {
	t.Helper()
	if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
		t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
	}
	receipts := deliveryReceipts(t, rig.database, post)
	checkExpiredReceipts(t, receipts, post, role, settled, failure)
	if published, appended := publishedReceipts(subscription, receiptTypeOf(post)), receiptIDs(receipts); !slices.Equal(published, appended) {
		t.Fatalf("the expiry pass published %s receipts %v, want the ones it appended, %v", receiptTypeOf(post), published, appended)
	}
}

func copyExpiryCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from outbox_role_copy_expiries`).Scan(&count); err != nil {
		t.Fatalf("count the recorded copy expiries: %v", err)
	}
	return count
}

// A copy's expiry fails each attempt it carried with an error that names how long the listener
// kept the copy: the keep time its notice names, or the listener's default hour for a notice that
// names none. The outbox records that keep time with the copy's end, which the API reads when the
// attempt's send reports after the notice (keptDeliveryEnded in internal/dispatch/api), so the
// attempt's error is the same in either order. A notice whose keep time no read takes leaves the
// keep time unknown, and the error names none; the outbox records it as unknown
// (store.KeptDeliveryUnknown), which the API cannot read either, also a keep time that holds a NUL,
// which PostgreSQL does not store. With the keep time taken away, every error names one hour, and
// the rows of the other keep times fail.
func TestAKeptDeliverysExpirySettlesEveryAttemptItsCopyCarried(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name     string
			attempts int
			keepFor  time.Duration
			// noticed is the keep time the notice names instead of the copy's own, or "".
			noticed string
			// keptFor is the keep time as the error spells it, or "" for an error that names none.
			keptFor  string
			recorded string
		}{
			{"one attempt whose notice names no keep time", 1, 0, "", "one hour", "1h0m0s"},
			{"a second attempt that repeated the key and rode the same copy", 2, 0, "", "one hour", "1h0m0s"},
			{"one attempt kept for the hour its notice names", 1, time.Hour, "", "one hour", "1h0m0s"},
			{"one attempt kept for a time of its own", 1, 2 * time.Hour, "", "two hours", "2h0m0s"},
			{"one attempt kept for the longest time a copy is kept", 1, 3 * time.Hour, "", "three hours", "3h0m0s"},
			{"one attempt kept for one minute", 1, time.Minute, "", "one minute", "1m0s"},
			{"one attempt kept for thirteen minutes", 1, 13 * time.Minute, "", "thirteen minutes", "13m0s"},
			{"one attempt kept for a time that is no whole number of hours", 1, 90 * time.Minute, "", "90 minutes", "1h30m0s"},
			{"one attempt whose notice names a keep time no read takes", 1, 2 * time.Hour, "4h0m0s", "", store.KeptDeliveryUnknown},
			{"one attempt whose notice names a keep time that holds a NUL", 1, 2 * time.Hour, "2h0m0s\x00", "", store.KeptDeliveryUnknown},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-" + kind.post
				rig.silent(t, contracts.RoleTopicPrefix+role)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDeliveryFor(t, rig, role, post, tc.keepFor)
				failure := keptFailure(role, tc.keptFor)
				var carried, settled []roleAttempt
				for attempt := 1; attempt <= tc.attempts; attempt++ {
					queued := roleAttempt{
						attempt: attempt, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					carried, settled = append(carried, queued), append(settled, expiredAttemptWith(queued, failure))
				}
				seedRoleAttempts(t, rig.database, post, role, carried...)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				notice := expiryNoticeOf(t, role, kept)
				if tc.noticed != "" {
					notice.KeepFor = tc.noticed
				}
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				noticed := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				checkKeptDeliverySettledWith(t, rig, subscription, post, role, settled, carried, failure)
				if cursor := expiryCursor(t, rig.database); cursor != int64(noticed) {
					t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, noticed)
				}
				if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
					t.Fatalf("the outbox recorded %d copy expiries, want none for a delivery's copy", expiries)
				}
				if copies := storedCopies(t, rig.client, envoybustest.KeptRoleSubject(role)) + storedCopies(t, rig.client, bus.KeptRoleForSubjects(role)); copies != 1 {
					t.Fatalf("role %s's kept lanes hold %d messages, want the delivery's one copy and nothing kept again", role, copies)
				}
				if want := map[string]string{envelopeOf(t, kept).EventID: tc.recorded}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
					t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want %v", keptDeliveryKeepTimes(t, rig.database), want)
				}
			})
		}
	}
}

func TestATimedPostsExpirySettlesItsDeliveryFromATakeoversCopy(t *testing.T) {
	rig := newRoleRig(t)
	const role = "kept-delivery-taken-over"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDeliveryFor(t, rig, role, post, 2*time.Hour)
	carried := roleAttempt{
		attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	}
	seedRoleAttempts(t, rig.database, post, role, carried)
	taken := envelopeOf(t, kept)
	taken.DedupeKey = envoybustest.PublishDedupePrefix + "takeover." + uuid.NewString()
	again := keepCopyFor(t, rig, role, taken, kept.Keep)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	subscription, unsubscribe := rig.broker.Subscribe()
	defer unsubscribe()
	if notice := expire(t, rig.client, role, again); notice.DedupeKey == taken.DedupeKey {
		t.Fatalf("the notice of the takeover's copy names the copy's own key %s, want the key the post was first kept under", notice.DedupeKey)
	}

	passExpiries(t, outbox)

	// The takeover's copy is kept as long as the post's first copy, two hours, and the error names that.
	failure := keptEndedFailure(role, "two hours")
	checkKeptDeliverySettledWith(t, rig, subscription, post, role,
		[]roleAttempt{expiredAttemptWith(carried, failure)}, []roleAttempt{carried}, failure)
}

func TestAKeptDeliverysExpiryLeavesAttemptsItsCopyDidNotCarryAsTheyAre(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-answered-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			envelope := envelopeOf(t, kept).EventID
			carried := roleAttempt{
				attempt: 1, delivery: "steer", session: kind.unpinned, envelope: envelope,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			untouched := []roleAttempt{
				{attempt: 2, delivery: "steer", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 3, delivery: "steer", session: "ses_kept_holder", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 4, delivery: "steer", session: kind.unpinned, envelope: "another-copy", state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 5, delivery: "steer", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession, expiryEnvelope: sqlNull},
			}
			seedRoleAttempts(t, rig.database, post, role, append([]roleAttempt{carried}, untouched...)...)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role,
				append([]roleAttempt{expiredAttempt(carried, role)}, untouched...), []roleAttempt{carried})
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
		})
	}
}

func TestAKeptDeliverysExpiryNoticeReadAgainSettlesNothingMore(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := "kept-delivery-repeat-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := expire(t, rig.client, role, kept)
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			second, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), data, natsgo.MsgId("another listener's store"))
			if err != nil {
				t.Fatalf("store the same notice under a second message id: %v", err)
			}
			if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 2 {
				t.Fatalf("the stream holds %d notices of the copy, want the two the test stored", notices)
			}

			passExpiries(t, outbox)
			expire(t, rig.client, role, kept)
			if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 2 {
				t.Fatalf("the stream holds %d notices of the copy after the walk that took the claim over stored it, want still two", notices)
			}
			passExpiries(t, outbox)
			if _, err := rig.database.Pool.Exec(ctx, `
				update outbox_kept_expiry_cursor set stream_id = 'a-stream-before-this-one', sequence = sequence + 1000
			`); err != nil {
				t.Fatalf("name another stream in the cursor, past every notice this one holds: %v", err)
			}
			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(carried, role)}, []roleAttempt{carried})
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			var cursor int64
			var cursorStream string
			if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil {
				t.Fatalf("read the cursor: %v", err)
			}
			if cursor != int64(second.Sequence) || cursorStream != streamID {
				t.Fatalf("the cursor is %d in stream %q, want %d in stream %q: both notices read again from this stream's start",
					cursor, cursorStream, second.Sequence, streamID)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none for a delivery's copy", expiries)
			}
		})
	}
}

func TestAKeptDeliverysExpiryOfAPostTheStoreDoesNotHoldIsPassedOver(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-unheld-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			held := seedRolePost(t, rig.database, kind.post, role)
			missing := listenerwire.DispatchPost{Kind: kind.post, ID: uuid.NewString()}
			kept := keepDelivery(t, rig, role, missing)
			other := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, held, role, other)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, held, role, []roleAttempt{other}, nil)
			if receipts := deliveryReceiptCount(t, rig.database); receipts != 0 {
				t.Fatalf("the event log holds %d delivery receipts, want none", receipts)
			}
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none", expiries)
			}
			if ends := keptDeliveryExpiryRows(t, rig.database); len(ends) != 0 {
				t.Fatalf("the outbox recorded the ends %+v of copies, want none for a post the store does not hold", ends)
			}
		})
	}
}

func TestAKeptDeliverysNoticeThatNamesNoCopyOfItIsPassedOver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		role  string
		forge func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64
	}{
		{"its role is no role name", "Not-A-Role", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			expire(t, rig.client, role, kept)
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"stored on another role's expiry subject", "kept-delivery-misfiled", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			data, err := json.Marshal(expiryNoticeOf(t, role, kept))
			if err != nil {
				t.Fatal(err)
			}
			ack, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject("kept-delivery-elsewhere"), data)
			if err != nil {
				t.Fatalf("store the notice on another role's expiry subject: %v", err)
			}
			return ack.Sequence
		}},
		{"its lane holds another post's copy at the sequence it names", "kept-delivery-other-copy", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			other := keepDelivery(t, rig, role, seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role))
			notice := expiryNoticeOf(t, role, kept)
			notice.Sequence = other.Sequence
			if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
				t.Fatalf("store the notice naming the other post's copy: %v", err)
			}
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"its key is the outbox's while its source event id names a post", "kept-delivery-crossed", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			item := envelopeOf(t, kept)
			item.DedupeKey = "dispatch-" + uuid.NewString()
			expire(t, rig.client, role, keepCopy(t, rig, role, item))
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"another role's keep-time lane holds the post's copy at the sequence it names", "kept-delivery-other-lane", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			copied := envelopeOf(t, kept)
			expire(t, rig.client, role, keepCopyFor(t, rig, "kept-delivery-elsewhere", copied, bus.KeepFor(2*time.Hour, copied.DedupeKey)))
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, tc.role)
			kept := keepDelivery(t, rig, tc.role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, tc.role, carried)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := tc.forge(t, rig, tc.role, kept)

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, tc.role, []roleAttempt{carried}, nil)
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none", expiries)
			}
			if ends := keptDeliveryExpiryRows(t, rig.database); len(ends) != 0 {
				t.Fatalf("the outbox recorded the ends %+v of copies, want none for a notice it passed over", ends)
			}
		})
	}
}

type keptDeliveryExpiryRow struct {
	envelope string
	role     string
	kind     string
	post     string
	forward  bool
	cause    string
	mode     string
}

func keptDeliveryExpiryRows(t *testing.T, database *store.Store) []keptDeliveryExpiryRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select envelope_id, role, post_kind, post_id::text, forward_unconfirmed, coalesce(cause, ''), coalesce(delivery_mode, '')
		from kept_delivery_expiries
		order by envelope_id, role, post_kind, post_id
	`)
	if err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	defer rows.Close()
	var found []keptDeliveryExpiryRow
	for rows.Next() {
		var row keptDeliveryExpiryRow
		if err := rows.Scan(&row.envelope, &row.role, &row.kind, &row.post, &row.forward, &row.cause, &row.mode); err != nil {
			t.Fatalf("scan a recorded end of a kept delivery: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	return found
}

func keptDeliveryEnds(t *testing.T, database *store.Store) map[string]keptDeliveryExpiryRow {
	t.Helper()
	ends := map[string]keptDeliveryExpiryRow{}
	for _, end := range keptDeliveryExpiryRows(t, database) {
		ends[end.envelope] = end
	}
	return ends
}

// keptDeliveryKeepTimes is the keep time recorded with the end of each kept delivery's copy, by
// the copy's envelope: sqlNull for a row that holds none.
func keptDeliveryKeepTimes(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select envelope_id, keep_for from kept_delivery_expiries`)
	if err != nil {
		t.Fatalf("read the keep times recorded with the ends of kept deliveries: %v", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var envelope string
		var keepFor *string
		if err := rows.Scan(&envelope, &keepFor); err != nil {
			t.Fatalf("scan a keep time recorded with the end of a kept delivery: %v", err)
		}
		found[envelope] = columnText(keepFor)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keep times recorded with the ends of kept deliveries: %v", err)
	}
	return found
}

// A notice's cause words the error of each attempt the copy carried. Only the error of a copy no
// session took names the copy's keep time; the error of a forward not confirmed, of a mode the
// holder does not advertise, of a key another role's message holds and of a copy too large for the
// bus names none, whatever the keep time, also one no read takes. The outbox records the keep time
// with the copy's end in each case, as unknown (store.KeptDeliveryUnknown) where no read takes it.
func TestAKeptDeliverysNoticeSaysWhetherItsForwardMayHaveReachedAHolder(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-forward-" + kind.post
		for _, keep := range []struct {
			name    string
			keepFor time.Duration
			// noticed is the keep time the notice names instead of the copy's own, or "".
			noticed string
			// keptFor is the keep time as the error spells it, or "" for an error that names none.
			keptFor  string
			recorded string
		}{
			{"", 0, "", "one hour", "1h0m0s"},
			{", the copy kept for two hours", 2 * time.Hour, "", "two hours", "2h0m0s"},
			{", its notice naming a keep time no read takes", 2 * time.Hour, "4h0m0s", "", store.KeptDeliveryUnknown},
		} {
			for _, tc := range []struct {
				name        string
				forward     bool
				cause, mode string
				// failure is the attempt's error, or "" for the error of a copy no session took in its
				// keep time (keptFailure).
				failure string
				why     string
			}{
				{"the forward may have reached the holder", true, "expired", "",
					"The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause,
					"Envoy did not confirm it, so it may have arrived"},
				{"the copy's keep time ended", false, "expired", "", "", "no session took it in time (`expired`)"},
				{"a notice of an earlier listener names no cause", false, "", "", "", "no session took it in time (`expired`)"},
				{"the holder does not advertise the mode", false, "delivery_mode", "steer",
					"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer.",
					"the session that holds this role does not take this kind of message (`delivery_mode`)"},
				{"the holder does not advertise a mode the notice does not name", false, "delivery_mode", "",
					"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode aside.",
					"the session that holds this role does not take this kind of message (`delivery_mode`)"},
				{"the hub holds another role's message under the copy's id", false, "key_conflict", "",
					"The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id.",
					"Envoy already holds another message under its id (`key_conflict`)"},
				{"the copy is too large for the bus", false, "too_large", "",
					"The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus.",
					"it is too large for Envoy (`too_large`)"},
			} {
				t.Run(kind.post+", "+tc.name+keep.name, func(t *testing.T) {
					failure := tc.failure
					if failure == "" {
						failure = keptFailure(role, keep.keptFor)
					}
					rig := newRoleRig(t)
					seedIssue(t, rig.database, "T-1", nil)
					post := seedRolePost(t, rig.database, kind.post, role)
					kept := keepDeliveryFor(t, rig, role, post, keep.keepFor)
					carried := roleAttempt{
						attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, role, carried)
					outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
					subscription, unsubscribe := rig.broker.Subscribe()
					defer unsubscribe()
					notice := expiryNoticeOf(t, role, kept)
					notice.ForwardUnconfirmed, notice.Cause, notice.Mode = tc.forward, tc.cause, tc.mode
					if keep.noticed != "" {
						notice.KeepFor = keep.noticed
					}
					if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
						t.Fatalf("store the expiry notice: %v", err)
					}

					passExpiries(t, outbox)

					checkKeptDeliverySettledWith(t, rig, subscription, post, role,
						[]roleAttempt{expiredAttemptWith(carried, failure)}, []roleAttempt{carried}, failure)
					want := []keptDeliveryExpiryRow{{envelope: carried.envelope, role: role, kind: kind.post, post: post.ID,
						forward: tc.forward, cause: recordedCause(tc.cause), mode: tc.mode}}
					if got := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(got, want) {
						t.Fatalf("the recorded ends of kept deliveries are %+v, want %+v", got, want)
					}
					if want := map[string]string{carried.envelope: keep.recorded}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
						t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want %v", keptDeliveryKeepTimes(t, rig.database), want)
					}
					if comments := undeliveredComments(t, rig.database); len(comments) != 1 || !strings.Contains(comments[0].body, ": "+tc.why+". ") {
						t.Fatalf("the comments about the post's end are %+v, want one that gives its end as %q", comments, tc.why)
					}
				})
			}
		}
	}
}

func TestAKeptDeliverysNoticeReadBeforeItsAttemptIsQueuedIsRecordedAndHoldsNothingBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-early-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			early := seedRolePost(t, rig.database, kind.post, role)
			earlyCopy := keepDeliveryFor(t, rig, role, early, 3*time.Hour)
			pending := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: sqlNull,
				state: model.DeliveryStatePending, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, early, role, pending)
			later := seedRolePost(t, rig.database, kind.post, role)
			laterCopy := keepDelivery(t, rig, role, later)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, laterCopy).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, later, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := expiryNoticeOf(t, role, earlyCopy)
			notice.ForwardUnconfirmed = true
			if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
				t.Fatalf("store the early notice: %v", err)
			}
			expire(t, rig.client, role, laterCopy)
			last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			if got := roleAttempts(t, rig.database, early); !slices.Equal(got, []roleAttempt{pending}) {
				t.Fatalf("the attempt still pending is %+v, want it as it was", got)
			}
			if receipts := deliveryReceipts(t, rig.database, early); len(receipts) != 0 {
				t.Fatalf("the attempt still pending has %d receipts %+v, want none", len(receipts), receipts)
			}
			checkKeptDeliverySettled(t, rig, subscription, later, role, []roleAttempt{expiredAttempt(queued, role)}, []roleAttempt{queued})
			if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the expiry cursor is %d, want it at the last notice's sequence %d: the pending attempt held nothing back", cursor, last)
			}
			earlyEnvelope := envelopeOf(t, earlyCopy).EventID
			ends := keptDeliveryEnds(t, rig.database)
			if len(ends) != 2 ||
				ends[earlyEnvelope] != (keptDeliveryExpiryRow{envelope: earlyEnvelope, role: role, kind: kind.post, post: early.ID, forward: true, cause: listenerwire.KeptExpiryCauseExpired}) ||
				ends[queued.envelope] != (keptDeliveryExpiryRow{envelope: queued.envelope, role: role, kind: kind.post, post: later.ID, forward: false, cause: listenerwire.KeptExpiryCauseExpired}) {
				t.Fatalf("the recorded ends of kept deliveries are %+v, want the early copy's with its forward unconfirmed and the later copy's", ends)
			}
			if want := map[string]string{earlyEnvelope: "3h0m0s", queued.envelope: "1h0m0s"}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
				t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want the keep time each notice named, or the listener's hour, %v",
					keptDeliveryKeepTimes(t, rig.database), want)
			}

			ctx := context.Background()
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the API's settle: %v", err)
			}
			defer tx.Rollback(ctx)
			ended := store.KeptDeliveryCopy{EnvelopeID: earlyEnvelope, Role: role, PostKind: kind.post, PostID: early.ID}
			if end, found, err := store.ReadKeptDeliveryExpiry(ctx, tx, ended); err != nil || !found || !end.ForwardUnconfirmed || end.KeepFor != "3h0m0s" {
				t.Fatalf("the settle reads the early copy's end as %+v, found %t, %v; want found, with its forward unconfirmed and the three hours its notice named", end, found, err)
			}
			ended.Role = "kept-delivery-another-role"
			if end, found, err := store.ReadKeptDeliveryExpiry(ctx, tx, ended); err != nil || found {
				t.Fatalf("the settle of another role's attempt reads the early copy's end as %+v, found %t, %v; want none", end, found, err)
			}
		})
	}
}

// A notice whose keep time, cause or mode holds text PostgreSQL does not store, such as a NUL,
// which a JSON notice carries as \u0000, is recorded in the one form a kept_delivery_expiries row
// holds (keptDeliveryEndOf): the keep time and the cause as unknown (store.KeptDeliveryUnknown),
// the mode as none. A cause this release does not know is recorded as unknown too. Its copy's
// attempts are settled with the error that form gives: no keep time for an unknown one, the end of
// the keep time for an unknown cause, and the attempt's own delivery mode for a mode not stored.
// The notice holds no later notice back: the next copy's attempts are settled too, and the cursor
// moves past both. With the notice's text recorded as it is, PostgreSQL refuses the record of each
// row of a NUL (SQLSTATE 22021), the pass reports a failure, and the cursor stays below the notice.
func TestAKeptDeliverysNoticeWithTextPostgreSQLDoesNotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-unstorable-" + kind.post
		deliveryMode := "The listener deferred the message, and the session that is now the holder of role:" + role +
			" does not advertise the delivery mode aside."
		for _, tc := range []struct {
			name                 string
			keepFor, cause, mode string
			failure              string
			// storedCause, storedMode and storedKeepFor are what the copy's kept_delivery_expiries
			// row holds.
			storedCause, storedMode, storedKeepFor string
		}{
			{"its keep time holds a NUL", "2h0m0s\x00", "expired", "",
				unknownKeepEndedFailure(role), "expired", "", store.KeptDeliveryUnknown},
			{"its cause holds a NUL", "2h0m0s", "expired\x00", "",
				keptEndedFailure(role, "two hours"), store.KeptDeliveryUnknown, "", "2h0m0s"},
			{"its cause is one this release does not know", "2h0m0s", "lost_in_transit", "",
				keptEndedFailure(role, "two hours"), store.KeptDeliveryUnknown, "", "2h0m0s"},
			{"its mode holds a NUL", "2h0m0s", "delivery_mode", "steer\x00",
				deliveryMode, "delivery_mode", "", "2h0m0s"},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDeliveryFor(t, rig, role, post, 2*time.Hour)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				notice := expiryNoticeOf(t, role, kept)
				notice.KeepFor, notice.Cause, notice.Mode = tc.keepFor, tc.cause, tc.mode
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				expire(t, rig.client, role, nextCopy)
				last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttemptWith(carried, tc.failure)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the copy whose notice holds the text are %+v, want %+v", got, want)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{expiredAttempt(queued, role)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the expiry cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
				want := keptDeliveryExpiryRow{envelope: carried.envelope, role: role, kind: kind.post, post: post.ID, cause: tc.storedCause, mode: tc.storedMode}
				if got := keptDeliveryEnds(t, rig.database)[carried.envelope]; got != want {
					t.Fatalf("the recorded end of the copy is %+v, want %+v", got, want)
				}
				if got := keptDeliveryKeepTimes(t, rig.database)[carried.envelope]; got != tc.storedKeepFor {
					t.Fatalf("the keep time recorded with the end of the copy is %q, want %q", got, tc.storedKeepFor)
				}
			})
		}
	}
}

// A forward notice whose session or envelope id holds a NUL names no session or copy Dispatch
// recorded, as PostgreSQL stores neither, so the outbox passes it over and settles nothing from it.
// The next forward notice is read, and the cursor moves past both. With the check taken away,
// PostgreSQL refuses the settle (SQLSTATE 22021), the pass reports a failure, and the cursor stays
// below the notice.
func TestAKeptDeliverysForwardNoticeWithTextPostgreSQLDoesNotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			role := "kept-delivery-forward-unstorable-" + kind.post
			const holder = "ses_kept_delivery_unstorable_holder"
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			next := seedRolePost(t, rig.database, kind.post, role)
			nextCopy := keepDelivery(t, rig, role, next)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, nextCopy).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, next, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			forward(t, rig.client, role, "ses_\x00"+holder, kept)
			forward(t, rig.client, role, holder, nextCopy)
			last := lastNotice(t, rig, bus.KeptForwardedSubject(role))

			passExpiries(t, outbox)

			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
				t.Fatalf("the attempts of the copy whose notice holds the text are %+v, want them as they were, %+v", got, carried)
			}
			if got, want := roleAttempts(t, rig.database, next), []roleAttempt{deliveredAttempt(queued, holder)}; !slices.Equal(got, want) {
				t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
			}
			if records := forwardRecords(t, rig.database); !maps.Equal(records, map[string]string{queued.envelope: holder}) {
				t.Fatalf("the forward records are %v, want only the next copy %s reaching %s", records, queued.envelope, holder)
			}
			if cursor := forwardCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the forward notices' cursor is %d, want it at the next notice's sequence %d", cursor, last)
			}
		})
	}
}

// An expiry notice whose envelope id or dedupe key holds a NUL, or whose role, envelope id or
// dedupe key is longer than maxKeptNoticeIdentity bytes, is refused before the outbox's
// transaction, as PostgreSQL stores no such text, or no index entry that long, so no copy Dispatch
// answers for has it. The check of the lane's copy passes a notice whose copy has left the stream,
// and the outbox's write of such a notice would stop the cursor. With the check taken away, the
// refusal is another, or none.
func TestAnExpiryNoticeWhoseEnvelopeIDOrKeyHoldsTextPostgreSQLDoesNotStoreIsRefused(t *testing.T) {
	rig := newRoleRig(t)
	const role = "kept-delivery-unstorable-identity"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	const unstorable, tooLong = "holds text PostgreSQL does not store", "is longer than 512 bytes"
	oversized := incompressible(t, 6000)
	for _, tc := range []struct {
		name   string
		forge  func(notice *envoybustest.KeptCopyExpiry)
		reason string
	}{
		{"its envelope id", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID += "\x00" }, unstorable},
		{"its dedupe key", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += "\x00" }, unstorable},
		{"its envelope id of 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = oversized }, tooLong},
		{"its dedupe key of more than 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += oversized }, tooLong},
		{"its role of 513 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.Role = strings.Repeat("r", 513) }, tooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := expiryNoticeOf(t, role, kept)
			tc.forge(&notice)
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			stored := bus.StoredMessage{Sequence: kept.Sequence + 1, Subject: bus.KeptExpiredSubject(notice.Role), Data: data}
			reason, err := ExpiryNoticeRefusal(context.Background(), rig.client, stored)
			if err != nil || !strings.Contains(reason, tc.reason) {
				t.Fatalf("the notice is refused with %q (%v), want a refusal that says it %s", reason, err, tc.reason)
			}
		})
	}
}

// incompressible is n bytes of random text, which PostgreSQL's compression of a long index entry
// does not shrink (a run of one letter it does), so an index entry that holds it is longer than a
// btree entry may be: 2704 bytes (SQLSTATE 54000).
func incompressible(t *testing.T, n int) string {
	t.Helper()
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(random)[:n]
}

// ageOutCopies purges the stream through the message at through, as the stream's limits remove a
// copy that has aged out, so the check of a notice's copy (noticedCopy) passes a notice that names
// one of the copies it removed.
func ageOutCopies(t *testing.T, rig *roleRig, through uint64) {
	t.Helper()
	if err := rig.client.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatalf("purge the stream through the message at %d: %v", through, err)
	}
}

// A notice whose copy has left the stream passes the check of the lane's copy (noticedCopy), so
// only the checks of its identity stand between an expiry notice whose envelope id or dedupe key
// PostgreSQL cannot store and a write that fails: one that holds a NUL (SQLSTATE 22021), or one
// longer than an index entry holds (SQLSTATE 54000, "index row size exceeds btree version 4
// maximum 2704"), here random text that PostgreSQL's compression does not shrink. The outbox
// passes such a notice over and settles nothing from it, the next notice's attempts are settled,
// and the cursor moves past both. With the checks taken away, the write of the envelope id fails,
// the pass reports a failure, and the cursor stays below the notice; a notice whose dedupe key,
// which the settle of a delivery does not write, is past them settles its copy's attempts.
func TestAnExpiryNoticeOfACopyTheStreamNoLongerHoldsWhoseIdentityPostgreSQLCannotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	oversized := incompressible(t, 6000)
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name  string
			forge func(notice *envoybustest.KeptCopyExpiry)
		}{
			{"its envelope id holds a NUL", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID += "\x00" }},
			{"its dedupe key holds a NUL", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += "\x00" }},
			{"its envelope id is 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = oversized }},
			{"its dedupe key is longer than 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += oversized }},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				role := "kept-delivery-aged-identity-" + kind.post
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				ageOutCopies(t, rig, nextCopy.Sequence)
				notice := expiryNoticeOf(t, role, kept)
				tc.forge(&notice)
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				expire(t, rig.client, role, nextCopy)
				last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
					t.Fatalf("the attempts of the copy whose notice names the identity are %+v, want them as they were, %+v", got, carried)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{expiredAttempt(queued, role)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the expiry cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
				if ends := keptDeliveryEnds(t, rig.database); len(ends) != 1 || ends[queued.envelope].post != next.ID {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want only the next copy's", ends)
				}
			})
		}
	}
}

// A forward notice whose copy has left the stream passes the check of the lane's copy
// (noticedCopy), so only the checks of its identity stand between a forward notice whose session
// or envelope id PostgreSQL cannot store and a write that fails: one that holds a NUL (SQLSTATE
// 22021), or random text longer than an index entry holds (SQLSTATE 54000): the forward's record
// keys its envelope id, and the attempts it delivers index their session. The outbox passes such a
// notice over and settles nothing from it, the next forward notice is read, and the cursor moves
// past both. With the checks taken away, the write fails, the pass reports a failure, and the
// cursor stays below the notice.
func TestAForwardNoticeOfACopyTheStreamNoLongerHoldsWhoseIdentityPostgreSQLCannotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	oversized := incompressible(t, 6000)
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name  string
			forge func(notice *bus.KeptCopyForwarded)
		}{
			{"its session holds a NUL", func(notice *bus.KeptCopyForwarded) { notice.Session = "ses_\x00" + notice.Session }},
			{"its envelope id holds a NUL", func(notice *bus.KeptCopyForwarded) { notice.EventID += "\x00" }},
			{"its session is longer than 6000 bytes", func(notice *bus.KeptCopyForwarded) { notice.Session += oversized }},
			{"its envelope id is 6000 bytes", func(notice *bus.KeptCopyForwarded) { notice.EventID = oversized }},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				role := "kept-delivery-forward-aged-identity-" + kind.post
				const holder = "ses_kept_delivery_aged_identity_holder"
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				ageOutCopies(t, rig, nextCopy.Sequence)
				item := envelopeOf(t, kept)
				notice := bus.KeptCopyForwarded{
					NoticedCopy: bus.NoticedCopy{
						EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
						DedupeKey: item.DedupeKey, Sequence: kept.Sequence, KeptAt: kept.Time.UnixMilli(),
					},
					Session: holder, ForwardedAt: time.Now().UnixMilli(),
				}
				tc.forge(&notice)
				if err := rig.client.PublishKeptCopyForwarded(context.Background(), notice); err != nil {
					t.Fatalf("store the forward notice: %v", err)
				}
				forward(t, rig.client, role, holder, nextCopy)
				last := lastNotice(t, rig, bus.KeptForwardedSubject(role))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
					t.Fatalf("the attempts of the copy whose notice names the identity are %+v, want them as they were, %+v", got, carried)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{deliveredAttempt(queued, holder)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if records := forwardRecords(t, rig.database); !maps.Equal(records, map[string]string{queued.envelope: holder}) {
					t.Fatalf("the forward records are %v, want only the next copy %s reaching %s", records, queued.envelope, holder)
				}
				if cursor := forwardCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the forward notices' cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
			})
		}
	}
}

// A listener of another release can write an expiry notice's keep_for empty or null, though this
// release's encoding omits an empty one. Only a notice that holds no keep_for was kept for the
// listener's default window of one hour: an empty or a null keep_for names no keep time that a read
// takes, so its copy's keep time is recorded as unknown (store.KeptDeliveryUnknown) and its
// attempts' error names no keep time. With an empty keep_for read as none, the empty and the null
// rows are worded "for one hour" and record 1h0m0s.
func TestAnExpiryNoticeWhoseKeepForIsEmptyOrNullIsWordedWithNoKeepTime(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-empty-keep-" + kind.post
		for _, tc := range []struct {
			name string
			// keepFor is the keep_for the notice's JSON holds, or "" where it holds none.
			keepFor  string
			failure  string
			recorded string
		}{
			{"no keep_for", "", hourEndedFailure(role), "1h0m0s"},
			{"an empty keep_for", `""`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
			{"a null keep_for", `null`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				notice := expiryNoticeOf(t, role, kept)
				data, err := json.Marshal(notice)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), `"keep_for"`) {
					t.Fatalf("the notice of a copy kept for the default window encodes a keep_for: %s", data)
				}
				if tc.keepFor != "" {
					data = append(data[:len(data)-1], `,"keep_for":`+tc.keepFor+`}`...)
				}
				if _, err := rig.client.JS().Publish(bus.KeptExpiredSubject(role), data, natsgo.MsgId(bus.KeptExpiryMsgID(role, kept.Sequence))); err != nil {
					t.Fatalf("store the expiry notice %s: %v", data, err)
				}

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttemptWith(carried, tc.failure)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the copy whose notice is %s are %+v, want %+v", data, got, want)
				}
				if got := keptDeliveryKeepTimes(t, rig.database)[carried.envelope]; got != tc.recorded {
					t.Fatalf("the keep time recorded with the end of the copy whose notice is %s is %q, want %q", data, got, tc.recorded)
				}
			})
		}
	}
}

func TestAKeptDeliverysNoticeOfAnotherRoleSettlesNothingAndBlocksNothing(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name            string
			carriesEnvelope bool
		}{
			{"the notice names another copy's envelope", false},
			{"the forged copy carries the other role's envelope", true},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				home, forger := "kept-delivery-project-a-"+kind.post, "kept-delivery-project-b-"+kind.post
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, home)
				homeCopy := keepDelivery(t, rig, home, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, homeCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, home, carried)
				forgerCopy := keepDelivery(t, rig, forger, post)
				standing := []roleAttempt{carried}
				if kind.post == listenerwire.DispatchPostComment {
					mentioned := roleAttempt{
						attempt: 2, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, forgerCopy).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, forger, mentioned)
					standing = append(standing, mentioned)
				}
				var forged envoybustest.KeptCopyExpiry
				var forgedEnds []keptDeliveryExpiryRow
				if tc.carriesEnvelope {
					forged = expiryNoticeOf(t, forger, keepCopy(t, rig, forger, envelopeOf(t, homeCopy)))
					if kind.post == listenerwire.DispatchPostComment {
						forgedEnds = []keptDeliveryExpiryRow{{envelope: carried.envelope, role: forger, kind: kind.post, post: post.ID, cause: listenerwire.KeptExpiryCauseExpired}}
					}
				} else {
					forged = expiryNoticeOf(t, forger, forgerCopy)
					forged.EventID = carried.envelope
				}
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), forged); err != nil {
					t.Fatalf("store the forged notice: %v", err)
				}
				forgery := lastNotice(t, rig, envoybustest.KeptExpiredSubject(forger))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, standing) {
					t.Fatalf("the attempts after the forged notice are %+v, want them as they were %+v", got, standing)
				}
				if receipts := deliveryReceiptCount(t, rig.database); receipts != 0 {
					t.Fatalf("the forged notice appended %d delivery receipts, want none", receipts)
				}
				if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, forgedEnds) {
					t.Fatalf("the forged notice left the recorded ends %+v of copies, want %+v", ends, forgedEnds)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(forgery) {
					t.Fatalf("the expiry cursor is %d, want it at the forged notice's sequence %d", cursor, forgery)
				}

				expire(t, rig.client, home, homeCopy)
				passExpiries(t, outbox)

				want := append([]roleAttempt{expiredAttempt(carried, home)}, standing[1:]...)
				checkKeptDeliverySettled(t, rig, subscription, post, home, want, []roleAttempt{carried})
				wantEnds := append([]keptDeliveryExpiryRow{{envelope: carried.envelope, role: home, kind: kind.post, post: post.ID, cause: listenerwire.KeptExpiryCauseExpired}}, forgedEnds...)
				if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, wantEnds) {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want the real notice's and no other role's settled, %+v", ends, wantEnds)
				}
			})
		}
	}
}

func TestARecordOfAKeptDeliverysEndIsPrunedOnceItIsPastItsRetention(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "kept-delivery-pruned"
	outbox := holding(t, rig.deps())
	recent := keptDeliveryExpiryRow{envelope: "recorded-72-hours-ago", role: role, kind: listenerwire.DispatchPostMessage, post: uuid.NewString()}
	for _, row := range []struct {
		end   keptDeliveryExpiryRow
		hours int
	}{
		{keptDeliveryExpiryRow{envelope: "recorded-74-hours-ago", role: role, kind: listenerwire.DispatchPostComment, post: uuid.NewString()}, 74},
		{recent, 72},
	} {
		if _, err := rig.database.Pool.Exec(ctx, `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, recorded_at)
			values ($1, $2, $3, $4, now() - make_interval(hours => $5))
		`, row.end.envelope, row.end.role, row.end.kind, row.end.post, row.hours); err != nil {
			t.Fatalf("record the end of the copy %s %d hours ago: %v", row.end.envelope, row.hours, err)
		}
	}

	passExpiries(t, outbox)

	if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, []keptDeliveryExpiryRow{recent}) {
		t.Fatalf("the recorded ends of kept deliveries are %+v, want only the one recorded inside the retention, %+v", ends, recent)
	}
}
