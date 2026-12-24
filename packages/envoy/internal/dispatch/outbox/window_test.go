package outbox

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// heldPublisher answers no publish of the outbox's batch until the test answers it, as NATS
// answers a publish a round trip after it was sent. The batch is the first window that sends: a
// window opened only to probe the connection (Outbox.answering) sends nothing. The rows that use
// it hold, order and count that batch's sends (sent, accept, answeredBefore, taken). A window that
// sends after it is the outbox reading again the events whose outcome the batch could not record:
// that write has its own bound (recordTimeout), past which it is left undone and the events are
// read again, which a loaded database reaches. No row answers such a batch, so its publishes are
// answered at once and kept apart (sentAgain), rather than held for an answer that never comes: in
// run 50114608865 the batch's record timed out, the batch read again sent event 1 a sixth time,
// and TestASendToASessionWaitsForTheAnswerToAnEarlierTopicSendOfItsBatch waited 57 minutes on it.
type heldPublisher struct {
	publishOnly
	mu       sync.Mutex
	windows  int
	batch    int
	topics   []string
	answers  []chan error
	answered int
	after    []int
	again    []string
}

func (p *heldPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.windows++
	return deadlineWindow{Sender: heldWindow{publisher: p, window: p.windows}, deadline: deadline}
}

// PublishAsync holds a publish sent outside a window as the batch's.
func (p *heldPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return p.send(0, item)
}

// Request holds a role forward as PublishAsync holds a publish, by its envelope's topic, the role's.
func (p *heldPublisher) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return p.send(0, item)
}

// send holds item when window is the batch's, or no window (0), and answers it at once otherwise.
func (p *heldPublisher) send(window int, item contracts.Envelope) <-chan error {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	p.answers = append(p.answers, answer)
	p.after = append(p.after, p.answered)
	return answer
}

// heldWindow is one window onto heldPublisher.
type heldWindow struct {
	publishOnly
	publisher *heldPublisher
	window    int
}

func (w heldWindow) PublishAsync(item contracts.Envelope) <-chan error {
	return w.publisher.send(w.window, item)
}

func (w heldWindow) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return w.publisher.send(w.window, item)
}

// sent is the batch's publishes, in send order.
func (p *heldPublisher) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.topics)
}

// sentAgain is the publishes of every window that sent after the batch, in send order.
func (p *heldPublisher) sentAgain() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.again)
}

// waitFor waits until condition holds, as the package's waitFor does, for a step of the batch.
// A window that sent after the batch means the batch ended before the step, so the step can never
// come; the wait then fails at once, naming the later batch's sends, rather than at the test
// binary's deadline.
func (p *heldPublisher) waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	waitFor(t, what, func() bool {
		if again := p.sentAgain(); len(again) > 0 {
			t.Fatalf("the batch ended before %s: a later batch read the events again and sent %v", what, again)
		}
		return condition()
	})
}

// answeredBefore records how many answers had been given when each send was made.
func (p *heldPublisher) answeredBefore() []int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.after)
}

// accept answers the publishes numbered from through to-1, in send order, as accepted.
func (p *heldPublisher) accept(from, to int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, answer := range p.answers[from:to] {
		answer <- nil
	}
	p.answered += to - from
}

// taken reports whether the batch read each of the answers already given.
func (p *heldPublisher) taken(from, to int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, answer := range p.answers[from:to] {
		if len(answer) != 0 {
			return false
		}
	}
	return true
}

