package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func TestProtectionMaintenancePreservesCommentSequenceGuards(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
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
