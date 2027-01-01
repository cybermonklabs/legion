//go:build testhooks

package docs

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

const taskCountWritten = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
	"Which of the two ships first?\n" +
	"\n" +
	"- [x] The release note, which ships\n" +
	":::\n" +
	"\n" +
	"- [ ] The migration, which waits\n" +
	"\n" +
	":::plan_task{#parse-probe}\nPreserve the task's run.\n:::\n" +
	"\n" +
	"> :::plan_task{#nested-probe}\n> Preserve the nested task's run.\n> :::\n" +
	"\n" +
	"The prose mentions plan_task.\n" +
	"\n" +
	"```markdown\n:::plan_task{#code-probe}\nThis is code.\n:::\n```\n"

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

//nolint:paralleltest // pmdoc.ScanWork measures parser work across the whole process.
func TestTheTaskCountOfACreationAndAnUploadComesFromTheWritesTree(t *testing.T) {
	database := storetest.Open(t)
	service := newShutdownTestService(t, database, nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	for index, test := range []struct {
		name     string
		issue    string
		replaced string
		noStarts bool
	}{
		{name: "a creation", issue: "TASKS-1"},
		{name: "an upload", issue: "TASKS-2", replaced: "The spec, before the upload.\n"},
		{name: "an upload over a version that stores no task run starts", issue: "TASKS-3", replaced: "An earlier draft.\n\n" + taskCountWritten, noStarts: true},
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
				if test.noStarts {
					if _, err := database.Pool.Exec(context.Background(), `
						delete from artifact_version_forms f using artifact_versions v
						where v.artifact_id = $1 and f.version_id = v.id`, artifactID); err != nil {
						t.Fatalf("remove the predecessor's task run starts: %v", err)
					}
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
			starts := map[string]int{"parse-probe": written.Version.Number, "nested-probe": written.Version.Number}
			if test.noStarts {
				starts = nil
			}
			requireTaskCountRunStarts(t, database, artifactID, written.Version.Number, starts)
		})
	}
}

func TestAVersionsTaskRunStartsAreThoseOfTheTreeItsWriteStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	artifactID := taskCountDocument(t, database, "TASKS-1", 1)
	const markdown = ":::plan_task{#in-the-markdown}\nReview the change.\n:::\n"
	tree, err := pmdoc.Parse(strings.ReplaceAll(markdown, "in-the-markdown", "in-the-tree"))
	if err != nil {
		t.Fatal(err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.SeedText(ctx, artifactID, markdown, alice); err != nil {
			return err
		}
		ledger := ledgerFrom(ctx)
		if err := ledger.wroteWholeText(ctx, ledger.writes.Tx(), artifactID, wholeText{markdown: markdown, schemaVersion: pmdoc.DocumentSince(tree), stamp: renderStampOf(service.logger, artifactID, renderedTree{tree: tree}, pmdoc.ServedSchema())}, tree); err != nil {
			return err
		}
		_, err := ledger.QueueVersion(ctx, artifactID, Stored{Markdown: markdown, Tree: tree}, []model.Actor{alice}, nil)
		return err
	}); err != nil {
		t.Fatalf("write version 1: %v", err)
	}
	requireTaskCountRunStarts(t, database, artifactID, 1, map[string]int{"in-the-tree": 1})
}

func requireTaskCountRunStarts(t *testing.T, database *store.Store, artifactID string, number int, want map[string]int) {
	t.Helper()
	var got map[string]int
	if err := database.Pool.QueryRow(context.Background(), `
		select f.task_run_starts
		from artifact_versions v join artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1 and v.number = $2`, artifactID, number).Scan(&got); err != nil {
		t.Fatalf("read version %d's task run starts: %v", number, err)
	}
	if (got == nil) != (want == nil) || !maps.Equal(got, want) {
		t.Errorf("version %d's task run starts = %#v, want %#v", number, got, want)
	}
}

