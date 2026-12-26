package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestDerivedContentKeepsTheAuthorRestrictionForFullMembers(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const comment = "77777777-7777-4777-8777-777777777777"
	const ask = "88888888-8888-4888-8888-888888888888"
	changeRow(t, database, `insert into comments (id, issue_key, author, body, reader_person)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'reserved comment', 'carol')`, comment)
	changeRow(t, database, `insert into asks (id, issue_key, author, question, reader_person)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'reserved question', 'carol')`, ask)
	changeRow(t, database, `insert into comment_block_state (comment_id) values ($1) on conflict do nothing`, comment)
	changeRow(t, database, `insert into comment_block_texts (comment_id, block_id, revision, text)
		values ($1, 'b1', 1, 'reserved comment block')`, comment)
	changeRow(t, database, `insert into ask_block_state (ask_id) values ($1) on conflict do nothing`, ask)
	changeRow(t, database, `insert into ask_block_texts (ask_id, block_id, revision, text)
		values ($1, 'b1', 1, 'reserved question block')`, ask)
	changeRow(t, database, `insert into comment_deliveries (comment_id, target, attempt, delivery, state)
		values ($1, 'session:recipient', 1, 'btw', 'sent')`, comment)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		values ('ALPHA-1', 'comment.created', '{"kind":"user","id":"carol"}', jsonb_build_object('id', $1::text), false, 1)`, comment)
	for _, person := range []string{"carol", "dave"} {
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', 'ALPHA', true),
				set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', $1, true)`, person); err != nil {
				return err
			}
			for _, table := range []string{"comment_block_state", "comment_block_texts", "ask_block_state", "ask_block_texts", "comment_deliveries", "events"} {
				var count int
				if err := tx.QueryRow(ctx, "select count(*) from public."+table).Scan(&count); err != nil {
					return err
				}
				want := 0
				if person == "carol" {
					want = 1
				}
				if count != want {
					t.Errorf("full member %s reads %d rows from %s, want %d", person, count, table, want)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveTargetsRemainPendingUntilTheirSourceKeysAreFilled(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project})
	}
	const result = "99999999-9999-4999-8999-999999999999"
	plant(t, database, "check_results", map[string]any{
		"id": result, "issue_key": "BETA-1", "check_issue_key": "ALPHA-1", "project_key": nil,
		"target_project_keys": nil, "target_owner_required": nil, "target_parties": nil,
	})
	changeRow(t, database, `insert into check_result_retractions (result_id, session, reason, actor)
		values ($1, 'worker', 'pending source', '{"kind":"user","id":"carol"}')`, result)
	var pending bool
	if err := database.Pool.QueryRow(ctx, `select target_project_keys is null from check_result_retractions where result_id = $1`, result).Scan(&pending); err != nil || !pending {
		t.Fatalf("unfilled source became an empty live target: pending=%t (%v)", pending, err)
	}
	changeRow(t, database, `update check_results set project_key = project_key where id = $1`, result)
	var target []string
	if err := database.Pool.QueryRow(ctx, `select target_project_keys from check_result_retractions where result_id = $1`, result).Scan(&target); err != nil || fmt.Sprint(target) != "[ALPHA]" {
		t.Fatalf("filled source targets=%v (%v), want [ALPHA]", target, err)
	}
}

