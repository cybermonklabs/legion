package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

var readerFormerReplayGrants = []string{
	"dpop_proofs.htu",
	"message_send_request_keys.send_request_key",
	"request_key_steps.idempotency_key",
	"request_keys.headers",
	"request_keys.idempotency_key",
	"request_keys.recovery",
	"request_keys.request_digest",
	"request_keys.response",
}

var readerTaskTakeReplayWithheld = []string{
	"workflow_task_return_refusals.issue_key",
	"workflow_task_return_refusals.refusal",
	"workflow_task_return_refusals.request_id",
	"workflow_task_return_refusals.return_digest",
	"workflow_task_return_refusals.team_project",
	"workflow_task_return_refusals.team_run",
	"workflow_task_take_requests.event_id",
	"workflow_task_take_requests.refusal",
	"workflow_task_take_requests.return_digest",
}

var readerPendingCIWithheld = []string{
	"workflow_task_ci_failures.event_cursor",
	"workflow_task_pending_ci_failures.check_id",
	"workflow_task_pending_ci_failures.ci_result_id",
	"workflow_task_pending_ci_failures.event_cursor",
	"workflow_task_pending_ci_failures.head",
	"workflow_task_pending_ci_failures.issue_key",
	"workflow_task_pending_ci_failures.job_name",
	"workflow_task_pending_ci_failures.log_url",
	"workflow_task_pending_ci_failures.repo",
	"workflow_task_pending_ci_failures.round",
	"workflow_task_pending_ci_failures.serial",
	"workflow_task_pending_ci_failures.source",
}

var dispatchReaderNeverRead = slices.Concat([]string{
	"agent_read_tokens.token_hash",
	"agent_tokens.token_hash",
	"comment_send_request_keys.send_request_key",
	"github_connections.access_token",
	"github_connections.refresh_token",
	"github_pending_links.nonce",
	"issue_role_failure_occurrences.event_id",
	"issue_role_failure_occurrences.issue_key",
	"issue_role_failure_occurrences.occurrence_id",
	"merge_bot_build_journal.payload",
	"merge_bot_stagings.first_failure",
	"messages.send_request_key",
	"passkey_links.token_sha256",
	"people.refresh_token",
	"push_deliveries.endpoint",
	"push_subscriptions.auth",
	"push_subscriptions.endpoint",
	"push_subscriptions.p256dh",
	"qualified_need_activation.fence",
	"search_records.acting_session",
	"session_moves.prior_registration_key_thumbprint",
	"workflow_run_launches.binding_id",
	"workflow_run_launches.task_text",
	"workflow_run_report_answers.original_reply",
	"workflow_run_report_answers.request_digest",
	"workflow_run_report_answers.request_key",
	"workflow_task_import_continuations.contents",
	"workflow_task_imports.contents",
	"workflow_task_slots.release_id",
	"workflow_task_waits.worker_reply",
	"workflow_task_waits.worker_request_digest",
}, readerFormerReplayGrants, readerFormerInvocationGrants, readerTaskTakeReplayWithheld, readerPendingCIWithheld, readerWorkerReportWithheld, readerColumnsOfTheOldNames)

var readerWorkerReportWithheld = []string{
	"workflow_run_launches.worker_key_thumbprint",
	"workflow_run_report_answers.submission_digest",
	"workflow_run_report_notices.after_receipt",
	"workflow_run_report_notices.code",
	"workflow_run_report_notices.due_at",
	"workflow_run_report_notices.issue_key",
	"workflow_run_report_notices.key_owner",
	"workflow_run_report_notices.launch",
	"workflow_run_report_notices.pending",
	"workflow_run_report_notices.reason",
	"workflow_run_report_notices.recipient_issue_key",
	"workflow_run_report_notices.request_key",
	"workflow_run_report_notices.run_id",
	"workflow_run_report_notices.settled_at",
	"workflow_run_report_notices.submission_digest",
	"workflow_run_report_notices.submitter_session",
}

var readerFormerInvocationGrants = []string{
	"request_invocation_steps.physical_key",
	"request_invocation_steps.step_key",
	"request_invocations.digest",
	"request_invocations.invocation_id",
}

