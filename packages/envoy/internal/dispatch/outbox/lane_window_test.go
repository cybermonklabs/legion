package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type laneBatchCall struct {
	items      []bus.BatchItem
	outcome    bus.BatchOutcome
	answered   bool
	overlapped bool
}

type lanePreflight struct {
	items    []bus.BatchItem
	refusals []error
}

// laneRecordingPublisher records each batch with its outcome, since a stored message keeps no
// batch header, and each one-at-a-time send, around a real client's windows.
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
	// firstGate holds the first batch's outcome and answers back from the outbox, so the test
	// reads the stream before the lane sends again.
	firstGate chan struct{}
	release   sync.Once
	stopped   chan struct{}
	stopOnce  sync.Once
}

func (p *laneRecordingPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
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
	bus.Sender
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

func (s laneRecordingSender) BatchRefusals(items []bus.BatchItem) ([]error, error) {
	refusals, window := s.Sender.BatchRefusals(items)
	s.publisher.mu.Lock()
	s.publisher.preflightOverlap = s.publisher.preflightOverlap || s.publisher.batchActive != 0
	s.publisher.preflights = append(s.publisher.preflights, lanePreflight{items: slices.Clone(items), refusals: slices.Clone(refusals)})
	s.publisher.mu.Unlock()
	return refusals, window
}

func (s laneRecordingSender) PublishBatchAsync(ctx context.Context, items []bus.BatchItem) bus.BatchSends {
	p := s.publisher
	copied := slices.Clone(items)
	p.mu.Lock()
	overlapped := p.plainActive != 0 || p.batchActive != 0
	for _, previous := range p.calls {
		overlapped = overlapped || !previous.answered
	}
	index := len(p.calls)
	p.calls = append(p.calls, laneBatchCall{items: copied, overlapped: overlapped})
	p.batchActive++
	gated := index == 0 && p.firstGate != nil
	p.mu.Unlock()
	acted := make(chan struct{})
	sends := relayBatch(s.Sender.PublishBatchAsync(ctx, items), func(outcome bus.BatchOutcome) {
		at := time.Now()
		p.mu.Lock()
		p.calls[index].outcome, p.calls[index].answered = outcome, true
		for _, item := range copied[:min(max(outcome.Stored, 0), len(copied))] {
			p.accepted(item.Item, at)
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
	return bus.BatchSends{Answers: answers, Outcome: sends.Outcome}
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

func (s laneRecordingSender) PublishAsync(item contracts.Envelope) <-chan error {
	return s.plain(item, func() <-chan error { return s.Sender.PublishAsync(item) })
}

func (s laneRecordingSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	item.Topic = subject
	return s.plain(item, func() <-chan error { return s.Sender.PublishStoredAsync(subject, item, msgID) })
}

func (s laneRecordingSender) Request(subject string, item contracts.Envelope, options bus.RequestOptions) <-chan error {
	s.publisher.mu.Lock()
	s.publisher.requests = append(s.publisher.requests, item)
	s.publisher.mu.Unlock()
	return s.Sender.Request(subject, item, options)
}

type laneScene struct {
	url       string
	conn      *natsgo.Conn
	proxy     *testnats.Proxy
	client    *bus.Client
	database  *store.Store
	broker    *events.Broker
	publisher *laneRecordingPublisher
	outbox    *Outbox
	registry  *metrics.Registry
}

func newLaneScene(t *testing.T, options ...bus.ConnectOption) *laneScene {
	t.Helper()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	bustest.SetStreamAllowsBatches(t, conn, true)
	return laneSceneOn(t, url, conn, testnats.StartProxy(t, url), options...)
}

func laneSceneOn(t *testing.T, url string, conn *natsgo.Conn, proxy *testnats.Proxy, options ...bus.ConnectOption) *laneScene {
	t.Helper()
	client, err := bus.Connect([]string{proxy.URL()}, options...)
	if err != nil {
		t.Fatalf("connect the lane's publisher: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	publisher := &laneRecordingPublisher{Publisher: client}
	box := wiredOutbox(t, database, client, publisher, broker)
	box.deps.LaneWindow = 200
	registry := metrics.New()
	box.deps.Windows = registry.NewCounter("envoy_dispatch_outbox_windows_total", "Lane runs by outcome")
	box.deps.PublishFailures = registry.NewCounter("envoy_dispatch_outbox_publish_failures_total", "Unreached destinations by reason")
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
			Payload: model.Message{ID: fmt.Sprintf("lane-message-%03d", number), IssueKey: new("T-1"), Body: body},
		}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

type laneScan struct {
	done chan struct{}
	end  scanEnd
}

// scan runs one pass with no Run around it, so nothing but the pass itself can send the lane's
// rest before the test reads the stream.
func (s *laneScene) scan(t *testing.T) *laneScan {
	t.Helper()
	return s.scanUntil(t.Context())
}

func (s *laneScene) scanUntil(ctx context.Context) *laneScan {
	run := &laneScan{done: make(chan struct{})}
	go func() {
		run.end = s.outbox.scan(ctx, unfenced{})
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

func (s *laneScene) firstBatch(t *testing.T, run *laneScan) laneBatchCall {
	t.Helper()
	return testwait.Until(t, "the first fast batch's outcome", func() (laneBatchCall, bool) {
		calls, _ := s.publisher.snapshot()
		if len(calls) != 0 && calls[0].answered {
			return calls[0], true
		}
		select {
		case <-run.done:
			t.Fatalf("the pass ended %+v with no fast batch answered; batches %+v", run.end, calls)
		default:
		}
		return laneBatchCall{}, false
	})
}

func laneSubjects() []string {
	return []string{
		contracts.LegacyDispatchIssueSubject("T-1", "message.created"),
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"),
	}
}

func (s *laneScene) assertStored(t *testing.T, written []model.Event, holder string) {
	t.Helper()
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
	if holder != "" {
		subject := contracts.LegacyAgentSubject(holder)
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[9].ID}) {
			t.Fatalf("%s holds %v, want the tenth event %d alone", subject, got, written[9].ID)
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
			if item.MsgID != "" || destinationKey(item.Item.Topic) != ownerTopicKey {
				t.Fatalf("batch %d holds %+v, want the owner's topic family alone under today's id", index, item)
			}
		}
	}
}

func (s *laneScene) requireWindowCount(t *testing.T, outcome string, want int) {
	t.Helper()
	body := failureReasons(t, s.registry)
	line := fmt.Sprintf("envoy_dispatch_outbox_windows_total{outcome=%q} %d", outcome, want)
	if !slices.Contains(strings.Split(body, "\n"), line) {
		t.Fatalf("/metrics lacks %q:\n%s", line, body)
	}
}

//nolint:paralleltest // its bounds are on time, so it runs alone (ALONE in BUILD.bazel).
func TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond(t *testing.T) {
	elapsed := map[int]time.Duration{}
	for _, count := range []int{1, 50, 200} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			scene := newLaneScene(t)
			scene.proxy.SetLatency(10 * time.Millisecond)
			atRest := restReading(t, scene.outbox)
			stop := runOn(t, scene.outbox)
			defer stop()
			atRest("the empty outbox listening and resting before the commit")
			written := scene.append(t, count, 0, 0, 0)
			committed := time.Now()
			for _, event := range written {
				scene.broker.Publish(event)
			}
			last := testwait.Until(t, "both topic sends of every committed event acknowledged", func() (time.Time, bool) {
				scene.publisher.mu.Lock()
				defer scene.publisher.mu.Unlock()
				var latest time.Time
				for _, event := range written {
					for _, subject := range laneSubjects() {
						at, ok := scene.publisher.answered[subject+"\x00"+fmt.Sprint(event.ID)]
						if !ok {
							return latest, false
						}
						if at.After(latest) {
							latest = at
						}
					}
				}
				return latest, true
			})
			elapsed[count] = last.Sub(committed)
			t.Logf("T(%d)=%s lane_window=%d rtt=10ms", count, elapsed[count], scene.outbox.deps.LaneWindow)
			waitFor(t, "the burst's events marked published", func() bool { return unpublishedCount(t, scene.database) == 0 })
			scene.assertStored(t, written, "")
			calls, _ := scene.publisher.snapshot()
			for _, call := range calls {
				t.Logf("batch: items=%d Sent=%d Stored=%d Err=%v", len(call.items), call.outcome.Sent, call.outcome.Stored, call.outcome.Err)
			}
			switch {
			case scene.outbox.deps.LaneWindow == 1 && len(calls) != 0:
				t.Fatalf("a window of 1 handed %d runs to a fast batch", len(calls))
			case scene.outbox.deps.LaneWindow == 1:
			case count == 50:
				scene.requireCovered(t, 100)
			case count == 200:
				scene.requireCovered(t, 200, 200)
			}
		})
	}
	t.Logf("T(1)=%s T(50)=%s T(200)=%s T(200)-T(50)=%s", elapsed[1], elapsed[50], elapsed[200], elapsed[200]-elapsed[50])
	if elapsed[200] > time.Second {
		t.Errorf("T(200) = %s, want at most 1s", elapsed[200])
	}
	if growth := elapsed[200] - elapsed[50]; growth >= 750*time.Millisecond {
		t.Errorf("T(200)-T(50) = %s, want less than 750ms, half of 150 round trips of 10ms", growth)
	}
}

func TestALaneWindowKeepsItsOrderThroughAFailedSend(t *testing.T) {
	t.Parallel()
	t.Run("lost answer", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
		written := scene.append(t, 20, 0, 0, 0)
		held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
		defer held.Release()
		run := scene.scan(t)
		testwait.Receive(t, "the commit's answer withheld after the stream stored all 40", held.Held())
		written = append(written, scene.append(t, 5, 20, 0, 0)...)
		first := scene.firstBatch(t, run)
		if !errors.Is(first.outcome.Err, bus.ErrNotAcknowledged) || first.outcome.Sent != 40 {
			t.Fatalf("the batch whose commit answer was lost = %+v, want 40 sent and not acknowledged", first.outcome)
		}
		run.await(t)
		if row := readRefusedRow(t, scene.database, written[0].ID); row.attempts != 1 || row.publishedAt != nil || row.nextAttempt == nil {
			t.Fatalf("the first uncovered event has %+v, want it backed off once", row)
		}
		scene.assertStored(t, written[:20], "")
		held.Release()
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
		calls, singles := scene.publisher.snapshot()
		if len(calls) != 2 || len(calls[1].items) != 10 || calls[1].outcome.Err != nil || calls[1].outcome.Stored != 10 || len(singles) != 40 || scene.publisher.plainPeak != 1 {
			t.Fatalf("batches %+v and %d one-at-a-time sends, %d outstanding at once; want the 20 events the first attempt sent one at a time and the 5 new ones as one covered batch",
				calls, len(singles), scene.publisher.plainPeak)
		}
		for index, single := range singles {
			if single.SourceEventID != fmt.Sprint(written[index/2].ID) {
				t.Fatalf("one-at-a-time send %d is of event %s, want event %d", index, single.SourceEventID, written[index/2].ID)
			}
		}
		for index, item := range calls[1].items {
			if item.Item.SourceEventID != fmt.Sprint(written[20+index/2].ID) {
				t.Fatalf("batch item %d is of event %s, want event %d", index, item.Item.SourceEventID, written[20+index/2].ID)
			}
		}
	})
	t.Run("first stored", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		written := scene.append(t, 20, 0, 0, 0)
		item, err := envelope(written[0], "", nil)
		if err != nil {
			t.Fatal(err)
		}
		forms, err := predictForms(t.Context(), scene.database.Pool, []int64{written[0].ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range laneSubjects() {
			item.Topic = subject
			if err := testwait.Receive(t, "the first event published first under its stored id", scene.client.WindowUntil(nil).PublishStoredAsync(subject, item, topicSendID(forms[written[0].ID], item))); err != nil {
				t.Fatal(err)
			}
		}
		var form *int16
		if err := scene.database.Pool.QueryRow(t.Context(), `select message_id_form from event_message_ids where event_id = $1`, written[0].ID).Scan(&form); err != nil || form != nil {
			t.Fatalf("the first event's recorded form = %v (%v), want none: no pass of the outbox sent it", form, err)
		}
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
	})
	t.Run("past the max payload", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t, bus.WithMaxPayloadCap(4096))
		written := scene.append(t, 20, 0, 5, 0)
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.assertStored(t, written, "")
		scene.assertPublishedWithoutAttempts(t, written)
		refusedOn := map[string]bool{}
		for _, preflight := range scene.publisher.preflights {
			for index, refusal := range preflight.refusals {
				if item := preflight.items[index]; item.Item.SourceEventID == fmt.Sprint(written[4].ID) && errors.Is(refusal, bus.ErrTooLarge) {
					refusedOn[item.Item.Topic] = true
				}
			}
		}
		for _, subject := range laneSubjects() {
			if !refusedOn[subject] {
				t.Fatalf("the 5th event on %s was not refused ErrTooLarge before it was sent", subject)
			}
		}
		standIns := 0
		for _, stored := range streamMessages(t, scene.conn) {
			if envelopeEventID(t, stored.Data) != written[4].ID {
				continue
			}
			var item contracts.Envelope
			if err := json.Unmarshal(stored.Data, &item); err != nil {
				t.Fatal(err)
			}
			var event struct {
				Payload map[string]json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &event); err != nil || string(event.Payload["payload_omitted"]) != "true" {
				t.Fatalf("the 5th event stored is no stand-in: %s (%v)", item.Payload, err)
			}
			standIns++
		}
		if standIns != 2 {
			t.Fatalf("stand-ins stored = %d, want one on each of the issue's subjects", standIns)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		scene.proxy.SetLatency(10 * time.Millisecond)
		written := scene.append(t, 20, 0, 5, 0)
		bustest.SetStreamMaxMsgSize(t, scene.conn, 4096)
		run := scene.scan(t)
		if call := scene.firstBatch(t, run); !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Sent < 16 {
			t.Fatalf("the batch the stream refused part-way = %+v, want stopped with the 8th event handed off", call.outcome)
		}
		run.await(t)
		scene.assertStored(t, written[:4], "")
		if row := readRefusedRow(t, scene.database, written[4].ID); row.attempts != 1 || row.nextAttempt == nil || row.publishedAt != nil || len(row.refused) != 0 {
			t.Fatalf("the 5th event has %+v, want it backed off once and refused nowhere", row)
		}
		for _, event := range written[5:] {
			if row := readRefusedRow(t, scene.database, event.ID); row.attempts != 0 || row.publishedAt != nil {
				t.Fatalf("event %d has %+v, want it waiting unpublished behind the 5th with no attempt", event.ID, row)
			}
		}
		bustest.SetStreamMaxMsgSize(t, scene.conn, -1)
		scene.makeDue(t)
		scene.scan(t).await(t)
		scene.assertStored(t, written, "")
	})
	t.Run("role forward", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
		const role, holder = "lane-reviewer", "lane-holder"
		rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
		roleDeps := rig.deps()
		scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roleDeps.RoleClaims, roleDeps.Sessions
		if _, err := scene.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "role:"+role); err != nil {
			t.Fatal(err)
		}
		written := scene.append(t, 20, 0, 0, 10)
		scene.scan(t).await(t)
		scene.requireCovered(t, 40)
		scene.assertStored(t, written, holder)
		scene.publisher.mu.Lock()
		requests := slices.Clone(scene.publisher.requests)
		scene.publisher.mu.Unlock()
		if len(requests) != 1 || requests[0].SourceEventID != fmt.Sprint(written[9].ID) {
			t.Fatalf("role forwards %+v, want the 10th event's alone, sent by Request", requests)
		}
		var ninth, forward uint64
		for _, message := range streamMessages(t, scene.conn) {
			if envelopeEventID(t, message.Data) == written[8].ID && slices.Contains(laneSubjects(), message.Subject) {
				ninth = max(ninth, message.Sequence)
			}
			if message.Subject == contracts.LegacyAgentSubject(holder) {
				forward = message.Sequence
			}
		}
		if ninth == 0 || forward <= ninth {
			t.Fatalf("the forward is stored at %d and the 9th event's last topic send at %d, want the forward after it", forward, ninth)
		}
	})
}

func TestAStoppedLaneRunReplaysItsSuffixBeforeTheNextRunBatches(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		window, ofRuns int
	}{
		{"the lane in one run", 200, 1},
		{"the lane in two runs", 20, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.outbox.deps.LaneWindow = row.window
			scene.proxy.SetLatency(10 * time.Millisecond)
			scene.publisher.firstGate = make(chan struct{})
			written := scene.append(t, 20, 0, 0, 0)
			held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
			defer held.Drop()
			run := scene.scan(t)
			testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
			call := scene.firstBatch(t, run)
			scene.assertStored(t, written[:4], "")
			if !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Stored > 8 || call.outcome.Sent < 16 {
				t.Fatalf("the batch that lost the 5th = %+v, want stopped, the 8th event handed off and at most 8 covered", call.outcome)
			}
			held.Drop()
			scene.publisher.releaseFirst()
			run.await(t)
			scene.assertStored(t, written, "")
			scene.assertPublishedWithoutAttempts(t, written)
			scene.requireWindowCount(t, "stopped", 1)
			calls, singles := scene.publisher.snapshot()
			if len(calls) != row.ofRuns || len(singles) != len(call.items)-call.outcome.Stored {
				t.Fatalf("the pass made %d batches and %d one-at-a-time sends, want %d and %d: %+v",
					len(calls), len(singles), row.ofRuns, len(call.items)-call.outcome.Stored, calls)
			}
			if scene.publisher.plainPeak != 1 {
				t.Fatalf("the stopped batch's rest had %d sends outstanding at once, want 1", scene.publisher.plainPeak)
			}
			for index, later := range calls[1:] {
				if later.overlapped || later.outcome.Err != nil || later.outcome.Stored != len(later.items) {
					t.Fatalf("run %d = %+v, want it covered and sent only once the stopped batch's rest was answered", index+1, later)
				}
			}
			t.Logf("stopped batch: Sent=%d Stored=%d, sent again one at a time %d, later batches %d",
				call.outcome.Sent, call.outcome.Stored, len(singles), len(calls)-1)
		})
	}
}

