package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
				if _, err := seed.Exec(ctx, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values ($1::uuid, $2, $3, 'comment_block', $4, $5, 1)`, artifact, block, refKey+"#"+block, address, edgeKind); err != nil {
					t.Fatal(err)
				}
				if mode == "document blocks" {
					if _, err := seed.Exec(ctx, `insert into document_block_versions (artifact_id, version) values ($1::uuid, 1)`, artifact); err != nil {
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
					index:   ItemIndex{held: []itemBlockLink{{blockID: block, kind: graphstore.LinkShaped, target: Target{Kind: "comment_block", ID: address}}}},
					moved:   []Target{{Kind: "comment_block", ID: address}},
					dropped: []blockPair{{blockID: block, kind: graphstore.LinkShaped, target: Target{Kind: "comment_block", ID: address}}},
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
			pid := int(storetest.ConnOf(tx).PgConn().PID())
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

func TestDocumentReferenceWritesLockEveryTargetBeforeTheyWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	unlocked := withoutSourceLocks(t, ctx, database)
	const block, blockType = "tie", "ask"
	at := time.Now().UTC()

	type fixture struct {
		artifact, refKey, ask string
		target                Target
		index                 BlockIndex
	}
	facts := func(f fixture, pair string) TypedFacts {
		read := TypedFacts{
			read: true, document: IndexedVersion{RefKey: f.refKey, Writer: prefixAuthor},
			nodes: versionNodes{blocks: []pmdoc.BlockOffset{{ID: block, Type: blockType}}, refKey: f.refKey}, askBlocks: map[string]string{block: f.ask},
		}
		if pair != "dropped" {
			item, own, _ := strings.Cut(strings.TrimPrefix(f.target.ID, "comment/"), "#")
			read.shaped = []Pointer{{Block: block, BlockType: blockType, Kind: graphstore.LinkShaped, Target: text.Ref{Kind: "block", Item: "comment", ID: item, Block: own}}}
		}
		return read
	}
	writers := []struct {
		name string
		plan func(f fixture, pair string) (func(*store.WriteBatch) error, error)
	}{
		{"BlockIndexing", func(f fixture, pair string) (func(*store.WriteBatch) error, error) {
			plan := BlockIndexing{artifactID: f.artifact, refKey: f.refKey, version: 2, versionAt: at, won: true, rule: BlockIndexMarkingRule, pairs: facts(f, pair).typedPairs()}
			_, _, err := plan.planBlockRefs(ctx, database.Pool, f.index, prefixAuthor)
			return func(b *store.WriteBatch) error { plan.Queue(b); return nil }, err
		}},
		{"DecisionIndexing", func(f fixture, pair string) (func(*store.WriteBatch) error, error) {
			plan, err := PlanDecisionNodes(ctx, database.Pool, f.index, f.artifact, 2, at, facts(f, pair), graphstore.Uncaused{})
			return plan.Queue, err
		}},
		{"OpenedAskTies", func(f fixture, pair string) (func(*store.WriteBatch) error, error) {
			plan, err := PlanOpenedAskTies(ctx, database.Pool, f.index, f.artifact, 2, at, facts(f, pair), map[string]string{block: f.ask})
			return plan.Queue, err
		}},
	}
	for number, writer := range writers {
		for _, pair := range []string{"added", "dropped", "retained", "moved"} {
			t.Run(writer.name+" "+pair, func(t *testing.T) {
				var f fixture
				project := fmt.Sprintf("TIE%d%s", number, strings.ToUpper(pair[:1]))
				var comment string
				if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					createReferenceProject(t, tx, project)
					createReferenceIssue(t, tx, project+"-1", project)
					f.artifact, f.refKey = createReferenceArtifact(t, tx, project+"-1", project, "spec")
					comment = createReferenceComment(t, tx, project+"-1")
					f.ask = createReferenceComment(t, tx, project+"-1")
					far := "b1"
					if pair != "moved" {
						far = strings.Repeat("b", graphstore.MaxAddressBytes)
					}
					f.target = Target{Kind: ItemComment.BlockKind(), ID: "comment/" + comment + "#" + far}
					if fits := graphstore.AddressFits(f.target.ID); fits != (pair == "moved") {
						t.Fatalf("the %s pair's target fits the graph's bound: %t", pair, fits)
					}
					own := graphstore.Node{Type: graphstore.TypeBlock, ID: f.refKey + "#" + block,
						Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: project, MadeAt: at, MadeBy: prefixAuthor}
					if err := graphstore.Write(ctx, tx, []graphstore.Node{own, graphstore.AskNode(f.ask, project, nil, prefixAuthor, at)}, nil); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `insert into document_block_versions (artifact_id, version) values ($1::uuid, 1)`, f.artifact); err != nil {
						return err
					}
					if pair == "added" {
						return nil
					}
					_, err := tx.Exec(ctx, `
						insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
						values ($1::uuid, $2, $3, $4, $5, $6, 1, case when $7 then $8 end, case when $7 then $3 end)
					`, f.artifact, block, own.ID, f.target.Kind, f.target.ID, graphstore.TupleShaped, pair == "moved", BlockNodeKind)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				var err error
				if f.index, err = ReadBlockIndex(ctx, database.Pool, f.artifact); err != nil {
					t.Fatal(err)
				}
				var row string
				read := func(q store.Queryer) string {
					t.Helper()
					if err := q.QueryRow(ctx, `select coalesce(string_agg(coalesce(node_kind, 'no node') || ' ' || to_id, ','), 'none') from block_refs where artifact_id = $1::uuid`, f.artifact).Scan(&row); err != nil {
						t.Fatal(err)
					}
					return row
				}
				before := read(database.Pool)
				holder, release := beginCausedHolder(t, database)
				if _, err := holder.Exec(ctx, `select 1 from comments where id = $1::uuid for update`, comment); err != nil {
					t.Fatal(err)
				}

				queue, err := writer.plan(f, pair)
				if err != nil {
					t.Fatal(err)
				}
				control, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer control.Rollback(context.Background())
				if _, err := control.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
					t.Fatal(err)
				}
				if err := store.RunWrite(unlocked, control, queue); pair == "added" {
					if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || !strings.HasPrefix(err.Error(), "record the block mentions of version 2") {
						t.Fatalf("the write with its lock step taken out, while the target's comment is held: %v, want it to wait only at the insert, past the delete", err)
					}
				} else {
					if err != nil {
						t.Fatalf("the write with its lock step taken out, while the target's comment is held: %v, want it to end without the lock, since it inserts no row", err)
					}
					if after := read(control); (after == "none") != (pair == "dropped") || (after == before) != (pair == "retained") {
						t.Fatalf("the write with its lock step taken out left %q of %q", after, before)
					}
				}
				if err := control.Rollback(ctx); err != nil {
					t.Fatal(err)
				}

				if queue, err = writer.plan(f, pair); err != nil {
					t.Fatal(err)
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				workCtx, cancel := context.WithCancel(ctx)
				done, joined := make(chan error, 1), make(chan struct{})
				t.Cleanup(func() {
					cancel()
					testwait.ReceiveInCleanup(t, "the reference write to stop before its transaction ends", joined)
					_ = tx.Rollback(context.Background())
				})
				pid := int(storetest.ConnOf(tx).PgConn().PID())
				go func() {
					defer close(joined)
					done <- store.RunWrite(workCtx, tx, queue)
				}()
				if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
					t.Fatalf("the write ended without waiting for its %s target's comment: %v", pair, answer)
				}
				if waiting := causedStatement(t, database, pid); !strings.Contains(waiting, "dispatch_lock_graph_inputs(") {
					t.Errorf("the write waits at %q, want the source-lock function", waiting)
				}
				free := map[string]int64{"block_refs": 1, "document_block_versions": 1}
				if pair == "added" {
					free["block_refs"] = 0
				}
				for table, want := range free {
					if tag, err := database.Pool.Exec(ctx, `select 1 from `+table+` where artifact_id = $1::uuid for update nowait`, f.artifact); err != nil || tag.RowsAffected() != want {
						t.Errorf("before it has its targets' locks, the write leaves %d rows of %s free: %v, want the document's %d", tag.RowsAffected(), table, err, want)
					}
				}
				release()
				if err := testwait.Receive(t, "the reference write once its target's comment is free", done); err != nil {
					t.Fatal(err)
				}
				if after := read(tx); (after != before) != (pair != "retained") {
					t.Errorf("the write left %q of %q", after, before)
				}
			})
		}
	}
}

func withoutSourceLocks(t *testing.T, ctx context.Context, database *store.Store) context.Context {
	t.Helper()
	var definition, drop string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef(oid), 'drop function ' || oid::regprocedure from pg_proc where proname = 'dispatch_lock_graph_inputs'`).Scan(&definition, &drop); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, drop); err != nil {
		t.Fatal(err)
	}
	unlocked, err := store.OmitMissingGraphSourceLocks(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, definition); err != nil {
		t.Fatal(err)
	}
	return unlocked
}
