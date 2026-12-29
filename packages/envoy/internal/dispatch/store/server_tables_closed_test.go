package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const serverTablesClosed = 20261229095245

var tablesClosedToRequests = []string{
	"access_groups", "agent_read_tokens", "agent_tokens", "block_index_event_cursors", "browser_principals",
	"check_run_post_attempts", "check_run_verdicts", "ci_event_parked", "ci_event_projections", "ci_loss_interior_scan",
	"ci_loss_recovery", "ci_reconcile_passes", "dashboard_assets", "dashboard_build_assets", "delivery_owed_envelopes",
	"delivery_rank_order_wakes", "duty_holds", "duty_passes", "embedder_active", "embeddings_rate_limit",
	"embeddings_write_counts", "event_horizon", "github_connections", "github_pending_links", "github_rate_limits",
	"github_read_attempts", "github_read_claims", "github_reader_proofs", "github_repository_generations",
	"github_repository_visibility", "github_snippet_files", "github_snippet_refs", "going_run_grants",
	"graph_backfill_horizon", "issue_facts_computed", "issue_facts_cursor", "machine_login_revocations",
	"merge_bot_runner_event_failures", "merge_bot_runner_event_positions", "merge_bot_runner_events",
	"merge_bot_runner_events_parked", "merge_group_cancel_calls", "merge_group_cancel_events",
	"merge_group_cancel_runs", "merge_window_base_moves_owed", "merge_window_decision_inputs", "merge_window_decisions",
	"merge_window_event_gaps", "merge_window_event_positions", "merge_window_event_stream",
	"merge_window_file_bootstrap_budget", "merge_window_file_failures", "merge_window_mergeable_attempts",
	"merge_window_post_attempts", "merge_window_readiness_check_runs", "merge_window_reconcile_attempts",
	"merge_window_repairs", "merge_window_verdicts", "new_issue_settings", "outbox_kept_expiry_cursor",
	"owner_lock_legacy_mark", "podview_metric_refreshes", "pull_request_closes", "refs_one_source_seed_cursor",
	"release_pass_receipts", "server_build_announcements", "server_process_mergeable_barriers",
	"server_process_version_forms", "suggestion_outcome_cursor", "text_tree_builds",
}

var sequencesClosedToRequests = []string{
	"check_run_post_attempts_id_seq", "ci_loss_recovery_id_seq", "ci_reconcile_passes_id_seq", "github_rate_limits_revision",
	"merge_group_cancel_events_id_seq", "merge_window_event_gaps_id_seq", "merge_window_post_attempts_id_seq",
	"pull_request_closes_id_seq", "server_build_announcements_seq_seq",
}

const rightsOfRequestsSQL = `with closed as (
		select c.oid, c.relname::text as name from unnest($1::text[]) named(name) left join pg_catalog.pg_class c on c.oid = to_regclass('public.' || named.name)
	)
	select coalesce(name, 'a table that does not stand') || '/' || held.privilege from closed
		cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER']) held(privilege)
	where name is null or has_table_privilege('dispatch_app', oid, held.privilege)
	union
	select name || '.' || a.attname || '/' || held.privilege from closed
		join pg_catalog.pg_attribute a on a.attrelid = closed.oid and a.attnum > 0 and not a.attisdropped
		cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'REFERENCES']) held(privilege)
	where has_column_privilege('dispatch_app', closed.oid, a.attnum, held.privilege) and not has_table_privilege('dispatch_app', closed.oid, held.privilege)
	union
	select s.relname || '/' || held.privilege from closed
		join pg_catalog.pg_depend d on d.refclassid = 'pg_catalog.pg_class'::regclass and d.refobjid = closed.oid
			and d.classid = 'pg_catalog.pg_class'::regclass and d.deptype in ('a', 'i')
		join pg_catalog.pg_class s on s.oid = d.objid and s.relkind = 'S'
		cross join unnest(array['USAGE', 'SELECT', 'UPDATE']) held(privilege)
	where has_sequence_privilege('dispatch_app', s.oid, held.privilege)
	order by 1`

const writersFunctionsSQL = `with recursive callers as materialized (
		select p.oid, p.proname::text as name, p.prosrc as body, p.prorettype = 'trigger'::regtype as fired
		from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and not p.prosecdef and p.prosrc <> ''
	), naming as (
		select c.oid, c.name, c.fired, c.name as names, t.name as closed
		from callers c join unnest($1::text[]) t(name) on c.body ~ ('\m' || t.name || '\M')
		union
		select c.oid, c.name, c.fired, n.names, n.closed from naming n join callers c on c.body ~ ('\m' || n.name || '\s*\(') and c.name <> n.name
	)
	select distinct names || ' names ' || closed from naming where fired order by 1`

func inServerTablesTx(t *testing.T, database *Store, setup string, run func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	if setup != "" {
		if _, err := tx.Exec(t.Context(), setup); err != nil {
			t.Fatalf("%s: %v", setup, err)
		}
	}
	run(tx)
}

func closedTableFaults(t *testing.T, tx pgx.Tx, query string) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), query, tablesClosedToRequests)
	if err != nil {
		t.Fatal(err)
	}
	faults, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return faults
}

