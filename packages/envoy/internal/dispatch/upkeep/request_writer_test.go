package upkeep_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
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

// upkeepWithItsCallersRights makes the functions of the upkeep run with their caller's rights, and gives the request role
// back the tables that they write, which no request may use, as a caller's own right would have to. A hiding statement
// goes after it.
func upkeepWithItsCallersRights(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var change string
	must(t, pool.QueryRow(t.Context(), `select string_agg(format('alter function %1$s security invoker reset all; grant execute on function %1$s to public', p.oid::regprocedure), '; ')
		from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.proname ~ '^(search_upkeep|embedding_windows)_'`).Scan(&change))
	for _, table := range []string{"search_upkeep_marks", "search_upkeep_mark_texts", "search_upkeep_state", "search_upkeep_window_ages"} {
		change += "; alter table " + table + " disable row level security; grant select, insert, update, delete on " + table + " to dispatch_app"
	}
	return change + ";"
}

const (
	hideTheIssueAlone = `alter table artifacts disable row level security; alter table artifact_versions disable row level security;`
	hideTheState      = `alter table search_upkeep_state enable row level security;
		drop policy if exists dispatch_row_security on search_upkeep_state; drop policy if exists dispatch_other_roles on search_upkeep_state;`
	hideTheDocuments = `alter table artifacts enable row level security;
		drop policy if exists dispatch_row_security on artifacts; drop policy if exists dispatch_other_roles on artifacts;`
	hideTheVectors = `alter table embeddings enable row level security;
		drop policy if exists dispatch_row_security on embeddings; drop policy if exists dispatch_other_roles on embeddings;`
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
		if _, err := storetest.ConnOf(tx).Exec(writer, statement); err != nil {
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
			name:  "a new version of the primary document of a hidden issue",
			hides: hideTheIssueAlone,
			write: `insert into artifact_versions (id, artifact_id, number, markdown) values
				('e0000000-0000-4000-8000-000000000003', 'd0000000-0000-4000-8000-000000000002', 2, 'New text.')`,
			want:    []string{"+ count document_version items=1", "+ issue_text issue HIDDEN-1 title=Hidden version=e0000000-0000-4000-8000-000000000003/2"},
			control: []string{"+ count document_version items=1", "+ issue_text issue HIDDEN-1"},
		},
		{
			name:    "the deletion of the versions of a hidden issue's document",
			hides:   hideTheIssueAlone,
			write:   `delete from artifact_versions where artifact_id = 'd0000000-0000-4000-8000-000000000002'`,
			want:    []string{"+ count document_version items=-1", "+ issue_text issue HIDDEN-1 title=Hidden"},
			control: []string{"+ count document_version items=-1", "+ issue_text issue HIDDEN-1"},
		},
		{
			name:  "the move of a primary document to a hidden issue",
			hides: hideTheIssueAlone,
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
				{"control: the request's write, with functions that have their caller's rights", store.RequestRole, upkeepWithItsCallersRights(t, f.Pool) + row.hides, row.control},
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
		name    string
		change  func(*testing.T, *store.Pool) string
		counted bool
	}{{"as released", nil, true}, {"control: with its caller's rights", upkeepWithItsCallersRights, false}} {
		t.Run(rights.name, func(t *testing.T) {
			t.Parallel()
			f, w, request, writer := openRequestWriter(t)
			if rights.change != nil {
				exec(t, f.Pool, rights.change(t, f.Pool))
			}
			for _, statement := range []string{hideTheIssueAlone, hideTheState, hideTheDocuments, hideTheVectors} {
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

func TestTheCoverageReportAnswersARequestAsTheTablesOwner(t *testing.T) {
	t.Parallel()
	f, _, request, _ := openRequestWriter(t)
	requests := f.Store.RequestStore(request)
	reader := store.WithViewer(t.Context(), store.Viewer{Person: "reader@example.com", Sees: []string{"SEEN"}, Open: true})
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
	exec(t, f.Pool, `revoke execute on function search_upkeep_kept_triggers_stand() from dispatch_app`)
	declared := store.WithOwnerRules(reader, "GET /api/v2/search-coverage", []store.OwnerRule{store.OwnerReadsSearchCoverage})
	answered, err := embedqueue.Coverage(declared, requests, "")
	if err != nil {
		t.Fatalf("the report to a request: %v", err)
	}
	if got, want := counts(answered), counts(owners); got != want {
		t.Errorf("the report to a request counts %v (items, current, lacking, failed), want the owner's %v", got, want)
	}
	for _, read := range []string{`select count(*) from search_upkeep_counts`, `select count(*) from search_upkeep_issues`, `select * from search_upkeep_issue_classes(null)`,
		`select count(*) from search_upkeep_marks`, `select count(*) from search_upkeep_mark_texts`, `select count(*) from search_upkeep_window_ages`} {
		t.Run("control: the request's own rights refuse "+read, func(t *testing.T) {
			err := pgx.BeginFunc(reader, request, func(tx pgx.Tx) error {
				_, err := tx.Exec(reader, read)
				return err
			})
			if err == nil || !strings.Contains(err.Error(), "permission denied") {
				t.Errorf("%s on the request's own rights answers %v, want permission denied", read, err)
			}
		})
	}
	t.Run("control: a route that does not declare the rule", func(t *testing.T) {
		undeclared := store.WithOwnerRules(reader, "GET /api/v2/search-results", nil)
		if _, err := embedqueue.Coverage(undeclared, requests, ""); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("the report under a route without %q answers %v, want %v", store.OwnerReadsSearchCoverage, err, store.ErrOwnerRuleNotDeclared)
		}
	})
}

// TestNoRequestReadsTheTablesThatOnlyTheWritesOfSearchKeep: search_term_queue holds the former words of a hidden issue,
// which an earlier release queued. A change of that issue leaves a mark of its title in search_upkeep_marks, and the text
// of its removed document in search_upkeep_mark_texts; an age of a hidden window stands in search_upkeep_window_ages, and search_upkeep_state says
// how far the upkeep is. Only functions that run as the tables' owner and the server's own workers use these tables, so a
// request of a limited member or of an agent who sees only SEEN is refused each of them, whatever it asks.
func TestNoRequestReadsTheTablesThatOnlyTheWritesOfSearchKeep(t *testing.T) {
	t.Parallel()
	f, _, request, _ := openRequestWriter(t)
	exec(t, f.Pool, `update issues set title = 'New title' where key = 'HIDDEN-1'`)
	exec(t, f.Pool, `insert into search_term_queue (kind, issue_key, old_search) values ('issue', 'HIDDEN-1', to_tsvector('english', 'Former title'))`)
	exec(t, f.Pool, `delete from artifact_versions where artifact_id = 'd0000000-0000-4000-8000-000000000002'`)
	exec(t, f.Pool, `insert into search_upkeep_window_ages (kind, id, model, written_at) values ('comment_block', 'comment/hidden#b1', 'test-model', now())`)
	planted := map[string]string{
		"search_term_queue":         `select count(*) from search_term_queue where issue_key = 'HIDDEN-1'`,
		"search_upkeep_marks":       `select count(*) from search_upkeep_marks where source = 'issue_text' and key = 'HIDDEN-1'`,
		"search_upkeep_mark_texts":  `select count(*) from search_upkeep_mark_texts t join search_upkeep_marks m on m.id = t.mark_id where m.key = 'HIDDEN-1'`,
		"search_upkeep_window_ages": `select count(*) from search_upkeep_window_ages where id = 'comment/hidden#b1'`,
		"search_upkeep_state":       `select count(*) from search_upkeep_state`,
	}
	for table, read := range planted {
		if number(t, f, read) == 0 {
			t.Fatalf("%s holds no planted row, so a refusal of it proves nothing", table)
		}
	}
	for name, viewer := range map[string]store.Viewer{
		"a limited member": {Person: "limited@example.com", Sees: []string{"SEEN"}},
		"an agent":         {Session: "agent-of-seen", Sees: []string{"SEEN"}},
	} {
		for table, read := range planted {
			t.Run(name+"/"+table, func(t *testing.T) {
				reader := store.WithViewer(t.Context(), viewer)
				var count int
				err := pgx.BeginFunc(reader, request, func(tx pgx.Tx) error {
					return tx.QueryRow(reader, read).Scan(&count)
				})
				if err == nil || !strings.Contains(err.Error(), "permission denied") {
					t.Errorf("%s reads %s and counts %d of its planted rows (%v), want permission denied", name, table, count, err)
				}
			})
		}
	}
}
