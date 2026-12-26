package store

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

var updateLiveRowSecurity = flag.String("update-live-row-security", "", "Write fixed live row-security migration SQL to this path")

func TestLiveRowSecurityMigrationRenders(t *testing.T) {
	rendered, err := RowSecurityLiveSQL()
	if err != nil {
		t.Fatal(err)
	}
	if *updateLiveRowSecurity != "" {
		if err := os.WriteFile(*updateLiveRowSecurity, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	const path = "migrations/20261225225000_live_undelivered_source_protection.up.sql"
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(held) != rendered {
		t.Fatal("fixed live row-security migration differs from the canonical renderer")
	}
}

func seedLiveNote(t *testing.T, database *Store) int64 {
	t.Helper()
	for _, project := range []string{"HOME", "SOURCE", "MOVED"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	var event int64
	if err := database.Pool.QueryRow(context.Background(), `insert into events (issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_reader_people)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1, '{SOURCE}', '{carol}') returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, event)
	return event
}

func TestLiveUndeliveredCopiesRequireEverySourceAndReader(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	event := seedLiveNote(t, database)
	const message = "50505050-5050-4050-8050-505050505050"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch"}', 'undelivered count and reference', 'reviewer', array[$2::bigint])`, message, event)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, message)
	for _, row := range []struct {
		person, projects string
		want             int
	}{
		{"carol", "HOME,SOURCE", 1},
		{"carol", "HOME", 0},
		{"dave", "HOME,SOURCE", 0},
	} {
		err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(context.Background(), `select set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_sees', $2, true)`, row.person, row.projects); err != nil {
				return err
			}
			for _, statement := range []string{
				`select count(*) from outbox_role_undelivered_notes`,
				`select count(*) from messages where id = '` + message + `'`,
				`select count(*) from message_deliveries where message_id = '` + message + `'`,
			} {
				var count int
				if err := tx.QueryRow(context.Background(), statement).Scan(&count); err != nil {
					return err
				}
				if count != row.want {
					t.Errorf("%s sees=%s: %s returned %d, want %d", row.person, row.projects, statement, count, row.want)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveUndeliveredMessageRejectsPartialAndCrossIssueSources(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	event := seedLiveNote(t, database)
	plant(t, database, "issues", map[string]any{"key": "HOME-2", "project_key": "HOME", "number": 2})
	for _, row := range []struct {
		role  any
		ids   any
		issue string
	}{
		{nil, []int64{event}, "HOME-1"},
		{"reviewer", nil, "HOME-1"},
		{"reviewer", []int64{}, "HOME-1"},
		{"reviewer", []int64{event, event}, "HOME-1"},
		{"reviewer", []int64{event, event + 1000000}, "HOME-1"},
		{"reviewer", []int64{event}, "HOME-2"},
		{"other-role", []int64{event}, "HOME-1"},
	} {
		if _, err := database.Pool.Exec(context.Background(), `insert into messages (issue_key, author, body, undelivered_role, undelivered_event_ids)
			values ($1, '{"kind":"system","id":"dispatch"}', 'invalid source', $2, $3)`, row.issue, row.role, row.ids); err == nil {
			t.Errorf("accepted role=%v ids=%v issue=%s", row.role, row.ids, row.issue)
		}
	}
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('HOME-1', '{"kind":"user","id":"carol"}', 'ordinary positive control')`)
}

func TestLiveRoleUndeliveredEventProtectsSourceBeforeNoteExists(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	event := seedLiveNote(t, database)
	changeRow(t, database, `delete from outbox_role_undelivered_notes where event_id = $1`, event)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'role.undelivered', '{"kind":"system","id":"dispatch"}', jsonb_build_object('event_id', $1::bigint, 'role', 'reviewer'), false, 2)`, event)
	var projects []string
	var reader *string
	if err := database.Pool.QueryRow(context.Background(), `select target_project_keys, reader_person from events where type = 'role.undelivered'`).Scan(&projects, &reader); err != nil || !slices.Equal(projects, []string{"HOME", "SOURCE"}) || reader == nil || *reader != "carol" {
		t.Fatalf("source copy projects=%v reader=%v (%v), want [HOME SOURCE] carol", projects, reader, err)
	}
}

func TestLiveUndeliveredNoteKeepsDocumentAndSourceProtectionAcrossMoves(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"HOME", "DOC", "MOVED"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	plant(t, database, "issues", map[string]any{"key": "HOME-1", "project_key": "HOME"})
	const doc = "90909090-9090-4090-8090-909090909090"
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'DOC', 'doc', 'Doc', 'doc', '{"kind":"user","id":"carol"}')`, doc)
	var event int64
	if err := database.Pool.QueryRow(ctx, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'artifact.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1) returning id`, doc).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, artifact_id, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', $2, 'artifact.created', 1, 'expired', now())`, event, doc)
	changeRow(t, database, `update issues set project_key = 'MOVED' where key = 'HOME-1'`)
	changeRow(t, database, `update artifacts set project_key = 'MOVED' where id = $1`, doc)
	var home string
	var copied []string
	if err := database.Pool.QueryRow(ctx, `select project_key, target_project_keys from outbox_role_undelivered_notes where event_id = $1`, event).Scan(&home, &copied); err != nil || home != "MOVED" || !slices.Equal(copied, []string{"DOC", "HOME"}) {
		t.Fatalf("after move note home=%s targets=%v (%v), want MOVED [DOC HOME]", home, copied, err)
	}
}

func TestLiveMigrationPreservesEarlierChildrenOnIssueMove(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	for _, project := range []string{"HOME", "MOVED", "OTHER", "ROOT"} {
		changeRow(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'carol')`, project)
	}
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('HOME-1', 'HOME', 1, 'Move target', '00000000000000000001', '{"kind":"user","id":"carol"}'),
		       ('OTHER-2', 'OTHER', 2, 'Link source and filer', '00000000000000000002', '{"kind":"user","id":"carol"}'),
		       ('ROOT-3', 'ROOT', 3, 'Fact and filing root', '00000000000000000003', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into messages (issue_key, author, body) values ('HOME-1', '{"kind":"user","id":"carol"}', 'content child')`)
	changeRow(t, database, `insert into issue_external_links (issue_key, url, kind) values ('HOME-1', 'https://example.test/pull/1', 'url')`)
	if err := contentIssueRequest(ctx, database, "HOME", func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into issue_role_holders (issue_key, role, session) values ('HOME-1', 'implementer', 'legacy-worker')`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `with published as (
			insert into issue_role_session_holders (issue_key, role, session, claim, works_step, daemon_proven)
			values ('HOME-1', 'reviewer', 'modern-worker', 'modern-claim', true, true)
		) insert into issue_role_holders (issue_key, role, session) values ('HOME-1', 'reviewer', 'modern-worker')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into issue_task_progress_rules (issue_key, counted_version, rule) values ('HOME-1', 1, 'paragraph-task-markers-v1')`)
	changeRow(t, database, `insert into issue_facts (project_key, issue_key, root_key) values ('OTHER', 'HOME-1', 'ROOT-3')`)
	changeRow(t, database, `insert into issue_filings (project_key, issue_key, filed_at, filer_role, filer_issue, class, root_key)
		values ('OTHER', 'HOME-1', '2026-01-02', 'implementer', 'OTHER-2', 'out_of_tree', 'ROOT-3')`)
	changeRow(t, database, `insert into issue_links (issue_key, kind, target_key)
		values ('OTHER-2', 'blocked_by', 'HOME-1'), ('HOME-1', 'blocked_by', 'ROOT-3')`)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('issue', 'HOME-1', 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"carol"}', 0)`)
	var event int64
	if err := database.Pool.QueryRow(ctx, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1) returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, event)
	for _, phase := range []string{"before", "after"} {
		if phase == "after" {
			changeRow(t, database, `update issues set project_key = 'MOVED' where key = 'HOME-1'`)
		}
		for _, check := range []struct {
			name, query, before, after string
		}{
			{"messages", `select project_key from messages where body = 'content child'`, "HOME", "MOVED"},
			{"issue_external_links", `select project_key from issue_external_links where issue_key = 'HOME-1'`, "HOME", "MOVED"},
			{"issue_role_holders legacy", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'implementer'`, "HOME:legacy-worker", "MOVED:legacy-worker"},
			{"issue_role_holders modern", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'reviewer'`, "HOME:modern-worker", "MOVED:modern-worker"},
			{"issue_role_session_holders legacy", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'legacy-worker'`, "HOME::false:false", "MOVED::false:false"},
			{"issue_role_session_holders modern", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'modern-worker'`, "HOME:modern-claim:true:true", "MOVED:modern-claim:true:true"},
			{"issue_task_progress_rules", `select project_key || ':' || counted_version::text || ':' || rule from issue_task_progress_rules where issue_key = 'HOME-1'`, "HOME:1:paragraph-task-markers-v1", "MOVED:1:paragraph-task-markers-v1"},
			{"issue_facts", `select project_key || ':' || target_project_keys::text from issue_facts where issue_key = 'HOME-1'`, "OTHER:{HOME,ROOT}", "OTHER:{MOVED,ROOT}"},
			{"issue_filings", `select project_key || ':' || target_project_keys::text from issue_filings where issue_key = 'HOME-1'`, "OTHER:{HOME,OTHER,ROOT}", "OTHER:{MOVED,OTHER,ROOT}"},
			{"issue_links target", `select project_key || ':' || target_project_key from issue_links where issue_key = 'OTHER-2' and target_key = 'HOME-1'`, "OTHER:HOME", "OTHER:MOVED"},
			{"issue_links owner", `select project_key || ':' || target_project_key from issue_links where issue_key = 'HOME-1' and target_key = 'ROOT-3'`, "HOME:ROOT", "MOVED:ROOT"},
			{"issue_resolved", `select project_key from issue_resolved where issue_key = 'HOME-1'`, "HOME", "MOVED"},
			{"graph_nodes", `select subject_project from graph_nodes where kind = 'issue' and id = 'HOME-1'`, "HOME", "MOVED"},
			{"outbox_role_undelivered_notes", `select project_key from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "HOME", "MOVED"},
			{"outbox_role_undelivered_notes copied source", `select target_project_keys::text || ':' || copied_project_keys::text from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "{HOME}:{HOME}", "{HOME}:{HOME}"},
		} {
			want := check.before
			if phase == "after" {
				want = check.after
			}
			var got string
			if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil || got != want {
				t.Errorf("%s %s issue move = %q (%v), want %q", check.name, phase, got, err, want)
			}
		}
	}
}
