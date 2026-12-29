package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheStaleExcerptPassMeetsANewVersionOfAFileAtTheFile: two documents of one batch name the same file of a conversation,
// so the pass and a new version of the file write the same two references.
func TestTheStaleExcerptPassMeetsANewVersionOfAFileAtTheFile(t *testing.T) {
	t.Parallel()
	for name, meet := range map[string]func(lockstep.Meeting, testing.TB, context.Context, *store.Store){
		"the pass first":        lockstep.Meeting.WriteFirst,
		"the new version first": lockstep.Meeting.ChangeFirst,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			file, newVersion := lockstep.ConversationFile(t, ctx, database)
			var documents []string
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				createReferenceProject(t, tx, "STALE")
				for _, issue := range []string{"STALE-1", "STALE-2"} {
					createReferenceIssue(t, tx, issue, "STALE")
					document, _ := createReferenceArtifact(t, tx, issue, "STALE", "cites-a-file")
					if _, err := tx.Exec(ctx, `
						insert into artifact_versions (artifact_id, number, markdown, authors)
						select $1::uuid, number, 'Cites a file.', '[{"kind":"user","id":"alice"}]' from generate_series(1, 2) number
					`, document); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `
						insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version) values ('artifact', $1, 'block', $2, 1)
					`, document, file+"#notes"); err != nil {
						return err
					}
					documents = append(documents, document)
				}
				return nil
			}); err != nil {
				t.Fatalf("store two documents with stale excerpts: %v", err)
			}
			meet(lockstep.Meeting{
				Links:    "refs",
				Link:     `select 1 from refs where from_kind = 'artifact' and from_id = $1 for update`,
				LinkArgs: []any{documents[1]},
				Write: func(ctx context.Context) error {
					marked, err := MarkStaleExcerpts(ctx, database.Pool)
					if err == nil && marked != 2 {
						err = fmt.Errorf("the pass marked %d references, want 2", marked)
					}
					return err
				},
				Change: newVersion,
			}, t, ctx, database)
		})
	}
}
