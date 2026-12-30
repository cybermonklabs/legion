//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	removalLockDocument = "c3000000-0000-4000-8000-000000000001"
	removalLockOrder    = "order by e.kind, e.id"
)

type removalLockRow struct {
	kind, id, text string
}

type embedCommitOutcome struct {
	succeeded int
	err       error
}

type gatedEmbedCommit struct {
	pid     uint32
	done    <-chan embedCommitOutcome
	release func()
}

func seedRemovalLockFixture(t *testing.T, database *store.Store, rows []removalLockRow) {
	t.Helper()
	apitest.SeedExec(t, database, "project", `insert into projects (key, name, default_assignee) values ('RLOCK', 'Removal lock', 'alice')`)
	apitest.SeedExec(t, database, "artifact", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'RLOCK', 'removed', 'Removed', 'doc', '{"kind":"user","id":"alice"}')`, removalLockDocument)
	for _, row := range rows {
		if row.kind == "document" {
			apitest.SeedExec(t, database, "whole-text embedding", `select embeddings_enqueue($1, $2, $3)`, row.kind, row.id, row.text)
			continue
		}
		_, block, _ := strings.Cut(row.id, "#")
		apitest.SeedExec(t, database, "embedding window "+block, `select embeddings_enqueue_window($1, $2, $3, $4)`,
			row.kind, row.id, row.text, []string{block})
	}
}

func rewriteRemovalLockHeapOrder(t *testing.T, ctx context.Context, database *store.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		tag, err := database.Pool.Exec(ctx, `
			update embeddings set next_attempt_at = next_attempt_at + interval '1 microsecond'
			where kind = 'document_block' and id = $1
		`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("rewrite heap position of %s: %d rows, %v", id, tag.RowsAffected(), err)
		}
	}
	for i := 1; i < len(ids); i++ {
		var inOrder bool
		if err := database.Pool.QueryRow(ctx, `
			select (select ctid from embeddings where kind = 'document_block' and id = $1)
			     < (select ctid from embeddings where kind = 'document_block' and id = $2)
		`, ids[i-1], ids[i]).Scan(&inOrder); err != nil {
			t.Fatalf("read heap positions of %s and %s: %v", ids[i-1], ids[i], err)
		}
		if !inOrder {
			t.Fatalf("heap position of %s is not before %s", ids[i-1], ids[i])
		}
	}
}

func beginRemovalLockTx(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func holdRemovalLockEmbedding(t *testing.T, ctx context.Context, database *store.Store, kind, id string) pgx.Tx {
	t.Helper()
	holder := beginRemovalLockTx(t, ctx, database)
	tag, err := holder.Exec(ctx, `select from embeddings where kind = $1 and id = $2 for no key update`, kind, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s %s: %d rows, %v", kind, id, tag.RowsAffected(), err)
	}
	return holder
}

func startRemovalLockBackground(t *testing.T, ctx context.Context, what string, work func(ctx context.Context) error) <-chan error {
	t.Helper()
	runCtx, cancel := context.WithCancel(ctx)
	answered, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		answered <- work(runCtx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, what+" to return", joined)
	})
	return answered
}

func startGatedEmbedCommit(t *testing.T, ctx context.Context, database *store.Store) gatedEmbedCommit {
	t.Helper()
	queue := storetest.SingleConnection(t, database)
	var pid uint32
	if err := queue.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the embedder's backend: %v", err)
	}
	embedder := &apitest.FakeEmbedder{
		DocumentsHeld:    make(chan struct{}, 1),
		ReleaseDocuments: make(chan struct{}),
	}
	embedder.HoldDocuments.Store(true)
	release := sync.OnceFunc(func() { close(embedder.ReleaseDocuments) })
	testcleanup.Add(t, release)
	runCtx, cancel := context.WithCancel(ctx)
	done, joined := make(chan embedCommitOutcome, 1), make(chan struct{})
	go func() {
		defer close(joined)
		succeeded, _, _, _, err := embedqueue.ProcessBatch(runCtx, embedqueue.Deps{
			Store:    queue,
			Embedder: embedder,
			Clock:    clocktest.Held(),
		})
		done <- embedCommitOutcome{succeeded: succeeded, err: err}
	}()
	testcleanup.Add(t, func() {
		cancel()
		release()
		testwait.ReceiveInCleanup(t, "embedqueue.ProcessBatch to return", joined)
	})
	select {
	case outcome := <-done:
		t.Fatalf("embedqueue.ProcessBatch ended before Embed was held: succeeded=%d err=%v", outcome.succeeded, outcome.err)
	case <-embedder.DocumentsHeld:
	case <-ctx.Done():
		t.Fatalf("wait for embedqueue.ProcessBatch to reach Embed: %v", ctx.Err())
	}
	return gatedEmbedCommit{pid: pid, done: done, release: release}
}

func runRemovalClears(ctx context.Context, tx pgx.Tx, clears []api.ArtifactClearForTest, forceHeap bool) error {
	if forceHeap {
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
	for _, clear := range clears {
		if _, err := tx.Exec(ctx, clear.Statement, clear.Args...); err != nil {
			return fmt.Errorf("clear the %s of the removed document: %w", clear.What, err)
		}
	}
	return nil
}

func withoutRemovalWindowOrder(t *testing.T, clears []api.ArtifactClearForTest) []api.ArtifactClearForTest {
	t.Helper()
	cloned := slices.Clone(clears)
	index := slices.IndexFunc(cloned, func(clear api.ArtifactClearForTest) bool { return clear.What == "embedding windows" })
	if index < 0 {
		t.Fatal("artifactRemovalClears has no embedding windows entry")
	}
	if strings.Count(cloned[index].Statement, removalLockOrder) != 1 {
		t.Fatalf("the embedding windows clear does not hold %q once: %s", removalLockOrder, cloned[index].Statement)
	}
	cloned[index].Statement = strings.Replace(cloned[index].Statement, removalLockOrder, "", 1)
	return cloned
}

func withWindowsBeforeWholeText(t *testing.T, clears []api.ArtifactClearForTest) []api.ArtifactClearForTest {
	t.Helper()
	cloned := slices.Clone(clears)
	whole := slices.IndexFunc(cloned, func(clear api.ArtifactClearForTest) bool { return clear.What == "whole-text embedding" })
	windows := slices.IndexFunc(cloned, func(clear api.ArtifactClearForTest) bool { return clear.What == "embedding windows" })
	if whole < 0 || windows < 0 || whole >= windows {
		t.Fatalf("expected whole-text embedding (%d) before embedding windows (%d)", whole, windows)
	}
	cloned[whole], cloned[windows] = cloned[windows], cloned[whole]
	return cloned
}

func raceRemovalFirst(
	t *testing.T,
	ctx context.Context,
	database *store.Store,
	embed gatedEmbedCommit,
	held removalLockRow,
	clears []api.ArtifactClearForTest,
	forceHeap bool,
) (removeErr error, outcome embedCommitOutcome) {
	t.Helper()
	holder := holdRemovalLockEmbedding(t, ctx, database, held.kind, held.id)
	remover := beginRemovalLockTx(t, ctx, database)
	removerPID := remover.Conn().PgConn().PID()
	removed := startRemovalLockBackground(t, ctx, "the removal clears", func(ctx context.Context) error {
		if err := runRemovalClears(ctx, remover, clears, forceHeap); err != nil {
			_ = remover.Rollback(context.Background())
			return err
		}
		return remover.Commit(ctx)
	})
	if err, early := storetest.WaitForQueuedBehind(t, holder, removerPID, removed); early {
		t.Fatalf("the removal clears did not wait for the held embedding: %v", err)
	}
	embed.release()
	if earlyOutcome, early := storetest.WaitForQueuedBehindBackend(t, database, removerPID, embed.pid, embed.done); early {
		t.Fatalf("the embedder's commit did not wait for the removal clears: succeeded=%d err=%v", earlyOutcome.succeeded, earlyOutcome.err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held embedding: %v", err)
	}
	return testwait.Receive(t, "the removal clears after the held embedding is free", removed),
		testwait.Receive(t, "the embedder's commit after the removal clears", embed.done)
}

func raceEmbedFirstWithRemoval(
	t *testing.T,
	ctx context.Context,
	database *store.Store,
	embed gatedEmbedCommit,
	held removalLockRow,
	clears []api.ArtifactClearForTest,
) (removeErr error, outcome embedCommitOutcome) {
	t.Helper()
	holder := holdRemovalLockEmbedding(t, ctx, database, held.kind, held.id)
	embed.release()
	if earlyOutcome, early := storetest.WaitForQueuedBehind(t, holder, embed.pid, embed.done); early {
		t.Fatalf("the embedder's commit did not wait for the held embedding: succeeded=%d err=%v", earlyOutcome.succeeded, earlyOutcome.err)
	}
	remover := beginRemovalLockTx(t, ctx, database)
	removerPID := remover.Conn().PgConn().PID()
	removed := startRemovalLockBackground(t, ctx, "the removal clears", func(ctx context.Context) error {
		if err := runRemovalClears(ctx, remover, clears, false); err != nil {
			_ = remover.Rollback(context.Background())
			return err
		}
		return remover.Commit(ctx)
	})
	if err, early := storetest.WaitForQueuedBehindBackend(t, database, embed.pid, removerPID, removed); early {
		t.Fatalf("the removal clears did not wait for the embedder's commit: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held embedding: %v", err)
	}
	return testwait.Receive(t, "the removal clears after the embedder's commit", removed),
		testwait.Receive(t, "the embedder's commit after the held embedding is free", embed.done)
}

func TestArtifactRemovalAndEmbedCommitOfTheSameRowsBothFinish(t *testing.T) {
	t.Parallel()
	scenarios := []struct {
		name              string
		rows              []removalLockRow
		heapWindowIDs     []string
		heldRemovalFirst  removalLockRow
		heldEmbedderFirst removalLockRow
	}{
		{
			name: "windows in reverse heap order",
			rows: []removalLockRow{
				{kind: "document_block", id: removalLockDocument + "#b2", text: "The second window"},
				{kind: "document_block", id: removalLockDocument + "#b3", text: "The third window"},
				{kind: "document_block", id: removalLockDocument + "#b1", text: "The first window"},
			},
			heapWindowIDs:     []string{removalLockDocument + "#b2", removalLockDocument + "#b3", removalLockDocument + "#b1"},
			heldRemovalFirst:  removalLockRow{kind: "document_block", id: removalLockDocument + "#b3"},
			heldEmbedderFirst: removalLockRow{kind: "document_block", id: removalLockDocument + "#b2"},
		},
		{
			name: "whole-text and windows",
			rows: []removalLockRow{
				{kind: "document", id: removalLockDocument, text: "The whole document"},
				{kind: "document_block", id: removalLockDocument + "#b1", text: "The first window"},
				{kind: "document_block", id: removalLockDocument + "#b2", text: "The second window"},
			},
			heldRemovalFirst:  removalLockRow{kind: "document_block", id: removalLockDocument + "#b2"},
			heldEmbedderFirst: removalLockRow{kind: "document_block", id: removalLockDocument + "#b1"},
		},
	}
	clears := api.ArtifactRemovalClearsForTest(model.Artifact{ID: removalLockDocument})
	for _, scenario := range scenarios {
		for _, embedFirst := range []bool{false, true} {
			orderName := "the removal first"
			if embedFirst {
				orderName = "the embedder first"
			}
			t.Run(scenario.name+"/"+orderName, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := storetest.Open(t)
				seedRemovalLockFixture(t, database, scenario.rows)
				embed := startGatedEmbedCommit(t, ctx, database)
				if len(scenario.heapWindowIDs) > 0 {
					rewriteRemovalLockHeapOrder(t, ctx, database, scenario.heapWindowIDs...)
				}
				var removeErr error
				var outcome embedCommitOutcome
				if embedFirst {
					removeErr, outcome = raceEmbedFirstWithRemoval(t, ctx, database, embed, scenario.heldEmbedderFirst, clears)
				} else {
					removeErr, outcome = raceRemovalFirst(t, ctx, database, embed, scenario.heldRemovalFirst, clears, false)
				}
				if removeErr != nil || outcome.err != nil {
					t.Fatalf("the two cannot both finish: the removal %v, the embedder %v", removeErr, outcome.err)
				}
				if embedFirst && outcome.succeeded != len(scenario.rows) {
					t.Errorf("the embedder committed %d rows before the removal, want %d", outcome.succeeded, len(scenario.rows))
				}
				var remaining int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from embeddings
					where (kind = 'document' and id = $1)
					   or (kind = 'document_block' and split_part(id, '#', 1) = $1)
				`, removalLockDocument).Scan(&remaining); err != nil {
					t.Fatalf("count remaining embeddings: %v", err)
				}
				if remaining != 0 {
					t.Errorf("%d embeddings rows remain for %s after removal, want 0", remaining, removalLockDocument)
				}
			})
		}
	}
}

