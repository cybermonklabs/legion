package embedqueue

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	windowLockDocument = "b2000000-0000-4000-8000-000000000001"
	windowLockOrder    = "order by e.kind, e.id"
	windowLockGate     = "where (select count(*) from locked) >= 0"
)

func windowLockRows() []pendingRow {
	rows := []pendingRow{
		{id: windowLockDocument + "#b2", text: "The second window"},
		{id: windowLockDocument + "#b3", text: "The third window"},
		{id: windowLockDocument + "#b1", text: "The first window"},
	}
	for index := range rows {
		rows[index].kind = refs.DocumentWindowKind
		rows[index].contentHash = fmt.Sprintf("%x", sha256.Sum256([]byte(rows[index].text)))
	}
	return rows
}

func seedWindowLockDocument(t *testing.T, database *store.Store) {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('WLOCK', 'Window lock', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'WLOCK', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, windowLockDocument)
	mustExec(t, database.Pool, `insert into document_block_versions (artifact_id, version, windows_owed_at)
		values ($1::uuid, 1, now())`, windowLockDocument)
}

func seedWindowLockRows(t *testing.T, database *store.Store, rows []pendingRow) {
	t.Helper()
	for _, row := range rows {
		owner, block, _ := strings.Cut(row.id, "#")
		enqueueWindow(t, database.Pool, row.kind, owner, block, row.text, block)
	}
}

func rewrittenWindowLockDocument() (string, []model.ArtifactBlock) {
	return documentOf(
		[3]string{"b2", "heading", "# Rewritten second"},
		[3]string{"b3", "heading", "# Rewritten third"},
	)
}

func sentWindowWrite(t *testing.T, ctx context.Context, database *store.Store, markdown string, blocks []model.ArtifactBlock) sentStatement {
	t.Helper()
	recorder := &sentBatches{}
	traced := storetest.TracedStore(t, database, recorder)
	tx, err := traced.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a traced window write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := refs.WriteDocumentWindows(ctx, tx, windowLockDocument, markdown, blocks); err != nil {
		t.Fatalf("capture WriteDocumentWindows: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the captured window write: %v", err)
	}
	writes := slices.DeleteFunc(recorder.take(), func(sent sentStatement) bool {
		return !strings.Contains(sent.sql, "embeddings_enqueue_window")
	})
	if len(writes) != 1 {
		t.Fatalf("WriteDocumentWindows sent %d window statements, want 1", len(writes))
	}
	return writes[0]
}

func withoutWindowLockClause(t *testing.T, statement, clause string) string {
	t.Helper()
	if strings.Count(statement, clause) != 1 {
		t.Fatalf("the statement does not hold %q once: %s", clause, statement)
	}
	return strings.Replace(statement, clause, "", 1)
}

func raceWindowWriteFirst(
	t *testing.T,
	ctx context.Context,
	database *store.Store,
	windowWrite func(ctx context.Context, tx pgx.Tx) error,
	queueWrite func(ctx context.Context, queue *store.Store) error,
) (windowErr, queueErr error) {
	t.Helper()
	holder := holdWindow(t, ctx, database, windowLockDocument+"#b3")
	writer := beginForTest(t, ctx, database)
	writerPID := writer.Conn().PgConn().PID()
	written := startInBackground(t, ctx, "the window write", func(ctx context.Context) error {
		if err := windowWrite(ctx, writer); err != nil {
			_ = writer.Rollback(context.Background())
			return err
		}
		return writer.Commit(ctx)
	})
	if err, early := storetest.WaitForQueuedBehind(t, holder, writerPID, written); early {
		t.Fatalf("the window write did not wait for the held window: %v", err)
	}
	queue, queuePID := queueBackend(t, ctx, database)
	queued := startInBackground(t, ctx, "the queue's write", func(ctx context.Context) error { return queueWrite(ctx, queue) })
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, writerPID, queuePID, queued); early {
		t.Fatalf("the queue's write did not wait for the window write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held window: %v", err)
	}
	return testwait.Receive(t, "the window write after the held window is free", written),
		testwait.Receive(t, "the queue's write after the window write", queued)
}

