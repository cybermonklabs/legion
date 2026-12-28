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
		held, err := migrationFiles.ReadFile(path)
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
	if err := database.Pool.QueryRow(context.Background(), `insert into events (issue_key, type, actor, payload, notify, seq, copied_project_keys, copied_owner_required, copied_parties)
		values ('HOME-1', 'comment.created', '{"kind":"user","id":"carol"}', '{}', false, 1, '{SOURCE}', true, '{person:carol}') returning id`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', 'comment.created', 1, 'expired', now())`, event)
	return event
}

func TestLiveUndeliveredCopiesRequireEverySourceAndParty(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	plant(t, database, "projects", map[string]any{"key": "VAULT", "visibility": "private"})
	event := seedLiveNote(t, database)
	const message = "50505050-5050-4050-8050-505050505050"
	changeRow(t, database, `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1, 'HOME-1', '{"kind":"system","id":"dispatch"}', 'undelivered count and reference', 'reviewer', array[$2::bigint])`, message, event)
	changeRow(t, database, `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'recipient', 'sent')`, message)
	for _, row := range []struct {
		person, projects string
		open             bool
		want             int
	}{
		{"carol", "HOME,SOURCE", false, 1},
		{"carol", "HOME", false, 0},
		{"dave", "HOME,SOURCE", false, 0},
		{"dave", "HOME,SOURCE", true, 1},
		{"carol", "HOME", true, 0},
	} {
		err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(context.Background(), `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(context.Background(), `select set_config('dispatch.viewer_person', $1, true), set_config('dispatch.viewer_open', $3, true), set_config('dispatch.viewer_sees', $2, true)`, row.person, row.projects, fmt.Sprint(row.open)); err != nil {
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
					t.Errorf("%s sees=%s open=%t: %s returned %d, want %d", row.person, row.projects, row.open, statement, count, row.want)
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
	var projects, parties []string
	if err := database.Pool.QueryRow(context.Background(), `select target_project_keys, case when target_owner_required then target_parties end from events where type = 'role.undelivered'`).Scan(&projects, &parties); err != nil || !slices.Equal(projects, []string{"HOME", "SOURCE"}) || !slices.Equal(parties, []string{"person:carol"}) {
		t.Fatalf("source copy projects=%v parties=%v (%v), want [HOME SOURCE] [person:carol]", projects, parties, err)
	}
}

func TestLiveUndeliveredNoteKeepsDocumentAndSourceProtectionAfterDocumentMove(t *testing.T) {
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
	if err := database.Pool.QueryRow(ctx, `insert into events (issue_key, artifact_id, type, actor, payload, notify, seq)
		values ('HOME-1', $1, 'artifact.created', '{"kind":"user","id":"carol"}', '{}', false, 1) returning id`, doc).Scan(&event); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, artifact_id, event_type, keeps, reason, window_opened_at)
		values ($1, 'reviewer', 'HOME-1', $2, 'artifact.created', 1, 'expired', now())`, event, doc)
	changeRow(t, database, `update artifacts set project_key = 'MOVED' where id = $1`, doc)
	var home string
	var copied []string
	if err := database.Pool.QueryRow(ctx, `select project_key, target_project_keys from outbox_role_undelivered_notes where event_id = $1`, event).Scan(&home, &copied); err != nil || home != "HOME" || !slices.Equal(copied, []string{"DOC", "HOME"}) {
		t.Fatalf("after document move note home=%s targets=%v (%v), want HOME [DOC HOME]", home, copied, err)
	}
}

func TestLiveMigrationPreservesEarlierChildrenWithImmutableIssueProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	for _, project := range []string{"HOME", "OTHER", "ROOT"} {
		changeRow(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'carol')`, project)
	}
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('HOME-1', 'HOME', 1, 'Fixed home', '00000000000000000001', '{"kind":"user","id":"carol"}'),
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
	for _, check := range []struct {
		name, query, want string
	}{
		{"messages", `select project_key from messages where body = 'content child'`, "HOME"},
		{"issue_external_links", `select project_key from issue_external_links where issue_key = 'HOME-1'`, "HOME"},
		{"issue_role_holders legacy", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'implementer'`, "HOME:legacy-worker"},
		{"issue_role_holders modern", `select project_key || ':' || session from issue_role_holders where issue_key = 'HOME-1' and role = 'reviewer'`, "HOME:modern-worker"},
		{"issue_role_session_holders legacy", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'legacy-worker'`, "HOME::false:false"},
		{"issue_role_session_holders modern", `select project_key || ':' || claim || ':' || works_step::text || ':' || daemon_proven::text from issue_role_session_holders where issue_key = 'HOME-1' and session = 'modern-worker'`, "HOME:modern-claim:true:true"},
		{"issue_task_progress_rules", `select project_key || ':' || counted_version::text || ':' || rule from issue_task_progress_rules where issue_key = 'HOME-1'`, "HOME:1:paragraph-task-markers-v1"},
		{"issue_facts", `select project_key || ':' || target_project_keys::text from issue_facts where issue_key = 'HOME-1'`, "OTHER:{HOME,ROOT}"},
		{"issue_filings", `select project_key || ':' || target_project_keys::text from issue_filings where issue_key = 'HOME-1'`, "OTHER:{HOME,OTHER,ROOT}"},
		{"issue_links target", `select project_key || ':' || target_project_key from issue_links where issue_key = 'OTHER-2' and target_key = 'HOME-1'`, "OTHER:HOME"},
		{"issue_links owner", `select project_key || ':' || target_project_key from issue_links where issue_key = 'HOME-1' and target_key = 'ROOT-3'`, "HOME:ROOT"},
		{"issue_resolved", `select project_key from issue_resolved where issue_key = 'HOME-1'`, "HOME"},
		{"graph_nodes", `select subject_project from graph_nodes where kind = 'issue' and id = 'HOME-1'`, "HOME"},
		{"outbox_role_undelivered_notes", `select project_key from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "HOME"},
		{"outbox_role_undelivered_notes copied source", `select target_project_keys::text || ':' || copied_project_keys::text from outbox_role_undelivered_notes where event_id = ` + fmt.Sprint(event), "{HOME}:{HOME}"},
	} {
		var got string
		if err := database.Pool.QueryRow(ctx, check.query).Scan(&got); err != nil || got != check.want {
			t.Errorf("%s = %q (%v), want %q", check.name, got, err, check.want)
		}
	}
}

