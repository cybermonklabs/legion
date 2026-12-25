package outbox

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
	"github.com/sjawhar/envoy/testnatsstream"
)

// fixedFloorLanes reads the kept lanes through the outbox's client and answers one floor, read by
// the test, for every read of the floor.
type fixedFloorLanes struct {
	*bus.Client
	floor streamfloor.Floor
}

func (f fixedFloorLanes) CachedReadFloor(context.Context, streamfloor.Bounds) (streamfloor.Floor, error) {
	return f.floor, nil
}

// TestAHandoverReadsNoLaneFromACursorBelowTheReadFloor keeps one copy on a role's lane and moves
// the role's drain cursor to it, stores about 27 MB of filler, closes every block but the first and
// the last, reads the floor at the stream's end, and keeps a second copy there. The control reads
// the lane by subject from past the cursor, and the closed blocks keep it from the second copy. The
// handover's read of the lane must answer "does not lead" with no error and send no read by
// subject: the listener's drain of the lane delivers the copy in order. Its twin, a batch that
// handed the holder everything before the second copy, must find that copy leading with one read
// from there.
func TestAHandoverReadsNoLaneFromACursorBelowTheReadFloor(t *testing.T) {
	server, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	ctx := testwait.Context(t)
	const role = "handover-below-the-floor"
	lane := bus.KeptRoleSubject(role)
	keep := func(key string) uint64 {
		t.Helper()
		body, err := json.Marshal(contracts.Envelope{EventID: key, DedupeKey: key})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(lane, body, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("keep the copy %s: %v", key, err)
		}
		return ack.Sequence
	}
	handled := keep("handled")
	cursor, err := json.Marshal(bus.KeptRoleCursor{Kept: handled})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatalf("move role %s's cursor to %d: %v", role, handled, err)
	}
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(bus.NotificationTopicPrefix+"team.handover-floor-filler", filler, natsgo.Context(ctx)); err != nil {
			t.Fatalf("store filler: %v", err)
		}
	}
	blocks := server.StreamBlocks(t, bus.Stream)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the copy's, two of filler and the one a write goes to", len(blocks))
	}
	server.Stop(t)
	testnats.CloseBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the outbox's client to reconnect once its server started again", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	floor, err := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: time.Hour, Bytes: 1})
	if err != nil {
		t.Fatalf("read the floor: %v", err)
	}
	item := contracts.Envelope{EventID: "kept", DedupeKey: "kept"}
	kept := keep(item.DedupeKey)
	t.Logf("role %s's cursor passed %d; the floor is %+v; the new copy is at %d", role, handled, floor, kept)

	t.Run("control: a read by subject from past the cursor does not reach the copy past the closed blocks", func(t *testing.T) {
		body, err := json.Marshal(struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{Seq: handled + 1, NextFor: lane})
		if err != nil {
			t.Fatal(err)
		}
		reply, err := client.Connection().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, body)
		if err != nil {
			t.Fatalf("send the read: %v", err)
		}
		var answer struct {
			Message *struct {
				Sequence uint64 `json:"seq"`
			} `json:"message"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err == nil && answer.Message != nil && answer.Message.Sequence == kept {
			t.Fatalf("the read by subject from %d found the copy at %d past the closed blocks: the blocks are not the ones the walk loads", handled+1, kept)
		}
	})

	wire := watchLaneReads(t, url, lane)
	reader := fixedFloorLanes{Client: client, floor: floor}
	if leads, seq, err := keptCopyLeadsTheLane(ctx, reader, role, item, 0); leads || seq != 0 || err != nil {
		t.Fatalf("the handover behind the copy at %d with role %s's cursor at %d reads leads=%t at %d (%v), want does-not-lead and no error", kept, role, handled, leads, seq, err)
	}
	if sent := wire.since(client); len(sent) != 0 {
		t.Fatalf("the handover with role %s's cursor at %d below the floor %d read the lane by subject from %v, want no read", role, handled, floor.Seq, sent)
	}
	if leads, seq, err := keptCopyLeadsTheLane(ctx, reader, role, item, kept-1); !leads || seq != kept || err != nil {
		t.Fatalf("the handover of a batch that handed the holder everything before %d reads leads=%t at %d (%v), want the copy at %d leading", kept, leads, seq, err, kept)
	}
	if sent := wire.since(client); len(sent) != 1 || sent[0] != kept {
		t.Fatalf("the handover of a batch that handed the holder everything before %d read the lane by subject from %v, want one read from %d", kept, sent, kept)
	}
}

// laneReads records the stored-message reads of the stream that name one subject, as the server
// receives them.
type laneReads struct {
	t       *testing.T
	msgs    chan *natsgo.Msg
	mark    string
	subject string
}

func watchLaneReads(t *testing.T, url, subject string) *laneReads {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	w := &laneReads{t: t, msgs: make(chan *natsgo.Msg, 1<<12), mark: natsgo.NewInbox(), subject: subject}
	for _, watched := range []string{"$JS.API.STREAM.MSG.GET." + bus.Stream, w.mark} {
		if _, err := conn.ChanSubscribe(watched, w.msgs); err != nil {
			t.Fatalf("subscribe to %s: %v", watched, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return w
}

// since is the starts of the reads of the subject by subject the server received since the last
// call, of those client sent before it.
func (w *laneReads) since(client *bus.Client) []uint64 {
	w.t.Helper()
	if err := client.Connection().Publish(w.mark, nil); err != nil {
		w.t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		w.t.Fatal(err)
	}
	var starts []uint64
	for {
		msg := testwait.Receive(w.t, "the mark published after the reads", w.msgs)
		if msg.Subject == w.mark {
			return starts
		}
		var read struct {
			Seq  uint64 `json:"seq"`
			Next string `json:"next_by_subj"`
		}
		if json.Unmarshal(msg.Data, &read) == nil && read.Next == w.subject {
			starts = append(starts, read.Seq)
		}
	}
}

// TestAHandoverReadsNoLaneFartherThanOneHopFromTheStreamsEnd keeps one copy on a role's lane and
// moves the role's drain cursor to it, stores 600 messages on another subject, and keeps a second
// copy, with a floor at the stream's first sequence whose hop is 2 sequences. The second copy lies
// about 600 past the cursor:
// the handover must answer "does not lead" and send no read by subject. Its control, a batch that
// handed the holder everything before the second copy, lies within one hop and must find that
// copy leading with one read.
func TestAHandoverReadsNoLaneFartherThanOneHopFromTheStreamsEnd(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	ctx := testwait.Context(t)
	const role = "handover-past-one-hop"
	lane := bus.KeptRoleSubject(role)
	keep := func(key string) uint64 {
		t.Helper()
		body, err := json.Marshal(contracts.Envelope{EventID: key, DedupeKey: key})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(lane, body, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("keep the copy %s: %v", key, err)
		}
		return ack.Sequence
	}
	handled := keep("handled")
	cursor, err := json.Marshal(bus.KeptRoleCursor{Kept: handled})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatalf("move role %s's cursor to %d: %v", role, handled, err)
	}
	for range 600 {
		if _, err := client.JS().Publish(bus.NotificationTopicPrefix+"team.handover-hop-filler", []byte("{}"), natsgo.Context(ctx)); err != nil {
			t.Fatalf("store filler: %v", err)
		}
	}
	item := contracts.Envelope{EventID: "kept", DedupeKey: "kept"}
	kept := keep(item.DedupeKey)
	wire := watchLaneReads(t, url, lane)
	reader := fixedFloorLanes{Client: client, floor: streamfloor.Floor{First: 1, Seq: 1, Hop: 2}}

	for _, row := range []struct {
		name   string
		handed uint64
		leads  bool
		reads  []uint64
	}{
		{name: "the copy lies about 600 sequences past the cursor, farther than one hop", handed: 0},
		{name: "control: the copy lies one sequence past what the batch handed", handed: kept - 1, leads: true, reads: []uint64{kept}},
	} {
		leads, seq, err := keptCopyLeadsTheLane(ctx, reader, role, item, row.handed)
		if err != nil || leads != row.leads || row.leads && seq != kept {
			t.Errorf("%s: the handover reads leads=%t at %d (%v), want leads=%t at the copy %d", row.name, leads, seq, err, row.leads, kept)
		}
		if sent := wire.since(client); !slices.Equal(sent, row.reads) {
			t.Errorf("%s: the handover read the lane by subject from %v, want %v", row.name, sent, row.reads)
		}
	}
}
