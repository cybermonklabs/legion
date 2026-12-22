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

// taskCountWritten is the markdown both writes are given: a document with two task items, one of
// them inside an ask block whose answered state and answerer the write takes off, since the
// server owns those attributes (asUploaded, pmdoc.StripServerOwnedAttrs). What the write stores
// is therefore not what its parse read back, so the ledger holds no read-back of the stored
// markdown (Ledger.ReadBackOf answers nil for it), and only the write's own tree counts the items
// without reading that markdown again.
const taskCountWritten = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
	"Which of the two ships first?\n" +
	"\n" +
	"- [x] The release note, which ships\n" +
	":::\n" +
	"\n" +
	"- [ ] The migration, which waits\n"

// taskCountWrites is the document service WriteDocumentText writes through. It brackets the stage
// between the write and the index with two reads of pmdoc.ScanWork, which every markdown parse
// adds to (its scan of the source for a tab): before is read the moment SeedText or ReplaceTextFrom
// returns, after when IndexDocumentReferences, the next call WriteDocumentText makes on it,
// begins. Between the two stand the version's queue and the task count, and nothing else. stored
// is what the write answered.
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

func (w *taskCountWrites) ReplaceTextFrom(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition, fromPage bool) (Stored, error) {
	stored, err := w.API.ReplaceTextFrom(ctx, artifactID, markdown, actor, precondition, fromPage)
	w.stored, w.before = stored, pmdoc.ScanWork()
	return stored, err
}

func (w *taskCountWrites) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	w.after = pmdoc.ScanWork()
	return w.API.IndexDocumentReferences(ctx, artifactID, version, markdown)
}

// taskCountDocument commits project TASKS, its issue key numbered number, and that issue's
// primary document, which holds no text yet, and answers the document's id.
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
		name string
		// issue owns the primary document the write writes.
		issue string
		// replaced is the text the document holds before the write, "" for a creation, which
		// writes the text of a document holding none.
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
					_, err := WriteDocumentText(ctx, service, artifactID, test.replaced, alice, nil, true, nil, false)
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
				written, err = WriteDocumentText(ctx, writes, artifactID, taskCountWritten, alice, nil, created, precondition, false)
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