func TestLiveMigrationPrefixesPreserveQueuedProtectionAndMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, 20261225210000)
	for _, project := range []string{"PREFIXA", "PREFIXB"} {
		changeRow(t, database, `insert into projects (key, name, default_assignee) values ($1, $1, 'carol')`, project)
	}
	const document = "93000000-0000-4000-8000-000000000001"
	const ask = "93000000-0000-4000-8000-000000000002"
	const comment = "93000000-0000-4000-8000-000000000003"
	const message = "93000000-0000-4000-8000-000000000004"
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		values ('PREFIXA-1', 'PREFIXA', 1, 'Prefix queue', 'U', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'PREFIXA', 'prefix.md', 'Prefix', 'doc', '{"kind":"user","id":"carol"}')`, document)
	changeRow(t, database, `insert into document_search (artifact_id, number, created_at, search)
		values ($1, 1, now(), to_tsvector('simple', 'prefix document'))`, document)
	changeRow(t, database, `insert into asks (id, issue_key, author, question)
		values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix question?')`, ask)
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'PREFIXA-1', '{"kind":"user","id":"carol"}', 'Prefix comment')`, comment)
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
	queueIdentity := func(t *testing.T, ids []int64) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(ctx, `select jsonb_agg(jsonb_build_array(id, xid::text, kind, issue_key, artifact_id, item_id,
				old_search::text, project_key, owner, parties) order by id)::text
			from search_term_queue where id = any($1::bigint[])`, ids).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	markSequence := func(t *testing.T) int64 {
		t.Helper()
		var sequence int64
		if err := database.Pool.QueryRow(ctx, `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	checkReads := func(t *testing.T, ids []int64) {
		t.Helper()
		for _, viewer := range []struct {
			person, projects string
			open             bool
			rows, marks      int
		}{
			{"carol", "PREFIXA", false, 5, 1},
			{"carol", "PREFIXB", false, 0, 0},
			{"nobody", "PREFIXA,PREFIXB", true, 5, 1},
			{"", "", false, 0, 0},
		} {
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_person', $1, true),
					set_config('dispatch.viewer_sees', $2, true), set_config('dispatch.viewer_open', $3, true),
					set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_session', '', true)`,
					viewer.person, viewer.projects, fmt.Sprint(viewer.open)); err != nil {
					return err
				}
				var rows, marks int
				if err := tx.QueryRow(ctx, `select (select count(*) from search_term_queue where id = any($1::bigint[])),
					(select count(*) from comment_list_marks where comment_id = $2)`, ids, comment).Scan(&rows, &marks); err != nil {
					return err
				}
				if rows != viewer.rows || marks != viewer.marks {
					t.Errorf("viewer=%q projects=%q open=%t reads %d queued rows and %d marks, want %d and %d",
						viewer.person, viewer.projects, viewer.open, rows, marks, viewer.rows, viewer.marks)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(t *testing.T, ids []int64, captured string, sequence int64) {
		t.Helper()
		var placed int
		if err := database.Pool.QueryRow(ctx, `select count(*) from search_term_queue
			where id = any($1::bigint[]) and project_key = 'PREFIXA' and owner is null and parties is null`, ids).Scan(&placed); err != nil || placed != 5 {
			t.Errorf("%d of 5 queued rows keep the project of their item when they were queued (%v)", placed, err)
		}
		if got := queueIdentity(t, ids); got != captured {
			t.Errorf("a stage or a moved document changed queued rows\nbefore: %s\nafter: %s", captured, got)
		}
		contentWant(t, database, `select project_key from comment_list_marks where comment_id = '`+comment+`'`, "PREFIXA")
		if got := markSequence(t); got != sequence {
			t.Errorf("a stage or a moved document changed the mark's sequence %d -> %d", sequence, got)
		}
		checkReads(t, ids)
	}
	moveDocument := func(t *testing.T, project string) {
		t.Helper()
		changeRow(t, database, `update artifacts set project_key = $1 where id = $2`, project, document)
	}
	captured, sequence := queueIdentity(t, legacy), markSequence(t)
	previous := 20261225210000
	for index, version := range []int{20261225210000, 20261225225141, 20261226000502, 20261226000503} {
		if !t.Run(fmt.Sprint(version), func(t *testing.T) {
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
			moveDocument(t, []string{"PREFIXB", "PREFIXA"}[index%2])
			check(t, legacy, captured, sequence)
		}) {
			return
		}
		previous = version
	}
	changeRow(t, database, `update issues set title = title || ' retained' where key = 'PREFIXA-1'`)
	changeRow(t, database, `update asks set question = question || ' retained' where id = $1`, ask)
	changeRow(t, database, `update comments set body = body || ' retained' where id = $1`, comment)
	changeRow(t, database, `update messages set body = body || ' retained' where id = $1`, message)
	changeRow(t, database, `update document_search set search = to_tsvector('simple', 'retained document') where artifact_id = $1`, document)
	later := queueRows(t, legacy[len(legacy)-1])
	risen := markSequence(t)
	if risen <= sequence {
		t.Errorf("an edit of the comment left its mark at %d, want it above %d", risen, sequence)
	}
	laterCaptured := queueIdentity(t, later)
	moveDocument(t, "PREFIXB")
	check(t, later, laterCaptured, risen)
}