func TestALaneWindowOfOneKeepsTheSerialControl(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.outbox.deps.LaneWindow = 1
	written := scene.append(t, 20, 0, 0, 0)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 0 || len(singles) != 40 || scene.publisher.plainPeak != 1 {
		t.Fatalf("a window of 1 made %d batches and %d sends, %d outstanding at once; want 0, 40 and 1",
			len(calls), len(singles), scene.publisher.plainPeak)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestALaneSendsOneAtATimeWhileTheStreamRefusesBatchesAndBatchesOnceItTakesThem(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	scene := newLaneScene(t)
	bustest.SetStreamAllowsBatches(t, scene.conn, false)
	written := scene.append(t, 20, 0, 0, 0)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 1 || calls[0].outcome.Sent != 0 || !errors.Is(calls[0].outcome.Err, bus.ErrBatchStopped) || len(singles) != 40 {
		t.Fatalf("on a stream that refuses batches: batches %+v and %d one-at-a-time sends, want one stop with nothing sent and 40", calls, len(singles))
	}
	scene.requireWindowCount(t, "one_at_a_time", 1)
	bustest.SetStreamAllowsBatches(t, scene.conn, true)
	written = append(written, scene.append(t, 20, 20, 0, 0)...)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	calls, singles = scene.publisher.snapshot()
	if len(calls) != 2 || calls[1].outcome.Err != nil || calls[1].outcome.Stored != 40 || len(singles) != 40 {
		t.Fatalf("once the stream takes batches: batches %+v and %d one-at-a-time sends, want the next 20 events one covered batch", calls, len(singles))
	}
	scene.requireWindowCount(t, "batch", 1)
	want := map[string]int{
		"dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time": 1,
		"dispatch outbox: the stream takes fast batches again":                                      1,
	}
	got := map[string]int{}
	for _, record := range logs.Records() {
		if _, match := want[record.Message]; match {
			if record.Level != slog.LevelWarn {
				t.Errorf("%q is at %s, want WARN", record.Message, record.Level)
			}
			got[record.Message]++
		}
	}
	for message, count := range want {
		if got[message] != count {
			t.Errorf("logged %q %d times, want %d", message, got[message], count)
		}
	}
}

type laneAckWait time.Duration

func (d laneAckWait) WithTimeout(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(d))
}

func TestAnOldServerGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	laneOldServer(t, newOldServerScene(t))
}

