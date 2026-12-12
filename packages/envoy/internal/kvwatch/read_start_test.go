package kvwatch_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A write in the start callback must precede both the stream sample and the subscription's
// snapshot. The callback also reads the watcher's accessor, which would deadlock under its lock.
func TestAReadStartPrecedesTheStreamReadAndSubscription(t *testing.T) {
	_, kv := bucket(t, testnats.URL(t))
	held := newCreatedThenWritten(t)
	script := scripted(kv, held.step())
	streams := &heldStreams{JetStream: kv.Streams()}
	into := newSeen()
	type start struct {
		number, sampled, revision uint64
		streamReads, watches      int
		err                       error
	}
	started := make(chan start, 1)
	var w *kvwatch.Watcher
	w = kvwatch.New("test cache", streams.handle(script.handle()), into,
		kvwatch.WithStreamProbeInterval(0), kvwatch.WithReadStart(func(number uint64) {
			sampled := w.StreamReads()
			reads, watches := streams.reads(), script.watches()
			revision, err := kv.Put("written-at-start", []byte("1"))
			started <- start{number: number, sampled: sampled, revision: revision, streamReads: reads, watches: watches, err: err}
		}))
	t.Cleanup(w.Stop)
	w.Start()
	observed := testwait.Receive(t, "the pre-stream read-start callback", started)
	if observed.err != nil {
		t.Fatalf("write in the read-start callback: %v", observed.err)
	}
	if observed.number != 1 || observed.sampled != observed.number || observed.streamReads != 0 || observed.watches != 0 {
		t.Fatalf("at read start: %+v; want attempt 1 assigned, with no stream read or subscription yet", observed)
	}
	testwait.Receive(t, "the subscription to receive its whole snapshot", held.scanned)
	held.let()
	if err := w.WaitFollowing(testwait.Context(t)); err != nil {
		t.Fatalf("complete the read: %v", err)
	}
	done := into.completions()
	if len(done) != 1 || done[0].StreamRead != observed.number || done[0].LastSeq != observed.revision || !into.has("written-at-start") {
		t.Fatalf("completed reads %+v, written key present %t; want the start's identity and write in both the stream sample and copy", done, into.has("written-at-start"))
	}
}

// A stream-read or subscription failure still has a start, but no BeginRead or completion.
// The repaired attempt has a new identity, and an attempt after Stop invokes no callback.
func TestAFailedReadAttemptHasAStartButCannotComplete(t *testing.T) {
	for _, failure := range []string{"stream_read", "subscription"} {
		t.Run(failure, func(t *testing.T) {
			_, kv := bucket(t, testnats.URL(t))
			failed := errors.New("the test refuses this read attempt")
			var handle bus.KeyValue
			if failure == "stream_read" {
				streams := &heldStreams{JetStream: kv.Streams()}
				streams.refuse(failed)
				handle = streams.handle(kv)
			} else {
				handle = scripted(kv, fails(failed)).handle()
			}
			into := newSeen()
			started := make(chan uint64, 3)
			w := kvwatch.New("test cache", handle, into, kvwatch.WithStreamProbeInterval(0),
				kvwatch.WithReadStart(func(number uint64) { started <- number }))
			t.Cleanup(w.Stop)
			w.Start()
			if err := w.WaitReady(testwait.Context(t)); err != nil {
				t.Fatalf("wait for the failed start: %v", err)
			}
			if number := testwait.Receive(t, "the failed attempt's start", started); number != 1 {
				t.Fatalf("the failed attempt's stream read = %d, want 1", number)
			}
			if !errors.Is(w.Err(), failed) || len(into.reads()) != 0 || len(into.completions()) != 0 {
				t.Fatalf("failed attempt: error %v, begun %+v, completed %+v; want the refusal and no installed read", w.Err(), into.reads(), into.completions())
			}

			if err := kvwatch.WatchOn(w, kv); err != nil {
				t.Fatalf("repair the failed attempt: %v", err)
			}
			if err := w.WaitFollowing(testwait.Context(t)); err != nil {
				t.Fatalf("complete the repaired read: %v", err)
			}
			if number := testwait.Receive(t, "the repaired attempt's start", started); number != 2 {
				t.Fatalf("the repaired attempt's stream read = %d, want 2", number)
			}
			if done := into.completions(); len(done) != 1 || done[0].StreamRead != 2 {
				t.Fatalf("completed reads %+v, want only repaired attempt 2", done)
			}
			w.Stop()
			if err := kvwatch.WatchOn(w, kv); err != nil {
				t.Fatalf("watch after Stop: %v", err)
			}
			select {
			case number := <-started:
				t.Fatalf("a stopped watcher called read start for attempt %d", number)
			default:
			}
		})
	}
}
