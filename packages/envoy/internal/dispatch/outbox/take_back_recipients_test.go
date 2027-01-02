package outbox

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/roleresolution"
)

// A person answers an ask that a session asked, on an issue routed to one session and claimed by
// another, and the answer names an agent and a role. The answer reaches the route, the claimant, the
// asker, which follows the ask, and the two parties, the role's copy through the session that holds it.
// Then the asker leaves the ask, the issue is routed to a second session and claimed by a third, a
// session follows the ask, and the person takes the answer back. The take-back reaches everyone the
// answer reached, on the path the answer took, the session that had the role's copy included, and the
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
			if !written.atCommit {
				broker.LeaveRecipients()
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
				agent(roleHolder),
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
	broker := events.NewBroker()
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

// A person answers a session's ask on an issue routed to a role, and the answer names a second role.
// One session holds both roles, and each role's copy of the answer reaches it. Then both roles move
// to another session, and the person takes the answer back. The take-back goes to each role, which
// forwards it to the session that holds the role now, and once to the session that had the answer
// through the roles, whoever holds them now. Where the answer's rows name no session that its roles'
// copies reached, as the rows of an answer sent before the outbox recorded one, the take-back goes to
// the roles alone.
func TestATakeBackReachesTheSessionThatHadTheAnswerThroughARoleThatMovedSince(t *testing.T) {
	t.Parallel()
	const (
		issueTopic = "notifications.dispatch.issue.TT.T-1."
		askerID    = "session-asker"
		routeRole  = "route-reviewer"
		partyRole  = "answer-reviewer"
		former     = "session-former-holder"
		later      = "session-later-holder"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	asker := model.Actor{Kind: "session", ID: askerID}
	agent := func(id string) string { return contracts.LegacyAgentSubject(id) }
	forwarded := func(role, holder string) string {
		return subjectnamestest.RoleTopic(role) + " to " + agent(holder)
	}
	for _, written := range []struct {
		name       string
		atCommit   bool
		unrecorded bool
		inFlight   bool
		sameBatch  bool
	}{
		{name: "recipients recorded at the commit", atCommit: true},
		{name: "recipients chosen at the send"},
		{name: "an answer whose rows name no session its roles reached", atCommit: true, unrecorded: true},
		{name: "withdrawal commits before the answer's role sends are recorded", atCommit: true, inFlight: true},
		{name: "answer and take-back are read in the same batch", atCommit: true, inFlight: true, sameBatch: true},
	} {
		t.Run(written.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			if !written.atCommit {
				broker.LeaveRecipients()
			}
			seedIssue(t, database, "T-1", new("role:"+routeRole))
			askID := seedAsk(t, database, "T-1", asker, "Which region goes first?")
			text := "East first. Over to the reviewers."
			answer := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: &text, At: time.Date(2027, time.January, 2, 3, 4, 5, 678901000, time.UTC)}
			answered := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "ask.answered", Actor: alice,
				Payload: answeredPayload(model.Ask{
					ID: askID, IssueKey: new("T-1"), Author: asker, Question: "Which region goes first?", State: "answered", Answer: &answer,
				}, "role:"+partyRole),
			})
			opened := model.NewAskOpenedEventPayload(model.Ask{
				ID: askID, IssueKey: new("T-1"), Author: asker, Question: "Which region goes first?", State: "open",
			}, model.ReferenceChanges{}, "")
			withdrawn := answer
			opened.WithdrawnAnswer = &withdrawn
			takeBack := model.Event{IssueKey: new("T-1"), Type: "ask.opened", Actor: alice, Payload: opened}
			var takenBack model.Event
			if written.sameBatch {
				takenBack = appendEvent(t, database, broker, takeBack)
			}
			roles := &movingRoles{Windows: roleresolution.Windows{Now: roleRigNow}, holder: former}
			publisher := &forwardRecorder{recordingPublisher: &recordingPublisher{}, roles: roles}
			if written.inFlight {
				publisher.holdEvent = fmt.Sprintf("dispatch-%d", answered.ID)
				publisher.holdTopic = subjectnamestest.RoleTopic(partyRole)
				publisher.holdAck = make(chan error)
			}
			stop := runOn(t, New(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener, RoleClaims: roles, Sessions: roles}))
			defer stop()
			release := sync.OnceFunc(func() {
				if publisher.holdAck != nil {
					close(publisher.holdAck)
				}
			})
			defer release()
			wantAnswer := []string{forwarded(partyRole, former), forwarded(routeRole, former)}
			if written.inFlight {
				waitFor(t, "both role forwards of the answer to reach the former holder", func() bool {
					return slices.Equal(publisher.forwardsOf(answered.ID), wantAnswer)
				})
				if publishedAt(t, database, answered.ID) != nil {
					t.Fatal("control: the answer was marked published before the withheld acknowledgement")
				}
			} else {
				reached := map[string]string{routeRole: former, partyRole: former}
				waitFor(t, "the answer's publication and the record of the session each role's copy reached", func() bool {
					return publishedAt(t, database, answered.ID) != nil && reflect.DeepEqual(roleHolders(t, database, answered.ID), reached)
				})
			}
			if got := publisher.forwardsOf(answered.ID); !reflect.DeepEqual(got, wantAnswer) {
				t.Fatalf("control: the answer's roles forwarded %#v, want %#v", got, wantAnswer)
			}
			if written.unrecorded {
				if _, err := database.Pool.Exec(context.Background(), `update event_recipients set holder = null where event_id = $1`, answered.ID); err != nil {
					t.Fatalf("forget the sessions the answer's roles reached: %v", err)
				}
			}

			roles.move(later)
			if !written.sameBatch {
				takenBack = appendEvent(t, database, broker, takeBack)
			}
			release()
			waitFor(t, "the take-back's publication", func() bool { return publishedAt(t, database, takenBack.ID) != nil })

			want := []string{
				issueTopic + "ask.opened",
				subjectnamestest.RoleTopic(routeRole),
				agent(former),
				agent(askerID),
				subjectnamestest.RoleTopic(partyRole),
			}
			if written.unrecorded {
				want = slices.DeleteFunc(want, func(topic string) bool { return topic == agent(former) })
			}
			if got := slices.Sorted(slices.Values(copiesOf(publisher.recordingPublisher, takenBack.ID))); !reflect.DeepEqual(got, slices.Sorted(slices.Values(want))) {
				t.Errorf("the take-back went to %#v, want %#v", got, want)
			}
			if got, want := publisher.forwardsOf(takenBack.ID), []string{forwarded(partyRole, later), forwarded(routeRole, later)}; !reflect.DeepEqual(got, want) {
				t.Errorf("the take-back's roles forwarded %#v, want each to the session that holds it now: %#v", got, want)
			}
			if written.inFlight {
				rows := storetest.ReadRecipientRows(t, database, []int64{takenBack.ID})[takenBack.ID]
				if !slices.ContainsFunc(rows, func(row storetest.RecipientRow) bool { return row.Addressee == former }) {
					t.Errorf("the take-back has no saved recipient row for the session that received the answer: %+v", rows)
				}
			}
			stop()
			requireRecordedAsLookedUp(t, database, takeBack, want)
		})
	}
}