func TestAnUnorderedArtifactRemovalDeadlocksWithAnEmbedCommit(t *testing.T) {
	t.Parallel()
	baseClears := api.ArtifactRemovalClearsForTest(model.Artifact{ID: removalLockDocument})
	controls := []struct {
		name          string
		rows          []removalLockRow
		heapWindowIDs []string
		held          removalLockRow
		mutate        func(t *testing.T, clears []api.ArtifactClearForTest) []api.ArtifactClearForTest
		forceHeap     bool
	}{
		{
			name: "without window row order",
			rows: []removalLockRow{
				{kind: "document_block", id: removalLockDocument + "#b2", text: "The second window"},
				{kind: "document_block", id: removalLockDocument + "#b3", text: "The third window"},
				{kind: "document_block", id: removalLockDocument + "#b1", text: "The first window"},
			},
			heapWindowIDs: []string{removalLockDocument + "#b2", removalLockDocument + "#b3", removalLockDocument + "#b1"},
			held:          removalLockRow{kind: "document_block", id: removalLockDocument + "#b3"},
			mutate:        withoutRemovalWindowOrder,
			forceHeap:     true,
		},
		{
			name: "with windows before whole-text",
			rows: []removalLockRow{
				{kind: "document", id: removalLockDocument, text: "The whole document"},
				{kind: "document_block", id: removalLockDocument + "#b1", text: "The first window"},
				{kind: "document_block", id: removalLockDocument + "#b2", text: "The second window"},
			},
			held:      removalLockRow{kind: "document_block", id: removalLockDocument + "#b2"},
			mutate:    withWindowsBeforeWholeText,
			forceHeap: false,
		},
	}
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seedRemovalLockFixture(t, database, control.rows)
			embed := startGatedEmbedCommit(t, ctx, database)
			if len(control.heapWindowIDs) > 0 {
				rewriteRemovalLockHeapOrder(t, ctx, database, control.heapWindowIDs...)
			}
			broken := control.mutate(t, baseClears)
			removeErr, outcome := raceRemovalFirst(t, ctx, database, embed, control.held, broken, control.forceHeap)
			if !store.ReadSQLState(removeErr).Is(pgerrcode.DeadlockDetected) && !store.ReadSQLState(outcome.err).Is(pgerrcode.DeadlockDetected) {
				t.Fatalf("the two did not deadlock: the removal %v, the embedder %v", removeErr, outcome.err)
			}
		})
	}
}
