package outbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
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

func laneReads() laneCopies { return laneReadsOn(false) }

func laneReadsOn(form subjectnames.SessionCopyForm) laneCopies {
	subject := laneReaderSubject()
	if form {
		subject = "notifications.dispatch.agent.TT." + laneReader
	}
	return laneCopies{subject, laneSubjects(), (*laneScene).appendCopied, laneEventKey}
}

func laneAnswersOn(form subjectnames.SessionCopyForm) laneCopies {
	return laneCopies{laneReadsOn(form).subject, laneSubjectsOf("ask.answered"), func(s *laneScene, t *testing.T, count int) []model.Event {
		return s.appendAnsweredTo(t, laneReader, count)
	}, laneEventKey}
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
	s.routeTo(t, laneReader)
}

func (s *laneScene) routeTo(t *testing.T, reader string) {
	t.Helper()
	if _, err := s.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, "session:"+reader); err != nil {
		t.Fatalf("route the lane to a session: %v", err)
	}
}

func (s *laneScene) appendEach(t *testing.T, count int, event func(number int) model.Event) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		written[index] = event(index + 1)
	}
	return appendEvents(t, s.database, s.broker, written...)
}

func laneBothEvent(number int) model.Event {
	return model.IssueClosed.New(model.Event{IssueKey: new("T-1")}, model.Actor{Kind: "user", ID: "alice"},
		model.IssueEventPayload{Issue: model.Issue{Number: number}})
}

func (s *laneScene) appendWaking(t *testing.T, count int) []model.Event {
	t.Helper()
	s.giveParent(t)
	return s.appendEach(t, count, func(number int) model.Event {
		return model.IssuePullRequestAttributionChanged.New(model.Event{IssueKey: new("T-1")}, model.Actor{Kind: "system", ID: "attribution"},
			model.IssuePullRequestAttributionEventPayload{Number: number})
	})
}

func (s *laneScene) appendCopied(t *testing.T, count int) []model.Event {
	t.Helper()
	return s.appendCopiedTo(t, laneReader, count)
}

func (s *laneScene) appendCopiedTo(t *testing.T, reader string, count int) []model.Event {
	t.Helper()
	s.routeTo(t, reader)
	return s.appendEach(t, count, copiedMessage)
}