var readerTaskWorkflowWithheld = slices.Concat([]string{
	"qualified_need_activation.fence",
	"workflow_run_launches.task_text",
	"workflow_run_report_answers.original_reply",
	"workflow_run_report_answers.request_digest",
	"workflow_run_report_answers.request_key",
	"workflow_task_import_continuations.contents",
	"workflow_task_imports.contents",
	"workflow_task_slots.release_id",
	"workflow_task_waits.worker_reply",
	"workflow_task_waits.worker_request_digest",
}, readerTaskTakeReplayWithheld, readerPendingCIWithheld)

var readerColumnsOfTheOldNames = []string{
	"workflow_launch_task_texts.bound_at", "workflow_launch_task_texts.issue_key",
	"workflow_launch_task_texts.launch", "workflow_launch_task_texts.plan_id",
	"workflow_launch_task_texts.plan_version", "workflow_launch_task_texts.read_at",
	"workflow_launch_task_texts.run_id", "workflow_launch_task_texts.text",
	"workflow_run_report_acceptances.key_owner", "workflow_run_report_acceptances.original_reply",
	"workflow_run_report_acceptances.receipt_id", "workflow_run_report_acceptances.request_digest",
	"workflow_run_report_acceptances.request_key", "workflow_run_report_acceptances.submission_digest",
	"workflow_run_report_acceptances.submitter_session",
	"workflow_run_report_refusals.code", "workflow_run_report_refusals.issue_key",
	"workflow_run_report_refusals.key_owner", "workflow_run_report_refusals.launch",
	"workflow_run_report_refusals.reason", "workflow_run_report_refusals.request_digest",
	"workflow_run_report_refusals.request_key", "workflow_run_report_refusals.run_id",
	"workflow_run_report_refusals.status", "workflow_run_report_refusals.submission_digest",
	"workflow_run_report_refusals.submitter_session",
}

const readerColumnCensus = `
select c.relname || '.' || a.attname, has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`

const readerGrantCensus = `
select g.what || ' ' || x.privilege_type || ' to ' || case x.grantee when 0 then 'PUBLIC' else 'dispatch_reader' end
  from pg_class c cross join lateral (
    select c.relname::text as what, c.relacl as acl
    union all
    select c.relname || '.' || a.attname, a.attacl from pg_attribute a where a.attrelid = c.oid and not a.attisdropped
  ) g cross join lateral aclexplode(g.acl) x
 where c.relnamespace = 'public'::regnamespace
   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
   and (x.grantee = 0 or x.grantee = 'dispatch_reader'::regrole and x.privilege_type <> 'SELECT')
 order by 1`

type readerQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func readColumnCensus(t *testing.T, q readerQuerier) map[string]bool {
	t.Helper()
	rows, err := q.Query(t.Context(), readerColumnCensus)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var name string
		var readable bool
		if err := rows.Scan(&name, &readable); err != nil {
			t.Fatal(err)
		}
		columns[name] = readable
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("reader census found no Dispatch columns")
	}
	return columns
}

func grantsBeyondTheReadRole(t *testing.T, q readerQuerier) []string {
	t.Helper()
	rows, err := q.Query(t.Context(), readerGrantCensus)
	if err != nil {
		t.Fatal(err)
	}
	grants, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return grants
}

func unreadColumns(columns map[string]bool) []string {
	var unread []string
	for name, readable := range columns {
		if !readable && !slices.Contains(dispatchReaderNeverRead, name) {
			unread = append(unread, name)
		}
	}
	slices.Sort(unread)
	return unread
}

func readableCredentials(columns map[string]bool) []string {
	var readable []string
	for _, name := range dispatchReaderNeverRead {
		if columns[name] {
			readable = append(readable, name)
		}
	}
	return readable
}

