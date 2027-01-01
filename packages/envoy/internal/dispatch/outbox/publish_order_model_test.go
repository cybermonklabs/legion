package outbox

//ci:reads packages/envoy/internal/dispatch/outbox/publishorder/publish_order.qnt TestTheOutboxKeepsTheModelsPublishOrder replays the ITF traces that Quint generates from it

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/cybermonklabs/legion/packages/envoy/modelreplay"
)

const (
	orderModelSession     = "order-model-session"
	orderModelTopic       = "topic"
	orderModelSessionDest = "session"
	orderModelEvents      = 5
)

type orderModelCopy struct {
	Event int
	To    string
}

type orderModelFlight struct {
	Events, Arrived []int
	Batch, Open     bool
}

type orderModelProcess struct {
	Take, Through int
	Waits, Busy   bool
	Fenced        bool
	Sent, Due     []int
	Todo          map[string][]int
	Out           map[string]orderModelFlight
	Alone, Has    []orderModelCopy
}

func (p orderModelProcess) finished() bool {
	for _, to := range []string{orderModelTopic, orderModelSessionDest} {
		if len(p.Todo[to]) != 0 || len(p.Out[to].Events) != 0 {
			return false
		}
	}
	return p.Busy
}

type orderModelState struct {
	Rows struct {
		Next                     int
		Committed, Marked, Later []int
		Got                      []orderModelCopy
	}
	Hold struct {
		Take int
		Live bool
	}
	Process map[string]orderModelProcess
	Stream  []struct{ Copy orderModelCopy }
	Faults  int
	Stops   int
}

func readOrderModel(state modelreplay.State) (orderModelState, error) {
	fields := map[string]any{}
	for name, value := range state.Vars {
		fields[name[strings.LastIndex(name, ":")+1:]] = plainModelValue(value)
	}
	var read orderModelState
	encoded, err := json.Marshal(fields)
	if err != nil {
		return read, err
	}
	err = json.Unmarshal(encoded, &read)
	return read, err
}

func plainModelValue(value modelreplay.Value) any {
	all := func(items []modelreplay.Value) []any {
		plain := make([]any, len(items))
		for i, item := range items {
			plain[i] = plainModelValue(item)
		}
		return plain
	}
	switch value := value.(type) {
	case modelreplay.Record:
		plain := map[string]any{}
		for name, field := range value {
			plain[name] = plainModelValue(field)
		}
		return plain
	case modelreplay.Map:
		plain := map[string]any{}
		for _, entry := range value {
			plain[fmt.Sprint(entry.Key)] = plainModelValue(entry.Value)
		}
		return plain
	case modelreplay.Set:
		return all(value)
	case modelreplay.List:
		return all(value)
	case *big.Int:
		return json.Number(value.String())
	}
	return value
}

func sameEvents(a, b []int) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

type orderModelSend struct {
	items   []bus.BatchItem
	batch   bool
	answers []chan error
	outcome chan bus.BatchOutcome

	mu    sync.Mutex
	given int
}

func (s *orderModelSend) cover(count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for range count {
		s.answers[s.given] <- nil
		s.given++
	}
	if s.given == len(s.items) {
		s.outcome <- bus.BatchOutcome{Sent: len(s.items), Stored: len(s.items)}
	}
}

func (s *orderModelSend) heard() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !slices.ContainsFunc(s.answers, func(answer chan error) bool { return len(answer) != 0 })
}

func (s *orderModelSend) end(sent int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.given == len(s.items) {
		return
	}
	outcome := bus.BatchOutcome{Sent: sent, Stored: s.given, Err: err}
	for ; s.given < len(s.items); s.given++ {
		answer := err
		if s.batch {
			answer = bus.BatchItemAnswer(s.given, outcome)
		}
		s.answers[s.given] <- answer
	}
	s.outcome <- outcome
}

type orderModelPublisher struct {
	publishOnly
	handed chan *orderModelSend
	start  time.Time
	slept  atomic.Bool

	mu   sync.Mutex
	sent []*orderModelSend
}

func (p *orderModelPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return orderModelWindow{orderModelPublisher: p, deadline: deadline}
}

type orderModelWindow struct {
	*orderModelPublisher
	deadline func() time.Time
}

func (w orderModelWindow) passed() bool {
	now := w.start
	if w.slept.Load() {
		now = now.Add(publisherHoldOptions.TTL)
	}
	return w.deadline != nil && !now.Before(w.deadline())
}

