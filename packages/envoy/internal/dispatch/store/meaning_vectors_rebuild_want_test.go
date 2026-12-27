package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAHideOfTCopiesAsksTheUpkeepForARebuild holds the rebuild want to the real index_upkeep_wants:
// a hide that brings its partition's count since the last rebuild to MeaningVectorRebuildCopies
// (100), here one hide from a fresh count, records, in its own transaction, one want of a rebuild of
// that partition's graph, under the hiding
// transaction's id; one that deletes 99 records none; a hide of 100 that rolls back leaves none; and
// a partition the index upkeep does not hold (no index_upkeep_tables row) gets none, as
// store.WantIndexUpkeep answers false for it. Both delete paths are held: a document's hard delete
// (meaning_vectors_delete_copies) and a comment's windows deleted in its soft delete's transaction
// (meaning_vectors_embedding_delete_stmt). The 99-copy case is each 100-copy case's control: the
// same write one copy short.
func TestAHideOfTCopiesAsksTheUpkeepForARebuild(t *testing.T) {
	t.Parallel()
	const table = "public.meaning_vectors_p_labl"
	for _, row := range []struct {
		name     string
		kind     string
		copies   int
		held     bool
		rollback bool
		wants    int
	}{
		{"a document of 99 windows deleted", "document", MeaningVectorRebuildCopies - 1, true, false, 0},
		{"a document of 100 windows deleted", "document", MeaningVectorRebuildCopies, true, false, 1},
		{"a document of 100 windows deleted, rolled back", "document", MeaningVectorRebuildCopies, true, true, 0},
		{"a document of 100 windows deleted where the upkeep holds no partition", "document", MeaningVectorRebuildCopies, false, false, 0},
		{"a comment of 99 windows soft-deleted with its windows", "comment", MeaningVectorRebuildCopies - 1, true, false, 0},
		{"a comment of 100 windows soft-deleted with its windows", "comment", MeaningVectorRebuildCopies, true, false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			var owner, window string
			switch row.kind {
			case "document":
				owner = "57575757-5757-4575-8575-575757575757"
				window = owner
				exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, owner)
				exec("embed the document's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					select 'document_block', $1 || '#b' || g, 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now() from generate_series(1, $2::int) g`, owner, row.copies)
			default:
				owner = "58585858-5858-4585-8585-585858585858"
				window = "comment/" + owner
				exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, owner)
				exec("take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
				exec("embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					select 'comment_block', $1 || '#b' || g, 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now() from generate_series(1, $2::int) g`, window, row.copies)
			}
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
				t.Fatal(err)
			}
			var copies int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, owner).Scan(&copies); err != nil || copies != row.copies {
				t.Fatalf("LABL holds %d copies of the owner (%v), want %d", copies, err, row.copies)
			}
			if row.held {
				exec("hold the partition in the index upkeep", `insert into index_upkeep_tables (table_name, first_seen_option_off) values ($1, false)`, table)
			}
			// store.WantIndexUpkeep answers for the partition as the hide's want does.
			if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
				wanted, err := WantIndexUpkeep(ctx, tx, table)
				if err == nil && wanted != row.held {
					t.Errorf("WantIndexUpkeep(%s) = %t with the partition held %t", table, wanted, row.held)
				}
				return pgx.ErrTxClosed // roll back: this want is the comparison's, not the case's
			}); err != nil && err != pgx.ErrTxClosed {
				t.Fatal(err)
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var xid string
			if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
				t.Fatal(err)
			}
			if row.kind == "document" {
				_, err = tx.Exec(ctx, `delete from artifacts where id = $1::uuid`, owner)
			} else {
				_, err = tx.Exec(ctx, `update comments set deleted_at = now() where id = $1::uuid`, owner)
				if err == nil {
					_, err = tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = $1`, window)
				}
			}
			if err != nil {
				t.Fatalf("hide the owner: %v", err)
			}
			if row.rollback {
				err = tx.Rollback(ctx)
			} else {
				err = tx.Commit(ctx)
			}
			if err != nil {
				t.Fatalf("end the hide: %v", err)
			}
			var wants int
			var wantedXids []string
			rows, err := db.Pool.Query(ctx, `select wanted_xid::text from index_upkeep_wants where table_name = $1`, table)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var wanted string
				if err := rows.Scan(&wanted); err != nil {
					t.Fatal(err)
				}
				wants++
				wantedXids = append(wantedXids, wanted)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if wants != row.wants {
				t.Errorf("the hide of %d copies left %d want rows of %s (%v), want %d", row.copies, wants, table, wantedXids, row.wants)
			}
			if row.wants == 1 && wants == 1 && wantedXids[0] != xid {
				t.Errorf("the want carries transaction %s, want the hiding transaction's %s", wantedXids[0], xid)
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, owner).Scan(&copies); err != nil {
				t.Fatal(err)
			}
			if want := map[bool]int{true: row.copies, false: 0}[row.rollback]; copies != want {
				t.Errorf("after the hide LABL holds %d copies of the owner, want %d", copies, want)
			}
		})
	}
}

// TestTheRebuildThresholdIsOneNumber holds MeaningVectorRebuildCopies and
// MeaningVectorRemovalMinimumCopies to the SQL that applies them (migration 20261222230010): the sum
// meaning_vectors_hidden_since_rebuild reads counts rows of at least the minimum, and
// meaning_vectors_count_removal compares it with the rebuild count, each once, so a change to a
// constant without its SQL fails here.
func TestTheRebuildThresholdIsOneNumber(t *testing.T) {
	t.Parallel()
	var text string
	for _, migration := range shippedMigrations(t) {
		if migration.Version == 20261222230010 {
			text = migration.SQL
		}
	}
	if text == "" {
		t.Fatal("no migration 20261222230010")
	}
	rebuild := fmt.Sprintf("if public.meaning_vectors_hidden_since_rebuild(v_table) < %d then", MeaningVectorRebuildCopies)
	minimum := fmt.Sprintf("where table_name = p_table and copies >= %d;", MeaningVectorRemovalMinimumCopies)
	if got := strings.Count(text, rebuild); got != 1 {
		t.Errorf("migration 20261222230010 holds %q %d times, want once (meaning_vectors_count_removal)", rebuild, got)
	}
	if got := strings.Count(text, minimum); got != 1 {
		t.Errorf("migration 20261222230010 holds %q %d times, want once (meaning_vectors_hidden_since_rebuild)", minimum, got)
	}
}

// TestOnlyRemovalsOfAtLeastSCopiesCount holds MeaningVectorRemovalMinimumCopies (S, 10) on the one
// count (meaning_vectors_count_removal) and its callers:
//   - hides through meaning_vectors_delete_copies: S-1 copies add nothing to the partition's sum, S
//     add S, and two of S sum to 2S;
//   - the shared function as a statement-level caller would call it, once for each owner: one
//     owner's S adds S, one owner's S-1 adds nothing, and one copy each of S owners in one
//     transaction adds nothing, the control that the count is per owner, not a transaction's total;
//   - the statement-level delete of a surviving document's S windows adds nothing while that caller
//     is not wired (it will pass the net shrink, meaning_vectors_net_removed), where the same delete
//     of a soft-deleted comment's S windows, a hide, adds S.
func TestOnlyRemovalsOfAtLeastSCopiesCount(t *testing.T) {
	t.Parallel()
	const s = MeaningVectorRemovalMinimumCopies
	t.Run("hides", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, s-1, s, s)
		ctx := context.Background()
		for index, want := range []int64{0, s, 2 * s} {
			execFixture(t, ctx, f.db, "delete a document", `delete from artifacts where id = $1::uuid`, f.documents[index])
			if n := f.hidden(t); n != want {
				t.Errorf("after hiding documents of %v windows, %d copies count toward a rebuild, want %d", []int{s - 1, s, s}[:index+1], n, want)
			}
		}
	})
	for _, row := range []struct {
		name   string
		counts []int
		want   int64
	}{
		{"one owner's S", []int{s}, s},
		{"one owner's S-1", []int{s - 1}, 0},
		{"control: one copy each of S owners", []int{1, 1, 1, 1, 1, 1, 1, 1, 1, 1}, 0},
	} {
		t.Run("the shared count, "+row.name, func(t *testing.T) {
			t.Parallel()
			f := newRebuildWantFixture(t, 1)
			ctx := context.Background()
			if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				for owner, copies := range row.counts {
					if _, err := tx.Exec(ctx, `select meaning_vectors_count_removal('LABL', 'document_block', $1, $2)`, fmt.Sprintf("owner-%d", owner), copies); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if n := f.hidden(t); n != row.want {
				t.Errorf("after removals of %v copies, %d count toward a rebuild, want %d", row.counts, n, row.want)
			}
		})
	}
	t.Run("the statement-level delete: a surviving document, not wired", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, s+1)
		execFixture(t, context.Background(), f.db, "delete S windows of the surviving document",
			`delete from embeddings where kind = 'document_block' and id in (select id from embeddings where kind = 'document_block' order by id limit 10)`)
		if n := f.hidden(t); n != 0 {
			t.Errorf("a surviving document's removal of S windows counts %d, want 0 while that caller is not wired", n)
		}
	})
	t.Run("control: the statement-level delete of a soft-deleted comment's windows", func(t *testing.T) {
		t.Parallel()
		f := newRebuildWantFixture(t, 1)
		ctx := context.Background()
		const comment = "5f5f5f5f-5f5f-45f5-85f5-5f5f5f5f5f5f"
		execFixture(t, ctx, f.db, "seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
		execFixture(t, ctx, f.db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
		execFixture(t, ctx, f.db, "embed the comment's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'comment_block', 'comment/' || $1 || '#b' || g, 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now() from generate_series(1, $2::int) g`, comment, s)
		if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update comments set deleted_at = now() where id = $1::uuid`, comment); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from embeddings where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, comment)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if n := f.hidden(t); n != s {
			t.Errorf("a soft-deleted comment's S windows, removed in its transaction, count %d, want %d", n, s)
		}
	})
}

// TestTheNetShrinkOfAnOwnersWindows holds meaning_vectors_net_removed, the figure the statement-level
// delete would pass for a surviving owner once it is wired: a rewrite that reissues every block id of
// a 40-window document - its 40 windows deleted and 40 new ones inserted by one statement, as
// refs.windowsStatement writes them - nets 0, where the raw delete count, the control, is 40;
// removing a 15-window section and rewording 5 windows in place nets 15, since a reworded window
// keeps its id and its old vector until the worker re-embeds it.
func TestTheNetShrinkOfAnOwnersWindows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		statement string
		deleted   int64
		want      int64
	}{
		{"a rewrite under fresh block ids", `with dropped as (
				delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1 returning 1
			)
			select embeddings_enqueue_window('document_block', $1 || '#n' || g, 'new text ' || g, array['n' || g])
			  from generate_series(1, 40) g`, 40, 0},
		{"a 15-window section removed and 5 windows reworded", `with dropped as (
				delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1
				   and split_part(id, '#', 2) in (select 'b' || g from generate_series(1, 15) g) returning 1
			)
			select embeddings_enqueue_window('document_block', $1 || '#b' || g, 'reworded ' || g, array['b' || g])
			  from generate_series(16, 20) g`, 15, 15},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newRebuildWantFixture(t, 40)
			ctx := context.Background()
			var net int64
			if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, row.statement, f.documents[0]); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select meaning_vectors_net_removed('document_block', $1, $2)`, f.documents[0], row.deleted).Scan(&net)
			}); err != nil {
				t.Fatal(err)
			}
			if net != row.want {
				t.Errorf("the statement deleted %d windows and nets %d, want %d", row.deleted, net, row.want)
			}
			if row.want != row.deleted && net == row.deleted {
				t.Errorf("control: the net figure is the raw delete count %d", row.deleted)
			}
		})
	}
}

