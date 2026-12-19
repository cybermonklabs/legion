package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAHideOfTCopiesAsksTheUpkeepForARebuild holds item 8's rule to the real index_upkeep_wants:
// a hide that deletes MeaningVectorRebuildCopies (100) copies or more from one partition records,
// in its own transaction, one want of a rebuild of that partition's graph, under the hiding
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
			if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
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

// TestTheRebuildThresholdIsOneNumber holds MeaningVectorRebuildCopies and the two SQL functions
// that apply it (migration 20261215200438) to one number: each compares its count with the
// constant's value, so a change to one without the others fails here.
func TestTheRebuildThresholdIsOneNumber(t *testing.T) {
	t.Parallel()
	var text string
	for _, migration := range shippedMigrations(t) {
		if migration.Version == 20261215200438 {
			text = migration.SQL
		}
	}
	if text == "" {
		t.Fatal("no migration 20261215200438")
	}
	if got := strings.Count(text, ">= 100 then"); MeaningVectorRebuildCopies != 100 || got != 3 {
		t.Fatalf("MeaningVectorRebuildCopies is %d and migration 20261215200438 compares a count with 100 %d times, want 100 and 3 (two in meaning_vectors_delete_copies, one in meaning_vectors_embedding_delete_stmt)",
			MeaningVectorRebuildCopies, got)
	}
}
