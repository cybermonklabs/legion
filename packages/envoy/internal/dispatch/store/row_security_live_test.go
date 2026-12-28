package store

import (
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

var updateLiveRowSecurity = flag.String("update-live-row-security", "", "Write fixed live row-security migration SQL to this path")
var livePrefixControlMigration = flag.String("live-prefix-control-migration", "", "Use this live migration file for the committed-prefix control")

func TestLiveRowSecurityMigrationRenders(t *testing.T) {
	migrations, err := RowSecurityLiveMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if *updateLiveRowSecurity != "" {
		rendered, err := RowSecurityLiveSQL()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(*updateLiveRowSecurity, []byte(rendered), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, migration := range migrations {
		path := "migrations/" + migration.Name + ".up.sql"
		held, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(held) != migration.Up {
			t.Fatalf("%s differs from the canonical live renderer", path)
		}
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
	changeRow(t, database, `update projects set visibility = 'private' where key = 'SOURCE'`)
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
		{"", []int64{}, "HOME-1"},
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
	for _, project := range []string{"HOME", "DOC"} {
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
	changeRow(t, database, `update outbox_role_undelivered_notes set keeps = keeps + 1 where event_id = $1`, event)
	const attached = "91919191-9191-4191-8191-919191919191"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch"}', 'undelivered retry notice', 'reviewer', array[$2::bigint])`, attached, event)
	changeRow(t, database, `update outbox_role_undelivered_notes set message_id = $1::uuid, posted_at = now() where event_id = $2`, attached, event)
	var home string
	var copied, msgTargets []string
	if err := database.Pool.QueryRow(ctx, `select project_key, target_project_keys from outbox_role_undelivered_notes where event_id = $1`, event).Scan(&home, &copied); err != nil || home != "HOME" || !slices.Equal(copied, []string{"DOC", "HOME"}) {
		t.Fatalf("after retry and message attach note home=%s targets=%v (%v), want HOME [DOC HOME]", home, copied, err)
	}
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from messages where id = $1::uuid`, attached).Scan(&msgTargets); err != nil || !slices.Equal(msgTargets, []string{"DOC", "HOME"}) {
		t.Fatalf("attached undelivered message targets=%v (%v), want [DOC HOME]", msgTargets, err)
	}
}

func TestLiveMigrationPreservesEarlierChildrenOnIssueMove(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, 20261225224902)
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
	if err := migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
		return candidate > 20261225224902
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update key_fill_control set paused = false`)
	fillRowSecurityKeys(t, database)
	for _, phase := range []string{"after_migration", "after_write"} {
		if phase == "after_write" {
			changeRow(t, database, `update messages set body = body || ' updated' where issue_key = 'HOME-1'`)
			changeRow(t, database, `update issue_external_links set url = url || '/v2' where issue_key = 'HOME-1'`)
			changeRow(t, database, `update issue_task_progress_rules set counted_version = 2 where issue_key = 'HOME-1'`)
			changeRow(t, database, `update outbox_role_undelivered_notes set keeps = keeps + 1 where event_id = $1`, event)
		}
		for _, check := range []struct {
			name, query, initial, afterWrite string
		}{
			{"messages", `select project_key from messages where issue_key = 'HOME-1'`, "HOME", "HOME"},
			{"issue_external_links", `select project_key from issue_external_links where issue_key = 'HOME-1'`, "HOME", "HOME"},
			{"issue_role_holders legacy", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'implementer'`, "HOME:legacy-worker", "HOME:legacy-worker"},
			{"issue_role_holders modern", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'reviewer'`, "HOME:modern-worker", "HOME:modern-worker"},
			{"issue_role_session_holders legacy", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'legacy-worker'`, "HOME::false:false", "HOME::false:false"},
			{"issue_role_session_holders modern", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'modern-worker'`, "HOME:modern-claim:true:true", "HOME:modern-claim:true:true"},
			{"issue_task_progress_rules", `select project_key || ':' || counted_version::text || ':' || rule from issue_task_progress_rules where issue_key = 'HOME-1'`, "HOME:1:paragraph-task-markers-v1", "HOME:2:paragraph-task-markers-v1"},
			{"issue_facts", `select project_key || ':' || target_project_keys::text from issue_facts where issue_key = 'HOME-1'`, "OTHER:{HOME,ROOT}", "OTHER:{HOME,ROOT}"},
			{"issue_filings", `select project_key || ':' || target_project_keys::text from issue_filings where issue_key = 'HOME-1'`, "OTHER:{HOME,OTHER,ROOT}", "OTHER:{HOME,OTHER,ROOT}"},
			{"issue_links target", `select project_key || ':' || target_project_key from issue_links where issue_key = 'OTHER-2' and target_key = 'HOME-1'`, "OTHER:HOME", "OTHER:HOME"},
			{"issue_links owner", `select project_key || ':' || target_project_key from issue_links where issue_key = 'HOME-1' and target_key = 'ROOT-3'`, "HOME:ROOT", "HOME:ROOT"},
			{"issue_resolved", `select project_key from issue_resolved where issue_key = 'HOME-1'`, "HOME", "HOME"},
			{"graph_nodes", `select subject_project from graph_nodes where kind = 'issue' and id = 'HOME-1'`, "HOME", "HOME"},
			{"outbox_role_undelivered_notes", `select project_key from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "HOME", "HOME"},
			{"outbox_role_undelivered_notes copied source", `select target_project_keys::text || ':' || copied_project_keys::text from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "{HOME}:{HOME}", "{HOME}:{HOME}"},
		} {
			want := check.initial
			if phase == "after_write" {
				want = check.afterWrite
			}
			var got string
			if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil || got != want {
				t.Errorf("%s %s = %q (%v), want %q", check.name, phase, got, err, want)
			}
		}
	}
}

func TestLiveMigrationPrefixesPreserveQueuedProtectionAndMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261225210000)
	for _, project := range []string{"PREFIXA", "PREFIXB", "PREFIXC", "COPY"} {
		changeRow(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'carol')`, project)
	}
	const document = "93000000-0000-4000-8000-000000000001"
	const ask = "93000000-0000-4000-8000-000000000002"
	const comment = "93000000-0000-4000-8000-000000000003"
	const message = "93000000-0000-4000-8000-000000000004"
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('PREFIXA-1', 'PREFIXA', 1, 'Prefix queue', 'U', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'prefix-conversation', 'prefix.md', 'Prefix', 'doc', '{"kind":"user","id":"carol"}')`, document)
	versions := 0
	upload := func(t *testing.T, credentialProject string) {
		t.Helper()
		versions++
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_project', $1, true),
				set_config('dispatch.viewer_person', 'carol', true), set_config('dispatch.viewer_sees', 'PREFIXA,PREFIXB', true)`, credentialProject); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1, $2, 'prefix document', '[{"kind":"user","id":"carol"}]')`, document, versions)
			return err
		})
		if err != nil {
			t.Fatalf("upload the file again with a credential of %s: %v", credentialProject, err)
		}
	}
	upload(t, "PREFIXA")
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix question?')`, ask)
	changeRow(t, database, `insert into comments (id, issue_key, author, body, copied_project_keys)
		values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix comment', '{COPY}')`, comment)
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix message')`, message)
	queueRows := func(t *testing.T, after int64) []int64 {
		t.Helper()
		var ids []int64
		var kinds string
		if err := database.Pool.QueryRow(ctx, `select array_agg(id order by id), string_agg(kind, ',' order by kind)
			from search_term_queue where id > $1`, after).Scan(&ids, &kinds); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 5 || kinds != "ask,comment,document,issue,message" {
			t.Fatalf("writer triggers queued ids=%v kinds=%q, want one row of each searchable kind", ids, kinds)
		}
		return ids
	}
	legacy := queueRows(t, 0)
	queueIdentity := func(t *testing.T, ids []int64, protection bool) string {
		t.Helper()
		expression := `jsonb_build_array(id, xid::text, kind, issue_key, artifact_id, item_id, old_search::text)`
		if protection {
			expression = "to_jsonb(q)"
		}
		var held string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(`+expression+` order by id)::text
			from search_term_queue q where id = any($1::bigint[])`, ids).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	legacyIdentity := queueIdentity(t, legacy, false)
	markSequence := func(t *testing.T) int64 {
		t.Helper()
		var sequence int64
		if err := database.Pool.QueryRow(ctx, `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	sequence := markSequence(t)
	readable := func(t *testing.T, ids []int64, person, projects string, open bool) int {
		t.Helper()
		var count int
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true),
				set_config('dispatch.viewer_sees', $2, true), set_config('dispatch.viewer_open', $3, true),
				set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_session', '', true)`,
				person, projects, fmt.Sprint(open)); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select count(*) from search_term_queue where id = any($1::bigint[])`, ids).Scan(&count)
		})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	checkQueue := func(t *testing.T, ids []int64, docProject, reader string, retained bool) {
		t.Helper()
		var rows, placed int
		var gotReader *string
		if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where (kind = 'document' and project_key = $2) or (kind <> 'document' and project_key = 'PREFIXA'))
			from search_term_queue where id = any($1::bigint[])`, ids, docProject).Scan(&rows, &placed); err != nil {
			t.Fatal(err)
		}
		if rows != 5 || placed != 5 {
			t.Errorf("queued rows=%d placed (doc=%s, issue=PREFIXA)=%d, want 5/5", rows, docProject, placed)
		}
		if err := database.Pool.QueryRow(ctx, `select reader_person from search_term_queue
			where id = any($1::bigint[]) and kind = 'comment'`, ids).Scan(&gotReader); err != nil {
			t.Fatal(err)
		}
		if gotReader == nil || *gotReader != reader {
			t.Errorf("queued comment reader=%v, want %s", gotReader, reader)
		}
		if retained {
			var targets []string
			if err := database.Pool.QueryRow(ctx, `select target_project_keys from search_term_queue
				where id = any($1::bigint[]) and kind = 'comment'`, ids).Scan(&targets); err != nil || !slices.Equal(targets, []string{"COPY"}) {
				t.Errorf("retained queued targets=%v (%v), want [COPY]", targets, err)
			}
		}
		for _, viewer := range []struct {
			person, projects string
			open             bool
			want             int
		}{
			{reader, "PREFIXA," + docProject + ",COPY", false, 5},
			{reader, "COPY", false, 0},
			{"nobody", "PREFIXA," + docProject + ",COPY", true, 4},
			{"", "", false, 0},
			{reader, "PREFIXA,PREFIXB,PREFIXC,COPY", true, 5},
		} {
			if count := readable(t, ids, viewer.person, viewer.projects, viewer.open); count != viewer.want {
				t.Errorf("queue viewer=%q projects=%q open=%t read %d, want %d", viewer.person, viewer.projects, viewer.open, count, viewer.want)
			}
		}
	}
	checkWords := func(t *testing.T, ids []int64, project, before string) {
		t.Helper()
		var words []int64
		if err := database.Pool.QueryRow(ctx, `select array_agg(id) from search_term_queue
			where id = any($1::bigint[]) and kind = 'document' and project_key = $2`, ids, project).Scan(&words); err != nil || len(words) != 1 {
			t.Fatalf("queued rows of the file's words in %s = %v (%v), want one", project, words, err)
		}
		for _, viewer := range []struct {
			projects string
			open     bool
			want     int
		}{{project, false, 1}, {before, false, 0}, {before, true, 0}, {"PREFIXA,PREFIXB", true, 1}} {
			if count := readable(t, words, "nobody", viewer.projects, viewer.open); count != viewer.want {
				t.Errorf("a viewer of %s (open=%t) reads %d rows of the file's words, want %d", viewer.projects, viewer.open, count, viewer.want)
			}
		}
	}
	checkMark := func(t *testing.T, reader string) {
		t.Helper()
		retainedMarkWant(t, database, comment, "PREFIXA-1", "PREFIXA", []string{"COPY"}, reader)
		retainedMarkRead(t, database, comment, "PREFIXA,COPY", reader, false, 1)
		retainedMarkRead(t, database, comment, "PREFIXA", reader, false, 0)
		retainedMarkRead(t, database, comment, "COPY", reader, false, 0)
		retainedMarkRead(t, database, comment, "PREFIXA,COPY", "nobody", true, 0)
		if got := markSequence(t); got != sequence {
			t.Errorf("protection-only maintenance changed mark sequence %d -> %d", sequence, got)
		}
	}
	move := func(t *testing.T, reader string) {
		t.Helper()
		changeRow(t, database, `update comments set reader_person = $1 where id = $2`, reader, comment)
	}
	previous := 20261225210000
	for index, version := range []int{20261225210000, 20261225225141, 20261226000501, 20261226000502} {
		migrated := false
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			files, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", version))
			if err != nil || len(files) != 1 {
				t.Fatalf("required committed stage %d has files=%v (%v)", version, files, err)
			}
			if version > previous {
				set := migrationSubset(t, migrationFiles, func(candidate int) bool {
					return candidate > previous && candidate <= version
				})
				if version == 20261225225141 && *livePrefixControlMigration != "" {
					old, err := os.ReadFile(*livePrefixControlMigration)
					if err != nil {
						t.Fatal(err)
					}
					set["migrations/20261225225000_live_undelivered_source_protection.up.sql"] = &fstest.MapFile{Data: old}
				}
				if err := database.migrate(ctx, set); err != nil {
					t.Fatal(err)
				}
			}
			migrated = true
			project, before, reader := "PREFIXB", "PREFIXA", "carol"
			if index%2 != 0 {
				project, before, reader = "PREFIXA", "PREFIXB", "dave"
			}
			t.Run("a conversation file's version of another project", func(t *testing.T) {
				upload(t, project)
				changeRow(t, database, `delete from search_term_queue where id > $1`, legacy[len(legacy)-1])
				checkWords(t, legacy, project, before)
				if got := queueIdentity(t, legacy, false); got != legacyIdentity {
					t.Errorf("the new version changed queued identities or vectors\nbefore: %s\nafter: %s", legacyIdentity, got)
				}
			})
			t.Run("a comment that gets a reader", func(t *testing.T) {
				move(t, reader)
				checkQueue(t, legacy, project, reader, false)
				checkMark(t, reader)
				if got := queueIdentity(t, legacy, false); got != legacyIdentity {
					t.Errorf("protection-only maintenance changed queued identities or vectors\nbefore: %s\nafter: %s", legacyIdentity, got)
				}
			})
		})
		if !migrated {
			return
		}
		previous = version
	}
	if err := migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
		return candidate > previous && candidate <= 20261226000503
	}); err != nil {
		t.Fatal(err)
	}
	// The file and the comment have changed since they were queued, so nothing says what their queued words were part of.
	unchanged := []string{"ask", "issue", "message"}
	var changed int64
	if err := database.Pool.QueryRow(ctx, searchTermQueueFillStatementSQL(), "(0,0)", "(4294967295,0)").Scan(&changed); err != nil || int(changed) != len(unchanged) {
		t.Fatalf("the fill of the legacy rows changed %d (%v), want the %d whose source is unchanged", changed, err, len(unchanged))
	}
	checkLegacy := func(t *testing.T) {
		t.Helper()
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "search_term_queue")
		if err != nil {
			t.Fatal(err)
		}
		for _, known := range []bool{true, false} {
			var sources, complete int
			if err := database.Pool.QueryRow(ctx, `select
				count(*) filter (where exists (select from search_term_queue_sources s where s.id = t.id)),
				count(*) filter (where (`+metadata.Complete+`) is true)
				from search_term_queue t where id = any($1::bigint[]) and (kind = any($2::text[])) = $3`,
				legacy, unchanged, known).Scan(&sources, &complete); err != nil {
				t.Fatal(err)
			}
			want := 0
			if known {
				want = len(unchanged)
			}
			if sources != want || complete != want {
				t.Errorf("legacy rows with an unchanged source (%t) have sources=%d complete=%d, want %d/%d", known, sources, complete, want, want)
			}
		}
	}
	checkLegacy(t)
	changeRow(t, database, `update comments set reader_person = 'carol' where id = $1`, comment)
	var last int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from search_term_queue`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update issues set title = title || ' retained' where key = 'PREFIXA-1'`)
	changeRow(t, database, `update asks set question = question || ' retained' where id = $1`, ask)
	changeRow(t, database, `update comments set body = body || ' retained' where id = $1`, comment)
	changeRow(t, database, `update messages set body = body || ' retained' where id = $1`, message)
	changeRow(t, database, `update document_search set search = to_tsvector('simple', 'retained document') where artifact_id = $1`, document)
	retained := queueRows(t, last)
	sequence = markSequence(t)
	captured := queueIdentity(t, retained, true)
	var sources int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_term_queue_sources where id = any($1::bigint[])`, retained).Scan(&sources); err != nil || sources != 5 {
		t.Fatalf("real retained writers captured %d queue sources (%v), want 5", sources, err)
	}
	for _, stage := range []struct {
		version int
		reader  string
	}{
		{20261226000503, "dave"},
	} {
		if !t.Run(fmt.Sprint(stage.version), func(t *testing.T) {
			files, err := fs.Glob(migrationFiles, fmt.Sprintf("migrations/%d_*.up.sql", stage.version))
			if err != nil || len(files) != 1 {
				t.Fatalf("required committed stage %d has files=%v (%v)", stage.version, files, err)
			}
			if stage.version > 20261226000503 {
				if err := migrateSubset(t, ctx, database, migrationFiles, func(candidate int) bool {
					return candidate > 20261226000503 && candidate <= stage.version
				}); err != nil {
					t.Fatal(err)
				}
			}
			upload(t, "PREFIXB")
			move(t, stage.reader)
			checkQueue(t, retained, "PREFIXA", "carol", true)
			checkMark(t, stage.reader)
			checkLegacy(t)
			if got := queueIdentity(t, retained, true); got != captured {
				t.Errorf("later protection changes replaced a retained queue capture\nbefore: %s\nafter: %s", captured, got)
			}
			if _, err := database.Pool.Exec(ctx, `update search_term_queue set old_search = to_tsvector('simple', 'forged')
				where id = $1`, retained[0]); !ReadSQLState(err).Is("23514") {
				t.Errorf("retained identity update returned %v, want SQLSTATE 23514", err)
			}
		}) {
			return
		}
	}
}