func raceQueueWriteFirstWithWindows(
	t *testing.T,
	ctx context.Context,
	database *store.Store,
	windowWrite func(ctx context.Context, tx pgx.Tx) error,
	queueWrite func(ctx context.Context, queue *store.Store) error,
) (windowErr, queueErr error) {
	t.Helper()
	holder := holdWindow(t, ctx, database, windowLockDocument+"#b2")
	queue, queuePID := queueBackend(t, ctx, database)
	queued := startInBackground(t, ctx, "the queue's write", func(ctx context.Context) error { return queueWrite(ctx, queue) })
	if err, early := storetest.WaitForQueuedBehind(t, holder, queuePID, queued); early {
		t.Fatalf("the queue's write did not wait for the held window: %v", err)
	}
	writer := beginForTest(t, ctx, database)
	writerPID := writer.Conn().PgConn().PID()
	written := startInBackground(t, ctx, "the window write", func(ctx context.Context) error {
		if err := windowWrite(ctx, writer); err != nil {
			_ = writer.Rollback(context.Background())
			return err
		}
		return writer.Commit(ctx)
	})
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, queuePID, writerPID, written); early {
		t.Fatalf("the window write did not wait for the queue's write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held window: %v", err)
	}
	return testwait.Receive(t, "the window write after the queue's write", written),
		testwait.Receive(t, "the queue's write after the held window is free", queued)
}

