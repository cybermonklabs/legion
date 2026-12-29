package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitingEmbedder tells that the worker has claimed its rows, and answers once the round lets it write their vectors.
type waitingEmbedder struct {
	embed.Embedder
	claimed chan<- struct{}
	write   <-chan struct{}
}

func (e waitingEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	select {
	case e.claimed <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-e.write:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return e.Embedder.Embed(ctx, texts, inputType)
}

// In each round the write of the windows stands at one of its rows, and holds those before it, when the worker comes to
// write its vectors. It goes on once the worker waits for a row too. The blocks stand in the reverse order of their ids,
// and the worker finds its rows by their keys, as in a large table, so writes in two orders meet in every round.
func TestWindowsAndTheWorkersWriteNeverDeadlock(t *testing.T) {
	t.Parallel()
	const rounds, sections = 100, 30
	ctx := testwait.Context(t)
	database, service := blockIndexService(t)
	var markdown strings.Builder
	for section := range sections {
		fmt.Fprintf(&markdown, "## Section %d\n\nThe text of section %d.\n\n", section, section)
	}
	tree, err := pmdoc.Parse(markdown.String())
	if err != nil {
		t.Fatalf("read the document's markdown: %v", err)
	}
	for index, block := range tree.Children {
		block.SetID(fmt.Sprintf("block-%03d", len(tree.Children)-index))
	}
	document := uuid.NewString()
	if _, err := database.Pool.Exec(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'CORE-1', 'CORE', 'windows', 'windows.md', 'doc', false, '{"kind":"user","id":"alice"}')
	`, document); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	storeFixture(t, database, document, tree)
	stored, _, err := service.TextWithBlocks(ctx, document)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, document, stored); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.Windows != 1 {
		t.Fatalf("first tick = %#v, want the document indexed and windowed", tick)
	}
	worker := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		for _, plan := range []string{"enable_seqscan", "enable_hashjoin", "enable_mergejoin"} {
			config.ConnConfig.RuntimeParams[plan] = "off"
		}
	})
	const gate = 7364
	for _, statement := range []string{
		`create sequence written_rows`,
		`create function stand_at_the_gate() returns trigger language plpgsql as $$ begin
			if nextval('written_rows') = 1000 then perform pg_advisory_xact_lock(7364); end if;
			return new;
		end $$`,
		`create trigger stand_at_the_gate before update on embeddings for each row
			when (new.content_hash is distinct from old.content_hash) execute function stand_at_the_gate()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put a gate into the write of the windows: %v", err)
		}
	}
	holder, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection to hold the gate: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := holder.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock_all()`); err != nil {
			t.Errorf("open the gate: %v", err)
		}
		holder.Release()
	})
	awaitWaiting := func(round, sessions int, what string) {
		t.Helper()
		testwait.Eventually(t, fmt.Sprintf("round %d of %d: %s", round, rounds, what), func() bool {
			var waiting int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'
			`).Scan(&waiting); err != nil {
				t.Fatalf("read the sessions that wait for a lock: %v", err)
			}
			return waiting == sessions
		})
	}

	for round := range rounds {
		title := fmt.Sprintf("The title of round %d", round)
		if _, err := database.Pool.Exec(ctx, `update artifacts set name = $2 where id = $1::uuid`, document, title); err != nil {
			t.Fatalf("round %d: change the text of every window: %v", round, err)
		}
		if _, err := holder.Exec(ctx, `select setval('written_rows', 999 - $1::bigint), pg_advisory_lock($2)`, round%(sections-1), gate); err != nil {
			t.Fatalf("round %d: close the gate: %v", round, err)
		}
		claimed, write := make(chan struct{}, 1), make(chan struct{})
		windowed, embedded := make(chan error, 1), make(chan error, 1)
		go func() {
			_, _, _, _, err := embedqueue.ProcessBatch(ctx, embedqueue.Deps{Store: worker, Embedder: waitingEmbedder{embed.NewDev(), claimed, write}})
			embedded <- err
		}()
		testwait.Receive(t, "the worker's claim of the document's rows", claimed)
		go func() {
			_, err := service.windowDocument(ctx, document)
			windowed <- err
		}()
		awaitWaiting(round, 1, "the write of the windows stands at the gate")
		close(write)
		awaitWaiting(round, 2, "the worker waits for a row that the write of the windows holds")
		if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, gate); err != nil {
			t.Fatalf("round %d: open the gate: %v", round, err)
		}
		windowErr := testwait.Receive(t, "the write of the document's windows", windowed)
		workerErr := testwait.Receive(t, "the worker's batch", embedded)
		for side, err := range map[string]error{"the write of the windows": windowErr, "the worker's batch": workerErr} {
			switch {
			case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
				t.Fatalf("round %d of %d: %s ended by a deadlock: %v", round, rounds, side, err)
			case err != nil:
				t.Fatalf("round %d of %d: %s: %v", round, rounds, side, err)
			}
		}
		windows := windowTextsOf(t, database, refs.DocumentWindowKind, document)
		if len(windows) != sections {
			t.Fatalf("round %d of %d left %d windows, want one for each of the %d sections", round, rounds, len(windows), sections)
		}
		for id, text := range windows {
			if !strings.HasPrefix(text, title+"\n\n") {
				t.Fatalf("round %d of %d: window %s holds %q, want the text under the title %q", round, rounds, id, text, title)
			}
		}
	}
}
