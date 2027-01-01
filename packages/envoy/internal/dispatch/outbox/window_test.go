package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type heldPublisher struct {
	publishOnly
	mu       sync.Mutex
	windows  int
	current  int
	batch    int
	topics   []string
	answers  []heldAnswer
	answered int
	after    []int
	again    []string
	batches  []*heldBatch
	// afterBatch is, for each plain send, how many batch answers the outbox had read before it.
	afterBatch   []int
	eventWindows map[string]int
}

type heldAnswer struct {
	window int
	answer chan error
	given  bool
}

type heldBatch struct {
	topics  []string
	answers []chan error
	outcome chan envoybustest.BatchOutcome
	covered int
}

func (p *heldPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.windows++
	if deadline != nil {
		p.current = p.windows
	}
	return deadlineWindow{Sender: heldWindow{publisher: p, window: p.windows}, deadline: deadline}
}

func (p *heldPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.send(0, item)
}

func (p *heldPublisher) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return p.send(0, item)
}

func (p *heldPublisher) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	return p.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, nil)
}

func (p *heldPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, _, _ string, item contracts.Envelope, _ string, _ envoybustest.Keep, _ func() time.Time) (envoybustest.StoredAck, error) {
	p.mu.Lock()
	window, read := p.eventWindows[item.EventID]
	if !read {
		window = p.current
	}
	p.mu.Unlock()
	answer := p.send(window, item)
	select {
	case err := <-answer:
		return envoybustest.StoredAck{}, err
	case <-ctx.Done():
	}
	select {
	case err := <-answer:
		return envoybustest.StoredAck{}, err
	default:
		return envoybustest.StoredAck{}, ctx.Err()
	}
}

func (p *heldPublisher) send(window int, item contracts.Envelope) <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attributeLocked(window, item)
	answer := make(chan error, 1)
	if p.batch == 0 {
		p.batch = window
	}
	if window != 0 && window != p.batch {
		p.again = append(p.again, item.Topic)
		answer <- nil
		return answer
	}
	p.topics = append(p.topics, item.Topic)
	p.answers = append(p.answers, heldAnswer{window: window, answer: answer})
	p.after = append(p.after, p.answered)
	read := 0
	for index := range p.batches {
		read += p.batchReadLocked(index)
	}
	p.afterBatch = append(p.afterBatch, read)
	return answer
}

func (p *heldPublisher) attributeLocked(window int, items ...contracts.Envelope) {
	if window == 0 {
		return
	}
	if p.eventWindows == nil {
		p.eventWindows = map[string]int{}
	}
	for _, item := range items {
		p.eventWindows[item.EventID] = window
	}
}

func (p *heldPublisher) batchReadLocked(index int) int {
	batch := p.batches[index]
	read := 0
	for _, answer := range batch.answers[:batch.covered] {
		if len(answer) == 0 {
			read++
		}
	}
	return read
}

func (p *heldPublisher) batchRead(index int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.batchReadLocked(index)
}

func (p *heldPublisher) sentAfterBatchAnswers() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.afterBatch)
}

func (p *heldPublisher) sendBatch(ctx context.Context, window int, items []contracts.Envelope) envoybustest.BatchSends {
	p.mu.Lock()
	defer p.mu.Unlock()
	topics := make([]string, len(items))
	for i, item := range items {
		topics[i] = item.Topic
	}
	p.attributeLocked(window, items...)
	if p.batch == 0 {
		p.batch = window
	}
	if window != p.batch {
		p.again = append(p.again, topics...)
		covered := make(chan envoybustest.BatchOutcome, 1)
		covered <- envoybustest.BatchOutcome{Sent: len(items), Stored: len(items)}
		return envoybustest.FanOutBatch(len(items), covered)
	}
	batch := &heldBatch{topics: topics, outcome: make(chan envoybustest.BatchOutcome, 1)}
	sends := envoybustest.BatchSends{Outcome: batch.outcome}
	for range items {
		answer := make(chan error, 1)
		batch.answers = append(batch.answers, answer)
		sends.Answers = append(sends.Answers, answer)
	}
	p.batches = append(p.batches, batch)
	context.AfterFunc(ctx, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		ended := envoybustest.BatchOutcome{Sent: len(items), Stored: batch.covered, Err: ctx.Err()}
		for i := batch.covered; i < len(items); i++ {
			batch.answers[i] <- envoybustest.BatchItemAnswer(i, ended)
		}
		if batch.covered < len(items) {
			batch.outcome <- ended
		}
	})
	return sends
}