// rebuildWantFixture is LABL's partition with a graph, held by the index upkeep, and documents of
// windows copies each, not yet hidden.
type rebuildWantFixture struct {
	db        *Store
	documents []string
}

// newRebuildWantFixture seeds len(windows) documents in LABL, the i-th of windows[i] windows, builds
// the partition's graph and holds the partition in the index upkeep.
func newRebuildWantFixture(t *testing.T, windows ...int) rebuildWantFixture {
	t.Helper()
	db := openLabelTestStore(t)
	ctx := context.Background()
	f := rebuildWantFixture{db: db}
	for index, n := range windows {
		document := fmt.Sprintf("5d5d5d5d-5d5d-45d5-85d5-%012d", index)
		f.documents = append(f.documents, document)
		execFixture(t, ctx, db, "seed a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'LABL', $2, 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document, fmt.Sprintf("doc-%d", index))
		execFixture(t, ctx, db, "embed the document's windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			select 'document_block', $1 || '#b' || g, 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now() from generate_series(1, $2::int) g`, document, n)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "hold the partition in the index upkeep", `insert into index_upkeep_tables (table_name, first_seen_option_off) values ('public.meaning_vectors_p_labl', false)`)
	return f
}

// wants is the partition's want rows.
func (f rebuildWantFixture) wants(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.db.Pool.QueryRow(context.Background(), `select count(*) from index_upkeep_wants where table_name = 'public.meaning_vectors_p_labl'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// hidden is the partition's copies hidden since a finished rebuild covered them.
func (f rebuildWantFixture) hidden(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := f.db.Pool.QueryRow(context.Background(), `select meaning_vectors_hidden_since_rebuild('public.meaning_vectors_p_labl')`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rebuilt records a rebuild of each of the partition's graphs whose snapshot xmin was horizon, as
// the index upkeep records one it finished (index_upkeep.rebuild_horizon, at the graph's OID and
// file node).
func (f rebuildWantFixture) rebuilt(t *testing.T, horizon string) {
	t.Helper()
	execFixture(t, context.Background(), f.db, "record a rebuild of the graphs", `insert into index_upkeep
		  (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at, rebuild_horizon, rebuild_filenode)
		select 'public.' || c.relname, 'public.meaning_vectors_p_labl', c.oid, 0, 0, 0, 0, now(), $1::xid8, c.relfilenode
		  from pg_class c where c.relname = any($2) and c.relnamespace = 'public'::regnamespace
		on conflict (index_name) do update set index_oid = excluded.index_oid, rebuild_horizon = excluded.rebuild_horizon, rebuild_filenode = excluded.rebuild_filenode`,
		horizon, partitionGraphs("meaning_vectors_p_labl"))
}

// TestHidesOfOnePartitionAddUpToARebuildWant holds the count's sum: dead entries near one topic add
// up across hides (four hides of 50 copies collapsed the walk as one of 200 did, 2026-12-19), so two
// hides of 50 copies from one partition, one after the other, record no want at the first and one at
// the second. The control records a rebuild between them whose snapshot is past the first hide
// (rebuild_horizon above its transaction id): the first hide's copies are covered, and the second
// hide records no want.
func TestHidesOfOnePartitionAddUpToARebuildWant(t *testing.T) {
	t.Parallel()
	for _, rebuilt := range []bool{false, true} {
		name := "two hides of 50"
		if rebuilt {
			name = "control: a rebuild between them"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRebuildWantFixture(t, 50, 50)
			ctx := context.Background()
			var first string
			if err := pgx.BeginFunc(ctx, f.db.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `delete from artifacts where id = $1::uuid`, f.documents[0]); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&first)
			}); err != nil {
				t.Fatal(err)
			}
			if n := f.wants(t); n != 0 {
				t.Fatalf("the first hide of 50 copies left %d want rows, want none", n)
			}
			if rebuilt {
				var past string
				if err := f.db.Pool.QueryRow(ctx, `select ($1::text::bigint + 1)::text`, first).Scan(&past); err != nil {
					t.Fatal(err)
				}
				f.rebuilt(t, past)
			}
			execFixture(t, ctx, f.db, "delete the second document", `delete from artifacts where id = $1::uuid`, f.documents[1])
			want := map[bool]int{false: 1, true: 0}[rebuilt]
			if n := f.wants(t); n != want {
				t.Errorf("after the second hide of 50 copies (a rebuild between: %t) %d want rows, want %d", rebuilt, n, want)
			}
		})
	}
}

// TestARebuildBegunBeforeAHideCommitsLeavesItCounted holds the count to the rebuild's snapshot, not
// its end: a hide of 60, then a rebuild that began while a second hide of 60 was running (its
// snapshot xmin at most the second hide's transaction id) and was recorded after that hide
// committed, leaves the second hide's 60 copies counted, since their entries may be in the rebuilt
// graph, and the first hide's covered. The control commits the second hide before the rebuild
// begins (its snapshot xmin past the hide), and the count is 0. The rebuild's horizon is written
// from the hide's own transaction id rather than read from pg_snapshot_xmin, which every database
// on a shared test server holds back.
func TestARebuildBegunBeforeAHideCommitsLeavesItCounted(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{false, true} {
		name := "the rebuild began while the second hide ran"
		if before {
			name = "control: the second hide committed before the rebuild began"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRebuildWantFixture(t, 60, 60)
			ctx := context.Background()
			execFixture(t, ctx, f.db, "delete the first document", `delete from artifacts where id = $1::uuid`, f.documents[0])
			if n := f.hidden(t); n != 60 {
				t.Fatalf("after the first hide %d copies are hidden since a rebuild, want 60", n)
			}
			second, err := f.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = second.Rollback(ctx) }()
			if _, err := second.Exec(ctx, `delete from artifacts where id = $1::uuid`, f.documents[1]); err != nil {
				t.Fatal(err)
			}
			var xid, horizon string
			if err := second.QueryRow(ctx, `select pg_current_xact_id()::text, (pg_current_xact_id()::text::bigint + $1)::text`, map[bool]int{false: 0, true: 1}[before]).Scan(&xid, &horizon); err != nil {
				t.Fatal(err)
			}
			if err := second.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			f.rebuilt(t, horizon)
			want := map[bool]int64{false: 60, true: 0}[before]
			if n := f.hidden(t); n != want {
				t.Errorf("with the rebuild's horizon at %s and the second hide's transaction %s, %d copies are hidden since a rebuild, want %d", horizon, xid, n, want)
			}
		})
	}
}

// TestTheCleanHorizonsAgree holds meaning_vectors_clean_horizon, the SQL form the hides read, to
// store.IndexUpkeepCleanHorizon on the same partition: none before the upkeep records a rebuild, the
// recorded horizon once it does, and none again once the graph's file node no longer matches the
// record, as after a rebuild the upkeep did not make.
func TestTheCleanHorizonsAgree(t *testing.T) {
	t.Parallel()
	f := newRebuildWantFixture(t, 1)
	ctx := context.Background()
	agree := func(why string, want string) {
		t.Helper()
		var sql *string
		if err := f.db.Pool.QueryRow(ctx, `select meaning_vectors_clean_horizon('public.meaning_vectors_p_labl')::text`).Scan(&sql); err != nil {
			t.Fatal(err)
		}
		horizon, ok, err := IndexUpkeepCleanHorizon(ctx, f.db.Pool, "public.meaning_vectors_p_labl")
		if err != nil {
			t.Fatal(err)
		}
		goHorizon := ""
		if ok {
			goHorizon = fmt.Sprint(horizon)
		}
		sqlHorizon := ""
		if sql != nil {
			sqlHorizon = *sql
		}
		if sqlHorizon != goHorizon || sqlHorizon != want {
			t.Errorf("%s: the SQL horizon is %q and IndexUpkeepCleanHorizon's %q, want both %q", why, sqlHorizon, goHorizon, want)
		}
	}
	agree("no rebuild recorded", "")
	f.rebuilt(t, "12345")
	agree("a rebuild recorded", "12345")
	execFixture(t, ctx, f.db, "move the record off the document graph's file node", `update index_upkeep set rebuild_filenode = (rebuild_filenode::bigint + 1)::oid where index_name = 'public.' || $1`,
		MeaningGraphName("meaning_vectors_p_labl", "document"))
	agree("a record of another file node", "")
}
