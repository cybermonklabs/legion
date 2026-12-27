package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestANoticeThatNamesNoCopyOfItsEventIsPassedOver(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-notice-copy"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	second := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	firstCopy, secondCopy := newestCopyOf(t, rig, role, first.ID), newestCopyOf(t, rig, role, second.ID)
	published, err := rig.client.NextStoredMessage(ctx, "notifications.dispatch.>", 1)
	if err != nil {
		t.Fatalf("read the issue topic message the scan published: %v", err)
	}
	undecodable, err := rig.client.JS().Publish(bus.KeptRoleSubject(role), []byte("{not an envelope"))
	if err != nil {
		t.Fatalf("store a message no read can decode on role %s's kept lane: %v", role, err)
	}
	removed, err := rig.client.JS().Publish(bus.KeptExpiredSubject("expiry-notice-elsewhere"), []byte("removed below"))
	if err != nil {
		t.Fatalf("store the message the test removes: %v", err)
	}
	if err := rig.client.JS().DeleteMsg(bus.Stream, removed.Sequence); err != nil {
		t.Fatalf("remove the message at %d: %v", removed.Sequence, err)
	}

	for _, forged := range []struct {
		what     string
		sequence uint64
	}{
		{"another event's copy", secondCopy.Sequence},
		{"a message no read can decode", undecodable.Sequence},
		{"a message of another subject", published.Sequence},
		{"a sequence no message stands at", removed.Sequence},
	} {
		notice := expiryNoticeOf(t, role, firstCopy)
		notice.Sequence = forged.sequence
		data, err := json.Marshal(notice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rig.client.JS().Publish(bus.KeptExpiredSubject(role), data, natsgo.MsgId("forged: "+forged.what)); err != nil {
			t.Fatalf("store the notice naming %s: %v", forged.what, err)
		}
	}
	info, err := rig.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	early := expiryNoticeOf(t, role, firstCopy)
	early.Sequence = info.State.LastSeq + 2
	data, err := json.Marshal(early)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptExpiredSubject(role), data, natsgo.MsgId("forged: a copy stored after it")); err != nil {
		t.Fatalf("store the notice naming a copy stored after it: %v", err)
	}
	if later, err := rig.client.JS().Publish(bus.KeptRoleSubject(role), firstCopy.Data); err != nil || later.Sequence != early.Sequence {
		t.Fatalf("store the first event's copy after its notice: %v, want it at %d", err, early.Sequence)
	}
	expire(t, rig.client, role, secondCopy)
	last, err := rig.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the last notice back: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, first.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, whose copy no notice named, want nothing", rows, first.ID)
	}
	if rows := expiryRows(t, rig.database, second.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("the outbox recorded %+v for event %d, want its one real notice kept again", rows, second.ID)
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(last.Sequence) {
		t.Fatalf("the expiry cursor is %d, want it at the last notice's sequence %d", cursor, last.Sequence)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 5 {
		t.Fatalf("role %s's kept lane holds %d messages, want the scan's two copies, the two the test stored and the second event's keep again", role, len(lane))
	}
}

func TestANoticeOfACopyTheStreamNoLongerHoldsEndsItsEventAsGone(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-copy-retention"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	notice, err := rig.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}
	if err := rig.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: notice.Sequence}); err != nil {
		t.Fatalf("purge the stream below the notice at %d: %v", notice.Sequence, err)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 0 {
		t.Fatalf("role %s's kept lane holds %d copies after the purge, want none", role, len(lane))
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	rows := expiryRows(t, rig.database, event.ID, role)
	if len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want its one row settled undelivered", event.ID, rows)
	}
	records := undeliveredRecords(t, rig.database, "T-1")
	if len(records) != 1 || records[0].Payload.(model.RoleUndeliveredEventPayload).Reason != model.RoleUndeliveredCopyGone {
		t.Fatalf("T-1 holds role.undelivered records %+v, want one with the reason %s", records, model.RoleUndeliveredCopyGone)
	}
}