func readerSQL(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func readerTx(t *testing.T, st *Store) pgx.Tx {
	t.Helper()
	tx, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

func readerProbeRole(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	role := pgx.Identifier{"dispatch_reader_probe_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	readerSQL(t, tx, "create role "+role+" nologin")
	readerSQL(t, tx, "grant "+role+" to current_user with set true, inherit false")
	readerSQL(t, tx, "grant dispatch_reader to "+role+" with inherit true, set false")
	return role
}

func readAs(t *testing.T, tx pgx.Tx, role, query string) error {
	t.Helper()
	child, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Rollback(t.Context()) }()
	readerSQL(t, child, "set local role "+role)
	rows, err := child.Query(t.Context(), query)
	if err != nil {
		return err
	}
	for rows.Next() {
	}
	rows.Close()
	return rows.Err()
}

// TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema: a migration that adds a column or a table
// grants the read role the columns it may read. The read role dispatch_reader reads by column, and
// only the columns a migration grants it by name; a deployment makes its operators' read-only login
// a member. A column a migration adds, and a table or a view it makes, are unreadable to the role
// until a migration grants them: write "grant select (<column>, ...) on <table> to
// dispatch_reader;" in the migration that adds them. Grant no column that holds a credential, a
// key, a token or its hash, and name it in dispatchReaderNeverRead. Grant the role nothing else: no
// table privilege, no write, no sequence, no default privilege and no membership. A table
// privilege, a default privilege and a membership each reach a later column too.
//
// schema_migrations and index_build_declarations are the runner's tables, so the runner grants the
// role their named columns after each run's migrations, also a run that applies none
// (read_role.go). It grants only the columns it holds with grant option, so a migrating login that
// neither owns a runner table nor holds its columns with grant option grants nothing on it, rather
// than failing the run.
//
// The newest baseline holds the cutover, 20261224052013_dispatch_reader_columns, so each database
// runs a migration that merges late, with a lower number than the cutover, after it. The cutover
// grants nothing of what such a migration adds, so the migration grants its columns itself where
// the role exists, or a later migration grants them. A deployed database also keeps a column that
// only an earlier text of an edited migration made, and a fresh database never shows it: grant it
// where it stands, and test the grant on a database that holds the column.
func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema(t *testing.T) {
	t.Parallel()
	headColumns := []string{
		"commit_keys_head",
		"commit_keys_base",
		"commit_keys",
		"commit_trailer_keys",
		"commit_keys_version",
		"read_inputs_digest",
	}
	headRead := "select " + strings.Join(headColumns, ", ") + " from public.pull_request_heads limit 1"
	const everyProcess = "select * from public.server_processes limit 1"
	withheld := slices.Concat(readerTaskWorkflowWithheld, readerFormerReplayGrants, readerFormerInvocationGrants, readerWorkerReportWithheld, []string{"search_records.acting_session"})
	tx := readerTx(t, openTestStore(t))
	columns := readColumnCensus(t, tx)
	if unread := unreadColumns(columns); len(unread) > 0 {
		t.Errorf("reader cannot read %v on the newest schema", unread)
	}
	if got := readableCredentials(columns); len(got) > 0 {
		t.Errorf("reader can read credentials %v", got)
	}
	role := readerProbeRole(t, tx)
	const query = "select task_run_starts from public.artifact_version_forms limit 1"
	if err := readAs(t, tx, role, query); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", query, err)
	}
	if err := readAs(t, tx, role, headRead); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", headRead, err)
	}
	if err := readAs(t, tx, role, everyProcess); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", everyProcess, err)
	}
	const reports = "select r.summary, r.state, l.session, l.execution_model from public.workflow_run_reports r join public.workflow_run_launches l using (issue_key, run_id, launch) limit 1"
	if err := readAs(t, tx, role, reports); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", reports, err)
	}
	const binding = "select binding_id from public.workflow_run_launches limit 1"
	if err := readAs(t, tx, role, binding); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("%s as a member of dispatch_reader: %v, want permission denied", binding, err)
	}
	const architectureRead = "select * from public.architecture_sources limit 1"
	if err := readAs(t, tx, role, architectureRead); err != nil {
		t.Errorf("%s as a member of dispatch_reader: %v", architectureRead, err)
	}
	var architectureColumns []string
	for name := range columns {
		if column, ok := strings.CutPrefix(name, "architecture_sources."); ok {
			architectureColumns = append(architectureColumns, column)
		}
	}
	if len(architectureColumns) == 0 {
		t.Fatal("the reader census found no architecture_sources columns")
	}
	slices.Sort(architectureColumns)
	for _, column := range architectureColumns {
		t.Run("missing architecture_sources."+column+" grant", func(t *testing.T) {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
			readerSQL(t, child, "revoke select ("+pgx.Identifier{column}.Sanitize()+") on public.architecture_sources from dispatch_reader")
			wantUnread := []string{"architecture_sources." + column}
			if unread := unreadColumns(readColumnCensus(t, child)); !slices.Equal(unread, wantUnread) {
				t.Errorf("control: with %s ungranted the census finds %v, want %v", column, unread, wantUnread)
			}
			if err := readAs(t, child, role, architectureRead); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("control: %s as a member of dispatch_reader with %s ungranted: %v, want permission denied", architectureRead, column, err)
			}
			readerSQL(t, child, architectureRead)
		})
	}
	if got := grantsBeyondTheReadRole(t, tx); len(got) > 0 {
		t.Errorf("the newest schema grants %v, want nothing to PUBLIC and nothing but SELECT to dispatch_reader", got)
	}
	for _, control := range []struct{ grant, want string }{
		{"select (newest_event_hour) on priority_members to public", "priority_members.newest_event_hour SELECT to PUBLIC"},
		{"update (newest_event_hour) on priority_members to dispatch_reader", "priority_members.newest_event_hour UPDATE to dispatch_reader"},
		{"insert on priority_members to dispatch_reader", "priority_members INSERT to dispatch_reader"},
	} {
		t.Run("grant "+control.grant, func(t *testing.T) {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
			readerSQL(t, child, "grant "+control.grant)
			if got := grantsBeyondTheReadRole(t, child); !slices.Equal(got, []string{control.want}) {
				t.Errorf("control: after grant %s the census finds %v, want %s alone", control.grant, got, control.want)
			}
		})
	}
	for _, name := range withheld {
		if _, exists := columns[name]; !exists {
			t.Errorf("the census on the newest schema did not find the withheld column %s", name)
		}
		table, column, _ := strings.Cut(name, ".")
		query := "select " + column + " from public." + table + " limit 1"
		if err := readAs(t, tx, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s as a member of dispatch_reader: %v, want permission denied", query, err)
		}
	}
	for _, query := range []string{
		"select status from public.request_keys limit 1",
		"select closed_seen_head_sha, named_issue_key, named_issue_head_sha, named_issue_event_at from public.pull_request_heads limit 1",
		"select task_base_refresh_after, task_base_route_event_at, task_base_route_read_at, task_repository_refresh_after, verified_repository_pull_repository_id, verified_repository_pull_request_id from public.pull_request_heads limit 1",
		"select verified_cross_repository, verified_pull_repository_id, verified_pull_request_id, verified_repository_head_sha, verified_repository_event_at, verified_repository_received_at from public.pull_request_window_facts limit 1",
		"select verified_pull_repository_id, verified_pull_request_id from public.merge_bot_pull_request_claims limit 1",
		"select activated_at, singleton from public.qualified_need_activation",
		"select task_text_plan_id, task_text_plan_version, task_text_bound_at, task_text_read_at from public.workflow_run_launches limit 1",
		"select code, issue_key, key_owner, launch, reason, receipt_id, run_id, status, submitter_session from public.workflow_run_report_answers limit 1",
		"select issue_key, run_id from public.workflow_task_import_continuations limit 1",
		"select import_id, imported_at, issue_key, plan_id from public.workflow_task_imports limit 1",
		"select original_repository_id, original_pull_request_id from public.workflow_task_pull_requests limit 1",
		"select archive, cancel_reason, closed_at, merges, result_attempt from public.workflow_task_slots limit 1",
		"select agent_key, placement, review_comparison, scope_end from public.workflow_run_launches limit 1",
		"select historical_body, protected_test_evidence, task_decision from public.workflow_run_reports limit 1",
		"select answer, request_body from public.workflow_plan_cancellation_answers limit 1",
		"select id, issue_key, seq, stops_work from public.workflow_task_issue_lifecycle limit 1",
		"select caller_id, caller_kind, words from public.search_records limit 1",
	} {
		if err := readAs(t, tx, role, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
	t.Run("missing safe-column grant", func(t *testing.T) {
		child, err := tx.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
		readerSQL(t, child, "revoke select (task_run_starts) on artifact_version_forms from dispatch_reader")
		if unread := unreadColumns(readColumnCensus(t, child)); !slices.Equal(unread, []string{"artifact_version_forms.task_run_starts"}) {
			t.Errorf("control: with task_run_starts ungranted the census finds %v, want artifact_version_forms.task_run_starts alone", unread)
		}
		if err := readAs(t, child, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("control: %s as a member of dispatch_reader: %v, want permission denied", query, err)
		}
		readerSQL(t, child, query)
	})
	for _, column := range slices.Concat(headColumns, []string{
		"task_base_refresh_after", "task_base_route_event_at", "task_base_route_read_at",
		"task_repository_refresh_after",
		"verified_repository_pull_repository_id", "verified_repository_pull_request_id",
		"closed_seen_head_sha", "named_issue_key", "named_issue_head_sha", "named_issue_event_at",
	}) {
		t.Run("missing "+column+" grant", func(t *testing.T) {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
			readerSQL(t, child, "revoke select ("+column+") on public.pull_request_heads from dispatch_reader")
			wantUnread := []string{"pull_request_heads." + column}
			if unread := unreadColumns(readColumnCensus(t, child)); !slices.Equal(unread, wantUnread) {
				t.Errorf("control: with %s ungranted the census finds %v, want %v", column, unread, wantUnread)
			}
			query := "select " + column + " from public.pull_request_heads limit 1"
			if err := readAs(t, child, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("control: %s as a member of dispatch_reader: %v, want permission denied", query, err)
			}
			readerSQL(t, child, query)
		})
	}
	for _, name := range []string{
		"merge_bot_pull_request_claims.verified_pull_repository_id",
		"merge_bot_pull_request_claims.verified_pull_request_id",
		"pull_request_window_facts.verified_cross_repository",
		"pull_request_window_facts.verified_pull_repository_id",
		"pull_request_window_facts.verified_pull_request_id",
		"pull_request_window_facts.verified_repository_head_sha",
		"pull_request_window_facts.verified_repository_event_at",
		"pull_request_window_facts.verified_repository_received_at",
		"workflow_run_launches.placement",
		"workflow_run_report_answers.submitter_session",
		"workflow_task_pull_requests.original_repository_id",
		"workflow_task_pull_requests.original_pull_request_id",
	} {
		t.Run("missing "+name+" grant", func(t *testing.T) {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
			table, column, _ := strings.Cut(name, ".")
			readerSQL(t, child, "revoke select ("+column+") on public."+table+" from dispatch_reader")
			if unread := unreadColumns(readColumnCensus(t, child)); !slices.Equal(unread, []string{name}) {
				t.Errorf("control: with %s ungranted the census finds %v, want %s alone", name, unread, name)
			}
			query := "select " + column + " from public." + table + " limit 1"
			if err := readAs(t, child, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("control: %s as a member of dispatch_reader: %v, want permission denied", query, err)
			}
			readerSQL(t, child, query)
		})
	}
	for _, name := range withheld {
		t.Run("granted "+name, func(t *testing.T) {
			child, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = child.Rollback(context.WithoutCancel(t.Context())) }()
			table, column, _ := strings.Cut(name, ".")
			readerSQL(t, child, "grant select ("+column+") on public."+table+" to public")
			if got := readableCredentials(readColumnCensus(t, child)); !slices.Equal(got, []string{name}) {
				t.Errorf("control: with %s granted the census finds readable credentials %v, want %s alone", name, got, name)
			}
			query := "select " + column + " from public." + table + " limit 1"
			if err := readAs(t, child, role, query); err != nil {
				t.Errorf("control: with %s granted, %s as a member of dispatch_reader: %v", name, query, err)
			}
		})
	}
	if _, exists := columns["agent_tokens.token_hash"]; !exists {
		t.Fatal("census cannot see the credential used for the control")
	}
	readerSQL(t, tx, "grant select (token_hash) on agent_tokens to public")
	if got := readableCredentials(readColumnCensus(t, tx)); !slices.Equal(got, []string{"agent_tokens.token_hash"}) {
		t.Errorf("control: census found readable credentials %v, want agent_tokens.token_hash alone", got)
	}
}