// An issue's events go to each destination one at a time, in id order: the second event is sent
// after NATS answers both of the first event's issue subject sends. The first event's role and
// author sends go out beside the legacy issue send. The issue's events are recorded once every
// answer of that owner is in, and an event is marked published only then, with its destinations
// in the order it has them.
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
	stop := run(t, database, publisher, broker)
	defer stop()

	firstTopics := []string{"notifications.dispatch.issue.T-1.comment.created", roleTopic, "notifications.agent.writer"}
	publisher.waitFor(t, "the first event's destinations sent", func() bool { return len(publisher.sent()) >= 3 })
	if got := publisher.sent()[:3]; !slices.Equal(got, firstTopics) {
		t.Fatalf("sent %v first, want the first event's destinations %v", got, firstTopics)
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

// An outbox that stops with a batch's answers still coming records what NATS already accepted and
// releases the rest: the event whose every destination was answered is marked published, and the
// one still waiting is neither published nor backed off, so it is sent again by the next holder.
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
	stop := run(t, database, publisher, broker)
	defer stop()
	publisher.waitFor(t, "the first event sent", func() bool { return len(publisher.sent()) == 3 })
	publisher.accept(0, 3)
	publisher.waitFor(t, "the first event's project subject sent", func() bool { return len(publisher.sent()) == 4 })
	publisher.accept(3, 4)
	publisher.waitFor(t, "the second event sent", func() bool { return len(publisher.sent()) == 6 })
	publisher.waitFor(t, "the batch to read the first event's four answers", func() bool { return publisher.taken(0, 4) })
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

// destinationFamily groups each test issue's subjects by form, ignoring event type.
func destinationFamily(subject string) string {
	if rest, ok := strings.CutPrefix(subject, "notifications.dispatch.issue."); ok {
		// The fixtures for this check use project TT.
		if rest, ok := strings.CutPrefix(rest, "TT."); ok {
			issue, _, _ := strings.Cut(rest, ".")
			return "project TT issue " + issue
		}
		issue, _, _ := strings.Cut(rest, ".")
		return "issue " + issue
	}
	return subject
}

// assertStreamInOrderPerDestination fails t unless the stream holds want messages on the
// destinations the events were sent to - each issue's topic family, each session's own subject -
// and each destination's in event id order.
//
// The copies a role's kept lane holds are no such destination: nothing was delivered to them, and
// they are counted and ordered on their own (assertKeptLaneInOrder), so that a kept copy stands
// in for no message here and a message lost on a destination still fails.
func assertStreamInOrderPerDestination(t *testing.T, url string, want int) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	messages := streamMessages(t, reader)
	byFamily := map[string][]int64{}
	sent := 0
	for _, message := range messages {
		subject := message.Subject
		if strings.HasPrefix(subject, bus.KeptRoleSubjectPrefix) {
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

// assertKeptLaneInOrder fails t unless role's kept lane holds want copies - one per event of
// seeded routed to role, no live holder having been there to take any of them - each stored
// under the id every writer of that lane keeps a copy of that message under (bus.KeptMsgID of the
// envelope's own dedupe key and the role, what collapses the outbox's copy and a listener's into
// one), and each issue's copies in event id order.
//
// The lane is one destination shared by every issue routed to the role, as a live holder's agent
// subject is (seedThroughputBacklog routes every issue to role:reviewer): the outbox sends one
// chain per owner and destination (sendChains), so the owners' copies interleave on the lane as
// their acknowledgements come back, and the order each owner's copies keep is its own events',
// which is the order the next holder of the role is handed them in.
func assertKeptLaneInOrder(t *testing.T, url, role string, seeded []model.Event, want int) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	issueOf := make(map[int64]string, len(seeded))
	for _, event := range seeded {
		issueOf[event.ID] = *event.IssueKey
	}
	subject := bus.KeptRoleSubject(role)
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
		if got, want := message.Header.Get(natsgo.MsgIdHdr), bus.KeptMsgID(envelope.DedupeKey, role); got != want {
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

// A NATS outage holds the backlog back without reordering it. An event the outbox could not send
// because NATS was unreachable is not the event's failure, so it is released, not backed off
// behind the events after it: once NATS is back, every issue's events reach each destination in id
// order, the order the Legion daemon's sequence fence needs.
func TestABacklogPublishedAcrossANATSOutageKeepsItsOrder(t *testing.T) {
	t.Parallel()
	const issues, count = 2, 20
	_, url := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	proxy := testnats.StartProxy(t, url)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	// What this backlog leaves on the stream, in two populations counted apart. The destinations
	// its events are sent to: every event on its issue's topic and the replies - every second
	// event - on the session's own topic. And the role route every one of its events carries,
	// which no session holds here, so each leaves one copy kept on role:reviewer's kept lane for
	// the holder that claims the role next.
	const wantOnDestinations, wantKept = 2*count + count/2, count

	proxy.Cut()
	waitFor(t, "the outbox's client reading disconnected", func() bool { return !client.Connected() })
	timers := clocktest.New(time.Time{})
	outbox := wiredOutbox(t, database, client, client, broker)
	outbox.clock = timers
	standby := make(chan struct{}, 1)
	outbox.afterStandbyWait = notify(standby)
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

// One issue's events reach its NATS subject in seq order, which is what the Legion daemon's sequence
// fence consumes (packages/daemon/internal/admit/admit.go): it applies an issue's fact only above
// the last seq it applied from that issue and drops the rest as stale. Event ids do not commit in
// id order across issues (events.Broker.Append takes only its owner's row): here issue Y's first
// event draws the lowest id and stays open while issue X's two events commit and are published.
// Then Y's first commits, and Y's second, which can draw its id only once Y's row is free,
// commits after it. The outbox claims every row still unpublished, lowest id first
// (claimPendingEvents), so Y's late, lower id is published once it commits, and before Y's
// second.
//
// An outbox that kept a cursor on events.id at the last id it had published, the way a reader
// could while the ids committed in id order, would pass Y's first event's id when it published X's
// second, and never send it: Y's subject would carry seq 2 with no seq 1, and the daemon would hold
// an issue whose earlier fact never arrives.
func TestOneIssuesEventsReachItsSubjectInSeqOrderWhileAnotherIssueCommitsAcrossThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, url := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	client, err := bus.ConnectOwningStream([]string{url})
=======
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{url})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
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

	// issue.deployed by the system notifies no one, so only the two issue subjects get it.
	deployed := func(key string, run int) model.Event {
		return model.Event{
			IssueKey: new(key), Type: "issue.deployed", Actor: model.Actor{Kind: "system", ID: "delivery-timeline"},
			Payload: map[string]any{"repo": "acme/widgets", "number": 501, "run_id": run, "completed_at": "2024-01-01T02:10:00Z"},
		}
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
	// An owner's events run in one lane, which one batch at a time holds and no other batch reads
	// into (lanes), and a lane's sends go in id order, so Y's first event is sent and recorded
	// before its second, however many batches run beside them.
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
	// The stream holds Y's first event after X's second although its id is lower: the write
	// committed out of id order, and the outbox still sent it.
	if want := []int64{x1.ID, x1.ID, x2.ID, x2.ID, y1.ID, y1.ID, y2.ID, y2.ID}; !slices.Equal(ids, want) {
		t.Fatalf("the stream holds events %v, want %v", ids, want)
	}
}

// issueSubjectOrder reads every message on an issue subject and groups its event sequence by
// subject. It also returns the source event IDs in stream order.
func issueSubjectOrder(t *testing.T, url string) (map[string][]int, []int64) {
	t.Helper()
	reader := testnats.Connect(t, url)
	defer reader.Close()
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	seqs := map[string][]int{}
	var ids []int64
	for sequence := info.State.FirstSeq; sequence <= info.State.LastSeq && info.State.Msgs > 0; sequence++ {
		message, err := js.GetMsg(bus.Stream, sequence)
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

// freezeFirstSend holds server replies only after the batch's lookups have finished.
type freezeFirstSend struct {
	*bus.Client
	once   sync.Once
	freeze func()
}

func (p *freezeFirstSend) WindowUntil(deadline func() time.Time) bus.Sender {
	return freezeFirstSender{Sender: p.Client.WindowUntil(deadline), publisher: p}
}

type freezeFirstSender struct {
	bus.Sender
	publisher *freezeFirstSend
}

func (s freezeFirstSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.PublishAsync(item)
}

func (s freezeFirstSender) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.Request(subject, item, opts)
}

func (s freezeFirstSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	s.publisher.once.Do(s.publisher.freeze)
	return s.Sender.PublishStoredAsync(subject, item, msgID)
}

// A connection cut while a batch is in flight - sent, the server's acknowledgements held by
// the proxy - keeps the backlog's order. The window sends nothing on the
// connection that comes back, a send that met the cut stops its chain, and every event that met the
// cut is released, not backed off, so a later scan sends them again, each destination's in id
// order, and the stream's MsgId drops the copies of those that had landed. A copy the window had
// to send again without its id is the exception, which the stream stores as a message of its own.
// Once the backlog is published, the stream holds every destination once, each issue's events in
// id order on each, and no event counted an attempt.
func TestABatchCutOffInFlightKeepsItsOrder(t *testing.T) {
	t.Parallel()
	const issues, count = 4, 2 * batchSize
	_, url := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	proxy := testnats.StartProxy(t, url)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithPromptReconnect(),
		bus.WithPublishAcknowledgementClock(clocktest.New(time.Time{})))
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	reader := testnats.Connect(t, url)
	defer reader.Close()
	js, err := reader.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	// Two populations counted apart, as the outage case's: the destinations its events are sent
	// to - every event on its issue's topic, every second event, the replies, on the session's
	// own topic - and the copy every event's role route leaves on role:reviewer's kept lane,
	// since no session holds that role here.
	const wantOnDestinations, wantKept = 2*count + count/2, count

	publisher := &freezeFirstSend{Client: client, freeze: proxy.FreezeServerReplies}
	stop := runOn(t, wiredOutbox(t, database, client, publisher, broker))
	defer stop()
	// Cut once the first envelopes reached the stream and before any acknowledgement made it back.
	waitFor(t, "the first batch reaching the stream", func() bool {
		info, err := js.StreamInfo(bus.Stream)
		return err == nil && info.State.Msgs > 0
	})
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
}

// An outbox that dies after NATS acknowledged an event's destinations and before it marked the
// event published leaves the event unpublished and the publisher hold its own until the hold
// lapses, so the process that takes the hold over publishes it again: at least once, never at most
// once. The repeat adds nothing to the stream, which drops it inside its duplicate window by each
// destination's MsgId.
func TestAnOutboxThatDiesBetweenAckAndMarkPublishesAgainWithoutDuplicates(t *testing.T) {
	t.Parallel()
	const issues, count = 2, 10
	_, url := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	client, err := bus.Connect([]string{url})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	client, err := bus.ConnectOwningStream([]string{url})
=======
	testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	client, err := bus.Connect([]string{url})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("connect the outbox's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	database := storetest.Open(t)
	broker := events.NewBroker()
	seeded := seedThroughputBacklog(t, database, broker, issues, count)
	// Two populations counted apart, as the outage case's: the destinations its events are sent
	// to - every event on its issue's topic, every second event, the replies, on the session's
	// own topic - and the copy every event's role route leaves on role:reviewer's kept lane,
	// since no session holds that role here.
	const wantOnDestinations, wantKept = 2*count + count/2, count

	// The mark is what fails, as a process that dies right after the acknowledgements never makes it.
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

	stop := runOutbox(t, database, client, broker)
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
	// Keep the dead holder's row live until the standby has read it and armed its lapse timer.
	dead := uuid.New()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, now() + make_interval(secs => $3))
	`, publisherHold, dead, stagedAhead.Seconds()); err != nil {
		t.Fatalf("leave the dead holder's row: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `drop trigger refuse_mark on events`); err != nil {
		t.Fatalf("let the mark succeed: %v", err)
	}
	timers := clocktest.New(time.Time{})
	standby := wiredOutbox(t, database, client, client, broker)
	standby.clock = timers
	waits := standbyWaits(standby)
	stop = runOn(t, standby)
	defer stop()
	lapseTimer := testwait.Until(t, "the standby's timer for the still-live dead holder", func() (time.Time, bool) {
		// Read the timer after checking that the LISTEN catch-up wake was consumed.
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
		// The timer for that settled wait is the one the test will move.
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
	waitFor(t, "the backlog marked published by the next holder", func() bool {
		return unpublishedCount(t, database) == 0
	})
	var firstPublished time.Time
	if err := database.Pool.QueryRow(t.Context(), `select min(published_at) from events`).Scan(&firstPublished); err != nil {
		t.Fatalf("read the first publication: %v", err)
	}
	if firstPublished.Before(lapsedAt) {
		t.Fatalf("first publication at %s preceded the dead holder's lapse at %s", firstPublished, lapsedAt)
	}
	assertStreamInOrderPerDestination(t, url, wantOnDestinations)
	assertKeptLaneInOrder(t, url, "reviewer", seeded, wantKept)
}
