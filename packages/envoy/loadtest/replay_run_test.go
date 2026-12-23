package main

import (
	"bytes"
	"context"
	"flag"
	"log"
	"strings"
	"testing"
	"time"
)

// TestRecipientsParityOutboxWaitEndsWhenAllIsPublishedOrAtItsBound: the replay step's outbox wait
// polls until no replayed event lacks its publish and no delivery row is pending for its quiet
// period on end, and then ends with nothing unpublished or pending in its record; a poll that sees
// work again starts the quiet period over; a wait that never sees it done ends at its bound, its
// record counting what is unpublished and pending, and its log naming each unpublished event.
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

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rr = &replayRun{lg: log.New(&logged, "", 0), outboxPoll: time.Millisecond, outboxQuiet: time.Second, outboxBound: time.Minute}
	if rec = rr.waitOutbox(ctx, func(context.Context) (replayOutboxPoll, error) { return stuck, nil }); rec.Ended != replayOutboxStopped {
		t.Fatalf("a wait whose step stopped: %+v; want it ended stopped", rec)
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
