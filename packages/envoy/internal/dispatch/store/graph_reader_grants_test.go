package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestGraphForwardMigrationPreservesNamedReaderColumns(t *testing.T) {
	t.Parallel()
	testRelationshipReadMigrations(t, 20261226065702, []relationshipReadMigration{{
		name: "20261226074005_graph_reader_grants.up.sql",
		grants: []relationshipReadColumns{
			{"issue_resolved", "project_key"},
			{"priority_nodes", "project_key, owner, parties"},
			{"priority_tuples", "project_key, owner, parties, target_project_keys, target_owner_required, target_parties, copied_project_keys, copied_owner_required, copied_parties"},
			{"workflow_nodes", "project_key, owner, parties, writer_project, writer_person, writer_recorded, writer_decides, writer_project_known, writer_origin, recipient_project"},
		},
		control:         relationshipReadColumns{"priority_tuples", "copied_project_keys"},
		existingColumns: true,
	}})
}

func TestGraphViewMigrationKeepsNamedReaderAccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openContentReaderGrantStore(t)
	migrateSubset(t, ctx, database, migrationFiles, func(version int) bool {
		return version == 20261224052013 || version >= 20261225163050 && version <= 20261226074005
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	graphRelationshipExec(t, tx, `
		insert into projects (key, name, default_assignee) values ('GRLOGIN', 'Graph reader', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('GRLOGIN-1', 'GRLOGIN', 1, 'Source', '{"kind":"user","id":"alice"}', 'a'),
			('GRLOGIN-2', 'GRLOGIN', 2, 'Target', '{"kind":"user","id":"alice"}', 'b');
		insert into refs (from_kind, from_id, kind, to_kind, to_id)
			values ('issue', 'GRLOGIN-1', 'mentions', 'issue', 'GRLOGIN-2');
		create role graph_column_reader nologin nosuperuser nobypassrls;
		grant dispatch_reader, dispatch_row_limited to graph_column_reader;
		grant graph_column_reader to current_user with set true, inherit false;
	`)
	read := func() ([]string, error) {
		probe, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		defer probe.Rollback(ctx)
		if _, err := probe.Exec(ctx, `set local role graph_column_reader`); err != nil {
			return nil, err
		}
		var targets []string
		err = probe.QueryRow(ctx, `select array_agg(to_id order by to_id) from public.graph_edges
			where from_kind = 'issue' and from_id = 'GRLOGIN-1' and kind = 'mentions'`).Scan(&targets)
		return targets, err
	}
	if _, err := read(); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("pre-repair named reader returned %v, want SQLSTATE 42501", err)
	}
	before := relationshipReadAuthority(t, ctx, tx)
	const name = "20261226131600_graph_view_login_access.up.sql"
	sql, err := migrationFiles.ReadFile("migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgmigrate.Exec(ctx, tx, pgmigrate.Migration{Name: name, SQL: string(sql)}, nil); err != nil {
		t.Fatal(err)
	}
	if after := relationshipReadAuthority(t, ctx, tx); !slices.Equal(after, before) {
		t.Fatalf("graph-view repair changed named-reader authority:\nbefore %v\nafter %v", before, after)
	}
	if got, err := read(); err != nil || !slices.Equal(got, []string{"GRLOGIN-2"}) {
		t.Fatalf("named-column graph read=%v, error=%v, want GRLOGIN-2", got, err)
	}
	if err := contentReaderGrantRead(t, tx, "graph_column_reader", `select public.dispatch_graph_node_recorded('issue', 'GRLOGIN-2')`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("private helper returned %v, want SQLSTATE 42501", err)
	}
	if _, err := tx.Exec(ctx, `revoke select (from_kind) on public.refs from dispatch_reader`); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("graph read without source-column privilege returned %v, want SQLSTATE 42501", err)
	}
	var requestCanRead bool
	if err := tx.QueryRow(ctx, `select has_function_privilege('dispatch_app',
		'public.dispatch_viewer_graph_node_recorded(text,text)', 'EXECUTE')`).Scan(&requestCanRead); err != nil || !requestCanRead {
		t.Fatalf("request wrapper privilege=%t: %v", requestCanRead, err)
	}
	var invoker bool
	if err := tx.QueryRow(ctx, `select not prosecdef from pg_proc
		where oid='public.dispatch_viewer_graph_node_recorded(text,text)'::regprocedure`).Scan(&invoker); err != nil || !invoker {
		t.Fatalf("wrapper runs as caller=%t: %v", invoker, err)
	}
	var viewInvoker bool
	if err := tx.QueryRow(ctx, `select coalesce(reloptions && array['security_invoker=on','security_invoker=true'], false)
		from pg_class where oid='public.graph_edges'::regclass`).Scan(&viewInvoker); err != nil || !viewInvoker {
		t.Fatalf("graph view runs as caller=%t: %v", viewInvoker, err)
	}
}
