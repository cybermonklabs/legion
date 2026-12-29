package outbox

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	laneParent     = "T-9"
	laneReader     = "lane-reader"
	laneWakingType = "issue.pull_request_attribution_changed"
	// laneBothType wakes the parent and, written by a person on a routed issue, copies the route's session.
	laneBothType = "issue.closed"
)

func laneWakeSubject() string {
	return contracts.DispatchIssueSubject("TT", laneParent, report.TaskDependencyChangedEvent)
}

func laneReaderSubject() string { return contracts.LegacyAgentSubject(laneReader) }

// laneCopies are the sends an event makes beside its topics: the subject they go to, the events that
// make them, and text that only the copy of one event holds.
type laneCopies struct {
	subject string
	topics  []string
	append  func(*laneScene, *testing.T, int) []model.Event
	key     func(model.Event) string
}

func laneWakes() laneCopies {
	return laneCopies{laneWakeSubject(), laneSubjectsOf(laneWakingType), (*laneScene).appendWaking, func(event model.Event) string {
		return events.EnvelopeEventID(event.ID) + ":dependency:" + laneParent
	}}
}

func laneReads() laneCopies {
	return laneCopies{laneReaderSubject(), laneSubjects(), (*laneScene).appendCopied, laneEventKey}
}

func laneEventKey(event model.Event) string {
	return fmt.Sprintf("%q", events.EnvelopeEventID(event.ID))
}

func (s *laneScene) giveParent(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `
		with parent as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'TT', 9, 'The parent', '{"kind":"user","id":"alice"}', 'V')
			on conflict do nothing
		) select 1`, laneParent); err != nil {
		t.Fatalf("create the lane's parent: %v", err)
	}
	if _, err := s.database.Pool.Exec(t.Context(), `update issues set parent_key = $1 where key = 'T-1'`, laneParent); err != nil {
		t.Fatalf("give the lane its parent: %v", err)
	}
}

func (s *laneScene) routeToReader(t *testing.T) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+laneReader); err != nil {
		t.Fatalf("route the lane to a session: %v", err)
	}
}

func (s *laneScene) appendOf(t *testing.T, typ string, actor model.Actor, count int) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.Event{IssueKey: new("T-1"), Type: typ, Actor: actor, Payload: map[string]any{"number": index + 1}}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

func (s *laneScene) appendWaking(t *testing.T, count int) []model.Event {
	t.Helper()
	s.giveParent(t)
	return s.appendOf(t, laneWakingType, model.Actor{Kind: "system", ID: "attribution"}, count)
}

func (s *laneScene) appendCopied(t *testing.T, count int) []model.Event {
	t.Helper()
	s.routeToReader(t)
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Message{ID: fmt.Sprintf("lane-message-%03d", index+1), IssueKey: new("T-1"), Body: "copied"},
		}
	}
	return appendEvents(t, s.database, s.broker, written...)
}

func (s *laneScene) awaitTopicsRead(t *testing.T, sends float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the outbox to read %v topic answers", sends), func() (float64, bool) {
		count, _, _ := sendSeries(t, s.registry, sendOwnerTopic, "1")
		return count, count >= sends
	})
}

// scanToTheCopies runs a pass over written with its first copy held back until the outbox has read
// every topic answer, so the copies behind it go as one run. before is called once the topic is
// through and the first copy is still held.
func (s *laneScene) scanToTheCopies(t *testing.T, copies laneCopies, written []model.Event, before func()) *laneScan {
	t.Helper()
	first := s.proxy.Withhold(copies.subject, copies.key(written[0]))
	defer first.Drop()
	run := s.scan(t)
	testwait.Receive(t, "the first event's copy, which waits for nothing", first.Held())
	s.awaitTopicsRead(t, float64(2*len(written)))
	before()
	first.Release()
	return run
}

func (s *laneScene) singlesOn(since laneMark, subject string) []string {
	_, singles := s.publisher.snapshot()
	var ids []string
	for _, single := range singles[since.singles:] {
		if single.Topic == subject {
			ids = append(ids, single.SourceEventID)
		}
	}
	return ids
}

func laneEventIDs(written []model.Event) []string {
	ids := make([]string, len(written))
	for index, event := range written {
		ids[index] = fmt.Sprint(event.ID)
	}
	return ids
}

func TestALanesCopiesStayBehindATopicPublishThatWasLost(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.giveParent(t)
	scene.routeToReader(t)
	scene.publisher.firstGate = make(chan struct{})
	written := scene.appendOf(t, laneBothType, model.Actor{Kind: "user", ID: "alice"}, 20)
	topics := laneSubjectsOf(laneBothType)
	copies := []string{laneWakeSubject(), laneReaderSubject()}
	lost := scene.proxy.Withhold(topics[0], laneEventKey(written[4]))
	defer lost.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the 5th event's topic publish withheld", lost.Held())
	call := scene.firstBatch(t, run)
	if !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Stored > 8 {
		t.Fatalf("the topic batch that lost the 5th event = %+v, want it stopped with at most 8 covered", call.outcome)
	}
	bySubject, _ := streamOrder(t, scene.conn)
	for _, subject := range copies {
		if got := bySubject[subject]; len(got) > 1 || len(got) == 1 && got[0] != written[0].ID {
			t.Fatalf("%s holds events %v before the outbox read a topic answer, want at most the first event's", subject, got)
		}
	}
	lost.Drop()
	scene.publisher.releaseFirst()
	run.await(t)
	scene.assertStoredOn(t, written, append(slices.Clone(topics), copies...)...)
	scene.assertPublishedWithoutAttempts(t, written)
	at := map[string]map[int64]uint64{}
	for _, message := range streamMessages(t, scene.conn) {
		if at[message.Subject] == nil {
			at[message.Subject] = map[int64]uint64{}
		}
		at[message.Subject][envelopeEventID(t, message.Data)] = message.Sequence
	}
	for index, event := range written[1:] {
		for _, topic := range topics {
			for _, subject := range copies {
				if earlier := at[topic][written[index].ID]; at[subject][event.ID] < earlier {
					t.Errorf("event %d is stored on %s at %d, before event %d on %s at %d",
						event.ID, subject, at[subject][event.ID], written[index].ID, topic, earlier)
				}
			}
		}
	}
}

