package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pastTheBound = 11 * time.Second

type steeredPublisher struct {
	Publisher
	mu           sync.Mutex
	batchOpens   bool
	readings     int
	sends        int
	atReading    func(reading int)
	beforeSend   func(send int)
	loseAnswers  bool
	loseMessages bool
}

var errTestLost = fmt.Errorf("test window: %w", bus.ErrNotAcknowledged)

func (p *steeredPublisher) ConnectionChanged() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.batchOpens = true
	return p.Publisher.ConnectionChanged()
}

func (p *steeredPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	p.mu.Lock()
	ofBatch := p.batchOpens
	p.batchOpens = false
	if !ofBatch {
		p.readings++
	}
	reading := p.readings
	p.mu.Unlock()
	window := p.Publisher.WindowUntil(deadline)
	if ofBatch {
		return window
	}
	if p.atReading != nil {
		p.atReading(reading)
	}
	return steeredSender{Sender: window, publisher: p}
}

type steeredSender struct {
	bus.Sender
	publisher *steeredPublisher
}

func (s steeredSender) steer() {
	s.publisher.mu.Lock()
	s.publisher.sends++
	send := s.publisher.sends
	s.publisher.mu.Unlock()
	if s.publisher.beforeSend != nil {
		s.publisher.beforeSend(send)
	}
}

func (s steeredSender) answer(send func() <-chan error) <-chan error {
	s.steer()
	lost := make(chan error, 1)
	if s.publisher.loseMessages {
		lost <- errTestLost
		return lost
	}
	sent := send()
	if !s.publisher.loseAnswers {
		return sent
	}
	go func() {
		err := <-sent
		if err == nil {
			err = errTestLost
		}
		lost <- err
	}()
	return lost
}

func (s steeredSender) PublishAsync(item contracts.Envelope) <-chan error {
	return s.answer(func() <-chan error { return s.Sender.PublishAsync(item) })
}

func (s steeredSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	return s.answer(func() <-chan error { return s.Sender.PublishStoredAsync(subject, item, msgID) })
}

func (s steeredSender) PublishBatchAsync(ctx context.Context, items []contracts.Envelope) bus.BatchSends {
	s.steer()
	lost := make(chan bus.BatchOutcome, 1)
	if s.publisher.loseMessages {
		lost <- bus.BatchOutcome{Sent: len(items), Err: errTestLost}
		return bustest.FanOutBatch(len(items), lost)
	}
	sends := s.Sender.PublishBatchAsync(ctx, items)
	if !s.publisher.loseAnswers {
		return sends
	}
	go func() {
		outcome := <-sends.Outcome
		lost <- bus.BatchOutcome{Sent: outcome.Sent, Err: errTestLost}
	}()
	return bustest.FanOutBatch(len(items), lost)
}

type sendLaneScene struct {
	*laneScene
	steered  *steeredPublisher
	time     *clocktest.Fake
	document string
}

func newSendLaneScene(t *testing.T) *sendLaneScene {
	t.Helper()
	fake := clocktest.New(time.Now())
	return newSendLaneSceneOn(t, fake, fake)
}

func newSendLaneSceneOn(t *testing.T, fake *clocktest.Fake, window clock.Clock) *sendLaneScene {
	t.Helper()
	scene := &sendLaneScene{laneScene: newLaneSceneForIssue(t, "TT-1", bus.WithWindowClock(window)), time: fake}
	scene.outbox.holdClock = fake
	scene.steered = &steeredPublisher{Publisher: scene.publisher}
	scene.outbox.deps.Publisher = scene.steered
	scene.document = seedDocument(t, scene.database, nil, "notes", model.Actor{Kind: "user", ID: "alice"})
	return scene
}

func (s *sendLaneScene) appendOwnerEvents(t *testing.T, note string) []model.Event {
	t.Helper()
	by := model.Actor{Kind: "system", ID: "lane-writer"}
	return appendEvents(t, s.database, s.broker,
		model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: by, Payload: model.IssueEventPayload{Issue: model.Issue{Title: note}, Changed: []string{"title"}}},
		model.Event{ProjectKey: new("TT"), Type: "project.updated", Actor: by, Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: note}}},
		model.Event{ArtifactID: &s.document, Type: "artifact.version", Actor: by, Payload: model.ArtifactVersionEventPayload{ArtifactID: s.document, Name: note}},
	)
}

func (s *sendLaneScene) accessChanges(t *testing.T) []model.Event {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `select id, payload from events where type = 'project.access_changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		event := model.Event{ProjectKey: new("TT"), Type: "project.access_changed"}
		var payload model.ProjectAccessEventPayload
		err := row.Scan(&event.ID, &payload)
		event.Payload = payload
		return event, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return changes
}

func madeItsProjectPrivate(event model.Event) bool {
	change, ok := event.Payload.(model.ProjectAccessEventPayload)
	return ok && change.Visibility == model.ProjectPrivate
}

func switchVisibility(ctx context.Context, database *store.Store, broker *events.Broker, project, visibility string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, broker, project, visibility, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

func (s *sendLaneScene) switchTo(t *testing.T, visibility string) {
	t.Helper()
	if err := switchVisibility(t.Context(), s.database, s.broker, "TT", visibility); err != nil {
		t.Fatalf("make the project %s: %v", visibility, err)
	}
}

func setVisibilityAlone(ctx context.Context, database *store.Store, visibility string) error {
	_, err := database.Pool.Exec(ctx, `update projects set visibility = $1 where key = 'TT'`, visibility)
	return err
}

func (s *sendLaneScene) setAlone(t *testing.T, visibility string) {
	t.Helper()
	if err := setVisibilityAlone(t.Context(), s.database, visibility); err != nil {
		t.Fatalf("make the project %s by an SQL statement alone: %v", visibility, err)
	}
}

func (s *sendLaneScene) stamp(t *testing.T) string {
	t.Helper()
	var stamp string
	if err := s.database.Pool.QueryRow(t.Context(), `
		select visibility || '@' || (select coalesce(max(revision), 0) from project_privacy_preparations where project_key = projects.key)
		from projects where key = 'TT'`).Scan(&stamp); err != nil {
		t.Fatalf("read the project's state and newest switch: %v", err)
	}
	return stamp
}

func copiesOf(event model.Event, private bool, stamp string) []string {
	canonical := "notifications.dispatch.project.TT." + event.Type
	var public []string
	switch {
	case event.IssueKey != nil:
		canonical = "notifications.dispatch.issue.TT.TT-1." + event.Type
		public = append(public, "notifications.dispatch.issue.TT-1."+event.Type+" "+stamp)
	case event.ArtifactID != nil:
		canonical = "notifications.dispatch.document.TT.notes." + event.Type
	}
	if private {
		return []string{"private.TT." + canonical + " " + stamp}
	}
	return append(public, canonical+" "+stamp)
}

func sentCopies(t *testing.T, conn *natsgo.Conn) map[int64][]string {
	t.Helper()
	copies := map[int64][]string{}
	for _, message := range streamMessages(t, conn) {
		item := recordEnvelope(t, message.Data)
		var frame struct {
			Visibility *string `json:"sent_visibility"`
			Revision   *int64  `json:"sent_revision"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
			t.Fatalf("decode the frame on %s: %v", message.Subject, err)
		}
		stamp := "unstamped"
		if frame.Visibility != nil && frame.Revision != nil {
			stamp = fmt.Sprintf("%s@%d", *frame.Visibility, *frame.Revision)
		}
		id := sourceEventID(t, item)
		copies[id] = append(copies[id], message.Subject+" "+stamp)
	}
	return copies
}

