package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/topology"
)

func withMessageIDKey(t *testing.T) envoybustest.ConnectOption {
	t.Helper()
	path := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(path, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatalf("write the message id key: %v", err)
	}
	return envoybustest.WithEnvironment(func(name string) (string, bool) {
		if name == envoybustest.MessageIDKeyFileEnvVar {
			return path, true
		}
		return "", false
	})
}

func keyedClient(t *testing.T, url string) *envoybustest.Client {
	t.Helper()
	client, err := envoybustest.Connect([]string{url}, withMessageIDKey(t), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect a client that holds the message id key: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	return client
}

func holdKeptID(t *testing.T, client *envoybustest.Client, subject string, item contracts.Envelope, keyed bool) uint64 {
	t.Helper()
	msgID := envoybustest.KeptMsgID(envoybustest.MsgIDKey(item).String(), strings.TrimPrefix(item.Topic, contracts.RoleTopicPrefix))
	if keyed {
		msgID = envoybustest.StorageMsgID(msgID)
	}
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	planted := &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}}}
	ack, err := client.JS().PublishMsg(planted, natsgo.Context(testwait.Context(t)))
	if err != nil || ack.Duplicate {
		t.Fatalf("plant a message on %s: %+v, %v; want it stored", subject, ack, err)
	}
	return ack.Sequence
}

func keptLane(t *testing.T, client *envoybustest.Client, role string) []envoybustest.StoredMessage {
	t.Helper()
	return storedOn(t, client, envoybustest.KeptRoleSubject(role))
}

func storedOn(t *testing.T, client *envoybustest.Client, subject string) []envoybustest.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var lane []envoybustest.StoredMessage
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return lane
		}
		if err != nil {
			t.Fatalf("read %s after %d: %v", subject, seq, err)
		}
		lane = append(lane, stored)
		seq = stored.Sequence + 1
	}
}

func envelopeOf(t *testing.T, stored envoybustest.StoredMessage) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the kept copy at %d: %v", stored.Sequence, err)
	}
	return item
}

func expiryNoticeOf(t *testing.T, role string, stored envoybustest.StoredMessage) envoybustest.KeptCopyExpiry {
	t.Helper()
	item := envelopeOf(t, stored)
	notice := envoybustest.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role, Attempt: 1,
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}
	if attempt, _, known := envoybustest.ValidatedKeptAttempt(stored, item, role); known {
		notice.Attempt = attempt
	}
	if stored.Keep.For > 0 {
		notice.DedupeKey, notice.KeepFor = stored.Keep.Key, stored.Keep.For.String()
	}
	return notice
}

func expire(t *testing.T, client *envoybustest.Client, role string, stored envoybustest.StoredMessage) envoybustest.KeptCopyExpiry {
	t.Helper()
	notice := expiryNoticeOf(t, role, stored)
	ctx := testwait.Context(t)
	if err := client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the expiry notice of role %s's copy %d: %v", role, stored.Sequence, err)
	}
	return notice
}

type expiryRow struct {
	attempt  int
	sequence uint64
	outcome  *string
	settled  bool
	failures int
	due      *time.Time
}

func expiryRows(t *testing.T, database *store.Store, eventID int64, role string) []expiryRow {
	t.Helper()
	return expiryRowsIn(t, database, eventID, role, "outbox_role_copy_expiries")
}

func markedExpiryRows(t *testing.T, database *store.Store, eventID int64, role string) []expiryRow {
	t.Helper()
	return expiryRowsIn(t, database, eventID, role, "outbox_marked_role_copy_expiries")
}