func (p *heldPublisher) batched() [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	topics := make([][]string, len(p.batches))
	for i, batch := range p.batches {
		topics[i] = slices.Clone(batch.topics)
	}
	return topics
}

func (p *heldPublisher) cover(index int) {
	p.coverThrough(index, len(p.batched()[index]))
}

// coverThrough answers the batch's first n messages as stored, those it answered before included.
func (p *heldPublisher) coverThrough(index, n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	batch := p.batches[index]
	for ; batch.covered < n; batch.covered++ {
		batch.answers[batch.covered] <- nil
		p.answered++
	}
	if n == len(batch.topics) {
		batch.outcome <- envoybustest.BatchOutcome{Sent: n, Stored: n}
	}
}

type heldWindow struct {
	publishOnly
	publisher *heldPublisher
	window    int
}

func (w heldWindow) PublishAsync(item contracts.Envelope) <-chan error {
	return w.publisher.send(w.window, item)
}

func (w heldWindow) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return w.publisher.send(w.window, item)
}

func (w heldWindow) PublishBatchAsync(ctx context.Context, items []contracts.Envelope) envoybustest.BatchSends {
	return w.publisher.sendBatch(ctx, w.window, items)
}

func (w heldWindow) Stop() {
	w.publisher.mu.Lock()
	defer w.publisher.mu.Unlock()
	for index := range w.publisher.answers {
		if w.publisher.answers[index].window == w.window {
			w.publisher.give(index, envoybustest.ErrWindowStopped)
		}
	}
}

func (p *heldPublisher) give(index int, err error) {
	if held := &p.answers[index]; !held.given {
		held.given = true
		held.answer <- err
	}
}

func (p *heldPublisher) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.topics)
}

func (p *heldPublisher) sentAgain() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.again)
}

func (p *heldPublisher) waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	waitFor(t, what, func() bool {
		if again := p.sentAgain(); len(again) > 0 {
			t.Fatalf("the batch ended before %s: a later batch read the events again and sent %v", what, again)
		}
		return condition()
	})
}

func (p *heldPublisher) answeredBefore() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.after)
}

func (p *heldPublisher) accept(from, to int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for index := from; index < to; index++ {
		p.give(index, nil)
	}
	p.answered += to - from
}

func (p *heldPublisher) taken(from, to int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, held := range p.answers[from:to] {
		if len(held.answer) != 0 {
			return false
		}
	}
	return true
}

