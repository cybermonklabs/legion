package senderbudget

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) {
	os.Exit(testnats.Main(m))
}

type budgetRig struct {
	conn      *nats.Conn
	js        jetstream.JetStream
	transport *bus.SenderBudgetTransport
	api       bus.JetStreamAPI
	now       time.Time
}

func newBudgetRig(t *testing.T) *budgetRig {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t), nats.NoReconnect(), nats.ReconnectBufSize(-1))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range topology.Declared() {
		if row.Name() != "KV_envoy_sender_budget" {
			continue
		}
		raw, err := json.Marshal(row.CreateConfig())
		if err != nil {
			t.Fatal(err)
		}
		var cfg jetstream.StreamConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		cfg.Replicas = 1
		if _, err := js.CreateStream(t.Context(), cfg); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := js.DeleteStream(context.Background(), "KV_envoy_sender_budget"); err != nil {
				t.Errorf("delete the test budget stream: %v", err)
			}
		})
		found = true
	}
	if !found {
		t.Fatal("sender budget topology row is missing")
	}
	transport, err := bus.NewSenderBudgetTransport(t.Context(), conn)
	if err != nil {
		t.Fatal(err)
	}
	return &budgetRig{
		conn:      conn,
		js:        js,
		transport: transport,
		api:       bus.JetStreamAPI{Requests: transport},
		now:       time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC),
	}
}

