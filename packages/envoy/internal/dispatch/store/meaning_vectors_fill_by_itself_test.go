package store

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testwait"
)

const meaningVectorsFillByItselfVersion = 20270102052241

// TestEachUnfinishedMeaningVectorsFillGoesOnByItself: before the migration a fill that is paused copies nothing,
// whatever paused it. After it each fill that is not done copies every vector with no more than its batches, one that
// stood at the end of the messages passes the stop before the comments, and one that is done keeps its row.
func TestEachUnfinishedMeaningVectorsFillGoesOnByItself(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, fill, want string
		copies           int
	}{
		{"never begun, waiting for a backup", `done = false, paused = true, requires_backup = true, pause_before = 'comment_block'`, "|, done false, paused false", 5},
		{"paused with its backup recorded", `kind = 'issue', id = 'LABL-1', done = false, paused = true, requires_backup = true, backup_ref = 'a backup', pause_before = 'comment_block'`,
			"issue|LABL-1, done false, paused false", 3},
		{"at its stop before the comments", `kind = 'comment_block', id = '', done = false, paused = true`, "comment_block|, done false, paused false", 2},
		{"on its way to its stop", `kind = 'message_block', id = 'message/zzzz', done = false, paused = false, pause_before = 'comment_block'`,
			"message_block|message/zzzz, done false, paused false", 2},
		{"done", `kind = 'document_block', id = 'd#b1', done = true, paused = false, requires_backup = true, backup_ref = 'a backup'`, "document_block|d#b1, done true, paused false", 0},
		{"done and paused", `kind = 'document_block', id = 'd#b1', done = true, paused = true`, "document_block|d#b1, done true, paused true", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			db := openMigratedTestStore(t, meaningVectorsFillByItselfVersion-1)
			facts.LoadHandWrittenRows(t, db.Pool)
			seedLabelProject(t, db)
			seedAVectorOfEachKind(t, ctx, db, "embeddings")
			execFixture(t, ctx, db, "take every copy away", `truncate meaning_vectors`)
			execFixture(t, ctx, db, "set the fill", `update meaning_vectors_fill set `+test.fill)
			row := func() (at string, progress time.Time) {
				t.Helper()
				if err := db.Pool.QueryRow(ctx, `select kind || '|' || id || ', done ' || done || ', paused ' || paused, progress_at from meaning_vectors_fill`).Scan(&at, &progress); err != nil {
					t.Fatal(err)
				}
				return at, progress
			}
			before, progress := row()
			if err := db.migrate(ctx, migrationsThrough(t, meaningVectorsFillByItselfVersion)); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			after, progressAfter := row()
			if after != test.want {
				t.Errorf("the fill stood at %q and now at %q, want %q", before, after, test.want)
			}
			if before == after && !progress.Equal(progressAfter) {
				t.Errorf("the migration set progress_at of the row it leaves from %v to %v", progress, progressAfter)
			}
			for range 20 {
				var ended bool
				if err := db.Pool.QueryRow(ctx, `select done from meaning_vectors_fill_batch(200)`).Scan(&ended); err != nil {
					t.Fatalf("a batch after the migration: %v", err)
				}
				if ended {
					break
				}
			}
			var copies int
			var done bool
			if err := db.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors), done from meaning_vectors_fill`).Scan(&copies, &done); err != nil {
				t.Fatal(err)
			}
			if copies != test.copies || !done {
				t.Errorf("after the batches %d copies stand and the fill is done: %t; want %d and done", copies, done, test.copies)
			}
		})
	}
}