func requireSentCopies(t *testing.T, got map[int64][]string, want map[int64][]string) {
	t.Helper()
	for _, copies := range []map[int64][]string{got, want} {
		for _, subjects := range copies {
			slices.Sort(subjects)
		}
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the stream holds %v, want %v", got, want)
	}
}

func recordCopies(record recordRow, private bool) []string {
	copies := []string{"notifications.dispatch.record.TT.TT-1." + record.typ + " unstamped"}
	if record.typ == model.PlanRecordedEventType {
		copies = append(copies, "notifications.dispatch.issue.TT.TT-1."+report.TaskDependencyChangedEvent+" unstamped")
	}
	if private {
		for i := range copies {
			copies[i] = "private.TT." + copies[i]
		}
	}
	return copies
}

func turnPrivateAndPublicAgain(t *testing.T, s *sendLaneScene) {
	t.Helper()
	s.switchTo(t, model.ProjectPrivate)
	s.switchTo(t, model.ProjectPublic)
}

// eventStoreTakes is each copy that the event store's own durable gets from the stream, as the
// event's id and the copy's subject.
func eventStoreTakes(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	config := bus.ClickHouseDurableConfig()
	durable, err := js.AddConsumer(bus.Stream, &config)
	if err != nil {
		t.Fatalf("make the event store's durable: %v", err)
	}
	if durable.NumPending == 0 {
		return nil
	}
	sub, err := js.PullSubscribe("", bus.ClickHouseDurable, natsgo.Bind(bus.Stream, bus.ClickHouseDurable))
	if err != nil {
		t.Fatalf("bind to the event store's durable: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	messages, err := sub.Fetch(int(durable.NumPending), natsgo.Context(testwait.Context(t)))
	if err != nil || uint64(len(messages)) != durable.NumPending {
		t.Fatalf("the event store's durable gave %d messages, want %d: %v", len(messages), durable.NumPending, err)
	}
	var taken []string
	for _, message := range messages {
		taken = append(taken, fmt.Sprintf("%d %s", envelopeEventID(t, message.Data), message.Subject))
	}
	slices.Sort(taken)
	return taken
}

// TestAQueuedEventTakesTheLaneAndTheStampOfItsProjectAtTheSend writes an issue, a project and a
// document event, changes the project's visibility, writes three more and sends them all. The event of
// a change to private is written in private, so it stays there. In two rows no event says what its
// project was at the write, as one of an earlier build does not.
func TestAQueuedEventTakesTheLaneAndTheStampOfItsProjectAtTheSend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*testing.T, *sendLaneScene)
		unsaid  bool
		private bool
		stamp   string
	}{
		{"a project that never had a switch", func(*testing.T, *sendLaneScene) {}, false, false, "public@0"},
		{"a project that never had a switch, its state at the write unsaid", func(*testing.T, *sendLaneScene) {}, true, false, "public@0"},
		{"made private", func(t *testing.T, s *sendLaneScene) { s.switchTo(t, model.ProjectPrivate) }, false, true, ""},
		{"made private by an SQL statement alone", func(t *testing.T, s *sendLaneScene) { s.setAlone(t, model.ProjectPrivate) }, false, true, "private@0"},
		{"public once again", turnPrivateAndPublicAgain, false, false, ""},
		{"public once again, its state at the write unsaid", turnPrivateAndPublicAgain, true, true, ""},
		{"public in its row and private in its newest switch", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.setAlone(t, model.ProjectPublic)
		}, false, true, ""},
		{"private in its row and public in its newest switch", func(t *testing.T, s *sendLaneScene) {
			turnPrivateAndPublicAgain(t, s)
			s.setAlone(t, model.ProjectPrivate)
		}, false, true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			written := scene.appendOwnerEvents(t, "queued before the change")
			row.change(t, scene)
			written = append(written, scene.appendOwnerEvents(t, "written after the change")...)
			written = append(written, scene.accessChanges(t)...)
			stamp := scene.stamp(t)
			if row.stamp != "" && stamp != row.stamp {
				t.Fatalf("control: the project stands at %s, want %s", stamp, row.stamp)
			}
			if row.unsaid {
				if _, err := scene.database.Pool.Exec(t.Context(), `update events set private_at_write = null`); err != nil {
					t.Fatalf("take what the events say of their write away: %v", err)
				}
			}
			scene.scan(t).await(t)
			copies := func(event model.Event) []string {
				return copiesOf(event, row.private || madeItsProjectPrivate(event), stamp)
			}
			want := map[int64][]string{}
			for _, event := range written {
				want[event.ID] = copies(event)
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for _, event := range written {
				var sent []string
				for _, copied := range copies(event) {
					subject, _, _ := strings.Cut(copied, " ")
					sent = append(sent, subject)
				}
				if done := readEventRow(t, scene.database, event.ID); done.publishedAt == nil || !slices.Equal(done.destinations, sent) {
					t.Fatalf("event %d is recorded as %+v, want it published on %v", event.ID, done, sent)
				}
			}
		})
	}
}

