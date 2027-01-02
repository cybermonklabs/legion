package graphcensus

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	preStoreAsker            = "ses_census_asker"
	preStoreFollower         = "ses_census_follower"
	preStoreLeft             = "ses_census_left"
	preStoreCopied           = "ses_census_copied"
	preStoreCopiedInAProject = "ses_census_copied_in_a_project"
)

func seedCopiesOnDispatchsForm(t *testing.T, database *store.Store, cause model.Event) {
	t.Helper()
	for project, session := range map[string]string{contracts.NoProject: preStoreCopied, "CENS": preStoreCopiedInAProject} {
		form, err := native.DispatchAgentSubject(project, session)
		if err != nil {
			t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
		}
		if _, err := database.Pool.Exec(context.Background(), `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id, settled_at, published)
			values (gen_random_uuid(), $1, $2, $3, now(), true)
		`, form, cause.ID, session); err != nil {
			t.Fatalf("record the copy published to %s on %s: %v", session, form, err)
		}
	}
}

func seedPreStoreFollowers(t *testing.T, writes addressingWrites) model.Event {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	var ask string
	if err := writes.database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question) values ('CENS-1', $1, 'Who follows?') returning id::text
	`, `{"kind":"session","id":"`+preStoreAsker+`"}`).Scan(&ask); err != nil {
		t.Fatalf("write the ask: %v", err)
	}
	for _, follower := range []string{preStoreAsker, preStoreFollower} {
		if _, err := writes.database.Pool.Exec(ctx,
			`insert into ask_followers (ask_id, session_id) values ($1, $2)`, ask, follower); err != nil {
			t.Fatalf("write the follower %s: %v", follower, err)
		}
	}
	return writes.write(t, func(context.Context, pgx.Tx) (model.Event, error) {
		return model.Event{
			IssueKey: new("CENS-1"), Type: "ask.follower_added", Actor: alice,
			Payload: model.AskFollowerEventPayload{AskID: ask, SessionID: preStoreLeft, By: alice},
		}, nil
	})
}

func TestTheSessionCensusNamesEverySessionWithNoNode(t *testing.T) {
	writes := newAddressingWrites(t)
	facts.LetRowsDiffer(t, writes.database.Pool)
	left := seedPreStoreFollowers(t, writes)
	seedCopiesOnDispatchsForm(t, writes.database, left)

	sessions := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	reported := map[string]bool{}
	for _, difference := range sessions.ReportedRows {
		reported[difference.At] = true
	}
	for _, session := range []string{preStoreAsker, preStoreFollower, preStoreLeft, preStoreCopied, preStoreCopiedInAProject} {
		if !reported["session "+session] {
			t.Errorf("the session census reports %+v, which leaves out %s", sessions.ReportedRows, session)
		}
	}
}

func TestTheSessionCensusReadsWhoFollowsOrLeavesAThread(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", model.Actor{Kind: "user", ID: "alice"})
	const root = "00000000-0000-4000-8000-0000000003a1"
	if _, err := writes.database.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body) values ($1, 'CENS-1', '{"kind":"user","id":"alice"}', 'Who follows?')
	`, root); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	storetest.FollowThreads(t, writes.database,
		storetest.ThreadFollow{Root: root, Session: "ses_follows_a_thread", Follows: true},
		storetest.ThreadFollow{Root: root, Session: "ses_leaves_a_thread"})

	held := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	if held.Rows != 2 || held.Nodes != 2 || held.RowDifferences+held.NodeDifferences != 0 {
		t.Errorf("the session census reads %d rows and %d nodes, %+v and %+v, want 2 and 2 and no difference",
			held.Rows, held.Nodes, held.ReportedRows, held.ReportedNodes)
	}
}