// roleHolders is, for each role row of the event, the session that the row names as the one its copy
// reached (event_recipients.holder), empty where it names none.
func roleHolders(t *testing.T, database *store.Store, eventID int64) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select addressee, coalesce(holder, '') from event_recipients where event_id = $1 and addressee_kind = 'role'
	`, eventID)
	if err != nil {
		t.Fatalf("read the role rows of event %d: %v", eventID, err)
	}
	defer rows.Close()
	holders := map[string]string{}
	for rows.Next() {
		var role, holder string
		if err := rows.Scan(&role, &holder); err != nil {
			t.Fatalf("read a role row of event %d: %v", eventID, err)
		}
		holders[role] = holder
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the role rows of event %d: %v", eventID, err)
	}
	return holders
}

// movingRoles is a role-claim store and session reader for a test publisher with no NATS, as
// heldRoles is, in which one live session holds every role at a time, and move gives every role to
// another session.
type movingRoles struct {
	roleresolution.Windows
	mu     sync.Mutex
	holder string
}

func (r *movingRoles) held() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holder
}

func (r *movingRoles) move(holder string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holder = holder
}

func (r *movingRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: r.held()}, nil
}

func (r *movingRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SelfSubscribed: true, UpdatedAt: r.Now().UnixMilli()}, nil
}

func (*movingRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

// forwardRecorder is a recordingPublisher that takes a role's forward to whichever session holds
// the role now (movingRoles), and records each forward as the role's topic and the session's subject.
type forwardRecorder struct {
	*recordingPublisher
	roles     *movingRoles
	mu        sync.Mutex
	forwards  map[string][]string
	holdEvent string
	holdTopic string
	holdAck   chan error
}

func (p *forwardRecorder) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *forwardRecorder) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	holder := p.roles.held()
	keyed := strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) ||
		strings.HasPrefix(item.DedupeKey, contracts.AgentSendDedupeKey(holder, ""))
	if subject != contracts.LegacyAgentSubject(holder) || !keyed {
		return answered(fmt.Errorf("a Request to %q with dedupe key %q is no role forward to %s", subject, item.DedupeKey, holder))
	}
	if err := p.Publish(item); err != nil {
		return answered(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.forwards == nil {
		p.forwards = map[string][]string{}
	}
	p.forwards[item.EventID] = append(p.forwards[item.EventID], item.Topic+" to "+subject)
	if item.EventID == p.holdEvent && item.Topic == p.holdTopic {
		return p.holdAck
	}
	return answered(nil)
}

// forwardsOf is the forwards of the event's copies, sorted.
func (p *forwardRecorder) forwardsOf(eventID int64) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(slices.Values(p.forwards[fmt.Sprintf("dispatch-%d", eventID)]))
}
