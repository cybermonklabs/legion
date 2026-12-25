package outbox

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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
	published, err := bustest.NextStored(ctx, rig.client, "notifications.dispatch.>", 1)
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
		if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), data, natsgo.MsgId("forged: "+forged.what)); err != nil {
			t.Fatalf("store the notice naming %s: %v", forged.what, err)
		}
	}
	info, err := rig.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	early := expiryNoticeOf(t, role, firstCopy)
	early.Sequence = info.State.LastSeq + 1000
	data, err := json.Marshal(early)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(bus.KeptNoticeExpiredSubject(role), data, natsgo.MsgId("forged: a sequence the stream never stored")); err != nil {
		t.Fatalf("store the notice naming a sequence the stream never stored: %v", err)
	}
	expire(t, rig.client, role, secondCopy)
	last, err := lastKeptNotice(ctx, rig.client, bus.KeptNoticeExpiredSubject(role))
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
	if cursor := keptNoticesAcked(t, rig.client); cursor != last.Sequence {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d, want it at the last notice's sequence %d", cursor, last.Sequence)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 4 {
		t.Fatalf("role %s's kept lane holds %d messages, want the scan's two copies, the one the test stored and the second event's keep again", role, len(lane))
	}
}

func TestANoticeOfACopyTheStreamNoLongerHoldsEndsItsEventAsGone(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-copy-retention"
	outbox := holding(t, rig.deps())
	event := expiredOnce(t, rig, outbox, role)
	notice, err := lastKeptNotice(ctx, rig.client, bus.KeptNoticeExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the notice back: %v", err)
	}
	info, err := rig.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream's last sequence: %v", err)
	}
	if err := rig.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: info.State.LastSeq + 1}); err != nil {
		t.Fatalf("purge the stream through its last sequence %d, the copy the notice at %d names among them: %v", info.State.LastSeq, notice.Sequence, err)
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

type noIdentity struct{ KeptLaneReader }

func (noIdentity) StreamEnd(context.Context) (string, uint64, uint64, time.Time, error) {
	return "", 0, 0, time.Time{}, bus.ErrNoStreamID
}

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
	if acked := keptNoticesAcked(t, rig.client); acked != 0 {
		t.Fatalf("Dispatch's durable acknowledged the notices through %d after the pass over a stream with no identity, want none", acked)
	}

	seeing := holding(t, rig.deps())
	seeing.passKeptExpiries(ctx, unfenced{})
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v once the reader answers the identity, want its notice recorded and kept again", event.ID, rows)
	}
}
