package outbox

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// TestAnExpiryNoticesCopyIsReadAtItsSequenceAlone stores a message on another subject, then two
// copies on a role's kept lane, and deletes the first copy. The control reads the lane by subject
// from the deleted copy and is seen on the wire. The read of the lane's copy at the deleted
// sequence must answer that the lane holds none there, and the check of a notice naming that copy
// must say the lane holds nothing at a sequence at or past the stream's first message; neither may
// read the stream by subject: a read by subject of a message the stream no longer holds walks every
// block to the subject's next message.
func TestAnExpiryNoticesCopyIsReadAtItsSequenceAlone(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	ctx := testwait.Context(t)
	const role = "copy-at-its-sequence"
	lane := bus.KeptRoleSubject(role)
	store := func(subject, key string) uint64 {
		t.Helper()
		body, err := json.Marshal(contracts.Envelope{EventID: key, SourceEventID: "41", DedupeKey: key})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(subject, body, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("store %s on %s: %v", key, subject, err)
		}
		return ack.Sequence
	}
	first := store(bus.NotificationTopicPrefix+"team.copy-at-filler", "filler")
	deleted := store(lane, "deleted")
	later := store(lane, "later")
	if err := client.JS().DeleteMsg(bus.Stream, deleted, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the copy at %d: %v", deleted, err)
	}
	byLane, byAny := watchLaneReads(t, url, lane), watchLaneReads(t, url, ">")

	t.Run("control: a read of the lane by subject is seen on the wire", func(t *testing.T) {
		body, err := json.Marshal(struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{Seq: deleted, NextFor: lane})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Connection().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, body); err != nil {
			t.Fatalf("send the read: %v", err)
		}
		if sent := byLane.since(client); !slices.Equal(sent, []uint64{deleted}) {
			t.Fatalf("the wire shows reads of the lane by subject from %v, want the control's from %d", sent, deleted)
		}
		byAny.since(client)
	})

	held, err := laneCopyAt(ctx, client, role, deleted, bus.KeptCopyOutbox, "41", "deleted")
	if err != nil || held.state != laneCopyNone {
		t.Fatalf("the lane's copy at the deleted sequence %d reads %+v (%v), want none, not the copy at %d", deleted, held, err, later)
	}
	notice := bus.KeptCopyExpiry{Role: role, Sequence: deleted, SourceEventID: "41", DedupeKey: "deleted", EventID: "deleted"}
	reason, err := noticedCopy(ctx, client, bus.StoredMessage{Sequence: later + 1}, notice)
	if err != nil || !strings.Contains(reason, "holds nothing at sequence") {
		t.Fatalf("the check of a notice naming the deleted copy at %d, past the stream's first message at %d, answers %q (%v), want the lane named as holding nothing there", deleted, first, reason, err)
	}
	if sent := append(byLane.since(client), byAny.since(client)...); len(sent) != 0 {
		t.Fatalf("the reads at a known sequence read the stream by subject from %v, want no read by subject", sent)
	}
}
