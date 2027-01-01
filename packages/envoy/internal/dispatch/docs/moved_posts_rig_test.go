//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const movedIssue = "MOVED-1"

const twoSections = "# One\n\nThe first section.\n\n# Two\n\nThe second section."

func openMovedPostsBase(t *testing.T) *store.Store {
	t.Helper()
	base := storetest.MovedPostsBaseMigration
	database := storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (docs' openMovedPostsBase)", base), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		return storetest.MigrateThrough(ctx, database, base)
	})
	movedExec(t, database.Pool, `
		insert into projects (key, name, default_assignee) values ('MOVED', 'Moved posts', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001')`)
	return database
}

func migrateMovedPosts(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("apply this release's migrations over the base's rows: %v", err)
	}
	storetest.CopyMovedPosts(t, database)
}

type movedExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func movedExec(t *testing.T, q movedExecer, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func movedID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func writeBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	movedExec(t, database.Pool, `
		insert into messages (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
		id, movedIssue, body)
}

func writeIndexedBaseMessage(t *testing.T, database *store.Store, id, body string) {
	t.Helper()
	writeBaseMessage(t, database, id, body)
	indexBaseMessage(t, database, id, true)
	embedBaseWindows(t, database, id)
}

func embedBaseWindows(t *testing.T, database *store.Store, id string) {
	t.Helper()
	movedExec(t, database.Pool, `
		update embeddings set embedding = array_fill(0.5::real, array[1536])::vector, model = 'base-model',
		       embedded_hash = content_hash, embedded_at = clock_timestamp()
		where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, id)
	movedExec(t, database.Pool, `delete from embedding_queue where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, id)
}

func inMovedTransaction(t *testing.T, database *store.Store, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write of a moved post: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(ctx, tx); err != nil {
		t.Fatalf("write a moved post: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a write of a moved post: %v", err)
	}
}

func indexBaseMessage(t *testing.T, database *store.Store, id string, windows bool) {
	t.Helper()
	inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error {
		if err := storetest.IndexBaseMessage(ctx, tx, id, time.Now(), testOrigins); err != nil || !windows {
			return err
		}
		return storetest.WindowBaseMessage(ctx, tx, id)
	})
}

type postWindow struct {
	Suffix, Text string
	Embedded     bool
}

func postWindowsOf(t *testing.T, q store.Queryer, kind, id string) []postWindow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select split_part(id, '#', 2), text_snapshot, embedding is not null and embedded_hash is not distinct from content_hash
		from embeddings where kind = $1 || '_block' and split_part(id, '#', 1) = $1 || '/' || $2
		order by id`, kind, id)
	if err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	windows, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (postWindow, error) {
		var window postWindow
		err := row.Scan(&window.Suffix, &window.Text, &window.Embedded)
		return window, err
	})
	if err != nil {
		t.Fatalf("read the %s windows of %s: %v", kind, id, err)
	}
	return windows
}

type countedEmbedder struct {
	mu    sync.Mutex
	texts map[string]int
}

func (e *countedEmbedder) Identity() string     { return "counted" }
func (e *countedEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func (e *countedEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	vectors := make([][]float32, len(texts))
	for index, text := range texts {
		e.texts[text]++
		vectors[index] = make([]float32, embed.Dimension)
		vectors[index][0] = 1
	}
	return vectors, nil
}

func queueCommittedTexts(t *testing.T, database *store.Store) {
	t.Helper()
	leases := storetest.RawLeases(t, database.Pool)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the search upkeep to stop", done)
	}()
	testwait.Eventually(t, "the search upkeep to queue the committed texts", func() bool {
		var applied bool
		if err := database.Pool.QueryRow(ctx, `
			select activated_at is not null and not exists (select from search_upkeep_marks where source = any($1))
			from search_upkeep_state where id`, upkeep.OwnSources).Scan(&applied); err != nil {
			t.Fatalf("read whether the search upkeep applied its marks: %v", err)
		}
		return applied
	})
}

func embedPendingBatch(t *testing.T, database *store.Store, embedder *countedEmbedder) int {
	t.Helper()
	queueCommittedTexts(t, database)
	deps := embedqueue.Deps{Store: database, Embedder: embedder, Holder: uuid.New()}
	hold, err := duty.TryHold(t.Context(), storetest.RawLeases(t, database.Pool), embedqueue.HoldName, deps.Holder,
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second})
	if err != nil || hold == nil {
		t.Fatalf("take the embedding queue's hold: %v", err)
	}
	defer func() {
		if err := hold.Release(context.Background()); err != nil {
			t.Errorf("release the embedding queue's hold: %v", err)
		}
	}()
	succeeded, failed, _, _, err := embedqueue.ProcessBatch(context.Background(), deps)
	if err != nil || failed != 0 {
		t.Fatalf("embed the pending windows: %d failed (%v)", failed, err)
	}
	return succeeded
}