// TestAHeldBatchTakesTheLaneOfItsProjectWhenEachSendLeaves changes the project's visibility while
// the running outbox, its hold kept, holds a batch that it has read. A batch written in private
// stays there once the project is public, and the event store's durable gets no copy of it.
func TestAHeldBatchTakesTheLaneOfItsProjectWhenEachSendLeaves(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		from, to      string
		firstSendGoes bool
	}{
		{"held before its first send, and private meanwhile", model.ProjectPublic, model.ProjectPrivate, false},
		{"held after its first send, and private meanwhile", model.ProjectPublic, model.ProjectPrivate, true},
		{"held before its first send, and public meanwhile", model.ProjectPrivate, model.ProjectPublic, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			if row.from == model.ProjectPrivate {
				scene.switchTo(t, model.ProjectPrivate)
				scene.scan(t).await(t)
			}
			before, earlier := scene.stamp(t), sentCopies(t, scene.conn)
			written := scene.appendOwnerEvents(t, "held")
			writeRecordPair(t, scene.database, scene.broker, "TT", "TT-1")
			records := recordRowsOf(t, scene.database, "TT-1")
			changeWhileHeld := sync.OnceFunc(func() {
				if err := switchVisibility(t.Context(), scene.database, scene.broker, "TT", row.to); err != nil {
					t.Errorf("make the project %s while the batch is held: %v", row.to, err)
				}
				scene.time.Advance(pastTheBound)
			})
			if row.firstSendGoes {
				scene.outbox.deps.LaneWindow = 1
				scene.steered.beforeSend = func(send int) {
					if send == 2 {
						changeWhileHeld()
					}
				}
			} else {
				scene.steered.atReading = func(int) { changeWhileHeld() }
			}
			scene.scan(t).await(t)
			after := scene.stamp(t)
			want := maps.Clone(earlier)
			for _, event := range written {
				want[event.ID] = copiesOf(event, true, after)
			}
			for _, record := range records {
				want[record.id] = recordCopies(record, true)
			}
			for _, change := range scene.accessChanges(t) {
				if want[change.ID] == nil {
					want[change.ID] = copiesOf(change, madeItsProjectPrivate(change), after)
				}
			}
			if row.firstSendGoes {
				want[written[0].ID] = append(copiesOf(written[0], false, before)[:1:1], want[written[0].ID]...)
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			var public []string
			for id, copies := range want {
				for _, copied := range copies {
					if subject, _, _ := strings.Cut(copied, " "); !strings.HasPrefix(subject, contracts.PrivatePrefix) {
						public = append(public, fmt.Sprintf("%d %s", id, subject))
					}
				}
			}
			slices.Sort(public)
			if taken := eventStoreTakes(t, scene.conn); !slices.Equal(taken, public) {
				t.Fatalf("the event store's durable gets %v, want %v", taken, public)
			}
			for id := range want {
				if done := readEventRow(t, scene.database, id); done.publishedAt == nil || done.attempts != 0 {
					t.Fatalf("event %d is left as %+v, want it published with no attempt counted", id, done)
				}
			}
		})
	}
}

// TestASendWhoseReadingEndsBeforeTheBussLastCheckIsDecidedAgain makes the project private, and ends
// the life of the reading that chose the public subjects, as the bus reads its clock for the last
// time before the first write.
func TestASendWhoseReadingEndsBeforeTheBussLastCheckIsDecidedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		laneWindow, events int
		clockReads         int64
	}{
		{"a single send", 1, 1, 4},
		{"a fast batch", 200, 3, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			var scene *sendLaneScene
			var left atomic.Int64
			scene = newSendLaneSceneOn(t, fake, clocktest.WithNow(fake, func() time.Time {
				if left.Add(-1) == 0 {
					if err := switchVisibility(t.Context(), scene.database, scene.broker, "TT", model.ProjectPrivate); err != nil {
						t.Errorf("make the project private: %v", err)
					}
					fake.Advance(pastTheBound)
				}
				return fake.Now()
			}))
			scene.outbox.deps.LaneWindow = row.laneWindow
			scene.steered.beforeSend = func(send int) {
				if send == 1 {
					left.Store(row.clockReads)
				}
			}
			written := make([]model.Event, row.events)
			for i := range written {
				written[i] = model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: model.Actor{Kind: "system", ID: "lane-writer"},
					Payload: model.IssueEventPayload{Issue: model.Issue{Title: fmt.Sprintf("title %d", i)}, Changed: []string{"title"}}}
			}
			written = appendEvents(t, scene.database, scene.broker, written...)
			scene.scan(t).await(t)
			if left.Load() > 0 {
				t.Fatalf("control: the bus read its clock %d times too few for the change to land", left.Load())
			}
			if calls, _ := scene.publisher.snapshot(); row.laneWindow > 1 && (len(calls) == 0 || calls[0].outcome.Sent != 0 || !errors.Is(calls[0].outcome.Err, bus.ErrWindowDeadline)) {
				t.Fatalf("control: the first fast batch is %+v, want one that its deadline stopped before its first message", calls)
			}
			want := map[int64][]string{}
			for _, event := range append(slices.Clone(written), scene.accessChanges(t)...) {
				want[event.ID] = copiesOf(event, true, scene.stamp(t))
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for id := range want {
				if done := readEventRow(t, scene.database, id); done.publishedAt == nil || done.attempts != 0 {
					t.Fatalf("event %d is left as %+v, want it published with no attempt counted", id, done)
				}
			}
		})
	}
}

