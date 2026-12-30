package graphcensus

import (
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABlockReferenceBatchMeetsAPlacementAtTheSession: one reference is enough here, since the batch locks its references
// before it writes their tuples, and each tuple's insert locks the session.
func TestABlockReferenceBatchMeetsAPlacementAtTheSession(t *testing.T) {
	t.Parallel()
	for name, meet := range map[string]func(lockstep.Meeting, testing.TB, context.Context, *store.Store){
		"the batch first":     lockstep.Meeting.WriteFirst,
		"the placement first": lockstep.Meeting.ChangeFirst,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			document := seedPreStoreDocument(t, database, "only")
			if _, err := Backfill(ctx, database, io.Discard); err != nil {
				t.Fatalf("backfill the block before its reference exists: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values ('ELSE', 'Elsewhere', 'alice');
				insert into agent_sessions (id, project_key, placed_by_broker) values ('decider', 'CORE', true);
			`); err != nil {
				t.Fatalf("place the session: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
				values ($1::uuid, 'only', $2, $3, 'decider', $4, 1)
			`, document.artifactID, document.refKey+"#only", graphstore.KindSession, graphstore.TupleDecidedBy); err != nil {
				t.Fatalf("store a reference to the session that names no node: %v", err)
			}
			meet(lockstep.Meeting{
				Links:    "block_refs",
				Link:     `select 1 from block_refs where artifact_id = $1::uuid for update`,
				LinkArgs: []any{document.artifactID},
				Write: func(ctx context.Context) error {
					batch, err := readBlockRefRows(ctx, database, []any{"", "", "", ""})
					if err != nil {
						return err
					}
					written, err := writeBlockRefBatch(ctx, database, batch)
					if err == nil && written != 1 {
						err = fmt.Errorf("the batch wrote %d references, want 1", written)
					}
					return err
				},
				Change: func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update agent_sessions set project_key = 'ELSE' where id = 'decider'`)
					return err
				},
			}, t, ctx, database)
		})
	}
}
