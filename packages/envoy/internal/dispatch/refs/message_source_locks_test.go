package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAMessageLocksWhatItsReferencesNameBeforeItWrites: the address of each target is too long for the graph, so no
// graph write takes the lock in place of the message's own.
func TestAMessageLocksWhatItsReferencesNameBeforeItWrites(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"added", "dropped"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			block := strings.Repeat("b", graphstore.MaxAddressBytes+1)
			var message, comment string
			var target Target
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				createReferenceProject(t, tx, "LOCKREF")
				createReferenceIssue(t, tx, "LOCKREF-1", "LOCKREF")
				comment = createReferenceComment(t, tx, "LOCKREF-1")
				target = Target{Kind: ItemComment.BlockKind(), ID: "comment/" + comment + "#" + block}
				if err := tx.QueryRow(ctx, `insert into messages (issue_key, author, body)
					values ('LOCKREF-1', '{"kind":"user","id":"alice"}', 'x') returning id::text`).Scan(&message); err != nil || mode == "added" {
					return err
				}
				_, err := tx.Exec(ctx, `insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
					values ($1::uuid, $2, $3, $4, $5, $6)`, message, block, "message/"+message+"#"+block, target.Kind, target.ID, graphstore.LinkShaped.String())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			tables, err := ItemMessage.tables()
			if err != nil {
				t.Fatal(err)
			}
			tie := blockPair{blockID: block, kind: graphstore.LinkShaped, target: target}
			plan := ItemIndexing{kind: ItemMessage, tables: tables, itemID: message, revision: 1, nextBlock: 1}
			if mode == "added" {
				plan.pairs = []blockPair{tie}
			} else {
				plan.index, plan.moved, plan.dropped = ItemIndex{held: []itemBlockLink{{blockID: block, kind: tie.kind, target: target}}}, []Target{target}, []blockPair{tie}
			}
			holder, release := beginCausedHolder(t, database)
			if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, comment); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			pid := storetest.ConnOf(tx).PgConn().PID()
			work, cancel := context.WithCancel(ctx)
			done, joined := make(chan error, 1), make(chan struct{})
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "the message's write to stop before its transaction ends", joined)
				_ = tx.Rollback(context.Background())
			})
			go func() {
				defer close(joined)
				done <- store.RunWrite(work, tx, func(b *store.WriteBatch) error { plan.Queue(b); return nil })
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
				t.Fatalf("the write ended without waiting for the comment that its reference names: %v", answer)
			}
			if waiting := causedStatement(t, database, pid); !strings.Contains(waiting, "dispatch_lock_graph_inputs(") {
				t.Errorf("the write waits at %q, want the source-lock function", waiting)
			}
			release()
			if err := testwait.Receive(t, "the message's write once the comment is free", done); err != nil {
				t.Fatal(err)
			}
		})
	}
}