// TestABatchUnderAFreshReadingMayFinishInPublicAndTheNextEventIsPrivateFromTheFirstOn changes the
// project's visibility once the batch has its reading, with no time passed, and writes the next
// event at once after it.
func TestABatchUnderAFreshReadingMayFinishInPublicAndTheNextEventIsPrivateFromTheFirstOn(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	before := scene.stamp(t)
	written := scene.appendOwnerEvents(t, "sent under a reading from before the change")
	writeRecordPair(t, scene.database, scene.broker, "TT", "TT-1")
	records := recordRowsOf(t, scene.database, "TT-1")
	scene.steered.atReading = func(reading int) {
		if reading != 1 {
			return
		}
		if err := switchVisibility(t.Context(), scene.database, scene.broker, "TT", model.ProjectPrivate); err != nil {
			t.Errorf("make the project private: %v", err)
		}
	}
	scene.scan(t).await(t)
	next := append(scene.appendOwnerEvents(t, "written at once after the change"), scene.accessChanges(t)...)
	scene.scan(t).await(t)
	want := map[int64][]string{}
	for _, event := range written {
		want[event.ID] = copiesOf(event, false, before)
	}
	for _, record := range records {
		want[record.id] = recordCopies(record, false)
	}
	for _, event := range next {
		want[event.ID] = copiesOf(event, true, scene.stamp(t))
	}
	requireSentCopies(t, sentCopies(t, scene.conn), want)
}

// TestARetryOnTheOtherLaneStoresNoCopyUnderAKnownMessageID sends three issue, project and document
// events each and two Legion records, loses the messages or only the answers about their stored
// copies, changes the project's visibility and sends them all again. Each private copy has the message
// id of its public project-keyed copy, so the stream drops the repeat. What was written in private
// goes on the private lane again and has no public copy, though the project is public.
func TestARetryOnTheOtherLaneStoresNoCopyUnderAKnownMessageID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, from, to string
		stored         bool
	}{
		{"the project turns private", model.ProjectPublic, model.ProjectPrivate, true},
		{"the project turns public", model.ProjectPrivate, model.ProjectPublic, true},
		{"the project turns public, and the stream has no copy yet", model.ProjectPrivate, model.ProjectPublic, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			wasPrivate := row.from == model.ProjectPrivate
			if wasPrivate {
				scene.switchTo(t, model.ProjectPrivate)
				scene.scan(t).await(t)
			}
			want := sentCopies(t, scene.conn)
			var written []model.Event
			for number := range 3 {
				written = append(written, scene.appendOwnerEvents(t, fmt.Sprintf("answer %d lost", number))...)
			}
			writeRecordPair(t, scene.database, scene.broker, "TT", "TT-1")
			records := recordRowsOf(t, scene.database, "TT-1")
			scene.steered.loseAnswers, scene.steered.loseMessages = row.stored, !row.stored
			scene.scan(t).await(t)
			unanswered := map[int64][]string{}
			for _, event := range written {
				unanswered[event.ID] = copiesOf(event, wasPrivate, scene.stamp(t))
			}
			for _, record := range records {
				unanswered[record.id] = recordCopies(record, wasPrivate)
			}
			if row.stored {
				maps.Copy(want, unanswered)
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for id := range unanswered {
				if owed := readEventRow(t, scene.database, id); owed.publishedAt != nil || len(owed.destinations) != 0 {
					t.Fatalf("control: event %d, whose answers were lost, is recorded as %+v", id, owed)
				}
			}
			scene.steered.loseAnswers, scene.steered.loseMessages = false, false
			scene.switchTo(t, row.to)
			scene.makeDue(t)
			scene.scan(t).await(t)
			if !row.stored {
				for _, event := range written {
					want[event.ID] = copiesOf(event, true, scene.stamp(t))
				}
				for _, record := range records {
					want[record.id] = recordCopies(record, true)
				}
			}
			for _, change := range scene.accessChanges(t) {
				if want[change.ID] == nil {
					want[change.ID] = copiesOf(change, madeItsProjectPrivate(change), scene.stamp(t))
				}
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for id := range want {
				if done := readEventRow(t, scene.database, id); done.publishedAt == nil {
					t.Fatalf("the retry left event %d owed: %+v", id, done)
				}
			}
		})
	}
}

const wokenIssueWake = "notifications.dispatch.issue.BB.BB-1." + report.TaskDependencyChangedEvent + " unstamped"

var wakeSourceMarks = []string{"TT-1", "TT", "Name of the source project", "Title of the source issue", "dependency-source", "source-task"}

