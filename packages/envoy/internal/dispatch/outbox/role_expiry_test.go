package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keptLane(t *testing.T, client *bus.Client, role string) []bus.StoredMessage {
	t.Helper()
	return storedOn(t, client, bus.KeptRoleSubject(role))
}

func storedOn(t *testing.T, client *bus.Client, subject string) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var messages []bus.StoredMessage
	for seq := uint64(1); ; {
		stored, err := client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return messages
		}
		if err != nil {
			t.Fatalf("read %s after %d: %v", subject, seq, err)
		}
		messages = append(messages, stored)
		seq = stored.Sequence + 1
	}
}

func expiryEvent(stored bus.StoredMessage) envoybus.KeptExpiryEvent {
	return envoybus.KeptExpiryEvent{DeliveryID: stored.MsgID, Sequence: stored.Sequence, Subject: stored.Subject, Data: stored.Data}
}

func envelopeOf(t *testing.T, stored bus.StoredMessage) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the kept copy at %d: %v", stored.Sequence, err)
	}
	return item
}

func expiryNoticeOf(t *testing.T, role string, stored bus.StoredMessage) bus.KeptCopyExpiry {
	t.Helper()
	item := envelopeOf(t, stored)
	return bus.KeptCopyExpiry{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
		Attempt:   bus.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role),
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence,
		KeptAt: stored.Time.UnixMilli(), DroppedAt: stored.Time.Add(time.Hour).UnixMilli(),
	}
}

