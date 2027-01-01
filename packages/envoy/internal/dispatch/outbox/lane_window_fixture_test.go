package outbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type laneBatchCall struct {
	items      []contracts.Envelope
	outcome    envoybustest.BatchOutcome
	answered   bool
	overlapped bool
}

type lanePreflight struct {
	items    []contracts.Envelope
	refusals []error
}

type laneRecordingPublisher struct {
	Publisher
	mu               sync.Mutex
	calls            []laneBatchCall
	singles          []contracts.Envelope
	requests         []contracts.Envelope
	preflights       []lanePreflight
	preflightOverlap bool
	answered         map[string]time.Time
	plainActive      int
	plainPeak        int
	batchActive      int
	firstGate        chan struct{}
	gated            []int
	release          sync.Once
	neverWritten     func(contracts.Envelope) bool
	stopped          chan struct{}
	stopOnce         sync.Once
}

func (p *laneRecordingPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return laneRecordingSender{Sender: p.Publisher.WindowUntil(deadline), publisher: p}
}

func (p *laneRecordingPublisher) releaseFirst() {
	p.release.Do(func() {
		if p.firstGate != nil {
			close(p.firstGate)
		}
	})
}

func (p *laneRecordingPublisher) accepted(item contracts.Envelope, at time.Time) {
	if p.answered == nil {
		p.answered = map[string]time.Time{}
	}
	p.answered[item.Topic+"\x00"+item.SourceEventID] = at
}

func (p *laneRecordingPublisher) snapshot() ([]laneBatchCall, []contracts.Envelope) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls), slices.Clone(p.singles)
}

type laneRecordingSender struct {
	envoybustest.Sender
	publisher *laneRecordingPublisher
}

func (s laneRecordingSender) Stop() {
	s.Sender.Stop()
	s.publisher.stopOnce.Do(func() {
		if s.publisher.stopped != nil {
			close(s.publisher.stopped)
		}
	})
}

func (s laneRecordingSender) BatchRefusals(items []envoybustest.BatchItem) ([]error, error) {
	refusals, window := s.Sender.BatchRefusals(items)
	stored := storedEnvelopes(items)
	for index, item := range stored {
		if window == nil && s.publisher.refusesToWrite(item) {
			refusals[index] = errNeverWritten
		}
	}
	s.publisher.mu.Lock()
	s.publisher.preflightOverlap = s.publisher.preflightOverlap || s.publisher.batchActive != 0
	s.publisher.preflights = append(s.publisher.preflights, lanePreflight{items: stored, refusals: slices.Clone(refusals)})
	s.publisher.mu.Unlock()
	return refusals, window
}

func (s laneRecordingSender) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	p := s.publisher
	copied := storedEnvelopes(items)
	p.mu.Lock()
	overlapped := p.plainActive != 0 || p.batchActive != 0
	for _, previous := range p.calls {
		overlapped = overlapped || !previous.answered
	}
	index := len(p.calls)
	p.calls = append(p.calls, laneBatchCall{items: copied, overlapped: overlapped})
	p.batchActive++
	gated := p.firstGate != nil && (len(p.gated) == 0 && index == 0 || slices.Contains(p.gated, index))
	p.mu.Unlock()
	acted := make(chan struct{})
	sends := relayBatch(s.Sender.PublishBatchAsync(ctx, items), func(outcome envoybustest.BatchOutcome) {
		at := time.Now()
		p.mu.Lock()
		p.calls[index].outcome, p.calls[index].answered = outcome, true
		for _, item := range copied[:min(max(outcome.Stored, 0), len(copied))] {
			p.accepted(item, at)
		}
		p.mu.Unlock()
		if gated {
			select {
			case <-ctx.Done():
			case <-p.firstGate:
			}
		}
		p.mu.Lock()
		p.batchActive--
		p.mu.Unlock()
		close(acted)
	})
	answers := make([]<-chan error, len(sends.Answers))
	for i, answer := range sends.Answers {
		held := make(chan error, 1)
		go func() {
			err := <-answer
			<-acted
			held <- err
		}()
		answers[i] = held
	}
	return envoybustest.BatchSends{Answers: answers, Outcome: sends.Outcome}
}