// appendWakeSource writes the event of TT-1 that wakes BB-1, an issue of a public project, which
// target ties to TT-1. Each of wakeSourceMarks names that source.
func (s *sendLaneScene) appendWakeSource(t *testing.T, target func(*sendLaneScene, *testing.T)) model.Event {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		update projects set name = 'Name of the source project' where key = 'TT';
		update issues set title = 'Title of the source issue' where key = 'TT-1';
		insert into projects (key, name, default_assignee) values ('BB', 'Woken project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('BB-1', 'BB', 1, 'Woken issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	target(s, t)
	return appendEvent(t, s.database, s.broker, model.Event{IssueKey: new("TT-1"), Project: "TT", Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: report.TaskChanged{Task: "source-task"}})
}

func (s *sendLaneScene) planWaitsForTheSource(*testing.T) {
	s.outbox.deps.TaskPlanDependents = eachSource(func(_ context.Context, _ store.Queryer, source string) ([]string, error) {
		if source == "TT-1" {
			return []string{"BB-1"}, nil
		}
		return nil, nil
	})
}

func (s *sendLaneScene) teamHoldsTheSourcesTask(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		with slot as (
			insert into workflow_task_slots (issue_key, task_key, task_id, attempt)
			values ('TT-1', 'default/source-task', 'source-task', gen_random_uuid())
			returning issue_key, task_key, task_id, attempt
		)
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		select issue_key, attempt, task_key, task_id, gen_random_uuid(), 'BB', 'plan', 1,
			'{"id":"source-task","role":"implementer","team_issue":"BB-1"}' from slot`); err != nil {
		t.Fatalf("give the source's task to the team of BB-1: %v", err)
	}
}

func (s *sendLaneScene) requireOneWakeWithNoMarkOfItsSource(t *testing.T) {
	t.Helper()
	var wakes []string
	for _, message := range streamMessages(t, s.conn) {
		if strings.HasSuffix(message.Subject, "."+report.TaskDependencyChangedEvent) {
			wakes = append(wakes, fmt.Sprintf("%s %v %s", message.Subject, message.Header, message.Data))
		}
	}
	if len(wakes) != 1 {
		t.Fatalf("the stream holds the wakes %q, want one", wakes)
	}
	for _, mark := range wakeSourceMarks {
		if strings.Contains(wakes[0], mark) {
			t.Errorf("the wake names %q of its source: %s", mark, wakes[0])
		}
	}
}

// TestAWakeTakesItsTargetsLaneAndNamesNothingOfItsSource wakes an issue of another project, whose
// plan waits for the source or whose team holds a task of it, with one of the two projects private.
// While the previous build may still publish, the wake goes out under the source's own event. Once
// it may not, a private source wakes the issue by an event that the woken issue owns. For the plan,
// the projects' visibility is unreadable at the first try.
func TestAWakeTakesItsTargetsLaneAndNamesNothingOfItsSource(t *testing.T) {
	t.Parallel()
	const publicWake, privateWake = wokenIssueWake, "private.BB." + wokenIssueWake
	for _, row := range []struct {
		name        string
		target      func(*sendLaneScene, *testing.T)
		private     string
		unreadFirst bool
		stateOnly   bool
		wake        string
	}{
		{"a plan waits for a private source, unread at first", (*sendLaneScene).planWaitsForTheSource, "TT", true, false, publicWake},
		{"a plan of a private project waits for the source, unread at first", (*sendLaneScene).planWaitsForTheSource, "BB", true, false, privateWake},
		{"a team holds a task of a private source", (*sendLaneScene).teamHoldsTheSourcesTask, "TT", false, false, publicWake},
		{"a team of a private project holds a task of the source", (*sendLaneScene).teamHoldsTheSourcesTask, "BB", false, false, privateWake},
		{"state only, a plan waits for a private source", (*sendLaneScene).planWaitsForTheSource, "TT", false, true, publicWake},
		{"state only, a team holds a task of a private source", (*sendLaneScene).teamHoldsTheSourcesTask, "TT", false, true, publicWake},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			source := scene.appendWakeSource(t, row.target)
			if err := switchVisibility(t.Context(), scene.database, scene.broker, row.private, model.ProjectPrivate); err != nil {
				t.Fatalf("make the project %s private: %v", row.private, err)
			}
			if row.stateOnly {
				activateStateOnly(t, scene.database)
			}
			if row.unreadFirst {
				answerAgain := failVisibilityReadings(t, scene.database)
				scene.scan(t).await(t)
				if copies := sentCopies(t, scene.conn); len(copies) != 0 {
					t.Fatalf("a send left with its project's visibility unread: %v", copies)
				}
				if held := readEventRow(t, scene.database, source.ID); held.publishedAt != nil || held.attempts != 0 || held.nextAttempt == nil {
					t.Fatalf("the source is left as %+v, want it waiting with no attempt counted", held)
				}
				answerAgain()
				scene.makeDue(t)
			}
			scene.scan(t).await(t)
			hidden, waker := row.private == "TT", source.ID
			if row.stateOnly {
				if waker, _ = readBB1Pair(t, scene.database, source.ID); waker == 0 || waker == source.ID {
					t.Fatalf("the private source wakes BB-1 by event %d, want an event of BB-1", waker)
				}
			}
			want := map[int64][]string{source.ID: copiesOf(source, hidden, scene.stamp(t))}
			want[waker] = append(want[waker], row.wake)
			sent, got := sentCopies(t, scene.conn), map[int64][]string{}
			for id := range want {
				got[id] = sent[id]
			}
			requireSentCopies(t, got, want)
			scene.requireOneWakeWithNoMarkOfItsSource(t)
			for id, copies := range want {
				if done := readTaskWakeDelivery(t, scene.database, id); done.publishedAt == nil || done.attempts != 0 || len(done.destinations) != len(copies) {
					t.Fatalf("event %d is left as %+v, want it published on the subjects of %v", id, done, copies)
				}
			}
		})
	}
}

// TestAWakeWithinAProjectStaysPrivateWithItsSourceAndAWakeOfAnotherDoesNot writes, in a private
// project, an event that wakes an issue of that project and one of a public project that was private
// before, and sends the wakes once the source's project is public.
func TestAWakeWithinAProjectStaysPrivateWithItsSourceAndAWakeOfAnotherDoesNot(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	source := scene.appendWakeSource(t, func(s *sendLaneScene, t *testing.T) {
		if _, err := s.database.Pool.Exec(t.Context(), `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('TT-2', 'TT', 2, 'Woken issue beside the source', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
			t.Fatal(err)
		}
		s.outbox.deps.TaskPlanDependents = eachSource(func(context.Context, store.Queryer, string) ([]string, error) {
			return []string{"TT-2", "BB-1"}, nil
		})
		for _, change := range []struct{ project, visibility string }{
			{"BB", model.ProjectPrivate}, {"BB", model.ProjectPublic}, {"TT", model.ProjectPrivate},
		} {
			if err := switchVisibility(t.Context(), s.database, s.broker, change.project, change.visibility); err != nil {
				t.Fatalf("make the project %s %s: %v", change.project, change.visibility, err)
			}
		}
	})
	scene.switchTo(t, model.ProjectPublic)
	scene.scan(t).await(t)
	want := append(copiesOf(source, true, scene.stamp(t)), wokenIssueWake,
		"private.TT.notifications.dispatch.issue.TT.TT-2."+report.TaskDependencyChangedEvent+" unstamped")
	requireSentCopies(t, map[int64][]string{source.ID: sentCopies(t, scene.conn)[source.ID]}, map[int64][]string{source.ID: want})
	if done := readEventRow(t, scene.database, source.ID); done.publishedAt == nil || len(done.destinations) != len(want) {
		t.Fatalf("the source is left as %+v, want it published on the subjects of %v", done, want)
	}
}

