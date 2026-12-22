package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// heldPass is one pass whose transactions take an owner lock first: its seed, the owner it takes,
// the pass run once (an error where it wrote other than what it must), and whether what it writes
// is in the database.
type heldPass struct {
	name  string
	owner store.Owner
	seed  func(t *testing.T, database *store.Store)
	run   func(ctx context.Context, database *store.Store) error
	wrote func(t *testing.T, database *store.Store) bool
}

// heldPasses are the passes of the backfill and of the block-index tick that take an owner lock
// first in each of their transactions: the decisions step's object pass (writeObjectBatch) and ask
// pass (writeAskBatch), the tick's orphan sweep (StateOrphanedGone) and stale lens sweep
// (StateStaleLensesGone), and the backfill's comment batch (writeCommentBatch).
var heldPasses = []heldPass{
	{
		name:  "object-pass/writeObjectBatch",
		owner: store.IssueOwner("ASKS-1"),
		seed: func(t *testing.T, database *store.Store) {
			seedHeldAsk(t, database)
			if _, err := database.Pool.Exec(context.Background(), `
				insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				values ('ASKS-1', 'ASKS', 'held-md', 'held.md', 'doc', '{"kind":"user","id":"bob"}')
			`); err != nil {
				t.Fatalf("write a document of ASKS-1 as a build before the store writes one: %v", err)
			}
		},
		run: func(ctx context.Context, database *store.Store) error {
			_, err := backfillObjectNodes(ctx, database)
			return err
		},
		wrote: func(t *testing.T, database *store.Store) bool { return heldDocumentsNamingNoNode(t, database) == 0 },
	},
	{
		name:  "asks/writeAskBatch",
		owner: store.IssueOwner("ASKS-1"),
		seed: func(t *testing.T, database *store.Store) {
			seedHeldAsk(t, database)
			if _, err := backfillObjectNodes(poolguard.WithTransactionTracking(context.Background()), database); err != nil {
				t.Fatalf("write the nodes of ASKS-1 and its ask: %v", err)
			}
		},
		run: func(ctx context.Context, database *store.Store) error {
			done, err := backfillAsks(ctx, database)
			if err == nil && done.Rows != 1 {
				err = fmt.Errorf("the ask pass stated %d rows, want the ask's one", done.Rows)
			}
			return err
		},
		wrote: func(t *testing.T, database *store.Store) bool {
			t.Helper()
			var owed int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) `+askRowsOwed).Scan(&owed); err != nil {
				t.Fatalf("count the asks naming no node: %v", err)
			}
			return owed == 0
		},
	},
	{
		name:  "orphan-sweep/StateOrphanedGone",
		owner: store.IssueOwner(orphanIssue),
		seed:  func(t *testing.T, database *store.Store) { seedOrphan(t, database, "notes-md") },
		run: func(ctx context.Context, database *store.Store) error {
			return StateOrphanedGone(ctx, database, orphanIssue+"/notes-md")
		},
		wrote: func(t *testing.T, database *store.Store) bool {
			t.Helper()
			node, _, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindArtifact, orphanIssue+"/notes-md")
			if err != nil {
				t.Fatalf("read the orphaned node: %v", err)
			}
			return node.State == graphstore.StateGone
		},
	},
	{
		name:  "stale-lens-sweep/StateStaleLensesGone",
		owner: store.IssueOwner(orphanIssue),
		seed: func(t *testing.T, database *store.Store) {
			seedOrphan(t, database, "lensed-md", "00000000-0000-4000-8000-0000000005a1")
		},
		run: func(ctx context.Context, database *store.Store) error {
			stated, err := StateStaleLensesGone(ctx, database)
			if err == nil && stated != 1 {
				err = fmt.Errorf("the stale lens sweep stated %d lenses gone, want the one stale lens", stated)
			}
			return err
		},
		wrote: func(t *testing.T, database *store.Store) bool {
			t.Helper()
			var lenses []graphstore.Node
			if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
				var err error
				lenses, _, err = readStaleLenses(context.Background(), tx)
				return err
			}); err != nil {
				t.Fatalf("read the stale lenses: %v", err)
			}
			return len(lenses) == 0
		},
	},
	{
		name:  "comments/writeCommentBatch",
		owner: store.IssueOwner("IDEN-1"),
		seed: func(t *testing.T, database *store.Store) {
			at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
			seedIdentityIssue(t, database, at, model.Actor{Kind: "user", ID: "alice"})
			if _, err := database.Pool.Exec(context.Background(), `
				insert into comments (id, issue_key, author, body, created_at)
				values ('11111111-1111-4111-8111-111111111112', 'IDEN-1', '{}', 'A held remark.', $1)
			`, at); err != nil {
				t.Fatal(err)
			}
		},
		run: func(ctx context.Context, database *store.Store) error {
			ids, causes, _, err := readCommentRows(ctx, database, zeroUUID)
			if err != nil || len(ids) != 1 {
				return fmt.Errorf("read the unmarked comment: %d row(s), %w; want 1", len(ids), err)
			}
			written, _, _, err := writeCommentBatch(ctx, database, ids, causes)
			if err == nil && written != 1 {
				err = fmt.Errorf("the comment batch wrote %d comments, want the one", written)
			}
			return err
		},
		wrote: func(t *testing.T, database *store.Store) bool {
			t.Helper()
			ids, _, _, err := readCommentRows(context.Background(), database, zeroUUID)
			if err != nil {
				t.Fatalf("read the unmarked comments: %v", err)
			}
			return len(ids) == 0
		},
	},
}

// TestThePassesWaitForTheirOwnersOutsideTheirTransactions: each pass (heldPasses) holds its owner
// before its transaction begins. Another session holds the owner's lock for storetest.HeldWaitSpan
// once the pass's backend queues behind it. Each row requires the wait to be on the hold's
// statement with no transaction older than storetest.HeldWaitTransactionBound, the wait and the
// pass's write after the release in different virtualtransactions, and the pass, let in by the
// release, to write. Every pass runs under a tracked context, as its entry point's does.
func TestThePassesWaitForTheirOwnersOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, pass := range heldPasses {
		t.Run(pass.name, func(t *testing.T) {
			database := storetest.Open(t)
			pass.seed(t, database)
			lock := storetest.HeldOwner(pass.owner, store.OwnerHoldStatement)
			got, samples := storetest.HoldPastTries(t, database, 0, lock, func() error {
				return pass.run(poolguard.WithTransactionTracking(context.Background()), database)
			})
			samples.RequireOutside(t, lock.Statement)
			if got != nil {
				t.Fatalf("the pass after the hold: %v", got)
			}
			if !pass.wrote(t, database) {
				t.Fatal("the pass answered nil but what it writes is not in the database")
			}
		})
	}
}

// seedHeldAsk writes project ASKS, its issue ASKS-1 and an ask of it a session asked and bob
// answered, as a build before the store writes them: no node names any of them.
func seedHeldAsk(t *testing.T, database *store.Store) {
	t.Helper()
	text := "The node store."
	answer, err := json.Marshal(model.AskAnswer{User: "bob", Selected: []string{}, Text: &text, At: time.Now().UTC()})
	if err != nil {
		t.Fatalf("encode bob's answer: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with project as (
			insert into projects (key, name, default_assignee) values ('ASKS', 'Asks', 'bob') returning key
		), issue as (
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'ASKS-1', key, 1, 'Asked', '{"kind":"user","id":"bob"}', 'U' from project
			returning key
		)
		insert into asks (issue_key, author, question, state, answer)
		select key, '{"kind":"session","id":"ses_asked"}', 'Which store?', 'answered', $1::jsonb from issue
	`, answer); err != nil {
		t.Fatalf("write the answered ask a build before the store wrote: %v", err)
	}
}

// heldDocumentsNamingNoNode is how many documents of ASKS-1 no node of the store names.
func heldDocumentsNamingNoNode(t *testing.T, database *store.Store) int {
	t.Helper()
	var owed int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifacts a
		where a.issue_key = 'ASKS-1' and not exists (select 1 from graph_nodes n where n.kind = 'artifact' and n.id = a.ref_key)
	`).Scan(&owed); err != nil {
		t.Fatalf("count the documents of ASKS-1 naming no node: %v", err)
	}
	return owed
}