func (s *laneScene) appendAnsweredTo(t *testing.T, reader string, count int) []model.Event {
	t.Helper()
	written := make([]model.Event, count)
	for index := range written {
		written[index] = model.Event{
			IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
			Payload: answeredPayload(model.Ask{}, "session:"+reader),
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
	s.awaitTopicsRead(t, float64(len(written)))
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

func eventNumbers(written []model.Event) []int64 {
	numbers := make([]int64, len(written))
	for index, event := range written {
		numbers[index] = event.ID
	}
	return numbers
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
	written := scene.appendEach(t, 20, laneBothEvent)
	topics := laneSubjectsOf(laneBothType)
	copies := []string{laneWakeSubject(), laneReaderSubject()}
	lost := scene.proxy.Withhold(topics[0], laneEventKey(written[4]))
	defer lost.Drop()
	run := scene.scan(t)
	testwait.Receive(t, "the 5th event's topic publish withheld", lost.Held())
	call := scene.firstBatch(t, run)
	if !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) || call.outcome.Stored > 4 {
		t.Fatalf("the topic batch that lost the 5th event = %+v, want it stopped with at most 4 covered", call.outcome)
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

// Not parallel: it swaps the default logger (logtest.SetDefault).
func TestACopyThatTheSessionFormPlacesGoesInItsLanesBatch(t *testing.T) {
	unnameable := strings.Repeat("s", native.NativeSessionIDMaxBytes+1)
	for _, tc := range []struct {
		name, session, subject, topic string
		onForm, routine               bool
	}{
<<<<<<< HEAD
		{"on the form", laneReader, laneReadsOn(true).subject, contracts.AgentSubject("TT", laneReader), true, true},
		{"an addressed answer on the form", laneReader, laneReadsOn(true).subject, contracts.AgentSubject("TT", laneReader), true, false},
		{"for a session that the form cannot name", unnameable, contracts.LegacyAgentSubject(unnameable), contracts.LegacyAgentSubject(unnameable), false, true},
=======
		{"on the form", laneReader, laneReadsOn(true).subject, contracts.AgentSubject("TT", laneReader), true},
		{"for a session that the form cannot name, of an event that records no recipient", unnameable, contracts.LegacyAgentSubject(unnameable), contracts.LegacyAgentSubject(unnameable), false},
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged logtest.Recorder
			logtest.SetDefault(t, &logged)
			scene := newLaneScene(t)
			scene.outbox.deps.SessionCopyForm = true
<<<<<<< HEAD
			topics, appendTo := laneSubjectsOf("ask.answered"), (*laneScene).appendAnsweredTo
			if tc.routine {
				topics, appendTo = laneSubjects(), (*laneScene).appendCopiedTo
			}
			written := appendTo(scene, t, tc.session, 8)
			copies := laneCopies{subject: tc.subject, topics: topics, key: laneEventKey}
=======
			if !tc.onForm {
				scene.broker.LeaveRecipients()
			}
			written := scene.appendCopiedTo(t, tc.session, 8)
			copies := laneCopies{subject: tc.subject, topics: laneSubjects(), key: laneEventKey}
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993

			scene.scanToTheCopies(t, copies, written, func() {}).await(t)

			scene.assertStoredOn(t, written, append(slices.Clone(topics), tc.subject)...)
			scene.assertPublishedWithoutAttempts(t, written)
			batched := map[string][]string{}
			calls, _ := scene.publisher.snapshot()
			for _, call := range calls {
				for _, item := range call.items {
					batched[item.Topic] = append(batched[item.Topic], item.SourceEventID)
				}
			}
			ids := laneEventIDs(written)
			want, alone := map[string][]string{topics[0]: ids, tc.subject: ids[1:]}, ids[:1]
			if !tc.routine {
				want[tc.subject], alone = ids, nil
			}
			if !reflect.DeepEqual(batched, want) {
				t.Errorf("the fast batches hold %v, want %v", batched, want)
			}
			if got := scene.singlesOn(laneMark{}, tc.subject); !slices.Equal(got, alone) {
				t.Errorf("the copies of events %v went alone on %s, want those of %v", got, tc.subject, alone)
			}
			for _, message := range streamMessages(t, scene.conn) {
				if message.Subject != tc.subject {
					continue
				}
				var stored contracts.Envelope
				if err := json.Unmarshal(message.Data, &stored); err != nil {
					t.Fatal(err)
				}
				if stored.Topic != tc.topic {
					t.Errorf("the copy of event %s names the topic %s, want %s", stored.SourceEventID, stored.Topic, tc.topic)
				}
				stored.Topic = contracts.LegacyAgentSubject(tc.session)
				if got, want := message.Header.Get(natsgo.MsgIdHdr), envoybustest.StoredMsgID(stored); got != want {
					t.Errorf("the copy of event %s is stored under %s, want the id of the session's agent subject, %s", stored.SourceEventID, got, want)
				}
				if guarded := message.Header.Get(bus.ControllerDeliveryEpochHeader) != ""; guarded != tc.routine {
					t.Errorf("the copy of event %s carries a delivery epoch: %t, want %t", stored.SourceEventID, guarded, tc.routine)
				}
			}
			const onTheAgentSubject, withNoRow = "a copy that stays on the agent subject", "an event with no row for the session"
			warned := map[string][]string{}
			for _, record := range logged.Records() {
				attrs := map[string]string{}
				record.Attrs(func(attr slog.Attr) bool {
					attrs[attr.Key] = attr.Value.String()
					return true
				})
				event, named := attrs["event_id"]
				if record.Level != slog.LevelWarn || !named {
					continue
				}
				kind := withNoRow
				if _, copied := attrs["subject"]; copied {
					kind = onTheAgentSubject
				}
				warned[kind] = append(warned[kind], event)
			}
			wantWarned := map[string][]string{}
			if !tc.onForm {
				for _, event := range written {
					wantWarned[onTheAgentSubject] = append(wantWarned[onTheAgentSubject], events.EnvelopeEventID(event.ID))
					wantWarned[withNoRow] = append(wantWarned[withNoRow], strconv.FormatInt(event.ID, 10))
				}
			}
			if !reflect.DeepEqual(warned, wantWarned) {
				t.Errorf("the warnings name the events %v, want %v", warned, wantWarned)
			}
		})
	}
}

func TestAStoppedRunOfCopiesReplaysItsRestInOrder(t *testing.T) {
	t.Parallel()
	for _, form := range []subjectnames.SessionCopyForm{false, true} {
		t.Run(fmt.Sprintf("session copy form %t", form), func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.outbox.deps.SessionCopyForm = form
			scene.giveParent(t)
			wakes := scene.appendEach(t, 20, laneBothEvent)
			addressed := scene.appendAnsweredTo(t, laneReader, 20)
			scene.publisher.firstGate, scene.publisher.gated = make(chan struct{}), []int{1, 2}
			kinds := []laneCopies{
				{subject: laneWakeSubject(), topics: laneSubjectsOf(laneBothType), key: laneWakes().key},
				{subject: laneReadsOn(form).subject, topics: laneSubjectsOf("ask.answered"), key: laneEventKey},
			}
			addressedFirst := fmt.Sprint(addressed[0].ID)
			scene.publisher.batchRefusal = func(item contracts.Envelope) error {
				if item.Topic == kinds[1].subject && item.SourceEventID == addressedFirst {
					return envoybustest.ErrBatchSubjectTooLong
				}
				return nil
			}
			written := [][]model.Event{wakes, addressed}
			withhold := func(event int) []*testnats.Withheld {
				held := make([]*testnats.Withheld, len(kinds))
				for index, copies := range kinds {
					text := `"source_event_id":`
					if event >= 0 {
						text = copies.key(written[index][event])
					}
					held[index] = scene.proxy.Withhold(copies.subject, text)
					t.Cleanup(held[index].Drop)
				}
				return held
			}
			await := func(what string, held []*testnats.Withheld) {
				t.Helper()
				for _, one := range held {
					testwait.Receive(t, what, one.Held())
				}
			}
			release := func(held []*testnats.Withheld) {
				for _, one := range held {
					one.Release()
				}
			}
			lost, first := withhold(4), withhold(0)
			run := scene.scan(t)
			await("the first event's wake and copy, which wait for nothing", first)
			scene.awaitTopicsRead(t, 40)
			second, rest := withhold(1), withhold(-1)
			release(first)
			await("the first wake and copy of a run, whose answer the batch's sender waits for", second)
			pings := scene.proxy.Withhold("", "")
			defer pings.Drop()
			release(second)
			for index, copies := range kinds {
				testwait.Until(t, "the remaining 18 event sends handed off to "+copies.subject, func() (int, bool) {
					handed := rest[index].Count() + lost[index].Count()
					return handed, handed == 18
				})
			}
			release(rest)
			pings.Release()
			stored := map[string]int{}
			for index := range kinds {
				call := scene.batchAt(t, run, 1+index)
				if len(call.items) != 19 || !errors.Is(call.outcome.Err, envoybustest.ErrBatchStopped) || call.outcome.Sent != 19 || call.outcome.Stored > 3 {
					t.Fatalf("the run of %d sends that lost the 5th event's = %+v, want 19 handed off, a stop, and at most 3 covered", len(call.items), call.outcome)
				}
				stored[call.items[0].Topic] = call.outcome.Stored
			}
			bySubject, _ := streamOrder(t, scene.conn)
			for index, copies := range kinds {
				if got, want := bySubject[copies.subject], eventNumbers(written[index][:4]); !slices.Equal(got, want) {
					t.Fatalf("%s holds events %v with the 5th lost, want the first 4 alone %v", copies.subject, got, want)
				}
			}
			for _, one := range lost {
				one.Drop()
			}
			scene.publisher.releaseFirst()
			run.await(t)
			bySubject, _ = streamOrder(t, scene.conn)
			for index, copies := range kinds {
				wantStored := eventNumbers(written[index])
				for _, subject := range append(slices.Clone(copies.topics), copies.subject) {
					if got := bySubject[subject]; !slices.Equal(got, wantStored) {
						t.Errorf("%s holds events %v, want each once in order %v", subject, got, wantStored)
					}
					delete(bySubject, subject)
				}
				scene.assertPublishedWithoutAttempts(t, written[index])
				want := append([]string{fmt.Sprint(written[index][0].ID)}, laneEventIDs(written[index][1+stored[copies.subject]:])...)
				if got := scene.singlesOn(laneMark{}, copies.subject); !slices.Equal(got, want) {
					t.Fatalf("events %v went alone on %s, want %v", got, copies.subject, want)
				}
			}
			if len(bySubject) != 0 {
				t.Fatalf("the stream holds other subjects too: %v", bySubject)
			}
			if scene.publisher.plainPeak > len(kinds) {
				t.Fatalf("%d sends were outstanding alone at once, want one for each of the %d destinations", scene.publisher.plainPeak, len(kinds))
			}
			scene.requireWindowCount(t, "stopped", 2)
		})
	}
}

func TestACopyWhoseAnswerWasLostGoesAgainAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		copies laneCopies
		form   subjectnames.SessionCopyForm
		keyed  bool
		alone  int
	}{
		{"a wake", laneWakes(), false, false, 1},
		{"a session's copy", laneAnswersOn(false), false, false, 0},
		{"a session's copy on Dispatch's form", laneAnswersOn(true), true, false, 0},
		{"a wake under a message-id key", laneWakes(), false, true, 1},
		{"a session's copy under a message-id key", laneAnswersOn(false), false, true, 0},
		{"a session's copy on Dispatch's form under a message-id key", laneAnswersOn(true), true, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			acknowledgements := clocktest.New(time.Now())
			copies := tc.copies
			scene := newLaneSceneKeyed(t, tc.keyed, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
			scene.outbox.deps.SessionCopyForm = tc.form
			written := copies.append(scene, t, 20)
			held := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, 40)
			defer held.Release()
			run := scene.scanToTheCopies(t, copies, written, func() {})
			testwait.Receive(t, "the answer to the copies' commit withheld after the stream stored all 20", held.Held())
			expireAcknowledgement(t, acknowledgements, "the commit's acknowledgement wait")
			call := scene.batchAt(t, run, 1)
			batched := len(written) - tc.alone
			if !errors.Is(call.outcome.Err, envoybustest.ErrNotAcknowledged) || len(call.items) != batched || call.outcome.Sent != batched || call.outcome.Stored == batched {
				t.Fatalf("the run of copies whose commit answer was lost = %+v, want %d sent and not acknowledged", call.outcome, batched)
			}
			run.await(t)
			uncovered := written[tc.alone+call.outcome.Stored:]
			if len(uncovered) < minLaneBatch {
				t.Fatalf("setup: %d copies are owed, too few for a run", len(uncovered))
			}
			if row := readRefusedRow(t, scene.database, uncovered[0].ID); row.attempts != 1 || row.publishedAt != nil || row.nextAttempt == nil {
				t.Fatalf("the first event whose copy has no answer has %+v, want it backed off once", row)
			}
			held.Release()
			fresh := copies.append(scene, t, 5)
			scene.makeDue(t)
			before := scene.mark()
			scene.scan(t).await(t)
			calls, _ := scene.publisher.snapshot()
			for _, later := range calls[before.calls:] {
				for _, item := range later.items {
					if slices.Contains(laneEventIDs(uncovered), item.SourceEventID) {
						t.Fatalf("event %s, whose copy may be stored, went in a fast batch on %s", item.SourceEventID, item.Topic)
					}
				}
			}
			if got, want := scene.singlesOn(before, copies.subject), laneEventIDs(uncovered); len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
				t.Fatalf("the copies %v went again alone, want %v first and in order", got, want)
			}
			scene.assertStoredOn(t, append(written, fresh...), append(copies.topics, copies.subject)...)
			scene.requireStorageIDs(t, tc.keyed)
		})
	}
}