func TestAStoppedRunOfCopiesReplaysItsRestInOrder(t *testing.T) {
	t.Parallel()
	for name, copies := range map[string]laneCopies{"wakes": laneWakes(), "session copies": laneReads()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.publisher.firstGate, scene.publisher.gated = make(chan struct{}), 1
			written := copies.append(scene, t, 20)
			lost := scene.proxy.Withhold(copies.subject, copies.key(written[4]))
			defer lost.Drop()
			var second, rest *testnats.Withheld
			run := scene.scanToTheCopies(t, copies, written, func() {
				second = scene.proxy.Withhold(copies.subject, copies.key(written[1]))
				rest = scene.proxy.Withhold(copies.subject, "")
			})
			defer second.Drop()
			defer rest.Drop()
			testwait.Receive(t, "the run's first copy, whose answer the batch's sender waits for", second.Held())
			pings := scene.proxy.Withhold("", "")
			defer pings.Drop()
			second.Release()
			testwait.Until(t, "the run's other copies handed off", func() (int, bool) {
				handed := rest.Count() + lost.Count()
				return handed, handed >= 18
			})
			rest.Release()
			pings.Release()
			call := scene.batchAt(t, run, 1)
			if len(call.items) != 19 || !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Sent != 19 || call.outcome.Stored > 3 {
				t.Fatalf("the run of %d copies that lost the 5th event's = %+v, want 19 handed off, a stop, and at most 3 covered", len(call.items), call.outcome)
			}
			if bySubject, _ := streamOrder(t, scene.conn); len(bySubject[copies.subject]) != 4 {
				t.Fatalf("the stream holds the copies %v with the 5th lost, want the first 4 alone", bySubject[copies.subject])
			}
			lost.Drop()
			scene.publisher.releaseFirst()
			run.await(t)
			scene.assertStoredOn(t, written, append(copies.topics, copies.subject)...)
			scene.assertPublishedWithoutAttempts(t, written)
			want := append([]string{fmt.Sprint(written[0].ID)}, laneEventIDs(written[1+call.outcome.Stored:])...)
			if got := scene.singlesOn(laneMark{}, copies.subject); !slices.Equal(got, want) || scene.publisher.plainPeak != 1 {
				t.Fatalf("the copies %v went alone, %d at once; want %v one at a time", got, scene.publisher.plainPeak, want)
			}
			scene.requireWindowCount(t, "stopped", 1)
		})
	}
}

func TestAWakeWhoseAnswerWasLostGoesAgainAlone(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
	wakes := laneWakes()
	written := wakes.append(scene, t, 20)
	held := scene.proxy.WithholdPublishAck(bus.Stream, 60)
	defer held.Release()
	run := scene.scanToTheCopies(t, wakes, written, func() {})
	testwait.Receive(t, "the answer to the wakes' commit withheld after the stream stored all 20", held.Held())
	expireAcknowledgement(t, acknowledgements, "the commit's acknowledgement wait")
	call := scene.batchAt(t, run, 1)
	if !errors.Is(call.outcome.Err, bus.ErrNotAcknowledged) || len(call.items) != 19 || call.outcome.Sent != 19 || call.outcome.Stored == 19 {
		t.Fatalf("the run of wakes whose commit answer was lost = %+v, want 19 sent and not acknowledged", call.outcome)
	}
	run.await(t)
	uncovered := written[1+call.outcome.Stored:]
	if len(uncovered) < minLaneBatch {
		t.Fatalf("setup: %d wakes are owed, too few for a run", len(uncovered))
	}
	if row := readRefusedRow(t, scene.database, uncovered[0].ID); row.attempts != 1 || row.publishedAt != nil || row.nextAttempt == nil {
		t.Fatalf("the first event whose wake has no answer has %+v, want it backed off once", row)
	}
	held.Release()
	fresh := wakes.append(scene, t, 5)
	scene.makeDue(t)
	before := scene.mark()
	scene.scan(t).await(t)
	calls, _ := scene.publisher.snapshot()
	for _, later := range calls[before.calls:] {
		for _, item := range later.items {
			if slices.Contains(laneEventIDs(uncovered), item.SourceEventID) {
				t.Fatalf("event %s, whose wake may be stored, went in a fast batch on %s", item.SourceEventID, item.Topic)
			}
		}
	}
	if got, want := scene.singlesOn(before, wakes.subject), laneEventIDs(uncovered); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
		t.Fatalf("the wakes %v went again alone, want %v first and in order", got, want)
	}
	scene.assertStoredOn(t, append(written, fresh...), append(wakes.topics, wakes.subject)...)
}