func (r *budgetRig) budget(t *testing.T, limit Limit) *Budget {
	t.Helper()
	budget, err := NewOn(t.Context(), r.conn, limit, func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	return budget
}

func (r *budgetRig) record(t *testing.T, sender string) (bus.SubjectMessage, listenerwire.CatchupBudgetRecord) {
	t.Helper()
	msg, err := r.transport.LastBySubject(t.Context(), "KV_envoy_sender_budget", "$KV.envoy_sender_budget."+sender)
	if err != nil {
		t.Fatal(err)
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	return msg, record
}

func counted(t *testing.T, budget *Budget, sender string) {
	t.Helper()
	charge, err := budget.Charge(t.Context(), sender, AgentSource)
	if err != nil || charge != (Charge{Counted: true}) {
		t.Fatalf("charge = %+v, %v; want counted", charge, err)
	}
}

func limited(t *testing.T, budget *Budget, sender string, retry time.Duration) {
	t.Helper()
	charge, err := budget.Charge(t.Context(), sender, AgentSource)
	if err != nil || charge != (Charge{Limited: true, RetryAfter: retry}) {
		t.Fatalf("charge = %+v, %v; want limited for %v", charge, err, retry)
	}
}

func TestChargesShareOneBudgetAcrossInstancesAndRestart(t *testing.T) {
	r := newBudgetRig(t)
	first := r.budget(t, Limit{PerMinute: 60, Burst: 3})
	second := r.budget(t, Limit{PerMinute: 60, Burst: 3})
	counted(t, first, "ses_budget_a")
	counted(t, second, "ses_budget_a")
	counted(t, first, "ses_budget_a")
	restarted := r.budget(t, Limit{PerMinute: 60, Burst: 3})
	limited(t, restarted, "ses_budget_a", time.Second)
	before, _ := r.record(t, "ses_budget_a")
	limited(t, second, "ses_budget_a", time.Second)
	after, _ := r.record(t, "ses_budget_a")
	if after.Sequence != before.Sequence || string(after.Data) != string(before.Data) {
		t.Fatal("an empty budget charge changed its record")
	}
	r.now = r.now.Add(time.Second)
	counted(t, restarted, "ses_budget_a")
	limited(t, first, "ses_budget_a", time.Second)
}

func TestUncountedSourcesAndZeroRateUseNoStorage(t *testing.T) {
	for _, row := range []struct {
		limit          Limit
		sender, source string
	}{
		{Limit{}, "ses_budget_a", "agent"},
		{Limit{PerMinute: 1, Burst: 1}, "", "agent"},
		{Limit{PerMinute: 1, Burst: 1}, "ses_budget_a", "dispatch"},
		{Limit{PerMinute: 1, Burst: 1}, "ses_budget_a", "legion-daemon"},
	} {
		budget, err := New(nil, bus.JetStreamAPI{}, row.limit, nil)
		if err != nil {
			t.Fatal(err)
		}
		charge, err := budget.Charge(t.Context(), row.sender, row.source)
		if err != nil || charge != (Charge{}) {
			t.Fatalf("uncounted charge = %+v, %v", charge, err)
		}
	}
}

func TestEveryChargeWritesRefillTTLWithoutMessageID(t *testing.T) {
	r := newBudgetRig(t)
	for _, row := range []struct {
		sender string
		limit  Limit
		ttl    string
	}{
		{"ses_budget_a", Limit{PerMinute: 7, Burst: 2}, "18s"},
		{"ses_budget_b", Limit{PerMinute: 120, Burst: 1}, "1s"},
	} {
		budget := r.budget(t, row.limit)
		for range row.limit.Burst {
			counted(t, budget, row.sender)
			msg, _ := r.record(t, row.sender)
			if got := nats.Header(msg.Header).Get(jetstream.MsgTTLHeader); got != row.ttl {
				t.Fatalf("TTL = %q, want %s", got, row.ttl)
			}
			if got := nats.Header(msg.Header).Get(jetstream.MsgIDHeader); got != "" {
				t.Fatalf("budget write carries a deduplication id %q", got)
			}
		}
	}
}

func TestAClockBehindKeepsTimeAndPartialIntervals(t *testing.T) {
	r := newBudgetRig(t)
	first := r.budget(t, Limit{PerMinute: 1, Burst: 3})
	behind, err := NewOn(t.Context(), r.conn, Limit{PerMinute: 1, Burst: 3}, func() time.Time { return r.now.Add(-5 * time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	at := uint64(r.now.UnixMicro())
	counted(t, first, "ses_budget_a")
	counted(t, behind, "ses_budget_a")
	r.now = r.now.Add(30 * time.Second)
	counted(t, first, "ses_budget_a")
	_, record := r.record(t, "ses_budget_a")
	if record != (listenerwire.CatchupBudgetRecord{RefilledMicros: at}) {
		t.Fatalf("record = %+v", record)
	}
	limited(t, first, "ses_budget_a", 30*time.Second)
	r.now = r.now.Add(30 * time.Second)
	counted(t, first, "ses_budget_a")
	limited(t, first, "ses_budget_a", time.Minute)
}

func TestConcurrentChargesCannotSpendOneTokenTwice(t *testing.T) {
	r := newBudgetRig(t)
	budgets := []*Budget{r.budget(t, Limit{PerMinute: 1, Burst: 1}), r.budget(t, Limit{PerMinute: 1, Burst: 1})}
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	for _, budget := range budgets {
		var once sync.Once
		budget.beforeWrite = func(context.Context, string, uint64) {
			once.Do(func() {
				arrived <- struct{}{}
				<-release
			})
		}
	}
	type answer struct {
		charge Charge
		err    error
	}
	answers := make(chan answer, 2)
	for _, budget := range budgets {
		go func() {
			charge, err := budget.Charge(t.Context(), "ses_budget_a", AgentSource)
			answers <- answer{charge, err}
		}()
	}
	for range 2 {
		select {
		case <-arrived:
		case <-t.Context().Done():
			t.Fatal("charges did not reach their writes")
		}
	}
	close(release)
	count, refused := 0, 0
	for range 2 {
		select {
		case got := <-answers:
			if got.err != nil {
				t.Fatal(got.err)
			}
			if got.charge.Counted {
				count++
			}
			if got.charge.Limited {
				refused++
			}
		case <-t.Context().Done():
			t.Fatal("charges did not end")
		}
	}
	if count != 1 || refused != 1 {
		t.Fatalf("counted %d, limited %d; want 1 each", count, refused)
	}
}

type lostWrite struct {
	Transport
	once   sync.Once
	cancel context.CancelFunc
}

func (w *lostWrite) PublishIfLastSubjectSequence(ctx context.Context, stream string, msg bus.SubjectWrite, filter string, last uint64) (uint64, error) {
	seq, err := w.Transport.PublishIfLastSubjectSequence(ctx, stream, msg, filter, last)
	if err == nil {
		w.once.Do(func() {
			if w.cancel != nil {
				w.cancel()
			}
			err = context.DeadlineExceeded
		})
	}
	return seq, err
}

func TestALostAcknowledgementChargesAgainWithoutDeduplication(t *testing.T) {
	r := newBudgetRig(t)
	budget, err := New(&lostWrite{Transport: r.transport}, r.api, Limit{PerMinute: 1, Burst: 3}, func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	counted(t, budget, "ses_budget_a")
	_, record := r.record(t, "ses_budget_a")
	if record.Balance != 1 {
		t.Fatalf("balance = %d, want 1 after two debits", record.Balance)
	}
	counted(t, budget, "ses_budget_a")
	limited(t, budget, "ses_budget_a", time.Minute)
}

func TestUnknownDebitReturnsErrorAndKeepsItsStoredCharge(t *testing.T) {
	r := newBudgetRig(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	budget, err := New(&lostWrite{Transport: r.transport, cancel: cancel}, r.api, Limit{PerMinute: 1, Burst: 2}, func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	charge, err := budget.Charge(ctx, "ses_budget_a", AgentSource)
	if !errors.Is(err, context.Canceled) || charge != (Charge{}) {
		t.Fatalf("unknown debit = %+v, %v; want error without permission to act", charge, err)
	}
	_, record := r.record(t, "ses_budget_a")
	if record.Balance != 1 {
		t.Fatalf("balance = %d, want stored debit retained", record.Balance)
	}
}

func TestMalformedBudgetNeverRefillsTheSender(t *testing.T) {
	r := newBudgetRig(t)
	if _, err := r.js.Publish(t.Context(), "$KV.envoy_sender_budget.ses_budget_a", []byte(`{"v":2,"b":1,"t":1}`)); err != nil {
		t.Fatal(err)
	}
	budget := r.budget(t, Limit{PerMinute: 1, Burst: 1})
	charge, err := budget.Charge(t.Context(), "ses_budget_a", AgentSource)
	if err == nil || charge != (Charge{}) {
		t.Fatalf("malformed record charge = %+v, %v", charge, err)
	}
}

func TestNewRefusesInvalidLimitsWithoutClamping(t *testing.T) {
	for _, limit := range []Limit{
		{PerMinute: -1},
		{PerMinute: 60001, Burst: 1},
		{Burst: 1},
		{PerMinute: 1},
		{PerMinute: 4, Burst: 66666667},
		{PerMinute: 1, Burst: math.MaxInt},
	} {
		if _, err := New(nil, bus.JetStreamAPI{}, limit, nil); err == nil {
			t.Errorf("accepted limit %+v", limit)
		}
	}
	for _, limit := range []Limit{
		{},
		{PerMinute: 4, Burst: 66666666},
		{PerMinute: 4, Burst: 2001},
		{PerMinute: 60000, Burst: 60000},
	} {
		if _, err := New(nil, bus.JetStreamAPI{}, limit, nil); err != nil {
			t.Errorf("refused limit %+v: %v", limit, err)
		}
	}
	if err := CheckBurst(4, 66666667); err == nil || !strings.Contains(err.Error(), bus.SenderMessagesPerMinuteEnvVar) || !strings.Contains(err.Error(), bus.SenderMessageBurstEnvVar) {
		t.Fatalf("burst refusal does not name both settings: %v", err)
	}
}

func TestCancelledAttemptCannotChargeAgain(t *testing.T) {
	r := newBudgetRig(t)
	attempt, cancel := context.WithCancel(t.Context())
	budget, err := NewOn(attempt, r.conn, Limit{PerMinute: 1, Burst: 2}, func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	counted(t, budget, "ses_budget_a")
	cancel()
	charge, err := budget.Charge(t.Context(), "ses_budget_a", AgentSource)
	if !errors.Is(err, context.Canceled) || charge != (Charge{}) {
		t.Fatalf("old attempt charge = %+v, %v", charge, err)
	}
	_, record := r.record(t, "ses_budget_a")
	if record.Balance != 1 {
		t.Fatalf("old attempt changed balance to %d", record.Balance)
	}
}

func TestNewOnRefusesReconnectOrMissingAttempt(t *testing.T) {
	r := newBudgetRig(t)
	if _, err := NewOn(nil, r.conn, Limit{}, nil); err == nil {
		t.Fatal("accepted missing attempt")
	}
	if _, err := NewOn(t.Context(), nil, Limit{}, nil); err == nil {
		t.Fatal("accepted missing connection")
	}
	reconnecting := testnats.Connect(t, testnats.URL(t), func(options *nats.Options) error {
		options.AllowReconnect = true
		return nil
	}, nats.ReconnectBufSize(-1))
	if _, err := NewOn(t.Context(), reconnecting, Limit{}, nil); err == nil {
		t.Fatal("accepted reconnecting connection")
	}
	buffered := testnats.Connect(t, testnats.URL(t), nats.NoReconnect(), nats.ReconnectBufSize(0))
	if _, err := NewOn(t.Context(), buffered, Limit{}, nil); err == nil {
		t.Fatal("accepted reconnect buffer")
	}
}