func expiryRowsIn(t *testing.T, database *store.Store, eventID int64, role, table string) []expiryRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select keep_attempt, copy_sequence, outcome, settled_at is not null, attempt_count, next_attempt_at
		from `+table+` where event_id = $1 and role = $2 order by keep_attempt
	`, eventID, role)
	if err != nil {
		t.Fatalf("read the expiries of event %d on role %s: %v", eventID, role, err)
	}
	defer rows.Close()
	var found []expiryRow
	for rows.Next() {
		var row expiryRow
		if err := rows.Scan(&row.attempt, &row.sequence, &row.outcome, &row.settled, &row.failures, &row.due); err != nil {
			t.Fatalf("scan an expiry of event %d: %v", eventID, err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the expiries of event %d: %v", eventID, err)
	}
	return found
}

func undeliveredRecords(t *testing.T, database *store.Store, key string) []undeliveredComment {
	t.Helper()
	return slices.DeleteFunc(undeliveredComments(t, database), func(comment undeliveredComment) bool { return comment.issue != key })
}

func TestAnExpiredOutboxCopyIsKeptAgainAndReachesAHolderThatClaimsTheRoleInTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		keyed bool
	}{
		{"neither Dispatch nor the listener holds the message id key", false},
		{"Dispatch holds the message id key and the listener does not", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			dispatch := *rig
			if row.keyed {
				dispatch.client = keyedClient(t, rig.url)
			}
			const role, holder = "expiry-kept-again", "ses_expiry_claims_in_time"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			key := fmt.Sprintf("dispatch-%d", event.ID)
			requireStoredUnder := func(stored envoybustest.StoredMessage, clearID string) {
				t.Helper()
				if (stored.MsgID == clearID) == row.keyed || row.keyed && strings.Contains(stored.MsgID, key) {
					t.Fatalf("the copy at %d is stored under %q, want the clear id %q: %t", stored.Sequence, stored.MsgID, clearID, !row.keyed)
				}
			}
			outbox := holding(t, dispatch.withIssueMessages(t, dispatch.guardedDeps(t, nil)))
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies (first id %q), want the scan's one", role, len(lane), msgIDOf(lane))
			}
			requireStoredUnder(lane[0], envoybustest.KeptMsgID(key, role))

			expire(t, rig.client, role, lane[0])
			outbox.passKeptExpiries(ctx, unfenced{})

			lane = keptLane(t, rig.client, role)
			if len(lane) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies after the first copy's hour ended, want the copy kept again", role, len(lane))
			}
			requireStoredUnder(lane[1], envoybustest.KeptAttemptMsgID(key, role, 2))
			again := envelopeOf(t, lane[1])
			if again.DedupeKey != key || again.EventID != key {
				t.Fatalf("the copy kept again is event %q under key %q, want event %s under its own key", again.EventID, again.DedupeKey, key)
			}
			if attempt := expiryNoticeOf(t, role, lane[1]).Attempt; attempt != 2 {
				t.Fatalf("a listener without the key reads attempt %d from the copy kept again, want 2", attempt)
			}
			if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 ||
				rows[0].sequence != lane[0].Sequence || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "kept" {
				t.Fatalf("the outbox recorded %+v, want attempt 1's expiry settled with the copy kept again", rows)
			}

			recv := rig.receiver(t, holder)
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			expire(t, rig.client, role, lane[1])
			outbox.passKeptExpiries(ctx, unfenced{})

			forward := handedNow(t, recv, "the second copy's expiry with the role claimed")
			if forward.EventID != key || forward.DedupeKey != contracts.RoleForwardDedupeKey(again, holder) {
				t.Fatalf("the holder took event %q under key %q, want event %s under %q", forward.EventID, forward.DedupeKey, key, contracts.RoleForwardDedupeKey(again, holder))
			}
			if lane := keptLane(t, rig.client, role); len(lane) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies, want no third keep once a session holds the role", role, len(lane))
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			if len(rows) != 2 || rows[1].attempt != 2 || !rows[1].settled || rows[1].outcome == nil || *rows[1].outcome != "forwarded" {
				t.Fatalf("the outbox recorded %+v, want attempt 2's expiry settled with the copy forwarded", rows)
			}
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
				t.Fatalf("T-1 holds the undelivered comments %+v, want none: the holder took the copy", comments)
			}
		})
	}
}

func TestAnExpiredRoutineCopyWaitsForANonControllerHolder(t *testing.T) {
	ctx := t.Context()
	rig := newRoleRig(t)
	const role = "expiry-now-a-controller"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.guardedDeps(t, nil)))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 || envelopeOf(t, lane[0]).EventID != envelopeKey(event.ID) {
		t.Fatalf("role kept %v, want one copy for event %d", lane, event.ID)
	}
	expire(t, rig.client, role, lane[0])
	recv := rig.receiver(t, feedHolder)
	rig.claim(t, role, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the expiry pass failed")
	}
	if got := recv.receivedNow(t, rig.client); len(got) != 0 {
		t.Fatalf("the controller received %v from expiry for a routine copy, want no forward", got)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 ||
		rows[0].settled || rows[0].outcome != nil || rows[0].failures != 0 || rows[0].due == nil {
		t.Fatalf("expiry recorded %+v, want one pending copy for the next eligible holder", rows)
	}
	const successor = "ses_expiry_ordinary_successor"
	ordinary := rig.receiver(t, successor)
	rig.claimRegisteredAt(t, role, feedHolder, roleresolution.GoneHorizon+time.Minute)
	rig.claim(t, role, successor, roleresolution.SessionEntry{SelfSubscribed: true})
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_role_copy_expiries
		set next_attempt_at = now() where event_id = $1 and settled_at is null`, event.ID); err != nil {
		t.Fatal(err)
	}
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the successor's expiry pass failed")
	}
	if got := ordinary.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != envelopeKey(event.ID) {
		t.Fatalf("successor received %v, want the original event %d once", got, event.ID)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 ||
		!rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
		t.Fatalf("successor's expiry recorded %+v, want one forwarded copy", rows)
	}
}

// provisionKeptNotices makes ENVOY_KEPT_NOTICES and Dispatch's marked durable on it from their
// declared row, with one copy, room for ten notices, and the durable's acknowledgement wait set to
// ackWait where it is not zero.
func provisionKeptNotices(t *testing.T, js natsgo.JetStreamContext, ackWait time.Duration) {
	t.Helper()
	i := slices.IndexFunc(topology.Declared(), func(row topology.Store) bool { return row.Name() == topology.KeptNoticesStream })
	if i < 0 {
		t.Fatalf("the topology declares no %s", topology.KeptNoticesStream)
	}
	row := topology.Declared()[i]
	config := row.Config()
	config.Replicas, config.MaxMsgs, config.MaxBytes = 1, 10, 1<<20
	if _, err := js.AddStream(&config); err != nil {
		t.Fatal(err)
	}
	durable := row.Consumers[0].Config
	if ackWait != 0 {
		durable.AckWait = ackWait
	}
	if _, err := js.AddConsumer(topology.KeptNoticesStream, &durable); err != nil {
		t.Fatal(err)
	}
}

