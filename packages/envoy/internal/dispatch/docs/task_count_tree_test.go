package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const taskCountWritten = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
	"Which of the two ships first?\n" +
	"\n" +
	"- [x] The release note, which ships\n" +
	":::\n" +
	"\n" +
	"- [ ] The migration, which waits\n"

type taskCountWrites struct {
	API
	stored Stored
	before uint64
	after  uint64
}

func (w *taskCountWrites) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	stored, err := w.API.SeedText(ctx, artifactID, markdown, actor)
	w.stored, w.before = stored, pmdoc.ScanWork()
	return stored, err
}

func (w *taskCountWrites) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	stored, err := w.API.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	w.stored, w.before = stored, pmdoc.ScanWork()
	return stored, err
}

func (w *taskCountWrites) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	w.after = pmdoc.ScanWork()
	return w.API.IndexDocumentReferences(ctx, artifactID, version, markdown)
}

func taskCountDocument(t *testing.T, database *store.Store, key string, number int) string {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('TASKS', 'Task counts', 'alice')
		on conflict (key) do nothing
	`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TASKS', $2, 'Counted', '{"kind":"user","id":"alice"}', 'U')
	`, key, number); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'TASKS', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`, key).Scan(&artifactID); err != nil {
		t.Fatalf("create the primary document of %s: %v", key, err)
	}
	return artifactID
}

// TestTheTaskCountOfACreationAndAnUploadComesFromTheWritesTree holds that a creation and an
// upload of a primary document count its task items from the tree the write rendered the markdown
// it stored from (Stored), and never read that markdown again. Each write runs through
// WriteDocumentText on a service that starts no loop of its own (newShutdownTestService), with the
// documents argument wrapped so that two reads of pmdoc.ScanWork bracket the stage that queues the
// version and records the count (taskCountWrites). The two reads are equal, so that stage parsed
// no markdown, and the stored tasks_total and tasks_done are those of the write's tree, at the
// version the write queued.
//
// The text both writes store holds an ask block whose server-owned attributes the write takes
// off, so the ledger holds no read-back of the stored markdown (WrittenText.ReadBack is nil): a
// count of that markdown has to parse it, and the second read is the larger.
//
// The test is adapted from cybermonklabs/legion#6887 (INFRA-7366).
func TestTheTaskCountOfACreationAndAnUploadComesFromTheWritesTree(t *testing.T) {
	// Not parallel: pmdoc.ScanWork counts the whole process.
	database := storetest.Open(t)
	service := newShutdownTestService(t, database, nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	for index, test := range []struct {
		name     string
		issue    string
		replaced string
	}{
		{name: "a creation", issue: "TASKS-1"},
		{name: "an upload", issue: "TASKS-2", replaced: "The spec, before the upload.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := taskCountDocument(t, database, test.issue, index+1)
			created := test.replaced == ""
			if !created {
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := WriteDocumentText(ctx, service, artifactID, test.replaced, alice, nil, true, nil)
					return err
				}); err != nil {
					t.Fatalf("write the text the upload replaces: %v", err)
				}
			}
			writes := &taskCountWrites{API: service}
			var written WrittenText
			if err := joinedWrite(service, func(ctx context.Context) error {
				var precondition *model.EditPrecondition
				if !created {
					var err error
					if precondition, err = replacementPrecondition(ctx, service, artifactID); err != nil {
						return err
					}
				}
				var err error
				written, err = WriteDocumentText(ctx, writes, artifactID, taskCountWritten, alice, nil, created, precondition)
				return err
			}); err != nil {
				t.Fatalf("write the document: %v", err)
			}
			if written.ReadBack != nil {
				t.Fatalf("the ledger holds a read-back of the markdown the write stored, so this write proves nothing: the count would read that tree whatever the stage does")
			}
			if writes.stored.Tree == nil {
				t.Fatalf("the write answered no tree, so the count has nothing to read")
			}
			if writes.before != writes.after {
				t.Errorf("the stage that queues the version and records the count parsed markdown: pmdoc.ScanWork read %d when the write returned, %d when the index began",
					writes.before, writes.after)
			}
			want := pmdoc.CountTasks(writes.stored.Tree)
			if (want != pmdoc.TaskProgress{Done: 1, Total: 2}) {
				t.Fatalf("the write's tree holds %d of %d task items, want the two the text writes, one of them checked", want.Done, want.Total)
			}
			done, total, version := taskCount(t, database, test.issue)
			if done != want.Done || total != want.Total || version != written.Version.Number {
				t.Errorf("issue %s counts %d/%d at version %d, want %d/%d at version %d, the count of the tree the write stored",
					test.issue, done, total, version, want.Done, want.Total, written.Version.Number)
			}
		})
	}
}
