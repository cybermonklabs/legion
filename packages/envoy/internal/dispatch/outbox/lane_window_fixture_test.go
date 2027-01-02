package outbox

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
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
	mu                   sync.Mutex
	calls                []laneBatchCall
	singles              []contracts.Envelope
	requests             []contracts.Envelope
	preflights           []lanePreflight
	preflightOverlap     bool
	answered             map[string]time.Time
	plainActive          int
	plainPeak            int
	batchActive          int
	beforeAutomaticBatch func(context.Context)
	firstGate            chan struct{}
	gated                []int
	release              sync.Once
	batchRefusal         func(contracts.Envelope) error
	neverWritten         func(contracts.Envelope) bool
	stopped              chan struct{}
	stopOnce             sync.Once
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
		if window == nil && refusals[index] == nil && s.publisher.batchRefusal != nil {
			refusals[index] = s.publisher.batchRefusal(item)
		}
	}
	s.publisher.mu.Lock()
	s.publisher.preflightOverlap = s.publisher.preflightOverlap || s.publisher.batchActive != 0
	s.publisher.preflights = append(s.publisher.preflights, lanePreflight{items: stored, refusals: slices.Clone(refusals)})
	s.publisher.mu.Unlock()
	return refusals, window
}

func (s laneRecordingSender) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	return s.publisher.recordBatch(ctx, storedEnvelopes(items), false, func() envoybustest.BatchSends {
		return s.Sender.PublishBatchAsync(ctx, items)
	})
}

func (s laneRecordingSender) PublishAutomaticBatch(ctx context.Context, batch []bus.AutomaticDeliveryBatchItem) envoybustest.BatchSends {
	items := make([]contracts.Envelope, len(batch))
	for i, send := range batch {
		items[i] = send.Envelope
		items[i].Topic = cmp.Or(send.Subject, send.Envelope.Topic)
	}
	return s.publisher.recordBatch(ctx, items, true, func() envoybustest.BatchSends {
		if hook := s.publisher.beforeAutomaticBatch; hook != nil {
			hook(ctx)
		}
		return s.Sender.PublishAutomaticBatch(ctx, batch)
	})
}

func (p *laneRecordingPublisher) recordBatch(ctx context.Context, items []contracts.Envelope, guarded bool, publish func() envoybustest.BatchSends) envoybustest.BatchSends {
	copied := slices.Clone(items)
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
	sends := publish()
	answers := make([]<-chan error, len(sends.Answers))
	held := make([]chan error, len(sends.Answers))
	for i := range held {
		held[i] = make(chan error, 1)
		answers[i] = held[i]
	}
	outcomes := make(chan envoybustest.BatchOutcome, 1)
	go func() {
		outcome := <-sends.Outcome
		verdicts := make([]error, len(held))
		for i, answer := range sends.Answers {
			verdicts[i] = <-answer
		}
		at := time.Now()
		p.mu.Lock()
		p.calls[index].outcome, p.calls[index].answered = outcome, true
		if guarded {
			for i, err := range verdicts {
				if err == nil {
					p.accepted(copied[i], at)
				}
			}
		} else {
			for _, item := range copied[:min(max(outcome.Stored, 0), len(copied))] {
				p.accepted(item, at)
			}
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
		for i, err := range verdicts {
			held[i] <- err
		}
		outcomes <- outcome
	}()
	return envoybustest.BatchSends{Answers: answers, Outcome: outcomes}
}

func (s laneRecordingSender) plain(item contracts.Envelope, send func() <-chan error) <-chan error {
	finish := s.publisher.startSingle(item)
	incoming := send()
	answer := make(chan error, 1)
	go func() {
		err := <-incoming
		finish(err)
		answer <- err
	}()
	return answer
}

func (p *laneRecordingPublisher) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	return p.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, nil)
}