// A session's sends share one chain: its plain copies go in runs, and between them the forward of a
// role it holds and the copy of a comment that also mentions it go their own way. That copy is sent
// only where the mention did not give the session the comment. Each copy is a deliberate one, which
// waits for no topic send (planChains), so the first run starts at the first event.
func TestASessionsRunHoldsNoForwardAndNoCopyAMentionDecides(t *testing.T) {
	t.Parallel()
	const role, comment = "lane-reviewer", "00000000-0000-0000-0009-000000000009"
	const forwarded, mentioned = 4, 5
	for _, row := range []struct {
		name, mention string
		copied        bool
	}{
		{"the mention gave the session the comment", "sent", false},
		{"the mention failed", "failed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t)
			scene.routeToReader(t)
			rig := newRoleRigOn(t, scene.url, scene.client, scene.conn)
			rig.claim(t, role, laneReader, roleresolution.SessionEntry{SelfSubscribed: true})
			roleDeps := rig.deps()
			scene.outbox.deps.RoleClaims, scene.outbox.deps.Sessions = roleDeps.RoleClaims, roleDeps.Sessions

			alice := model.Actor{Kind: "user", ID: "alice"}
			lane := make([]model.Event, 10)
			for index := range lane {
				lane[index] = model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
					Payload: answeredPayload(model.Ask{}, "session:"+laneReader)}
			}
			lane[forwarded] = model.Event{IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "lane-writer"},
				Payload: answeredPayload(model.Ask{ID: "00000000-0000-0000-000a-000000000005"}, "role:"+role)}
			parent := seedComment(t, scene.database, "T-1", model.Actor{Kind: "session", ID: laneReader}, "Please answer here.", nil)
			lane[mentioned] = model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{
				ID: comment, ReplyTo: &parent, Answers: &parent, Mentions: []model.Mention{{Target: "session:" + laneReader, Delivery: "steer"}},
			}}}
			written := appendEvents(t, scene.database, scene.broker, lane...)
			seedDelivery(t, scene.database, comment, "session:"+laneReader, laneReader, row.mention)
			seedIntents(t, scene.database, written[mentioned], comment)

			scene.scanToTheCopies(t, laneReads(), written, func() {}).await(t)

			ids := laneEventIDs(written)
			wantAlone, wantStored := []string{ids[mentioned]}, eventNumbers(written)
			if !row.copied {
				wantAlone, wantStored = nil, slices.Delete(wantStored, mentioned, mentioned+1)
			}
			var runs [][]string
			calls, _ := scene.publisher.snapshot()
			for _, call := range calls {
				if call.items[0].Topic != laneReaderSubject() {
					continue
				}
				var run []string
				for _, item := range call.items {
					run = append(run, item.SourceEventID)
				}
				runs = append(runs, run)
			}
			if want := [][]string{ids[:4], ids[6:]}; !reflect.DeepEqual(runs, want) {
				t.Errorf("the session's runs hold the events %v, want %v: neither the forward %s nor the mentioned comment %s", runs, want, ids[forwarded], ids[mentioned])
			}
			if requests := scene.publisher.requests; len(requests) != 1 || requests[0].SourceEventID != ids[forwarded] {
				t.Errorf("the forwards are %+v, want event %s's alone", requests, ids[forwarded])
			}
			if alone := scene.singlesOn(laneMark{}, laneReaderSubject()); !slices.Equal(alone, wantAlone) {
				t.Errorf("the session's copies of events %v went alone, want %v: only the mentioned comment %s, where its mention failed", alone, wantAlone, ids[mentioned])
			}
			bySubject, _ := streamOrder(t, scene.conn)
			if stored := bySubject[laneReaderSubject()]; !slices.Equal(stored, wantStored) {
				t.Errorf("the session's subject holds events %v, want each once and in order, the mentioned comment %s only where its mention failed: %v", stored, ids[mentioned], wantStored)
			}
			delete(bySubject, laneReaderSubject())
			topics := map[string][]int64{}
			for _, event := range written {
				for _, topic := range laneSubjectsOf(event.Type) {
					topics[topic] = append(topics[topic], event.ID)
				}
			}
			if !reflect.DeepEqual(bySubject, topics) {
				t.Errorf("beside the session's subject the stream holds events %v, want each once on its topic: %v", bySubject, topics)
			}
			scene.assertPublishedWithoutAttempts(t, written)
		})
	}
}

