package graphcensus

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	preStoreAsker            = "ses_backfill_asker"
	preStoreFollower         = "ses_backfill_follower"
	preStoreLeft             = "ses_backfill_left"
	preStoreCopied           = "ses_backfill_copied"
	preStoreCopiedInAProject = "ses_backfill_copied_in_a_project"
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

func TestTheBackfillGivesEverySessionTheCensusNamesItsNode(t *testing.T) {
	writes := newAddressingWrites(t)
	facts.LetRowsDiffer(t, writes.database.Pool)
	left := seedPreStoreFollowers(t, writes)
	seedCopiesOnDispatchsForm(t, writes.database, left)

	before := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	reported := map[string]bool{}
	for _, difference := range before.ReportedRows {
		reported[difference.At] = true
	}
	for _, session := range []string{preStoreAsker, preStoreFollower, preStoreLeft, preStoreCopied, preStoreCopiedInAProject} {
		if !reported["session "+session] {
			t.Errorf("before the backfill the session census reports %+v, which leaves out %s", before.ReportedRows, session)
		}
	}

	report, err := Backfill(context.Background(), writes.database, io.Discard)
	if err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if done := reportedKind(t, report, graphstore.KindSession); done.Rows != 5 || done.Nodes != 5 || !done.Complete {
		t.Errorf("the backfill reports %#v for sessions, want 5 rows, 5 nodes and every session complete", done)
	}
	after := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	if after.RowDifferences != 0 || after.NodeDifferences != 0 || after.Rows != 5 {
		t.Errorf("after the backfill the session census reads %d row and %d node difference(s) over %d row(s), want none over 5: %+v %+v",
			after.RowDifferences, after.NodeDifferences, after.Rows, after.ReportedRows, after.ReportedNodes)
	}
	var cause int64
	if err := writes.database.Pool.QueryRow(context.Background(),
		`select source_event from graph_nodes where kind = $1 and id = $2`, graphstore.KindSession, preStoreLeft).Scan(&cause); err != nil {
		t.Fatalf("read the node of %s: %v", preStoreLeft, err)
	}
	if cause != left.ID {
		t.Errorf("the node of %s is caused by %d, want %d, the ask.follower_added that named it", preStoreLeft, cause, left.ID)
	}

	nodes, tuples := storeSize(t, writes.database)
	again, err := Backfill(context.Background(), writes.database, io.Discard)
	if err != nil {
		t.Fatalf("backfill again: %v", err)
	}
	if done := reportedKind(t, again, graphstore.KindSession); done.Rows != 0 || !done.Complete {
		t.Errorf("a second backfill reports %#v for sessions, want no row", done)
	}
	if nodesAgain, tuplesAgain := storeSize(t, writes.database); nodesAgain != nodes || tuplesAgain != tuples {
		t.Errorf("a second backfill moved the store from %d nodes and %d tuples to %d and %d", nodes, tuples, nodesAgain, tuplesAgain)
	}
}

func TestTheCensusNamesEachSessionThatFollowsOrLeftAThread(t *testing.T) {
	writes := newAddressingWrites(t)
	facts.LetRowsDiffer(t, writes.database.Pool)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	var root string
	if err := writes.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body) values ('CENS-1', '{"kind":"user","id":"alice"}', 'Who follows?') returning id::text
	`).Scan(&root); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	storetest.FollowThreads(t, writes.database,
		storetest.ThreadFollow{Root: root, Session: "ses_thread_follower", Follows: true},
		storetest.ThreadFollow{Root: root, Session: "ses_thread_left"})

	sessions := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	if sessions.Rows != 2 || sessions.RowDifferences != 0 || sessions.NodeDifferences != 0 {
		t.Errorf("the session census reads %d row and %d node difference(s) over %d row(s), want none over 2: %+v %+v",
			sessions.RowDifferences, sessions.NodeDifferences, sessions.Rows, sessions.ReportedRows, sessions.ReportedNodes)
	}
}

func requireTheSessionBatchLockOrder(t *testing.T) {
	writes := newAddressingWrites(t)
	database := writes.database
	facts.LetRowsDiffer(t, database.Pool)
	seedPreStoreFollowers(t, writes)
	owner := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: "issue CENS-1's owner lock", Step: lockstep.StepOwner},
		store.IssueOwner("CENS-1"))
	holds := []*lockstep.Hold{owner}
	for _, session := range []string{preStoreFollower, preStoreAsker, preStoreLeft} {
		holds = append(holds, holdWrite(t, database, &lockstep.Hold{
			Name: "the node row of " + session, Step: lockstep.StepNode, Taken: true,
			Kind: graphstore.KindSession, ID: session, Statement: "with graph_nodes_written as (",
		}, []graphstore.Node{graphstore.SessionNode(session, backfillActor, time.Now(), graphstore.NoEvent)}, nil))
	}
	report := followTheRun(t, database, "writeSessionBatch", func(ctx context.Context, database *store.Store) (BackfillReport, error) {
		done, err := backfillSessions(ctx, database)
		return BackfillReport{Kinds: []KindBackfill{done}}, err
	}, holds)
	if done := reportedKind(t, report, graphstore.KindSession); done.Rows != 3 || !done.Complete {
		t.Errorf("the backfill reports %#v for sessions, want 3 rows and every session complete", done)
	}
}