func (w orderModelWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("%w: %w", bus.ErrUnsent, bus.ErrWindowDeadline))
	}
	return w.orderModelPublisher.PublishAsync(item)
}

func (w orderModelWindow) PublishBatchAsync(ctx context.Context, items []bus.BatchItem) bus.BatchSends {
	if w.passed() {
		outcome := make(chan bus.BatchOutcome, 1)
		outcome <- bus.BatchOutcome{Err: bus.ErrWindowDeadline}
		return envoybustest.FanOutBatch(len(items), outcome)
	}
	return w.orderModelPublisher.PublishBatchAsync(ctx, items)
}

func (p *orderModelPublisher) hand(items []bus.BatchItem, batch bool) *orderModelSend {
	send := &orderModelSend{items: slices.Clone(items), batch: batch, outcome: make(chan bus.BatchOutcome, 1)}
	for range items {
		send.answers = append(send.answers, make(chan error, 1))
	}
	p.mu.Lock()
	p.sent = append(p.sent, send)
	p.mu.Unlock()
	p.handed <- send
	return send
}

func (p *orderModelPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.hand([]bus.BatchItem{{Subject: item.Topic, Item: item, MsgID: bus.StoredMsgID(item)}}, false).answers[0]
}

func (p *orderModelPublisher) PublishBatchAsync(_ context.Context, items []bus.BatchItem) bus.BatchSends {
	send := p.hand(items, true)
	sends := bus.BatchSends{Outcome: send.outcome}
	for _, answer := range send.answers {
		sends.Answers = append(sends.Answers, answer)
	}
	return sends
}

func (p *orderModelPublisher) Stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, send := range p.sent {
		send.end(len(send.items), bus.ErrWindowStopped)
	}
}

type orderModelRecords struct {
	dead    atomic.Bool
	reached chan struct{}
	goOn    chan bool
}

func (r *orderModelRecords) gate(ctx context.Context, records bool) context.Context {
	if !r.dead.Load() {
		if !records {
			return ctx
		}
		r.reached <- struct{}{}
		if <-r.goOn {
			return ctx
		}
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	return ended
}

func (r *orderModelRecords) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.gate(ctx, strings.Contains(data.SQL, batchRecord))
}

func (r *orderModelRecords) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *orderModelRecords) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return r.gate(ctx, slices.ContainsFunc(data.Batch.QueuedQueries, func(query *pgx.QueuedQuery) bool {
		return strings.Contains(query.SQL, batchRecord)
	}))
}

func (r *orderModelRecords) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *orderModelRecords) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

type orderModelPass struct {
	result batchResult
	err    error
}

type orderModelOutbox struct {
	box       *Outbox
	publisher *orderModelPublisher
	records   *orderModelRecords
	hold      *duty.Hold
	flights   map[string]*orderModelSend
	failed    map[int]time.Time
	pass      chan orderModelPass
	stop      context.CancelFunc
	recording bool
}

type orderModelReplay struct {
	t         *testing.T
	database  *store.Store
	mode      string
	recorded  bool
	broker    *events.Broker
	open      pgx.Tx
	ids       map[int]int64
	events    map[int]model.Event
	messages  map[string]orderModelCopy
	copies    map[orderModelCopy]string
	modes     map[orderModelCopy]uint8
	processes map[string]*orderModelOutbox
	landing   map[orderModelCopy]bool
	released  bool
	dead      []*duty.Hold
	row       pgx.Tx
	taken     chan *duty.Hold
	last      *orderModelState
	seen      map[string]int
}

func newOrderModelReplay(t *testing.T, seen map[string]int, mode string, recorded bool) *orderModelReplay {
	broker := events.NewBroker()
	if recorded {
		broker = broker.RecordRecipients()
	}
	r := &orderModelReplay{
		t: t, database: storetest.Open(t), broker: broker, mode: mode, recorded: recorded, seen: seen,
		ids: map[int]int64{}, events: map[int]model.Event{}, messages: map[string]orderModelCopy{}, copies: map[orderModelCopy]string{},
		processes: map[string]*orderModelOutbox{}, landing: map[orderModelCopy]bool{}, modes: map[orderModelCopy]uint8{},
	}
	if _, err := r.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	deliveryWriteActivate(t, r.database, mode)
	return r
}