// An event whose wake went, with no answer, while its own topic publish never left the process may be on
// the stream, so the next pass sends each of its sends alone, and the topic sends behind it as a run.
func TestAnEventWhoseWakeAloneWentGoesAloneAtTheNextPass(t *testing.T) {
	t.Parallel()
	acknowledgements := clocktest.New(time.Now())
	scene := newLaneScene(t, envoybustest.WithPublishAcknowledgementClock(acknowledgements))
	if end := scene.outbox.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	wakes := laneWakes()
	written := wakes.append(scene, t, 6)
	const stuck = 2
	// The stream holds the topic send of each event before the stuck one, then a wake of each up to it.
	held := scene.proxy.WithholdPublishAck(testnatsstream.NotificationsStream, stuck+stuck+1)
	defer held.Release()
	id := fmt.Sprint(written[stuck].ID)
	scene.publisher.neverWritten = func(item contracts.Envelope) bool {
		return item.SourceEventID == id && item.Topic != wakes.subject
	}
	run := scene.scan(t)
	testwait.Receive(t, "the answer to the stuck event's wake withheld after the stream stored it", held.Held())
	expireAcknowledgement(t, acknowledgements, "the wake's acknowledgement wait")
	run.await(t)
	if _, _, reached := eventState(t, scene.database, written[stuck].ID); len(reached) != 0 {
		t.Fatalf("setup: event %s records %v reached, want its wake and its topic owed", id, reached)
	}
	bySubject, _ := streamOrder(t, scene.conn)
	if want := eventNumbers(written[:stuck+1]); !slices.Equal(bySubject[wakes.subject], want) || !slices.Equal(bySubject[wakes.topics[0]], want[:stuck]) {
		t.Fatalf("setup: the stream holds %v, want the wakes of events %v and the topics of all but the last", bySubject, want)
	}
	scene.publisher.neverWritten = nil
	held.Release()
	scene.makeDue(t)
	before := scene.mark()
	scene.scan(t).await(t)
	calls, _ := scene.publisher.snapshot()
	batched := map[string][]string{}
	for _, call := range calls[before.calls:] {
		for _, item := range call.items {
			batched[item.Topic] = append(batched[item.Topic], item.SourceEventID)
		}
	}
	for _, topic := range wakes.topics {
		if alone := scene.singlesOn(before, topic); !slices.Equal(alone, []string{id}) || !slices.Equal(batched[topic], laneEventIDs(written[stuck+1:])) {
			t.Errorf("%s got events %v alone and %v in a run, want event %s, whose wake is stored, alone and the rest in a run", topic, alone, batched[topic], id)
		}
	}
	if alone := scene.singlesOn(before, wakes.subject); len(alone) == 0 || alone[0] != id || slices.Contains(batched[wakes.subject], id) {
		t.Errorf("the wakes of events %v went alone and of %v in a run, want event %s's alone and first", alone, batched[wakes.subject], id)
	}
	scene.assertStoredOn(t, written, append(wakes.topics, wakes.subject)...)
}

