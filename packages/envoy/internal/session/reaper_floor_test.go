package session

import (
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
)

// TestAReapedSessionsStoredCountReadsNoBlockBeforeItsLastRegistration stores two messages for a
// session, about 27 MB of filler, then the session's last registration, closes every block but the
// first and the last, and stores three more messages for the session. The control reads the subject
// by subject from past its second message, and the closed blocks keep it from the later ones. With the default floor
// the count must be the 3 messages stored after the registration, read from the first message
// stored since, and exact. With a floor two messages from the end, above the registration, it must
// be the 2 messages at or above the floor, marked partial.
func TestAReapedSessionsStoredCountReadsNoBlockBeforeItsLastRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		bounds  func(state natsgo.StreamState) streamfloor.Bounds
		count   int
		bounded bool
	}{
		{name: "the default floor lies below the registration",
			bounds: func(natsgo.StreamState) streamfloor.Bounds { return streamfloor.Bounds{} }, count: 3},
		{name: "a floor two messages from the end lies above the registration",
			bounds: func(state natsgo.StreamState) streamfloor.Bounds {
				return streamfloor.Bounds{Window: time.Hour, Bytes: 2*state.Bytes/state.Msgs + 1}
			}, count: 2, bounded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.Start(t)
			client := setupSessionBus(t, url)
			ctx := testwait.Context(t)
			const sessionID = "ses_reaped_past_blocks"
			subject := contracts.LegacyAgentSubject(sessionID)
			publish := func(body string) uint64 {
				t.Helper()
				ack, err := client.JS().Publish(subject, []byte(body), natsgo.Context(ctx))
				if err != nil {
					t.Fatalf("store %s: %v", body, err)
				}
				return ack.Sequence
			}
			publish(`{"before":1}`)
			second := publish(`{"before":2}`)
			filler := make([]byte, 900_000)
			for range 30 {
				if _, err := client.JS().Publish("notifications.team.reap-filler", filler, natsgo.Context(ctx)); err != nil {
					t.Fatalf("store filler: %v", err)
				}
			}
			time.Sleep(10 * time.Millisecond)
			lastSeen := time.Now().UnixMilli()
			time.Sleep(10 * time.Millisecond)
			blocks := server.StreamBlocks(t, bus.Stream)
			if len(blocks) < 4 {
				t.Fatalf("the stream holds %d blocks, want at least 4: the first messages', two of filler and the one a write goes to", len(blocks))
			}
			server.Stop(t)
			testnats.CloseBlocks(t, blocks[1:len(blocks)-1])
			server.Start(t)
			testwait.Until(t, "the client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connected()
			})
			var after []uint64
			for i := range 3 {
				after = append(after, publish(`{"after":`+string(rune('1'+i))+`}`))
			}

			body, err := json.Marshal(struct {
				Seq     uint64 `json:"seq"`
				NextFor string `json:"next_by_subj"`
			}{Seq: second + 1, NextFor: subject})
			if err != nil {
				t.Fatal(err)
			}
			reply, err := client.Connection().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, body)
			if err != nil {
				t.Fatalf("send the control read: %v", err)
			}
			var answer struct {
				Message *struct {
					Sequence uint64 `json:"seq"`
				} `json:"message"`
			}
			if err := json.Unmarshal(reply.Data, &answer); err == nil && answer.Message != nil && answer.Message.Sequence == after[0] {
				t.Fatalf("control: the read by subject from %d found the message at %d past the closed blocks: the blocks are not the ones the walk loads", second+1, after[0])
			}

			reaper := SessionReaper{Client: client}
			stream, read := reaper.streamState(ctx)
			if !read {
				t.Fatal("read the stream's state")
			}
			reaper.FloorBounds = row.bounds(stream)
			count, bounded := reaper.storedAfterLastSeen(ctx, sessionID, lastSeen, stream.LastSeq, time.Now().Add(reapStoredReadBudget))
			if count != row.count || bounded != row.bounded {
				t.Fatalf("the count of messages stored after the last registration is %d (bounded %t), want %d (bounded %t)", count, bounded, row.count, row.bounded)
			}
		})
	}
}
