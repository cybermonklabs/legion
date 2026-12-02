package docs

import (
	"context"
	"strings"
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
// markdown (Ledger.ReadBackOf answers nil for it) and only the write's own tree counts the items
// without reading that markdown again.
const taskCountWritten = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
	"Which of the two ships first?\n" +
	"\n" +
	"- [x] The release note, which ships\n" +
	":::\n" +
	"\n" +
	"- [ ] The migration, which waits\n"

// taskCountWrites is the document service WriteDocumentText writes through, which brackets the
// stage between the write and the index with two reads of pmdoc.MarkdownReads(): before is read
// the moment SeedText or ReplaceText returns, after when IndexDocumentReferences, the next call
// WriteDocumentText makes on it, begins. Between the two stand the version's queue and the task
// count, and nothing else. stored is what the write answered.
type taskCountWrites struct {
	API
	stored Stored
	before uint64
	after  uint64
}

func (w *taskCountWrites) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (Stored, error) {
	stored, err := w.API.SeedText(ctx, artifactID, markdown, actor)
	w.stored, w.before = stored, pmdoc.MarkdownReads()
	return stored, err
}

func (w *taskCountWrites) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (Stored, error) {
	stored, err := w.API.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	w.stored, w.before = stored, pmdoc.MarkdownReads()
	return stored, err
}

func (w *taskCountWrites) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	w.after = pmdoc.MarkdownReads()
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

// A creation and an upload of a primary document count its task items from the tree the write
// rendered the markdown it stored from (Stored), never by reading that markdown again. Each write
// runs through WriteDocumentText on a service that starts no loop of its own - its settlements
// wait an hour, and no reconciliation or drain runs - with the documents argument wrapped so that
// two reads of pmdoc.MarkdownReads() bracket the stage that queues the version and records the
// count (taskCountWrites). The two reads are equal, so that stage read no markdown, and the
// stored tasks_total and tasks_done are pmdoc.CountTasks of the write's tree, at the version the
// write queued.
//
// The text both writes store holds an ask block whose server-owned attributes the write takes
// off, so the markdown stored is not the markdown the write's own parse read back, and the ledger
// holds no read-back of it (WrittenText.ReadBack is nil): a count taken from that read-back would
// have had to parse the stored markdown. Red where the stage counts the markdown instead
// (pmdoc.CountTasksMarkdown), where the second read is one more than the first.
func TestTheTaskCountOfACreationAndAnUploadComesFromTheWritesTree(t *testing.T) {
	// Not parallel: reads pmdoc.MarkdownReads, which counts the whole process.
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
			if strings.Contains(writes.stored.Markdown, "answered_by") {
				t.Fatalf("the write stored the ask's answerer, so it took no server-owned attribute off:\n%s", writes.stored.Markdown)
			}
			if written.ReadBack != nil {
				t.Fatalf("the ledger holds a read-back of the markdown the write stored, so this write proves nothing: the count would have that tree whatever the stage reads")
			}
			if writes.stored.Tree == nil {
				t.Fatalf("the write answered no tree, so the count has nothing to read")
			}
			if writes.before != writes.after {
				t.Errorf("the stage that queues the version and records the count read markdown %d time(s): %d reads when the write returned, %d when the index began",
					writes.after-writes.before, writes.before, writes.after)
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