// A fast batch's answer is no proof of a store once another take holds the publisher hold, so the
// record of a batch answered after the hold went states no delivery of the copies it covered. A copy
// sent alone is a delivery whoever holds it.
func TestACopyABatchCoveredIsADeliveryOnlyWhileItsTakeHoldsTheHold(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	scene.routeToReader(t)
	events := make([]model.Event, 5)
	comments := make([]string, len(events))
	for index := range events {
		comments[index] = fmt.Sprintf("00000000-0000-0000-0009-%012d", index+1)
		events[index] = model.Event{IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: comments[index], Body: "copied"}}}
	}
	written := appendEvents(t, scene.database, scene.broker, events...)
	deliveries := func() []int {
		counts := make([]int, len(comments))
		for index, comment := range comments {
			counts[index] = len(history(t, scene.database, graphstore.KindComment, comment, graphstore.TupleDeliveredTo))
		}
		return counts
	}
	last := scene.proxy.WithholdFrom(laneReaderSubject(), laneEventKey(written[4]))
	defer last.Drop()
	run := scene.scanToTheCopies(t, laneReads(), written, func() {})
	testwait.Receive(t, "the commit of the copies' batch held at the proxy", last.Held())
	lapseHold(t, scene.database, scene.outbox.instance)
	last.Release()
	testwait.Receive(t, "the pass that lost the hold to return", run.done)
	if calls, _ := scene.publisher.snapshot(); !run.end.fenced || len(calls) != 2 || len(calls[1].items) != 4 || calls[1].outcome.Stored != 4 {
		t.Fatalf("setup: the pass ended %+v with batches %+v, want it fenced by its record after a covered batch of 4 copies", run.end, calls)
	}
	if got := deliveries(); !slices.Equal(got, []int{1, 0, 0, 0, 0}) {
		t.Fatalf("the record without the hold states %v deliveries of the comments, want one of the first, which went alone, and none of the batch's", got)
	}
	next := New(scene.outbox.deps)
	hold := takeHold(t, next)
	if end := next.readPriorSends(t.Context()); end != "" {
		t.Fatalf("the read of the events before the take ended %q", end)
	}
	if end := next.scan(t.Context(), hold); end != (scanEnd{}) {
		t.Fatalf("the next holder's scan ended %+v", end)
	}
	if got := deliveries(); !slices.Equal(got, []int{1, 1, 1, 1, 1}) {
		t.Fatalf("once the next holder sent the copies again the store states %v deliveries of the comments, want one of each", got)
	}
	scene.assertStoredOn(t, written, append(laneSubjectsOf("comment.created"), laneReaderSubject())...)
}