// TestACopyBehindAnEventOfAnUnknownProjectIsHeldWithIt parks a session's copy behind the topic send
// of an event whose project the database does not have.
func TestACopyBehindAnEventOfAnUnknownProjectIsHeldWithIt(t *testing.T) {
	t.Parallel()
	deps := Deps{Store: storetest.Open(t), Publisher: &recordingPublisher{}}
	deps.lanes = newLanes(func() {})
	topics := laneStateChainOf("GONE-1", destination{subject: laneStateTopic("GONE-1"), lane: &ownerLane{project: "GONE"}})
	copies := laneStateChainOf("GONE-1", destination{subject: contracts.LegacyAgentSubject("lane-reader")})
	topic, behind := topics.sends[0], numberedFrom(2, copies).sends[0]
	behind.after = topic
	sender := &laneStateSender{}

	sendChains(t.Context(), deps, unfenced{}, uuid.Nil, sender, []*chain{topics, copies}, func([]string) {})

	if topic.state != waiting || !errors.Is(topic.err, errVisibilityUnread) || behind.state != held || behind.heldBy != topic.event {
		t.Fatalf("the topic send settled %d (%v) and the copy behind it %d, want the first waiting and the second held by it", topic.state, topic.err, behind.state)
	}
	if len(sender.plain) != 0 {
		t.Fatalf("the batch sent %+v of an event whose project is not known", sender.plain)
	}
	if settled := deps.settleEvent(topic.event, false); settled.state != blocked || settled.delay == nil || *settled.delay != mentionPendingDelay {
		t.Fatalf("the event settled %+v, want it blocked for %s", settled, mentionPendingDelay)
	}
}

// TestASendWhoseReadingsKeepExpiringWaitsWithNoAttemptCounted passes the life of each reading before
// the send that it decides can leave.
func TestASendWhoseReadingsKeepExpiringWaitsWithNoAttemptCounted(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	written := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("TT-1"), Type: "issue.updated",
		Actor: model.Actor{Kind: "system", ID: "lane-writer"}, Payload: model.IssueEventPayload{Issue: model.Issue{Title: "never sent in time"}, Changed: []string{"title"}}})
	scene.steered.atReading = func(int) { scene.time.Advance(visibilityReadingLife) }
	scene.scan(t).await(t)
	if copies := sentCopies(t, scene.conn); len(copies) != 0 {
		t.Fatalf("a send left after the life of its reading: %v", copies)
	}
	if scene.steered.readings != visibilityReadings {
		t.Fatalf("the batch made %d readings, want %d", scene.steered.readings, visibilityReadings)
	}
	if held := readEventRow(t, scene.database, written.ID); held.publishedAt != nil || held.attempts != 0 || held.nextAttempt == nil {
		t.Fatalf("the event is left as %+v, want it waiting with no attempt counted", held)
	}
	scene.steered.atReading = nil
	scene.makeDue(t)
	scene.scan(t).await(t)
	requireSentCopies(t, sentCopies(t, scene.conn), map[int64][]string{written.ID: copiesOf(written, false, "public@0")})
}

// TestASendWhoseLaneAlternatesWaitsAfterAsManyExpiredReadings changes the project's visibility, and
// passes the life of the reading, before each send that a reading decides can leave.
func TestASendWhoseLaneAlternatesWaitsAfterAsManyExpiredReadings(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	written := appendEvent(t, scene.database, scene.broker, titleEvent("TT-1", "never sent in time"))
	scene.steered.atReading = func(reading int) {
		next := model.ProjectPrivate
		if reading%2 == 0 {
			next = model.ProjectPublic
		}
		if err := setVisibilityAlone(t.Context(), scene.database, next); err != nil {
			t.Errorf("make the project %s: %v", next, err)
		}
		scene.time.Advance(visibilityReadingLife)
	}
	scene.scan(t).await(t)
	if copies := sentCopies(t, scene.conn); len(copies) != 0 {
		t.Fatalf("a send left after the life of its reading: %v", copies)
	}
	if scene.steered.readings != 3 {
		t.Fatalf("the batch made %d readings, want 3, for the public lane, the private one and the public one again", scene.steered.readings)
	}
	if held := readEventRow(t, scene.database, written.ID); held.publishedAt != nil || held.attempts != 0 || held.nextAttempt == nil {
		t.Fatalf("the event is left as %+v, want it waiting with no attempt counted", held)
	}
	scene.steered.atReading = nil
	scene.setAlone(t, model.ProjectPublic)
	scene.makeDue(t)
	scene.scan(t).await(t)
	requireSentCopies(t, sentCopies(t, scene.conn), map[int64][]string{written.ID: copiesOf(written, false, scene.stamp(t))})
}

func failVisibilityReadings(t *testing.T, database *store.Store) (answerAgain func()) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `alter table project_privacy_preparations rename to project_privacy_preparations_unreadable`); err != nil {
		t.Fatalf("take the projects' switches away: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `alter table project_privacy_preparations_unreadable rename to project_privacy_preparations`); err != nil {
			t.Fatalf("put the projects' switches back: %v", err)
		}
	}
}

func hangVisibilityReadings(t *testing.T, database *store.Store) (answerAgain func()) {
	t.Helper()
	lock, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the projects' switches: %v", err)
	}
	t.Cleanup(func() { _ = lock.Rollback(context.Background()) })
	if _, err := lock.Exec(t.Context(), `lock table project_privacy_preparations in access exclusive mode`); err != nil {
		t.Fatalf("lock the projects' switches: %v", err)
	}
	return func() {
		t.Helper()
		if err := lock.Rollback(t.Context()); err != nil {
			t.Fatalf("release the projects' switches: %v", err)
		}
	}
}