func (s laneRecordingSender) plain(item contracts.Envelope, send func() <-chan error) <-chan error {
	p := s.publisher
	p.mu.Lock()
	p.singles = append(p.singles, item)
	p.plainActive++
	p.plainPeak = max(p.plainPeak, p.plainActive)
	p.mu.Unlock()
	incoming := send()
	answer := make(chan error, 1)
	go func() {
		err := <-incoming
		p.mu.Lock()
		p.plainActive--
		if err == nil {
			p.accepted(item, time.Now())
		}
		p.mu.Unlock()
		answer <- err
	}()
	return answer
}

var errNeverWritten = fmt.Errorf("%w: the client wrote nothing", envoybustest.ErrUnsent)

func (p *laneRecordingPublisher) refusesToWrite(item contracts.Envelope) bool {
	return p.neverWritten != nil && p.neverWritten(item)
}

func (s laneRecordingSender) PublishAsync(item contracts.Envelope) <-chan error {
	if s.publisher.refusesToWrite(item) {
		return answered(errNeverWritten)
	}
	return s.plain(item, func() <-chan error { return s.Sender.PublishAsync(item) })
}

func (s laneRecordingSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	recorded := item
	recorded.Topic = subject
	return s.plain(recorded, func() <-chan error { return s.Sender.PublishStoredAsync(subject, item, msgID, identity) })
}

func (s laneRecordingSender) Request(subject string, item contracts.Envelope, options envoybustest.RequestOptions) <-chan error {
	s.publisher.mu.Lock()
	s.publisher.requests = append(s.publisher.requests, item)
	s.publisher.mu.Unlock()
	return s.Sender.Request(subject, item, options)
}

type laneScene struct {
	url       string
	conn      *natsgo.Conn
	proxy     *testnats.Proxy
	client    *envoybustest.Client
	database  *store.Store
	broker    *events.Broker
	publisher *laneRecordingPublisher
	outbox    *Outbox
	registry  *metrics.Registry
}

func newLaneScene(t *testing.T, options ...envoybustest.ConnectOption) *laneScene {
	t.Helper()
	_, url := testnats.Start(t)
	return newLaneSceneAt(t, url, options...)
}

func newLaneSceneKeyed(t *testing.T, keyed bool, options ...envoybustest.ConnectOption) *laneScene {
	t.Helper()
	if keyed {
		options = append(options, withMessageIDKey(t))
	}
	return newLaneScene(t, options...)
}

func (s *laneScene) requireStorageIDs(t *testing.T, keyed bool) {
	t.Helper()
	for _, message := range streamMessages(t, s.conn) {
		if id := message.Header.Get(natsgo.MsgIdHdr); envoybustest.KeyedMessageID(id) != keyed {
			t.Fatalf("message %d on %s is stored under %q, want an id derived under the message-id key: %t", message.Sequence, message.Subject, id, keyed)
		}
	}
}

func newLaneSceneAt(t *testing.T, url string, options ...envoybustest.ConnectOption) *laneScene {
	t.Helper()
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	envoybustest.SetStreamAllowsBatches(t, conn, true)
	noAnswerTimesOut := envoybustest.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, clock.Real()))
	return laneSceneOn(t, url, conn, testnats.StartProxy(t, url), append([]envoybustest.ConnectOption{noAnswerTimesOut}, options...)...)
}

func laneSceneOn(t *testing.T, url string, conn *natsgo.Conn, proxy *testnats.Proxy, options ...envoybustest.ConnectOption) *laneScene {
	t.Helper()
	client, err := envoybustest.Connect([]string{proxy.URL()}, append([]envoybustest.ConnectOption{envoybustest.WithLogger(envoybustest.Logger(t))}, options...)...)
	if err != nil {
		t.Fatalf("connect the lane's publisher: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	publisher := &laneRecordingPublisher{Publisher: client}
	box := wiredOutbox(t, database, client, publisher, broker)
	box.deps.LaneWindow = 200
	registry := metrics.New()
	box.deps.Windows = registry.NewCounter("envoy_dispatch_outbox_windows_total", "Lane runs by outcome")
	box.deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Unreached destinations by reason")
	box.deps.SendTimes = NewSendTimes(registry)
	box.deps.EventsPublished = registry.NewCounter(EventsPublishedMetric, "Events published")
	holdRow(t, box.deps.Store, box.instance)
	t.Cleanup(publisher.releaseFirst)
	return &laneScene{url: url, conn: conn, proxy: proxy, client: client, database: database,
		broker: broker, publisher: publisher, outbox: box, registry: registry}
}

func (s *laneScene) append(t *testing.T, count, offset, oversized, routed int) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		number := offset + index + 1
		actor := model.Actor{Kind: "session", ID: "lane-writer"}
		if number == routed {
			actor = model.Actor{Kind: "user", ID: "alice"}
		}
		body := fmt.Sprintf("lane-event-%03d-only", number)
		if number == oversized {
			body += strings.Repeat("p", 16384)
		}
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: actor,
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("lane-message-%03d", number), IssueKey: new("T-1"), Body: body}},
		}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

