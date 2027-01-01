//go:build testhooks

package specquery_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// nodeStatement is the start of the common writer's node statement, which takes the issue's node
// row beside the requirement rows, in ascending (kind, id).
const nodeStatement = "insert into graph_nodes ("

type race struct {
	waited bool
	waits  string
	head   specquery.Head
	answer string
	query  specquery.Query
}

// race writes a settled requirement of the first issue, then two more in two transactions: the
// second writer starts while the first holds its write uncommitted, and the first commits once the
// second waits for it or has finished.
func (f *fixture) race() race {
	f.t.Helper()
	f.requirement(graphstore.StateSettled, person)
	first, err := f.database.Pool.Begin(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer first.Rollback(f.ctx)
	firstNodes, firstTuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
	if err := graphstore.Write(f.ctx, first, firstNodes, firstTuples); err != nil {
		f.t.Fatalf("the first writer: %v", err)
	}
	conn, err := f.database.Pool.Acquire(f.ctx)
	if err != nil {
		f.t.Fatalf("acquire a connection for the second writer: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	nodes, tuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
	done := make(chan error, 1)
	go func() {
		defer conn.Release()
		done <- pgx.BeginFunc(f.ctx, conn, func(tx pgx.Tx) error { return graphstore.Write(f.ctx, tx, nodes, tuples) })
	}()
	got := race{}
	answer, answered := storetest.WaitForQueuedBehind(f.t, first, pid, done)
	switch {
	case answered && answer != nil:
		f.t.Fatalf("the second writer: %v", answer)
	case !answered:
		got.waited, got.waits = true, lockstep.WaitingStatement(f.t, f.database, pid)
	}
	if err := first.Commit(f.ctx); err != nil {
		f.t.Fatalf("commit the first writer: %v", err)
	}
	if got.waited {
		if err := testwait.Receive(f.t, "the second writer to commit", done); err != nil {
			f.t.Fatalf("the second writer: %v", err)
		}
	}
	got.query = f.query(f.issue(1))
	got.head, got.answer = f.head(f.issue(1)), specquery.Digest(specquery.Record(got.query))
	return got
}

//nolint:paralleltest // its control clears the store's write of the issue's node, which every write of a requirement or a check reads
func TestADelayedWriterCannotChangeARecordedRevision(t *testing.T) {
	t.Run("the second writer waits for the issue's node and reads what the first committed", func(t *testing.T) {
		f := newFixture(t)
		got := f.race()
		if !got.waited || !strings.HasPrefix(got.waits, nodeStatement) {
			t.Errorf("the second writer waited %t, at %q; want it to wait at the node statement, which takes the issue's node (%q)",
				got.waited, got.waits, nodeStatement)
		}
		if len(got.query.Requirements) != 3 {
			t.Fatalf("the query holds %d requirements, want the three written", len(got.query.Requirements))
		}
		if got.head.Revision != 3 || got.head.Digest != got.answer {
			t.Errorf("the head is revision %d with digest %s, want revision 3 with the digest of the three requirements, %s",
				got.head.Revision, got.head.Digest, got.answer)
		}
	})
	t.Run("control: without the issue's node the second writer stores what it read before the first committed", func(t *testing.T) {
		defer graphstore.TakeNoIssueNodes()()
		f := newFixture(t)
		got := f.race()
		if got.waited {
			t.Errorf("the second writer waits at %q with no issue's node in the write", got.waits)
		}
		if got.head.Digest == got.answer || got.head.Revision == 3 {
			t.Errorf("without the issue's node the head still holds revision %d and the digest of the three requirements (%s): the race this test sets up did not happen, so its first case proves nothing",
				got.head.Revision, got.head.Digest)
		}
	})
}

func (f *fixture) issueNode(issue string) (graphstore.Node, bool) {
	f.t.Helper()
	node, found, err := graphstore.ReadAnyNode(f.ctx, f.database.Pool, graphstore.KindIssue, issue)
	if err != nil {
		f.t.Fatalf("read the node of %s: %v", issue, err)
	}
	return node, found
}

//nolint:paralleltest // its control clears the store's write of the issue's node, which every write of a requirement or a check reads
func TestAWriteOfARequirementMakesTheNodeOfAnIssueThatHasNone(t *testing.T) {
	t.Run("the write makes the issue's node from its row, and a second write keeps it", func(t *testing.T) {
		f := newFixture(t)
		if node, found := f.issueNode(f.issue(1)); found {
			t.Fatalf("the fixture's issue %s has a node before any write: %+v", f.issue(1), node)
		}
		f.requirement(graphstore.StateSettled, person)
		node, found := f.issueNode(f.issue(1))
		creator := model.Actor{Kind: "user", ID: "alice"}
		if !found || node.State != graphstore.StateLive || node.Visibility != graphstore.VisibilityProject ||
			node.Project != specProject || node.MadeBy.Kind != creator.Kind || node.MadeBy.ID != creator.ID {
			t.Fatalf("after a requirement of %s the issue's node is %+v (found %t), want a live project node of %s made by its creator",
				f.issue(1), node, found, specProject)
		}
		states := f.values(f.issue(1), graphstore.AttributeState)
		if states == 0 {
			t.Fatalf("the issue's node %s holds no state value, so the count below could not see a second one", f.issue(1))
		}
		f.requirement(graphstore.StateProposed, agent)
		if again := f.values(f.issue(1), graphstore.AttributeState); again != states {
			t.Errorf("a second requirement of %s appended %d state tuples to the issue's node, want none: it restates the node", f.issue(1), again-states)
		}
		if head := f.head(f.issue(1)); head.Revision != 2 {
			t.Errorf("after two writes the head of %s is revision %d, want 2", f.issue(1), head.Revision)
		}
	})
	t.Run("control: without the store's write of the issue's node the issue has none", func(t *testing.T) {
		defer graphstore.TakeNoIssueNodes()()
		f := newFixture(t)
		f.requirement(graphstore.StateSettled, person)
		if node, found := f.issueNode(f.issue(1)); found {
			t.Errorf("with the write of the issue's node cleared, %s has a node: %+v, so the first case's node comes from elsewhere", f.issue(1), node)
		}
	})
}

// TestReconcileBringsEveryHeadToItsIssuesRecord writes, as a server of the release before the
// spec revision does, with neither the issue's node nor the hook: a second requirement of an issue
// whose head the first one wrote, which leaves that head stale, and a requirement of an issue that
// has no node. Reconcile brings both to their records and leaves a third head, which matches its
// record, as it stands.
//
//nolint:paralleltest // it clears the store's write of the issue's node and the hook, which every write of a requirement or a check reads
func TestReconcileBringsEveryHeadToItsIssuesRecord(t *testing.T) {
	f := newFixture(t)
	if _, err := f.database.Pool.Exec(f.ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-3', $1, 3, 'A third issue', '{"kind":"user","id":"alice"}', 'p')
	`, specProject); err != nil {
		t.Fatalf("create the third issue: %v", err)
	}
	writeOn := func(issue string) {
		t.Helper()
		var comment string
		if err := f.database.Pool.QueryRow(f.ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Keep the order.') returning id::text
		`, issue).Scan(&comment); err != nil {
			t.Fatalf("create a comment on %s: %v", issue, err)
		}
		nodes, tuples := f.requirementWrite(uuid.NewString(), graphstore.StateSettled, person)
		tuples[0].ToID, tuples[1].ToID = issue, comment
		if err := f.write(nodes, tuples); err != nil {
			t.Fatalf("write a settled requirement of %s: %v", issue, err)
		}
	}
	stale, headless, kept := f.issue(1), f.issue(2), f.issue(3)
	writeOn(stale)
	writeOn(kept)
	staleBefore, keptBefore := f.head(stale), f.head(kept)
	earlierRelease := func() {
		restore := graphstore.TakeNoIssueNodes()
		defer restore()
		graphstore.OnConversationWritten(func(context.Context, pgx.Tx, []graphstore.WrittenIssue) error { return nil })
		defer graphstore.OnConversationWritten(specquery.Advance)
		writeOn(stale)
		writeOn(headless)
	}
	earlierRelease()
	if _, found := f.issueNode(headless); found {
		t.Fatalf("the earlier release's write made the node of %s", headless)
	}
	if head, found, err := specquery.ReadHead(f.ctx, f.database.Pool, headless); err != nil || found {
		t.Fatalf("the earlier release's write made the head of %s: %+v, %t, %v", headless, head, found, err)
	}
	reconciled, err := specquery.Reconcile(f.ctx, f.database.Pool)
	if err != nil {
		t.Fatalf("reconcile the heads: %v", err)
	}
	if want := []string{stale, headless}; !slices.Equal(reconciled, want) {
		t.Errorf("Reconcile answered %v, want %v", reconciled, want)
	}
	if got := f.head(stale); got.Revision != staleBefore.Revision+1 || got.Digest != f.answer(stale) || got.Digest == staleBefore.Digest {
		t.Errorf("the stale head of %s is revision %d, digest %s; want revision %d and its record's digest %s, not the stale %s",
			stale, got.Revision, got.Digest, staleBefore.Revision+1, f.answer(stale), staleBefore.Digest)
	}
	if got := f.head(headless); got.Revision != 1 || got.Digest != f.answer(headless) {
		t.Errorf("the written head of %s is revision %d, digest %s; want revision 1, digest %s",
			headless, got.Revision, got.Digest, f.answer(headless))
	}
	if _, found := f.issueNode(headless); !found {
		t.Errorf("Reconcile wrote the head of %s and left the issue with no node", headless)
	}
	if got := f.head(kept); got != keptBefore {
		t.Errorf("control: the head of %s, which matched its record, changed from %+v to %+v", kept, keptBefore, got)
	}
	again, err := specquery.Reconcile(f.ctx, f.database.Pool)
	if err != nil || len(again) != 0 {
		t.Errorf("control: a second Reconcile answered %v (%v), want no issue once every head matches its record", again, err)
	}
}
