package outbox

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatsstream"
)

type endingHold struct {
	unfenced
	ended atomic.Bool
}

func (h *endingHold) Deadline() time.Time {
	if h.ended.Load() {
		return passedDeadline
	}
	return h.unfenced.Deadline()
}

func copiedComment(number int) model.Event {
	return model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: fmt.Sprintf("00000000-0000-0000-0009-%012d", number), Body: "copied"}}}
}

func copiedMessage(number int) model.Event {
	return model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("lane-message-%03d", number), IssueKey: new("T-1"), Body: "copied"}}}
}

func (s *laneScene) sendCopiesWithoutTheirAnswer(t *testing.T, count, copies int, start func()) (written []model.Event, answer func()) {
	t.Helper()
	s.routeToReader(t)
	first := s.proxy.Withhold(laneReaderSubject(), "")
	t.Cleanup(first.Drop)
	covering := s.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, uint64(2*count+copies))
	t.Cleanup(covering.Drop)
	written = s.appendEach(t, count, copiedComment)
	start()
	testwait.Receive(t, "the first event's copy, which waits for nothing", first.Held())
	s.awaitTopicsRead(t, float64(2*count))
	first.Release()
	testwait.Receive(t, "the answer that covers the session's copies held at the proxy", covering.Held())
	pings := s.proxy.Withhold("", "")
	t.Cleanup(pings.Drop)
	return written, func() {
		covering.Release()
		pings.Release()
	}
}