type laneScan struct {
	done chan struct{}
	end  scanEnd
}

func (s *laneScene) scan(t *testing.T) *laneScan {
	t.Helper()
	return s.scanUntil(t.Context())
}

func (s *laneScene) scanUntil(ctx context.Context) *laneScan {
	return s.scanUnder(ctx, unfenced{})
}

func (s *laneScene) scanUnder(ctx context.Context, hold fence) *laneScan {
	run := &laneScan{done: make(chan struct{})}
	go func() {
		run.end = s.outbox.scan(ctx, hold)
		close(run.done)
	}()
	return run
}

func (r *laneScan) await(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the lane's pass to return", r.done)
	if r.end.failed || r.end.fenced {
		t.Fatalf("the lane's pass ended %+v", r.end)
	}
}

func (s *laneScene) scanHandingOff(t *testing.T, count int, withheld ...*testnats.Withheld) *laneScan {
	t.Helper()
	first := s.proxy.Withhold(laneSubjects()[0], "lane-event-001-only")
	defer first.Drop()
	rest := s.proxy.Withhold("", "lane-event-")
	defer rest.Drop()
	run := s.scan(t)
	testwait.Receive(t, "the first message, whose answer a batch's sender waits for", first.Held())
	pings := s.proxy.Withhold("", "")
	defer pings.Drop()
	first.Release()
	testwait.Until(t, fmt.Sprintf("%d messages of the first batch handed off", count), func() (int, bool) {
		handed := 1 + rest.Count()
		for _, w := range withheld {
			handed += w.Count()
		}
		return handed, handed >= count
	})
	rest.Release()
	pings.Release()
	return run
}

func (s *laneScene) firstBatch(t *testing.T, run *laneScan) laneBatchCall {
	t.Helper()
	return s.batchAt(t, run, 0)
}

func (s *laneScene) batchAt(t *testing.T, run *laneScan, index int) laneBatchCall {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the outcome of fast batch %d", index), func() (laneBatchCall, bool) {
		calls, _ := s.publisher.snapshot()
		if len(calls) > index && calls[index].answered {
			return calls[index], true
		}
		select {
		case <-run.done:
			t.Fatalf("the pass ended %+v with no answer to fast batch %d; batches %+v", run.end, index, calls)
		default:
		}
		return laneBatchCall{}, false
	})
}

func laneSubjects() []string { return laneSubjectsOf("message.created") }

func laneSubjectsOf(typ string) []string {
	return []string{
		contracts.LegacyDispatchIssueSubject("T-1", typ),
		contracts.DispatchIssueSubject("TT", "T-1", typ),
	}
}

func (s *laneScene) assertStored(t *testing.T, written []model.Event, holder string) {
	t.Helper()
	if holder == "" {
		s.assertStoredOn(t, written, laneSubjects()...)
		if _, all := streamOrder(t, s.conn); firstDescent(all) >= 0 {
			t.Fatalf("the stream holds the lane's events in the order %v, want both sends of each event before the next event's", all)
		}
		return
	}
	want := make([]int64, len(written))
	for index, event := range written {
		want[index] = event.ID
	}
	bySubject, _ := streamOrder(t, s.conn)
	for _, subject := range laneSubjects() {
		if got := bySubject[subject]; !slices.Equal(got, want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, got, want)
		}
		delete(bySubject, subject)
	}
	subject := contracts.LegacyAgentSubject(holder)
	if got := bySubject[subject]; !slices.Equal(got, []int64{written[9].ID}) {
		t.Fatalf("%s holds %v, want the tenth event %d alone", subject, got, written[9].ID)
	}
	delete(bySubject, subject)
	if len(bySubject) != 0 {
		t.Fatalf("the stream holds other subjects too: %v", bySubject)
	}
}