func expire(t *testing.T, client *bus.Client, role string, stored bus.StoredMessage) bus.KeptCopyExpiry {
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
	rows, err := database.Pool.Query(context.Background(), `
		select keep_attempt, copy_sequence, outcome, settled_at is not null, attempt_count, next_attempt_at
		from outbox_role_copy_expiries where event_id = $1 and role = $2 order by keep_attempt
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

func undeliveredRecords(t *testing.T, database *store.Store, key string) []model.Event {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, type, actor, payload, notify from events where issue_key = $1 and type = $2 order by id
	`, key, model.RoleUndeliveredEventType)
	if err != nil {
		t.Fatalf("read the role.undelivered events of %s: %v", key, err)
	}
	defer rows.Close()
	var found []model.Event
	for rows.Next() {
		var event model.Event
		var actor, payload []byte
		if err := rows.Scan(&event.ID, &event.Type, &actor, &payload, &event.Notify); err != nil {
			t.Fatalf("scan a role.undelivered event of %s: %v", key, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of event %d: %v", event.ID, err)
		}
		var record model.RoleUndeliveredEventPayload
		if err := json.Unmarshal(payload, &record); err != nil {
			t.Fatalf("decode the payload of event %d: %v", event.ID, err)
		}
		event.Payload = record
		found = append(found, event)
	}
	return found
}

func TestAnExpiredOutboxCopyIsKeptAgainAndReachesAHolderThatClaimsTheRoleInTime(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, holder = "expiry-kept-again", "ses_expiry_claims_in_time"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	key := fmt.Sprintf("dispatch-%d", event.ID)
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 || lane[0].MsgID != bus.KeptMsgID(key, role) {
		t.Fatalf("role %s's kept lane holds %d copies (first id %q), want the scan's one under %q", role, len(lane), msgIDOf(lane), bus.KeptMsgID(key, role))
	}

	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	lane = keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies after the first copy's hour ended, want the copy kept again", role, len(lane))
	}
	again := envelopeOf(t, lane[1])
	if lane[1].MsgID != bus.KeptAttemptMsgID(key, role, 2) || again.DedupeKey != key || again.EventID != key ||
		bus.KeptCopyAttempt(lane[1].MsgID, again.DedupeKey, role) != 2 {
		t.Fatalf("the copy kept again is %q under id %q, want event %s under its own key and id %q (attempt 2)",
			again.EventID, lane[1].MsgID, key, bus.KeptAttemptMsgID(key, role, 2))
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 ||
		rows[0].sequence != lane[0].Sequence || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != "kept" {
		t.Fatalf("the outbox recorded %+v, want attempt 1's expiry settled with the copy kept again", rows)
	}

	recv := rig.receiver(t, holder)
	rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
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
	if records := undeliveredRecords(t, rig.database, "T-1"); len(records) != 0 {
		t.Fatalf("T-1 holds role.undelivered events %+v, want none: the holder took the copy", records)
	}
}

func msgIDOf(lane []bus.StoredMessage) string {
	if len(lane) == 0 {
		return ""
	}
	return lane[0].MsgID
}

func TestARoleNeverHeldEndsRecordedUndeliveredOnTheIssueAfterTheBound(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-never-held"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.AgentTopicPrefix+">")
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})

	last := expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps)

	if lane := keptLane(t, rig.client, role); len(lane) != maxRoleKeeps {
		t.Fatalf("role %s's kept lane holds %d copies, want the %d keeps of the bound and no more", role, len(lane), maxRoleKeeps)
	}
	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != maxRoleKeeps || rows[maxRoleKeeps-1].outcome == nil || *rows[maxRoleKeeps-1].outcome != "undelivered" || !rows[maxRoleKeeps-1].settled {
		t.Fatalf("the outbox recorded %+v, want the last expiry settled undelivered", rows)
	}
	records := undeliveredRecords(t, rig.database, "T-1")
	if len(records) != 1 {
		t.Fatalf("T-1 holds %d role.undelivered events, want one", len(records))
	}
	record := records[0].Payload.(model.RoleUndeliveredEventPayload)
	if record.EventID != event.ID || record.EventType != event.Type || record.Role != role || record.Keeps != maxRoleKeeps ||
		record.Reason != model.RoleUndeliveredExpired || record.KeptAt.UnixMilli() != last.KeptAt || record.DroppedAt.UnixMilli() != last.DroppedAt {
		t.Fatalf("the record is %+v, want event %d (%s) on role %s, %d keeps, expired, the last copy kept at %d and dropped at %d",
			record, event.ID, event.Type, role, maxRoleKeeps, last.KeptAt, last.DroppedAt)
	}
	if actor := records[0].Actor; actor.Kind != "system" || records[0].Notify {
		t.Fatalf("the record's actor is %+v and notify %v, want a system actor that notifies nobody", actor, records[0].Notify)
	}

	outbox.scan(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})
	if at := publishedAt(t, rig.database, records[0].ID); at == nil {
		t.Fatal("the outbox did not publish the role.undelivered event to the issue's topic")
	}
	want := []string{contracts.LegacyDispatchIssueSubject("T-1", model.RoleUndeliveredEventType),
		contracts.DispatchIssueSubject("TT", "T-1", model.RoleUndeliveredEventType)}
	if _, _, destinations := eventState(t, rig.database, records[0].ID); !slices.Equal(destinations, want) {
		t.Fatalf("the record reached %v, want only %v", destinations, want)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != maxRoleKeeps {
		t.Fatalf("role %s's kept lane holds %d copies after the record was published, want %d", role, len(lane), maxRoleKeeps)
	}
	if records := undeliveredRecords(t, rig.database, "T-1"); len(records) != 1 {
		t.Fatalf("T-1 holds %d role.undelivered events after a further pass, want one", len(records))
	}
}

type unreadableNoticeOnce struct {
	KeptExpiryNoticeReader
	sequence uint64
	refused  *bool
}

func (u unreadableNoticeOnce) Next(ctx context.Context, sequence uint64) (envoybus.KeptExpiryEvent, error) {
	notice, err := u.KeptExpiryNoticeReader.Next(ctx, sequence)
	if err == nil && notice.Sequence == u.sequence && !*u.refused {
		*u.refused = true
		return envoybus.KeptExpiryEvent{}, fmt.Errorf("read the notice at %d: %w", u.sequence, bus.ErrUnreadableSubject)
	}
	return notice, err
}

type unreadableCopyOnce struct {
	KeptLaneReader
	sequence uint64
	refused  *bool
}