func TestAnExpiredCopyWhoseSequenceHoldsAnotherCopyIsGone(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-copy-replaced"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	first := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	second := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.deps())
	outbox.scan(ctx, unfenced{})
	firstCopy, secondCopy := newestCopyOf(t, rig, role, first.ID), newestCopyOf(t, rig, role, second.ID)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values ($1, $2, 1, $3, $4, now() - interval '1 hour', now())
	`, first.ID, role, int64(secondCopy.Sequence), envelopeOf(t, firstCopy).DedupeKey); err != nil {
		t.Fatalf("record event %d's expiry at the second copy's sequence: %v", first.ID, err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, first.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("event %d's expiries are %+v, want its one row settled undelivered", first.ID, rows)
	}
	records := undeliveredRecords(t, rig.database, "T-1")
	if len(records) != 1 || records[0].Payload.(model.RoleUndeliveredEventPayload).Reason != model.RoleUndeliveredCopyGone {
		t.Fatalf("T-1 holds role.undelivered records %+v, want one with the reason %s", records, model.RoleUndeliveredCopyGone)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the scan's two and no keep again", role, len(lane), lastMsgID(lane))
	}
	if rows := expiryRows(t, rig.database, second.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, want nothing", rows, second.ID)
	}
}

func TestACursorOfAnotherStreamIsSetBackToThisStreamsStart(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-stream-again"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	notice, err := rig.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}
	streamID, err := rig.client.StreamID(ctx)
	if err != nil || streamID == "" {
		t.Fatalf("the stream's identity is %q (%v), want one", streamID, err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, 'a-stream-before-this-one')
	`, int64(notice.Sequence)+1000); err != nil {
		t.Fatalf("plant the cursor of another stream: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want the notice below the old cursor recorded and kept again", event.ID, rows)
	}
	var cursor int64
	var cursorStream string
	if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil {
		t.Fatalf("read the cursor: %v", err)
	}
	if cursor != int64(notice.Sequence) || cursorStream != streamID {
		t.Fatalf("the cursor is %d in stream %q, want %d in stream %q", cursor, cursorStream, notice.Sequence, streamID)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one and the keep again", role, len(lane))
	}
}

type noIdentity struct{ KeptLaneReader }

func (noIdentity) StreamID(context.Context) (string, error) { return "", bus.ErrNoStreamID }

func TestAStreamWithNoIdentityHasNoNoticeRead(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-no-identity"
	deps := rig.deps()
	deps.KeptLanes = noIdentity{rig.client}
	blind := holding(t, deps)
	event := expiredOnce(t, rig, blind, role)

	if _, failed := blind.passKeptExpiries(ctx, unfenced{}); !failed {
		t.Fatal("the pass over a stream with no identity did not report failed")
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v from a stream with no identity, want nothing", rows)
	}
	var written bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists (select 1 from outbox_kept_expiry_cursor)`).Scan(&written); err != nil || written {
		t.Fatalf("the expiry cursor was written (%v, %v), want no row", written, err)
	}

	seeing := holding(t, rig.deps())
	seeing.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v once the reader answers the identity, want its notice recorded and kept again", event.ID, rows)
	}
}

func TestAMarkedKeepEndsWithTheNoticeOfItsOwnOrALaterCopy(t *testing.T) {
	t.Parallel()
	ended := compatibleAttempt{state: model.DeliveryStateFailed, failure: model.KeptDeliveryExpiredError(false)}
	for _, row := range []struct {
		name   string
		before bool
		later  int
		stands bool
	}{
		{name: "the notice comes before the record", before: true},
		{name: "the notice comes after the record"},
		{name: "a takeover put the send back on the lane", later: 5},
		{name: "the notice names an older copy", later: -1, stands: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			target := "role:" + unheldRole
			rig := newCompatibleRig(t, nil, nil)
			moved := rig.moved(t, untargeted("The message before the move."))[0]
			rig.listener.refuseKeeps(unheldRole, true)
			reply := rig.mention(t, "Can the reviewer take this?", map[string]any{"reply_to": moved}, target)
			rig.scan(t)
			if first := commentAttempt(t, rig.database, reply, target, 1); first.state != model.DeliveryStateFailed {
				t.Fatalf("the reply's first attempt reads %+v, want failed", first)
			}
			rig.listener.refuseKeeps(unheldRole, false)
			attempt := rig.retry(t, "messages", reply, map[string]any{"delivery": "steer"})
			sequence := rig.listener.nextKeep()
			if row.before {
				rig.endKeep(t, reply, unheldRole, keptEnvelope(sequence), sequence)
			}
			rig.pass(t)
			sends := rig.listener.allSends()
			if len(sends) == 0 {
				t.Fatal("the listener was sent nothing for the Retry, want a keep for the role")
			}
			if last := sends[len(sends)-1]; last.role != unheldRole || last.post != "comment/"+reply {
				t.Errorf("the Retry was kept as %+v, want a keep for the role that names the comment %s", last, reply)
			}
			if !row.before {
				if comment, message := rig.sides(t, reply, target, attempt); comment.state != model.DeliveryStateQueued || message.state != model.DeliveryStateQueued {
					t.Fatalf("the kept Retry reads %+v on the comment and %+v on the message, want queued on both", comment, message)
				}
				rig.endKeep(t, reply, unheldRole, keptEnvelope(sequence), sequence+row.later)
			}
			want := ended
			if row.stands {
				want, _ = rig.sides(t, reply, target, attempt)
				want.state = model.DeliveryStateQueued
			}
			if comment, message := rig.sides(t, reply, target, attempt); comment != want || message != want {
				t.Errorf("the attempt reads %+v on the comment and %+v on the message, want %+v on both", comment, message, want)
			}
		})
	}
}