func TestAnIssuesEventsGoToEachDestinationOneAtATime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	first := seedRoutedCommentReply(t, database, broker)
	second := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Next"}},
	})
	publisher := &heldPublisher{}
	box := guardedOutboxOn(database, publisher, broker)
	box.deps.LaneWindow = 1
	stop := runOn(t, box)
	defer stop()

	firstTopics := []string{"notifications.dispatch.issue.T-1.comment.created", roleTopic, "notifications.agent.writer"}
	publisher.waitFor(t, "the first event's destinations sent", func() bool { return len(publisher.sent()) >= 3 })
	if got := publisher.sent()[:3]; got[0] != firstTopics[0] || !slices.Equal(slices.Sorted(slices.Values(got[1:])), slices.Sorted(slices.Values(firstTopics[1:]))) {
		t.Fatalf("sent %v first, want the first event's destinations %v, its topic send first", got, firstTopics)
	}

	publisher.accept(0, 1)
	firstProjectTopic := contracts.DispatchIssueSubject("TT", "T-1", first.Type)
	publisher.waitFor(t, "the first event's project subject sent", func() bool { return len(publisher.sent()) >= 4 })
	if got, after := publisher.sent(), publisher.answeredBefore(); got[3] != firstProjectTopic || after[3] != 1 {
		t.Fatalf("sent %v with %v answers before each, want the first event's project subject fourth after the legacy answer", got, after)
	}
	publisher.accept(3, 4)
	publisher.waitFor(t, "the second event's legacy subject sent", func() bool { return len(publisher.sent()) >= 5 })
	if got, after := publisher.sent(), publisher.answeredBefore(); got[4] != "notifications.dispatch.issue.T-1.message.created" || after[4] != 2 {
		t.Fatalf("sent %v with %v answers before each, want the second event's legacy subject after both first-event issue answers", got, after)
	}
	publisher.accept(1, 3)
	publisher.waitFor(t, "the second event's role route sent", func() bool { return len(publisher.sent()) >= 6 })
	if got, after := publisher.sent(), publisher.answeredBefore(); got[5] != roleTopic || after[5] != 4 {
		t.Fatalf("sent %v with %v answers before each, want the second event's role route after the first role's answer", got, after)
	}
	publisher.accept(4, 5)
	publisher.waitFor(t, "the second event's project subject sent", func() bool { return len(publisher.sent()) >= 7 })
	if got := publisher.sent(); got[6] != contracts.DispatchIssueSubject("TT", "T-1", second.Type) {
		t.Fatalf("sent %v, want the second event's project subject after its legacy answer", got)
	}
	for _, event := range []model.Event{first, second} {
		if publishedAt(t, database, event.ID) != nil {
			t.Fatalf("event %d was marked published with an answer of its batch still to come", event.ID)
		}
		if destinations, attempts := publishedDestinations(t, database, event.ID); len(destinations) != 0 || attempts != 0 {
			t.Fatalf("event %d recorded %v after %d attempts with an answer of its batch still to come", event.ID, destinations, attempts)
		}
	}

	publisher.accept(5, 7)
	waitFor(t, "both events marked published", func() bool {
		return publishedAt(t, database, first.ID) != nil && publishedAt(t, database, second.ID) != nil
	})
	want := slices.Insert(firstTopics, 1, firstProjectTopic)
	if destinations, _ := publishedDestinations(t, database, first.ID); !slices.Equal(destinations, want) {
		t.Fatalf("published_destinations = %v, want %v", destinations, want)
	}
	if got := publisher.sent(); len(got) != 7 {
		t.Fatalf("the batch sent %v, want the two events' seven destinations once each", got)
	}
	if again := publisher.sentAgain(); len(again) > 0 {
		t.Logf("a batch read again after this one sent %v: the batch's record did not land in time (recordTimeout)", again)
	}
}