// TestAVisibilityReadingThatFailsOrHangsIsMadeOnceForItsWholeBatch takes the answer about the
// projects' visibility away while a batch holds an agent's message, the events of 21 owners and a
// dependency wake, and gives it back for the next batch.
func TestAVisibilityReadingThatFailsOrHangsIsMadeOnceForItsWholeBatch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		stopAnswers func(*testing.T, *store.Store) (answerAgain func())
	}{
		{"it fails", failVisibilityReadings},
		{"it hangs", hangVisibilityReadings},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			scene := newSendLaneScene(t)
			if _, err := scene.database.Pool.Exec(ctx, `update issues set route = $1 where key = 'TT-1'`, "session:"+laneReader); err != nil {
				t.Fatalf("route the issue to an agent: %v", err)
			}
			alice := model.Actor{Kind: "user", ID: "alice"}
			message := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("TT-1"), Type: "message.created", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: "lane-message", IssueKey: new("TT-1"), Body: "for the agent"}}})
			agentCopy := laneReaderSubject() + " unstamped"
			want := map[int64][]string{message.ID: append(copiesOf(message, false, "public@0"), agentCopy)}
			versions := make([]model.Event, 20)
			for number := range versions {
				document := seedDocument(t, scene.database, nil, fmt.Sprintf("notes-%d", number), alice)
				versions[number] = model.Event{ArtifactID: &document, Type: "artifact.version", Actor: model.Actor{Kind: "system", ID: "lane-writer"},
					Payload: model.ArtifactVersionEventPayload{ArtifactID: document}}
			}
			for number, version := range appendEvents(t, scene.database, scene.broker, versions...) {
				want[version.ID] = []string{fmt.Sprintf("notifications.dispatch.document.TT.notes-%d.artifact.version public@0", number)}
			}
			source := scene.appendWakeSource(t, (*sendLaneScene).planWaitsForTheSource)
			want[source.ID] = append(copiesOf(source, false, "public@0"), wokenIssueWake)
			queries := &statementTracer{}
			deps := scene.outbox.deps
			deps.Store, deps.laneClock = tracedStore(t, scene.database, queries), scene.time.Now
			runBatch := func() {
				t.Helper()
				before := len(queries.matching("project_privacy_preparations"))
				if _, err := scanBatch(ctx, deps, unfenced{}, scene.outbox.instance); err != nil {
					t.Fatalf("run the batch: %v", err)
				}
				if made := len(queries.matching("project_privacy_preparations")) - before; made != 1 {
					t.Fatalf("the batch asked for its projects' visibility %d times, want once", made)
				}
			}

			answerAgain := row.stopAnswers(t, scene.database)
			runBatch()
			requireSentCopies(t, sentCopies(t, scene.conn), map[int64][]string{message.ID: {agentCopy}})
			for id := range want {
				if held := readEventRow(t, scene.database, id); held.publishedAt != nil || held.attempts != 0 || held.nextAttempt == nil {
					t.Fatalf("event %d is left as %+v, want it waiting with no attempt counted", id, held)
				}
			}

			answerAgain()
			scene.makeDue(t)
			runBatch()
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for id := range want {
				if done := readEventRow(t, scene.database, id); done.publishedAt == nil || done.attempts != 0 {
					t.Fatalf("event %d is left as %+v, want it published with no attempt counted", id, done)
				}
			}
		})
	}
}

