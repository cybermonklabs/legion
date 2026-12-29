package events

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A person comments in the thread of a question that an agent of a project hidden from them follows. The request can
// neither read nor write event_recipients, and the agent still gets the comment.
func TestARequestsEventReachesAFollowerWhoseProjectItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const follower, ask, comment = "follower-of-a-hidden-project", "00000000-0000-4000-8000-00000000a5c1", "00000000-0000-4000-8000-00000000c0a1"
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Private work', 'bob', 'private')`,
		`insert into agent_sessions (id, project_key, placed_by_broker, person) values ('` + follower + `', 'HIDDEN', true, 'bob')`,
		`insert into asks (id, issue_key, author, question) values ('` + ask + `', 'PP-1', '{"kind":"user","id":"alice"}', 'Ship it?')`,
		`insert into ask_followers (ask_id, session_id) values ('` + ask + `', '` + follower + `')`,
		`insert into comments (id, issue_key, ask_id, author, body) values ('` + comment + `', 'PP-1', '` + ask + `', '{"kind":"user","id":"alice"}', 'Not yet.')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), seed); err != nil {
			t.Fatalf("%s: %v", seed, err)
		}
	}
	requests := storetest.Request(t, database)
	write := func(rules ...store.OwnerRule) (model.Event, error) {
		ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Sees: []string{"PP"}, Person: "alice", Open: true}), "a comment in the test", rules)
		var written model.Event
		err := pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
			var err error
			written, err = NewBroker().Append(ctx, tx, model.Event{
				IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{"id": comment, "ask_id": ask, "body": "Not yet."},
			})
			return err
		})
		return written, err
	}

	written, err := write(store.OwnerRecordsEventRecipients)
	if err != nil {
		t.Fatalf("append the comment in a request: %v", err)
	}
	var reached []string
	if err := database.Pool.QueryRow(context.Background(), `select array_agg(addressee order by addressee) from event_recipients where event_id = $1 and reason = 'follower'`,
		written.ID).Scan(&reached); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reached, []string{follower}) {
		t.Errorf("the comment reached the followers %v, want %s", reached, follower)
	}
	if _, err := write(); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("a write whose route does not declare the rule returned %v, want ErrOwnerRuleNotDeclared", err)
	}
}