func TestAnOutboxStoppedMidBatchMarksTheAnsweredAndReleasesTheRest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	first := seedRoutedCommentReply(t, database, broker)
	second := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Body: "Next"}},
	})
	publisher := &heldPublisher{}
	stop := scanOn(t, database, guardedOutboxOn(database, publisher, broker))
	defer stop()
	publisher.waitFor(t, "the topic family's batch and the first event's other sends", func() bool {
		return len(publisher.batched()) == 1 && len(publisher.sent()) == 2
	})
	wantBatch := []string{
		"notifications.dispatch.issue.T-1.comment.created", contracts.DispatchIssueSubject("TT", "T-1", first.Type),
		"notifications.dispatch.issue.T-1.message.created", contracts.DispatchIssueSubject("TT", "T-1", second.Type),
	}
	if got := publisher.batched()[0]; !slices.Equal(got, wantBatch) {
		t.Fatalf("the batch holds %v, want both events' topic sends in order %v", got, wantBatch)
	}
	publisher.cover(0)
	publisher.accept(0, 2)
	publisher.waitFor(t, "the second event's role route sent", func() bool { return len(publisher.sent()) == 3 })
	publisher.waitFor(t, "the first event's answers read", func() bool { return publisher.taken(0, 2) })
	stop()

	if publishedAt(t, database, first.ID) == nil {
		t.Fatal("the event NATS answered in full was not marked published when the outbox stopped")
	}
	if publishedAt(t, database, second.ID) != nil {
		t.Fatal("the event still waiting for its answers was marked published")
	}
	var attempts int
	var nextAttempt *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select attempt_count, next_attempt_at from events where id = $1`, second.ID).Scan(&attempts, &nextAttempt); err != nil {
		t.Fatalf("read the unanswered event: %v", err)
	}
	if attempts != 0 || nextAttempt != nil {
		t.Fatalf("the unanswered event has attempt_count %d and next_attempt_at %v, want it released: 0 and none", attempts, nextAttempt)
	}
}

func destinationFamily(subject string) string {
	if rest, ok := strings.CutPrefix(subject, "notifications.dispatch.issue."); ok {
		if rest, ok := strings.CutPrefix(rest, "TT."); ok {
			issue, _, _ := strings.Cut(rest, ".")
			return "project TT issue " + issue
		}
		issue, _, _ := strings.Cut(rest, ".")
		return "issue " + issue
	}
	return subject
}

func assertStreamInOrderPerDestination(t *testing.T, url string, want int) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	messages := streamMessages(t, reader)
	byFamily := map[string][]int64{}
	sent := 0
	for _, message := range messages {
		subject := message.Subject
		if strings.HasPrefix(subject, envoybustest.KeptRoleSubjectPrefix) {
			continue
		}
		sent++
		family := destinationFamily(subject)
		byFamily[family] = append(byFamily[family], envelopeEventID(t, message.Data))
	}
	if sent != want {
		t.Fatalf("the stream holds %d messages on the destinations the events were sent to, want %d, one per destination", sent, want)
	}
	for family, ids := range byFamily {
		if at := firstDescent(ids); at >= 0 {
			t.Fatalf("%s holds event %d after event %d: %v", family, ids[at], ids[at-1], ids)
		}
	}
}

func assertKeptLaneInOrder(t *testing.T, url, role string, seeded []model.Event, want int) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	issueOf := make(map[int64]string, len(seeded))
	for _, event := range seeded {
		issueOf[event.ID] = *event.IssueKey
	}
	subject := envoybustest.KeptRoleSubject(role)
	byIssue := map[string][]int64{}
	kept := 0
	for _, message := range streamMessages(t, reader) {
		if message.Subject != subject {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode the copy kept at %d: %v", message.Sequence, err)
		}
		if got, want := message.Header.Get(natsgo.MsgIdHdr), envoybustest.KeptMsgID(envelope.DedupeKey, role); got != want {
			t.Fatalf("the copy kept at %d is stored under %q, want %q", message.Sequence, got, want)
		}
		id := sourceEventID(t, envelope)
		kept++
		byIssue[issueOf[id]] = append(byIssue[issueOf[id]], id)
	}
	if kept != want {
		t.Fatalf("%s holds %d copies, want %d, one per event routed to the role", subject, kept, want)
	}
	for issue, ids := range byIssue {
		if at := firstDescent(ids); at >= 0 {
			t.Fatalf("%s holds %s's event %d after its event %d: %v", subject, issue, ids[at], ids[at-1], ids)
		}
	}
}

func TestABacklogPublishedAcrossANATSOutageKeepsItsOrder(t *testing.T) {
	t.Parallel()
	const issues, count = 2, 20
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, url)
	client, err := envoybustest.Connect([]string{proxy.URL()}, envoybustest.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	const wantOnDestinations, wantKept = 2*count + count/2, count

	proxy.Cut()
	waitFor(t, "the outbox's client reading disconnected", func() bool { return !client.Connected() })
	timers := clocktest.New(time.Time{})
	outbox := wiredOutbox(t, database, client, client, broker)
	outbox.clock = timers
	standby := make(chan struct{}, 1)
	setBeforeStandbyWait(t, outbox, notify(standby))
	stop := runOn(t, outbox)
	defer stop()
	testwait.Receive(t, "the standby waiting while NATS is disconnected", standby)
	if armed := timers.Armed(); len(armed) != 0 || outbox.Publishing() {
		t.Fatalf("while cut, standby armed %v and Publishing() is %v, want neither", armed, outbox.Publishing())
	}
	if left := unpublishedCount(t, database); left != count {
		t.Fatalf("%d events were marked published while NATS was down", count-left)
	}
	proxy.Restore()
	waitFor(t, "the outbox's client reconnected", client.Connected)

	waitFor(t, "the backlog published once NATS is back", func() bool {
		fireNext(timers)
		return unpublishedCount(t, database) == 0
	})
	assertStreamInOrderPerDestination(t, url, wantOnDestinations)
	assertKeptLaneInOrder(t, url, "reviewer", seeded, wantKept)
}

func TestOneIssuesEventsReachItsSubjectInSeqOrderWhileAnotherIssueCommitsAcrossThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	const x, y = "TT-1", "TT-2"
	for number, key := range []string{x, y} {
		if _, err := database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'TT', $2, 'Order', '{"kind":"user","id":"alice"}', 'U')
		`, key, number+1); err != nil {
			t.Fatalf("create issue %s: %v", key, err)
		}
	}
	stop := runOutbox(t, database, client, broker)
	defer stop()

	deployed := func(key string, run int64) model.Event {
		return model.IssueDeployed.New(model.Event{IssueKey: new(key)}, model.Actor{Kind: "system", ID: "delivery-timeline"},
			model.IssueDeployedEventPayload{Repo: "acme/widgets", Number: 501, RunID: run, CompletedAt: time.Date(2024, 1, 1, 2, 10, 0, 0, time.UTC)})
	}
	committed := func(event model.Event) model.Event {
		t.Helper()
		event = appendEvent(t, database, broker, event)
		broker.Publish(event)
		return event
	}

	open, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin Y's first write: %v", err)
	}
	defer open.Rollback(context.Background())
	y1, err := broker.Append(ctx, open, deployed(y, 1))
	if err != nil {
		t.Fatalf("append Y's first event: %v", err)
	}
	x1 := committed(deployed(x, 2))
	x2 := committed(deployed(x, 3))
	if y1.ID >= x1.ID {
		t.Fatalf("Y's open event drew id %d, not below X's committed %d, so this test proves nothing", y1.ID, x1.ID)
	}
	waitFor(t, "X's events published while Y's first write is open", func() bool {
		return publishedAt(t, database, x1.ID) != nil && publishedAt(t, database, x2.ID) != nil
	})
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit Y's first write: %v", err)
	}
	broker.Publish(y1)
	y2 := committed(deployed(y, 4))
	waitFor(t, "Y's second event published", func() bool {
		return publishedAt(t, database, y2.ID) != nil
	})

	seqs, ids := issueSubjectOrder(t, url)
	for _, key := range []string{x, y} {
		for _, subject := range []string{contracts.LegacyDispatchIssueSubject(key, "issue.deployed"), contracts.DispatchIssueSubject("TT", key, "issue.deployed")} {
			if !slices.Equal(seqs[subject], []int{1, 2}) {
				t.Fatalf("%s carried seqs %v, want [1 2]", subject, seqs[subject])
			}
		}
	}
	if want := []int64{x1.ID, x1.ID, x2.ID, x2.ID, y1.ID, y1.ID, y2.ID, y2.ID}; !slices.Equal(ids, want) {
		t.Fatalf("the stream holds events %v, want %v", ids, want)
	}
}

