package senderbudget_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	stream = "KV_" + topology.SenderBudgetBucket
	sender = "ses_budget_a"
	key    = "$KV." + topology.SenderBudgetBucket + "." + sender
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

type testClock struct{ at atomic.Int64 }

func newClock() *testClock {
	c := &testClock{}
	c.at.Store(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *testClock) now() time.Time { return time.Unix(0, c.at.Load()).UTC() }

func (c *testClock) advance(d time.Duration) { c.at.Add(int64(d)) }

func newStore(t *testing.T) string {
	t.Helper()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	config := *topology.SenderBudgetFixedSettings().Stream
	config.Replicas = 1
	testnats.CreateStreamOn(t, conn, config)
	return uri
}

func connect(t *testing.T, uri string) *bus.Client {
	t.Helper()
	return bustest.Client(t, uri, bustest.AnsweredOnTheWallClock(t)...)
}

func newBudget(t *testing.T, client *bus.Client, limit senderbudget.Limit, now func() time.Time) *senderbudget.Budget {
	t.Helper()
	budget, err := senderbudget.New(client, bus.JetStreamAPI{Requests: client.APIRequester()}, limit, now)
	if err != nil {
		t.Fatalf("make the budget of %+v: %v", limit, err)
	}
	return budget
}

func charge(t *testing.T, budget *senderbudget.Budget) senderbudget.Charge {
	t.Helper()
	answer, err := budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource)
	if err != nil {
		t.Fatalf("charge %s: %v", sender, err)
	}
	return answer
}

func counted(t *testing.T, budget *senderbudget.Budget) {
	t.Helper()
	if answer := charge(t, budget); answer != (senderbudget.Charge{Counted: true}) {
		t.Fatalf("the charge answered %+v, want it counted", answer)
	}
}

func limited(t *testing.T, budget *senderbudget.Budget, retry time.Duration) {
	t.Helper()
	if answer := charge(t, budget); answer != (senderbudget.Charge{Limited: true, RetryAfter: retry}) {
		t.Fatalf("the charge answered %+v, want it limited with a retry after %s", answer, retry)
	}
}

func stored(t *testing.T, client *bus.Client) bus.SubjectMessage {
	t.Helper()
	message, err := client.LastBySubject(testwait.Context(t), stream, key)
	if err != nil {
		t.Fatalf("read the record of %s: %v", sender, err)
	}
	return message
}

func record(balance uint64, refilled time.Time) string {
	return fmt.Sprintf(`{"v":1,"b":%d,"t":%d}`, balance, refilled.UnixMicro())
}

func requireRecord(t *testing.T, client *bus.Client, what, want string) bus.SubjectMessage {
	t.Helper()
	message := stored(t, client)
	if string(message.Data) != want {
		t.Fatalf("%s left the record %s, want %s", what, message.Data, want)
	}
	return message
}

func condition(message bus.SubjectMessage) string {
	return strings.Join(message.Header[nats.ExpectedLastSubjSeqHdr], ",")
}

func awaitExpiry(t *testing.T, client *bus.Client) {
	t.Helper()
	testwait.Until(t, "the stream to drop the record at its TTL", func() (error, bool) {
		_, err := client.LastBySubject(testwait.Context(t), stream, key)
		return err, errors.Is(err, bus.ErrNoMessage)
	})
}

// awaitAge waits until the stored record is age old, so nearer to its expiry, and answers its sequence.
func awaitAge(t *testing.T, client *bus.Client, age time.Duration) uint64 {
	t.Helper()
	message := stored(t, client)
	testwait.Until(t, "the record to be "+age.String()+" old", func() (time.Duration, bool) {
		old := time.Since(message.Time)
		return old, old >= age
	})
	return message.Sequence
}

func TestTwoBudgetsThatReadOneRecordAtOnceTakeItsLastMessageOnce(t *testing.T) {
	t.Parallel()
	uri, clock := newStore(t), newClock()
	client := connect(t, uri)
	var reads atomic.Int64
	bothRead := make(chan struct{})
	charges, errs := make([]senderbudget.Charge, 2), make([]error, 2)
	var charged sync.WaitGroup
	for i := range charges {
		budget := newBudget(t, connect(t, uri), senderbudget.Limit{PerMinute: 1, Burst: 1}, clock.now)
		senderbudget.SetBeforeWrite(budget, func(ctx context.Context, _ uint64) {
			if reads.Add(1) == 2 {
				close(bothRead)
			}
			select {
			case <-bothRead:
			case <-ctx.Done():
			}
		})
		charged.Go(func() {
			charges[i], errs[i] = budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource)
		})
	}
	charged.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatalf("the two charges: %v", err)
	}
	if charges[0].Counted && charges[1].Counted {
		t.Errorf("two budgets that both read one message left answered %+v, want at most one counted", charges)
	}
	requireRecord(t, client, "the two charges", record(0, clock.now()))
}

