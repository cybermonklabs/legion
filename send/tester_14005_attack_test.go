package bus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Tester's attack on #14005: two callers read the notification stream with a wildcard filter
// (role_keep.go's heldKeptRoleCopy reads bus.KeptTopicPrefix+">", role_expiry_notices.go reads ">"),
// so the end read past a miss runs a filtered stream info and a last_by_subj over a wildcard. Rows: a
// read past the filter's newest message answers the end; a read that finds a message, the newest
// message and its sequence answer it; a read the leader cannot serve answers bus.ErrUnreadableSubject,
// never the end; a read the leader cannot serve once answers the message the second read finds.
func TestTesterAttack14005AWildcardFilterReadsItsEnd(t *testing.T) {
	t.Parallel()
	s := newUnreadableStream(t)
	prefix := bus.KeptTopicPrefix + "tester" + id.New() + "."
	filter := prefix + ">"
	a := s.store(t, prefix+"a", 2)
	b := s.store(t, prefix+"b", 1)
	newest := b[0]
	ctx := testwait.Context(t)

	if stored, err := s.client.NextStoredMessage(ctx, filter, newest+1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("NextStoredMessage(%s) past the filter's newest message %d answered %d, %v; want nats.ErrMsgNotFound, the end", filter, newest, stored.Sequence, err)
	}
	if stored, err := s.client.NextStoredMessage(ctx, filter, a[0]+1); err != nil || stored.Sequence != a[1] {
		t.Errorf("NextStoredMessage(%s, %d) answered %d, %v; want %d", filter, a[0]+1, stored.Sequence, err, a[1])
	}
	if stored, err := s.client.LastStoredMessage(ctx, filter); err != nil || stored.Sequence != newest {
		t.Errorf("LastStoredMessage(%s) answered %d, %v; want %d", filter, stored.Sequence, err, newest)
	}
	if seq, err := s.client.LastStoredSequence(ctx, filter); err != nil || seq != newest {
		t.Errorf("LastStoredSequence(%s) answered %d, %v; want %d", filter, seq, err, newest)
	}
	empty := bus.KeptTopicPrefix + "tester" + id.New() + ".>"
	if stored, err := s.client.NextStoredMessage(ctx, empty, 1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Errorf("NextStoredMessage(%s) of a filter no message matches answered %d, %v; want nats.ErrMsgNotFound", empty, stored.Sequence, err)
	}
	if seq, err := s.client.LastStoredSequence(ctx, empty); err != nil || seq != 0 {
		t.Errorf("LastStoredSequence(%s) of a filter no message matches answered %d, %v; want 0", empty, seq, err)
	}

	s.reads.Fail(bustest.NextRead, filter, 1)
	if stored, err := s.client.NextStoredMessage(ctx, filter, a[1]); err != nil || stored.Sequence != a[1] {
		t.Errorf("NextStoredMessage(%s, %d) the leader could not serve once answered %d, %v; want %d from the second read", filter, a[1], stored.Sequence, err, a[1])
	}
	s.reads.Fail(bustest.NextRead, filter, -1)
	stored, err := s.client.NextStoredMessage(ctx, filter, a[1])
	t.Logf("OBSERVE unreadable_next: NextStoredMessage(%s, %d) answered %d, %v", filter, a[1], stored.Sequence, err)
	requireUnreadable(t, "NextStoredMessage over a wildcard the leader cannot serve", stored.Sequence, err, filter)
	s.reads.Heal()
	s.reads.Fail(bustest.LastRead, filter, -1)
	stored, err = s.client.LastStoredMessage(ctx, filter)
	t.Logf("OBSERVE unreadable_last: LastStoredMessage(%s) answered %d, %v", filter, stored.Sequence, err)
	requireUnreadable(t, "LastStoredMessage over a wildcard the leader cannot serve", stored.Sequence, err, filter)
	seq, err := s.client.LastStoredSequence(ctx, filter)
	t.Logf("OBSERVE unreadable_last_sequence: LastStoredSequence(%s) answered %d, %v", filter, seq, err)
	requireUnreadable(t, "LastStoredSequence over a wildcard the leader cannot serve", seq, err, filter)
	s.reads.Heal()
}

