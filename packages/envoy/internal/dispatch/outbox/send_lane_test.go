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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const pastTheBound = 11 * time.Second

type steeredPublisher struct {
	Publisher
	mu          sync.Mutex
	batchOpens  bool
	readings    int
	sends       int
	atReading   func(reading int)
	beforeSend  func(send int)
	loseAnswers bool
}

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

func (s steeredSender) answer(sent <-chan error) <-chan error {
	if !s.publisher.loseAnswers {
		return sent
	}
	lost := make(chan error, 1)
	go func() {
		err := <-sent
		if err == nil {
			err = fmt.Errorf("test window: %w", bus.ErrNotAcknowledged)
		}
		lost <- err
	}()
	return lost
}

func (s steeredSender) PublishAsync(item contracts.Envelope) <-chan error {
	s.steer()
	return s.answer(s.Sender.PublishAsync(item))
}

func (s steeredSender) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	s.steer()
	return s.answer(s.Sender.PublishStoredAsync(subject, item, msgID))
}

func (s steeredSender) PublishBatchAsync(ctx context.Context, items []contracts.Envelope) bus.BatchSends {
	s.steer()
	sends := s.Sender.PublishBatchAsync(ctx, items)
	if !s.publisher.loseAnswers {
		return sends
	}
	lost := make(chan bus.BatchOutcome, 1)
	go func() {
		outcome := <-sends.Outcome
		lost <- bus.BatchOutcome{Sent: outcome.Sent, Err: fmt.Errorf("test window: %w", bus.ErrNotAcknowledged)}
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
		model.Event{IssueKey: new("TT-1"), Type: "issue.updated", Actor: by, Payload: map[string]any{"changed": []string{"title"}, "title": note}},
		model.Event{ProjectKey: new("TT"), Type: "project.updated", Actor: by, Payload: map[string]any{"name": note}},
		model.Event{ArtifactID: &s.document, Type: "artifact.version", Actor: by, Payload: map[string]any{"artifact_id": s.document, "note": note}},
	)
}

