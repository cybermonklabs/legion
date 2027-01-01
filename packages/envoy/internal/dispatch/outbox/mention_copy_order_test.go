package outbox

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox/copyrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func describeHolder(by *model.MentionCopyHolder) string {
	switch {
	case by == nil:
		return "nothing"
	case by.PublishError == nil:
		return fmt.Sprintf("event %d (no publish error)", by.EventID)
	}
	return fmt.Sprintf("event %d (publish error %q)", by.EventID, *by.PublishError)
}

func earlierEventAndComment(t *testing.T, database *store.Store, broker *events.Broker) (earlier, comment model.Event, commentID string) {
	t.Helper()
	route := "session:s1"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	earlier = appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0101", IssueKey: new("T-1"), Body: "earlier"}},
	})
	commentID = seedComment(t, database, "T-1", alice, "@s1 look", nil)
	comment = appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: "@s1 look",
			Mentions: []model.Mention{{Target: "session:s1", Delivery: "steer"}},
		}},
	})
	seedDelivery(t, database, commentID, "session:s1", "s1", "failed")
	return earlier, comment, commentID
}

func TestAnEarlierEventTheOutboxHasNotRecordedHoldsAMentionCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	earlier, comment, _ := earlierEventAndComment(t, database, events.NewBroker())
	s1 := contracts.LegacyAgentSubject("s1")
	const failure = `publish owner topic "notifications.dispatch.issue.TT.T-1.message.created": no responders`
	const current = `owed_seq = (select last_seq from issues where key = 'T-1')`
	for _, row := range []struct {
		name    string
		state   string
		pending bool
		holds   bool
	}{
		{name: "never recorded (null)", state: `owed_keys = null`, holds: true},
		{name: "never recorded (null) beside an owed_seq as of the owner's last event", state: `owed_keys = null, ` + current, holds: true},
		{name: "control: recorded owing nothing", state: `owed_keys = '{}', ` + current},
		{name: "control: recorded owing another session's subject alone", state: `owed_keys = array['notifications.agent.s2'], ` + current},
		{name: "recorded owing nothing before the owner's last event", state: `owed_keys = '{}', owed_seq = (select last_seq - 1 from issues where key = 'T-1')`, holds: true},
		{name: "recorded owing nothing with no owed_seq", state: `owed_keys = '{}'`, holds: true},
		{name: "owes its topic family", state: `owed_keys = array['` + model.OwedTopicFamily + `'], ` + current, holds: true},
		{name: "owes s1's own subject", state: `owed_keys = array['` + s1 + `'], ` + current, holds: true},
		{name: "a recipient read failed", state: `owed_keys = array['` + model.OwedAnySession + `'], ` + current, holds: true},
		{name: "control: published, never recorded", state: `owed_keys = null, published_at = now()`},
		{name: "control: a pending subscription command", state: `owed_keys = null`, pending: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `
				update events set payload = case when $2 then payload || '{"pending": true}' else payload - 'pending' end where id = $1
			`, earlier.ID, row.pending); err != nil {
				t.Fatalf("set whether the earlier event is pending: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				update event_delivery_state set owed_keys = null, owed_seq = null, published_at = null, publish_error = $2 where id = $1
			`, earlier.ID, failure); err != nil {
				t.Fatalf("reset the earlier event: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `update event_delivery_state set `+row.state+` where id = $1`, earlier.ID); err != nil {
				t.Fatalf("set the earlier event %s: %v", row.state, err)
			}
			by, err := copyrule.Holder(ctx, database.Pool, comment.ID, s1, nil)
			if err != nil {
				t.Fatalf("read the rule: %v", err)
			}
			t.Logf("%s: the copy for s1 waits behind %s", row.state, describeHolder(by))
			switch {
			case row.holds && (by == nil || by.EventID != earlier.ID || by.PublishError == nil || *by.PublishError != failure):
				t.Fatalf("%s: the copy for s1 waits behind %s, want event %d with its publish error", row.state, describeHolder(by), earlier.ID)
			case !row.holds && by != nil:
				t.Fatalf("%s: the copy for s1 waits behind event %d, want nothing", row.state, by.EventID)
			}
		})
	}
	if by, err := copyrule.Holder(ctx, database.Pool, earlier.ID, s1, nil); err != nil || by != nil {
		t.Fatalf("a copy of the earlier event itself waits behind %+v (%v), want nothing: no event of T-1 comes before it", by, err)
	}
}

func TestTheCopyRuleReadsTheNewestEventOfADocumentOrAProject(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, owner := range []struct {
		name string
		seed func(t *testing.T, database *store.Store) (model.Event, string)
	}{
		{name: "a document no issue owns", seed: func(t *testing.T, database *store.Store) (model.Event, string) {
			seedProject(t, database)
			doc := seedDocument(t, database, nil, "plan", alice)
			return model.Event{ArtifactID: new(doc)}, `select last_seq from artifacts where id = '` + doc + `'`
		}},
		{name: "a project", seed: func(t *testing.T, database *store.Store) (model.Event, string) {
			seedProject(t, database)
			return model.Event{ProjectKey: new("TT")}, `select last_seq from projects where key = 'TT'`
		}},
	} {
		for _, row := range []struct {
			name     string
			behind   int
			reported bool
		}{
			{name: "recorded owing nothing before the owner's newest event", behind: 1},
			{name: "control: recorded owing nothing as of the owner's newest event"},
			{name: "recorded owing nothing before a program's report", reported: true},
		} {
			t.Run(owner.name+": "+row.name, func(t *testing.T) {
				ctx := context.Background()
				database := storetest.Open(t)
				broker := events.NewBroker()
				of, lastSeq := owner.seed(t, database)
				earlier, comment := of, of
				earlier.Type, earlier.Actor, earlier.Payload = "message.created", alice, model.MessageEventPayload{Message: model.Message{Body: "earlier"}}
				earlier = appendEvent(t, database, broker, earlier)
				comment.Type, comment.Actor, comment.Payload = "comment.created", alice, model.CommentEventPayload{Comment: model.Comment{Body: "@s1 look"}}
				comment = appendEvent(t, database, broker, comment)
				if _, err := database.Pool.Exec(ctx, `
					update event_delivery_state set owed_keys = '{}', owed_seq = (`+lastSeq+`) - $2 where id = $1
				`, earlier.ID, row.behind); err != nil {
					t.Fatalf("record the earlier event: %v", err)
				}
				if row.reported {
					report := of
					report.Type, report.Actor = "subscription.removed", model.Actor{Kind: "session", ID: "s9"}
					report.Payload = model.SubscriptionRemovedEventPayload{SessionID: "s9", Reported: true, RequestEventID: 1}
					appendEvent(t, database, broker, report)
				}
				by, err := copyrule.Holder(ctx, database.Pool, comment.ID, contracts.LegacyAgentSubject("s1"), nil)
				if err != nil {
					t.Fatalf("read the rule: %v", err)
				}
				t.Logf("the earlier event recorded %d behind the owner's newest event: s1's copy waits behind %s", row.behind, describeHolder(by))
				if holds := row.behind > 0; (by != nil) != holds || (by != nil && by.EventID != earlier.ID) {
					t.Fatalf("s1's copy waits behind %s, want holding %t (event %d)", describeHolder(by), holds, earlier.ID)
				}
			})
		}
	}
}

func seedProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
}

func TestAPendingSubscriptionCommandLeavesAnEarlierEventsRecordCurrent(t *testing.T) {
	t.Parallel()
	session := model.Actor{Kind: "session", ID: "s9"}
	request := model.SubscriptionRemovedEventPayload{SessionID: "s9", By: session, Topics: []string{"notifications.dispatch.issue.T-1.>"}}
	pending, report := request, request
	pending.Pending = true
	report.Reported, report.RequestEventID = true, 1
	for _, tc := range []struct {
		name      string
		newest    model.Event
		published bool
		holds     bool
	}{
		{name: "a pending subscription command", newest: model.Event{
			Type: "subscription.remove_requested", Actor: session, Payload: pending,
		}},
		{name: "a program's report", newest: model.Event{
			Type: "subscription.removed", Actor: session, Payload: report,
		}},
		{name: "a message's withdrawal", newest: model.Event{
			Type: "message.withdrawn", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.MessageWithdrawnEventPayload{
				MessageID: "6b1b1c5e-0d3a-4c38-9b7e-0a5f8a0c0102", Attempt: 1, SessionID: "s9", Target: "session:s9", TurnID: "turn",
			},
		}},
		{name: "control: the same event, not pending", holds: true, newest: model.Event{
			Type: "subscription.remove_requested", Actor: session, Payload: request,
		}},
		{name: "control: the same event, published by the outbox", published: true, holds: true, newest: model.Event{
			Type: "subscription.remove_requested", Actor: session, Payload: request,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			broker := events.NewBroker()
			earlier, comment, _ := earlierEventAndComment(t, database, broker)
			if _, err := database.Pool.Exec(ctx, `
				update event_delivery_state set owed_keys = '{}', owed_seq = (select last_seq from issues where key = 'T-1') where id = $1
			`, earlier.ID); err != nil {
				t.Fatalf("record the earlier event as of the comment: %v", err)
			}
			newest := tc.newest
			newest.IssueKey = new("T-1")
			newest = appendEvent(t, database, broker, newest)
			if tc.published {
				if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, newest.ID); err != nil {
					t.Fatalf("publish the newest event: %v", err)
				}
			}
			by, err := copyrule.Holder(ctx, database.Pool, comment.ID, contracts.LegacyAgentSubject("s1"), nil)
			if err != nil {
				t.Fatalf("read the rule: %v", err)
			}
			t.Logf("%s: s1's copy waits behind %s", tc.name, describeHolder(by))
			if (by != nil) != tc.holds || (by != nil && by.EventID != earlier.ID) {
				t.Fatalf("%s: s1's copy waits behind %s, want holding %v (event %d)", tc.name, describeHolder(by), tc.holds, earlier.ID)
			}
		})
	}
}
