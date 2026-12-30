//go:build natslive

package state

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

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

func TestARequestWithoutAnAnswerEndsAtTheClientsLimit(t *testing.T) {
	const limit, within = 300 * time.Millisecond, 10 * time.Second
	const get = "$JS.API.STREAM.MSG.GET.KV_envoy_fanout"
	for _, c := range []struct {
		name, subject string
		ask           func(context.Context, *State) error
	}{
		{"a write", "$KV.envoy_fanout.newest.0.session", func(ctx context.Context, s *State) error {
			answer, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
			if answer.Outcome != Unknown {
				t.Errorf("a write that no server answers is %+v, want it unknown", answer)
			}
			return err
		}},
		{"a row's read", get, func(ctx context.Context, s *State) error { _, _, err := s.ReadRow(ctx, 0, "session"); return err }},
		{"a place's read", get, func(ctx context.Context, s *State) error { _, _, err := s.ReadPlace(ctx, 0); return err }},
		{"an owner's read", get, func(ctx context.Context, s *State) error { _, err := s.ReadOwner(ctx, 0); return err }},
		{"the read that settles a write", get, func(ctx context.Context, s *State) error {
			s.pending["newest.0.session"] = pending{}
			_, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
			return err
		}},
	} {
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
			if answer, err := s.WriteRow(ctx, 0, "session", copyRow(), 0); err != nil || answer.Outcome != Stored {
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
			s.js = &lostAnswer{JetStream: s.js}
			if answer, err := c.write(ctx, s, owner, 0); err == nil || answer.Outcome != Unknown {
				t.Fatalf("a write whose answer is lost: %+v, %v", answer, err)
			}
			stored := lastOfBucket(t, js)
			if name == "end" {
				// A delete marker holds no value by which the slice knows it as its own, so a second one follows it.
				stored++
			}
			answer, err := c.write(ctx, s, owner, 0)
			if err != nil || answer.Outcome != Stored || answer.Seq != stored || lastOfBucket(t, js) != stored {
				t.Fatalf("the same write again: %+v, %v, and the bucket's last number is %d; want %d", answer, err, lastOfBucket(t, js), stored)
			}
			if answer, err := c.next(ctx, s, owner, stored); err != nil || answer.Outcome != Stored || answer.Seq != stored+1 {
				t.Fatalf("another write of the key after it: %+v, %v; want number %d", answer, err, stored+1)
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
