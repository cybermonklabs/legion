package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lockOrderDocument = "b2000000-0000-4000-8000-000000000001"
	holdEmbedding     = `select from embeddings where kind = $1 and id = $2 for update`
)

type rowsWriter struct {
	name string
	run  func(ctx context.Context, database *store.Store) error
}

type embedderWrite struct {
	name    string
	seed    func(t *testing.T, database *store.Store) []pendingRow
	run     func(ctx context.Context, deps Deps, rows []pendingRow) error
	rewrite string
}

const rewriteLockOrderWindow = `select embeddings_enqueue_window($1, $2, 'Rewritten', array['b2'])`

var (
	claimRenewed = embedderWrite{"the renewal of the claim", seedDocumentWindows, extendClaim, rewriteLockOrderWindow}

	vectorsCommitted = embedderWrite{"the commit of the vectors", seedDocumentWindows,
		func(ctx context.Context, deps Deps, rows []pendingRow) error {
			_, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)))
			return err
		}, rewriteLockOrderWindow}

	retryScheduled = embedderWrite{"the schedule of a retry", seedDocumentWindows,
		func(ctx context.Context, deps Deps, rows []pendingRow) error {
			if retryRows(ctx, deps, rows, false) {
				return errors.New("the retry was not written")
			}
			return nil
		}, rewriteLockOrderWindow}

	staleIssuesRepaired = embedderWrite{"the repair of stale issues", seedStaleIssues,
		func(ctx context.Context, deps Deps, _ []pendingRow) error {
			return runIssueStep(ctx, deps, repairStaleIssues)
		},
		`update issues set title = 'Rewritten' where key = $2 and $1::text = 'issue'`}
)

func (w embedderWrite) of(rows []pendingRow) rowsWriter {
	return rowsWriter{w.name, func(ctx context.Context, database *store.Store) error {
		return w.run(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, rows)
	}}
}

func runIssueStep(ctx context.Context, deps Deps, statement string) error {
	var changed int64
	return coverStep{&changed, statement, []any{issueKind, coverageStatementRows}}.run(ctx, deps, issueKind)
}

func writeLockOrderDocument(edited string) rowsWriter {
	markdown, blocks := documentOf(
		[3]string{"b3", "heading", "# The first heading" + edited},
		[3]string{"b2", "heading", "# The second heading" + edited},
		[3]string{"b1", "heading", "# The third heading" + edited})
	return rowsWriter{"the write of the document's windows", func(ctx context.Context, database *store.Store) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return refs.WriteDocumentWindows(ctx, tx, lockOrderDocument, markdown, blocks)
		})
	}}
}

func seedDocumentWindows(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ORDER', 'Lock order', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'ORDER', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, lockOrderDocument)
	mustExec(t, database.Pool, `insert into document_block_versions (artifact_id, version, windows_owed_at)
		values ($1::uuid, 1, now())`, lockOrderDocument)
	if err := writeLockOrderDocument("").run(context.Background(), database); err != nil {
		t.Fatalf("write the document's windows: %v", err)
	}
	return lastKeyFirst(t, database, refs.DocumentWindowKind)
}

func seedMovedComment(t *testing.T, database *store.Store) (rows []pendingRow, deletion rowsWriter) {
	t.Helper()
	comment := seedItems(t, database.Pool, "ORDER").comment
	inTransaction := func(what string, run func(ctx context.Context, tx pgx.Tx) error) {
		t.Helper()
		ctx := context.Background()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return run(ctx, tx) }); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, body := range []string{"# One\n\n# Two\n\n# Three", "# Three\n\n# Two\n\n# One"} {
		inTransaction("save the comment", func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update comments set body = $2 where id = $1::uuid`, comment, body); err != nil {
				return err
			}
			_, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment, body, text.Origins{}, time.Now(), nil, nil)
			return err
		})
	}
	inTransaction("write the comment's windows", func(ctx context.Context, tx pgx.Tx) error {
		if written, err := refs.WriteItemWindows(ctx, tx, refs.ItemComment, comment); err != nil || !written {
			return fmt.Errorf("written: %t: %w", written, err)
		}
		return nil
	})
	return lastKeyFirst(t, database, refs.ItemComment.WindowKind()), rowsWriter{"the deletion of the comment's windows",
		func(ctx context.Context, database *store.Store) error {
			return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return refs.TombstoneItem(b, refs.ItemComment, comment)
				})
			})
		}}
}

func seedStaleIssues(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	for _, issue := range []string{"ORDER-3", "ORDER-2", "ORDER-1"} {
		seedIssue(t, database, "ORDER", issue, "The title of "+issue)
	}
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = title || ', restored' where project_key = 'ORDER'`)
	})
	return lastKeyFirst(t, database, issueKind)
}