const readerWideGrants = `
select coalesce(string_agg(g, ', ' order by g), '') from (
  select format('table %s', c.oid::regclass) as g
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
   where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f')
     and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
     and has_table_privilege('dispatch_reader', c.oid, 'SELECT')
  union all
  select format('default %s', d.defaclobjtype)
    from pg_default_acl d cross join lateral aclexplode(d.defaclacl) x
   where x.grantee = 'dispatch_reader'::regrole
) wide`

func TestEachColumnThatReferencesAReplayKeyIsListedAsWithheld(t *testing.T) {
	t.Parallel()
	rows, err := openTestStore(t).Pool.Query(t.Context(), `
select distinct f.conrelid::regclass || '.' || a.attname
  from pg_constraint f cross join lateral unnest(f.conkey, f.confkey) k(from_column, to_column)
  join pg_attribute a on a.attrelid = f.conrelid and a.attnum = k.from_column
  join pg_attribute r on r.attrelid = f.confrelid and r.attnum = k.to_column
 where f.contype = 'f' and f.confrelid = 'request_keys'::regclass and r.attname = 'idempotency_key'`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) == 0 {
		t.Fatal("no column references request_keys.idempotency_key, so this test shows nothing")
	}
	for _, name := range keys {
		if !slices.Contains(dispatchReaderNeverRead, name) {
			t.Errorf("%s references request_keys.idempotency_key, so it holds a replay key, and dispatchReaderNeverRead does not name it", name)
		}
	}
}