func requireRewrittenWindows(t *testing.T, ctx context.Context, database *store.Store, markdown string, blocks []model.ArtifactBlock, wantVectors bool) {
	t.Helper()
	expected := refs.DocumentWindows("Notes", markdown, blocks)
	wantIDs := make([]string, len(expected))
	wantTexts := make([]string, len(expected))
	for i, window := range expected {
		wantIDs[i] = windowLockDocument + "#" + window.IDSuffix
		wantTexts[i] = window.Text
	}
	rows, err := database.Pool.Query(ctx, `
		select id, text_snapshot, embedding is not null
		from embeddings
		where kind = $1 and split_part(id, '#', 1) = $2
		order by id
	`, refs.DocumentWindowKind, windowLockDocument)
	if err != nil {
		t.Fatalf("read the rewritten windows: %v", err)
	}
	defer rows.Close()
	var gotIDs, gotTexts []string
	var vectors int
	for rows.Next() {
		var id, text string
		var hasVector bool
		if err := rows.Scan(&id, &text, &hasVector); err != nil {
			t.Fatalf("scan a rewritten window: %v", err)
		}
		gotIDs = append(gotIDs, id)
		gotTexts = append(gotTexts, text)
		if hasVector {
			vectors++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rewritten windows: %v", err)
	}
	if !slices.Equal(gotIDs, wantIDs) || !slices.Equal(gotTexts, wantTexts) {
		t.Errorf("stored windows = (%v, %q), want (%v, %q)", gotIDs, gotTexts, wantIDs, wantTexts)
	}
	if wantVectors && vectors != len(wantIDs) {
		t.Errorf("%d of %d rewritten windows kept the committed vector, want %d", vectors, len(wantIDs), len(wantIDs))
	}
	var blockState string
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select coalesce((select block_state from embedding_window_states where kind = $1 and owner_key = $2), ''),
		       (select windows_owed_at is not null from document_block_versions where artifact_id = $2::uuid)
	`, refs.DocumentWindowKind, windowLockDocument).Scan(&blockState, &owed); err != nil {
		t.Fatalf("read the window state stamp: %v", err)
	}
	if blockState != "1" || owed {
		t.Errorf("window stamp = (%q, owed=%t), want (\"1\", owed=false)", blockState, owed)
	}
}

func TestWindowWriteAndQueueWriteOfTheSameWindowsBothFinish(t *testing.T) {
	t.Parallel()
	markdown, blocks := rewrittenWindowLockDocument()
	for _, write := range queueRowsWrites {
		for _, start := range []struct {
			name       string
			queueFirst bool
			race       func(*testing.T, context.Context, *store.Store, func(context.Context, pgx.Tx) error, func(context.Context, *store.Store) error) (error, error)
		}{
			{"the window write first", false, raceWindowWriteFirst},
			{"the queue write first", true, raceQueueWriteFirstWithWindows},
		} {
			t.Run(write.name+"/"+start.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database, rows := storetest.Open(t), windowLockRows()
				seedWindowLockDocument(t, database)
				seedWindowLockRows(t, database, rows)
				windowErr, queueErr := start.race(t, ctx, database,
					func(ctx context.Context, tx pgx.Tx) error {
						return refs.WriteDocumentWindows(ctx, tx, windowLockDocument, markdown, blocks)
					},
					func(ctx context.Context, queue *store.Store) error {
						return write.run(ctx, Deps{Store: queue, Embedder: &fakeEmbedder{}}, rows)
					},
				)
				if windowErr != nil || queueErr != nil {
					t.Fatalf("the two cannot both finish: the window write %v, the queue's write %v", windowErr, queueErr)
				}
				requireRewrittenWindows(t, ctx, database, markdown, blocks, start.queueFirst && write.name == "commit the vectors")
			})
		}
	}
}

// TestAnUnorderedWindowWriteDeadlocksWithAQueueWrite is the control of
// TestWindowWriteAndQueueWriteOfTheSameWindowsBothFinish. The write without a row order runs with
// index and bitmap scans off, so that it takes the rows in the order of the heap.
func TestAnUnorderedWindowWriteDeadlocksWithAQueueWrite(t *testing.T) {
	t.Parallel()
	markdown, blocks := rewrittenWindowLockDocument()
	controls := []struct {
		name      string
		clause    string
		forceHeap bool
	}{
		{"without row order", windowLockOrder, true},
		{"without the pre-lock gate", windowLockGate, false},
	}
	for _, control := range controls {
		for _, write := range queueRowsWrites {
			t.Run(control.name+"/"+write.name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database, rows := storetest.Open(t), windowLockRows()
				seedWindowLockDocument(t, database)
				sent := sentWindowWrite(t, ctx, database, markdown, blocks)
				broken := withoutWindowLockClause(t, sent.sql, control.clause)
				queued := sentWithoutRows(t, database, write, rows)
				seedWindowLockRows(t, database, rows)
				windowErr, queueErr := raceWindowWriteFirst(t, ctx, database,
					func(ctx context.Context, tx pgx.Tx) error {
						if control.forceHeap {
							for _, setting := range []string{
								"set local enable_indexscan = off",
								"set local enable_indexonlyscan = off",
								"set local enable_bitmapscan = off",
							} {
								if _, err := tx.Exec(ctx, setting); err != nil {
									return err
								}
							}
						}
						_, err := tx.Exec(ctx, broken, sent.args...)
						return err
					},
					func(ctx context.Context, queue *store.Store) error {
						_, err := queue.Pool.Exec(ctx, queued.sql, queued.args...)
						return err
					},
				)
				if !store.ReadSQLState(windowErr).Is(pgerrcode.DeadlockDetected) && !store.ReadSQLState(queueErr).Is(pgerrcode.DeadlockDetected) {
					t.Fatalf("the two did not deadlock: the window write %v, the queue's write %v", windowErr, queueErr)
				}
			})
		}
	}
}

// TestAQueueWriteThatLocksItsRowsInNoOrderDeadlocksWithAWindowWrite is the other control of
// TestWindowWriteAndQueueWriteOfTheSameWindowsBothFinish. Merge joins are off, because one would sort
// the rows by their key and lock them in order after all.
func TestAQueueWriteThatLocksItsRowsInNoOrderDeadlocksWithAWindowWrite(t *testing.T) {
	t.Parallel()
	markdown, blocks := rewrittenWindowLockDocument()
	for _, write := range queueRowsWrites {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, rows := storetest.Open(t), windowLockRows()
			seedWindowLockDocument(t, database)
			sent := sentWithoutRows(t, database, write, rows)
			unordered := withoutWindowLockClause(t, sent.sql, windowLockOrder)
			seedWindowLockRows(t, database, rows)
			windowErr, queueErr := raceQueueWriteFirstWithWindows(t, ctx, database,
				func(ctx context.Context, tx pgx.Tx) error {
					return refs.WriteDocumentWindows(ctx, tx, windowLockDocument, markdown, blocks)
				},
				func(ctx context.Context, queue *store.Store) error {
					if _, err := queue.Pool.Exec(ctx, `set enable_mergejoin = off`); err != nil {
						return err
					}
					_, err := queue.Pool.Exec(ctx, unordered, sent.args...)
					return err
				},
			)
			if !store.ReadSQLState(windowErr).Is(pgerrcode.DeadlockDetected) && !store.ReadSQLState(queueErr).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the two did not deadlock: the window write %v, the queue's write %v", windowErr, queueErr)
			}
		})
	}
}