func TestTwoBudgetsOnAReplicatedStoreNeverAdmitMoreThanTheBurstAndTheRefill(t *testing.T) {
	t.Parallel()
	const burst, refilled, chargers = 12, 3, 4
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, *topology.SenderBudgetFixedSettings().Stream)
	clock := newClock()
	started := clock.now()
	clients := []*bus.Client{connect(t, cluster.Servers[0].URL()), connect(t, cluster.Servers[1].URL())}
	spend := func() int64 {
		t.Helper()
		var admitted atomic.Int64
		var spending sync.WaitGroup
		for _, client := range clients {
			budget := newBudget(t, client, senderbudget.Limit{PerMinute: 1, Burst: burst}, clock.now)
			for range chargers {
				spending.Go(func() {
					for {
						answer, err := budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource)
						if err != nil {
							t.Errorf("charge %s: %v", sender, err)
							return
						}
						if !answer.Counted {
							return
						}
						admitted.Add(1)
					}
				})
			}
		}
		spending.Wait()
		return admitted.Load()
	}
	first := spend()
	if first > burst {
		t.Errorf("the budgets admitted %d charges at one moment, want at most the burst of %d", first, burst)
	}
	requireRecord(t, clients[0], "the spent burst", record(0, started))
	clock.advance(refilled * time.Minute)
	if second := spend(); second > refilled {
		t.Errorf("the budgets admitted %d charges after %d minutes, want at most the %d messages refilled", second, refilled, refilled)
	}
	requireRecord(t, clients[0], "the spent refill", record(0, clock.now()))
}

func TestAChargeWhoseWriteIsNotAcknowledgedIsAdmittedAtMostOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		burst int
		want  senderbudget.Charge
		at    uint64
		left  uint64
	}{
		{"counted on the message left after the landed write took one", 3, senderbudget.Charge{Counted: true}, 2, 1},
		{"limited where the landed write took the last message", 1, senderbudget.Charge{Limited: true, RetryAfter: time.Minute}, 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri, clock := newStore(t), newClock()
			proxy := testnats.StartProxy(t, uri)
			withheld := proxy.WithholdPublishAck(stream, 1)
			t.Cleanup(withheld.Release)
			budget := newBudget(t, connect(t, proxy.URL()), senderbudget.Limit{PerMinute: 1, Burst: row.burst}, clock.now)
			if answer := charge(t, budget); answer != row.want {
				t.Errorf("the charge whose first write landed unacknowledged answered %+v, want %+v", answer, row.want)
			}
			if message := requireRecord(t, connect(t, uri), "the charge", record(row.left, clock.now())); message.Sequence != row.at {
				t.Errorf("the record is at %d, want %d", message.Sequence, row.at)
			}
		})
	}

	t.Run("counted by the write that landed in place of one that did not", func(t *testing.T) {
		t.Parallel()
		uri, clock := newStore(t), newClock()
		started := clock.now()
		proxy := testnats.StartProxy(t, uri)
		withheld := proxy.Withhold(key, fmt.Sprintf(`"t":%d`, started.UnixMicro()))
		t.Cleanup(withheld.Release)
		budget := newBudget(t, connect(t, proxy.URL()), senderbudget.Limit{PerMinute: 1, Burst: 3}, clock.now)
		direct := connect(t, uri)
		answers := make(chan error, 1)
		go func() {
			answer, err := budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource)
			if err == nil && !answer.Counted {
				err = fmt.Errorf("answered %+v, want it counted", answer)
			}
			answers <- err
		}()
		testwait.Receive(t, "the charge's first write to be held back", withheld.Held())
		clock.advance(time.Microsecond)
		if err := testwait.Receive(t, "the charge to answer", answers); err != nil {
			t.Fatalf("the charge whose first write was held back: %v", err)
		}
		if message := requireRecord(t, direct, "the charge", record(2, started.Add(time.Microsecond))); message.Sequence != 1 {
			t.Errorf("the record is at %d, want 1", message.Sequence)
		}
	})

	t.Run("counted once where its connection drops first", func(t *testing.T) {
		t.Parallel()
		uri, clock := newStore(t), newClock()
		proxy := testnats.StartProxy(t, uri)
		withheld := proxy.WithholdPublishAck(stream, 1)
		t.Cleanup(withheld.Release)
		budget := newBudget(t, connect(t, proxy.URL()), senderbudget.Limit{PerMinute: 1, Burst: 3}, clock.now)
		go func() {
			<-withheld.Held()
			proxy.Cut()
			proxy.Restore()
		}()
		counted(t, budget)
		if message := requireRecord(t, connect(t, uri), "the charge", record(1, clock.now())); message.Sequence != 2 {
			t.Errorf("the record is at %d, want 2", message.Sequence)
		}
	})

	t.Run("an error where its context ends first", func(t *testing.T) {
		t.Parallel()
		uri, clock := newStore(t), newClock()
		proxy := testnats.StartProxy(t, uri)
		withheld := proxy.WithholdPublishAck(stream, 1)
		t.Cleanup(withheld.Release)
		budget := newBudget(t, connect(t, proxy.URL()), senderbudget.Limit{PerMinute: 1, Burst: 3}, clock.now)
		ctx, end := context.WithCancel(testwait.Context(t))
		defer end()
		go func() {
			<-withheld.Held()
			end()
		}()
		if answer, err := budget.Charge(ctx, sender, senderbudget.AgentSource); !errors.Is(err, context.Canceled) || answer != (senderbudget.Charge{}) {
			t.Errorf("the charge whose context ended before its acknowledgement answered %+v, %v; want its context's end alone", answer, err)
		}
		requireRecord(t, connect(t, uri), "the charge", record(2, clock.now()))
	})
}

