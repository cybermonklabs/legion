package main

import (
	"bytes"
	"context"
	"flag"
	"log"
	"net"
	"strings"
	"testing"
	"time"
)

// TestRecipientsParityOutboxWaitEndsWhenAllIsPublishedOrAtItsBound: the replay step's outbox wait
// polls until no replayed event lacks its publish and no delivery row is pending for its quiet
// period on end, and then ends with nothing unpublished or pending in its record; a poll that sees
// work again starts the quiet period over; a wait that never sees it done ends at its bound, its
// record counting what is unpublished and pending, and its log naming each unpublished event; a
// poll that blocks past the bound ends the wait at the bound, never quiet, and a connection that
// blocks past it ends the wait unread.
func TestRecipientsParityOutboxWaitEndsWhenAllIsPublishedOrAtItsBound(t *testing.T) {
	var logged bytes.Buffer
	rr := &replayRun{lg: log.New(&logged, "", 0), outboxPoll: time.Millisecond, outboxQuiet: 20 * time.Millisecond, outboxBound: 10 * time.Second}
	clear := replayOutboxPoll{Pending: map[string]int{"delivery_intents": 0, "comment_deliveries": 0, "message_deliveries": 0}}
	busy := replayOutboxPoll{Unpublished: []int64{4101}, Pending: map[string]int{"delivery_intents": 1, "comment_deliveries": 0, "message_deliveries": 0}}
	// Busy, clear, busy again, then clear for good: the first clear poll's quiet period is cut
	// short by the busy one after it.
	script := []replayOutboxPoll{busy, clear, busy}
	polls := 0
	read := func(context.Context) (replayOutboxPoll, error) {
		polls++
		if polls <= len(script) {
			return script[polls-1], nil
		}
		return clear, nil
	}
	started := time.Now()
	rec := rr.waitOutbox(context.Background(), read)
	if rec.Ended != replayOutboxQuiet || rec.UnpublishedEvents != 0 || rec.PendingRows["delivery_intents"] != 0 || polls < 5 {
		t.Fatalf("a wait that saw the outbox done: %+v after %d polls; want it ended quiet with nothing left", rec, polls)
	}
	if rec.WaitS < 0.02 || time.Since(started) > 5*time.Second || rec.BoundS != 10 || rr.meta.OutboxWait != rec {
		t.Fatalf("a wait that saw the outbox done: %+v; want at least its 20 ms quiet period, under its bound, in meta.json's record", rec)
	}

	logged.Reset()
	rr = &replayRun{lg: log.New(&logged, "", 0), outboxPoll: time.Millisecond, outboxQuiet: 20 * time.Millisecond, outboxBound: 50 * time.Millisecond}
	stuck := replayOutboxPoll{Unpublished: []int64{4107, 4109}, Pending: map[string]int{"delivery_intents": 0, "comment_deliveries": 2, "message_deliveries": 1}}
	rec = rr.waitOutbox(context.Background(), func(context.Context) (replayOutboxPoll, error) { return stuck, nil })
	if rec.Ended != replayOutboxBound || rec.UnpublishedEvents != 2 || rec.PendingRows["comment_deliveries"] != 2 || rec.PendingRows["message_deliveries"] != 1 || rec.WaitS < 0.05 {
		t.Fatalf("a wait whose outbox stays busy: %+v; want it ended at its 50 ms bound counting 2 unpublished events and the pending rows", rec)
	}
	if text := logged.String(); !strings.Contains(text, "4107") || !strings.Contains(text, "4109") {
		t.Fatalf("a wait that ended at its bound logged %q; want each unpublished event's id", text)
	}

	// The first poll finds the outbox done; the second blocks until its context ends, and would
	// find it done again long after the bound.
	rr = &replayRun{lg: log.New(&logged, "", 0), outboxPoll: time.Millisecond, outboxQuiet: 20 * time.Millisecond, outboxBound: 50 * time.Millisecond}
	polls = 0
	blocked := func(ctx context.Context) (replayOutboxPoll, error) {
		polls++
		if polls == 1 {
			return clear, nil
		}
		select {
		case <-ctx.Done():
			return replayOutboxPoll{}, ctx.Err()
		case <-time.After(2 * time.Second):
			return clear, nil
		}
	}
	started = time.Now()
	if rec = rr.waitOutbox(context.Background(), blocked); rec.Ended != replayOutboxBound || time.Since(started) > time.Second {
		t.Fatalf("a wait whose poll blocked past its 50 ms bound: %+v after %v; want it ended at the bound, not quiet", rec, time.Since(started))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rr = &replayRun{lg: log.New(&logged, "", 0), outboxPoll: time.Millisecond, outboxQuiet: time.Second, outboxBound: time.Minute}
	if rec = rr.waitOutbox(ctx, func(context.Context) (replayOutboxPoll, error) { return stuck, nil }); rec.Ended != replayOutboxStopped {
		t.Fatalf("a wait whose step stopped: %+v; want it ended stopped", rec)
	}

	// A server that accepts the connection and never answers it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		var held []net.Conn
		defer func() {
			for _, c := range held {
				c.Close()
			}
		}()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			held = append(held, c)
		}
	}()
	rr = &replayRun{lg: log.New(&logged, "", 0), pg: "postgres://loadtest@" + ln.Addr().String() + "/dispatch?sslmode=disable",
		outboxPoll: time.Millisecond, outboxQuiet: 20 * time.Millisecond, outboxBound: 50 * time.Millisecond}
	waited := make(chan struct{})
	go func() {
		defer close(waited)
		rr.waitStackOutbox(context.Background())
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("a wait whose connection never answered was still connecting 5 s after its 50 ms bound")
	}
	if rr.meta.OutboxWait == nil || rr.meta.OutboxWait.Ended != replayOutboxUnread {
		t.Fatalf("a wait whose connection never answered recorded %+v; want it ended unread", rr.meta.OutboxWait)
	}
}

// TestRecipientsParityOutboxWaitFlag: -replay-outbox-wait waits for nothing unless given, and a
// negative bound is refused by name.
func TestRecipientsParityOutboxWaitFlag(t *testing.T) {
	parse := func(args ...string) (replayOptions, error) {
		fs := flag.NewFlagSet("replay", flag.ContinueOnError)
		rf := registerReplayFlags(fs)
		if err := fs.Parse(append([]string{"-replay-inputs", "x"}, args...)); err != nil {
			t.Fatal(err)
		}
		return rf.options(1)
	}
	if o, err := parse(); err != nil || o.outboxWait != 0 {
		t.Fatalf("no -replay-outbox-wait: %v, %v; want a wait of 0", o.outboxWait, err)
	}
	if o, err := parse("-replay-outbox-wait", "15m"); err != nil || o.outboxWait != 15*time.Minute {
		t.Fatalf("-replay-outbox-wait 15m: %v, %v", o.outboxWait, err)
	}
	if _, err := parse("-replay-outbox-wait", "-1s"); err == nil || !strings.Contains(err.Error(), "-replay-outbox-wait") {
		t.Fatalf("-replay-outbox-wait -1s: error %v, want one naming the flag", err)
	}
}
