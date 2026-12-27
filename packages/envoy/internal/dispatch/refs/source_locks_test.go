package refs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReferenceClearsLockDroppedTargetsWithoutGraphTuples(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"whole references", "document blocks", "opened ask ties", "item blocks", "item repair", "reindex"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			seed, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer seed.Rollback(context.Background())
			createReferenceProject(t, seed, "LOCKREF")
			createReferenceIssue(t, seed, "LOCKREF-1", "LOCKREF")
			artifact, refKey := createReferenceArtifact(t, seed, "LOCKREF-1", "LOCKREF", "spec")
			source := createReferenceComment(t, seed, "LOCKREF-1")
			target := createReferenceComment(t, seed, "LOCKREF-1")
			block := strings.Repeat("b", graphstore.MaxAddressBytes+1)
			address := "comment/" + target + "#" + block
			if graphstore.AddressFits(refKey+"#"+block) || graphstore.AddressFits(address) {
				t.Fatal("fixture addresses fit graph tuple endpoints")
			}
			const edgeKind = "shaped"
			var remaining string
			switch mode {
			case "whole references":
				if _, err := seed.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'comment_block', $2)`, artifact, address); err != nil {
					t.Fatal(err)
				}
				remaining = `select count(*) from refs where from_kind = 'artifact' and from_id = $1::text`
			case "document blocks", "opened ask ties":
				storeReferenceVersion(t, seed, artifact, 2)
				if _, err := seed.Exec(ctx, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values ($1::uuid, $2, $3, 'comment_block', $4, $5, 1)`, artifact, block, refKey+"#"+block, address, edgeKind); err != nil {
					t.Fatal(err)
				}
				if mode == "document blocks" {
					if _, err := seed.Exec(ctx, `insert into document_block_versions (artifact_id, version) values ($1::uuid, 1)
						on conflict (artifact_id) do update set version = excluded.version`, artifact); err != nil {
						t.Fatal(err)
					}
				}
				remaining = `select count(*) from block_refs where artifact_id = $1::uuid`
			case "item blocks", "item repair", "reindex":
				if _, err := seed.Exec(ctx, `insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values ($1::uuid, $2, $3, 'comment_block', $4, $5)`, source, block, "comment/"+source+"#"+block, address, edgeKind); err != nil {
					t.Fatal(err)
				}
				remaining = `select count(*) from comment_block_refs where comment_id = $1::uuid`
			}
			if mode == "item repair" || mode == "reindex" {
				if _, err := seed.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', $1, 'comment_block', $2)`, source, address); err != nil {
					t.Fatal(err)
				}
				if _, err := seed.Exec(ctx, `insert into comment_block_state (comment_id) values ($1::uuid) on conflict (comment_id) do nothing`, source); err != nil {
					t.Fatal(err)
				}
			}
			if err := seed.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var queue func(*store.WriteBatch) error
			subject := artifact
			switch mode {
			case "whole references":
				replacement := PlanReplaceFrom([]Target{{Kind: "comment_block", ID: address}}, "artifact", artifact, nil, nil)
				queue = func(batch *store.WriteBatch) error { replacement.Queue(batch); return nil }
			case "document blocks", "opened ask ties":
				index, err := ReadBlockIndex(ctx, database.Pool, artifact)
				if err != nil {
					t.Fatal(err)
				}
				plan := BlockIndexing{artifactID: artifact, refKey: refKey, version: 2, versionAt: time.Now().UTC(), won: true, rule: BlockIndexMarkingRule}
				if mode == "opened ask ties" {
					plan.scope = &pairScope{kinds: []string{edgeKind}, blocks: []string{block}}
				}
				tuples, _, err := plan.planBlockRefs(ctx, database.Pool, index, prefixAuthor)
				if err != nil {
					t.Fatal(err)
				}
				if len(tuples) != 0 {
					t.Fatalf("overlong dropped citation emitted %d graph tuples", len(tuples))
				}
				if mode == "opened ask ties" {
					ties := OpenedAskTies{blocks: plan}
					queue = ties.Queue
				} else {
					queue = func(batch *store.WriteBatch) error { plan.Queue(batch); return nil }
				}
			case "item blocks", "item repair", "reindex":
				tables, err := ItemComment.tables()
				if err != nil {
					t.Fatal(err)
				}
				plan := ItemIndexing{
					kind: ItemComment, tables: tables, itemID: source, revision: 1, nextBlock: 1,
					index: ItemIndex{held: []itemBlockLink{{blockID: block, kind: edgeKind, target: Target{Kind: "comment_block", ID: address}}}},
					moved: []Target{{Kind: "comment_block", ID: address}},
				}
				switch mode {
				case "item blocks":
					queue = func(batch *store.WriteBatch) error { plan.Queue(batch); return nil }
				case "item repair", "reindex":
					plan.index.held, plan.moved = nil, nil
					replacement := PlanReplaceFrom([]Target{{Kind: "comment_block", ID: address}}, string(ItemComment), source, nil, nil)
					if mode == "item repair" {
						repair := ItemRepair{kind: ItemComment, itemID: source, owed: true, mentions: true, indexing: plan, refs: replacement}
						queue = func(batch *store.WriteBatch) error { repair.Queue(batch); return nil }
					} else {
						reindex := reindexPlan{kind: string(ItemComment), id: source, found: true, indexed: true, indexing: plan, replacement: replacement}
						queue = func(batch *store.WriteBatch) error { reindex.queue(batch); return nil }
					}
				}
				subject = source
			}
			holder, release := beginCausedHolder(t, database)
			if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, target); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			pid := tx.Conn().PgConn().PID()
			workCtx, cancel := context.WithCancel(ctx)
			done := make(chan error, 1)
			joined := make(chan struct{})
			go func() {
				defer close(joined)
				err := store.RunWrite(workCtx, tx, queue)
				if err == nil {
					err = tx.Commit(workCtx)
				}
				done <- err
			}()
			t.Cleanup(func() {
				cancel()
				testwait.ReceiveInCleanup(t, "reference clear to stop before transaction cleanup", joined)
			})
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
				t.Fatalf("%s cleared its dropped citation without locking the overlong target's source: %v", mode, answer)
			}
			if mode == "document blocks" || mode == "item repair" || mode == "reindex" {
				check := `select 1 from comment_block_state where comment_id = $1::uuid for update nowait`
				table := "comment_block_state"
				if mode == "document blocks" {
					check = `select 1 from document_block_versions where artifact_id = $1::uuid for update nowait`
					table = "document_block_versions"
				}
				var probe int
				if err := holder.QueryRow(ctx, check, subject).Scan(&probe); err != nil {
					t.Fatalf("%s locked %s before its complete citation lock population: %v", mode, table, err)
				}
			}
			var before int
			if err := holder.QueryRow(ctx, remaining, subject).Scan(&before); err != nil || before != 1 {
				t.Fatalf("citation changed before its target lock: rows=%d error=%v", before, err)
			}
			release()
			if err := testwait.Receive(t, "reference clear after its target lock is released", done); err != nil {
				t.Fatal(err)
			}
			var after int
			if err := database.Pool.QueryRow(ctx, remaining, subject).Scan(&after); err != nil || after != 0 {
				t.Fatalf("citation clear left %d rows: %v", after, err)
			}
		})
	}
}