func (s *sendLaneScene) accessChanges(t *testing.T) []model.Event {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `select id from events where type = 'project.access_changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Event, error) {
		event := model.Event{ProjectKey: new("TT"), Type: "project.access_changed"}
		return event, row.Scan(&event.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	return changes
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

func (s *sendLaneScene) setAlone(t *testing.T, visibility string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update projects set visibility = $1 where key = 'TT'`, visibility); err != nil {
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

// TestAQueuedEventTakesTheLaneAndTheStampOfItsProjectAtTheSend writes an issue, a project and a
// document event, changes the project's visibility, writes three more and sends them all.
func TestAQueuedEventTakesTheLaneAndTheStampOfItsProjectAtTheSend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*testing.T, *sendLaneScene)
		private bool
		stamp   string
	}{
		{"a project that never had a switch", func(*testing.T, *sendLaneScene) {}, false, "public@0"},
		{"made private", func(t *testing.T, s *sendLaneScene) { s.switchTo(t, model.ProjectPrivate) }, true, ""},
		{"made private by an SQL statement alone", func(t *testing.T, s *sendLaneScene) { s.setAlone(t, model.ProjectPrivate) }, true, "private@0"},
		{"public once again", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.switchTo(t, model.ProjectPublic)
		}, false, ""},
		{"public in its row and private in its newest switch", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.setAlone(t, model.ProjectPublic)
		}, true, ""},
		{"private in its row and public in its newest switch", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.switchTo(t, model.ProjectPublic)
			s.setAlone(t, model.ProjectPrivate)
		}, true, ""},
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
			scene.scan(t).await(t)
			want := map[int64][]string{}
			for _, event := range written {
				want[event.ID] = copiesOf(event, row.private, stamp)
			}
			requireSentCopies(t, sentCopies(t, scene.conn), want)
			for _, event := range written {
				var sent []string
				for _, copied := range copiesOf(event, row.private, stamp) {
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
// the running outbox, its hold kept, holds a batch that it has read.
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
			writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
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
			after, private := scene.stamp(t), row.to == model.ProjectPrivate
			want := maps.Clone(earlier)
			for _, event := range append(slices.Clone(written), scene.accessChanges(t)...) {
				if want[event.ID] == nil {
					want[event.ID] = copiesOf(event, private, after)
				}
			}
			for _, record := range records {
				want[record.id] = recordCopies(record, private)
			}
			if row.firstSendGoes {
				want[written[0].ID] = append(copiesOf(written[0], false, before)[:1:1], want[written[0].ID]...)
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
					Payload: map[string]any{"changed": []string{"title"}, "title": fmt.Sprintf("title %d", i)}}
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
	writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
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

// TestARetryAfterItsProjectTurnsPrivateStoresNoFurtherCopy loses the answers of the stored public
// copies of three issue, project and document events each, and of two Legion records.
func TestARetryAfterItsProjectTurnsPrivateStoresNoFurtherCopy(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	var written []model.Event
	for number := range 3 {
		written = append(written, scene.appendOwnerEvents(t, fmt.Sprintf("answer %d lost", number))...)
	}
	writeRecordPair(t, newRecordAPICaller(t, scene.database, scene.broker, "TT"), "TT-1")
	records := recordRowsOf(t, scene.database, "TT-1")
	scene.steered.loseAnswers = true
	scene.scan(t).await(t)
	want := map[int64][]string{}
	for _, event := range written {
		want[event.ID] = copiesOf(event, false, scene.stamp(t))
	}
	for _, record := range records {
		want[record.id] = recordCopies(record, false)
	}
	requireSentCopies(t, sentCopies(t, scene.conn), want)
	for id := range want {
		if owed := readEventRow(t, scene.database, id); owed.publishedAt != nil || len(owed.destinations) != 0 {
			t.Fatalf("control: event %d, whose answers were lost, is recorded as %+v", id, owed)
		}
	}
	scene.steered.loseAnswers = false
	scene.switchTo(t, model.ProjectPrivate)
	scene.makeDue(t)
	scene.scan(t).await(t)
	for _, record := range records {
		want[record.id] = append(want[record.id], recordCopies(record, true)[0])
	}
	for _, event := range scene.accessChanges(t) {
		want[event.ID] = copiesOf(event, true, scene.stamp(t))
	}
	requireSentCopies(t, sentCopies(t, scene.conn), want)
	for id := range want {
		if done := readEventRow(t, scene.database, id); done.publishedAt == nil {
			t.Fatalf("the retry left event %d owed: %+v", id, done)
		}
	}
}

const waitingIssueWake = "notifications.dispatch.issue.BB.BB-1." + report.TaskDependencyChangedEvent + " unstamped"

// appendWakeSource makes BB-1, an issue of a public project, wait for TT-1, and writes the event of
// TT-1 that wakes it.
func (s *sendLaneScene) appendWakeSource(t *testing.T) model.Event {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('BB', 'Waiting project', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('BB-1', 'BB', 1, 'Waiting issue', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatal(err)
	}
	s.outbox.deps.TaskPlanDependents = eachSource(func(_ context.Context, _ store.Queryer, source string) ([]string, error) {
		if source == "TT-1" {
			return []string{"BB-1"}, nil
		}
		return nil, nil
	})
	return appendEvent(t, s.database, s.broker, model.Event{IssueKey: new("TT-1"), Project: "TT", Type: report.TaskChangedEvent,
		Actor: model.Actor{Kind: "session", ID: "dependency-source"}, Payload: report.TaskChanged{Task: "work"}})
}

func (s *sendLaneScene) requireOneWakeOfItsOwnEvent(t *testing.T, source int64) {
	t.Helper()
	var target int64
	if err := s.database.Pool.QueryRow(t.Context(), `select target_event_id from outbox_task_reconciliations where source_event_id = $1 and target_issue = 'BB-1'`,
		source).Scan(&target); err != nil {
		t.Fatalf("read the target's own event: %v", err)
	}
	for id, copies := range sentCopies(t, s.conn) {
		if id == target && !slices.Equal(copies, []string{waitingIssueWake}) || id != target && slices.Contains(copies, waitingIssueWake) {
			t.Fatalf("the stream holds %v of event %d, want one wake, of the target's own event %d", copies, id, target)
		}
	}
	for _, id := range []int64{source, target} {
		if done := readEventRow(t, s.database, id); done.publishedAt == nil || done.attempts != 0 {
			t.Fatalf("event %d is left as %+v, want it published with no attempt counted", id, done)
		}
	}
}

// TestAWakeOfAProjectThatItsNewestSwitchContradictsGoesAsTheTargetsOwnEventAtOnce wakes an issue of
// another project from one whose stored visibility and newest switch do not agree.
func TestAWakeOfAProjectThatItsNewestSwitchContradictsGoesAsTheTargetsOwnEventAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stand func(*testing.T, *sendLaneScene)
	}{
		{"public in its row beside a committed private switch", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.setAlone(t, model.ProjectPublic)
		}},
		{"private in its row beside a newest switch to public", func(t *testing.T, s *sendLaneScene) {
			s.switchTo(t, model.ProjectPrivate)
			s.switchTo(t, model.ProjectPublic)
			s.setAlone(t, model.ProjectPrivate)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newSendLaneScene(t)
			row.stand(t, scene)
			source := scene.appendWakeSource(t)
			item, _, err := Envelope(source, "", model.ProjectPublic)
			if err != nil {
				t.Fatal(err)
			}
			owed, err := readTaskWakeDestinations(t.Context(), scene.database.Pool, &batchEvent{pendingEvent: pendingEvent{event: source}, item: item},
				[]taskDependentIssue{{project: "BB", issue: "BB-1"}})
			if err != nil || len(owed) != 1 || !owed[0].unappended {
				t.Fatalf("the read of what is owed gives %+v (%v), want one wake whose event is still to append", owed, err)
			}
			scene.scan(t).await(t)
			scene.scan(t).await(t)
			scene.requireOneWakeOfItsOwnEvent(t, source.ID)
			scene.makeDue(t)
			scene.scan(t).await(t)
			scene.requireOneWakeOfItsOwnEvent(t, source.ID)
		})
	}
}