func TestAnOldServerWhoseStreamReportsNoAllowBatchedGetsNoFastBatch(t *testing.T) {
	t.Parallel()
	scene := newOldServerScene(t)
	bustest.SetStreamAllowsBatches(t, scene.conn, false)
	message, err := scene.conn.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.INFO."+bus.Stream, nil)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		Config map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(message.Data, &info); err != nil || info.Config == nil {
		t.Fatalf("read the stream's served configuration: %s (%v)", message.Data, err)
	}
	if _, present := info.Config["allow_batched"]; present {
		t.Fatalf("the row is not arranged: the stream reports allow_batched: %s", message.Data)
	}
	laneOldServer(t, scene)
}

func newOldServerScene(t *testing.T) *laneScene {
	t.Helper()
	return newLaneScene(t, bus.WithConnectedVersion(func(context.Context, *natsgo.Conn) (string, error) {
		return "2.13.9", nil
	}), bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
}

func laneOldServer(t *testing.T, scene *laneScene) {
	t.Helper()
	written := scene.append(t, 20, 0, 0, 0)
	held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
	defer held.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the 5th event's legacy send withheld", held.Held())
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
		if call.outcome.Sent != 0 || !errors.Is(call.outcome.Err, bus.ErrBatchStopped) {
			t.Fatalf("a batch to the old server = %+v, want a stop with nothing sent", call.outcome)
		}
	}
}