func TestTaskRunsContinueAcrossUnflushedLedgerVersions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newShutdownTestService(t, database, nil)
	artifactID := taskCountDocument(t, database, "TASKS-1", 1)
	alice := model.Actor{Kind: "user", ID: "alice"}
	const tasks = ":::plan_task{#parse-probe}\nPreserve the task's run.\n:::\n\n" +
		"> :::plan_task{#nested-probe}\n> Preserve the nested task's run.\n> :::\n"
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := WriteDocumentText(ctx, service, artifactID, tasks, alice, nil, true, nil)
		return err
	}); err != nil {
		t.Fatalf("write the stored predecessor: %v", err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		for _, markdown := range []string{tasks, "The tasks were removed.\n", tasks, tasks} {
			if _, err := WriteDocumentText(ctx, service, artifactID, markdown, alice, nil, false, joinedDocumentToken(t, ctx, service, artifactID)); err != nil {
				return err
			}
			tx, _ := txFromContext(ctx)
			var stored int
			if err := tx.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&stored); err != nil {
				return err
			}
			if stored != 1 {
				t.Fatalf("the ledger flushed %d versions before commit, want only the stored predecessor", stored)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("queue and commit the successive writes: %v", err)
	}
	for _, test := range []struct {
		number   int
		markdown string
		stamped  bool
		starts   map[string]int
	}{
		{1, tasks, true, map[string]int{"parse-probe": 1, "nested-probe": 1}},
		{2, tasks, false, map[string]int{"parse-probe": 1, "nested-probe": 1}},
		{3, "The tasks were removed.\n", true, map[string]int{}},
		{4, tasks, true, map[string]int{"parse-probe": 4, "nested-probe": 4}},
		{5, tasks, false, map[string]int{"parse-probe": 4, "nested-probe": 4}},
	} {
		requireTaskCountRunStarts(t, database, artifactID, test.number, test.starts)
		tree, err := pmdoc.Parse(test.markdown)
		if err != nil {
			t.Fatal(err)
		}
		var token *string
		var renderer *int
		var declared int
		if err := database.Pool.QueryRow(context.Background(), `
			select v.document_token, v.renderer_version, coalesce(`+versions.SchemaVersionOf("v")+`, 0)
			from artifact_versions v where v.artifact_id = $1 and v.number = $2`, artifactID, test.number).Scan(&token, &renderer, &declared); err != nil {
			t.Fatalf("read version %d's render stamp and schema version: %v", test.number, err)
		}
		if (token != nil) != test.stamped || (renderer != nil) != test.stamped || declared != pmdoc.DocumentSince(tree) {
			t.Errorf("version %d stored the render stamp %v, %v and the schema version %d, want both parts of the stamp %t and version %d", test.number, token, renderer, declared, test.stamped, pmdoc.DocumentSince(tree))
		}
	}
}

func TestQueueVersionRefusesATextThatWasNotPreparedForThatVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newShutdownTestService(t, database, nil)
	artifactID := taskCountDocument(t, database, "TASKS-1", 1)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		ledger := ledgerFrom(ctx)
		stored, err := service.SeedText(ctx, artifactID, taskCountWritten, alice)
		if err != nil {
			return err
		}
		other := Stored{Markdown: ":::plan_task{#other}\nUnprepared text.\n:::\n", Tree: stored.Tree}
		if _, err := ledger.QueueVersion(ctx, artifactID, other, []model.Actor{alice}, nil); err == nil {
			t.Fatal("queueing text with no prepared metadata succeeded")
		}
		if _, err := ledger.QueueVersion(ctx, artifactID, stored, []model.Actor{alice}, nil); err != nil {
			return err
		}
		if version, err := ledger.QueueVersion(ctx, artifactID, stored, []model.Actor{alice}, nil); err == nil {
			t.Fatalf("queueing the text of version 1 once more stored version %d, want it refused for its task runs", version.Number)
		}
		return nil
	}); err != nil {
		t.Fatalf("queue the prepared write between the two refusals: %v", err)
	}
	requireTaskCountRunStarts(t, database, artifactID, 1, map[string]int{"parse-probe": 1, "nested-probe": 1})
}
