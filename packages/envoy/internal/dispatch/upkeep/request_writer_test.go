package upkeep_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const requestWriterSeed = `
	insert into people (email, member_kind) values ('owner@example.com', 'full');
	insert into projects (key, name, default_assignee, owner, visibility) values
		('SEEN', 'Seen', 'owner@example.com', 'owner@example.com', 'public'), ('HIDDEN', 'Hidden', 'owner@example.com', 'owner@example.com', 'private');
	insert into issues (key, project_key, number, title, rank, created_by) values
		('SEEN-1', 'SEEN', 1, 'Seen', '00000001', '{"kind":"user","id":"owner@example.com"}'),
		('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '00000002', '{"kind":"user","id":"owner@example.com"}'),
		('HIDDEN-2', 'HIDDEN', 2, 'Without a document', '00000003', '{"kind":"user","id":"owner@example.com"}');
	insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		('d0000000-0000-4000-8000-000000000001', 'SEEN-1', 'SEEN', 'spec-md', 'spec.md', 'doc', true, '{"kind":"user","id":"owner@example.com"}'),
		('d0000000-0000-4000-8000-000000000002', 'HIDDEN-1', 'HIDDEN', 'spec-md', 'spec.md', 'doc', true, '{"kind":"user","id":"owner@example.com"}');
	insert into artifact_versions (id, artifact_id, number, markdown) values
		('e0000000-0000-4000-8000-000000000001', 'd0000000-0000-4000-8000-000000000001', 1, 'Seen text.'),
		('e0000000-0000-4000-8000-000000000002', 'd0000000-0000-4000-8000-000000000002', 1, 'Hidden text.')`

const storeAWindowsVector = `insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key, embedded_hash, model, embedding)
	values ('comment_block', 'comment/one#b1', 'Stored text.', $1, '{b1}', 'SEEN', $1, 'test-model', $2::text::vector)`

const upkeepWithItsCallersRights = `do $$
declare
  function regprocedure;
begin
  for function in
    select p.oid from pg_catalog.pg_proc p
     where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_'
  loop
    execute format('alter function %s security invoker reset all', function);
    execute format('grant execute on function %s to public', function);
  end loop;
end $$`

const (
	hideTheState     = `alter table search_upkeep_state enable row level security;`
	hideTheDocuments = `alter table artifacts enable row level security;`
	hideTheVectors   = `alter table embeddings enable row level security;`
)

func enqueueWindow(text string) string {
	return `select embedding_windows_enqueue('comment_block', 'comment/one', '[{"suffix":"b1","text":"` + text + `","covers":["b1"]}]')`
}

func openRequestWriter(t *testing.T) (*fixture, *upkeep.TestWorker, *store.Pool, context.Context) {
	t.Helper()
	f := openFixture(t, true)
	exec(t, f.Pool, requestWriterSeed)
	exec(t, f.Pool, storeAWindowsVector, hash("Stored text."), vector)
	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	writer := store.WithViewer(t.Context(), store.Viewer{Person: "writer@example.com", Sees: []string{"SEEN"}})
	return f, w, storetest.Request(t, f.Store).Pool, writer
}