func withMarkedExpiryReader(t *testing.T, rig *roleRig, deps Deps) Deps {
	t.Helper()
	provisionKeptNotices(t, rig.client.JS(), 0)
	deps.ReadMarkedExpiries = rig.client.ReadMarkedExpiries
	return deps
}

func TestTheFinalExpiryOfADeferredRoutineCopyStaysOwed(t *testing.T) {
	ctx := t.Context()
	rig := newRoleRig(t)
	const role = "expiry-deferred-final-keep"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := withMarkedExpiryReader(t, rig, rig.withIssueMessages(t, rig.guardedDeps(t, nil)))
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps-1)

	final := newestCopyOf(t, rig, role, event.ID)
	notice := expiryNoticeOf(t, role, final)
	if notice.Attempt != maxRoleKeeps {
		t.Fatalf("newest copy is from keep %d, want the final keep %d", notice.Attempt, maxRoleKeeps)
	}
	recv := rig.receiver(t, feedHolder)
	rig.claim(t, role, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	deferredID := bus.KeptCopyIdentity{Key: bus.MsgIDKey(envelopeOf(t, final)).String(), Role: role, Attempt: notice.Attempt, After: notice.Sequence}.LogicalID()
	if err := rig.client.PublishStoredAs(ctx, "notifications.envoy.kept.for.ordinary.role."+role, envelopeOf(t, final), deferredID); err != nil {
		t.Fatalf("store the copy for the next ordinary holder: %v", err)
	}
	notice.DeferredForOrdinaryHolder = true
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("publish the deferred copy's expiry notice: %v", err)
	}
	stored, err := rig.client.JS().GetLastMsg(topology.KeptNoticesStream, topology.MarkedExpirySubject)
	if err != nil {
		t.Fatal(err)
	}
	pass := func(phase string) {
		t.Helper()
		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
			t.Fatalf("%s: the expiry pass failed", phase)
		}
	}
	assertPending := func(phase string) {
		t.Helper()
		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != maxRoleKeeps-1 {
			t.Fatalf("%s: ordinary expiries = %+v, want the first %d keeps", phase, rows, maxRoleKeeps-1)
		}
		rows := markedExpiryRows(t, rig.database, event.ID, role)
		if len(rows) != 1 {
			t.Fatalf("%s: marked rows = %+v, want one for the validated final keep", phase, rows)
		}
		last := rows[0]
		if last.sequence != final.Sequence || last.settled || last.outcome != nil || last.failures != 0 || last.due == nil {
			t.Fatalf("%s: final expiry recorded %+v, want copy %d still owed to an eligible holder", phase, last, final.Sequence)
		}
		if lane := keptLane(t, rig.client, role); len(lane) != maxRoleKeeps {
			t.Fatalf("%s: ordinary lane has %d copies, want the original %d keeps", phase, len(lane), maxRoleKeeps)
		}
		if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
			t.Fatalf("%s: Dispatch wrote %+v, want no undelivered comment", phase, comments)
		}
		if got := recv.receivedNow(t, rig.client); len(got) != 0 {
			t.Fatalf("%s: the controller received %v, want no routine copy", phase, got)
		}
	}
	pass("dual holder")
	assertPending("dual holder")

	if _, err := rig.client.JS().Publish(topology.MarkedExpirySubject, stored.Data, natsgo.MsgId("another-listener's-deferred-expiry")); err != nil {
		t.Fatalf("repeat the deferred notice for the same original copy: %v", err)
	}
	claims, err := rig.client.JS().KeyValue("envoy_roles")
	if err != nil {
		t.Fatal(err)
	}
	if err := claims.Delete(role); err != nil {
		t.Fatalf("vacate the ordinary role: %v", err)
	}
	outbox = holding(t, deps)
	makeDue := func() {
		t.Helper()
		if _, err := rig.database.Pool.Exec(ctx, `update outbox_marked_role_copy_expiries
			set next_attempt_at = now() where event_id = $1 and settled_at is null`, event.ID); err != nil {
			t.Fatal(err)
		}
	}
	makeDue()
	pass("vacancy after publisher takeover")
	assertPending("vacancy after publisher takeover")

	const successor = "ses_expiry_final_ordinary_successor"
	ordinary := rig.receiver(t, successor)
	rig.claim(t, role, successor, roleresolution.SessionEntry{SelfSubscribed: true})
	makeDue()
	pass("eligible successor")
	pass("settled")
	want := envelopeOf(t, final)
	if got := ordinary.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != want.EventID ||
		got[0].DedupeKey != contracts.RoleForwardDedupeKey(want, successor) {
		t.Fatalf("successor received %v, want the original event %s once", got, want.EventID)
	}
	rows := markedExpiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].attempt != maxRoleKeeps || rows[0].sequence != final.Sequence ||
		!rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryForwarded {
		t.Fatalf("successor's marked expiries = %+v, want only original copy %d forwarded", rows, final.Sequence)
	}
}