func issueSubjectOrder(t *testing.T, url string) (map[string][]int, []int64) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	seqs := map[string][]int{}
	var ids []int64
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(testnatsstream.NotificationsStream, sequence)
		if err != nil {
			t.Fatalf("read stream message %d: %v", sequence, err)
		}
		if !strings.HasPrefix(message.Subject, "notifications.dispatch.issue.") {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			t.Fatalf("decode an envelope: %v", err)
		}
		var event model.Event
		if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
			t.Fatalf("decode the event on %s: %v", message.Subject, err)
		}
		if event.IssueKey == nil ||
			(message.Subject != contracts.LegacyDispatchIssueSubject(*event.IssueKey, event.Type) &&
				message.Subject != contracts.DispatchIssueSubject(event.Project, *event.IssueKey, event.Type)) {
			t.Fatalf("event %d of issue %v arrived on %s", event.ID, event.IssueKey, message.Subject)
		}
		seqs[message.Subject] = append(seqs[message.Subject], event.Seq)
		ids = append(ids, event.ID)
	}
	return seqs, ids
}

type freezeFirstSend struct {
	*envoybustest.Client
	once   sync.Once
	freeze func()
}

func (p *freezeFirstSend) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return freezeFirstSender{Sender: p.Client.WindowUntil(deadline), publisher: p}
}