func (p *laneRecordingPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	recorded := item
	recorded.Topic = subject
	if p.refusesToWrite(recorded) {
		return envoybustest.StoredAck{}, errNeverWritten
	}
	finish := p.startSingle(recorded)
	ack, err := p.Publisher.(interface {
		PublishAutomaticEnvelopeUntil(context.Context, string, string, contracts.Envelope, string, envoybustest.Keep, func() time.Time) (envoybustest.StoredAck, error)
	}).PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
	finish(err)
	return ack, err
}

func (p *laneRecordingPublisher) startSingle(item contracts.Envelope) func(error) {
	p.mu.Lock()
	p.singles = append(p.singles, item)
	p.plainActive++
	p.plainPeak = max(p.plainPeak, p.plainActive)
	p.mu.Unlock()
	return func(err error) {
		p.mu.Lock()
		p.plainActive--
		if err == nil {
			p.accepted(item, time.Now())
		}
		p.mu.Unlock()
	}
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
	gate      *store.ControllerDeliveryGate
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
	changeNotificationsStream(t, conn, func(config *jetstream.StreamConfig) { config.AllowAtomicPublish = true })
	return laneSceneOn(t, url, conn, testnats.StartProxy(t, url), options...)
}

func laneSceneOn(t *testing.T, url string, conn *natsgo.Conn, proxy *testnats.Proxy, options ...envoybustest.ConnectOption) *laneScene {
	t.Helper()
	client, err := envoybustest.Connect([]string{proxy.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the lane's publisher: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	gate := store.NewControllerDeliveryGate(database.Pool)
	if err := gate.Initialize(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	serveLaneControllerDelivery(t, conn, gate)
	publisher := &laneRecordingPublisher{Publisher: client}
	deps := wiredOutboxDeps(t, database, client, publisher, broker, roleresolution.Windows{})
	deps.LaneWindow = 200
	deps.ControllerDeliveryGate = true
	registry := metrics.New()
	deps.Windows = registry.NewCounter("envoy_dispatch_outbox_windows_total", "Lane runs by outcome")
	deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Unreached destinations by reason")
	deps.SendTimes = NewSendTimes(registry)
	deps.EventsPublished = registry.NewCounter(EventsPublishedMetric, "Events published")
	box := New(deps)
	holdRow(t, box.deps.Store, box.instance)
	t.Cleanup(publisher.releaseFirst)
	return &laneScene{url: url, conn: conn, proxy: proxy, client: client, database: database,
		broker: broker, publisher: publisher, outbox: box, registry: registry, gate: gate}
}

func serveLaneControllerDelivery(t *testing.T, conn *natsgo.Conn, gate *store.ControllerDeliveryGate) {
	t.Helper()
	for _, operation := range []string{
		bus.ControllerDeliveryStateOperation, bus.ControllerDeliveryReserveOperation, bus.ControllerDeliveryFinishOperation,
		bus.ControllerDeliveryBatchReserveOperation, bus.ControllerDeliveryBatchFinishOperation,
	} {
		sub, err := bus.SubscribeControllerDeliveryOperation(t.Context(), conn, operation,
			func(ctx context.Context, operation string, body []byte) bus.ControllerDeliveryAnswer {
				switch operation {
				case bus.ControllerDeliveryStateOperation:
					return laneDeliveryReply(body, func(req bus.ControllerDeliveryStateRequest) (any, error) {
						return gate.State(ctx, req.SessionID)
					})
				case bus.ControllerDeliveryReserveOperation:
					return laneDeliveryReply(body, func(req bus.ControllerDeliveryReserveRequest) (any, error) {
						return struct{}{}, gate.Reserve(ctx, req.SessionID, req.Epoch, req.Permit)
					})
				case bus.ControllerDeliveryFinishOperation:
					return laneDeliveryReply(body, func(req bus.ControllerDeliveryFinishRequest) (any, error) {
						return struct{}{}, gate.FinishReservation(ctx, req.Permit, req.Result)
					})
				case bus.ControllerDeliveryBatchReserveOperation:
					return laneDeliveryReply(body, func(req bus.ControllerDeliveryBatchReserveRequest) (any, error) {
						return gate.ReserveBatch(ctx, req.Reservations)
					})
				case bus.ControllerDeliveryBatchFinishOperation:
					return laneDeliveryReply(body, func(req bus.ControllerDeliveryBatchFinishRequest) (any, error) {
						return struct{}{}, gate.FinishBatch(ctx, req.Results)
					})
				default:
					return bus.ControllerDeliveryAnswer{Error: "unknown controller delivery operation"}
				}
			})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func laneDeliveryReply[Request any](body []byte, run func(Request) (any, error)) bus.ControllerDeliveryAnswer {
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		return bus.ControllerDeliveryAnswer{Error: "invalid controller delivery request"}
	}
	value, err := run(req)
	if err != nil {
		answer := bus.ControllerDeliveryAnswer{Error: err.Error()}
		if errors.Is(err, store.ErrControllerDeliveryMember) {
			answer.Code = "ineligible"
		}
		return answer
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return bus.ControllerDeliveryAnswer{Error: "cannot encode controller delivery result"}
	}
	return bus.ControllerDeliveryAnswer{Value: encoded}
}

func TestAGuardedBatchSuppressesControllerCopiesAndKeepsOrdinaryCopiesInOrder(t *testing.T) {
	t.Parallel()
	const controller, secondReader = "lane-controller", "lane-second-reader"
	scene := newLaneScene(t)
	scene.claimController(t, controller)
	written := scene.append(t, 4, 0, 0, 0)
	addressed := func(event model.Event, recipient string) contracts.Envelope {
		t.Helper()
		item, err := envelope(event, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		item.Topic = contracts.LegacyAgentSubject(recipient)
		item.ControllerDelivery = contracts.ControllerDeliveryRoutine
		return item
	}

	control := addressed(written[0], controller)
	controlWindow := scene.client.WindowUntil(nil)
	defer controlWindow.Stop()
	otherControl := addressed(written[0], laneReader)
	controls := controlWindow.PublishBatchAsync(t.Context(), []envoybustest.BatchItem{storedCopy(control.Topic, control), storedCopy(otherControl.Topic, otherControl)})
	for _, answer := range controls.Answers {
		if err := testwait.Receive(t, "the unreserved control copy's answer", answer); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Receive(t, "the unreserved control batch's outcome", controls.Outcome)
	bySubject, _ := streamOrder(t, scene.conn)
	for _, subject := range []string{control.Topic, otherControl.Topic} {
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[0].ID}) {
			t.Fatalf("the unreserved control on %s stored %v, want event %d", subject, got, written[0].ID)
		}
	}

	recipients := []string{controller, laneReader, secondReader}
	var items []bus.AutomaticDeliveryBatchItem
	for _, event := range written[1:] {
		for _, recipient := range recipients {
			item := addressed(event, recipient)
			items = append(items, bus.AutomaticDeliveryBatchItem{SessionID: recipient, Envelope: item, MessageID: envoybustest.StoredMsgID(item)})
		}
	}
	window := scene.publisher.WindowUntil(nil)
	defer window.Stop()
	sends := window.PublishAutomaticBatch(t.Context(), items)
	if len(sends.Answers) != len(items) {
		t.Fatalf("got %d guarded answers for %d inputs", len(sends.Answers), len(items))
	}
	for i, answer := range sends.Answers {
		got := testwait.Receive(t, fmt.Sprintf("guarded batch item %d", i), answer)
		switch {
		case items[i].SessionID == controller:
			if !errors.Is(got, bus.ErrAutomaticDeliveryIneligible) {
				t.Fatalf("controller item %d answered %v, want ineligible", i, got)
			}
		case got != nil:
			t.Fatalf("ordinary item %d for %s answered %v", i, items[i].SessionID, got)
		}
	}
	testwait.Receive(t, "the mixed guarded batch's outcome", sends.Outcome)
	bySubject, _ = streamOrder(t, scene.conn)
	for _, recipient := range recipients {
		want := eventNumbers(written[1:])
		switch recipient {
		case controller:
			want = []int64{written[0].ID}
		case laneReader:
			want = eventNumbers(written)
		}
		subject := contracts.LegacyAgentSubject(recipient)
		if got := bySubject[subject]; !slices.Equal(got, want) {
			t.Errorf("%s stored %v, want %v in order", subject, got, want)
		}
	}
	for _, msg := range streamMessages(t, scene.conn) {
		if envelopeEventID(t, msg.Data) != written[0].ID && msg.Header.Get(bus.ControllerDeliveryEpochHeader) == "" {
			t.Errorf("ordinary effect on %s at %d has no delivery epoch", msg.Subject, msg.Sequence)
		}
	}
	if got := scene.reservations(t, controller); got != (laneReservations{}) {
		t.Errorf("the controller got reservations %+v", got)
	}
	for _, recipient := range []string{laneReader, secondReader} {
		got := scene.reservations(t, recipient)
		if got.committed == 0 || got.pending != 0 || got.canceled != 0 {
			t.Errorf("%s got reservations %+v, want settled commits", recipient, got)
		}
	}
}

func TestAnImplicitRouteBatchRechecksMembershipAfterTheOutboxPlansItsCopies(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	planned := make(chan struct{})
	resume := make(chan struct{})
	scene.publisher.beforeAutomaticBatch = func(ctx context.Context) {
		close(planned)
		select {
		case <-ctx.Done():
		case <-resume:
		}
	}
	written := scene.appendCopied(t, 5)
	run := scene.scanToTheCopies(t, laneReads(), written, func() {})
	testwait.Receive(t, "the still-ordinary route's batch planned", planned)
	scene.claimController(t, laneReader)
	close(resume)
	run.await(t)
	bySubject, _ := streamOrder(t, scene.conn)
	for _, subject := range laneSubjects() {
		if got, want := bySubject[subject], eventNumbers(written); !slices.Equal(got, want) {
			t.Errorf("%s stored %v, want %v", subject, got, want)
		}
	}
	if got := bySubject[laneReaderSubject()]; !slices.Equal(got, []int64{written[0].ID}) {
		t.Errorf("the route stored %v, want the first single %d before the claim", got, written[0].ID)
	}
	if got := scene.reservations(t, laneReader); got != (laneReservations{committed: 1}) {
		t.Errorf("the route got reservations %+v, want only the first single's commit", got)
	}
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestAGuardedBatchKeepsTheConnectionPinnedByPreflight(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	path, err := bus.DialReplyPath([]string{scene.proxy.URL()}, "_INBOX_envoy.dispatch.lane-reconnect.outbox", nil,
		envoybustest.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(path.Close)
	scene.publisher.Publisher = path
	testwait.Eventually(t, "the original reply path to be confirmed", path.Connected)

	scene.publisher.beforeAutomaticBatch = func(context.Context) {
		scene.proxy.Cut()
		defer scene.proxy.Restore()
		testwait.Eventually(t, "the original reply path to end", func() bool { return !path.Connected() })
		scene.proxy.Restore()
		testwait.Eventually(t, "the replacement reply path to be confirmed", path.Connected)
	}
	dest := destination{subject: laneReaderSubject(), controllerDelivery: contracts.ControllerDeliveryRoutine}
	chain := laneStateChainOf("T-1", dest, dest, dest)
	for _, send := range chain.sends {
		send.event.item.Source = "dispatch"
	}
	deps := scene.outbox.deps
	sender := scene.publisher.WindowUntil(nil)
	defer sender.Stop()
	issued, outcome := issueRun(t.Context(), deps, sender, chain, deps.laneWindow())
	if !issued {
		t.Fatal("the outbox did not issue the guarded run")
	}
	if outcome != nil {
		testwait.Receive(t, "the guarded run's outcome", outcome)
	}
	calls, _ := scene.publisher.snapshot()
	if len(calls) != 1 || !calls[0].answered {
		t.Fatalf("guarded batch calls = %+v, want one answered batch", calls)
	}
	if got := calls[0].outcome; got.Sent != 0 || got.Stored != 0 || !errors.Is(got.Err, envoybustest.ErrUnavailable) {
		t.Errorf("guarded run after the pinned connection ended = %+v, want no handoffs or storage and ErrUnavailable", got)
	}
	bySubject, _ := streamOrder(t, scene.conn)
	if got := bySubject[laneReaderSubject()]; len(got) != 0 {
		t.Errorf("the route stored %v after the pinned connection ended", got)
	}
	if got := scene.reservations(t, laneReader); got != (laneReservations{}) {
		t.Errorf("the route got reservations %+v after the pinned connection ended", got)
	}
}

type laneReservations struct{ pending, committed, canceled int }

func (s *laneScene) reservations(t *testing.T, recipient string) laneReservations {
	t.Helper()
	var got laneReservations
	err := s.database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where result is null),
		       count(*) filter (where result = 'committed'),
		       count(*) filter (where result = 'canceled')
		from controller_delivery_reservations where session_id = $1
	`, recipient).Scan(&got.pending, &got.committed, &got.canceled)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (s *laneScene) claimController(t *testing.T, holder string) {
	t.Helper()
	rig := newRoleRigOn(t, s.url, s.client, s.conn)
	role := contracts.ControllerRoleToken("lane-fixture")
	if err := rig.claimWithDeliveryAuthority(t.Context(), s.gate, role, holder, session.SessionEntry{SelfSubscribed: true}); err != nil {
		t.Fatal(err)
	}
	state, err := s.gate.State(t.Context(), holder)
	if err != nil || !state.Controller || state.Pending {
		t.Fatalf("controller projection of %s is %+v, %v", holder, state, err)
	}
}

func TestAStoppedGuardedRunOfRoutineCopiesReplaysItsUnstoredSuffixInOrder(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.publisher.firstGate, scene.publisher.gated = make(chan struct{}), []int{1}
	written := scene.appendCopied(t, 6)
	failed := scene.proxy.Withhold(laneReaderSubject(), laneEventKey(written[2]))
	defer failed.Drop()
	commit := scene.proxy.Withhold(laneReaderSubject(), laneEventKey(written[len(written)-1]))
	defer commit.Drop()
	run := scene.scanToTheCopies(t, laneReads(), written, func() {})
	testwait.Receive(t, "a part of the guarded batch was handed off", failed.Held())
	testwait.Receive(t, "the final guarded batch effect was held before its commit", commit.Held())
	if got := scene.reservations(t, laneReader); got.pending == 0 || got.committed != 1 {
		t.Fatalf("at the intercepted batch part, reservations = %+v, want the first copy's commit and a pending batch", got)
	}
	failed.Drop()
	commit.Release()
	call := scene.batchAt(t, run, 1)
	if len(call.items) != 5 || call.outcome.Sent == 0 || call.outcome.Stored != 0 || !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) {
		t.Fatalf("the interrupted guarded batch = %+v, want a stop with no effect stored", call)
	}
	bySubject, _ := streamOrder(t, scene.conn)
	if got := bySubject[laneReaderSubject()]; !slices.Equal(got, []int64{written[0].ID}) {
		t.Fatalf("the routine destination stored %v before replay, want only the first single %d", got, written[0].ID)
	}
	scene.publisher.releaseFirst()
	run.await(t)
	scene.assertStoredOn(t, written, append(laneSubjects(), laneReaderSubject())...)
	scene.assertPublishedWithoutAttempts(t, written)
	if got, want := scene.singlesOn(laneMark{}, laneReaderSubject()), laneEventIDs(written); !slices.Equal(got, want) {
		t.Fatalf("routine singles = %v, want the first copy and exactly one replay of each batch item in order %v", got, want)
	}
	if got := scene.reservations(t, laneReader); got.canceled == 0 || got.pending != 0 || got.committed != len(written) {
		t.Fatalf("reservations after replay = %+v, want a canceled batch and %d settled single copies", got, len(written))
	}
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
		row := readRefusedRow(t, s.database, event.ID)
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
