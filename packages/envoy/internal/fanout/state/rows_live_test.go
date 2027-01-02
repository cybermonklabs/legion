//go:build natslive

package state

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type resets struct {
	jetstream.JetStream
	reset func(ctx context.Context, stream, consumer string, sequence uint64) (*jetstream.ConsumerResetResponse, error)
}

func (j *resets) ResetConsumerToSequence(ctx context.Context, stream, consumer string, sequence uint64) (*jetstream.ConsumerResetResponse, error) {
	return j.reset(ctx, stream, consumer, sequence)
}

func rowsReader(t *testing.T, js nats.JetStreamContext, slice int, keys ...string) {
	t.Helper()
	var filters []string
	for _, key := range keys {
		filters = append(filters, fmt.Sprintf("$KV.envoy_fanout.%s.%d.>", key, slice))
	}
	if _, err := js.AddConsumer("KV_envoy_fanout", &nats.ConsumerConfig{
		Durable: topology.FanoutRowsReaderName(slice), FilterSubjects: filters, Replicas: 3,
		DeliverPolicy: nats.DeliverAllPolicy, AckPolicy: nats.AckNonePolicy,
	}, nats.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
}

func awaitPending(t *testing.T, js nats.JetStreamContext, slice, keys int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the reader of slice %d to have %d keys before it", slice, keys), func() (uint64, bool) {
		info, err := js.ConsumerInfo("KV_envoy_fanout", topology.FanoutRowsReaderName(slice))
		if err != nil {
			return 0, false
		}
		return info.NumPending, info.NumPending == uint64(keys)
	})
}

func readRows(ctx context.Context, s *State, slice int) (map[string]Entry, error) {
	read := make(map[string]Entry)
	for entry, err := range s.Rows(ctx, slice) {
		if err != nil {
			return read, err
		}
		read[fmt.Sprintf("%d %s", entry.Kind, entry.Session)] = entry
	}
	return read, nil
}

func TestRowsGivesEachRowAndMarkOfTheSlice(t *testing.T) {
	t.Parallel()
	s, kv, js := clusterState(t)
	ctx := testwait.Context(t)
	for slice := range 2 {
		rowsReader(t, js, slice, "newest", "behind")
	}
	body, err := copyRow().Encode()
	if err != nil {
		t.Fatal(err)
	}
	const sessions = 2*pullMessages + 1
	for i := range sessions {
		if _, err := js.PublishAsync(fmt.Sprintf("$KV.envoy_fanout.newest.0.session-%d", i), body); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatal("the rows were not stored")
	}
	owner := claim(t, s, 0, "owner", 0)
	standing, err := s.WriteBehind(ctx, 0, "session-1", behindAt(7), owner)
	if err != nil || standing.Outcome != Stored {
		t.Fatalf("standing mark: %+v, %v", standing, err)
	}
	if answer, err := s.WriteBehind(ctx, 0, "ended", behindAt(8), owner); err != nil || answer.Outcome != Stored {
		t.Fatalf("mark to end: %+v, %v", answer, err)
	}
	ended, err := s.EndBehind(ctx, 0, "ended", owner)
	if err != nil || ended.Outcome != Stored {
		t.Fatalf("end: %+v, %v", ended, err)
	}
	unreadable := make(map[string]uint64)
	for _, key := range []string{"newest.0.broken", "behind.0.broken"} {
		if unreadable[key], err = kv.Put(key, []byte("no form")); err != nil {
			t.Fatal(err)
		}
	}
	if answer, err := s.WriteRow(ctx, 2, "session-1", copyRow(), 0); err != nil || answer.Outcome != Stored {
		t.Fatalf("row of another slice: %+v, %v", answer, err)
	}
	marked, err := js.GetMsg("KV_envoy_fanout", standing.Seq)
	if err != nil {
		t.Fatal(err)
	}
	awaitPending(t, js, 0, sessions+4)
	for pass := range 2 {
		read, err := readRows(ctx, s, 0)
		if err != nil || len(read) != sessions+4 {
			t.Fatalf("pass %d gave %d keys, want %d: %v", pass, len(read), sessions+4, err)
		}
		for i := range sessions {
			row := read[fmt.Sprintf("0 session-%d", i)]
			if row.Err != nil || row.Ended || row.Revision != uint64(i+1) || row.Row.MessageID != rowMessageID || row.Row.Copy != 1 {
				t.Fatalf("pass %d, row %d: %+v, want number %d", pass, i, row, i+1)
			}
		}
		if mark := read["1 session-1"]; mark.Err != nil || mark.Ended || mark.Revision != standing.Seq || mark.Behind.LogSeq != 7 || !mark.Written.Equal(marked.Time) {
			t.Errorf("pass %d, standing mark: %+v, want the one of %s", pass, mark, marked.Time)
		}
		if mark := read["1 ended"]; mark.Err != nil || !mark.Ended || mark.Revision != ended.Seq {
			t.Errorf("pass %d, ended mark: %+v", pass, mark)
		}
		if row := read["0 broken"]; row.Err == nil || row.Revision != unreadable["newest.0.broken"] {
			t.Errorf("pass %d, row that does not decode: %+v", pass, row)
		}
		if mark := read["1 broken"]; mark.Err == nil || mark.Revision != unreadable["behind.0.broken"] {
			t.Errorf("pass %d, mark that does not decode: %+v", pass, mark)
		}
	}
	for range s.Rows(ctx, 0) {
		break
	}
	if read, err := readRows(ctx, s, 1); err != nil || len(read) != 0 {
		t.Errorf("empty slice gave %v, %v", read, err)
	}
}