func TestARequestHoldsNoRightOnTheServersOwnTables(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	inServerTablesTx(t, database, "", func(tx pgx.Tx) {
		if held := closedTableFaults(t, tx, rightsOfRequestsSQL); len(held) != 0 {
			t.Errorf("a request holds %d rights on the server's own tables:\n%s", len(held), strings.Join(held, "\n"))
		}
		if err := SetViewer(t.Context(), tx, Viewer{Person: "alice", Open: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			t.Fatal(err)
		}
		for _, table := range tablesClosedToRequests {
			err := pgx.BeginFunc(t.Context(), tx, func(read pgx.Tx) error {
				_, err := read.Exec(t.Context(), `select from `+pgx.Identifier{"public", table}.Sanitize())
				return err
			})
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("a request's read of %s: %v, want SQLSTATE %s", table, err, pgerrcode.InsufficientPrivilege)
			}
		}
	})
	for _, control := range []struct{ opened, want string }{
		{`grant select on public.duty_holds to dispatch_app`, "duty_holds/SELECT"},
		{`grant insert (class) on public.embeddings_write_counts to dispatch_app`, "embeddings_write_counts.class/INSERT"},
		{`grant usage on sequence public.ci_reconcile_passes_id_seq to dispatch_app`, "ci_reconcile_passes_id_seq/USAGE"},
	} {
		inServerTablesTx(t, database, control.opened, func(tx pgx.Tx) {
			if held := closedTableFaults(t, tx, rightsOfRequestsSQL); !slices.Equal(held, []string{control.want}) {
				t.Errorf("control: after %q the test finds %q, want %q alone", control.opened, held, control.want)
			}
		})
	}
}

func TestNoTriggerReachesTheServersOwnTablesWithItsWritersRights(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	inServerTablesTx(t, database, "", func(tx pgx.Tx) {
		if found := closedTableFaults(t, tx, writersFunctionsSQL); len(found) != 0 {
			t.Errorf("a request's write fails in each of these functions, which run with its rights:\n%s", strings.Join(found, "\n"))
		}
	})
	for _, control := range []struct{ setup, want string }{
		{`alter function public.embeddings_write_counts_append() security invoker`, "embeddings_write_counts_append names embeddings_write_counts"},
		{`create function public.counts_a_vector() returns bigint language sql as 'select count(*) from public.embeddings_write_counts';
			create function public.calls_the_count() returns trigger language plpgsql as 'begin perform public.counts_a_vector(); return null; end'`,
			"counts_a_vector names embeddings_write_counts"},
	} {
		inServerTablesTx(t, database, control.setup, func(tx pgx.Tx) {
			if found := closedTableFaults(t, tx, writersFunctionsSQL); !slices.Equal(found, []string{control.want}) {
				t.Errorf("control: after %q the test finds %q, want %q alone", control.setup, found, control.want)
			}
		})
	}
}

func TestARequestsWriteOfAVectorIsCounted(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, _, err := InstallEmbeddingsWriteCountsTriggers(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	writes := []string{
		`insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment', 'closed-1', 'a text', 'h1')`,
		`update embeddings set embedding = ` + writeCountsVector("0.01") + ` where id = 'closed-1'`,
		`delete from embeddings where id = 'closed-1'`,
	}
	asRequest := func(tx pgx.Tx, statement string) error {
		return pgx.BeginFunc(t.Context(), tx, func(write pgx.Tx) error {
			if err := SetViewer(t.Context(), write, Viewer{Person: "alice", Open: true}); err != nil {
				return err
			}
			if _, err := write.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			if _, err := write.Exec(t.Context(), statement); err != nil {
				return err
			}
			_, err := write.Exec(t.Context(), `reset role`)
			return err
		})
	}
	inServerTablesTx(t, database, "delete from embeddings_write_counts", func(tx pgx.Tx) {
		for _, write := range writes {
			if err := asRequest(tx, write); err != nil {
				t.Fatalf("%s: %v", write, err)
			}
		}
		var counted string
		if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(class || '=' || n, ' ' order by class), '') from embeddings_write_counts`).Scan(&counted); err != nil {
			t.Fatal(err)
		}
		if want := "delete=1 insert=1 update_embed=1"; counted != want {
			t.Errorf("a request's writes are counted as %q, want %q", counted, want)
		}
	})
	inServerTablesTx(t, database, `alter function public.embeddings_write_counts_append() security invoker`, func(tx pgx.Tx) {
		if err := asRequest(tx, writes[0]); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: with its writer's rights in the function, a request's write returns %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
		}
	})
}

func TestAnUpgradeAfterTheTablesWereOpenedClosesThemAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	held := func() (rights []string) {
		inServerTablesTx(t, database, "", func(tx pgx.Tx) { rights = closedTableFaults(t, tx, rightsOfRequestsSQL) })
		return rights
	}
	if err := runDownScript(t, database, "20261229095245_server_tables_closed_to_requests", psqlStops); err != nil {
		t.Fatal(err)
	}
	opened := held()
	for _, table := range tablesClosedToRequests {
		for _, right := range []string{"SELECT", "INSERT", "UPDATE", "DELETE"} {
			if !slices.Contains(opened, table+"/"+right) {
				t.Errorf("after the rollback a request does not hold %s on %s", right, table)
			}
		}
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if closed := held(); len(closed) != 0 {
		t.Errorf("after the next upgrade a request holds %q", closed)
	}
}

func TestTheServersOwnTablesCloseBesideTheirReadersAndWriters(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, serverTablesClosed-1)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
	if _, err := holder.Exec(t.Context(), `lock table `+strings.Join(tablesClosedToRequests, ", ")+` in exclusive mode`); err != nil {
		t.Fatal(err)
	}
	migrateThrough(t, database, serverTablesClosed)
	inServerTablesTx(t, database, "", func(tx pgx.Tx) {
		if held := closedTableFaults(t, tx, rightsOfRequestsSQL); len(held) != 0 {
			t.Errorf("after the migration a request holds %q", held)
		}
	})
}
