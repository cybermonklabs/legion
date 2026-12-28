package graphcensus

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestABlockReferenceBatchThatDeadlocksIsTriedAgain counts the tries by a sequence, which a rollback leaves as it is.
func TestABlockReferenceBatchThatDeadlocksIsTriedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	document := seedPreStoreDocument(t, database, "only")
	block := document.refKey + "#only"
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill the block before its references exist: %v", err)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	deadlock := func(tries int) {
		t.Helper()
		exec(fmt.Sprintf(`
			drop sequence if exists batch_tries;
			create sequence batch_tries;
			create or replace function deadlock_batch() returns trigger language plpgsql as $$
			begin
				if nextval('batch_tries') <= %d then
					raise exception 'deadlock detected' using errcode = 'deadlock_detected';
				end if;
				return null;
			end $$;
			create or replace trigger deadlock_batch before update on block_refs
				for each statement execute function deadlock_batch();
		`, tries))
	}
	tried := func() (tries int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select last_value from batch_tries`).Scan(&tries); err != nil {
			t.Fatal(err)
		}
		return tries
	}
	refer := func(issue string) {
		t.Helper()
		exec(`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1::uuid, 'only', $2, 'issue', $3, 'mentions', 1)`, document.artifactID, block, issue)
	}

	refer("CORE-1")
	deadlock(blockRefBatchTries - 1)
	done, err := backfillBlockRefs(ctx, database)
	if tries := tried(); err != nil || done.Rows != 1 || done.Tuples != 1 || !done.Complete || tries != blockRefBatchTries {
		t.Errorf("after %d tries of a batch whose last one meets no deadlock the backfill reports %#v (%v), want its one row written once by try %d",
			tries, done, err, blockRefBatchTries)
	}

	refer("CORE-2")
	deadlock(blockRefBatchTries + 1)
	done, err = backfillBlockRefs(ctx, database)
	if tries := tried(); !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) || done.Rows != 0 || tries != blockRefBatchTries {
		t.Fatalf("after %d tries of a batch that deadlocks in each the backfill reports %#v (%v), want it stopped by the deadlock at try %d", tries, done, err, blockRefBatchTries)
	}
	if place := fmt.Sprintf(`reference "mentions" of block %s to issue CORE-2`, block); !strings.Contains(err.Error(), place) {
		t.Errorf("the backfill stops with %q, want the place of its batch, %s", err, place)
	}

	exec(`drop trigger deadlock_batch on block_refs`)
	if done, err := backfillBlockRefs(ctx, database); err != nil || done.Rows != 1 || !done.Complete {
		t.Errorf("another run reports %#v (%v), want the one row that the stopped run left", done, err)
	}
}
