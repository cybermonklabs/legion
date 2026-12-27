package store

import (
	"context"
	"testing"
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