type freezeFirstSender struct {
	envoybustest.Sender
	publisher *freezeFirstSend
}

func (s freezeFirstSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.PublishAsync(item)
}

func (s freezeFirstSender) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.Request(subject, item, opts)
}

func (s freezeFirstSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func (s freezeFirstSender) PublishBatchAsync(ctx context.Context, items []contracts.Envelope) envoybustest.BatchSends {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.PublishBatchAsync(ctx, items)
}

func TestABatchCutOffInFlightKeepsItsOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		batches bool
	}{
		{"a stream that takes no batch", false},
		{"a stream that takes batches", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const issues, count = 4, 2 * batchSize
			_, url := testnats.Start(t)
			envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
			proxy := testnats.StartProxy(t, url)
			client, err := envoybustest.Connect([]string{proxy.URL()}, envoybustest.WithPromptReconnect(),
				envoybustest.WithPublishAcknowledgementClock(clocktest.New(time.Time{})))
			if err != nil {
				t.Fatalf("connect the outbox's client: %v", err)
			}
			t.Cleanup(func() { envoybustest.Close(t, client) })
			reader := testnats.Connect(t, url)
			defer reader.Close()
			envoybustest.SetStreamAllowsBatches(t, reader, row.batches)
			js, err := reader.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			database := storetest.Open(t)
			broker := events.NewBroker()
			const wantOnDestinations, wantKept = 2*count + count/2, count

			var publisher Publisher = &freezeFirstSend{Client: client, freeze: proxy.FreezeServerReplies}
			lanes := &laneRecordingPublisher{Publisher: client}
			var firsts []*testnats.Withheld
			if row.batches {
				publisher = lanes
				for number := 1; number <= issues; number++ {
					firsts = append(firsts, proxy.Withhold(contracts.LegacyDispatchIssueSubject(fmt.Sprintf("TT-%d", number), "message.created"), ""))
				}
			}
			box := wiredOutbox(t, database, client, publisher, broker)
			atRest := restReading(t, box)
			stop := runOn(t, box)
			defer stop()
			atRest("the outbox resting under its hold before the backlog commits")
			seeded := seedThroughputBacklog(t, database, broker, issues, count)
			firstSubject := contracts.LegacyDispatchIssueSubject(*seeded[0].IssueKey, seeded[0].Type)
			if row.batches {
				for _, first := range firsts {
					testwait.Receive(t, "each lane's fast batch's first message handed off", first.Held())
				}
				proxy.FreezeServerReplies()
				for _, first := range firsts {
					first.Release()
				}
				testwait.UntilPolling(t, time.Millisecond, "a lane's fast batch's first message stored", func() (struct{}, bool) {
					_, err := js.GetLastMsg(testnatsstream.NotificationsStream, firstSubject)
					return struct{}{}, err == nil
				})
			} else {
				waitFor(t, "the first batch reaching the stream", func() bool {
					info, err := js.StreamInfo(testnatsstream.NotificationsStream)
					return err == nil && info.State.Msgs > 0
				})
			}
			proxy.Cut()
			if left := unpublishedCount(t, database); left != count {
				t.Fatalf("%d events were marked published before the cut; the cut came too late to test anything", count-left)
			}
			waitFor(t, "the cut outbox's client reading disconnected", func() bool { return !client.Connected() })
			proxy.Restore()

			waitFor(t, "the backlog published after the cut", func() bool {
				return unpublishedCount(t, database) == 0
			})
			var attempted int
			if err := database.Pool.QueryRow(context.Background(),
				`select count(*) from events where attempt_count <> 0`).Scan(&attempted); err != nil {
				t.Fatalf("count attempted events: %v", err)
			}
			if attempted != 0 {
				t.Fatalf("%d events were backed off for the cut, want every one released", attempted)
			}
			assertStreamInOrderPerDestination(t, url, wantOnDestinations)
			assertKeptLaneInOrder(t, url, "reviewer", seeded, wantKept)
			if !row.batches {
				return
			}
			calls, _ := lanes.snapshot()
			cut := slices.IndexFunc(calls, func(call laneBatchCall) bool {
				return call.items[0].Topic == firstSubject && call.items[0].SourceEventID == fmt.Sprint(seeded[0].ID)
			})
			if cut < 0 || calls[cut].outcome.Sent < 1 || calls[cut].outcome.Err == nil {
				t.Fatalf("batches %+v, want the one whose first message was withheld sent and then cut off before its commit", calls)
			}
		})
	}
}

func TestAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates(t *testing.T) {
	t.Parallel()
	const issues, count = 2, 10
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	const wantOnDestinations, wantKept = 2*count + count/2, count

	if _, err := database.Pool.Exec(context.Background(), `
		create function refuse_mark() returns trigger language plpgsql as $$
		begin
			if new.published_at is not null then raise exception 'the process died before the mark'; end if;
			return new;
		end $$;
		create trigger refuse_mark before update on events for each row execute function refuse_mark();
	`); err != nil {
		t.Fatalf("make the mark fail: %v", err)
	}

	dyingRegistry, dyingCount := publishedCounter()
	dying := wiredOutbox(t, database, client, client, broker)
	dying.deps.EventsPublished = dyingCount
	stop := runOn(t, dying)
	reader := testnats.Connect(t, url)
	defer reader.Close()
	waitFor(t, "every destination and the kept lane acknowledged", func() bool {
		_, all := streamOrder(t, reader)
		return len(all) == wantOnDestinations+wantKept
	})
	stop()
	if left := unpublishedCount(t, database); left != count {
		t.Fatalf("%d events were marked published though every mark failed", count-left)
	}
	dead := uuid.New()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + make_interval(secs => $3))
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at
	`, publisherHold, dead, stagedAhead.Seconds()); err != nil {
		t.Fatalf("leave the dead holder's row: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `drop trigger refuse_mark on events`); err != nil {
		t.Fatalf("let the mark succeed: %v", err)
	}
	timers := clocktest.New(time.Time{})
	standby := wiredOutbox(t, database, client, client, broker)
	standbyRegistry, standbyCount := publishedCounter()
	standby.deps.EventsPublished = standbyCount
	standby.clock = timers
	waits := standbyWaits(t, standby)
	stop = runOn(t, standby)
	defer stop()
	lapseTimer := testwait.Until(t, "the standby's timer for the still-live dead holder", func() (time.Time, bool) {
		if standby.Publishing() {
			t.Fatal("the next holder took the publisher hold while the dead holder's row was live")
		}
		if waits() == 0 {
			return time.Time{}, false
		}
		armed := timers.Armed()
		if len(armed) == 0 || !armed[0].After(timers.Now().Add(publisherHoldOptions.TTL)) {
			return time.Time{}, false
		}
		return armed[0], true
	})
	if left := unpublishedCount(t, database); left != count || standby.Publishing() {
		t.Fatalf("before the lapse: %d events unpublished, publishing=%v; want %d unpublished and no publisher",
			left, standby.Publishing(), count)
	}
	var lapsedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		update duty_holds set expires_at = now() where name = $1 and holder = $2 returning expires_at
	`, publisherHold, dead).Scan(&lapsedAt); err != nil {
		t.Fatalf("make the dead holder's row lapse: %v", err)
	}
	timers.Set(lapseTimer)
	// The outbox counts a batch only after the commit that marks it published.
	waitFor(t, "the backlog marked published and counted by the next holder", func() bool {
		return unpublishedCount(t, database) == 0 && publishedTotal(t, standbyRegistry) >= count
	})
	var firstPublished time.Time
	if err := database.Pool.QueryRow(t.Context(), `select min(published_at) from events`).Scan(&firstPublished); err != nil {
		t.Fatalf("read the first publication: %v", err)
	}
	if firstPublished.Before(lapsedAt) {
		t.Fatalf("first publication at %s preceded the dead holder's lapse at %s", firstPublished, lapsedAt)
	}
	if dying, next := publishedTotal(t, dyingRegistry), publishedTotal(t, standbyRegistry); dying != 0 || next != count {
		t.Fatalf("the dying holder counted %v events published and the next holder %v, want 0 and %d", dying, next, count)
	}
	assertStreamInOrderPerDestination(t, url, wantOnDestinations)
	assertKeptLaneInOrder(t, url, "reviewer", seeded, wantKept)
}
