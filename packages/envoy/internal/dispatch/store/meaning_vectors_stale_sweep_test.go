package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheStaleCopySweepDeletesUnreadableCopiesAndLeavesTheRest holds SweepStaleMeaningVectorCopies
// to the copies an earlier release left unreadable, of the two kinds such a database holds: a
// comment whose issue moved to another project with the repair's triggers off (its copy stays in
// LABL's partition), and a document carrying a delete mark an earlier build wrote, written with the
// mark's trigger off (production holds none of either). Run to completion in bounded passes, the
// sweep deletes both and leaves a document whose owner is still of LABL untouched; it then answers
// done, and a pass after that deletes nothing. The control is the same seed with the sweep not run,
// which leaves both stale copies in place.
func TestTheStaleCopySweepDeletesUnreadableCopiesAndLeavesTheRest(t *testing.T) {
	t.Parallel()
	const (
		comment = "59595959-5959-4595-8595-595959595959"
		marked  = "5a5a5a5a-5a5a-45a5-85a5-5a5a5a5a5a5a"
		kept    = "5b5b5b5b-5b5b-45b5-85b5-5b5b5b5b5b5b"
	)
	for _, sweep := range []bool{true, false} {
		name := "the sweep run"
		if !sweep {
			name = "control: the sweep not run"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Moved to', 'alice@d.example')`)
			exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
			exec("seed the two documents", `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1::uuid, 'LABL', 'marked', 'Marked', 'doc', '{"kind":"user","id":"alice"}'),
				       ($2::uuid, 'LABL', 'kept', 'Kept', 'doc', '{"kind":"user","id":"alice"}')`, marked, kept)
			exec("take away the windows the triggers owed", `delete from embeddings where kind in ('comment_block', 'document_block')`)
			exec("embed the windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now()),
				       ('document_block', $2 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now()),
				       ('document_block', $3 || '#b1', 'text', 'h', 'h', `+readableCopiesVector+`, 'model', now())`, comment, marked, kept)
			copies := func(owner string) int {
				t.Helper()
				var n int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, owner).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			for _, owner := range []string{comment, marked, kept} {
				if n := copies(owner); n != 1 {
					t.Fatalf("before the stale writes LABL holds %d copies of %s, want 1", n, owner)
				}
			}
			exec("turn the move's repair trigger off", `alter table issues disable trigger meaning_vectors_issue_changed`)
			exec("move the comment's issue", `update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`)
			exec("turn the move's repair trigger on", `alter table issues enable trigger meaning_vectors_issue_changed`)
			exec("turn the mark's trigger off", `alter table artifact_deletions disable trigger meaning_vectors_document_marked`)
			exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, marked)
			exec("turn the mark's trigger on", `alter table artifact_deletions enable trigger meaning_vectors_document_marked`)
			if sweep {
				done := false
				for pass := 0; !done; pass++ {
					if pass == 100 {
						t.Fatal("the sweep was not done after 100 passes")
					}
					var err error
					if _, done, err = SweepStaleMeaningVectorCopies(ctx, db.Pool); err != nil {
						t.Fatal(err)
					}
				}
				deleted, done, err := SweepStaleMeaningVectorCopies(ctx, db.Pool)
				if err != nil || !done || deleted != 0 {
					t.Errorf("a pass after the sweep finished deleted %d and answered done %t (%v), want 0 and done", deleted, done, err)
				}
			}
			want := map[bool]int{true: 0, false: 1}[sweep]
			for _, owner := range []string{comment, marked} {
				if n := copies(owner); n != want {
					t.Errorf("LABL holds %d stale copies of %s, want %d", n, owner, want)
				}
			}
			if n := copies(kept); n != 1 {
				t.Errorf("LABL holds %d copies of the readable document %s, want 1", n, kept)
			}
		})
	}
}

// TestTheStaleCopySweepWaitsForNoOwnersKey holds a pass of the sweep beside a session that holds
// the key of one owner in shared mode, as an embedding write does. LABL holds one copy each of
// three documents that are gone. The pass sweeps the first, ends at the held second without waiting,
// and leaves every key free, so a write to the first or the third goes on. Once the key is free the
// sweep goes on from the held owner and passes over none.
func TestTheStaleCopySweepWaitsForNoOwnersKey(t *testing.T) {
	t.Parallel()
	const (
		first = "5d5d5d5d-5d5d-45d5-85d5-5d5d5d5d5d5d"
		held  = "5e5e5e5e-5e5e-45e5-85e5-5e5e5e5e5e5e"
		third = "5f5f5f5f-5f5f-45f5-85f5-5f5f5f5f5f5f"
	)
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "leave no other copy", `delete from meaning_vectors`)
	execFixture(t, ctx, db, "copy three documents that are gone", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', o || '#b1', o, 'user', 'model', array_fill(0.01::real, array[1536])::halfvec(1536) from unnest($1::text[]) o`, []string{first, held, third})
	left := func() (owners []string) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(owner_id order by owner_id), '{}') from meaning_vectors`).Scan(&owners); err != nil {
			t.Fatal(err)
		}
		return owners
	}
	const key = `hashtextextended('meaning_vectors:document_block/' || `
	release := holdSessionLock(t, ctx, db, `select pg_advisory_lock_shared(`+key+`'`+held+`', 0))`, false)
	bounded, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	deleted, done, err := SweepStaleMeaningVectorCopies(bounded, db.Pool)
	if err != nil || done || deleted != 1 {
		t.Fatalf("the pass beside a held key deleted %d copies and answered done %t (%v), want the first owner's alone, without a wait for the key", deleted, done, err)
	}
	if owners := left(); !slices.Equal(owners, []string{held, third}) {
		t.Fatalf("the pass beside a held key left copies of %v, want the held owner's and the third's", owners)
	}
	for _, owner := range []string{first, third} {
		var free bool
		if err := db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared(`+key+`$1, 0))`, owner).Scan(&free); err != nil || !free {
			t.Errorf("after the pass a write to %s gets its key %t (%v), want it free", owner, free, err)
		}
	}
	release()
	for pass := 0; !done; pass++ {
		if pass == 10 {
			t.Fatal("the sweep was not done 10 passes after the key was let go")
		}
		if _, done, err = SweepStaleMeaningVectorCopies(ctx, db.Pool); err != nil {
			t.Fatal(err)
		}
	}
	if owners := left(); len(owners) != 0 {
		t.Errorf("the finished sweep left copies of %v, want none passed over", owners)
	}
}