func keptBySearchUpkeep(t *testing.T, q store.Queryer) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select concat_ws(' ', source, kind, key, 'items=' || items, 'title=' || title, 'version=' || version_id || '/' || spec_version) from search_upkeep_marks
		union all select 'queued ' || kind || ' ' || id from embedding_queue where kind <> 'issue'
		union all select 'age ' || kind || ' ' || id from search_upkeep_window_ages`)
	must(t, err)
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	must(t, err)
	slices.Sort(kept)
	return kept
}

func changedUpkeep(before, after []string) []string {
	var changes []string
	for _, line := range before {
		if !slices.Contains(after, line) {
			changes = append(changes, "- "+line)
		}
	}
	for _, line := range after {
		if !slices.Contains(before, line) {
			changes = append(changes, "+ "+line)
		}
	}
	return changes
}

func beginWrite(t *testing.T, writer context.Context, request *store.Pool, role, prepare, write string) pgx.Tx {
	t.Helper()
	tx, err := request.Begin(writer)
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(writer)) })
	for _, statement := range []string{`set local role none`, prepare, `set local role ` + role} {
		if _, err := tx.Exec(writer, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if tag, err := tx.Exec(writer, write); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("as %s, %s changed %d rows (%v), want one", role, write, tag.RowsAffected(), err)
	}
	_, err = tx.Exec(writer, `set local role none`)
	must(t, err)
	return tx
}

// TestARequestsWriteKeepsTheUpkeepOfItsOwnersWrite hides rows from the request role and takes no right from it.
// A function with the writer's rights then reads less and raises no error, so each control's write succeeds.
func TestARequestsWriteKeepsTheUpkeepOfItsOwnersWrite(t *testing.T) {
	t.Parallel()
	const window = "comment_block comment/one#b1"
	f, _, request, writer := openRequestWriter(t)
	for _, row := range []struct {
		name, hides, write string
		want, control      []string
	}{
		{
			name:  "a title, with the state row hidden",
			hides: hideTheState,
			write: `update issues set title = 'New title' where key = 'SEEN-1'`,
			want:  []string{"+ issue_text issue SEEN-1 title=New title version=e0000000-0000-4000-8000-000000000001/1"},
		},
		{
			name:  "a new version of the primary document, with the state row hidden",
			hides: hideTheState,
			write: `insert into artifact_versions (id, artifact_id, number, markdown) values
				('e0000000-0000-4000-8000-000000000003', 'd0000000-0000-4000-8000-000000000001', 2, 'New text.')`,
			want: []string{"+ count document_version items=1", "+ issue_text issue SEEN-1 title=Seen version=e0000000-0000-4000-8000-000000000003/2"},
		},
		{
			name:  "the deletion of a document's versions, with the state row hidden",
			hides: hideTheState,
			write: `delete from artifact_versions where artifact_id = 'd0000000-0000-4000-8000-000000000001'`,
			want:  []string{"+ count document_version items=-1", "+ issue_text issue SEEN-1 title=Seen"},
		},
		{
			name:  "a comment's window, with the state row hidden",
			hides: hideTheState,
			write: enqueueWindow("New text."),
			want: []string{"- age " + window, "+ queued " + window,
				`+ window comment_block ["", false, false] items=1`, `+ window comment_block ["test-model", true, false] items=-1`},
			control: []string{"- age " + window, "+ queued " + window},
		},
		{
			name:  "a handoff, with the state row hidden",
			hides: hideTheState,
			write: `insert into handoffs (issue_key, phase, version, body, author) values ('SEEN-1', 'implement', 1, '{}', '{"kind":"user","id":"writer@example.com"}')`,
			want:  []string{"+ count handoff items=1"},
		},
		{
			name:    "a title, with the issue's document hidden",
			hides:   hideTheDocuments,
			write:   `update issues set title = 'New title' where key = 'SEEN-1'`,
			want:    []string{"+ issue_text issue SEEN-1 title=New title version=e0000000-0000-4000-8000-000000000001/1"},
			control: []string{"+ issue_text issue SEEN-1 title=New title"},
		},
		{
			name:  "a new version of a hidden primary document",
			hides: hideTheDocuments,
			write: `insert into artifact_versions (id, artifact_id, number, markdown) values
				('e0000000-0000-4000-8000-000000000003', 'd0000000-0000-4000-8000-000000000001', 2, 'New text.')`,
			want:    []string{"+ count document_version items=1", "+ issue_text issue SEEN-1 title=Seen version=e0000000-0000-4000-8000-000000000003/2"},
			control: []string{"+ count document_version items=1"},
		},
		{
			name: "a new version of the primary document of a hidden issue",
			write: `insert into artifact_versions (id, artifact_id, number, markdown) values
				('e0000000-0000-4000-8000-000000000003', 'd0000000-0000-4000-8000-000000000002', 2, 'New text.')`,
			want:    []string{"+ count document_version items=1", "+ issue_text issue HIDDEN-1 title=Hidden version=e0000000-0000-4000-8000-000000000003/2"},
			control: []string{"+ count document_version items=1", "+ issue_text issue HIDDEN-1"},
		},
		{
			name:    "the deletion of the versions of a hidden issue's document",
			write:   `delete from artifact_versions where artifact_id = 'd0000000-0000-4000-8000-000000000002'`,
			want:    []string{"+ count document_version items=-1", "+ issue_text issue HIDDEN-1 title=Hidden"},
			control: []string{"+ count document_version items=-1", "+ issue_text issue HIDDEN-1"},
		},
		{
			name:  "the move of a primary document to a hidden issue",
			write: `update artifacts set issue_key = 'HIDDEN-2', project_key = 'HIDDEN' where id = 'd0000000-0000-4000-8000-000000000001'`,
			want: []string{"+ issue_text issue HIDDEN-2 title=Without a document version=e0000000-0000-4000-8000-000000000001/1",
				"+ issue_text issue SEEN-1 title=Seen"},
			control: []string{"+ issue_text issue HIDDEN-2", "+ issue_text issue SEEN-1 title=Seen"},
		},
		{
			name:  "a comment's window, with its stored vector hidden",
			hides: hideTheVectors,
			write: enqueueWindow("New text."),
			want: []string{"- age " + window, "+ queued " + window,
				`+ window comment_block ["", false, false] items=1`, `+ window comment_block ["test-model", true, false] items=-1`},
			control: []string{"- age " + window, "+ queued " + window, `+ window comment_block ["", false, false] items=1`},
		},
		{
			name:    "a comment's window of the stored text, with its stored vector hidden",
			hides:   hideTheVectors,
			write:   enqueueWindow("Stored text."),
			control: []string{"- age " + window, "+ queued " + window, `+ window comment_block ["", false, false] items=1`},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, as := range []struct {
				who, role, prepare string
				want               []string
			}{
				{"the owner's write", "none", row.hides, row.want},
				{"the request's write", store.RequestRole, row.hides, row.want},
				{"control: the request's write, with functions that have their caller's rights", store.RequestRole, row.hides + upkeepWithItsCallersRights, row.control},
			} {
				before := keptBySearchUpkeep(t, f.Pool)
				tx := beginWrite(t, writer, request, as.role, as.prepare, row.write)
				if got := changedUpkeep(before, keptBySearchUpkeep(t, tx)); !slices.Equal(got, as.want) {
					t.Errorf("%s changed the upkeep by\n\t%s\nwant\n\t%s", as.who, strings.Join(got, "\n\t"), strings.Join(as.want, "\n\t"))
				}
				must(t, tx.Rollback(writer))
			}
		})
	}
}

func TestTheCountsStandForTheirSourceAfterARequestsWrites(t *testing.T) {
	t.Parallel()
	for _, rights := range []struct {
		name, change string
		counted      bool
	}{{"as released", `select`, true}, {"control: with its caller's rights", upkeepWithItsCallersRights, false}} {
		t.Run(rights.name, func(t *testing.T) {
			t.Parallel()
			f, w, request, writer := openRequestWriter(t)
			for _, statement := range []string{hideTheState, hideTheDocuments, hideTheVectors, rights.change} {
				exec(t, f.Pool, statement)
			}
			for _, write := range []string{
				`update issues set title = 'New title' where key = 'SEEN-1'`,
				`insert into artifact_versions (artifact_id, number, markdown) values ('d0000000-0000-4000-8000-000000000002', 2, 'New text.')`,
				enqueueWindow("New text."),
				`delete from artifact_versions where artifact_id = 'd0000000-0000-4000-8000-000000000001'`,
			} {
				_, err := request.Exec(writer, write)
				must(t, err)
			}
			drain(t, w, f)
			if differing := headCountDifferences(t, f); (differing == 0) != rights.counted {
				t.Errorf("the counts differ from their source in %d classes, want them to stand for it = %t", differing, rights.counted)
			}
		})
	}
}

func TestTheCoverageReportAnswersARequest(t *testing.T) {
	t.Parallel()
	f, _, request, _ := openRequestWriter(t)
	requests := f.Store.RequestStore(request)
	reader := store.WithViewer(t.Context(), store.Viewer{Person: "reader@example.com", Sees: []string{"HIDDEN", "SEEN"}})
	exec(t, f.Pool, `update issues set title = 'New title' where key = 'HIDDEN-1'`)
	if marks := number(t, f, `select count(*) from search_upkeep_marks where source = 'issue_text' and key = 'HIDDEN-1'`); marks == 0 {
		t.Fatal("no mark of the new title waits, so the report reads no issue through search_upkeep_issue_classes")
	}
	counts := func(report model.SearchCoverage) [4]int64 {
		return [4]int64{report.Total.Items, report.Total.Current, report.Total.Lacking, report.Total.Failed}
	}
	owners, err := embedqueue.Coverage(t.Context(), f.Store, "")
	must(t, err)
	if owners.Total.Items == 0 {
		t.Fatal("the owner's report counts nothing, so it is no measure for the request's")
	}
	answered, err := embedqueue.Coverage(reader, requests, "")
	if err != nil {
		t.Fatalf("the report to a request: %v", err)
	}
	if got, want := counts(answered), counts(owners); got != want {
		t.Errorf("the report to a request counts %v (items, current, lacking, failed), want the owner's %v", got, want)
	}
	for _, function := range []string{"search_upkeep_kept_triggers_stand()", "search_upkeep_issue_classes(text[])"} {
		t.Run("control: without the right to "+function, func(t *testing.T) {
			exec(t, f.Pool, `revoke execute on function `+function+` from dispatch_app`)
			name, _, _ := strings.Cut(function, "(")
			if _, err := embedqueue.Coverage(reader, requests, ""); err == nil || !strings.Contains(err.Error(), "permission denied for function "+name) {
				t.Errorf("the report to a request answers %v, want permission denied for function %s", err, name)
			}
			exec(t, f.Pool, `grant execute on function `+function+` to dispatch_app`)
		})
	}
}

func TestAVersionThatWaitsBehindAMoveMarksBothOwnersAlsoOneItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	const version = "e0000000-0000-4000-8000-000000000001"
	for _, rights := range []struct {
		name, change string
		want         []string
	}{
		{"as released", `select`, []string{
			"+ issue_text issue HIDDEN-2 title=Without a document version=" + version + "/1",
			"+ issue_text issue SEEN-1 title=Seen",
		}},
		{"control: with its caller's rights", upkeepWithItsCallersRights, []string{
			"+ issue_text issue SEEN-1 title=Seen",
		}},
	} {
		t.Run(rights.name, func(t *testing.T) {
			t.Parallel()
			f, _, request, writer := openRequestWriter(t)
			exec(t, f.Pool, `alter table artifacts enable row level security;
				create policy sees_one_project on artifacts to dispatch_app using (project_key = 'SEEN')`)
			exec(t, f.Pool, rights.change)
			move := begin(t, f, pgx.ReadCommitted)
			must(t, upkeep.LockSlots(t.Context(), move, upkeep.ItemSlot("issue", "SEEN-1")))
			save, err := request.Begin(writer)
			must(t, err)
			t.Cleanup(func() { _ = save.Rollback(context.WithoutCancel(writer)) })
			write := async(func() error {
				_, err := save.Exec(writer, `update artifact_versions set markdown = 'After the move.' where id = $1`, version)
				return err
			})
			storetest.WaitForLockWaiters(t, move, 1)
			exec(t, move, `update artifacts set issue_key = 'HIDDEN-2', project_key = 'HIDDEN' where id = 'd0000000-0000-4000-8000-000000000001'`)
			must(t, move.Commit(t.Context()))
			must(t, testwait.Receive(t, "the version to get the first owner's slot", write))
			exec(t, f.Pool, `delete from search_upkeep_marks`)
			before := keptBySearchUpkeep(t, f.Pool)
			_, err = save.Exec(writer, `set local role none`)
			must(t, err)
			if marked := changedUpkeep(before, keptBySearchUpkeep(t, save)); !slices.Equal(marked, rights.want) {
				t.Errorf("the version's write marked\n\t%s\nwant\n\t%s", strings.Join(marked, "\n\t"), strings.Join(rights.want, "\n\t"))
			}
		})
	}
}