// guardGate holds its first request, the guard's read of the stream's index, between the answer and the
// budget's use of it.
type guardGate struct {
	bus.APIRequester
	once       sync.Once
	read, goOn chan struct{}
}

func (g *guardGate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	answer, err := g.APIRequester.RequestWithContext(ctx, subject, data)
	g.once.Do(func() {
		close(g.read)
		select {
		case <-g.goOn:
		case <-ctx.Done():
		}
	})
	return answer, err
}

func TestACreateThatLandsAfterAnotherRecordWasSpentAndExpiredIsNotCounted(t *testing.T) {
	t.Parallel()
	uri := newStore(t)
	limit := senderbudget.Limit{PerMinute: 60, Burst: 1}
	proxy := testnats.StartProxy(t, uri)
	withheld := proxy.Withhold(key, "")
	t.Cleanup(withheld.Release)
	delayed, direct := connect(t, proxy.URL()), connect(t, uri)
	gate := &guardGate{APIRequester: delayed.APIRequester(), read: make(chan struct{}), goOn: make(chan struct{})}
	late, err := senderbudget.New(delayed, bus.JetStreamAPI{Requests: gate}, limit, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompt := newBudget(t, direct, limit, nil)
	type outcome struct {
		answer senderbudget.Charge
		err    error
	}
	answers := make(chan outcome, 1)
	began := time.Now()
	go func() {
		answer, err := late.Charge(testwait.Context(t), sender, senderbudget.AgentSource)
		answers <- outcome{answer, err}
	}()
	testwait.Receive(t, "the late charge to find no record", gate.read)
	counted(t, prompt)
	// The late write goes out half a refill time after the charge was decided, so a limit that runs from
	// the write still holds when the other record expires.
	awaitAge(t, direct, 500*time.Millisecond)
	close(gate.goOn)
	awaitExpiry(t, direct)
	withheld.Release()
	first := testwait.Receive(t, "the late charge to answer", answers)
	if first.err != nil {
		t.Fatalf("the late charge: %v", first.err)
	}
	last := charge(t, prompt)
	took := time.Since(began)
	admitted := 1
	for _, answer := range []senderbudget.Charge{first.answer, last} {
		if answer.Counted {
			admitted++
		}
	}
	if most := 1 + int(took/time.Second); admitted > most {
		t.Errorf("a budget of 1 that gains 1 a second admitted %d charges in %s, want at most %d: the late charge answered %+v and the last one %+v", admitted, took, most, first.answer, last)
	}
}

func TestAChargeBesideAReplicatingWritePausesBetweenItsDecisions(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	cluster.CreateStream(t, *topology.SenderBudgetFixedSettings().Stream)
	cluster.MoveStreamLeader(t, stream, 0)
	budget := newBudget(t, connect(t, cluster.Servers[0].URL()), senderbudget.Limit{PerMinute: 1, Burst: 3}, newClock().now)
	counted(t, budget)
	decisions := 0
	senderbudget.SetBeforeWrite(budget, func(context.Context, uint64) { decisions++ })
	release := cluster.HoldReplicatingWrite(t, stream, key)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	defer cancel()
	answer, err := budget.Charge(ctx, sender, senderbudget.AgentSource)
	release()
	if !errors.Is(err, context.DeadlineExceeded) || answer != (senderbudget.Charge{}) {
		t.Errorf("the charge beside a write that replicates answered %+v, %v; want its context's end alone", answer, err)
	}
	// The pauses add up to about 15 decisions in this second.
	if decisions < 2 || decisions > 64 {
		t.Errorf("the charge was decided %d times in one second, want it decided again, and at most 64 times", decisions)
	}
}

func TestANewBudgetOnTheSameStoreKeepsTheBalance(t *testing.T) {
	t.Parallel()
	uri, clock := newStore(t), newClock()
	limit := senderbudget.Limit{PerMinute: 1, Burst: 3}
	stopped := newBudget(t, connect(t, uri), limit, clock.now)
	for range limit.Burst {
		counted(t, stopped)
	}
	started := newBudget(t, connect(t, uri), limit, clock.now)
	limited(t, started, time.Minute)
	clock.advance(time.Minute)
	counted(t, started)
	limited(t, started, time.Minute)
}

func TestAnUnreadableRecordRefusesTheChargeAndStays(t *testing.T) {
	t.Parallel()
	limit := senderbudget.Limit{PerMinute: 1, Burst: 3}
	for name, data := range map[string]string{
		"another version": `{"v":2,"b":0,"t":0}`,
		"an empty value":  ``,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, clock := connect(t, newStore(t)), newClock()
			at, err := client.PublishIfLastSubjectSequence(testwait.Context(t), stream, bus.SubjectWrite{Subject: key, Data: []byte(data)}, 0)
			if err != nil {
				t.Fatalf("store %q: %v", data, err)
			}
			answer, err := newBudget(t, client, limit, clock.now).Charge(testwait.Context(t), sender, senderbudget.AgentSource)
			if err == nil || answer != (senderbudget.Charge{}) {
				t.Errorf("the charge on the record %q answered %+v, %v; want an error alone", data, answer, err)
			}
			if message := requireRecord(t, client, "the refused charge", data); message.Sequence != at {
				t.Errorf("the record is at %d after the refused charge, want %d", message.Sequence, at)
			}
		})
	}

	t.Run("listed by a leader that does not return it", func(t *testing.T) {
		t.Parallel()
		client, clock := connect(t, newStore(t)), newClock()
		budget, err := senderbudget.New(client, bus.JetStreamAPI{Requests: listedUnread{}}, limit, clock.now)
		if err != nil {
			t.Fatal(err)
		}
		if answer, err := budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource); !errors.Is(err, bus.ErrUnreadableSubject) || answer != (senderbudget.Charge{}) {
			t.Errorf("the charge answered %+v, %v; want ErrUnreadableSubject alone", answer, err)
		}
		if message, err := client.LastBySubject(testwait.Context(t), stream, key); !errors.Is(err, bus.ErrNoMessage) {
			t.Errorf("the refused charge wrote %+v (%v), want nothing", message, err)
		}
	})
}