func (s *laneScene) takeTheRouteAway(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update issues set route = null where key = 'T-1'`); err != nil {
		t.Fatalf("take the lane's route away: %v", err)
	}
}

func (s *laneScene) serveAnEmptyLane(t *testing.T) {
	t.Helper()
	t.Cleanup(runOn(t, s.outbox))
	waitFor(t, "the first process to read an empty lane under the hold", func() bool { return s.outbox.claims.Load() > 0 })
}

func (s *laneScene) publishAsTheNextHolder(t *testing.T, hold *duty.Hold, written []model.Event) {
	t.Helper()
	if end := s.outbox.scan(t.Context(), hold); end != (scanEnd{}) {
		t.Fatalf("the next process's scan ended %+v", end)
	}
	s.assertPublishedWithoutAttempts(t, written)
}

func (s *laneScene) requireFenced(t *testing.T, run *laneScan) {
	t.Helper()
	testwait.Receive(t, "the first process's pass to return", run.done)
	if !run.end.fenced {
		t.Fatalf("setup: the first process's pass ended %+v, want it fenced", run.end)
	}
}

func (s *laneScene) recordLate(t *testing.T) {
	t.Helper()
	if err := s.outbox.deps.late.record(t.Context()); err != nil {
		t.Fatalf("record the late copies: %v", err)
	}
}

func (s *laneScene) lateKept() int {
	late := s.outbox.deps.late
	late.mu.Lock()
	defer late.mu.Unlock()
	return len(late.kept)
}

func (s *laneScene) timesNamed(t *testing.T, written []model.Event) []int {
	t.Helper()
	named := make([]int, len(written))
	for index, event := range written {
		_, _, reached := eventState(t, s.database, event.ID)
		for _, subject := range reached {
			if subject == laneReaderSubject() {
				named[index]++
			}
		}
	}
	return named
}

func (s *laneScene) awaitNamed(t *testing.T, written []model.Event) {
	t.Helper()
	testwait.Until(t, "each event to name the session that its copy went to", func() ([]int, bool) {
		named := s.timesNamed(t, written)
		return named, !slices.Contains(named, 0)
	})
}

func (s *laneScene) requireNamedOnce(t *testing.T, copied []model.Event) {
	t.Helper()
	if named := s.timesNamed(t, copied); slices.ContainsFunc(named, func(times int) bool { return times != 1 }) {
		t.Errorf("the events name the session that their copies went to %v times, want each once", named)
	}
	if bySubject, _ := streamOrder(t, s.conn); !slices.Equal(bySubject[laneReaderSubject()], eventNumbers(copied)) {
		t.Errorf("the session's subject holds events %v, want each of %v once", bySubject[laneReaderSubject()], eventNumbers(copied))
	}
	for _, event := range copied {
		comment, _ := commentOf(event)
		delivered := history(t, s.database, graphstore.KindComment, comment.ID, graphstore.TupleDeliveredTo)
		if len(delivered) != 1 || delivered[0].ToKind != graphstore.KindSession || delivered[0].ToID != laneReader || delivered[0].SourceEvent != event.ID {
			t.Errorf("the comment of event %d has the deliveries %+v, want one, to the session", event.ID, delivered)
		}
	}
}

func TestASessionThatLeftStaysNamedAfterATakeOver(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, scene *laneScene, holds *clocktest.Fake) (copied []model.Event)
	}{
		{"the next process publishes, then the held answer goes on", func(t *testing.T, scene *laneScene, _ *clocktest.Fake) []model.Event {
			var run *laneScan
			written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() { run = scene.scan(t) })
			scene.takeTheRouteAway(t)
			lapseHold(t, scene.database, scene.outbox.instance)
			next, hold := scene.successorOffTheProxy(t)
			next.publishAsTheNextHolder(t, hold, written)
			answer()
			scene.requireFenced(t, run)
			scene.recordLate(t)
			return written
		}},
		{"the held answer goes on, then the next process publishes and keeps its hold", func(t *testing.T, scene *laneScene, holds *clocktest.Fake) []model.Event {
			scene.outbox.holdClock = holds
			atRest := restReading(t, scene.outbox)
			scene.serveAnEmptyLane(t)
			atRest("the first process to rest on the empty lane, listening")
			written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() {})
			scene.takeTheRouteAway(t)
			turn := scene.outbox.hold.Load()
			holds.Set(turn.Deadline())
			testwait.Receive(t, "the first process to lose its hold at the hold's own deadline", turn.Lost())
			batches := scene.outbox.claims.Load()
			lapseHold(t, scene.database, scene.outbox.instance)
			next, hold := scene.successorOffTheProxy(t)
			for range 2 {
				scene.outbox.signal()
				waitFor(t, "the first process's pass to take a wake while it waits for the answer", func() bool { return len(scene.outbox.wake) == 0 })
			}
			if started := scene.outbox.claims.Load() - batches; started != 0 {
				t.Fatalf("the first process started %d batches after its hold's own deadline, want none: each ends the one that waits for its answer", started)
			}
			answer()
			waitFor(t, "the first process's turn to end", func() bool { return scene.outbox.hold.Load() == nil })
			next.publishAsTheNextHolder(t, hold, written)
			scene.outbox.signalStandby()
			scene.awaitNamed(t, written)
			if holder := holdingProcess(t, scene.database); holder != next.outbox.instance {
				t.Fatalf("setup: process %s has the hold, want the next process, %s, to keep it", holder, next.outbox.instance)
			}
			return written
		}},
		{"the first process's pass ends by its hold's deadline with one more copy to go", func(t *testing.T, scene *laneScene, _ *clocktest.Fake) []model.Event {
			scene.outbox.deps.LaneWindow = 4
			var hold endingHold
			run := &laneScan{done: make(chan struct{})}
			written, answer := scene.sendCopiesWithoutTheirAnswer(t, 6, 5, func() {
				go func() {
					run.end = scene.outbox.scan(t.Context(), &hold)
					close(run.done)
				}()
			})
			copied, unsent := written[:5], written[5:]
			scene.takeTheRouteAway(t)
			hold.ended.Store(true)
			answer()
			scene.requireFenced(t, run)
			scene.requireUnmarked(t, written)
			lapseHold(t, scene.database, scene.outbox.instance)
			next, taken := scene.successorOffTheProxy(t)
			next.publishAsTheNextHolder(t, taken, written)
			scene.recordLate(t)
			if named := scene.timesNamed(t, unsent); named[0] != 0 {
				t.Errorf("event %d names the session, though its copy never went", unsent[0].ID)
			}
			return copied
		}},
		{"the first process's record fails and it keeps the hold", func(t *testing.T, scene *laneScene, _ *clocktest.Fake) []model.Event {
			lapseHold(t, scene.database, scene.outbox.instance)
			failing := &failingRead{fragment: "event_record_hold", failed: make(chan struct{})}
			deps := scene.outbox.deps
			deps.Store = tracedStore(t, deps.Store, failing)
			scene.outbox = New(deps)
			scene.serveAnEmptyLane(t)
			turn := scene.outbox.hold.Load()
			written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() {})
			scene.takeTheRouteAway(t)
			answer()
			testwait.Receive(t, "the first process's record to fail", failing.failed)
			scene.awaitNamed(t, written)
			if turn == nil || scene.outbox.hold.Load() != turn {
				t.Fatal("setup: the first process's turn ended, want it to keep the hold")
			}
			scene.assertPublishedWithoutAttempts(t, written)
			return written
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holds := clocktest.New(time.Now())
			scene := newLaneScene(t, envoybustest.WithWindowClock(holds))
			copied := row.run(t, scene, holds)
			scene.requireNamedOnce(t, copied)
		})
	}
}

func TestALateCopyIsNotNamedWhileItsEventIsOpen(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	var run *laneScan
	written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() { run = scene.scan(t) })
	lapseHold(t, scene.database, scene.outbox.instance)
	answer()
	scene.requireFenced(t, run)
	batched := written[1:]

	scene.recordLate(t)
	if named, kept := scene.timesNamed(t, written), scene.lateKept(); !slices.Equal(named, []int{1, 0, 0, 0, 0}) || kept != len(batched) {
		t.Fatalf("while the events are open they name the session %v times and %d copies are kept; want the first event's, which went alone, named, and the other %d kept",
			named, kept, len(batched))
	}

	next, hold := scene.successorOffTheProxy(t)
	before := next.mark()
	next.publishAsTheNextHolder(t, hold, written)
	if alone := next.singlesOn(before, laneReaderSubject()); !slices.Equal(alone, laneEventIDs(batched)) {
		t.Fatalf("the next process sent the session the copies of events %v, want %v", alone, laneEventIDs(batched))
	}
	scene.recordLate(t)
	scene.requireNamedOnce(t, written)
	if kept := scene.lateKept(); kept != 0 {
		t.Fatalf("%d copies are kept after their events were published, want none", kept)
	}
}

func TestACopyOfAnEventThatAnEarlierHolderPublishedFirstNamesItsSession(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	var pass batchResult
	var failed error
	done := make(chan struct{})
	written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() {
		if end := scene.outbox.readPriorSends(t.Context()); end != "" {
			t.Fatalf("the read of the events before the take ended %q", end)
		}
		go func() {
			defer close(done)
			pass, failed = scanBatch(t.Context(), scene.outbox.deps, unfenced{}, scene.outbox.instance)
		}()
	})
	late := outcome{id: written[2].ID, state: published, reached: laneSubjectsOf("comment.created")}
	if _, _, err := recordBatch(t.Context(), Deps{Store: scene.database}, []outcome{late}, uuid.New(), graphWrite{}); err != nil {
		t.Fatalf("the earlier holder's late record: %v", err)
	}
	if publishedAt(t, scene.database, late.id) == nil {
		t.Fatal("setup: the earlier holder's late record did not publish the event")
	}
	answer()
	testwait.Receive(t, "the pass to return", done)
	if failed != nil || pass.fenced {
		t.Fatalf("setup: the pass ended %+v, %v, want it to hold at its record", pass, failed)
	}
	scene.recordLate(t)
	before := scene.mark()
	scene.scan(t).await(t)
	if after := scene.mark(); after != before {
		t.Errorf("a later pass sent again: %+v after %+v", after, before)
	}
	scene.requireNamedOnce(t, written)
	if kept := scene.lateKept(); kept != 0 {
		t.Errorf("%d copies are still kept, want none", kept)
	}
}

func (s *laneScene) listedToTheReader(t *testing.T) []string {
	t.Helper()
	items, err := sessionanswers.List(t.Context(), s.database.Pool, *model.ServerViewer, laneReader, time.Now().Add(-time.Hour), false)
	if err != nil {
		t.Fatalf("read the session's answers: %v", err)
	}
	listed := make([]string, len(items))
	for index, item := range items {
		listed[index] = item.ID
	}
	slices.Sort(listed)
	return listed
}

func (s *laneScene) catchUpTheRecipientsPast(t *testing.T, eventID int64) {
	t.Helper()
	testwait.Until(t, "the recipients' catch-up pass to go by the last event", func() (struct{}, bool) {
		if _, err := s.database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("catch up the recipients: %v", err)
		}
		var passed bool
		if err := s.database.Pool.QueryRow(t.Context(), `
			select exists (
				select from event_recipients_catch_up k join events e on (k.published_at, k.event_id) >= (e.published_at, e.id) where e.id = $1
			)
		`, eventID).Scan(&passed); err != nil {
			t.Fatalf("read whether the catch-up pass went by event %d: %v", eventID, err)
		}
		return struct{}{}, passed
	})
}

func TestALateCopyIsListedThoughTheCatchUpPassWentByItsEvent(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	var run *laneScan
	written, answer := scene.sendCopiesWithoutTheirAnswer(t, 5, 5, func() { run = scene.scan(t) })
	var copied []string
	for _, event := range written {
		comment, _ := commentOf(event)
		copied = append(copied, comment.ID)
		if _, err := scene.database.Pool.Exec(t.Context(), `
			insert into comments (id, issue_key, author, body) values ($1, 'T-1', '{"kind":"user","id":"alice"}', $2)
		`, comment.ID, comment.Body); err != nil {
			t.Fatalf("write the comment of event %d: %v", event.ID, err)
		}
	}
	scene.takeTheRouteAway(t)
	lapseHold(t, scene.database, scene.outbox.instance)
	next, hold := scene.successorOffTheProxy(t)
	next.publishAsTheNextHolder(t, hold, written)
	scene.catchUpTheRecipientsPast(t, written[len(written)-1].ID)
	if listed := scene.listedToTheReader(t); len(listed) != 0 {
		t.Fatalf("setup: before its late copies are recorded the session's answers list %v, want none", listed)
	}
	answer()
	scene.requireFenced(t, run)
	scene.recordLate(t)
	if listed := scene.listedToTheReader(t); !slices.Equal(listed, copied) {
		t.Errorf("the session's answers list %v, want the comments whose copies it got, %v", listed, copied)
	}
}

func TestALateCopyLeavesOneRowOfAPersonsWordsWhereItsWriteRecordedNone(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	deps := New(Deps{Store: database}).deps
	atCommit := storetest.RecipientRow{Kind: model.RecipientKindRole, Addressee: "reviewer", Reason: model.RecipientReasonRoute, Place: 1}
	atCommitStored := atCommit
	atCommitStored.PersonWords, atCommitStored.AtCommit = true, true
	late := storetest.RecipientRow{Kind: model.RecipientKindSession, Addressee: laneReader, Reason: model.RecipientReasonFollower, Place: 2, PersonWords: true, FollowsThread: true}
	standing := storetest.RecipientRow{Kind: model.RecipientKindSession, Addressee: laneReader, Reason: model.RecipientReasonRoute, Place: 1, PersonWords: true}
	reader := []string{laneReaderSubject()}
	for index, row := range []struct {
		name            string
		session         string
		byAgent, marked bool
		settled         []storetest.RecipientRow
		published       []string
		refused         map[string]string
		names           []string
		want            []storetest.RecipientRow
	}{
		{name: "a person's comment", names: reader, want: []storetest.RecipientRow{late}},
		{name: "a person's comment to a session whose subject is past the record's bound", session: randRole(model.MaxRecordedSubjectBytes + 1 - len(contracts.AgentTopicPrefix))},
		{name: "a person's comment that names the session already", published: reader, names: reader, want: []storetest.RecipientRow{late}},
		{name: "a person's comment whose later copy was refused", refused: map[string]string{laneReaderSubject(): "too large"}, want: []storetest.RecipientRow{late}},
		{name: "a person's comment whose recipients another holder settled", settled: []storetest.RecipientRow{standing}, names: reader, want: []storetest.RecipientRow{standing}},
		{name: "a person's comment whose write recorded its recipients", marked: true, names: reader, want: []storetest.RecipientRow{atCommitStored}},
		{name: "an agent's comment", byAgent: true, names: reader},
	} {
		comment := copiedComment(index + 1)
		if row.byAgent {
			comment.Actor = model.Actor{Kind: "session", ID: "lane-writer"}
		}
		event := appendEvent(t, database, broker, comment)
		if row.marked {
			storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, []storetest.RecipientRow{atCommit})
		}
		if row.settled != nil {
			storetest.SettleWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, row.settled)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			update events set published_at = now(), published_destinations = coalesce($2::text[], '{}'), refused_destinations = nullif($3::jsonb, 'null') where id = $1
		`, event.ID, row.published, row.refused); err != nil {
			t.Fatalf("%s: publish the event: %v", row.name, err)
		}
		reached := reader
		if row.session != "" {
			reached = []string{contracts.LegacyAgentSubject(row.session)}
		}
		sent := &batchEvent{
			pendingEvent: pendingEvent{event: event, marked: row.marked},
			destinationsOf: []destination{
				{subject: contracts.RoleSubject("T", "reviewer"), role: "reviewer", reason: model.RecipientReasonRoute},
				{subject: reached[0], reason: model.RecipientReasonFollower, followsThread: true},
			},
			outcome: outcome{reached: reached},
		}
		sent.outcome.recipients, sent.outcome.unrecorded = deps.lookupPathRecipients(sent), unrecordedCopies(sent)
		deps.late.keep([]*batchEvent{sent}, false, nil)
		if err := deps.late.record(t.Context()); err != nil {
			t.Fatalf("%s: record the late copy: %v", row.name, err)
		}
		if _, _, names := eventState(t, database, event.ID); !slices.Equal(names, row.names) {
			t.Errorf("%s: the event names %v, want %v", row.name, names, row.names)
		}
		if got := storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID]; !slices.Equal(got, row.want) {
			t.Errorf("%s: the event has the rows %+v, want %+v", row.name, got, row.want)
		}
	}
}

