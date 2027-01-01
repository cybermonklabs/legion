package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

func TestADrainAndAReindexTakeTheirRowsInOneOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := blockIndexService(t)
	document := indexedSpec(t, database, service)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs_grammar_owed (kind, id) values ('artifact', $1::uuid) on conflict do nothing
	`, document); err != nil {
		t.Fatalf("owe the document an index with the whole grammar: %v", err)
	}
	owed, err := refs.ListOwed(ctx, database.Pool, refs.RefsGrammarOwed, 1)
	if err != nil || len(owed) != 1 || owed[0].ID != document {
		t.Fatalf("the queue holds %#v (%v), want the document", owed, err)
	}

	reindex, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reindex: %v", err)
	}
	defer reindex.Rollback(ctx)
	if _, err := reindex.Exec(ctx, `update document_block_versions set version = version where artifact_id = $1::uuid`, document); err != nil {
		t.Fatalf("write the reindex's first row: %v", err)
	}
	type drain struct {
		settled bool
		err     error
	}
	drained := make(chan drain, 1)
	go func() {
		settled, err := service.drainOwedDocument(ctx, owed[0])
		drained <- drain{settled, err}
	}()
	testwait.Until(t, "the drain to wait for the reindex's row", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatalf("count the waiting backends: %v", err)
		}
		return waiting, waiting == 1
	})
	if _, err := reindex.Exec(ctx, `delete from refs_grammar_owed where kind = 'artifact' and id = $1::uuid`, document); err != nil {
		t.Fatalf("the reindex settles the owed row while the drain waits: %v", err)
	}
	if err := reindex.Commit(ctx); err != nil {
		t.Fatalf("commit the reindex: %v", err)
	}
	if result := testwait.Receive(t, "the drain after the reindex", drained); result.err != nil || result.settled {
		t.Fatalf("the drain answered %t (%v), want nothing to settle after the reindex", result.settled, result.err)
	}
	if version := blockIndexAt(t, database, document); version == nil {
		t.Fatal("the drain that settled nothing left the document owed a block index")
	}
}