func (u unreadableCopyOnce) NextStoredMessage(ctx context.Context, subject string, sequence uint64) (bus.StoredMessage, error) {
	stored, err := u.KeptLaneReader.NextStoredMessage(ctx, subject, sequence)
	if err == nil && stored.Sequence == u.sequence && !*u.refused {
		*u.refused = true
		return bus.StoredMessage{}, fmt.Errorf("read the kept copy at %d: %w", u.sequence, bus.ErrUnreadableSubject)
	}
	return stored, err
}

// TestAnUnreadableExpiryNoticeIsReadAgainAndNoneIsPassedOver reads two notices, of which the stream
// cannot open once the first, the second, or the kept copy the first names (bus.ErrUnreadableSubject).
// The pass that meets it fails, records what comes before it and leaves the cursor there, and the
// next pass records both expiries once.
func TestAnUnreadableExpiryNoticeIsReadAgainAndNoneIsPassedOver(t *testing.T) {
	t.Parallel()
	for _, unreadable := range []struct {
		name   string
		notice int
		copy   bool
	}{
		{name: "the first notice", notice: 0},
		{name: "the second notice", notice: 1},
		{name: "the copy the first notice names", notice: 0, copy: true},
	} {
		t.Run(unreadable.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			keeper := holding(t, rig.deps())
			roles := []string{"unreadable-notice-one", "unreadable-notice-two"}
			sequences, copies, events := make([]uint64, len(roles)), make([]uint64, len(roles)), make([]int64, len(roles))
			for i, role := range roles {
				rig.silent(t, contracts.RoleTopicPrefix+role)
				events[i] = rig.routedEvent(t, fmt.Sprintf("T-%d", i+1), role, model.Actor{Kind: "user", ID: "alice"}).ID
				keeper.scan(ctx, unfenced{})
				lane := keptLane(t, rig.client, role)
				if len(lane) != 1 {
					t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
				}
				notice := expiryNoticeOf(t, role, lane[0])
				copies[i] = notice.Sequence
				sequences[i] = storeNotice(t, rig.client, notice, bus.KeptExpiryMsgID(role, notice.Sequence))
			}
			deps := rig.deps()
			if unreadable.copy {
				deps.KeptLanes = unreadableCopyOnce{deps.KeptLanes, copies[unreadable.notice], new(bool)}
			} else {
				deps.KeptExpiryNotices = unreadableNoticeOnce{deps.KeptExpiryNotices, sequences[unreadable.notice], new(bool)}
			}
			outbox := holding(t, deps)

			for pass, want := range []struct {
				failed   bool
				recorded int
			}{{failed: true, recorded: unreadable.notice}, {recorded: len(roles)}} {
				if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed != want.failed {
					t.Errorf("pass %d ended full %t, failed %t; want full false, failed %t", pass+1, full, failed, want.failed)
				}
				for i, role := range roles {
					rows := 0
					if i < want.recorded {
						rows = 1
					}
					if got := expiryRows(t, rig.database, events[i], role); len(got) != rows {
						t.Errorf("after pass %d role %s has %d expiries recorded, want %d", pass+1, role, len(got), rows)
					}
				}
				cursor := int64(0)
				if want.recorded > 0 {
					cursor = int64(sequences[want.recorded-1])
				}
				if got := expiryCursor(t, rig.database); got != cursor {
					t.Errorf("after pass %d the cursor is %d, want %d, the last notice recorded", pass+1, got, cursor)
				}
			}
		})
	}
}