func TestOldSchemaKeepsOrdinaryExpiryWorkingWhileMarkedExpiryWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	const ordinaryRole, markedRole = "ordinary-on-old-schema", "marked-expiry-old-schema"
	event := rig.routedEvent(t, "T-1", ordinaryRole, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, withMarkedExpiryReader(t, rig, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, ordinaryRole)
	if len(lane) != 1 || envelopeOf(t, lane[0]).EventID != envelopeKey(event.ID) {
		t.Fatalf("role %s kept %v, want one copy of event %d", ordinaryRole, lane, event.ID)
	}
	if _, err := rig.database.Pool.Exec(ctx, `drop table if exists outbox_marked_role_copy_expiries;
		alter table outbox_role_copy_expiries drop column deferred_for_ordinary_holder`); err != nil {
		t.Fatalf("take the expiry storage back to the schema before marked expiries: %v", err)
	}
	marked := expiryNoticeOf(t, markedRole, lane[0])
	marked.Attempt, marked.DeferredForOrdinaryHolder = 3, true
	if err := rig.client.PublishKeptCopyExpiry(ctx, marked); err != nil {
		t.Fatalf("store a parked copy's expiry notice as the listener does: %v", err)
	}
	expire(t, rig.client, ordinaryRole, lane[0])
	plain, err := rig.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(ordinaryRole))
	if err != nil {
		t.Fatalf("read role %s's ordinary expiry notice: %v", ordinaryRole, err)
	}
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the expiry pass on the old schema failed")
	}
	var cursor int64
	var kept bool
	if err := rig.database.Pool.QueryRow(ctx, `select
		coalesce((select sequence from outbox_kept_expiry_cursor), 0),
		exists(select from outbox_role_copy_expiries where event_id = $1 and outcome = 'kept')`, event.ID).Scan(&cursor, &kept); err != nil {
		t.Fatalf("read the ordinary expiry cursor and outcome: %v", err)
	}
	if cursor < int64(plain.Sequence) || !kept {
		t.Fatalf("after the old-schema pass the expiry cursor is %d and event %d kept again is %t, want the cursor at notice %d or past it and the copy kept again",
			cursor, event.ID, kept, plain.Sequence)
	}
	info, err := rig.client.JS().ConsumerInfo(topology.KeptNoticesStream, topology.MarkedExpiryDurable)
	if err != nil {
		t.Fatalf("read the marked expiry consumer: %v", err)
	}
	if info.NumPending != 1 || info.NumAckPending != 0 {
		t.Fatalf("the marked consumer has %d pending, %d unacknowledged, want the parked copy's notice unread", info.NumPending, info.NumAckPending)
	}
}

