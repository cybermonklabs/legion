package session

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func closeMiddleBlocks(t *testing.T, server *testnats.Server) int {
	t.Helper()
	dir := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list the blocks of %s: %v", bus.Stream, err)
	}
	var indexes []int
	for _, entry := range entries {
		name, isBlock := strings.CutSuffix(entry.Name(), ".blk")
		if index, err := strconv.Atoi(name); isBlock && err == nil {
			indexes = append(indexes, index)
		}
	}
	slices.Sort(indexes)
	if len(indexes) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the first messages' block, two filler blocks and the block a write goes to", len(indexes))
	}
	server.Stop(t)
	for _, index := range indexes[1 : len(indexes)-1] {
		block := filepath.Join(dir, strconv.Itoa(index)+".blk")
		if err := os.Chmod(block, 0); err != nil {
			t.Fatalf("take the permissions off %s: %v", block, err)
		}
		t.Cleanup(func() { _ = os.Chmod(block, 0o640) })
		if f, err := os.Open(block); err == nil {
			f.Close()
			t.Fatalf("%s still opens with no permissions: a process that may read any file cannot make the server's load of it fail", block)
		}
	}
	server.Start(t)
	return len(indexes) - 2
}

func TestAReapedSessionsStoredCountReadsNoBlockBeforeItsLastRegistration(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	server, url := testnats.Start(t)
	client := setupSessionBus(t, url)
	now := &clock{}
	r := reapingRegistry(t, client, now)
	const sessionID = "ses_reaped_past_blocks"
	publish := func(eventID string) {
		t.Helper()
		item := contracts.Envelope{
			EventID: eventID, Source: "agent", SourceSession: "ses_sender",
			Topic: contracts.LegacyAgentSubject(sessionID), DedupeKey: eventID,
			IssuedAt: time.Now().UnixMilli(), PayloadSummary: "stored for a session that stopped answering",
		}
		if err := client.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", eventID, err)
		}
	}
	publish("before-1")
	publish("before-2")
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish("notifications.team.reap-filler", filler, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	time.Sleep(10 * time.Millisecond)
	if err := r.Put(sessionID, SessionEntry{Port: 1, MachineID: "m1", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	time.Sleep(10 * time.Millisecond)
	closed := closeMiddleBlocks(t, server)
	testwait.Until(t, "the client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	publish("after-1")
	publish("after-2")
	publish("after-3")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Run("control: a read of the subject from past its first message walks the closed blocks", func(t *testing.T) {
		first, err := client.NextStoredMessage(ctx, contracts.LegacyAgentSubject(sessionID), 1)
		if err != nil {
			t.Fatalf("read the subject's first message: %v", err)
		}
		if next, err := client.NextStoredMessage(ctx, contracts.LegacyAgentSubject(sessionID), first.Sequence+2); err == nil {
			t.Fatalf("the read from %d past %d closed blocks found %d: the blocks are not the ones the walk loads", first.Sequence+2, closed, next.Sequence)
		}
	})

	now.advance(3 * time.Minute)
	met := metrics.New()
	stored := met.NewCounter("stored", "test")
	if reaped := r.ReapSessions(ctx, SessionReaper{Client: client, StoredAfterLastSeen: stored}); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the horizon", reaped)
	}
	if got := counterValue(t, met, "stored"); got != 3 {
		t.Fatalf("messages stored after the last registration = %d, want the 3 published after it, read with no block before the registration", got)
	}
}
