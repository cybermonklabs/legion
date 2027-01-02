package outbox

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
)

// A person answers an ask that a session asked, on an issue routed to one session and claimed by
// another, and the answer names an agent and a role. The answer reaches the route, the claimant, the
// asker, which follows the ask, and the two parties. Then the asker leaves the ask, the issue is routed
// to a second session and claimed by a third, a session follows the ask, and the person takes the
// answer back. The take-back reaches everyone the answer reached, on the path the answer took, and the
// issue's new route, its new claimant and the ask's new follower too. A session that followed the ask
// and left it before the answer never had the answer, and the take-back does not reach it.
func TestATakeBackReachesEveryoneItsAnswerReachedAndNoSessionItDidNot(t *testing.T) {
	t.Parallel()
	const (
		issueTopic = "notifications.dispatch.issue.TT.T-1."
		askerID    = "session-asker"
		partyID    = "session-party"
		earlyID    = "session-left-before-the-answer"
		lateID     = "session-followed-after-the-answer"
		partyRole  = "answer-reviewer"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	asker := model.Actor{Kind: "session", ID: askerID}
	agent := func(id string) string { return contracts.LegacyAgentSubject(id) }
	for _, written := range []struct {
		name     string
		atCommit bool
	}{
		{name: "recipients recorded at the commit", atCommit: true},
		{name: "recipients chosen at the send"},
	} {
		t.Run(written.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			if written.atCommit {
				broker.RecordRecipients()
			}
			seedIssue(t, database, "T-1", new("session:session-first-route"))
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-first-claimant"})
			askID := seedAsk(t, database, "T-1", asker, "Which region goes first?")
			seedFollower(t, database, askID, earlyID)
			leaveAsk(t, database, askID, earlyID)

			text := "East first. Over to the planner and the reviewers."
			answer := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: &text, At: time.Date(2027, time.January, 2, 3, 4, 5, 678901000, time.UTC)}
			answered := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
				Payload: answeredPayload(model.Ask{
					ID: askID, IssueKey: new("T-1"), Author: asker, Question: "Which region goes first?", State: "answered", Answer: &answer,
				}, "session:"+partyID, "role:"+partyRole),
			})
			publisher := &recordingPublisher{}
			stop := run(t, database, publisher, broker)
			defer stop()
			waitFor(t, "the answer's publication and the record of whom it reached", func() bool {
				return publishedAt(t, database, answered.ID) != nil &&
					slices.ContainsFunc(storetest.ReadRecipientRows(t, database, []int64{answered.ID})[answered.ID], func(row storetest.RecipientRow) bool {
						return row.Addressee == askerID
					})
			})
			answerWent := []string{
				issueTopic + "ask.answered",
				agent("session-first-route"),
				agent("session-first-claimant"),
				agent(askerID),
				agent(partyID),
				subjectnamestest.RoleTopic(partyRole),
			}
			if got := copiesOf(publisher, answered.ID); !reflect.DeepEqual(got, answerWent) {
				t.Fatalf("control: the answer went to %#v, want %#v", got, answerWent)
			}

			leaveAsk(t, database, askID, askerID)
			seedFollower(t, database, askID, lateID)
			if _, err := database.Pool.Exec(context.Background(), `update issues set route = 'session:session-second-route' where key = 'T-1'`); err != nil {
				t.Fatalf("route the issue to another session: %v", err)
			}
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-second-claimant"})

			opened := model.NewAskOpenedEventPayload(model.Ask{
				ID: askID, IssueKey: new("T-1"), Author: asker, Question: "Which region goes first?", State: "open",
			}, model.ReferenceChanges{}, "")
			withdrawn := answer
			opened.WithdrawnAnswer = &withdrawn
			takeBack := model.Event{IssueKey: new("T-1"), Type: "ask.opened", Actor: alice, Payload: opened}
			takenBack := appendEvent(t, database, broker, takeBack)
			waitFor(t, "the take-back's publication", func() bool { return publishedAt(t, database, takenBack.ID) != nil })

			want := []string{
				issueTopic + "ask.opened",
				agent("session-second-route"),
				agent("session-first-route"),
				agent("session-second-claimant"),
				agent("session-first-claimant"),
				agent(lateID),
				agent(askerID),
				agent(partyID),
				subjectnamestest.RoleTopic(partyRole),
			}
			got := copiesOf(publisher, takenBack.ID)
			if slices.Contains(got, agent(earlyID)) {
				t.Errorf("the take-back reached %s, which left the ask before the answer and never had it: %#v", earlyID, got)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the take-back went to %#v, want everyone the answer reached and the issue's and the ask's own now: %#v", got, want)
			}
			stop()
			requireRecordedAsLookedUp(t, database, takeBack, want)
		})
	}
}

// A take-back of an answer that no ask.answered event gave, or of one that the ask's later answer
// replaced, reaches only the ask's followers, route and claimant now: no recorded answer names
// whom it reached.
func TestATakeBackOfAnAnswerNoEventGaveReachesOnlyTheAsksOwnNow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker().RecordRecipients()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	askID := seedAsk(t, database, "T-1", asker, "Which region goes first?")
	given := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("East first."), At: fixtureTime}
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
		Payload: answeredPayload(model.Ask{ID: askID, IssueKey: new("T-1"), State: "answered", Answer: &given}, "session:session-party"),
	})
	leaveAsk(t, database, askID, asker.ID)
	for _, withdrawn := range []struct {
		name   string
		answer model.AskAnswer
	}{
		{name: "another time", answer: model.AskAnswer{User: alice.ID, Selected: []string{}, At: fixtureTime.Add(time.Second)}},
		{name: "another person", answer: model.AskAnswer{User: "bob", Selected: []string{}, At: fixtureTime}},
	} {
		opened := model.NewAskOpenedEventPayload(model.Ask{ID: askID, IssueKey: new("T-1"), Author: asker, State: "open"}, model.ReferenceChanges{}, "")
		opened.WithdrawnAnswer = &withdrawn.answer
		event := appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: "ask.opened", Actor: alice, Payload: opened})
		if rows := storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID]; len(rows) != 0 {
			t.Errorf("a take-back of an answer by %s recorded %+v, want no row: the answer that the ask.answered event gave is not the one it takes back", withdrawn.name, rows)
		}
	}
}

func leaveAsk(t *testing.T, database *store.Store, askID, sessionID string) {
	t.Helper()
	changeFollower(t, database, askID, func(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock) (asks.Following, error) {
		return asks.Unfollow(ctx, unsent, lock, askID, sessionID, model.Actor{Kind: "session", ID: sessionID}, fixtureTime)
	})
}

func copiesOf(publisher *recordingPublisher, eventID int64) []string {
	var topics []string
	for _, item := range publisher.all() {
		if item.EventID == fmt.Sprintf("dispatch-%d", eventID) {
			topics = append(topics, item.Topic)
		}
	}
	return topics
}
