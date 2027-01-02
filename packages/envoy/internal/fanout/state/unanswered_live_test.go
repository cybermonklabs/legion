//go:build natslive

package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func oneServerState(t *testing.T, url string, limit time.Duration) (*State, nats.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo("KV_envoy_fanout"); err != nil {
		if _, err := js.AddStream(&nats.StreamConfig{Name: "KV_envoy_fanout", Subjects: []string{"$KV.envoy_fanout.>"}, MaxMsgsPerSubject: 1, AllowDirect: true, AllowMsgTTL: true, DenyDelete: true}); err != nil {
			t.Fatal(err)
		}
	}
	kv, err := bus.OpenKeyValueWaiting(testnats.Context(t), conn, js, "envoy_fanout", limit)
	if err != nil {
		t.Fatal(err)
	}
	return New(kv), js
}

type request struct {
	name, subject string
	ask           func(context.Context, *State) error
}

func singleReads() []request {
	const get = "$JS.API.STREAM.MSG.GET.KV_envoy_fanout"
	return []request{
		{"a row's read", get, func(ctx context.Context, s *State) error { _, _, err := s.ReadRow(ctx, 0, "session"); return err }},
		{"a place's read", get, func(ctx context.Context, s *State) error { _, _, err := s.ReadPlace(ctx, 0); return err }},
		{"a sign's read", get, func(ctx context.Context, s *State) error { _, _, err := s.ReadSign(ctx, 0); return err }},
		{"an owner's read", get, func(ctx context.Context, s *State) error { _, err := s.ReadOwner(ctx, 0); return err }},
		{"the read that settles a write", get, func(ctx context.Context, s *State) error {
			s.mu.Lock()
			s.pending["newest.0.session"] = true
			s.mu.Unlock()
			_, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
			return err
		}},
	}
}

func TestAReadWhoseFirstQuestionHasNoAnswerIsAskedAgain(t *testing.T) {
	_, url := testnats.Start(t)
	reads := singleReads()
	relay := testnats.StartUnansweredRelayOn(t, url, reads[0].subject)
	s, _ := oneServerState(t, relay.URL(), time.Hour)
	relay.Arm(len(reads))
	errs := make(chan error, len(reads))
	for _, read := range reads {
		go func() {
			if err := read.ask(testnats.Context(t), s); err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				errs <- fmt.Errorf("%s: %w", read.name, err)
				return
			}
			errs <- nil
		}()
	}
	for n, late := 0, time.After(10*time.Second); n < len(reads); n++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Error(err)
			}
		case <-late:
			t.Fatalf("%d of %d reads are back after 10 s, and %d questions were asked", n, len(reads), relay.Sent())
		}
	}
}

func TestARequestWithoutAnAnswerEndsAtTheClientsLimit(t *testing.T) {
	const limit, within = 300 * time.Millisecond, 10 * time.Second
	for _, c := range append(singleReads(), request{"a write", "$KV.envoy_fanout.newest.0.session", func(ctx context.Context, s *State) error {
		answer, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
		if answer.Outcome != Unknown {
			t.Errorf("a write that no server answers is %+v, want it unknown", answer)
		}
		return err
	}}) {
		t.Run(c.name, func(t *testing.T) {
			_, url := testnats.Start(t)
			relay := testnats.StartUnansweredRelayOn(t, url, c.subject)
			s, _ := oneServerState(t, relay.URL(), limit)
			relay.Arm(1)
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- c.ask(ctx, s) }()
			select {
			case err := <-ended:
				if err == nil || relay.Sent() != 1 {
					t.Fatalf("ended with %v after %d requests, want an error after the one without an answer", err, relay.Sent())
				}
			case <-time.After(within):
				t.Fatalf("still waits after %s, with a client's limit of %s", within, limit)
			}
			answer, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
			for bound := testnats.Context(t); answer.Outcome == Unknown && bound.Err() == nil; {
				answer, err = s.WriteRow(ctx, 0, "session", copyRow(), 0)
			}
			if err != nil || answer.Outcome != Stored {
				t.Fatalf("the write after it: %+v, %v", answer, err)
			}
		})
	}
}