func TestADeferredExpiryReopensItsOriginalAfterAPlainExpiry(t *testing.T) {
	ctx := t.Context()
	rig := newRoleRig(t)
	const role = "expiry-deferred-after-plain"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, withMarkedExpiryReader(t, rig, rig.withIssueMessages(t, rig.guardedDeps(t, nil))))
	outbox.scan(ctx, unfenced{})
	expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps-2)

	original := newestCopyOf(t, rig, role, event.ID)
	extra := envelopeOf(t, original)
	extra.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), extra, "expiry-extra-copy"); err != nil {
		t.Fatal(err)
	}
	rig.claim(t, role, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	other := expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
	outbox.passKeptExpiries(ctx, unfenced{})
	notice := expire(t, rig.client, role, original)
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != maxRoleKeeps || rows[1].sequence != other.Sequence || rows[2].sequence != original.Sequence {
		t.Fatalf("before the late marker, rows = %+v, want both sequence %d and %d at the cap", rows, other.Sequence, original.Sequence)
	}
	for _, row := range rows[1:] {
		if !row.settled || row.outcome == nil || *row.outcome != expiryUndelivered {
			t.Fatalf("before the late marker, row %+v should be settled undelivered", row)
		}
	}

	before := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role))
	notice.DeferredForOrdinaryHolder = true
	for range 2 {
		if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
			t.Fatalf("publish the late deferred notice for original sequence %d: %v", notice.Sequence, err)
		}
	}
	if after := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); after != before {
		t.Fatalf("the ordinary stream stored %d more expiry notices, want none for the marked form", after-before)
	}
	if info, err := rig.client.JS().StreamInfo(topology.KeptNoticesStream); err != nil || info.State.Msgs != 1 {
		t.Fatalf("kept-notices stream state = %+v (%v), want one marked notice despite replay", info, err)
	}
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the marked expiry pass failed")
	}
	rows = expiryRows(t, rig.database, event.ID, role)
	if len(rows) != maxRoleKeeps || rows[1].outcome == nil || *rows[1].outcome != expiryUndelivered ||
		rows[2].sequence != original.Sequence || !rows[2].settled || rows[2].outcome == nil || *rows[2].outcome != expiryUndelivered {
		t.Fatalf("after the late marker, plain history = %+v, want both undelivered rows preserved", rows)
	}
	marked := markedExpiryRows(t, rig.database, event.ID, role)
	if len(marked) != 1 || marked[0].sequence != original.Sequence || marked[0].attempt != notice.Attempt ||
		marked[0].settled || marked[0].outcome != nil || marked[0].due == nil {
		t.Fatalf("after the late marker, marked rows = %+v, want only original copy %d pending", marked, original.Sequence)
	}

	const successor = "ses_expiry_reopened_ordinary_successor"
	ordinary := rig.receiver(t, successor)
	rig.claimRegisteredAt(t, role, feedHolder, roleresolution.GoneHorizon+time.Minute)
	rig.claim(t, role, successor, roleresolution.SessionEntry{SelfSubscribed: true})
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_marked_role_copy_expiries
		set next_attempt_at = now() where event_id = $1 and settled_at is null`, event.ID); err != nil {
		t.Fatal(err)
	}
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the successor's expiry pass failed")
	}
	want := envelopeOf(t, original)
	if got := ordinary.receivedNow(t, rig.client); len(got) != 1 || got[0].EventID != want.EventID ||
		got[0].DedupeKey != contracts.RoleForwardDedupeKey(want, successor) {
		t.Fatalf("successor received %v, want exactly the reopened copy %d", got, original.Sequence)
	}
}

// TestALostAckOfAMarkedExpiryGivesOneMoreDeliveryAndNoSecondRow commits a marked expiry notice and
// loses its acknowledgement: the connection the notice was read on closes between the commit and
// the ack, as when Dispatch stops there. After the durable's acknowledgement wait, here one second,
// the durable delivers the notice once more, and its second commit must add no row: the copy's one
// row in outbox_marked_role_copy_expiries stays alone (storeMarkedExpiry's ON CONFLICT ... DO
// NOTHING), and the second acknowledgement lands, so the durable delivers it no more.
func TestALostAckOfAMarkedExpiryGivesOneMoreDeliveryAndNoSecondRow(t *testing.T) {
	ctx := t.Context()
	rig := newRoleRig(t)
	const role = "expiry-marked-lost-ack"
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	provisionKeptNotices(t, rig.client.JS(), time.Second)
	deps := rig.withIssueMessages(t, rig.guardedDeps(t, nil))
	deps.ReadMarkedExpiries = rig.client.ReadMarkedExpiries
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps-1)

	final := newestCopyOf(t, rig, role, event.ID)
	notice := expiryNoticeOf(t, role, final)
	rig.claim(t, role, feedHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	deferredID := bus.KeptCopyIdentity{Key: bus.MsgIDKey(envelopeOf(t, final)).String(), Role: role, Attempt: notice.Attempt, After: notice.Sequence}.LogicalID()
	if err := rig.client.PublishStoredAs(ctx, "notifications.envoy.kept.for.ordinary.role."+role, envelopeOf(t, final), deferredID); err != nil {
		t.Fatalf("store the copy for the next ordinary holder: %v", err)
	}
	notice.DeferredForOrdinaryHolder = true
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("publish the deferred copy's expiry notice: %v", err)
	}

	var delivered []uint64
	lose := true
	lossy := deps
	lossy.ReadMarkedExpiries = func(ctx context.Context, limit int) ([]bus.MarkedExpiryDelivery, error) {
		reader := rig.client
		if lose {
			lose = false
			closing, err := envoybustest.Connect([]string{rig.url}, envoybustest.WithEnvironment(testnats.SeedOnly("")))
			if err != nil {
				return nil, err
			}
			defer closing.Close()
			reader = closing
		}
		deliveries, err := reader.ReadMarkedExpiries(ctx, limit)
		for _, delivery := range deliveries {
			delivered = append(delivered, delivery.Notice.Sequence)
		}
		return deliveries, err
	}
	outbox = holding(t, lossy)
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); !failed || len(delivered) != 1 {
		t.Fatalf("the pass that lost the acknowledgement took %v and failed=%t, want the one notice and a failure", delivered, failed)
	}
	if rows := markedExpiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].sequence != final.Sequence {
		t.Fatalf("the committed notice recorded %+v, want the one row of copy %d", rows, final.Sequence)
	}

	var redeliveryFailed bool
	testwait.Eventually(t, "the durable to deliver the notice whose acknowledgement was lost once more", func() bool {
		_, failed := outbox.passKeptExpiries(ctx, unfenced{})
		redeliveryFailed = failed
		return len(delivered) >= 2
	})
	if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the pass after the second delivery failed")
	}
	if len(delivered) != 2 || delivered[0] != delivered[1] {
		t.Fatalf("the durable delivered the stream sequences %v, want the one notice twice", delivered)
	}
	if rows := markedExpiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].sequence != final.Sequence {
		t.Fatalf("after the notice came again outbox_marked_role_copy_expiries holds %+v for event %d, want the one row of copy %d", rows, event.ID, final.Sequence)
	}
	if redeliveryFailed {
		t.Fatal("the pass that took the notice again failed, so its commit or its acknowledgement did not land")
	}
	state, err := rig.client.JS().ConsumerInfo(topology.KeptNoticesStream, topology.MarkedExpiryDurable)
	if err != nil || state.NumPending != 0 || state.NumAckPending != 0 {
		t.Fatalf("after the second acknowledgement the marked durable is %+v (%v), want nothing left to deliver", state, err)
	}
}

func TestAnExpiryStandInWaitsWhenItsHolderClaimsController(t *testing.T) {
	for _, timing := range []string{"synchronous", "asynchronous"} {
		t.Run(timing, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			const role, holder = "expiry-stand-in", "ses_expiry_stand_in_holder"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			count := 1
			if timing == "asynchronous" {
				count = 2
			}
			events := routedEvents(t, rig.database, rig.broker, "T-1", role, model.Actor{Kind: "user", ID: "alice"}, count)
			deps := rig.guardedDeps(t, nil)
			holding(t, deps).scan(ctx, unfenced{})
			for _, event := range events {
				expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
			}
			recv := rig.receiver(t, holder)
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			refusal := make(chan error, 1)
			eventKey := envelopeKey(events[0].ID)
			var requested, switched atomic.Bool
			claimController := func() error {
				if err := rig.claimUnder(feedRole, holder, roleresolution.SessionEntry{SelfSubscribed: true}); err != nil {
					t.Error(err)
					return err
				}
				switched.Store(true)
				return nil
			}
			deps.Publisher = expiryForwardPublisher{
				Client: rig.client,
				publish: func(item contracts.Envelope, send func() (envoybustest.StoredAck, error)) (envoybustest.StoredAck, error) {
					switch {
					case item.EventID != eventKey:
						if timing != "asynchronous" || !switched.Load() {
							err := fmt.Errorf("unexpected request for event %s before the held refusal", item.EventID)
							t.Error(err)
							return envoybustest.StoredAck{}, err
						}
						return envoybustest.StoredAck{}, envoybustest.ErrWindowDeadline
					case !requested.CompareAndSwap(false, true):
						return send()
					case timing == "synchronous":
						if err := claimController(); err != nil {
							return envoybustest.StoredAck{}, err
						}
						return envoybustest.StoredAck{}, envoybustest.ErrRefused
					default:
						go func() {
							if err := claimController(); err != nil {
								refusal <- err
								return
							}
							refusal <- envoybustest.ErrRefused
						}()
						select {
						case err := <-refusal:
							return envoybustest.StoredAck{}, err
						case <-ctx.Done():
							return envoybustest.StoredAck{}, ctx.Err()
						}
					}
				},
			}
			outbox := holding(t, deps)
			if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); failed || !requested.Load() || !switched.Load() || ctx.Err() != nil {
				t.Fatalf("expiry refusal fixture: pass failed = %t, requested = %t, claimed controller = %t, context = %v",
					failed, requested.Load(), switched.Load(), ctx.Err())
			}
			if got := recv.receivedNow(t, rig.client); len(got) != 0 {
				t.Fatalf("the controller received %v after the expiry publish was refused, want no stand-in", got)
			}
			rows := expiryRows(t, rig.database, events[0].ID, role)
			if len(rows) != 1 || rows[0].settled || rows[0].outcome != nil || rows[0].failures != 0 || rows[0].due == nil {
				t.Fatalf("expiry refusal recorded %+v, want one pending copy for an eligible holder", rows)
			}
		})
	}
}

type expiryForwardPublisher struct {
	*envoybustest.Client
	publish func(contracts.Envelope, func() (envoybustest.StoredAck, error)) (envoybustest.StoredAck, error)
}

func (p expiryForwardPublisher) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	return p.publish(item, func() (envoybustest.StoredAck, error) {
		return p.Client.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
	})
}

func (p expiryForwardPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	return p.publish(item, func() (envoybustest.StoredAck, error) {
		return p.Client.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
	})
}

type measuredCopy struct {
	item  contracts.Envelope
	msgID string
}

type roomlessExpiryPublisher struct {
	expiryForwardPublisher
	measured []measuredCopy
}

func (p *roomlessExpiryPublisher) FirstCopyTooLarge(item contracts.Envelope, msgID string, _ envoybustest.Keep) error {
	p.measured = append(p.measured, measuredCopy{item: item, msgID: msgID})
	if len(p.measured) == 1 {
		return fmt.Errorf("%w: no room for the origin header", envoybustest.ErrTooLarge)
	}
	return nil
}

// TestAGuardedExpiryForwardWithNoOriginRoomGoesAsItsStandIn holds the guarded forward of an expired
// role copy to the room that its first copy must leave for the origin header, with the form off and
// on: the forward is measured under its holder's agent-subject message id, a copy that leaves no
// room is refused before anything is published, and its stand-in is stored in its place on the
// subject the form places the holder's copy on.
func TestAGuardedExpiryForwardWithNoOriginRoomGoesAsItsStandIn(t *testing.T) {
	for _, form := range sessionCopyForms {
		t.Run(copyFormName(form), func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newRoleRig(t)
			const role, holder = "expiry-roomless", "ses_expiry_roomless_holder"
			rig.silent(t, contracts.RoleTopicPrefix+role)
			events := routedEvents(t, rig.database, rig.broker, "T-1", role, model.Actor{Kind: "user", ID: "alice"}, 1)
			deps := rig.guardedDeps(t, nil)
			deps.SessionCopyForm = form
			holding(t, deps).scan(ctx, unfenced{})
			expire(t, rig.client, role, newestCopyOf(t, rig, role, events[0].ID))
			rig.claim(t, role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			var published atomic.Int32
			roomless := &roomlessExpiryPublisher{expiryForwardPublisher: expiryForwardPublisher{
				Client: rig.client,
				publish: func(_ contracts.Envelope, send func() (envoybustest.StoredAck, error)) (envoybustest.StoredAck, error) {
					published.Add(1)
					return send()
				},
			}}
			deps.Publisher = roomless
			if _, failed := holding(t, deps).passKeptExpiries(ctx, unfenced{}); failed {
				t.Fatal("the expiry pass failed")
			}
			if len(roomless.measured) != 2 || published.Load() != 1 {
				t.Fatalf("the forward was measured %d times and published %d times, want the whole copy and its stand-in measured and the stand-in alone published",
					len(roomless.measured), published.Load())
			}
			for _, measured := range roomless.measured {
				if want := bus.ForwardMsgID(measured.item.DedupeKey, contracts.LegacyAgentSubject(holder)); measured.msgID != want {
					t.Errorf("the forward was measured under %q, want %q", measured.msgID, want)
				}
			}
			if stored := newestStored(t, rig, placedCopy(t, form, "TT", holder)); !stored.frame.Payload.Omitted {
				t.Errorf("the holder's copy is the whole copy, want its stand-in")
			}
		})
	}
}

func msgIDOf(lane []envoybustest.StoredMessage) string {
	if len(lane) == 0 {
		return ""
	}
	return lane[0].MsgID
}

func TestTheSameExpiryNoticeTwiceReopensTheRowOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-noticed-twice"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	notice := expire(t, rig.client, role, lane[0])
	data, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), data, natsgo.MsgId("another-listener's-store")); err != nil {
		t.Fatalf("store the same notice under a second message id: %v", err)
	}
	if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 2 {
		t.Fatalf("the stream holds %d notices of the copy, want the two the test stored", notices)
	}

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the first and one keep again", role, len(lane))
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 {
		t.Fatalf("the outbox recorded %+v, want attempt 1's expiry once", rows)
	}
}

func TestANoticeStoredAgainByTheWalkThatTookTheClaimOverReopensTheRowOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-stored-again"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	lane := keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[0])
	if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 1 {
		t.Fatalf("the stream holds %d notices of the copy, want the one both stores make", notices)
	}

	outbox.passKeptExpiries(ctx, unfenced{})
	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].attempt != 1 || rows[0].sequence != lane[0].Sequence || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v, want the copy's expiry once, at attempt 1, kept again", rows)
	}
	after := keptLane(t, rig.client, role)
	if len(after) != 2 || after[1].MsgID != envoybustest.KeptAttemptMsgID(envelopeOf(t, lane[0]).DedupeKey, role, 2) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's and one keep again under attempt 2", role, len(after), lastMsgID(after))
	}
	if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 1 {
		t.Fatalf("the stream holds %d notices of the copy after the late store, want one", notices)
	}
}

func TestAnExpiryOfAnotherCopyUnderARecordedAttemptCountsAsTheNextAttempt(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-other-copy"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the first copy's hour ended, want the copy kept again", role, len(lane))
	}

	taken := envelopeOf(t, lane[1])
	taken.DedupeKey = "agent.takeover.0123456789abcdef0123456789abcdef"
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	lane = keptLane(t, rig.client, role)
	if notice := expire(t, rig.client, role, lane[2]); notice.Attempt != 1 {
		t.Fatalf("the takeover's copy names attempt %d, want 1", notice.Attempt)
	}
	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 2 || rows[1].attempt != 2 || rows[1].sequence != lane[2].Sequence {
		t.Fatalf("the outbox recorded %+v, want the takeover copy's expiry as attempt 2", rows)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 4 || lane[3].MsgID != envoybustest.KeptAttemptMsgID(taken.DedupeKey, role, 3) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the event kept a third time under attempt 3", role, len(lane), lastMsgID(lane))
	}
}

func lastMsgID(lane []envoybustest.StoredMessage) string {
	if len(lane) == 0 {
		return ""
	}
	return lane[len(lane)-1].MsgID
}

func expiryCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce((select sequence from outbox_kept_expiry_cursor), 0)`).Scan(&cursor); err != nil {
		t.Fatalf("read the expiry cursor: %v", err)
	}
	return cursor
}

