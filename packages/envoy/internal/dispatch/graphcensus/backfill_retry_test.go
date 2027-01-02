package graphcensus

import (
	"context"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestABlockReferenceBatchThatDeadlocksIsTriedAgain counts the tries by a sequence, which no rollback takes back.
func TestABlockReferenceBatchThatDeadlocksIsTriedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		deadlocks int
		ends      string
	}{
		"once":         {1, ""},
		"at every try": {blockRefBatchTries, "deadlocked 5 times"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			document := seedPreStoreDocument(t, database, "only")
			if _, err := Backfill(ctx, database, io.Discard); err != nil {
				t.Fatalf("backfill the block before its reference exists: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `insert into agent_sessions (id) values ('decider')`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				values ($1::uuid, 'only', $2, $3, 'decider', $4, 1)
			`, document.artifactID, document.refKey+"#only", graphstore.KindSession, graphstore.TupleDecidedBy); err != nil {
				t.Fatalf("store a reference to the session that names no node: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				create sequence batch_tries;
				create function end_in_a_deadlock() returns trigger language plpgsql as $$
				begin
					if nextval('batch_tries') <= tg_argv[0]::integer then
						raise exception 'the test ends this try' using errcode = 'deadlock_detected';
					end if;
					return new;
				end $$`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `create trigger end_in_a_deadlock before insert on graph_tuples for each row when (new.kind = `+
				store.QuoteLiteral(graphstore.TupleDecidedBy)+`) execute function end_in_a_deadlock(`+store.QuoteLiteral(strconv.Itoa(tc.deadlocks))+`)`); err != nil {
				t.Fatal(err)
			}
			batch, err := readBlockRefRows(ctx, database, []any{"", "", "", ""})
			if err != nil || len(batch) != 1 {
				t.Fatalf("read the one reference: %d, %v", len(batch), err)
			}
			written, err := retryBlockRefBatch(ctx, database, batch)
			if tc.ends == "" {
				if err != nil || written != 1 {
					t.Errorf("the batch wrote %d references, %v, want 1 at its second try", written, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.ends) {
				t.Errorf("the batch ends with %v, want that it %s", err, tc.ends)
			}
		})
	}
}