func (r *orderModelReplay) newOutbox() *orderModelOutbox {
	start := time.Now()
	p := &orderModelOutbox{
		publisher: &orderModelPublisher{handed: make(chan *orderModelSend, 100), start: start},
		records:   &orderModelRecords{reached: make(chan struct{}, 1), goOn: make(chan bool, 1)},
		flights:   map[string]*orderModelSend{},
	}
	p.box = New(Deps{Store: tracedStore(r.t, r.database, p.records), Publisher: p.publisher, Broker: r.broker})
	p.box.holdClock = clocktest.New(start)
	return p
}

func (r *orderModelReplay) close() {
	for _, p := range r.processes {
		r.kill(p)
	}
	for _, tx := range []pgx.Tx{r.open, r.row} {
		if tx != nil {
			_ = tx.Rollback(context.Background())
		}
	}
	if r.taken != nil {
		if hold := testwait.Receive(r.t, "the take that still waited", r.taken); hold != nil {
			r.dead = append(r.dead, hold)
		}
	}
	for _, hold := range r.dead {
		_ = hold.Release(context.Background())
	}
}

func (r *orderModelReplay) step(state modelreplay.State) error {
	now, err := readOrderModel(state)
	if err != nil {
		return err
	}
	if r.last == nil {
		err = r.begin(now)
	} else {
		err = r.apply(*r.last, now)
	}
	if err != nil {
		return err
	}
	r.last = &now
	return r.compare(now)
}

func (r *orderModelReplay) begin(now orderModelState) error {
	for name, process := range now.Process {
		p := r.newOutbox()
		r.processes[name] = p
		if process.Take == 0 {
			continue
		}
		if err := r.take(p); err != nil {
			return err
		}
		if end := p.box.readPriorSends(r.t.Context()); end != "" {
			return fmt.Errorf("%s's read of the highest event ended %q", name, end)
		}
	}
	return r.insert(now.Rows.Next)
}

func (r *orderModelReplay) insert(event int) error {
	payload := model.SubscriptionRemovedEventPayload{}
	if event >= 2 {
		payload.SessionID = orderModelSession
	}
	tx, err := r.database.Pool.Begin(r.t.Context())
	if err != nil {
		return err
	}
	r.open = tx
	return store.RunWrite(r.t.Context(), tx, func(batch *store.WriteBatch) error {
		return r.broker.QueueAppend(batch, model.Event{
			ProjectKey: new("TT"), Project: "TT", Type: "subscription.removed", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
		}, func(written model.Event) {
			r.ids[event], r.events[event] = written.ID, written
		})
	})
}