func TestTheSameExpiryNoticeTwiceReopensTheRowOnce(t *testing.T) {
	t.Run("two complete ids of one copy", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "expiry-noticed-twice"
		outbox := holding(t, rig.deps())
		event, kept := keptOnce(t, rig, outbox, role)
		notice := expiryNoticeOf(t, role, kept)
		ids := []string{"role-expired:" + kept.MsgID + ":nonce-a", "role-expired:" + kept.MsgID + ":nonce-b"}
		var last uint64
		for _, id := range ids {
			last = storeNotice(t, rig.client, notice, id)
			read, err := rig.notices.Next(ctx, last)
			if err != nil {
				t.Fatalf("read the notice stored under %q through the public reader: %v", id, err)
			}
			if read.DeliveryID != id || read.Sequence != last || dedupeKeyOf(t, read) != notice.DedupeKey {
				t.Fatalf("the public reader read %q at %d with dedupe key %q, want %q at %d with the body's %q",
					read.DeliveryID, read.Sequence, dedupeKeyOf(t, read), id, last, notice.DedupeKey)
			}
		}
		if notices := storedCopies(t, rig.client, bus.KeptExpiredSubject(role)); notices != 2 {
			t.Fatalf("the stream holds %d notices of the copy, want the two the test stored", notices)
		}

		outbox.passKeptExpiries(ctx, unfenced{})
		outbox.passKeptExpiries(ctx, unfenced{})

		if lane := keptLane(t, rig.client, role); len(lane) != 2 {
			t.Fatalf("role %s's kept lane holds %d copies, want the first and one keep again", role, len(lane))
		}
		rows := expiryRows(t, rig.database, event.ID, role)
		if len(rows) != 1 || rows[0].attempt != 1 {
			t.Fatalf("the outbox recorded %+v, want attempt 1's expiry once", rows)
		}
		if marks := expiryMarks(t, rig.database); !slices.Equal(marks, ids) {
			t.Fatalf("the receipt marks are %q, want the notices' two complete ids %q", marks, ids)
		}

		if _, err := rig.database.Pool.Exec(ctx, `update outbox_kept_expiry_cursor set sequence = 0`); err != nil {
			t.Fatalf("rewind the expiry cursor: %v", err)
		}
		rig.notices.Close()
		rig.notices = connectNotices(t, rig.url)
		holding(t, rig.deps()).passKeptExpiries(ctx, unfenced{})

		if marks := expiryMarks(t, rig.database); !slices.Equal(marks, ids) {
			t.Fatalf("the receipt marks are %q after the read again, want still %q", marks, ids)
		}
		if again := expiryRows(t, rig.database, event.ID, role); !reflect.DeepEqual(again, rows) {
			t.Fatalf("the outbox recorded %+v after the read again, want %+v as before it", again, rows)
		}
		if lane := keptLane(t, rig.client, role); len(lane) != 2 {
			t.Fatalf("role %s's kept lane holds %d copies after the read again, want still two", role, len(lane))
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
			t.Fatalf("the expiry cursor is %d after the read again, want the last notice's sequence %d", cursor, last)
		}
	})

	t.Run("a notice stored under no id", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "expiry-noticed-without-id"
		outbox := holding(t, rig.deps())
		event, kept := keptOnce(t, rig, outbox, role)
		sequence := storeNotice(t, rig.client, expiryNoticeOf(t, role, kept), "")
		if read, err := rig.notices.Next(ctx, sequence); err != nil || read.DeliveryID != "" || read.Sequence != sequence {
			t.Fatalf("the public reader read %q at %d (%v), want the notice at %d under no id", read.DeliveryID, read.Sequence, err, sequence)
		}

		outbox.passKeptExpiries(ctx, unfenced{})

		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
			t.Fatalf("the outbox recorded %+v, want attempt 1's expiry kept again", rows)
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(sequence) {
			t.Fatalf("the expiry cursor is %d, want the notice's sequence %d", cursor, sequence)
		}
		if marks := expiryMarks(t, rig.database); len(marks) != 0 {
			t.Fatalf("the receipt marks are %q, want none for a notice stored under no id", marks)
		}
	})

	t.Run("a notice the reader refuses before its transaction", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role, invalid = "expiry-noticed-refused", "Not-A-Role"
		outbox := holding(t, rig.deps())
		event, kept := keptOnce(t, rig, outbox, role)
		notice := expiryNoticeOf(t, role, kept)
		notice.Role = invalid
		sequence := storeNotice(t, rig.client, notice, "role-expired:"+kept.MsgID+":nonce-refused")

		outbox.passKeptExpiries(ctx, unfenced{})

		for _, r := range []string{role, invalid} {
			if rows := expiryRows(t, rig.database, event.ID, r); len(rows) != 0 {
				t.Fatalf("the outbox recorded %+v for role %s, want nothing", rows, r)
			}
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(sequence) {
			t.Fatalf("the expiry cursor is %d, want the refused notice's sequence %d", cursor, sequence)
		}
		if marks := expiryMarks(t, rig.database); len(marks) != 0 {
			t.Fatalf("the receipt marks are %q, want none for a refused notice", marks)
		}
	})

	t.Run("a notice the reader refuses inside its transaction", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role, other = "expiry-noticed-routed", "expiry-noticed-never-routed"
		rig.silent(t, contracts.RoleTopicPrefix+other)
		outbox := holding(t, rig.deps())
		event, kept := keptOnce(t, rig, outbox, role)
		planted, err := rig.client.JS().Publish(bus.KeptRoleSubject(other), kept.Data)
		if err != nil {
			t.Fatalf("store the event's copy on role %s's kept lane: %v", other, err)
		}
		notice := expiryNoticeOf(t, role, kept)
		notice.Role, notice.Sequence = other, planted.Sequence
		sequence := storeNotice(t, rig.client, notice, "role-expired:"+kept.MsgID+":nonce-unrouted")

		outbox.passKeptExpiries(ctx, unfenced{})

		if rows := expiryRows(t, rig.database, event.ID, other); len(rows) != 0 {
			t.Fatalf("the outbox recorded %+v for role %s, which the event was never routed to, want nothing", rows, other)
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(sequence) {
			t.Fatalf("the expiry cursor is %d, want the refused notice's sequence %d", cursor, sequence)
		}
		if marks := expiryMarks(t, rig.database); len(marks) != 0 {
			t.Fatalf("the receipt marks are %q, want none for a refused notice", marks)
		}
	})

	t.Run("an accepted notice of a kept delivery", func(t *testing.T) {
		rig := newRoleRig(t)
		const role = "expiry-noticed-delivery"
		seedIssue(t, rig.database, "T-1", nil)
		post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
		kept := keepDelivery(t, rig, role, post)
		carried := roleAttempt{
			attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
			state: model.DeliveryStateQueued, failure: sqlNull,
		}
		seedRoleAttempts(t, rig.database, post, role, carried)
		outbox := holding(t, rig.deps())
		id := "role-expired:" + kept.MsgID + ":nonce-delivery"
		sequence := storeNotice(t, rig.client, expiryNoticeOf(t, role, kept), id)

		passExpiries(t, outbox)

		if attempts := roleAttempts(t, rig.database, post); !slices.Equal(attempts, []roleAttempt{expiredAttempt(carried)}) {
			t.Fatalf("the comment's attempts are %+v, want its one attempt settled undelivered", attempts)
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(sequence) {
			t.Fatalf("the expiry cursor is %d, want the notice's sequence %d", cursor, sequence)
		}
		if marks := expiryMarks(t, rig.database); !slices.Equal(marks, []string{id}) {
			t.Fatalf("the receipt marks are %q, want the kept delivery's notice's id %q", marks, id)
		}
	})

	t.Run("a record a takeover rolls back", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "expiry-noticed-taken-over"
		deps := rig.deps()
		armed := armTakeover(t, rig.database, &deps)
		outbox := holding(t, deps)
		event, kept := keptOnce(t, rig, outbox, role)
		id := "role-expired:" + kept.MsgID + ":nonce-taken-over"
		sequence := storeNotice(t, rig.client, expiryNoticeOf(t, role, kept), id)

		armed.Store(true)
		outbox.passKeptExpiries(ctx, unfenced{})

		if armed.Load() {
			t.Fatal("the pass never reached a holder transaction's first read")
		}
		if marks := expiryMarks(t, rig.database); len(marks) != 0 {
			t.Fatalf("the receipt marks are %q after the takeover, want none", marks)
		}
		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
			t.Fatalf("the outbox recorded %+v after the takeover, want nothing", rows)
		}
		if cursor := expiryCursor(t, rig.database); cursor != 0 {
			t.Fatalf("the expiry cursor is %d after the takeover, want it unwritten", cursor)
		}

		if err := writePublisherHold(ctx, rig.database, outbox.instance); err != nil {
			t.Fatalf("give the publisher hold back to the outbox: %v", err)
		}
		outbox.passKeptExpiries(ctx, unfenced{})

		if marks := expiryMarks(t, rig.database); !slices.Equal(marks, []string{id}) {
			t.Fatalf("the receipt marks are %q once the hold is back, want %q", marks, id)
		}
		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].attempt != 1 {
			t.Fatalf("the outbox recorded %+v once the hold is back, want attempt 1's expiry", rows)
		}
		if cursor := expiryCursor(t, rig.database); cursor != int64(sequence) {
			t.Fatalf("the expiry cursor is %d once the hold is back, want the notice's sequence %d", cursor, sequence)
		}
	})
}