func newestCopyOf(t *testing.T, rig *roleRig, role string, eventID int64) envoybustest.StoredMessage {
	t.Helper()
	var newest *envoybustest.StoredMessage
	for _, stored := range keptLane(t, rig.client, role) {
		if envelopeOf(t, stored).SourceEventID == fmt.Sprint(eventID) {
			newest = &stored
		}
	}
	if newest == nil {
		t.Fatalf("role %s's kept lane holds no copy of event %d", role, eventID)
	}
	return *newest
}

func expireUpTo(t *testing.T, rig *roleRig, outbox *Outbox, hold fence, role string, eventID int64, last int) envoybustest.KeptCopyExpiry {
	t.Helper()
	var notice envoybustest.KeptCopyExpiry
	for keep := 1; keep <= last; keep++ {
		if notice = expire(t, rig.client, role, newestCopyOf(t, rig, role, eventID)); notice.Attempt != keep {
			t.Fatalf("event %d's newest copy names attempt %d, want %d", eventID, notice.Attempt, keep)
		}
		outbox.passKeptExpiries(context.Background(), hold)
	}
	return notice
}

type failingKeeps struct {
	*envoybustest.Client
	role string
	err  error
}

func (p failingKeeps) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return failingKeepsWindow{Sender: p.Client.WindowUntil(deadline), keeps: p}
}