func TestTheReadRoleRunsTheOperatorsReads(t *testing.T) {
	t.Parallel()
	st := openEmptyTestStore(t)
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	readerSQL(t, tx, "revoke usage on schema public from public")
	for _, query := range []string{
		"select max(heartbeat_at), now() from public.server_processes",
		"select pg_database_size(current_database())",
		"select max(version), max(applied_at) from public.schema_migrations",
		"select type, count(*) from public.events group by type limit 1",
		"select * from public.event_delivery limit 1",
		"select * from public.event_delivery_outstanding limit 1",
		"select * from public.event_delivery_published limit 1",
		"select * from public.issues limit 1",
		"select id, owner, name, prefix, scopes, projects, created_at, last_used_at, revoked_at, revoked_by from public.agent_tokens limit 1",
		"select id, owner, name, prefix, scopes, created_at, last_used_at, revoked_at, revoked_by from public.agent_read_tokens limit 1",
		"select email, name, sub, member_kind, signed_in_at, confirmed_at, signin_epoch from public.people limit 1",
		"select issuer, subject, state, github_user_id, github_login, access_expires_at, refresh_expires_at from public.github_connections limit 1",
		"select person, issuer, subject, created_at, consumed_at from public.github_pending_links limit 1",
		"select login, origin, device_label, created_at from public.push_subscriptions limit 1",
		"select ok, error, read_at from public.legion_reads order by read_at desc, id desc limit 1",
		"select from_kind, from_id, kind, to_kind, to_id from public.graph_edges limit 1",
		"select count(*) from public.meaning_vectors",
		"select exists (select from public.embeddings where kind = 'issue' and embedding is not null and model is distinct from 'x')",
		"select repo, number, head_sha, state, merged_at from public.pull_request_heads order by event_at desc limit 5",
		"select issue_key, verdict, created_at from public.check_results order by created_at desc limit 5",
		"select pg_total_relation_size('public.events'), pg_relation_size('public.issues')",
		"select relid, last_autovacuum from pg_catalog.pg_stat_user_tables limit 1",
		"select * from public.agreements limit 1",
		"select * from public.answer_agreements limit 1",
		"select repo, id, group_id, verdict, started_at, ended_at from public.merge_bot_stagings limit 1",
		"select status from public.request_keys limit 1",
		"explain select ctid, kind, id from public.search_items limit 1",
		"select sum(words) / sum(items), min(counted_at) from public.search_item_lengths",
		"select xmin, ctid from public.events limit 1",
	} {
		if err := readAs(t, tx, role, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
	readerSQL(t, tx, "alter table projects add column new_secret text")
	readerSQL(t, tx, "alter table schema_migrations add column new_secret text")
	readerSQL(t, tx, "create table planted_reader_table (value text)")
	for _, query := range []string{
		"select new_secret from projects",
		"select * from projects",
		"select new_secret from schema_migrations",
		"select count(*) from planted_reader_table",
		"select endpoint from push_deliveries",
		"select auth from push_subscriptions",
		"select p256dh from push_subscriptions",
		"select token_hash from agent_tokens",
		"select htu from public.dpop_proofs",
		"select headers from public.request_keys",
		"select idempotency_key from public.request_keys",
		"select recovery from public.request_keys",
		"select request_digest from public.request_keys",
		"select response from public.request_keys",
	} {
		if err := readAs(t, tx, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s as a member of dispatch_reader: %v, want permission denied", query, err)
		}
		readerSQL(t, tx, query)
	}
}

func TestTheReadLoginCannotReadPendingCIFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openTestStore(t)
	seedContentProjects(t, st)
	execFixture(t, ctx, st, "set the source issues' project visibility", `update public.projects
		set visibility = case key when 'SEEDA' then 'public' else 'private' end
		where key in ('SEEDA', 'SEEDB')`)
	execFixture(t, ctx, st, "seed the task slots", `insert into public.workflow_task_slots (issue_key, task_key, task_id)
		values ('KEYCASE-1', 'build', 'build'), ('KEYCASE-2', 'build', 'build')`)
	execFixture(t, ctx, st, "seed the source attempts", `insert into public.workflow_task_attempts
		(issue_key, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
		values ('KEYCASE-1', 'build', 'build', gen_random_uuid(), 'SEEDB', 'reader-plan', 1, '{}'),
		       ('KEYCASE-2', 'build', 'build', gen_random_uuid(), 'SEEDA', 'reader-plan', 1, '{}')`)
	execFixture(t, ctx, st, "seed the failure rounds", `insert into public.workflow_task_failure_rounds
		(issue_key, inputs, members, failed, reports)
		select issue_key, array[id], array[id], array[id], '{}' from public.workflow_task_attempts
		where issue_key in ('KEYCASE-1', 'KEYCASE-2')`)
	execFixture(t, ctx, st, "seed both pending failures", `insert into public.workflow_task_pending_ci_failures
		(issue_key, source, round, repo, head, check_id, serial, ci_result_id, log_url, job_name, event_cursor)
		select fixture.issue_key, a.id, r.id, 'example/reader', repeat('a', 40), fixture.check_id,
		       1, fixture.check_id, fixture.log_url, fixture.job_name, 101
		from (values
			('KEYCASE-1', '101', 'https://ci.example.test/jobs/public', 'public build'),
			('KEYCASE-2', '102', 'https://ci.example.test/jobs/private', 'private build')
		) fixture(issue_key, check_id, log_url, job_name)
		join public.workflow_task_attempts a on a.issue_key = fixture.issue_key
		join public.workflow_task_failure_rounds r on r.issue_key = fixture.issue_key`)

	type failure struct {
		IssueKey, CheckID, LogURL, JobName string
	}
	fixtures := []failure{
		{"KEYCASE-1", "101", "https://ci.example.test/jobs/public", "public build"},
		{"KEYCASE-2", "102", "https://ci.example.test/jobs/private", "private build"},
	}
	const query = `select issue_key, check_id, log_url, job_name
		from public.workflow_task_pending_ci_failures where issue_key = $1`
	read := func(who string, q readerQuerier, issue string) ([]failure, error) {
		t.Helper()
		rows, err := q.Query(ctx, query, issue)
		var got []failure
		if err == nil {
			got, err = pgx.CollectRows(rows, pgx.RowToStructByPos[failure])
		}
		if refusal := ReadSQLState(err).PgError(); refusal != nil {
			t.Logf("%s reading pending failures for %s: SQLSTATE %s (%s)", who, issue, refusal.Code, refusal.Message)
		} else {
			t.Logf("%s reading pending failures for %s: rows=%+v error=%v", who, issue, got, err)
		}
		return got, err
	}
	for _, fixture := range fixtures {
		if got, err := read("fixture owner", st.Pool, fixture.IssueKey); err != nil || !slices.Equal(got, []failure{fixture}) {
			t.Fatalf("fixture owner read %+v (%v), want exactly the seeded failure %+v", got, err, fixture)
		}
	}

	login := "pending_ci_reader_" + randomDatabaseSuffix(t)
	password := randomDatabaseSuffix(t)
	execFixture(t, ctx, st, "create the direct reader login",
		"create role "+login+" login nosuperuser nocreaterole nobypassrls password "+QuoteLiteral(password))
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, st, login) })
	execFixture(t, ctx, st, "give the direct reader its production role",
		"grant dispatch_reader to "+login+" with inherit true, set false")
	config := st.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = login, password
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect as %s: %v", login, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })

	var current, session string
	var member, superuser, bypass, owner bool
	if err := conn.QueryRow(ctx, `select current_user, session_user,
		pg_has_role(current_user, 'dispatch_reader', 'usage'), r.rolsuper, r.rolbypassrls,
		pg_has_role(current_user, c.relowner, 'member')
		from pg_catalog.pg_roles r, pg_catalog.pg_class c
		where r.rolname = current_user and c.oid = 'public.workflow_task_pending_ci_failures'::regclass`).
		Scan(&current, &session, &member, &superuser, &bypass, &owner); err != nil {
		t.Fatalf("check the direct reader login: %v", err)
	}
	if current != login || session != login || !member || superuser || bypass || owner {
		t.Fatalf("direct reader effective=%q session=%q inherits dispatch_reader=%t superuser=%t bypassrls=%t owner member=%t",
			current, session, member, superuser, bypass, owner)
	}
	var visibleIssue string
	if err := conn.QueryRow(ctx, `select key from public.issues where key = 'KEYCASE-1'`).Scan(&visibleIssue); err != nil || visibleIssue != "KEYCASE-1" {
		t.Fatalf("direct reader %s read public issue %q (%v), want KEYCASE-1", login, visibleIssue, err)
	}
	for _, fixture := range fixtures {
		got, err := read(login, conn, fixture.IssueKey)
		if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("direct reader %s read pending failures for %s: rows=%+v error=%v, want SQLSTATE %s",
				login, fixture.IssueKey, got, err, pgerrcode.InsufficientPrivilege)
		}
	}
}