// Two of the ids break a column that would hold them as they are: one is longer than an index entry,
// one is no UTF-8. nats.go's decoder changes or loses the other two. The server drops the spaces that
// lead an id in its header and keeps the rest, and the notice is recorded under that complete id. So
// is the notice behind it.
func TestANoticeUnderAnIDPostgresRefusesAsTextOrKeyIsRecordedAndTheReaderGoesOn(t *testing.T) {
	long := randomRoleName(2800)
	for _, row := range []struct{ name, role, prefix, nonce, nextLine string }{
		{"longer than an index entry", long[:2600], "role-expired:", long[2600:], ""},
		{"not UTF-8", "expiry-id-no-utf8", "role-expired:\xff:", "nonce", ""},
		{"led by a tab and ended by a space, which nats.go trims", "expiry-id-blanks", "\trole-expired:", "nonce ", ""},
		{"in a header block that nats.go refuses", "expiry-id-refused-block", "role-expired:", "nonce", "\r\nno colon"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			const next = "expiry-after-an-odd-id"
			outbox := holding(t, rig.deps())
			event, kept := keptOnce(t, rig, outbox, row.role)
			rig.silent(t, contracts.RoleTopicPrefix+next)
			nextEvent := rig.routedEvent(t, "T-2", next, model.Actor{Kind: "user", ID: "alice"})
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, next)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", next, len(lane))
			}
			notice, nextNotice := expiryNoticeOf(t, row.role, kept), expiryNoticeOf(t, next, lane[0])
			ids := []string{row.prefix + kept.MsgID + ":" + row.nonce, bus.KeptExpiryMsgID(next, nextNotice.Sequence)}
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			block := "NATS/1.0\r\n" + natsgo.MsgIdHdr + ": " + ids[0] + row.nextLine + "\r\n\r\n"
			seed, _ := testnats.User(t)
			testnats.PublishHeaderBlock(t, rig.url, seed, bus.KeptExpiredSubject(row.role), []byte(block), data)
			last := storeNotice(t, rig.client, nextNotice, ids[1])

			outbox.passKeptExpiries(ctx, unfenced{})

			for _, copied := range []struct {
				event model.Event
				role  string
			}{{event, row.role}, {nextEvent, next}} {
				if rows := expiryRows(t, rig.database, copied.event.ID, copied.role); len(rows) != 1 || rows[0].attempt != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
					t.Fatalf("the outbox recorded %+v for the role named in %d bytes, want attempt 1's expiry kept again", rows, len(copied.role))
				}
			}
			if marks := expiryMarks(t, rig.database); !slices.Equal(marks, slices.Sorted(slices.Values(ids))) {
				t.Fatalf("the outbox holds the receipt marks %.80q, want the two notices' complete ids", marks)
			}
			if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the expiry cursor is %d, want the later notice's sequence %d", cursor, last)
			}
		})
	}
}