// Tester's attack on #14005: a leader that answers late, or never, is not the end. Rows: the first
// stored-message get held for 1.5 s and then sent on (the read must answer the message); every get
// unanswered, and every filtered stream info unanswered at a read past the subject's end, within a
// 4 s deadline (the read must answer an error, never nats.ErrMsgNotFound, and end near the
// deadline).
func TestTesterAttack14005ALateOrSilentLeaderIsNotTheEnd(t *testing.T) {
	t.Parallel()
	get, info := "$JS.API.STREAM.MSG.GET."+bus.Stream, "$JS.API.STREAM.INFO."+bus.Stream
	connect := func(t *testing.T, api string) (*testnats.UnansweredRelay, *bus.Client, string, uint64) {
		t.Helper()
		relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), api)
		client, err := bus.ConnectOwningStream([]string{relay.URL()}, bus.WithKeepInterval(time.Hour))
		if err != nil {
			t.Fatalf("connect through the relay: %v", err)
		}
		t.Cleanup(client.Close)
		subject := unreadableSubject()
		ack, err := client.JS().Publish(subject, []byte(`{"n":1}`), natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("store on %s: %v", subject, err)
		}
		return relay, client, subject, ack.Sequence
	}
	t.Run("first_get_held_then_sent_on", func(t *testing.T) {
		t.Parallel()
		relay, client, subject, seq := connect(t, get)
		release := make(chan struct{})
		relay.HoldNext(release)
		timer := time.AfterFunc(1500*time.Millisecond, func() { close(release) })
		defer timer.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		started := time.Now()
		stored, err := client.NextStoredMessage(ctx, subject, seq)
		t.Logf("OBSERVE first_get_held_then_sent_on: answered %d, %v after %s; %d gets sent", stored.Sequence, err, time.Since(started).Round(time.Millisecond), relay.Sent())
		if err != nil || stored.Sequence != seq {
			t.Errorf("a read whose first get the leader answered late answered %d, %v; want %d", stored.Sequence, err, seq)
		}
	})
	for _, row := range []struct {
		name, api string
		past      bool
		read      func(ctx context.Context, client *bus.Client, subject string, seq uint64) error
	}{
		{"every_get_unanswered_next", get, false, func(ctx context.Context, client *bus.Client, subject string, seq uint64) error {
			_, err := client.NextStoredMessage(ctx, subject, seq)
			return err
		}},
		{"every_get_unanswered_last", get, false, func(ctx context.Context, client *bus.Client, subject string, _ uint64) error {
			_, err := client.LastStoredMessage(ctx, subject)
			return err
		}},
		{"every_info_unanswered_past_the_end", info, true, func(ctx context.Context, client *bus.Client, subject string, seq uint64) error {
			_, err := client.NextStoredMessage(ctx, subject, seq)
			return err
		}},
		{"every_info_unanswered_last_sequence", info, false, func(ctx context.Context, client *bus.Client, subject string, _ uint64) error {
			_, err := client.LastStoredSequence(ctx, subject)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			relay, client, subject, seq := connect(t, row.api)
			if row.past {
				seq++
			}
			relay.Arm(1000)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			started := time.Now()
			err := row.read(ctx, client, subject, seq)
			took := time.Since(started)
			t.Logf("OBSERVE %s: answered %v after %s; %d requests sent", row.name, err, took.Round(time.Millisecond), relay.Sent())
			if err == nil || errors.Is(err, natsgo.ErrMsgNotFound) {
				t.Errorf("a read the leader never answered answered %v; want an error that is not nats.ErrMsgNotFound", err)
			}
			if took > 6*time.Second {
				t.Errorf("a read the leader never answered took %s past its 4 s deadline", took.Round(time.Millisecond))
			}
		})
	}
}