func (r *orderModelReplay) apply(was, now orderModelState) error {
	if now.Rows.Next != was.Rows.Next {
		end := r.open.Commit
		if len(now.Rows.Committed) == len(was.Rows.Committed) {
			end = r.open.Rollback
			r.seen["a transaction rolled back"]++
		}
		r.open = nil
		if err := end(r.t.Context()); err != nil {
			return err
		}
		if slices.Contains(now.Rows.Committed, was.Rows.Next) {
			var recorded bool
			if err := r.database.Pool.QueryRow(r.t.Context(), `
				select exists (select from event_recipients_written where event_id = $1)
			`, r.ids[was.Rows.Next]).Scan(&recorded); err != nil {
				return err
			}
			if recorded != r.recorded {
				return fmt.Errorf("the commit of event %d recorded its recipients: %t, want %t", was.Rows.Next, recorded, r.recorded)
			}
		}
		if now.Rows.Next <= orderModelEvents {
			if err := r.insert(now.Rows.Next); err != nil {
				return err
			}
		}
	}
	if was.Hold.Live && now.Hold != was.Hold && now.Stops == was.Stops {
		for name, process := range was.Process {
			if process.Take != was.Hold.Take {
				continue
			}
			r.processes[name].publisher.slept.Store(true)
			if !process.Busy {
				r.seen["a hold lost between two passes"]++
			}
		}
		if err := r.lapse(); err != nil {
			return err
		}
	}
	if len(was.Rows.Later) != 0 && len(now.Rows.Later) == 0 && reflect.DeepEqual(was.Process, now.Process) {
		if err := r.schedule(`now() - interval '1 hour' where published_at is null and next_attempt_at is not null`); err != nil {
			return err
		}
	}
	if len(now.Stream) > len(was.Stream) && reflect.DeepEqual(was.Process, now.Process) && r.landing[now.Stream[len(now.Stream)-1].Copy] {
		r.seen["a copy that landed after its process stopped"]++
	}
	for _, name := range slices.Sorted(maps.Keys(now.Process)) {
		if reflect.DeepEqual(was.Process[name], now.Process[name]) {
			continue
		}
		if err := r.advance(name, was, now); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func (r *orderModelReplay) schedule(at string, args ...any) error {
	_, err := r.database.Pool.Exec(r.t.Context(), `update `+deliveryWriteRelation(r.mode)+` set next_attempt_at = `+at, args...)
	return err
}

func (r *orderModelReplay) advance(name string, before, after orderModelState) error {
	p, was, now := r.processes[name], before.Process[name], after.Process[name]
	faulty := after.Faults < before.Faults
	holds := before.Hold.Live && was.Take == before.Hold.Take
	switch {
	case after.Stops < before.Stops:
		if err := r.shutDown(p, was, holds, after); err != nil {
			return err
		}
		r.processes[name] = r.newOutbox()
		return nil
	case faulty && was.Take != 0 && now.Take == 0:
		if was.Busy {
			r.seen["a process killed in a pass"]++
		} else {
			r.seen["a process killed between two passes"]++
		}
		r.kill(p)
		r.processes[name] = r.newOutbox()
		return nil
	case was.Busy && now.Busy:
		if err := r.answer(p, was, now, faulty); err != nil {
			return err
		}
	case was.Busy:
		return r.record(p, was.Fenced, faulty, holds)
	case now.Busy:
		r.read(p)
	case now.Waits:
		return r.wait(p)
	case was.Waits:
		p.hold = testwait.Receive(r.t, "the take that waited", r.taken)
		r.taken = nil
		if p.hold == nil {
			return errors.New("the take that waited did not take the lapsed hold")
		}
		r.seen["a take that waited"]++
		return r.keepHold()
	case now.Take != was.Take:
		if err := r.giveUp(p); err != nil {
			return err
		}
		return r.take(p)
	default:
		if end := p.box.readPriorSends(r.t.Context()); end != "" {
			return fmt.Errorf("the read of the highest event ended %q", end)
		}
		return nil
	}
	return r.expect(p, now)
}

func (r *orderModelReplay) take(p *orderModelOutbox) error {
	p.publisher.slept.Store(false)
	if p.hold, _ = p.box.tryHold(r.t.Context()); p.hold == nil {
		return errors.New("the outbox did not take the free hold")
	}
	if r.released {
		r.seen["a take at once after a stop"]++
		r.released = false
	}
	return r.keepHold()
}

func (r *orderModelReplay) keepHold() error {
	_, err := r.database.Pool.Exec(r.t.Context(), `update duty_holds set expires_at = now() + interval '1 hour' where name = $1`, publisherHold)
	return err
}

func (r *orderModelReplay) giveUp(p *orderModelOutbox) error {
	if p.hold == nil {
		return nil
	}
	r.read(p)
	select {
	case send := <-p.publisher.handed:
		return fmt.Errorf("the outbox sent %d messages under a hold that is gone", len(send.items))
	case pass := <-p.pass:
		p.pass = nil
		p.stop()
		if pass.err != nil {
			return fmt.Errorf("the read under a hold that is gone: %w", pass.err)
		}
	}
	hold := p.hold
	p.hold = nil
	return hold.Release(r.t.Context())
}

func (r *orderModelReplay) wait(p *orderModelOutbox) error {
	if err := r.giveUp(p); err != nil {
		return err
	}
	tx, err := r.database.Pool.Begin(r.t.Context())
	if err != nil {
		return err
	}
	r.row = tx
	var locker uint32
	if err := tx.QueryRow(r.t.Context(), `select pg_backend_pid() from duty_holds where name = $1 for update`, publisherHold).Scan(&locker); err != nil {
		return fmt.Errorf("lock the hold's row: %w", err)
	}
	p.publisher.slept.Store(false)
	taken := make(chan *duty.Hold, 1)
	r.taken = taken
	go func() {
		hold, _ := p.box.tryHold(r.t.Context())
		taken <- hold
	}()
	waitFor(r.t, "the take waiting on the hold's row", func() bool {
		var waiting bool
		if err := r.database.Pool.QueryRow(r.t.Context(), `
			select exists (select from pg_stat_activity where `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))
		`, locker).Scan(&waiting); err != nil {
			r.t.Fatal(err)
		}
		return waiting
	})
	return nil
}

func (r *orderModelReplay) lapse() error {
	const ended = `update duty_holds set expires_at = now() - interval '1 hour' where name = $1`
	if r.row == nil {
		_, err := r.database.Pool.Exec(r.t.Context(), ended, publisherHold)
		return err
	}
	tx := r.row
	r.row = nil
	if _, err := tx.Exec(r.t.Context(), ended, publisherHold); err != nil {
		return err
	}
	return tx.Commit(r.t.Context())
}

func (r *orderModelReplay) read(p *orderModelOutbox) {
	ctx, stop := context.WithCancel(r.t.Context())
	deps, hold := p.box.deps, p.hold
	deps.take = hold.TakeID()
	pass := make(chan orderModelPass, 1)
	p.pass, p.stop = pass, stop
	p.failed = map[int]time.Time{}
	go func() {
		result, err := scanBatch(ctx, deps, hold, p.box.instance)
		pass <- orderModelPass{result: result, err: err}
	}()
}

func (r *orderModelReplay) answer(p *orderModelOutbox, was, now orderModelProcess, faulty bool) error {
	for to, flight := range was.Out {
		send := p.flights[to]
		if send == nil {
			continue
		}
		var rest []int
		for _, event := range flight.Events {
			if !slices.Contains(now.Has, orderModelCopy{Event: event, To: to}) {
				rest = append(rest, event)
			}
		}
		if len(rest) < len(flight.Events) {
			send.cover(1)
			waitFor(r.t, "the pass to read the stream's answer", send.heard)
		}
		if len(rest) > 0 && now.Out[to].Batch == flight.Batch && sameEvents(now.Out[to].Events, rest) {
			continue
		}
		delete(p.flights, to)
		if len(rest) == 0 {
			continue
		}
		sent := len(send.items)
		if flight.Batch && len(flight.Arrived) == 0 {
			sent = 1
		}
		first := slices.Min(rest)
		var failedAt time.Time
		if err := r.database.Pool.QueryRow(r.t.Context(), `select clock_timestamp()`).Scan(&failedAt); err != nil {
			return err
		}
		switch {
		case flight.Batch && slices.Contains(now.Alone, orderModelCopy{Event: first, To: to}):
			r.seen["a batch stopped"]++
			send.end(sent, &bus.BatchStopError{Cause: errors.New("a message of the batch is missing")})
		case flight.Batch && flight.Open && !faulty:
			r.seen["a batch that met the hold's deadline"]++
			send.end(max(1, len(flight.Arrived)), bus.ErrWindowDeadline)
		case !flight.Batch && flight.Open && !faulty:
			r.seen["a single publish refused beside an uncommitted copy"]++
			p.failed[first] = failedAt
			send.end(sent, errors.New("the stream still has this message id in process"))
		default:
			r.seen["a send with no answer"]++
			p.failed[first] = failedAt
			send.end(sent, bus.ErrNotAcknowledged)
		}
	}
	return nil
}

func (r *orderModelReplay) expect(p *orderModelOutbox, now orderModelProcess) error {
	want := map[string]orderModelFlight{}
	for to, flight := range now.Out {
		if len(flight.Events) != 0 && p.flights[to] == nil {
			want[to] = flight
		}
	}
	for len(want) > 0 {
		send := testwait.Receive(r.t, fmt.Sprintf("the sends %v", want), p.publisher.handed)
		to, sent, err := r.name(send)
		if err != nil {
			return err
		}
		flight, ok := want[to]
		if !ok || send.batch != flight.Batch || !sameEvents(sent, flight.Events) {
			return fmt.Errorf("the outbox handed off events %v to the %s, as a batch: %t; want %+v", sent, to, send.batch, want)
		}
		if send.batch {
			r.seen["a batch to the "+to]++
		}
		delete(want, to)
		p.flights[to] = send
	}
	if now.finished() && !now.Fenced {
		testwait.Receive(r.t, "the pass's record", p.records.reached)
		p.recording = true
	}
	return nil
}

func (r *orderModelReplay) name(send *orderModelSend) (string, []int, error) {
	var to string
	var sent []int
	for _, message := range send.items {
		item, id, held := message.Item, message.MsgID, orderModelCopy{}
		switch {
		case message.Subject == contracts.LegacyAgentSubject(orderModelSession):
			held.To = orderModelSessionDest
		case message.Subject == "notifications.dispatch.project.TT.subscription.removed":
			held.To = orderModelTopic
		default:
			return "", nil, fmt.Errorf("the replay has no destination for subject %q", message.Subject)
		}
		for event, written := range r.events {
			if item.SourceEventID == fmt.Sprint(written.ID) {
				held.Event = event
			}
		}
		written, ok := r.events[held.Event]
		if !ok {
			return "", nil, fmt.Errorf("the envelope names unknown event %q", item.SourceEventID)
		}
		var payload model.Event
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			return "", nil, fmt.Errorf("decode event %d's payload: %w", held.Event, err)
		}
		if payload.ID != written.ID || payload.Seq != written.Seq || payload.Project != written.Project ||
			payload.Type != written.Type || item.EventID != events.EnvelopeEventID(written.ID) {
			return "", nil, fmt.Errorf("event %d carries id=%d owner=%q seq=%d type=%q envelope=%q; want %+v",
				held.Event, payload.ID, payload.Project, payload.Seq, payload.Type, item.EventID, written)
		}
		if known, ok := r.messages[id]; id == "" || ok && known != held {
			return "", nil, fmt.Errorf("copy %+v goes under the message id %q of copy %+v", held, id, known)
		}
		if known, ok := r.copies[held]; ok && known != id {
			return "", nil, fmt.Errorf("copy %+v goes under the message ids %q and %q", held, known, id)
		}
		mode := uint8(1)
		if send.batch {
			mode = 2
		}
		if r.modes[held] != 3 && r.modes[held]|mode == 3 {
			r.seen["one stored message id across a batch and a single retry"]++
		}
		r.modes[held] |= mode
		r.messages[id], r.copies[held] = held, id
		if len(sent) != 0 && (held.To != to || held.Event <= sent[len(sent)-1]) {
			return "", nil, fmt.Errorf("a batch to the %s holds %+v after event %d", to, held, sent[len(sent)-1])
		}
		to, sent = held.To, append(sent, held.Event)
	}
	return to, sent, nil
}

func (r *orderModelReplay) record(p *orderModelOutbox, fenced, fails, holds bool) error {
	var began time.Time
	if err := r.database.Pool.QueryRow(r.t.Context(), `select clock_timestamp()`).Scan(&began); err != nil {
		return err
	}
	p.recording = false
	if !fenced {
		p.records.goOn <- !fails
	}
	pass := testwait.Receive(r.t, "the pass to return", p.pass)
	p.pass = nil
	p.stop()
	if fails {
		r.seen["a record that failed"]++
		if pass.err == nil {
			return errors.New("the pass whose record failed returned no error")
		}
		return nil
	}
	if pass.err != nil || pass.result.fenced == holds {
		return fmt.Errorf("the pass came to %+v, %v; its take has the hold: %t", pass.result, pass.err, holds)
	}
	if !holds {
		if fenced {
			r.seen["a pass that met the hold's deadline and recorded nothing"]++
		} else {
			r.seen["a record after the hold was lost"]++
		}
		hold := p.hold
		p.hold = nil
		return hold.Release(r.t.Context())
	}
	r.seen["a record in the "+r.mode+" mode"]++
	if r.recorded {
		r.seen["a record of recipients that their commit recorded"]++
	} else {
		r.seen["a record of recipients that the pass looked up"]++
	}
	return r.schedule(`now() + interval '1 hour' where published_at is null and next_attempt_at >= $1`, began.Add(retry.BaseDelay))
}

func (r *orderModelReplay) shutDown(p *orderModelOutbox, was orderModelProcess, holds bool, after orderModelState) error {
	if p.pass == nil {
		r.seen["a process stopped between two passes"]++
	} else {
		r.seen["a process stopped in a pass"]++
		if err := r.stopPass(p, was, holds, after); err != nil {
			return err
		}
	}
	r.released = r.released || holds
	hold := p.hold
	p.hold = nil
	return hold.Release(r.t.Context())
}

func (r *orderModelReplay) stopPass(p *orderModelOutbox, was orderModelProcess, holds bool, after orderModelState) error {
	p.stop()
	if !was.Fenced {
		if !p.recording {
			testwait.Receive(r.t, "the stopped pass's record", p.records.reached)
		}
		p.records.goOn <- true
	}
	pass := testwait.Receive(r.t, "the stopped pass to return", p.pass)
	p.pass = nil
	if pass.err != nil || pass.result.fenced == holds {
		return fmt.Errorf("the stopped pass came to %+v, %v; its take has the hold: %t", pass.result, pass.err, holds)
	}
	select {
	case send := <-p.publisher.handed:
		return fmt.Errorf("the stopped pass handed off %d more messages", len(send.items))
	default:
	}
	open := map[int]bool{}
	for _, to := range []string{orderModelTopic, orderModelSessionDest} {
		for _, event := range slices.Concat(was.Todo[to], was.Out[to].Events) {
			open[event] = true
		}
		for _, event := range was.Out[to].Events {
			if !slices.Contains(was.Out[to].Arrived, event) {
				r.landing[orderModelCopy{Event: event, To: to}] = true
			}
		}
	}
	if !holds {
		return nil
	}
	for _, event := range was.Due {
		if slices.Contains(after.Rows.Marked, event) {
			continue
		}
		var nextAttempt *time.Time
		var recordedAt time.Time
		var attempts int
		var failure string
		if err := r.database.Pool.QueryRow(r.t.Context(), `
			select next_attempt_at, clock_timestamp(), attempt_count, coalesce(publish_error, '') from event_delivery where id = $1
		`, r.ids[event]).Scan(&nextAttempt, &recordedAt, &attempts, &failure); err != nil {
			return err
		}
		if open[event] {
			if nextAttempt != nil {
				return fmt.Errorf("event %d, cut off by the stop, has next_attempt_at %v; want it due at once", event, nextAttempt)
			}
			r.seen["a send cut off by a stop due at once"]++
			continue
		}
		if failedAt, failed := p.failed[event]; failed {
			if nextAttempt == nil || nextAttempt.Before(failedAt.Add(time.Second)) || nextAttempt.After(recordedAt.Add(5*time.Minute)) || attempts == 0 || failure == "" {
				return fmt.Errorf("event %d failed before the stop: next_attempt_at %v, attempts %d, error %q; want a stored backoff from 1 second to 5 minutes and a recorded failure",
					event, nextAttempt, attempts, failure)
			}
			r.seen["a failed send backed off before a stop"]++
		}
	}
	for _, event := range was.Due {
		if open[event] || slices.Contains(after.Rows.Marked, event) {
			continue
		}
		if err := r.schedule(`case when $2::boolean then now() + interval '1 hour' end where id = $1`,
			r.ids[event], slices.Contains(after.Rows.Later, event)); err != nil {
			return err
		}
	}
	return nil
}

func (r *orderModelReplay) kill(p *orderModelOutbox) {
	p.records.dead.Store(true)
	if p.pass != nil {
		p.stop()
		if p.recording {
			p.records.goOn <- false
		}
		testwait.Receive(r.t, "the killed process's pass to return", p.pass)
		p.pass = nil
	}
	if p.hold != nil {
		r.dead = append(r.dead, p.hold)
		p.hold = nil
	}
}

func (r *orderModelReplay) compare(now orderModelState) error {
	for _, message := range now.Stream {
		held := message.Copy
		if _, ok := r.copies[held]; !ok {
			return fmt.Errorf("the model's stream holds %+v, which the outbox never handed off", held)
		}
	}
	for name, p := range r.processes {
		select {
		case send := <-p.publisher.handed:
			return fmt.Errorf("%s handed off %d messages that the model does not send", name, len(send.items))
		default:
		}
		process := now.Process[name]
		if process.Take == 0 || process.Busy || process.Through < 0 {
			continue
		}
		for _, event := range now.Rows.Committed {
			want := event <= process.Through || slices.Contains(process.Sent, event)
			if got := p.box.deps.prior.mayInclude(r.ids[event]); got != want {
				return fmt.Errorf("%s counts event %d as sent before: %t, want %t", name, event, got, want)
			}
			if written := r.events[event]; written.Seq <= 0 || written.ID == 0 || written.Project != "TT" {
				return fmt.Errorf("event %d has no distinct global id, owner and sequence: %+v", event, written)
			}
		}
	}
	for event := 1; event < now.Rows.Next; event++ {
		if err := r.compareRow(now, event); err != nil {
			return err
		}
	}
	return nil
}

func (r *orderModelReplay) compareRow(now orderModelState, event int) error {
	var marked, later bool
	var destinations []string
	err := r.database.Pool.QueryRow(r.t.Context(), `
		select published_at is not null, coalesce(next_attempt_at > now(), false), published_destinations from event_delivery where id = $1
	`, r.ids[event]).Scan(&marked, &later, &destinations)
	if !slices.Contains(now.Rows.Committed, event) {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("event %d, rolled back in the model, reads %v", event, err)
	}
	if err != nil {
		return err
	}
	if marked != slices.Contains(now.Rows.Marked, event) || later != slices.Contains(now.Rows.Later, event) {
		return fmt.Errorf("event %d is marked: %t, waits: %t; the model's rows are %+v", event, marked, later, now.Rows)
	}
	for _, to := range []string{orderModelTopic, orderModelSessionDest} {
		got := slices.ContainsFunc(destinations, func(subject string) bool {
			return (subject == contracts.LegacyAgentSubject(orderModelSession)) == (to == orderModelSessionDest)
		})
		if got != slices.Contains(now.Rows.Got, orderModelCopy{Event: event, To: to}) {
			return fmt.Errorf("event %d records %v; the model's rows are %+v", event, destinations, now.Rows)
		}
	}
	return nil
}

func modelTraces(t *testing.T, runs []modelreplay.RunOptions) map[string][]modelreplay.Trace {
	t.Helper()
	if names, archived := os.LookupEnv(modelreplay.TraceArchivesEnv); archived {
		var built, named []string
		for _, name := range strings.Fields(names) {
			built = append(built, strings.TrimSuffix(path.Base(name), ".tar"))
		}
		for _, run := range runs {
			named = append(named, run.Module)
		}
		slices.Sort(built)
		slices.Sort(named)
		if !slices.Equal(built, named) {
			t.Fatalf("%s holds the runs %q, and the test names %q", modelreplay.TraceArchivesEnv, built, named)
		}
	}
	quint, traces := modelreplay.Quint(t), map[string][]modelreplay.Trace{}
	var mu sync.Mutex
	if !t.Run("traces", func(t *testing.T) {
		for _, run := range runs {
			t.Run(run.Module, func(t *testing.T) {
				t.Parallel()
				got := quint.Run(t, run)
				mu.Lock()
				defer mu.Unlock()
				traces[run.Module] = got
			})
		}
	}) {
		t.FailNow()
	}
	return traces
}

// TestTheOutboxKeepsTheModelsPublishOrder replays traces of the publish order's model against the
// outbox's own take, read, sends and record on a real Postgres. The stream is a stand-in that gives
// the model's answers. The outbox must hand off what the model hands off, alone or in one batch,
// and leave the rows and its memory of what it sent as the model has them. Each replay has a database
// of its own, so that they can run side by side.
func TestTheOutboxKeepsTheModelsPublishOrder(t *testing.T) {
	t.Parallel()
	var runs []modelreplay.RunOptions
	for _, run := range []struct {
		module, seed string
		traces       int
	}{
		{module: "publish_order_replay", seed: "0x7177", traces: 30},
		{module: "publish_order_session_replay", seed: "0x7178", traces: 10},
		{module: "publish_order_fault_replay", seed: "0x7179", traces: 3},
		{module: "publish_order_stop_replay", seed: "0x717a", traces: 3},
		{module: "publish_order_deadline_replay", seed: "0x717e", traces: 3},
	} {
		runs = append(runs, modelreplay.RunOptions{
			Main:   "packages/envoy/internal/dispatch/outbox/publishorder/publish_order.qnt",
			Module: run.module, Seed: run.seed, Traces: run.traces, Samples: run.traces, Steps: 50,
		})
	}
	traces, seen := modelTraces(t, runs), map[string]int{}
	var mu sync.Mutex
	for _, run := range runs {
		if !t.Run(run.Module, func(t *testing.T) {
			for index, trace := range traces[run.Module] {
				t.Run(trace.Name, func(t *testing.T) {
					t.Parallel()
					modes, held := deliveryWriteModes(), map[string]int{}
					replay := newOrderModelReplay(t, held, modes[index%len(modes)], index/len(modes)%2 == 0)
					defer replay.close()
					modelreplay.Replay(t, trace, replay.step)
					mu.Lock()
					defer mu.Unlock()
					for behaviour, count := range held {
						seen[behaviour] += count
					}
				})
			}
		}) {
			return
		}
	}
	t.Logf("the traces held %v", seen)
	for _, behaviour := range []string{
		"a batch to the topic", "a batch to the session", "a batch stopped", "a send with no answer",
		"a single publish refused beside an uncommitted copy", "a take that waited", "a hold lost between two passes",
		"a record after the hold was lost", "a record that failed", "a process killed in a pass",
		"a process killed between two passes", "a transaction rolled back", "a process stopped between two passes",
		"a process stopped in a pass", "a take at once after a stop", "a copy that landed after its process stopped",
		"a failed send backed off before a stop", "a send cut off by a stop due at once",
		"one stored message id across a batch and a single retry",
		"a batch that met the hold's deadline", "a pass that met the hold's deadline and recorded nothing",
		"a record in the compatibility mode", "a record in the state-only mode",
		"a record of recipients that their commit recorded", "a record of recipients that the pass looked up",
	} {
		if seen[behaviour] == 0 {
			t.Errorf("no trace held %s, so this run says nothing about it", behaviour)
		}
	}
}