type failingKeepsWindow struct {
	envoybustest.Sender
	keeps failingKeeps
}

func (w failingKeepsWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	if subject == envoybustest.KeptRoleSubject(w.keeps.role) {
		return answered(fmt.Errorf("test window: %w", w.keeps.err))
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func expiredOnce(t *testing.T, rig *roleRig, outbox *Outbox, role string) model.Event {
	t.Helper()
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	expire(t, rig.client, role, lane[0])
	return event
}

func TestARefusedKeepEndsItsEventRecordedUndelivered(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-refused"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)

	refusing := failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrRefused}
	holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing))).passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want its one settled undelivered", event.ID, rows)
	}
	comments := undeliveredRecords(t, rig.database, "T-1")
	if len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want one", comments)
	}
	if want := " UTC: Envoy refused it, and would refuse it again (`test window: refused`). "; !strings.Contains(comments[0].body, want) {
		t.Fatalf("the comment does not give the refusal %q:\n%s", want, comments[0].body)
	}
}

func TestTheOutboxsCountDecidesAnExpirysAttempt(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-attempt-count"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	notice := expiryNoticeOf(t, role, lane[0])
	notice.Attempt = 5
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].attempt != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want attempt 1 kept again", event.ID, rows)
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 0 {
		t.Fatalf("T-1 holds the undelivered comments %+v, want none after the first expiry", comments)
	}
}

