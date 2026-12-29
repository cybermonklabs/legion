package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWouldDeliverNamesTheEventsThatReachAnAgentSession: a person's change of an issue's
// priority reaches an agent session when the issue is routed to a session or a role, and when the
// change sets such a route; it reaches none on an issue routed to nobody, on one a session only
// claims (the outbox tells a claimant of asks, comments and messages alone), or when the change
// clears the route. A person's answer of an ask reaches the session that follows it and the
// session that claims its issue. A quiet event, such as a kept decision, reaches none even on an
// issue routed to a session. WouldDeliver writes nothing.
func TestWouldDeliverNamesTheEventsThatReachAnAgentSession(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	sessionRoute, roleRoute := "session:session-route", "role:reviewer"
	for number, route := range map[int]*string{1: &sessionRoute, 2: &roleRoute, 3: nil, 4: nil} {
		if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('T-' || $1::int::text, 'TT', $1::int, 'Test issue', $2, '{"kind":"user","id":"alice"}', 'U' || $1::int::text)`,
			number, route); err != nil {
			t.Fatalf("create issue T-%d: %v", number, err)
		}
	}
	claimIssue(t, database, "T-3", model.Actor{Kind: "session", ID: "session-claim"})
	claimedAsk := seedAsk(t, database, "T-3", alice, "Ready?")
	ask := seedAsk(t, database, "T-4", alice, "Ship it?")
	seedFollower(t, database, ask, "session-follower")
	unfollowed := seedAsk(t, database, "T-4", alice, "Later?")
	var before int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	priority := func(key string) model.Event {
		return model.Event{IssueKey: &key, Type: "issue.updated", Actor: alice,
			Payload: map[string]any{"changes": map[string]any{"priority": map[string]any{"from": 2, "to": 1}}}}
	}
	cleared, setSession := "", "session:session-new"
	for _, tc := range []struct {
		name     string
		event    model.Event
		routeSet *string
		want     bool
	}{
		{"an issue routed to a session", priority("T-1"), nil, true},
		{"an issue routed to a role", priority("T-2"), nil, true},
		{"an issue a session only claims", priority("T-3"), nil, false},
		{"an issue routed to nobody", priority("T-4"), nil, false},
		{"a change that routes the issue to a session", priority("T-4"), &setSession, true},
		{"a change that clears the issue's route", priority("T-1"), &cleared, false},
		{"an answer of an ask a session follows", model.Event{IssueKey: new("T-4"), Type: "ask.answered", Actor: alice,
			Payload: map[string]any{"id": ask}}, nil, true},
		{"an answer of an ask on an issue a session claims", model.Event{IssueKey: new("T-3"), Type: "ask.answered", Actor: alice,
			Payload: map[string]any{"id": claimedAsk}}, nil, true},
		{"an answer of an ask nobody follows on an issue routed to nobody", model.Event{IssueKey: new("T-4"), Type: "ask.answered",
			Actor: alice, Payload: map[string]any{"id": unfollowed}}, nil, false},
		{"a quiet event on an issue routed to a session", model.Event{IssueKey: new("T-1"), Type: "decision.kept", Actor: alice,
			Payload: map[string]any{}}, nil, false},
		{"an event that names no owner", model.Event{Type: "issue.updated", Actor: alice}, nil, false},
	} {
		got, err := WouldDeliver(ctx, database.Pool, broker.Notify, tc.event, tc.routeSet)
		if err != nil || got != tc.want {
			t.Errorf("%s: WouldDeliver = %t, %v; want %t", tc.name, got, err, tc.want)
		}
	}
	var after int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&after); err != nil || after != before {
		t.Fatalf("WouldDeliver left %d events, want the %d there were (%v)", after, before, err)
	}
}