func TestRowsGivesTheNewFormOfARowWrittenDuringThePass(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	rowsReader(t, js, 0, "newest", "behind")
	first, err := s.WriteRow(ctx, 0, "session", copyRow(), 0)
	if err != nil || first.Outcome != Stored {
		t.Fatalf("first form: %+v, %v", first, err)
	}
	awaitPending(t, js, 0, 1)
	var second Answer
	var read []uint64
	for entry, err := range s.Rows(ctx, 0) {
		if err != nil {
			t.Fatal(err)
		}
		if read = append(read, entry.Revision); len(read) > 1 {
			continue
		}
		if second, err = s.WriteRow(ctx, 0, "session", copyRow(), first.Seq); err != nil || second.Outcome != Stored {
			t.Fatalf("second form: %+v, %v", second, err)
		}
	}
	if want := []uint64{first.Seq, second.Seq}; !slices.Equal(read, want) {
		t.Errorf("the pass gave the row at numbers %d, want %d: the count that came with the first form knew nothing of the second", read, want)
	}
}

// A build that pulled with nats.go's legacy client stopped in the middle of its pass. The next pass
// reads on the same reader and gives each row once, those of the broken pass and those stored since.
func TestRowsGoesOnWithTheReaderThatALegacyClientPulledFrom(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	rowsReader(t, js, 0, "newest", "behind")
	var want []uint64
	store := func(sessions ...string) {
		t.Helper()
		for _, session := range sessions {
			answer, err := s.WriteRow(ctx, 0, session, copyRow(), 0)
			if err != nil || answer.Outcome != Stored {
				t.Fatalf("row %s: %+v, %v", session, answer, err)
			}
			want = append(want, answer.Seq)
		}
	}
	store("first", "second", "third")
	awaitPending(t, js, 0, 3)
	reader := topology.FanoutRowsReaderName(0)
	made, err := js.ConsumerInfo("KV_envoy_fanout", reader)
	if err != nil {
		t.Fatal(err)
	}
	pulls, err := js.PullSubscribe("", reader, nats.Bind("KV_envoy_fanout", reader), nats.SkipConsumerLookup())
	if err != nil {
		t.Fatal(err)
	}
	if taken, err := pulls.Fetch(2, nats.Context(ctx)); err != nil || len(taken) != 2 {
		t.Fatalf("the legacy client took %d rows, want 2: %v", len(taken), err)
	}
	if err := pulls.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	store("fourth")
	awaitPending(t, js, 0, 2)
	var read []uint64
	for entry, err := range s.Rows(ctx, 0) {
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, entry.Revision)
	}
	if !slices.Equal(read, want) {
		t.Errorf("the pass gave the rows at numbers %d, want each of %d once", read, want)
	}
	if now, err := js.ConsumerInfo("KV_envoy_fanout", reader); err != nil || !now.Created.Equal(made.Created) {
		t.Errorf("the pass left the reader %+v (%v), want the one made at %s", now, err, made.Created)
	}
}