func TestANoticeForACopyTheOutboxNeverKeptIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, other = "expiry-notice-routed", "expiry-notice-elsewhere"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.RoleTopicPrefix+other)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if _, err := rig.database.Pool.Exec(ctx, `
		update events set type = 'comment.created', payload = payload || '{"id": "not-a-uuid"}' where id = $1
	`, event.ID); err != nil {
		t.Fatalf("make event %d a comment's whose id is no uuid: %v", event.ID, err)
	}

	planted, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(other), lane[0].Data)
	if err != nil {
		t.Fatalf("store the event's copy on role %s's kept lane: %v", other, err)
	}
	unrouted := expiryNoticeOf(t, role, lane[0])
	unrouted.Role, unrouted.Sequence = other, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, unrouted); err != nil {
		t.Fatalf("store the notice for a role the event was never routed to: %v", err)
	}
	misfiled, err := json.Marshal(expiryNoticeOf(t, role, lane[0]))
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(other), misfiled)
	if err != nil {
		t.Fatalf("store the notice on another role's expiry subject: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	for _, r := range []string{role, other} {
		if rows := expiryRows(t, rig.database, event.ID, r); len(rows) != 0 {
			t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, r)
		}
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(ack.Sequence) {
		t.Fatalf("the expiry cursor is %d, want it at the misfiled notice's sequence %d, past both notices", cursor, ack.Sequence)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	if lane := keptLane(t, rig.client, other); len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the one the test planted", other, len(lane))
	}
}

func TestANoticeWhoseRoleIsNoRoleNameIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, invalid = "expiry-notice-valid", "Not-A-Role"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if _, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set published_destinations = array_append(published_destinations, $2) where id = $1
	`, event.ID, contracts.RoleTopicPrefix+invalid); err != nil {
		t.Fatalf("name the invalid role's topic among event %d's destinations: %v", event.ID, err)
	}
	planted, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(invalid), lane[0].Data)
	if err != nil {
		t.Fatalf("store the event's copy on role %s's kept lane: %v", invalid, err)
	}
	notice := expiryNoticeOf(t, role, lane[0])
	notice.Role, notice.Sequence = invalid, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice for role %s: %v", invalid, err)
	}
	stored, err := rig.client.NextStoredMessage(ctx, envoybustest.KeptExpiredSubject(invalid), 1)
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, invalid); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, invalid)
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(stored.Sequence) {
		t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, stored.Sequence)
	}
}

func TestAnUnavailableKeepIsCountedAndReleased(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-unavailable"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)
	deps, registry := rig.countingDeps(t)
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrUnavailable}

	before := databaseNow(t, rig.database)
	holding(t, deps).passKeptExpiries(ctx, unfenced{})
	after := databaseNow(t, rig.database)

	if body := failureReasons(t, registry); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`) {
		t.Fatalf("/metrics body = %q, want the unavailable keep counted as failed once", body)
	}
	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].failures != 0 || rows[0].settled || rows[0].due == nil ||
		rows[0].due.Before(before.Add(retry.BaseDelay-time.Second)) || rows[0].due.After(after.Add(retry.BaseDelay+time.Second)) {
		t.Fatalf("event %d's expiries are %+v, want one with no failed send, unsettled, due retry.BaseDelay (%v) after the pass",
			event.ID, rows, retry.BaseDelay)
	}
}

func TestAnUnacknowledgedKeepIsCountedUnanswered(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-unacknowledged"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)
	deps, registry := rig.countingDeps(t)
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: envoybustest.ErrNotAcknowledged}

	holding(t, deps).passKeptExpiries(ctx, unfenced{})

	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="unanswered"} 1`) || strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q, want the unacknowledged keep counted as unanswered once and nothing as failed", body)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].failures != 1 || rows[0].settled {
		t.Fatalf("event %d's expiries are %+v, want one with one failed send, unsettled", event.ID, rows)
	}
}