func TestASinglePublishTimingOutAfterTheStopIsReleasedNotBackedOff(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
	scene.publisher.stopped = make(chan struct{})
	if _, err := scene.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the other owner's issue: %v", err)
	}
	written := scene.append(t, 2, 0, 0, 0)
	other := appendEvent(t, scene.database, scene.broker, model.Event{
		IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
		Payload: model.Message{ID: "lane-message-single", IssueKey: new("T-2"), Body: "lane-single-only"},
	})
	otherSubjects := []string{
		contracts.LegacyDispatchIssueSubject("T-2", "message.created"),
		contracts.DispatchIssueSubject("TT", "T-2", "message.created"),
	}
	commit := scene.proxy.Withhold(laneSubjects()[1], "lane-event-002-only")
	defer commit.Drop()
	single := scene.proxy.Withhold(otherSubjects[0], "lane-single-only")
	defer single.Drop()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	run := scene.scanUntil(ctx)
	testwait.Receive(t, "the batch's commit withheld", commit.Held())
	testwait.Receive(t, "the other owner's single publish withheld", single.Held())
	acknowledgements.AwaitArmed(t, "the commit's and the single publish's acknowledgement waits", 2)
	stop()
	testwait.Receive(t, "the pass's window stopped", scene.publisher.stopped)
	armed := acknowledgements.AwaitArmed(t, "the single publish's acknowledgement wait", 1)
	acknowledgements.Set(armed[len(armed)-1])
	testwait.Receive(t, "the stopped pass to return", run.done)
	if row := readRefusedRow(t, scene.database, other.ID); row.attempts != 0 || row.nextAttempt != nil || row.publishedAt != nil {
		t.Fatalf("event %d, whose single publish timed out after the stop, has %+v, want it released: unpublished, no attempt, no back-off",
			other.ID, row)
	}
	if body := failureReasons(t, scene.registry); strings.Contains(body, "envoy_dispatch_outbox_publish_failures_total{") {
		t.Fatalf("the stopped pass counted a publish failure:\n%s", body)
	}
	commit.Drop()
	single.Drop()
	scene.scan(t).await(t)
	bySubject, _ := streamOrder(t, scene.conn)
	for _, subject := range laneSubjects() {
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[0].ID, written[1].ID}) {
			t.Fatalf("%s holds events %v, want each of %d and %d once, in order", subject, got, written[0].ID, written[1].ID)
		}
	}
	for _, subject := range otherSubjects {
		if got := bySubject[subject]; !slices.Equal(got, []int64{other.ID}) {
			t.Fatalf("%s holds events %v, want event %d once", subject, got, other.ID)
		}
	}
	scene.assertPublishedWithoutAttempts(t, append(slices.Clone(written), other))
}