func TestALateCopyIsAddedOnlyWhereItsEventHoldsItInNoForm(t *testing.T) {
	t.Parallel()
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	onForm, err := native.DispatchAgentSubject("TT", laneReader)
	if err != nil {
		t.Fatal(err)
	}
	unfit := strings.Repeat("s", graphstore.MaxAddressBytes+1)
	late := New(Deps{Store: database}).deps.late
	for index, row := range []struct {
		name, session string
		published     []string
		refused       map[string]string
		gone          bool
		message       bool
		fails         bool
		want          []string
		deliveries    int
	}{
		{name: "named on Dispatch's form", session: laneReader, published: []string{onForm}, want: []string{onForm}},
		{name: "refused on Dispatch's form", session: laneReader, refused: map[string]string{onForm: "too large"}},
		{name: "beside a refused address that only ends in the session's name", session: laneReader,
			refused: map[string]string{contracts.AgentSubject("TT", laneReader): invalidDirectSubject},
			want:    []string{laneReaderSubject()}, deliveries: 1},
		{name: "of a session whose id is past the graph's bound", session: unfit, want: []string{contracts.LegacyAgentSubject(unfit)}},
		{name: "of an event that is gone", session: laneReader, gone: true},
		{name: "of a message, whose deliveries the graph does not hold", session: laneReader, message: true, want: []string{laneReaderSubject()}},
		{name: "after a write of it that failed", session: laneReader, fails: true, want: []string{laneReaderSubject()}, deliveries: 1},
	} {
		copied := copiedComment
		if row.message {
			copied = copiedMessage
		}
		event := appendEvent(t, database, broker, copied(index+1))
		if _, err := database.Pool.Exec(t.Context(), `
			update events set published_at = now(), published_destinations = coalesce($2::text[], '{}'), refused_destinations = nullif($3::jsonb, 'null') where id = $1
		`, event.ID, row.published, row.refused); err != nil {
			t.Fatalf("%s: publish the event: %v", row.name, err)
		}
		if row.gone {
			if _, err := database.Pool.Exec(t.Context(), `delete from events where id = $1`, event.ID); err != nil {
				t.Fatalf("%s: delete the event: %v", row.name, err)
			}
		}
		late.keep([]*batchEvent{{pendingEvent: pendingEvent{event: event}, outcome: outcome{reached: []string{contracts.LegacyAgentSubject(row.session)}}}}, false, nil)
		if len(late.kept) != 1 {
			t.Fatalf("%s: %d copies are kept, want the one", row.name, len(late.kept))
		}
		if row.fails {
			failing := &failingRead{fragment: "update events e set published_destinations", failed: make(chan struct{})}
			late.store = tracedStore(t, database, failing)
			if err := late.record(t.Context()); err == nil {
				t.Fatalf("setup: %s: the write went through", row.name)
			}
		}
		if err := late.record(t.Context()); err != nil {
			t.Fatalf("%s: record the late copy: %v", row.name, err)
		}
		if len(late.kept) != 0 {
			t.Errorf("%s: the copy is still kept", row.name)
		}
		if row.gone {
			continue
		}
		if _, _, reached := eventState(t, database, event.ID); !slices.Equal(reached, row.want) {
			t.Errorf("%s: the event names %v, want %v", row.name, reached, row.want)
		}
		comment, _ := commentOf(event)
		if delivered := history(t, database, graphstore.KindComment, comment.ID, graphstore.TupleDeliveredTo); len(delivered) != row.deliveries {
			t.Errorf("%s: the comment has the deliveries %+v, want %d", row.name, delivered, row.deliveries)
		}
		if caused := tuplesUnder(t, database, event.ID); caused != row.deliveries {
			t.Errorf("%s: the event caused %d tuples of the graph, want %d", row.name, caused, row.deliveries)
		}
	}
}