func TestAStoredWriteWhoseAnswerIsLostIsSettledByItsNextTry(t *testing.T) {
	mark := native.FanoutBehind{
		LogID: "log", LogSeq: 7, List: []byte(`{"session":"held"}`), ListLogSeq: 2, ListLogID: "log",
		ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine,
	}
	later := copyRow()
	later.Copy, later.LogSeq = 2, 2
	for name, c := range map[string]struct {
		write, next func(context.Context, *State, Owner, uint64) (Answer, error)
	}{
		"row": {
			func(ctx context.Context, s *State, _ Owner, _ uint64) (Answer, error) {
				return s.WriteRow(ctx, 0, "session", copyRow(), 0)
			},
			func(ctx context.Context, s *State, _ Owner, at uint64) (Answer, error) {
				return s.WriteRow(ctx, 0, "session", later, at)
			},
		},
		"place": {
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.WritePlace(ctx, 0, placeAt(10), o)
			},
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.WritePlace(ctx, 0, placeAt(20), o)
			},
		},
		"mark": {
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.WriteBehind(ctx, 0, "held", mark, o)
			},
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.EndBehind(ctx, 0, "held", o)
			},
		},
		"end": {
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.EndBehind(ctx, 0, "held", o)
			},
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				return s.WriteBehind(ctx, 0, "held", mark, o)
			},
		},
		"owner": {
			func(ctx context.Context, s *State, o Owner, _ uint64) (Answer, error) {
				_, answer, err := s.TakeOwner(ctx, 0, "own", o.Revision)
				return answer, err
			},
			func(ctx context.Context, s *State, _ Owner, at uint64) (Answer, error) {
				_, answer, err := s.TakeOwner(ctx, 0, "own", at)
				return answer, err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, url := testnats.Start(t)
			s, js := oneServerState(t, url, 3*time.Second)
			ctx := testnats.Context(t)
			owner, taken, err := s.TakeOwner(ctx, 0, "own", 0)
			if err != nil || taken.Outcome != Stored {
				t.Fatalf("take the slice: %+v, %v", taken, err)
			}
			s.js = &lostAnswer{JetStream: s.js, lose: nats.ErrTimeout}
			if answer, err := c.write(ctx, s, owner, 0); err == nil || answer.Outcome != Unknown {
				t.Fatalf("a write whose answer is lost: %+v, %v", answer, err)
			}
			stored := lastOfBucket(t, js)
			last := stored
			answer, err := c.write(ctx, s, owner, 0)
			if errors.Is(err, ErrOwnerRenewalNeeded) {
				var renewal Answer
				if owner, renewal, err = s.RenewOwner(ctx, 0, owner); err != nil || renewal.Outcome != Stored {
					t.Fatalf("renew the claim: %+v, %v", renewal, err)
				}
				last = renewal.Seq
				answer, err = c.write(ctx, s, owner, 0)
			}
			if err != nil || answer.Outcome != Stored || answer.Seq != stored || lastOfBucket(t, js) != last {
				t.Fatalf("the same write again: %+v, %v, and the bucket's last number is %d; want %d and %d", answer, err, lastOfBucket(t, js), stored, last)
			}
			if answer, err := c.next(ctx, s, owner, stored); err != nil || answer.Outcome != Stored || answer.Seq != last+1 {
				t.Fatalf("another write of the key after it: %+v, %v; want number %d", answer, err, last+1)
			}
		})
	}
}

type heldWrite struct {
	jetstream.JetStream
	held *nats.Msg
}

func (j *heldWrite) PublishMsg(_ context.Context, m *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	j.held = &nats.Msg{Subject: m.Subject, Header: m.Header, Data: m.Data}
	return nil, nats.ErrTimeout
}

func TestAnOwnersRewriteIsMadeAfterOneWhoseAnswerWasLost(t *testing.T) {
	for name, lost := range map[string]bool{"its answer came": false, "its answer was lost": true} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := clusterState(t)
			ctx := t.Context()
			direct := s.js
			first, taken, err := s.TakeOwner(ctx, 3, "own", 0)
			if err != nil || taken.Outcome != Stored {
				t.Fatalf("take the slice: %+v, %v", taken, err)
			}
			answering := &lostAnswer{JetStream: direct}
			if lost {
				answering.lose = nats.ErrTimeout
			}
			s.js = answering
			if _, answer, err := s.TakeOwner(ctx, 3, "own", first.Revision); lost != (err != nil) {
				t.Fatalf("the first rewrite: %+v, %v", answer, err)
			}
			owner, err := s.ReadOwner(ctx, 3)
			if err != nil {
				t.Fatal(err)
			}
			late := &heldWrite{JetStream: direct}
			s.js = late
			mark := native.FanoutBehind{
				LogID: "log", LogSeq: 7, List: []byte(`{"session":"held"}`), ListLogSeq: 2, ListLogID: "log",
				ListWriteID: strings.Repeat("0a", 16), ListCountFrom: 2, Change: 1, Reason: native.FanoutBehindCopiesInLine,
			}
			if answer, err := s.WriteBehind(ctx, 3, "held", mark, owner); answer.Outcome != Unknown {
				t.Fatalf("a mark that is still on its way: %+v, %v", answer, err)
			}
			s.js = direct
			again, answer, err := s.TakeOwner(ctx, 3, "own", owner.Revision)
			if err != nil || answer.Outcome != Stored || again.Revision <= owner.Revision {
				t.Fatalf("the second rewrite: %+v at %d after %d, %v; want a new number", answer, again.Revision, owner.Revision, err)
			}
			if _, err := direct.PublishMsg(ctx, late.held, jetstream.WithRetryAttempts(0)); err == nil {
				t.Fatal("the late mark landed after the second rewrite")
			}
		})
	}
}

func lastOfBucket(t *testing.T, js nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.StreamInfo("KV_envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	return info.State.LastSeq
}