func TestARunCutsBeforeASubjectOnlyASinglePublishTakes(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	longType := "message." + strings.Repeat("x", 3983)
	long := []string{
		contracts.LegacyDispatchIssueSubject("T-1", longType),
		contracts.DispatchIssueSubject("TT", "T-1", longType),
	}
	written := make([]model.Event, 5)
	for index := range written {
		number := index + 1
		eventType := "message.created"
		if number == 3 {
			eventType = longType
		}
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: eventType, Actor: model.Actor{Kind: "session", ID: "lane-writer"},
			Payload: model.Message{ID: fmt.Sprintf("lane-message-%03d", number), IssueKey: new("T-1"), Body: fmt.Sprintf("lane-event-%03d-only", number)},
		}
	}
	written = appendEvents(t, scene.database, scene.broker, written...)
	scene.scan(t).await(t)
	asked := false
	for _, preflight := range scene.publisher.preflights {
		for index, item := range preflight.items {
			if !slices.Contains(long, item.Item.Topic) {
				continue
			}
			asked = true
			if refusal := preflight.refusals[index]; !errors.Is(refusal, bus.ErrBatchSubjectTooLong) {
				t.Fatalf("the window answered %v for a batch message on %d bytes of subject, want %v", refusal, len(item.Item.Topic), bus.ErrBatchSubjectTooLong)
			}
		}
	}
	if !asked {
		t.Fatal("no run asked the window about the long subjects")
	}
	scene.requireCovered(t, 4, 4)
	calls, singles := scene.publisher.snapshot()
	for index, call := range calls {
		first := []int{0, 3}[index]
		for item, sent := range call.items {
			if want := fmt.Sprint(written[first+item/2].ID); sent.Item.SourceEventID != want {
				t.Fatalf("batch %d's item %d is of event %s, want %s: the run cuts before the third event", index, item, sent.Item.SourceEventID, want)
			}
		}
	}
	if len(singles) != 2 || singles[0].Topic != long[0] || singles[1].Topic != long[1] ||
		singles[0].SourceEventID != fmt.Sprint(written[2].ID) || singles[1].SourceEventID != fmt.Sprint(written[2].ID) {
		t.Fatalf("the single publishes are %d, want the third event's two sends alone, in order", len(singles))
	}
	for _, single := range singles {
		if strings.Contains(single.Payload, `"payload_omitted":true`) {
			t.Fatalf("the third event went alone as a stand-in on %d bytes of subject, want its own envelope", len(single.Topic))
		}
	}
	bySubject, all := streamOrder(t, scene.conn)
	for _, subject := range laneSubjects() {
		if got, want := bySubject[subject], []int64{written[0].ID, written[1].ID, written[3].ID, written[4].ID}; !slices.Equal(got, want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, got, want)
		}
	}
	for _, subject := range long {
		if got := bySubject[subject]; !slices.Equal(got, []int64{written[2].ID}) {
			t.Fatalf("the long subject of %d bytes holds events %v, want the third event %d once", len(subject), got, written[2].ID)
		}
	}
	if at := firstDescent(all); at >= 0 || len(all) != 2*len(written) {
		t.Fatalf("the stream holds the lane's events %v, want each event's two sends once, in id order", all)
	}
	scene.assertPublishedWithoutAttempts(t, written)
}