func randomRoleName(size int) string {
	const letters, digits = "abcdefghijklmnopqrstuvwxyz", "0123456789"
	source := rand.New(rand.NewPCG(7, 7))
	name := make([]byte, size)
	name[0] = letters[source.IntN(len(letters))]
	for i := 1; i < size; i++ {
		name[i] = (letters + digits)[source.IntN(len(letters)+len(digits))]
	}
	return string(name)
}

func keptOnce(t *testing.T, rig *roleRig, outbox *Outbox, role string) (model.Event, bus.StoredMessage) {
	t.Helper()
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	return event, lane[0]
}

func storeNotice(t *testing.T, client *bus.Client, notice bus.KeptCopyExpiry, msgID string) uint64 {
	t.Helper()
	data, err := json.Marshal(notice)
	if err != nil {
		t.Fatal(err)
	}
	var options []natsgo.PubOpt
	if msgID != "" {
		options = append(options, natsgo.MsgId(msgID))
	}
	ack, err := client.JS().Publish(bus.KeptExpiredSubject(notice.Role), data, options...)
	if err != nil {
		t.Fatalf("store the notice of role %s's copy %d under %q: %v", notice.Role, notice.Sequence, msgID, err)
	}
	return ack.Sequence
}

func dedupeKeyOf(t *testing.T, read envoybus.KeptExpiryEvent) string {
	t.Helper()
	var notice bus.KeptCopyExpiry
	if err := json.Unmarshal(read.Data, &notice); err != nil {
		t.Fatalf("decode the notice at %d: %v", read.Sequence, err)
	}
	return notice.DedupeKey
}

