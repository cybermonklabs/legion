package outbox

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestWouldDeliverNamesTheEventsThatReachAnAgentSession: a person's change of an issue's
// priority reaches an agent session when the issue is routed to a session or a role, and when the
// change sets such a route; it reaches none on an issue routed to nobody, on one a session only
// claims (the outbox tells a claimant of asks, comments and messages alone), or when the change
// clears the route. A person's answer of an ask reaches the session that follows it and the
// session that claims its issue. A quiet event, such as a kept decision, reaches none even on an
// issue routed to a session, and neither does a change of only the priority an issue takes from its
// parent, whose payload is quiet as the broker reads the stored form of it, however it is given.
// Each event of an issue that is not quiet is also heard on the issue's owner subject, the one with
// its project, which WouldDeliver names whoever the recipients are. WouldDeliver writes nothing.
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
		got, owners, err := WouldDeliver(ctx, database.Pool, broker.Notify, tc.event, tc.routeSet)
		if err != nil || got != tc.want {
			t.Errorf("%s: WouldDeliver = %t, %v; want %t", tc.name, got, err, tc.want)
		}
		if tc.event.IssueKey == nil || tc.event.Type == "decision.kept" {
			if len(owners) != 0 {
				t.Errorf("%s: an event with no owner, or a quiet one, is heard on %v", tc.name, owners)
			}
			continue
		}
		want := []string{contracts.DispatchIssueSubject("TT", *tc.event.IssueKey, tc.event.Type)}
		if !slices.Equal(owners, want) {
			t.Errorf("%s: owner subjects %v, want %v", tc.name, owners, want)
		}
	}
	taken := "T-1"
	inherited := model.Event{IssueKey: &taken, Type: "issue.updated", Actor: alice,
		Payload: map[string]any{"changed": []any{"resolved_priority", "priority_from"}}}
	if got, owners, err := WouldDeliver(ctx, database.Pool, broker.Notify, inherited, nil); err != nil || got || len(owners) != 0 {
		t.Errorf("a change of only the priority an issue routed to a session takes: WouldDeliver = %t, heard on %v, %v; want it quiet, sent nowhere",
			got, owners, err)
	}
	var after int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events`).Scan(&after); err != nil || after != before {
		t.Fatalf("WouldDeliver left %d events, want the %d there were (%v)", after, before, err)
	}
}

// TestWouldDeliverStoredJudgesTheEventsATransactionStored: the events a write stores in its open
// transaction, whose ids its batches give the context's observer (store.WithStoredEvents), are
// judged as WouldDeliver judges them before they are written, with their owner subjects. An event
// with no owner is sent to the session it targets, so it reaches one. Once the transaction rolls
// back, their ids name nothing.
func TestWouldDeliverStoredJudgesTheEventsATransactionStored(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	sessionRoute := "session:session-route"
	for number, route := range map[int]*string{1: &sessionRoute, 2: nil} {
		if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, route, created_by, rank)
			values ('T-' || $1::int::text, 'TT', $1::int, 'Test issue', $2, '{"kind":"user","id":"alice"}', 'U' || $1::int::text)`,
			number, route); err != nil {
			t.Fatalf("create issue T-%d: %v", number, err)
		}
	}
	var stored []int64
	observed := store.WithStoredEvents(ctx, func(id int64) { stored = append(stored, id) })
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, key := range []string{"T-1", "T-2"} {
		event := model.Event{IssueKey: &key, Type: "issue.updated", Actor: alice,
			Payload: model.IssueEventPayload{Changed: []string{"priority"}}}
		if _, err := broker.Append(observed, tx, event); err != nil {
			t.Fatalf("store the change of %s: %v", key, err)
		}
	}
	if len(stored) != 2 {
		t.Fatalf("the observer was given %v, want the ids of the 2 stored events", stored)
	}
	for i, tc := range []struct {
		key  string
		want bool
	}{{"T-1", true}, {"T-2", false}} {
		reaches, owners, err := WouldDeliverStored(ctx, tx, stored[i:i+1])
		if err != nil || reaches != tc.want || !slices.Contains(owners, contracts.DispatchIssueSubject("TT", tc.key, "issue.updated")) {
			t.Errorf("the stored change of %s: reaches %t, owners %v, %v; want %t and its owner subject", tc.key, reaches, owners, err, tc.want)
		}
	}
	if reaches, owners, err := WouldDeliverStored(ctx, tx, stored); err != nil || !reaches || len(owners) != 2 {
		t.Errorf("both stored changes: reaches %t, owners %v, %v; want a session reached and 2 owner subjects", reaches, owners, err)
	}
	ownerless, err := broker.Append(observed, tx, model.Event{Type: "user_agent_state.updated", Actor: alice,
		Payload: model.UserAgentStateEventPayload{Login: "alice", SessionID: "session-read"}})
	if err != nil || len(stored) != 3 || stored[2] != ownerless.ID {
		t.Fatalf("store an event with no owner: %v, observed %v", err, stored)
	}
	if reaches, _, err := WouldDeliverStored(ctx, tx, stored[1:]); err != nil || !reaches {
		t.Errorf("a stored event with no owner beside one nobody hears: reaches %t, %v; want its session reached", reaches, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if reaches, owners, err := WouldDeliverStored(ctx, database.Pool, stored); err != nil || reaches || len(owners) != 0 {
		t.Errorf("after the rollback: reaches %t, owners %v, %v; want nothing", reaches, owners, err)
	}
}

func TestWouldDeliverStoredFindsTheControllerFeedItsCommitWritesAndLeavesItToTheCommit(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U1')`,
	} {
		if _, err := database.Pool.Exec(ctx, seed); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	key := "T-1"
	for _, published := range []bool{false, true} {
		if published {
			if _, err := database.Pool.Exec(ctx, `insert into project_controllers (project_key, written_at, publication_revision) values ('TT', now(), 1)`); err != nil {
				t.Fatalf("publish the controller: %v", err)
			}
		}
		var stored []int64
		observed := store.WithStoredEvents(ctx, func(id int64) { stored = append(stored, id) })
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		event := model.Event{IssueKey: &key, Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: key, Project: "TT"}, Changed: []string{"priority"}}}
		if _, err := broker.Append(observed, tx, event); err != nil || len(stored) != 1 {
			t.Fatalf("store the change: %v, observed %v", err, stored)
		}
		reaches, _, err := WouldDeliverStored(ctx, tx, stored)
		if err != nil || reaches != published {
			t.Errorf("a new priority with a published controller %t: reaches %t, %v; want %t", published, reaches, err, published)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the change: %v", err)
		}
		var feeds int
		if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = 'controller.feed' and payload->'write'->>'event_id' = $1::bigint::text`,
			stored[0]).Scan(&feeds); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{false: 0, true: 1}[published]; feeds != want {
			t.Errorf("a new priority with a published controller %t left %d feeds at its commit, want %d", published, feeds, want)
		}
	}
}
