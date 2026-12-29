package docs

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWindowsAndTheWorkersWriteNeverDeadlock(t *testing.T) {
	t.Parallel()
	const rounds, sections = 100, 30
	ctx := testwait.Context(t)
	database, service := blockIndexService(t)
	var markdown strings.Builder
	for section := range sections {
		fmt.Fprintf(&markdown, "## Section %d\n\nThe text of section %d.\n\n", section, section)
	}
	document := createOwedDocument(t, database, service, "CORE-1", "", "windows", markdown.String(), "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.Windows != 1 {
		t.Fatalf("first tick = %#v, want the document indexed and windowed", tick)
	}
	// The write of the windows is slow from row to row, so that the worker comes to write its vectors in the middle of it.
	for _, statement := range []string{
		`create function hold_the_row() returns trigger language plpgsql as $$ begin perform pg_sleep(0.003); return new; end $$`,
		`create trigger hold_the_row before update on embeddings for each row
			when (new.content_hash is distinct from old.content_hash) execute function hold_the_row()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("slow the write of each row: %v", err)
		}
	}
	queue := embedqueue.Deps{Store: database, Embedder: embed.NewDev()}

	for round := range rounds {
		title := fmt.Sprintf("The title of round %d", round)
		if _, err := database.Pool.Exec(ctx, `update artifacts set name = $2 where id = $1::uuid`, document, title); err != nil {
			t.Fatalf("round %d: change the text of every window: %v", round, err)
		}
		start := make(chan struct{})
		windowed, embedded := make(chan error, 1), make(chan error, 1)
		go func() {
			<-start
			_, err := service.windowDocument(ctx, document)
			windowed <- err
		}()
		go func() {
			<-start
			_, _, _, _, err := embedqueue.ProcessBatch(ctx, queue)
			embedded <- err
		}()
		close(start)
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