func (s *laneScene) assertStoredOn(t *testing.T, written []model.Event, subjects ...string) {
	t.Helper()
	want := make([]int64, len(written))
	for index, event := range written {
		want[index] = event.ID
	}
	bySubject, _ := streamOrder(t, s.conn)
	for _, subject := range subjects {
		if got := bySubject[subject]; !slices.Equal(got, want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, got, want)
		}
		delete(bySubject, subject)
	}
	if len(bySubject) != 0 {
		t.Fatalf("the stream holds other subjects too: %v", bySubject)
	}
}

func (s *laneScene) assertPublishedWithoutAttempts(t *testing.T, written []model.Event) {
	t.Helper()
	for _, event := range written {
		row := readDelivery(t, s.database, event.ID)
		if row.publishedAt == nil || row.attempts != 0 || row.nextAttempt != nil {
			t.Fatalf("event %d: published_at %v, attempt_count %d, next_attempt_at %v, want published with no attempt",
				event.ID, row.publishedAt, row.attempts, row.nextAttempt)
		}
	}
}

func (s *laneScene) makeDue(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() - interval '1 second' where published_at is null`); err != nil {
		t.Fatalf("make the lane's unpublished events due: %v", err)
	}
}

func (s *laneScene) requireCovered(t *testing.T, sizes ...int) {
	t.Helper()
	calls, _ := s.publisher.snapshot()
	if len(calls) != len(sizes) {
		t.Fatalf("fast batches = %d, want %d: %+v", len(calls), len(sizes), calls)
	}
	if s.publisher.preflightOverlap {
		t.Fatal("a run was asked for its refusals while a batch before it could still send")
	}
	for index, call := range calls {
		if len(call.items) != sizes[index] || !call.answered || call.outcome.Err != nil || call.outcome.Sent != sizes[index] || call.outcome.Stored != sizes[index] || call.overlapped {
			t.Fatalf("batch %d: %d items, outcome %+v, beside another send %t; want %d covered",
				index, len(call.items), call.outcome, call.overlapped, sizes[index])
		}
		for _, item := range call.items {
			if destinationKey(item.Topic) != ownerTopicKey {
				t.Fatalf("batch %d holds %+v, want the owner's topic family alone", index, item)
			}
		}
	}
}

func (s *laneScene) requireWindowCount(t *testing.T, outcome string, want int) {
	t.Helper()
	series := fmt.Sprintf("envoy_dispatch_outbox_windows_total{outcome=%q}", outcome)
	if got := metricValue(t, s.registry, series); got != float64(want) {
		t.Fatalf("/metrics counts %v for %s, want %d", got, series, want)
	}
}

func (s *laneScene) requireCounted(t *testing.T, sends, events float64) {
	t.Helper()
	count, _, _ := sendSeries(t, s.registry, sendOwnerTopic, "1")
	if published := publishedTotal(t, s.registry); count != sends || published != events {
		t.Fatalf("/metrics counts %v topic sends that arrived and %v events published, want %v and %v", count, published, sends, events)
	}
}

func expireAcknowledgement(t *testing.T, acknowledgements *clocktest.Fake, what string) {
	t.Helper()
	armed := acknowledgements.AwaitArmed(t, what, 1)
	acknowledgements.Set(armed[len(armed)-1])
}

func newOldServerScene(t *testing.T) (*laneScene, *clocktest.Fake) {
	t.Helper()
	acknowledgements := clocktest.New(time.Now())
	return newLaneScene(t, envoybustest.WithConnectedVersion(func(context.Context, *natsgo.Conn) (string, error) {
		return "2.13.9", nil
	}), envoybustest.WithPublishAcknowledgementClock(acknowledgements)), acknowledgements
}

func laneOldServer(t *testing.T, scene *laneScene, acknowledgements *clocktest.Fake) {
	t.Helper()
	written := scene.append(t, 20, 0, 0, 0)
	held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
	defer held.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
	expireAcknowledgement(t, acknowledgements, "the 5th event's acknowledgement wait")
	run.await(t)
	scene.assertStored(t, written[:4], "")
	if row := readRefusedRow(t, scene.database, written[4].ID); row.attempts != 1 || row.nextAttempt == nil {
		t.Fatalf("the 5th event has %+v, want it backed off once its send was lost", row)
	}
	held.Drop()
	scene.makeDue(t)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	calls, _ := scene.publisher.snapshot()
	if len(calls) == 0 {
		t.Fatal("the lane never asked for a fast batch")
	}
	for _, call := range calls {
		if call.outcome.Sent != 0 || !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) {
			t.Fatalf("a batch to the old server = %+v, want a stop with nothing sent", call.outcome)
		}
	}
}