// TestAPrivateProjectsEventsReachItsOwnReadersAlone sends each family of events under the
// publisher's production grant to a reader of public subjects and to one of the private project.
func TestAPrivateProjectsEventsReachItsOwnReadersAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	hub := newPrivateRecordHub(t, recordGrant())
	public := privateRecordReceipts(t, hub.readerA, "notifications.dispatch.>", "private.AA.notifications.>")
	private := privateRecordReceipts(t, hub.readerB, "private.BB.notifications.>")
	database, broker := storetest.Open(t), events.NewBroker()
	seedRecordProjects(t, database)
	if err := switchVisibility(ctx, database, broker, "BB", model.ProjectPublic); err != nil {
		t.Fatal(err)
	}
	documents := map[string]string{}
	for _, project := range []string{"AA", "BB"} {
		var id string
		if err := database.Pool.QueryRow(ctx, `insert into artifacts (project_key, slug, name, kind, created_by)
			values ($1, 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, project).Scan(&id); err != nil {
			t.Fatal(err)
		}
		documents[project] = id
	}
	by := model.Actor{Kind: "system", ID: "lane-writer"}
	appendFamilies := func(project, note string) {
		appendEvents(t, database, broker,
			model.Event{IssueKey: new(project + "-1"), Type: "issue.updated", Actor: by, Payload: model.IssueEventPayload{Issue: model.Issue{Title: project + note}}},
			model.Event{ProjectKey: new(project), Type: "project.updated", Actor: by, Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: project + note}}},
			model.Event{ArtifactID: new(documents[project]), Type: "artifact.version", Actor: by, Payload: model.ArtifactVersionEventPayload{ArtifactID: documents[project], Name: project + note}},
		)
	}
	appendFamilies("AA", " open")
	appendFamilies("BB", " queued")
	if err := switchVisibility(ctx, database, broker, "BB", model.ProjectPrivate); err != nil {
		t.Fatal(err)
	}
	appendFamilies("BB", " after")
	holding(t, Deps{Store: database, Publisher: hub.publisher(t), Broker: broker}).scan(ctx, unfenced{})

	const publicBarrier = "notifications.dispatch.project.AA.lane_barrier"
	const privateBarrier = "private.BB.notifications.dispatch.project.BB.lane_barrier"
	for _, subject := range []string{publicBarrier, privateBarrier} {
		if err := hub.admin.Publish(subject, []byte("barrier")); err != nil {
			t.Fatal(err)
		}
	}
	flushSubscriber(t, hub.admin)
	open := readPrivateRecordBarrier(t, public, publicBarrier)
	if len(open) != 4 {
		t.Fatalf("the reader of public subjects received %d frames, want the public project's four", len(open))
	}
	for _, message := range open {
		if strings.Contains(message.Subject+string(message.Data), "BB") {
			t.Fatalf("the reader of public subjects received %s on %s", message.Data, message.Subject)
		}
	}
	bySubject := map[string][]int64{}
	for _, message := range readPrivateRecordBarrier(t, private, privateBarrier) {
		bySubject[message.Subject] = append(bySubject[message.Subject], sourceEventID(t, recordEnvelope(t, message.Data)))
	}
	want := map[string]int{
		"private.BB.notifications.dispatch.issue.BB.BB-1.issue.updated":        2,
		"private.BB.notifications.dispatch.project.BB.project.updated":         2,
		"private.BB.notifications.dispatch.project.BB.project.access_changed":  2,
		"private.BB.notifications.dispatch.document.BB.notes.artifact.version": 2,
	}
	if len(bySubject) != len(want) {
		t.Fatalf("the private project's reader received %v, want %v", bySubject, want)
	}
	for subject, count := range want {
		if ids := bySubject[subject]; len(ids) != count || !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != count {
			t.Fatalf("the private project's reader received %v on %s, want %d events once each in order", ids, subject, count)
		}
	}
}

// TestAStampedCopyKeepsItsFrame stamps an event's own frame and its stand-in, and no record or wake.
func TestAStampedCopyKeepsItsFrame(t *testing.T) {
	t.Parallel()
	event := model.Event{ID: 91, IssueKey: new("TT-1"), Project: "TT", Type: "issue.updated", Payload: model.IssueEventPayload{Issue: model.Issue{Title: strings.Repeat("x", 2*model.StandInFieldBytes)}}}
	item, subjects, err := Envelope(event, "")
	if err != nil {
		t.Fatal(err)
	}
	reading := &visibilityReading{until: fixtureTime.Add(time.Second), projects: map[string]access.ProjectPrivacy{
		"TT": {Exists: true, Private: true, Newest: 1767225600000001, NewestState: "committed"},
	}}
	lanes := &ownerLanes{deps: Deps{laneClock: func() time.Time { return fixtureTime }}, reading: reading}
	place := func(send *chainSend) contracts.Envelope {
		t.Helper()
		if err := lanes.place(t.Context(), &chain{sends: []*chainSend{send}}, 1); err != nil {
			t.Fatal(err)
		}
		return routedEnvelope(send)
	}
	send := &chainSend{event: &batchEvent{pendingEvent: pendingEvent{event: event}, item: item}, dest: destination{subject: subjects[1], lane: &ownerLane{project: "TT"}}}
	whole := place(send)
	standIn := standInEnvelope(item)
	send.standIn = &standIn
	for name, copied := range map[string]contracts.Envelope{"whole": whole, "stand-in": routedEnvelope(send)} {
		var frame map[string]json.RawMessage
		if err := json.Unmarshal([]byte(copied.Payload), &frame); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(frame["sent_visibility"]) != `"private"` || string(frame["sent_revision"]) != "1767225600000001" ||
			string(frame["id"]) != "91" || string(frame["project"]) != `"TT"` || string(frame["type"]) != `"issue.updated"` {
			t.Errorf("%s copy's frame is %s", name, copied.Payload)
		}
	}
	record := &chainSend{event: &batchEvent{pendingEvent: pendingEvent{event: event, record: &recordIssue{key: "TT-1", project: "TT"}}, item: item},
		dest: destination{subject: "notifications.dispatch.record.TT.TT-1.plan.recorded", lane: &ownerLane{project: "TT"}}}
	wake := &chainSend{event: &batchEvent{pendingEvent: pendingEvent{event: event}, item: item},
		dest: destination{subject: "notifications.dispatch.issue.TT.TT-1." + report.TaskDependencyChangedEvent, envelope: &item, lane: &ownerLane{project: "TT"}}}
	for _, unstamped := range []*chainSend{record, wake} {
		public := unstamped.dest.subject
		if copied := place(unstamped); copied.Topic != "private.TT."+public || copied.Payload != item.Payload {
			t.Errorf("the copy for %s went to %s with %s", public, copied.Topic, copied.Payload)
		}
	}
}

// TestEachReadingGivesAnIssueEventTheSubjectsOfItsLane places the sends of two events of one issue
// again and again, the first of them once its copy with no project is stored.
func TestEachReadingGivesAnIssueEventTheSubjectsOfItsLane(t *testing.T) {
	t.Parallel()
	const legacy, canonical = "notifications.dispatch.issue.TT-1.issue.updated", "notifications.dispatch.issue.TT.TT-1.issue.updated"
	const private = "private.TT." + canonical
	batch := make([]*batchEvent, 2)
	for i := range batch {
		event := model.Event{ID: int64(i + 1), IssueKey: new("TT-1"), Project: "TT", Type: "issue.updated"}
		batch[i] = &batchEvent{pendingEvent: pendingEvent{event: event, owner: "TT-1", due: true}}
		for _, subject := range []string{legacy, canonical} {
			batch[i].destinationsOf = append(batch[i].destinationsOf, destination{subject: subject, id: subject, lane: &ownerLane{project: "TT"}})
		}
	}
	chains := planChains(batch)
	if len(chains) != 1 {
		t.Fatalf("one issue's events are on %d chains", len(chains))
	}
	c := chains[0]
	lanes := &ownerLanes{deps: Deps{laneClock: func() time.Time { return fixtureTime }}}
	for step, row := range []struct {
		private bool
		next    int
		want    [2][]string
	}{
		{true, 0, [2][]string{{private}, {private}}},
		{false, 0, [2][]string{{legacy, canonical}, {legacy, canonical}}},
		{true, 1, [2][]string{{legacy, private}, {private}}},
		{false, 1, [2][]string{{legacy, canonical}, {legacy, canonical}}},
	} {
		says := access.ProjectPrivacy{Exists: true, Private: row.private, NewestState: "cancelled"}
		if row.private {
			says.NewestState = "committed"
		}
		lanes.reading = &visibilityReading{projects: map[string]access.ProjectPrivacy{"TT": says}, until: fixtureTime.Add(time.Second)}
		c.next = row.next
		if err := lanes.place(t.Context(), c, DefaultLaneWindow); err != nil {
			t.Fatal(err)
		}
		var sends []string
		for i, event := range batch {
			var ofEvent, named []string
			for _, send := range event.sends {
				ofEvent = append(ofEvent, send.dest.subject)
			}
			for _, dest := range event.destinationsOf {
				named = append(named, dest.subject)
			}
			if !slices.Equal(ofEvent, row.want[i]) || !slices.Equal(named, row.want[i]) {
				t.Fatalf("step %d: event %d has sends %v and destinations %v, want %v", step, i+1, ofEvent, named, row.want[i])
			}
			sends = append(sends, row.want[i]...)
		}
		var onChain []string
		for _, send := range c.sends {
			onChain = append(onChain, send.dest.subject)
		}
		if !slices.Equal(onChain, sends) {
			t.Fatalf("step %d: the chain sends %v, want %v", step, onChain, sends)
		}
	}
}