func expiryMarks(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select delivery_id from outbox_role_expiry_deliveries order by delivery_id`)
	if err != nil {
		t.Fatalf("read the receipt marks: %v", err)
	}
	defer rows.Close()
	var marks []string
	for rows.Next() {
		var mark []byte
		if err := rows.Scan(&mark); err != nil {
			t.Fatalf("scan a receipt mark: %v", err)
		}
		marks = append(marks, string(mark))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the receipt marks: %v", err)
	}
	return marks
}

func storedNoticeIDs(t *testing.T, client *bus.Client, role string) []string {
	t.Helper()
	var ids []string
	for _, stored := range storedOn(t, client, bus.KeptExpiredSubject(role)) {
		ids = append(ids, stored.MsgID)
	}
	slices.Sort(ids)
	return ids
}

func TestANoticeStoredAgainByTheWalkThatTookTheClaimOverReopensTheRowOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-stored-again"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	lane := keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[0])
	if notices := storedCopies(t, rig.client, bus.KeptExpiredSubject(role)); notices != 1 {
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
	if len(after) != 2 || after[1].MsgID != bus.KeptAttemptMsgID(envelopeOf(t, lane[0]).DedupeKey, role, 2) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's and one keep again under attempt 2", role, len(after), lastMsgID(after))
	}
	if notices := storedCopies(t, rig.client, bus.KeptExpiredSubject(role)); notices != 1 {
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
	if err := rig.client.PublishStoredAs(ctx, bus.KeptRoleSubject(role), taken, "takeover-copy"); err != nil {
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
	if lane := keptLane(t, rig.client, role); len(lane) != 4 || lane[3].MsgID != bus.KeptAttemptMsgID(taken.DedupeKey, role, 3) {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the event kept a third time under attempt 3", role, len(lane), lastMsgID(lane))
	}
	if marks, stored := expiryMarks(t, rig.database), storedNoticeIDs(t, rig.client, role); len(stored) != 2 || !slices.Equal(marks, stored) {
		t.Fatalf("the receipt marks are %q, want the two notices' stored message ids %q", marks, stored)
	}
}

func lastMsgID(lane []bus.StoredMessage) string {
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

func newestCopyOf(t *testing.T, rig *roleRig, role string, eventID int64) bus.StoredMessage {
	t.Helper()
	var newest *bus.StoredMessage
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

func expireUpTo(t *testing.T, rig *roleRig, outbox *Outbox, hold fence, role string, eventID int64, last int) bus.KeptCopyExpiry {
	t.Helper()
	var notice bus.KeptCopyExpiry
	for keep := 1; keep <= last; keep++ {
		if notice = expire(t, rig.client, role, newestCopyOf(t, rig, role, eventID)); notice.Attempt != keep {
			t.Fatalf("event %d's newest copy names attempt %d, want %d", eventID, notice.Attempt, keep)
		}
		outbox.passKeptExpiries(context.Background(), hold)
	}
	return notice
}

type failingKeeps struct {
	*bus.Client
	role string
	err  error
}

func (p failingKeeps) WindowUntil(deadline func() time.Time) bus.Sender {
	return failingKeepsWindow{Sender: p.Client.WindowUntil(deadline), keeps: p}
}

type failingKeepsWindow struct {
	bus.Sender
	keeps failingKeeps
}

func (w failingKeepsWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	if subject == bus.KeptRoleSubject(w.keeps.role) {
		return answered(fmt.Errorf("test window: %w", w.keeps.err))
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID)
}

func expiredOnce(t *testing.T, rig *roleRig, outbox *Outbox, role string) model.Event {
	t.Helper()
	event, kept := keptOnce(t, rig, outbox, role)
	expire(t, rig.client, role, kept)
	return event
}

func TestARefusedKeepEndsItsEventRecordedUndelivered(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keep-refused"
	event := expiredOnce(t, rig, holding(t, rig.deps()), role)

	holding(t, rig.publisherOn(failingKeeps{Client: rig.client, role: role, err: bus.ErrRefused})).passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || !rows[0].settled || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want its one settled undelivered", event.ID, rows)
	}
	records := undeliveredRecords(t, rig.database, "T-1")
	if len(records) != 1 {
		t.Fatalf("T-1 holds %d role.undelivered events, want one", len(records))
	}
	if record := records[0].Payload.(model.RoleUndeliveredEventPayload); record.Reason != model.RoleUndeliveredExpired || record.Keeps != 1 {
		t.Fatalf("the record is %+v, want reason expired after 1 keep", record)
	}
}

func TestTheOutboxsCountDecidesAnExpirysAttempt(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-attempt-count"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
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
	if records := undeliveredRecords(t, rig.database, "T-1"); len(records) != 0 {
		t.Fatalf("T-1 holds %d role.undelivered events, want none after the first expiry", len(records))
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

	planted, err := rig.client.JS().Publish(bus.KeptRoleSubject(other), lane[0].Data)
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
	ack, err := rig.client.JS().Publish(bus.KeptExpiredSubject(other), misfiled)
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
		update events set published_destinations = array_append(published_destinations, $2) where id = $1
	`, event.ID, contracts.RoleTopicPrefix+invalid); err != nil {
		t.Fatalf("name the invalid role's topic among event %d's destinations: %v", event.ID, err)
	}
	planted, err := rig.client.JS().Publish(bus.KeptRoleSubject(invalid), lane[0].Data)
	if err != nil {
		t.Fatalf("store the event's copy on role %s's kept lane: %v", invalid, err)
	}
	notice := expiryNoticeOf(t, role, lane[0])
	notice.Role, notice.Sequence = invalid, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice for role %s: %v", invalid, err)
	}
	stored, err := rig.client.NextStoredMessage(ctx, bus.KeptExpiredSubject(invalid), 1)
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
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: bus.ErrUnavailable}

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
	deps.Publisher = failingKeeps{Client: rig.client, role: role, err: bus.ErrNotAcknowledged}

	holding(t, deps).passKeptExpiries(ctx, unfenced{})

	body := failureReasons(t, registry)
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="unanswered"} 1`) || strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q, want the unacknowledged keep counted as unanswered once and nothing as failed", body)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].failures != 1 || rows[0].settled {
		t.Fatalf("event %d's expiries are %+v, want one with one failed send, unsettled", event.ID, rows)
	}
}