// TestAWakeWhoseSourceTurnsPrivateBeforeItLeavesGoesAsTheTargetsOwnEvent holds the wake of another
// project's issue until its source's project is private.
func TestAWakeWhoseSourceTurnsPrivateBeforeItLeavesGoesAsTheTargetsOwnEvent(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	source := scene.appendWakeSource(t)
	turnPrivate := sync.OnceFunc(func() {
		if err := switchVisibility(t.Context(), scene.database, scene.broker, "TT", model.ProjectPrivate); err != nil {
			t.Errorf("make the source's project private: %v", err)
		}
		scene.time.Advance(pastTheBound)
	})
	scene.steered.atReading = func(int) { turnPrivate() }
	scene.scan(t).await(t)
	for id, copies := range sentCopies(t, scene.conn) {
		if slices.Contains(copies, waitingIssueWake) {
			t.Fatalf("event %d of the project that is private now woke the other project: %v", id, copies)
		}
	}
	if held := readEventRow(t, scene.database, source.ID); held.publishedAt != nil || held.attempts != 0 || held.nextAttempt == nil {
		t.Fatalf("the source with an unsent wake is left as %+v, want it waiting with no attempt counted", held)
	}
	scene.makeDue(t)
	scene.scan(t).await(t)
	scene.scan(t).await(t)
	scene.requireOneWakeOfItsOwnEvent(t, source.ID)
}

// TestASendWhoseReadingsKeepExpiringWaitsWithNoAttemptCounted passes the life of each reading before
// the send that it decides can leave.
func TestASendWhoseReadingsKeepExpiringWaitsWithNoAttemptCounted(t *testing.T) {
	t.Parallel()
	scene := newSendLaneScene(t)
	written := appendEvent(t, scene.database, scene.broker, model.Event{IssueKey: new("TT-1"), Type: "issue.updated",
		Actor: model.Actor{Kind: "system", ID: "lane-writer"}, Payload: map[string]any{"changed": []string{"title"}, "title": "never sent in time"}})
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

// TestAPrivateProjectsEventsReachItsOwnReadersAlone sends each family of events under the
// publisher's production grant to a reader of public subjects and to one of the private project.
func TestAPrivateProjectsEventsReachItsOwnReadersAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	hub := newPrivateRecordHub(t, natsgrant.Dispatch(recordGrantMachine))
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
			model.Event{IssueKey: new(project + "-1"), Type: "issue.updated", Actor: by, Payload: map[string]any{"title": project + note}},
			model.Event{ProjectKey: new(project), Type: "project.updated", Actor: by, Payload: map[string]any{"name": project + note}},
			model.Event{ArtifactID: new(documents[project]), Type: "artifact.version", Actor: by, Payload: map[string]any{"note": project + note}},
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

// TestAnEnvelopesOwnerSubjectFollowsItsProjectsVisibility builds the envelope of a project and of a
// document event.
func TestAnEnvelopesOwnerSubjectFollowsItsProjectsVisibility(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		event     model.Event
		canonical string
	}{
		{model.Event{ID: 81, ProjectKey: new("BB"), Project: "BB", Type: "project.updated"}, "notifications.dispatch.project.BB.project.updated"},
		{model.Event{ID: 82, ArtifactID: new("document-1"), Project: "BB", Type: "artifact.version"}, "notifications.dispatch.document.BB.notes.artifact.version"},
	} {
		for visibility, want := range map[string]string{
			"": row.canonical, model.ProjectPublic: row.canonical, model.ProjectPrivate: "private.BB." + row.canonical, "unknown": "",
		} {
			item, subjects, err := Envelope(row.event, "notes", visibility)
			if want == "" {
				if err == nil {
					t.Errorf("visibility %q of %s built %v", visibility, row.event.Type, subjects)
				}
				continue
			}
			if err != nil || item.Topic != want || !slices.Equal(subjects, []string{want}) {
				t.Errorf("visibility %q of %s built %s on %v, %v; want %s", visibility, row.event.Type, item.Topic, subjects, err, want)
			}
			if strings.Contains(item.Payload, "sent_visibility") {
				t.Errorf("an envelope that no reading decided is stamped: %s", item.Payload)
			}
		}
	}
}

// TestAStampedCopyKeepsItsFrame stamps an event's own frame and its stand-in, and no record or wake.
func TestAStampedCopyKeepsItsFrame(t *testing.T) {
	t.Parallel()
	event := model.Event{ID: 91, IssueKey: new("TT-1"), Project: "TT", Type: "issue.updated", Payload: map[string]any{"title": strings.Repeat("x", 2*standInPayloadFieldBytes)}}
	item, subjects, err := Envelope(event, "", model.ProjectPrivate)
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
	send := &chainSend{event: &batchEvent{pendingEvent: pendingEvent{event: event}, item: item}, dest: destination{subject: subjects[0], lane: &ownerLane{project: "TT"}}}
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