func TestRowsReportsAPassCutShort(t *testing.T) {
	t.Parallel()
	s, _, js := clusterState(t)
	ctx := testwait.Context(t)
	rowsReader(t, js, 0, "newest", "behind")
	rowsReader(t, js, 1, "newest")
	var second uint64
	for i, session := range []string{"first", "second", "third"} {
		answer, err := s.WriteRow(ctx, 0, session, copyRow(), 0)
		if err != nil || answer.Outcome != Stored {
			t.Fatalf("row %s: %+v, %v", session, answer, err)
		}
		if i == 1 {
			second = answer.Seq
		}
	}
	awaitPending(t, js, 0, 3)
	real := s.js
	reader := topology.FanoutRowsReaderName(0)
	taken := func(batch int, wait time.Duration) func(context.Context, string, string, uint64) (*jetstream.ConsumerResetResponse, error) {
		return func(ctx context.Context, stream, consumer string, sequence uint64) (*jetstream.ConsumerResetResponse, error) {
			answer, err := real.ResetConsumerToSequence(ctx, stream, consumer, sequence)
			if err != nil {
				return nil, err
			}
			pulls, err := js.PullSubscribe("", consumer, nats.Bind(stream, consumer))
			if err != nil {
				return nil, err
			}
			defer func() { _ = pulls.Unsubscribe() }()
			messages, err := pulls.Fetch(batch, nats.Context(ctx))
			if err == nil && len(messages) != batch {
				err = fmt.Errorf("another reader took %d messages, want %d", len(messages), batch)
			}
			s.readWait = wait
			return answer, err
		}
	}
	for _, cut := range []struct {
		name, says string
		reset      func(context.Context, string, string, uint64) (*jetstream.ConsumerResetResponse, error)
	}{
		{"another reader takes the first row", "delivery 2, number 2, came after delivery 0", taken(1, defaultReadWait)},
		{"another reader takes every row", "a pull brought nothing", taken(3, 50*time.Millisecond)},
		{"the reader starts above the first row", "the first newest.0.first", func(ctx context.Context, stream, consumer string, _ uint64) (*jetstream.ConsumerResetResponse, error) {
			return real.ResetConsumerToSequence(ctx, stream, consumer, second)
		}},
	} {
		s.js, s.readWait = &resets{JetStream: real, reset: cut.reset}, defaultReadWait
		if read, err := readRows(ctx, s, 0); !errors.Is(err, ErrReadCutShort) || !strings.Contains(err.Error(), cut.says) || !strings.Contains(err.Error(), reader) {
			t.Errorf("%s: gave %d keys and %v, want ErrReadCutShort that names %s and says %q", cut.name, len(read), err, reader, cut.says)
		}
	}
	s.js, s.readWait = real, defaultReadWait
	if read, err := readRows(ctx, s, 0); err != nil || len(read) != 3 {
		t.Errorf("the pass after those cut short gave %d keys, want 3: %v", len(read), err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := readRows(ended, s, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("a pass whose caller gave up: %v", err)
	}
	if _, err := readRows(ctx, s, 1); err == nil || errors.Is(err, ErrReadCutShort) || !strings.Contains(err.Error(), "behind.1.") {
		t.Errorf("a reader that leaves out the marks: %v, want an error that names them", err)
	}
	if _, err := readRows(ctx, s, native.FanoutSlices); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a slice above the last: %v, want its number refused before a request", err)
	}
	s.readWait = 50 * time.Millisecond
	if _, err := readRows(ctx, s, 2); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || !strings.Contains(err.Error(), topology.FanoutRowsReaderName(2)) {
		t.Errorf("a slice without its reader: %v, want an error that names it before the caller gives up", err)
	}
}