func TestACompanionlessEventSplitsTheLaneWindows(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	before := scene.append(t, 3, 0, 0, 0)
	legacy := model.Event{
		IssueKey: new("T-1"), Project: "TT", Type: "message.created", Notify: true,
		Actor:   model.Actor{Kind: "session", ID: "earlier-build"},
		Payload: model.Message{ID: "lane-message-004", IssueKey: new("T-1"), Body: "lane-event-004-only"},
	}
	actor, err := json.Marshal(legacy.Actor)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(legacy.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := scene.database.Pool.QueryRow(t.Context(), `
		with owner as (
			update issues set last_seq = last_seq + 1 where key = 'T-1' returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select 'T-1', last_seq, 'message.created', $1, $2, true from owner
		returning id, seq, created_at
	`, actor, payload).Scan(&legacy.ID, &legacy.Seq, &legacy.CreatedAt); err != nil {
		t.Fatal(err)
	}
	after := scene.append(t, 3, 4, 0, 0)
	written := append(slices.Clone(before), legacy)
	written = append(written, after...)
	brokerIDs := append(eventMessageIDs(before), eventMessageIDs(after)...)
	scene.scan(t).await(t)
	scene.assertStored(t, written, "")
	scene.assertPublishedWithoutAttempts(t, written)
	for index, event := range written {
		if event.Seq != index+1 {
			t.Fatalf("event %d has owner sequence %d, want %d", event.ID, event.Seq, index+1)
		}
	}
	calls, singles := scene.publisher.snapshot()
	if len(calls) != 2 || len(singles) != len(laneSubjects()) {
		t.Fatalf("got %d fast batches and %d single publishes, want two batches around the legacy event's two single publishes", len(calls), len(singles))
	}
	for index, call := range calls {
		want := before
		if index == 1 {
			want = after
		}
		if len(call.items) != 2*len(want) || !call.answered || call.outcome.Err != nil || call.outcome.Stored != len(call.items) || call.overlapped {
			t.Fatalf("batch %d has %+v, want one covered window on its side of the legacy event", index, call)
		}
		for itemIndex, item := range call.items {
			if item.Item.SourceEventID != fmt.Sprint(want[itemIndex/2].ID) {
				t.Fatalf("batch %d item %d is event %s, want event %d", index, itemIndex, item.Item.SourceEventID, want[itemIndex/2].ID)
			}
		}
	}
	for _, single := range singles {
		if single.SourceEventID != fmt.Sprint(legacy.ID) || !slices.Contains(laneSubjects(), single.Topic) {
			t.Fatalf("single publish %+v is not the legacy event's topic send", single)
		}
	}
	legacySends := 0
	for _, message := range streamMessages(t, scene.conn) {
		if envelopeEventID(t, message.Data) != legacy.ID {
			continue
		}
		legacySends++
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatal(err)
		}
		if got := message.Header.Get(natsgo.MsgIdHdr); got != bus.StoredMsgID(item) {
			t.Fatalf("the legacy event on %s carries message ID %q, want today's form", message.Subject, got)
		}
	}
	if legacySends != len(laneSubjects()) {
		t.Fatalf("stored %d legacy topic sends, want %d", legacySends, len(laneSubjects()))
	}
	var companions, missing int
	if err := scene.database.Pool.QueryRow(t.Context(), `select count(*) from event_message_ids where event_id = $1`, legacy.ID).Scan(&companions); err != nil {
		t.Fatal(err)
	}
	if companions != 0 {
		t.Fatal("the publisher created a companion for the legacy event")
	}
	if err := scene.database.Pool.QueryRow(t.Context(), `
		select count(*) from events e left join event_message_ids m on m.event_id = e.id
		where e.id = any($1::bigint[]) and m.message_id_value is null
	`, brokerIDs).Scan(&missing); err != nil {
		t.Fatal(err)
	}
	if missing != 0 {
		t.Fatalf("%d committed broker events lack a companion value", missing)
	}
}