func lastKeyFirst(t *testing.T, database *store.Store, kind string) []pendingRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select kind, id, text_snapshot, content_hash from embeddings where kind = $1 order by id desc`, kind)
	if err != nil {
		t.Fatalf("read the rows of kind %s: %v", kind, err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRow, error) {
		var read pendingRow
		err := row.Scan(&read.kind, &read.id, &read.text, &read.contentHash)
		return read, err
	})
	if err != nil || len(read) != 3 {
		t.Fatalf("%d rows of kind %s, want 3: %v", len(read), kind, err)
	}
	return read
}

func startBehind(t *testing.T, database *store.Store, holder pgx.Tx, writer rowsWriter, settings ...string) <-chan error {
	t.Helper()
	backend := storetest.SingleConnection(t, database)
	for _, setting := range append([]string{`set enable_mergejoin = off`}, settings...) {
		mustExec(t, backend.Pool, setting)
	}
	var pid uint32
	if err := backend.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s: %v", writer.name, err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered, returned := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(returned)
		answered <- writer.run(ctx, backend)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, writer.name+" to return", returned)
	})
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s did not wait for the held row: %v", writer.name, err)
	}
	return answered
}

func requireBothFinish(t *testing.T, held *lockstep.Hold, names [2]string, answers [2]<-chan error) {
	t.Helper()
	held.Release()
	var errs [2]error
	for i, answered := range answers {
		errs[i] = testwait.Receive(t, names[i]+" once the middle row is free", answered)
	}
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("%s ended with %v and %s with %v, want both to finish", names[0], errs[0], names[1], errs[1])
	}
}

// TestTheEmbedderAndTheWriteOfTheSameWindowsBothFinish: the write of an item's windows locks each window that the item
// has, also one whose text stands, and the embedder writes several windows at once. While the middle window is held, each
// of the two takes the window that it takes first and waits. Two that begin at different ends each hold what the other
// needs, and Postgres ends one of them.
func TestTheEmbedderAndTheWriteOfTheSameWindowsBothFinish(t *testing.T) {
	t.Parallel()
	document := func(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter) {
		return seedDocumentWindows(t, database), writeLockOrderDocument(", edited")
	}
	for _, pair := range []struct {
		embedder embedderWrite
		windows  string
		seed     func(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter)
	}{
		{claimRenewed, "a changed document", document},
		{vectorsCommitted, "a changed document", document},
		{retryScheduled, "a changed document", document},
		{vectorsCommitted, "a deleted comment", seedMovedComment},
	} {
		for _, embedderFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s and %s, the embedder first: %t", pair.embedder.name, pair.windows, embedderFirst), func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				rows, write := pair.seed(t, database)
				held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the middle window"}, holdEmbedding, rows[1].kind, rows[1].id)
				first, second := pair.embedder.of(rows), write
				if !embedderFirst {
					first, second = second, first
				}
				firstAnswer := startBehind(t, database, held.Tx, first)
				secondAnswer := startBehind(t, database, held.Tx, second)
				requireBothFinish(t, held, [2]string{first.name, second.name}, [2]<-chan error{firstAnswer, secondAnswer})
			})
		}
	}
}

// TestTwoCoveragePassesAtOnceBothFinish: every process runs the coverage pass at its start, so two of them write the rows
// of the same issues at once. Postgres can give each its own plan, and each plan its own order.
func TestTwoCoveragePassesAtOnceBothFinish(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name, statement, hold string
		seed                  func(t *testing.T, database *store.Store)
	}{
		{"the insert of missing issues", insertMissingIssues, `select embeddings_enqueue($1, $2, 'Held')`,
			func(t *testing.T, database *store.Store) {
				t.Helper()
				seedStaleIssues(t, database)
				mustExec(t, database.Pool, `delete from embeddings where kind = $1`, issueKind)
			}},
		{"the repair of stale issues", repairStaleIssues, holdEmbedding,
			func(t *testing.T, database *store.Store) {
				t.Helper()
				seedStaleIssues(t, database)
			}},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			step.seed(t, database)
			held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the middle issue"}, step.hold, issueKind, "ORDER-2")
			pass := rowsWriter{step.name, func(ctx context.Context, database *store.Store) error {
				return runIssueStep(ctx, Deps{Store: database, Embedder: &fakeEmbedder{}}, step.statement)
			}}
			byPlace := startBehind(t, database, held.Tx, pass, `set enable_indexscan = off`, `set enable_bitmapscan = off`)
			byKey := startBehind(t, database, held.Tx, pass,
				`set enable_mergejoin = on`, `set enable_hashjoin = off`, `set enable_nestloop = off`)
			requireBothFinish(t, held, [2]string{"the pass that reads the issues by place", "the pass that reads them by key"},
				[2]<-chan error{byPlace, byKey})
		})
	}
}

// TestTheEmbedderLeavesARowThatChangedWhileItWaited: each write of the embedder is for the text that it read, so a row
// whose text another transaction changes while the embedder waits for its lock keeps all that this transaction wrote.
func TestTheEmbedderLeavesARowThatChangedWhileItWaited(t *testing.T) {
	t.Parallel()
	for _, write := range []embedderWrite{claimRenewed, vectorsCommitted, retryScheduled, staleIssuesRepaired} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			rows := write.seed(t, database)
			read := func(q store.Queryer, row pendingRow) string {
				t.Helper()
				var stored string
				if err := q.QueryRow(ctx, `select to_jsonb(e)::text from embeddings e where kind = $1 and id = $2`, row.kind, row.id).Scan(&stored); err != nil {
					t.Fatalf("read the row of %s: %v", row.id, err)
				}
				return stored
			}
			want := map[string]string{}
			for _, row := range rows {
				want[row.id] = read(database.Pool, row)
			}
			rewrite := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the rewritten row"}, write.rewrite, rows[1].kind, rows[1].id)
			rewritten := read(rewrite.Tx, rows[1])
			if rewritten == want[rows[1].id] {
				t.Fatalf("the rewrite left the row of %s as it was: %s", rows[1].id, rewritten)
			}
			answered := startBehind(t, database, rewrite.Tx, write.of(rows))
			if err := rewrite.Tx.Commit(ctx); err != nil {
				t.Fatalf("commit the rewrite: %v", err)
			}
			if err := testwait.Receive(t, fmt.Sprintf("%s after the rewrite", write.name), answered); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			if got := read(database.Pool, rows[1]); got != rewritten {
				t.Errorf("%s changed the row that was rewritten meanwhile\n from %s\n   to %s", write.name, rewritten, got)
			}
			for _, row := range []pendingRow{rows[0], rows[2]} {
				if read(database.Pool, row) == want[row.id] {
					t.Errorf("%s did not write the row of %s, whose text stands", write.name, row.id)
				}
			}
		})
	}
}