func TestSearchRecordPredicateUsesTheSuppliedViewer(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	predicate, err := RowSecurityPredicate(RowSecurityClasses, "search_records", "t", RowSecurityViewer{
		Projects: "$1::text[]", Open: "$2::boolean", Parties: "'{}'::text[]", Person: "$3::text",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		projects  []string
		open      bool
		person    string
		truncated bool
		want      bool
	}{
		{[]string{"ALPHA"}, false, "carol", false, true},
		{[]string{"ALPHA"}, false, "dave", false, false},
		{[]string{"ALPHA"}, false, "carol", true, false},
		{[]string{"ALPHA", "BETA"}, false, "carol", true, true},
		{[]string{"ALPHA"}, true, "dave", false, true},
		{nil, false, "carol", false, false},
	} {
		var visible bool
		err := database.Pool.QueryRow(ctx, "select coalesce(("+predicate+"), false) from (select '{ALPHA}'::text[] filter_project_keys, $4::boolean filter_projects_truncated, 'person:carol'::text maker_key, null::text maker_project_key) t", row.projects, row.open, row.person, row.truncated).Scan(&visible)
		if err != nil {
			t.Fatal(err)
		}
		if visible != row.want {
			t.Errorf("supplied viewer projects=%v full=%t person=%s truncated=%t visible=%t, want %t", row.projects, row.open, row.person, row.truncated, visible, row.want)
		}
	}
}

func TestAnonymousSearchPredicatesNeedNoOwnerFunctionPrivileges(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	viewer := RowSecurityViewer{
		Projects: "'{ALPHA}'::text[]", Open: "false", Parties: "'{}'::text[]", Anonymous: true,
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_row_limited`); err != nil {
			return err
		}
		var executes bool
		if err := tx.QueryRow(ctx, `select has_function_privilege(current_user,
			'public.dispatch_projects_cover_all(text[])'::regprocedure, 'EXECUTE')`).Scan(&executes); err != nil {
			return err
		}
		if executes {
			t.Fatal("anonymous-role control can execute the owner-run cover-all helper")
		}
		for _, table := range []string{"search_records", "search_opened_hits"} {
			predicate, err := RowSecurityPredicate(RowSecurityClasses, table, "t", viewer)
			if err != nil {
				return err
			}
			var eligible, truncated, unfilled, missing int
			if err := tx.QueryRow(ctx, `select
				count(*) filter (where marker = 'eligible'),
				count(*) filter (where marker = 'truncated'),
				count(*) filter (where marker = 'unfilled'),
				count(*) filter (where marker = 'missing')
				from (
					values ('eligible', '{ALPHA}'::text[], false, 'person:carol'::text, null::text),
						('truncated', '{ALPHA}'::text[], true, 'person:carol'::text, null::text),
						('unfilled', null::text[], null::boolean, null::text, null::text)
				) t(marker, filter_project_keys, filter_projects_truncated, maker_key, maker_project_key)
				where `+predicate).Scan(&eligible, &truncated, &unfilled, &missing); err != nil {
				return err
			}
			if eligible != 0 || truncated != 0 || unfilled != 0 || missing != 0 {
				t.Errorf("anonymous %s reads eligible=%d truncated=%d unfilled=%d missing=%d, want all zero",
					table, eligible, truncated, unfilled, missing)
			}
		}
		content, err := RowSecurityPredicate(RowSecurityClasses, "issues", "t", viewer)
		if err != nil {
			return err
		}
		var public, private, missing int
		if err := tx.QueryRow(ctx, `select count(*) filter (where project_key = 'ALPHA'),
			count(*) filter (where project_key = 'BETA'), count(*) filter (where project_key = 'MISSING')
			from (values ('ALPHA'), ('BETA')) t(project_key) where `+content).Scan(&public, &private, &missing); err != nil {
			return err
		}
		if public != 1 || private != 0 || missing != 0 {
			t.Errorf("anonymous content positive control public=%d private=%d missing=%d, want 1/0/0", public, private, missing)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestProtectionMaintenancePreservesCommentSequenceGuards(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const comment = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'marked')`, comment)
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update comment_watermarks set project_key = null where issue_key = 'ALPHA-1'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comment_list_marks set project_key = null where comment_id = $1`, comment)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `update comment_watermarks set project_key = 'ALPHA' where issue_key = 'ALPHA-1'`)
	changeRow(t, database, `update comment_list_marks set project_key = 'ALPHA' where comment_id = $1`, comment)
	for _, statement := range []string{
		`update comment_watermarks set seq = seq - 1 where issue_key = 'ALPHA-1'`,
		`update comment_watermarks set seq = seq where issue_key = 'ALPHA-1'`,
		`update comment_list_marks set seq = seq - 1 where comment_id = '` + comment + `'`,
		`delete from comment_watermarks where issue_key = 'ALPHA-1'`,
		`delete from comment_list_marks where comment_id = '` + comment + `'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err == nil {
			t.Errorf("sequence guard accepted %s", statement)
		}
	}
}

func TestCommentScopeMaintenanceFunctionsRunAsOwnerAndStayPrivate(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	for _, signature := range []string{
		"public.comment_list_mark_scope(uuid[])",
		"public.comment_list_mark_below(uuid[])",
		"public.comment_list_mark_document(uuid,text)",
		"public.comments_scope_marks()",
		"public.asks_scope_marks()",
		"public.messages_scope_marks()",
		"public.artifacts_scope_marks()",
		"public.graph_nodes_scope_marks()",
	} {
		var definer, pinned, public, reader, request bool
		if err := database.Pool.QueryRow(ctx, `select p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('public'::name, p.oid, 'EXECUTE'),
			has_function_privilege($2::name, p.oid, 'EXECUTE'),
			has_function_privilege($3::name, p.oid, 'EXECUTE')
			from pg_catalog.pg_proc p where p.oid = $1::regprocedure`,
			signature, LimitedReaderRole, RequestRole).Scan(&definer, &pinned, &public, &reader, &request); err != nil {
			t.Fatal(err)
		}
		if !definer || !pinned || public || reader || request {
			t.Errorf("%s definer=%t pinned=%t EXECUTE PUBLIC=%t read login=%t request=%t, want true/true/false/false/false",
				signature, definer, pinned, public, reader, request)
		}
	}
	var definer, immutable, strict, reader, request bool
	if err := database.Pool.QueryRow(ctx, `select p.prosecdef, p.provolatile = 'i', p.proisstrict,
		has_function_privilege($1::name, p.oid, 'EXECUTE'),
		has_function_privilege($2::name, p.oid, 'EXECUTE')
		from pg_catalog.pg_proc p where p.oid = 'public.comment_quoted_item(text)'::regprocedure`,
		LimitedReaderRole, RequestRole).Scan(&definer, &immutable, &strict, &reader, &request); err != nil {
		t.Fatal(err)
	}
	if definer || !immutable || !strict || !reader || !request {
		t.Errorf("quoted-item parser definer=%t immutable=%t strict=%t read login=%t request=%t, want false/true/true/true/true",
			definer, immutable, strict, reader, request)
	}
}