func TestTheRunnerGrantsTheReadRoleTheVersionTable(t *testing.T) {
	t.Parallel()
	st := openTestStore(t)
	columns := []string{"version", "applied_at", "name", "checksum", "applied_checksum"}
	if _, err := st.Pool.Exec(t.Context(), "revoke select ("+strings.Join(columns, ", ")+") on schema_migrations from dispatch_reader"); err != nil {
		t.Fatal(err)
	}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	for _, column := range columns {
		query := "select " + column + " from schema_migrations limit 0"
		if err := readAs(t, tx, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("without the runner's grant, %s as a member of dispatch_reader: %v, want permission denied", query, err)
		}
	}
	if err := readAs(t, tx, role, "select kind from component_depends limit 0"); err != nil {
		t.Fatalf("without the runner's grant, read component_depends.kind as a member of dispatch_reader: %v", err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(t.Context(), "alter table schema_migrations add column future_column text"); err != nil {
		t.Fatalf("add a column outside the runner's grant list: %v", err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx = readerTx(t, st)
	role = readerProbeRole(t, tx)
	query := "select " + strings.Join(columns, ", ") + " from schema_migrations limit 0"
	if err := readAs(t, tx, role, query); err != nil {
		t.Errorf("after the runner's migrate, %s as a member of dispatch_reader: %v", query, err)
	}
	if err := readAs(t, tx, role, "select future_column from schema_migrations limit 0"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("after the runner's migrate, read future_column as a member of dispatch_reader: %v, want permission denied", err)
	}
	if wide := readText(t, st, readerWideGrants); wide != "" {
		t.Errorf("after the runner's grant, dispatch_reader holds %s", wide)
	}
}

func TestABootWithTheVersionTableGrantedWritesNoCatalogRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := OpenLatestMigratedTestStore(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	const rows = `select string_agg(a.attname || '=' || a.xmin::text, ' ' order by a.attnum)
		from pg_attribute a where a.attrelid = 'schema_migrations'::regclass and a.attnum > 0 and not a.attisdropped`
	before := readText(t, st, rows)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if after := readText(t, st, rows); after != before {
		t.Errorf("a migrate with nothing to apply rewrote the version table's column rows: before %s, after %s", before, after)
	}
	if _, err := st.Pool.Exec(ctx, "revoke select (version) on schema_migrations from dispatch_reader"); err != nil {
		t.Fatal(err)
	}
	revoked := readText(t, st, rows)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if again := readText(t, st, rows); again == revoked {
		t.Errorf("control: with version's grant taken away, the next migrate wrote no column row (%s)", again)
	}
	if got := readText(t, st, "select has_column_privilege('dispatch_reader', 'schema_migrations', 'version', 'SELECT')::text"); got != "true" {
		t.Errorf("control: after the next migrate dispatch_reader reads version: %s", got)
	}
}
