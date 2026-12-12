package senderbudget

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// Every write of a sender's record is the conditional write on the key's own subject of the
// bucket's stream, which keeps the record's per-message TTL: two reservations of one sender at a
// burst of two send one publish each on $KV.<bucket>.<sender>, and the second's stored message
// carries the Nats-TTL of two refill times, the condition on the key's last sequence, the first
// record's, and the bucket's stream, with no condition on another subject and no Nats-Msg-Id. A
// write of the record at the first record's sequence, which the second moved past, stores nothing
// and reports the lost condition. The record then expires at its TTL.
func TestASenderBudgetWriteKeepsItsTTLThroughTheConditionalWrite(t *testing.T) {
	t.Parallel()
	const sender = "ses_budget"
	subject := keyPrefix + sender
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	legacy, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := *topology.SenderBudgetFixedSettings().Stream
	stream.Storage, stream.Replicas = nats.MemoryStorage, 1
	if _, err := legacy.AddStream(&stream); err != nil {
		t.Fatalf("create %s: %v", stream.Name, err)
	}
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	conn := testnats.Connect(t, proxy.URL())
	t.Cleanup(conn.Close)
	client := &bus.Client{Conn: conn}
	budget, err := New(client, Limit{PerMinute: 120, Burst: 2}, nil)
	if err != nil {
		t.Fatalf("make the budget: %v", err)
	}
	const ttl = 2 * time.Second
	if budget.ttl != ttl {
		t.Fatalf("the budget's TTL is %s, want two refill times of one second, %s", budget.ttl, ttl)
	}
	ctx := testwait.Context(t)

	var written []bus.SubjectMessage
	for range 2 {
		if reservation, err := budget.Reserve(ctx, sender, id.New(), AgentSource); err != nil || !reservation.Counted {
			t.Fatalf("the reservation = %+v, %v; want it counted", reservation, err)
		}
		stored, err := client.LastBySubject(ctx, budgetStream, subject)
		if err != nil {
			t.Fatalf("read the record back: %v", err)
		}
		written = append(written, stored)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the budget's connection: %v", err)
	}
	if sent := slices.DeleteFunc(proxy.TakeSubjects(t), func(published string) bool { return published != subject }); len(sent) != 2 {
		t.Errorf("the two reservations published %d times on %s, want one write each", len(sent), subject)
	}
	first, second := written[0], written[1]
	for _, row := range []struct {
		header string
		want   []string
	}{
		{jetstream.MsgTTLHeader, []string{ttl.String()}},
		{jetstream.ExpectedLastSubjSeqHeader, []string{strconv.FormatUint(first.Sequence, 10)}},
		{jetstream.ExpectedStreamHeader, []string{budgetStream}},
	} {
		if got := second.Header[row.header]; !slices.Equal(got, row.want) {
			t.Errorf("the second write's stored message carries %s %q, want %q", row.header, got, row.want)
		}
	}
	if filter, ok := second.Header[jetstream.ExpectedLastSubjSeqSubjHeader]; ok && !slices.Equal(filter, []string{subject}) {
		t.Errorf("the second write is conditioned on the last sequence of %q, want the key's own subject alone", filter)
	}
	if ids, ok := second.Header[jetstream.MsgIDHeader]; ok {
		t.Errorf("the second write carries %s %q, want none", jetstream.MsgIDHeader, ids)
	}

	record, last, err := budget.read(ctx, sender, time.Now())
	if err != nil || last != second.Sequence {
		t.Fatalf("the budget's read of %s = last sequence %d, %v; want %d", sender, last, err, second.Sequence)
	}
	outcome, err := budget.write(ctx, sender, record, first.Sequence)
	if err != nil || outcome != writeRefused {
		t.Errorf("the write at the first record's sequence %d, which the second moved past = %v, %v; want the lost condition (writeRefused)", first.Sequence, outcome, err)
	}
	if newest, err := client.LastBySubject(ctx, budgetStream, subject); err != nil || newest.Sequence != second.Sequence {
		t.Errorf("%s's newest message after the stale write = %d (%v), want the second record at %d: the stale write stores nothing", subject, newest.Sequence, err, second.Sequence)
	}

	testwait.Until(t, "the record to expire at its TTL", func() (error, bool) {
		_, err := client.LastBySubject(ctx, budgetStream, subject)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
	if lived := time.Since(second.Time); lived < ttl {
		t.Errorf("the record left %s after the stream stored it, want no sooner than its TTL, %s", lived, ttl)
	}
}