type listedUnread struct{}

func (listedUnread) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	if strings.Contains(subject, "STREAM.INFO") {
		return &nats.Msg{Data: []byte(`{"cluster":{"leader":"n1"},"state":{"subjects":{"` + key + `":1}}}`)}, nil
	}
	return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10037,"description":"no message found"}}`)}, nil
}

func TestAWriteTheStreamRefusesIsAnErrorAtOnce(t *testing.T) {
	t.Parallel()
	client := connect(t, testnats.URL(t))
	config := *topology.SenderBudgetFixedSettings().Stream
	config.Replicas, config.AllowMsgTTL = 1, false
	testnats.CreateStreamOn(t, client.Connection(), config)
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 1, Burst: 3}, newClock().now)
	writes := 0
	senderbudget.SetBeforeWrite(budget, func(context.Context, uint64) { writes++ })
	if answer, err := budget.Charge(testwait.Context(t), sender, senderbudget.AgentSource); !errors.Is(err, bus.ErrStreamRefused) || answer != (senderbudget.Charge{}) || writes != 1 {
		t.Errorf("the charge on a bucket that allows no message TTL answered %+v, %v after %d writes; want ErrStreamRefused after one", answer, err, writes)
	}
}

func TestAChargeThatIsNotCountedWritesNothing(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	limit := senderbudget.Limit{PerMinute: 1, Burst: 1}
	for _, row := range []struct {
		name, sender, source string
		limit                senderbudget.Limit
	}{
		{"with no sender", "", senderbudget.AgentSource, limit},
		{"from Dispatch", sender, "dispatch", limit},
		{"at no rate", sender, senderbudget.AgentSource, senderbudget.Limit{}},
	} {
		answer, err := newBudget(t, client, row.limit, clock.now).Charge(testwait.Context(t), row.sender, row.source)
		if err != nil || answer != (senderbudget.Charge{}) {
			t.Errorf("the charge of a message %s answered %+v, %v; want neither counted nor limited", row.name, answer, err)
		}
	}
	info, err := client.JS().StreamInfo(stream, nats.Context(testwait.Context(t)))
	if err != nil || info.State.LastSeq != 0 {
		t.Errorf("the bucket holds %+v (%v) after those charges, want no write", info, err)
	}
}

func TestARefillKeepsThePartOfAnIntervalItLeavesOverAndNeverPassesTheBurst(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 60, Burst: 5}, clock.now)
	for range 5 {
		counted(t, budget)
	}
	spent := stored(t, client)
	limited(t, budget, time.Second)
	if after := stored(t, client); after.Sequence != spent.Sequence {
		t.Errorf("the limited charge moved the record from %d to %d, want no write", spent.Sequence, after.Sequence)
	}
	for _, step := range []struct {
		later   time.Duration
		counted int
		retry   time.Duration
	}{
		{time.Second, 1, time.Second},
		{1500 * time.Millisecond, 1, 500 * time.Millisecond},
		{1500 * time.Millisecond, 2, time.Second},
		{10 * time.Minute, 5, time.Second},
	} {
		clock.advance(step.later)
		for range step.counted {
			counted(t, budget)
		}
		limited(t, budget, step.retry)
	}
}

func TestAPartialRefillAdmitsNoMessageBeforeItsInterval(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	started := clock.now()
	// At 7 a minute the first message is back after 8,571,428.571 µs and the second after 17,142,857.142 µs.
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 7, Burst: 2}, clock.now)
	counted(t, budget)
	counted(t, budget)
	clock.advance(8_571_429 * time.Microsecond)
	counted(t, budget)
	requireRecord(t, client, "the charge of the first message refilled", record(0, started.Add(8_571_429*time.Microsecond)))
	clock.advance((17_142_857 - 8_571_429) * time.Microsecond)
	limited(t, budget, 571*time.Nanosecond)
	clock.advance(time.Microsecond)
	counted(t, budget)
}

func TestEveryWriteOfARecordCarriesTheTTLOfOneRefillTime(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		limit senderbudget.Limit
		ttl   string
	}{
		{senderbudget.Limit{PerMinute: 7, Burst: 2}, "18s"},
		{senderbudget.Limit{PerMinute: 120, Burst: 2}, "1s"},
	} {
		t.Run(row.ttl, func(t *testing.T) {
			t.Parallel()
			client := connect(t, newStore(t))
			writes, err := client.Connection().SubscribeSync(key)
			if err != nil {
				t.Fatalf("subscribe to the budget key: %v", err)
			}
			budget := newBudget(t, client, row.limit, newClock().now)
			for n := range row.limit.Burst {
				counted(t, budget)
				write, err := writes.NextMsgWithContext(testwait.Context(t))
				if err != nil {
					t.Fatalf("read write %d: %v", n+1, err)
				}
				if ttl := write.Header.Values(nats.MsgTTLHdr); !slices.Equal(ttl, []string{row.ttl}) {
					t.Errorf("under %+v write %d carries the TTL %q, want %s", row.limit, n+1, ttl, row.ttl)
				}
			}
		})
	}
}

func TestAnExpiredRecordReadsAsAFullBudget(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 15, Burst: 1}, clock.now)
	counted(t, budget)
	limited(t, budget, 4*time.Second)
	awaitExpiry(t, client)
	counted(t, budget)
	if message := requireRecord(t, client, "the charge after the expiry", record(0, clock.now())); condition(message) != "0" {
		t.Errorf("the charge after the expiry was written conditional on %s, want 0", condition(message))
	}
}

func TestADeletedRecordReadsAsAFullBudget(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 1, Burst: 2}, clock.now)
	counted(t, budget)
	counted(t, budget)
	deleted, err := client.PublishIfLastSubjectSequence(testwait.Context(t), stream, bus.SubjectWrite{Subject: key, Header: map[string][]string{"KV-Operation": {"DEL"}}}, stored(t, client).Sequence)
	if err != nil {
		t.Fatalf("store the delete marker: %v", err)
	}
	counted(t, budget)
	if message := requireRecord(t, client, "the charge after the delete", record(1, clock.now())); condition(message) != strconv.FormatUint(deleted, 10) {
		t.Errorf("the charge after the delete was written conditional on %s, want the marker's %d", condition(message), deleted)
	}
}

func TestAWriteOnARecordThatExpiresUnderItIsDecidedAgain(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	budget := newBudget(t, client, senderbudget.Limit{PerMinute: 60, Burst: 2}, clock.now)
	counted(t, budget)
	// The record has to expire under an attempt, which ends one refill time of 2 s after it began.
	expiring := awaitAge(t, client, time.Second)
	var conditions []uint64
	senderbudget.SetBeforeWrite(budget, func(_ context.Context, last uint64) {
		conditions = append(conditions, last)
		if last == expiring {
			awaitExpiry(t, client)
		}
	})
	counted(t, budget)
	if want := []uint64{expiring, 0}; !slices.Equal(conditions, want) {
		t.Errorf("the charge's writes were conditional on %v, want %v: the record's sequence, then 0 once it expired", conditions, want)
	}
	requireRecord(t, client, "the charge", record(1, clock.now()))
}

func TestABalanceAboveALoweredBurstComesDownToIt(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	started := clock.now()
	for _, step := range []struct {
		later time.Duration
		burst int
		left  uint64
	}{{0, 6, 5}, {0, 4, 3}, {30 * time.Second, 2, 1}} {
		clock.advance(step.later)
		counted(t, newBudget(t, client, senderbudget.Limit{PerMinute: 1, Burst: step.burst}, clock.now))
		if message := stored(t, client); !strings.Contains(string(message.Data), `"b":`+strconv.FormatUint(step.left, 10)+",") {
			t.Fatalf("a charge under a burst of %d, %s after the start, left %s, want the balance %d", step.burst, clock.now().Sub(started), message.Data, step.left)
		}
	}
}

func TestAChargeOnAClockBehindKeepsTheRecordsTime(t *testing.T) {
	t.Parallel()
	client, clock := connect(t, newStore(t)), newClock()
	limit := senderbudget.Limit{PerMinute: 1, Burst: 3}
	first := newBudget(t, client, limit, clock.now)
	behind := newBudget(t, client, limit, func() time.Time { return clock.now().Add(-5 * time.Minute) })
	started := clock.now()
	counted(t, first)
	requireRecord(t, client, "the first budget's charge", record(2, started))
	counted(t, behind)
	requireRecord(t, client, "the charge on a clock 5 minutes behind", record(1, started))
	clock.advance(30 * time.Second)
	counted(t, first)
	requireRecord(t, client, "the first budget's charge half an interval later", record(0, started))
	limited(t, first, 30*time.Second)
	limited(t, behind, 3*time.Minute)
}

func TestNewRefusesALimitThatLimitsNothingOrRefillsInMoreThanABillionSeconds(t *testing.T) {
	t.Parallel()
	for _, limit := range []senderbudget.Limit{{PerMinute: 4, Burst: 66666667}, {PerMinute: 1, Burst: math.MaxInt}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err == nil || !strings.Contains(err.Error(), bus.SenderMessageBurstEnvVar) {
			t.Errorf("New(%+v) answered %v, want a refusal naming %s", limit, err, bus.SenderMessageBurstEnvVar)
		}
	}
	for _, limit := range []senderbudget.Limit{{PerMinute: -1}, {PerMinute: bus.MaxSenderMessagesPerMinute + 1, Burst: 1}, {Burst: 1}, {PerMinute: 1}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err == nil {
			t.Errorf("New(%+v) answered a budget, want a refusal", limit)
		}
	}
	for _, limit := range []senderbudget.Limit{{}, {PerMinute: 4, Burst: 66666666}, {PerMinute: 2001, Burst: 2001}} {
		if _, err := senderbudget.New(nil, bus.JetStreamAPI{}, limit, nil); err != nil {
			t.Errorf("New(%+v): %v, want a budget", limit, err)
		}
	}
}
