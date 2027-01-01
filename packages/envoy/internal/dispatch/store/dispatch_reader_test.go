package store

import (
	"context"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const (
	readerGrantVersion                   = 20261224052013
	readerGrantFile                      = "20261224052013_dispatch_reader_columns.up.sql"
	readerTaskRunStartsGrantVersion      = 20261226015608
	readerRunReportsGrantVersion         = 20261227104800
	readerIssueListGrantVersion          = 20261228150000
	readerReplacedTextsGrantVersion      = 20261228183200
	readerReplayKeyCopiesVersion         = 20261230101500
	readerNewestOnMainAtTheCutoversMerge = 20261226082000
	searchUpkeepFirstVersion             = 20261224030000
	searchUpkeepLastVersion              = 20261224030651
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
	"github_connections.access_token",
	"github_connections.refresh_token",
	"github_pending_links.nonce",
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
	"workflow_launch_task_texts.text",
	"workflow_run_launches.binding_id",
	"workflow_run_report_acceptances.original_reply",
	"workflow_run_report_acceptances.request_digest",
	"workflow_run_report_acceptances.request_key",
	"workflow_run_report_refusals.request_digest",
	"workflow_run_report_refusals.request_key",
	"workflow_task_import_continuations.contents",
	"workflow_task_imports.contents",
	"workflow_task_slots.release_id",
}, readerFormerReplayGrants, readerFormerInvocationGrants, readerTaskTakeReplayWithheld, readerPendingCIWithheld)

var readerFormerInvocationGrants = []string{
	"request_invocation_steps.physical_key",
	"request_invocation_steps.step_key",
	"request_invocations.digest",
	"request_invocations.invocation_id",
}

var readerTaskWorkflowWithheld = slices.Concat([]string{
	"qualified_need_activation.fence",
	"workflow_run_report_acceptances.original_reply",
	"workflow_run_report_acceptances.request_digest",
	"workflow_run_report_acceptances.request_key",
	"workflow_run_report_refusals.request_digest",
	"workflow_run_report_refusals.request_key",
	"workflow_task_import_continuations.contents",
	"workflow_task_imports.contents",
	"workflow_task_slots.release_id",
}, readerTaskTakeReplayWithheld, readerPendingCIWithheld)

var readerColumnsOfReplacedTexts = []string{
	"server_processes.excerpts_owed_by_document",
	"server_processes.keyword_spec_vectors",
}

var withheldAfterTheCutover = append([]string{"merge_bot_build_journal.payload", "passkey_links.token_sha256", "search_records.acting_session", "session_moves.prior_registration_key_thumbprint", "workflow_launch_task_texts.text", "workflow_run_launches.binding_id", "messages.send_request_key"}, slices.Concat(readerTaskWorkflowWithheld, readerFormerInvocationGrants)...)

// readerSessionMoveLegacyColumns are the columns of 20261224082125_session_move_legacy_receipt that
// only 20261230035003_dispatch_reader_session_move_legacy_columns grants, so fresh version order
// leaves them unread before readerTaskRunStartsGrantVersion.
var readerSessionMoveLegacyColumns = []string{"session_moves.legacy_source_sandbox_uid", "session_moves.prior_registration_principal"}

var readerColumnsBeforeTheCutover = []string{"priority_members.newest_event_hour", "pull_request_heads.ci_read_whole_sha"}

var readerLegionFenceColumns = []string{
	"issue_role_holder_revisions.issue_key",
	"issue_role_holder_revisions.revision",
	"issue_role_holder_revisions.xid",
	"legion_fences.epoch",
	"legion_fences.project_key",
	"legion_fences.raised_at",
	"legion_fences.raised_by",
	"server_process_fence_protocols.fence_protocol",
	"server_process_fence_protocols.instance",
}

var readerRunReportColumns = []string{
	"duty_lease_generations.generation",
	"duty_lease_generations.name",
	"search_builtin_ranking.since",
	"search_builtin_ranking.singleton",
	"workflow_run_launch_seals.issue_key",
	"workflow_run_launch_seals.launch",
	"workflow_run_launch_seals.run_id",
	"workflow_run_launches.ended_at",
	"workflow_run_launches.execution_model",
	"workflow_run_launches.issue_key",
	"workflow_run_launches.kind",
	"workflow_run_launches.launch",
	"workflow_run_launches.place",
	"workflow_run_launches.retired",
	"workflow_run_launches.run_id",
	"workflow_run_launches.session",
	"workflow_run_launches.start_no",
	"workflow_run_launches.task",
	"workflow_run_reports.after_receipt",
	"workflow_run_reports.commit_id",
	"workflow_run_reports.failed_tasks",
	"workflow_run_reports.handoff_id",
	"workflow_run_reports.id",
	"workflow_run_reports.issue_key",
	"workflow_run_reports.launch",
	"workflow_run_reports.rating",
	"workflow_run_reports.rating_reason",
	"workflow_run_reports.reason",
	"workflow_run_reports.return_to",
	"workflow_run_reports.run_id",
	"workflow_run_reports.seq",
	"workflow_run_reports.state",
	"workflow_run_reports.summary",
	"workflow_run_reports.verdict",
}

var readerSearchColumns = []string{
	"meaning_vectors.comment_bits",
	"meaning_vectors.document_bits",
	"meaning_vectors.text_repeat",
	"meaning_vectors_repeat_queue.id",
	"meaning_vectors_repeat_queue.kind",
	"meaning_vectors_repeat_queue.owner_id",
	"meaning_vectors_repeat_queue.project_key",
	"meaning_vectors_repeat_queue.queued_at",
	"meaning_vectors_residency.epoch",
	"meaning_vectors_residency.graph_filenode",
	"meaning_vectors_residency.graph_oid",
	"meaning_vectors_residency.partition_filenode",
	"meaning_vectors_residency.partition_oid",
	"meaning_vectors_residency.read_at",
	"meaning_vectors_residency_epochs.epoch",
	"meaning_vectors_residency_epochs.server_started",
	"meaning_vectors_residency_epochs.singleton",
	"meaning_vectors_stale_sweep.after_kind",
	"meaning_vectors_stale_sweep.after_owner",
	"meaning_vectors_stale_sweep.done",
	"meaning_vectors_stale_sweep.done_at",
	"meaning_vectors_stale_sweep.singleton",
	"related_checks.cross_project_drop_reason",
	"related_checks.cross_project_dropped",
	"related_checks.cross_project_ms",
	"search_records.degraded",
	"search_records.degraded_cause",
}

var issueListVersions = []int{20261204160000, 20261218234549, issueListTimesVersion}

var readerIssueListColumns = []string{
	"issue_continuation_keys.chunk",
	"issue_continuation_keys.continuation_id",
	"issue_continuation_keys.keys",
	"issue_continuations.created_at",
	"issue_continuations.expires_at",
	"issue_continuations.filters",
	"issue_continuations.id",
	"issue_continuations.owner",
	"issue_continuations.path",
	"issue_continuations.projects",
	"issue_continuations.route",
	"issue_continuations.total",
	"issue_list_times.closed_at",
	"issue_list_times.key",
	"issue_list_times.updated_at",
}

var readerTaskWorkflowColumnsBeforeTheAdditiveGrant = []string{
	"check_result_supersessions.created_at", "check_result_supersessions.earlier_context",
	"check_result_supersessions.earlier_result_id", "check_result_supersessions.later_context",
	"check_result_supersessions.later_result_id",
	"check_result_supersessions.legacy_branches_attested", "check_result_supersessions.reason",
	"check_result_supersessions.recorded_by",
	"check_results.recorded_at", "check_results.run_branch",
	"check_states.ci_job_name", "check_states.ci_log_url", "check_states.ci_result_id",
	"issue_close_requests.actor", "issue_close_requests.answered_at",
	"issue_close_requests.children", "issue_close_requests.code",
	"issue_close_requests.expected_revision", "issue_close_requests.issue_key",
	"issue_close_requests.outcome", "issue_close_requests.reason",
	"issue_close_requests.request_id", "issue_close_requests.revision",
	"repository_default_branch_read_retries.repo",
	"repository_default_branch_read_retries.retry_at",
	"repository_default_branches.default_branch", "repository_default_branches.read_at",
	"repository_default_branches.repo",
	"workflow_nodes.plan_cancellation_answers",
	"workflow_people_waits.acknowledged_event", "workflow_people_waits.ask_id",
	"workflow_people_waits.ask_revision", "workflow_people_waits.declaration_event",
	"workflow_people_waits.id", "workflow_people_waits.issue_key",
	"workflow_run_launches.agent_key", "workflow_run_launches.end_result",
	"workflow_run_launches.placement", "workflow_run_launches.readiness_revision",
	"workflow_run_launches.team_lifecycle_event_id",
	"workflow_run_reports.check_serial", "workflow_run_reports.historical_body",
	"workflow_run_reports.result_pull_request", "workflow_run_reports.task_decision",
	"workflow_task_attempt_inputs.attempt", "workflow_task_attempt_inputs.attests",
	"workflow_task_attempt_inputs.input_attempt", "workflow_task_attempt_inputs.issue_key",
	"workflow_task_attempts.failure_round", "workflow_task_attempts.fix_check",
	"workflow_task_attempts.id", "workflow_task_attempts.issue_key",
	"workflow_task_attempts.plan_id", "workflow_task_attempts.plan_version",
	"workflow_task_attempts.previous_attempt", "workflow_task_attempts.started_at",
	"workflow_task_attempts.task", "workflow_task_attempts.task_id",
	"workflow_task_attempts.task_key", "workflow_task_attempts.team_project",
	"workflow_task_attempts.team_run",
	"workflow_task_carried_heads.base_ref", "workflow_task_carried_heads.base_sha",
	"workflow_task_carried_heads.head_sha", "workflow_task_carried_heads.issue_key",
	"workflow_task_carried_heads.pull_request", "workflow_task_carried_heads.receipt_id",
	"workflow_task_carried_heads.repository",
	"workflow_task_ci_failures.check_id", "workflow_task_ci_failures.ci_result_id",
	"workflow_task_ci_failures.fix", "workflow_task_ci_failures.head",
	"workflow_task_ci_failures.issue_key", "workflow_task_ci_failures.job_name",
	"workflow_task_ci_failures.log_url", "workflow_task_ci_failures.repo",
	"workflow_task_ci_failures.round", "workflow_task_ci_failures.serial",
	"workflow_task_ci_failures.source",
	"workflow_task_defects.attempt", "workflow_task_defects.issue_key",
	"workflow_task_defects.receipt",
	"workflow_task_failure_rounds.failed", "workflow_task_failure_rounds.finished_at",
	"workflow_task_failure_rounds.id", "workflow_task_failure_rounds.inputs",
	"workflow_task_failure_rounds.issue_key", "workflow_task_failure_rounds.members",
	"workflow_task_failure_rounds.merged_into", "workflow_task_failure_rounds.released",
	"workflow_task_failure_rounds.reports",
	"workflow_task_imports.import_id", "workflow_task_imports.imported_at",
	"workflow_task_imports.issue_key", "workflow_task_imports.plan_id",
	"workflow_task_issue_lifecycle.id", "workflow_task_issue_lifecycle.issue_key",
	"workflow_task_issue_lifecycle.seq", "workflow_task_issue_lifecycle.stops_work",
	"workflow_task_pull_requests.issue_key", "workflow_task_pull_requests.number",
	"workflow_task_pull_requests.original_author", "workflow_task_pull_requests.original_branch",
	"workflow_task_pull_requests.repo", "workflow_task_pull_requests.task_key",
	"workflow_task_slots.archive", "workflow_task_slots.attempt",
	"workflow_task_slots.cancel_reason", "workflow_task_slots.cancelled",
	"workflow_task_slots.closed_at", "workflow_task_slots.fixes_defect",
	"workflow_task_slots.issue_key", "workflow_task_slots.readiness_revision",
	"workflow_task_slots.result_attempt", "workflow_task_slots.task_id",
	"workflow_task_slots.task_key",
	"workflow_task_take_requests.attempt", "workflow_task_take_requests.issue_key",
	"workflow_task_take_requests.readiness_revision", "workflow_task_take_requests.request_id",
	"workflow_task_take_requests.task_key", "workflow_task_take_requests.team_project",
	"workflow_task_take_requests.team_run",
	"workflow_task_waits.attempt", "workflow_task_waits.declared_at",
	"workflow_task_waits.ended_at", "workflow_task_waits.id", "workflow_task_waits.issue_key",
	"workflow_task_waits.launch", "workflow_task_waits.session", "workflow_task_waits.waiting_on",
	"workflow_task_waits.wake_at",
}

const readerColumnCensus = `
select c.relname || '.' || a.attname, has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')
  from pg_class c join pg_namespace n on n.oid = c.relnamespace
  join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
 where n.nspname = 'public' and c.relkind in ('r', 'p', 'v', 'm', 'f') and not c.relispartition
   and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
 order by 1`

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

const ensureReaderRoleSQL = `do $$ begin
  if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin; end if;
exception when duplicate_object or unique_violation then null; end $$;`

func readerSQL(t *testing.T, tx pgx.Tx, sql string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func grantReaderUnread(t *testing.T, tx pgx.Tx, names []string) {
	t.Helper()
	unread := unreadColumns(readColumnCensus(t, tx))
	for _, name := range names {
		if !slices.Contains(unread, name) {
			t.Errorf("before its grant the census finds %v unread, want %s among them", unread, name)
			continue
		}
		table, column, _ := strings.Cut(name, ".")
		readerSQL(t, tx, "grant select ("+column+") on "+table+" to dispatch_reader")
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

// TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration: a migration that adds a column or a
// table grants the read role the columns it may read. The read role dispatch_reader reads by
// column, and only the columns a migration grants it by name
// (20261224052013_dispatch_reader_columns); a deployment makes its operators' read-only login a
// member. A column a migration adds, and a table or a view it makes, are unreadable to the role
// until a migration grants them: write "grant select (<column>, ...) on <table> to
// dispatch_reader;" in the migration that adds them. Grant no column that holds a credential, a
// key, a token or its hash, and name it in dispatch_reader_test.go's dispatchReaderNeverRead; the
// tests of that file whose names start with TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema
// check withheld credentials and safe-column access in fresh and deployed-late migration order, and
// with the cutover before a migration that has a lower number. Grant the role nothing else: no
// table privilege, no write, no sequence, no default privilege and no membership. A table
// privilege, a default privilege and a membership each reach a later column too.
//
// schema_migrations and index_build_declarations are the runner's tables, so the runner grants the
// role their named columns after each run's migrations, also a run that applies none
// (read_role.go). It grants only the columns it holds with grant option, so a migrating login that
// neither owns a runner table nor holds its columns with grant option grants nothing on it, rather
// than failing the run.
//
// The cutover grants the named columns of earlier migrations, and an approved later column where a
// deployed database has it already. The later grant migrations grant the rest,
// 20261226015608_dispatch_reader_task_run_starts, 20261227104800_dispatch_reader_run_report_columns
// and 20261228233500_dispatch_reader_meaning_vector_columns among them, and no grants Job runs
// after them. The newest baseline holds the cutover, so a fresh database, and a deployed one that
// has run the cutover, run a migration that merges late, with a lower number than 20261224052013,
// after the cutover, and the cutover grants nothing of what such a migration adds. So the migration
// grants its columns itself where the role exists, as 20261223090100_event_recipients does, or a
// later migration grants them. A deployed database that has not run the cutover runs such a
// migration before it, and the cutover revokes the role's privileges on every table and sequence of
// schema public, and its default privileges, before it grants its own columns, so there the
// migration's columns stay readable only where the cutover names them or a later migration grants
// them. A deployed database also keeps a column that only an earlier text of an edited migration
// made, and a fresh database never shows it: grant it where it stands, and test the grant on a
// database that holds the column. The cutover grants a table only where it stands, so a release
// that first drops a table does not stop it.
func TestTheReadRoleReadsEveryColumnButTheWithheldAtItsMigration(t *testing.T) {
	t.Parallel()
	st := openMigratedTestStore(t, migrationBefore(t, readerGrantVersion))
	if err := st.MigrateThrough(t.Context(), readerGrantVersion); err != nil {
		t.Fatal(err)
	}
	tx := readerTx(t, st)
	grantReaderUnread(t, tx, readerLegionFenceColumns)
	columns := readColumnCensus(t, tx)
	want := slices.Concat(readerSearchColumns, readerIssueListColumns, readerColumnsBeforeTheCutover)
	slices.Sort(want)
	if unread := unreadColumns(columns); !slices.Equal(unread, want) {
		t.Errorf("reader cannot read %v at the cutover, want %v alone; name non-secret columns in the grant migration", unread, want)
	}
	if !columns["schema_migrations.version"] {
		t.Error("reader cannot read schema_migrations.version after the runner's migrate")
	}
	for _, name := range dispatchReaderNeverRead {
		if _, exists := columns[name]; !exists && !slices.Contains(withheldAfterTheCutover, name) {
			t.Errorf("the census at the cutover did not find the withheld column %s", name)
		}
	}
	if got := readableCredentials(columns); !slices.Equal(got, readerFormerReplayGrants) {
		t.Errorf("at the original cutover, reader can read withheld columns %v, want %v", got, readerFormerReplayGrants)
	}
	readerSQL(t, tx, "grant select (token_hash) on agent_tokens to dispatch_reader")
	wantWithTokenHash := slices.Concat([]string{"agent_tokens.token_hash"}, readerFormerReplayGrants)
	if got := readableCredentials(readColumnCensus(t, tx)); !slices.Equal(got, wantWithTokenHash) {
		t.Errorf("control: census found readable credentials %v, want %v", got, wantWithTokenHash)
	}
}

func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterACutoverBeforeTheSearchUpkeepTables(t *testing.T) {
	t.Parallel()
	requireNoWithheldColumnOnTheNewestSchema(t)
}

func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaInVersionOrder(t *testing.T) {
	t.Parallel()
	requireNoWithheldColumnOnTheNewestSchema(t)
}

func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterALateCutover(t *testing.T) {
	t.Parallel()
	requireNoWithheldColumnOnTheNewestSchema(t)
}

func TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterACutoverBeforeTheIssueListTables(t *testing.T) {
	t.Parallel()
	requireNoWithheldColumnOnTheNewestSchema(t)
}

func requireNoWithheldColumnOnTheNewestSchema(t *testing.T) {
	t.Helper()
	historyOf := map[string]string{}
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
	withheld := slices.Concat(readerTaskWorkflowWithheld, readerFormerReplayGrants, readerFormerInvocationGrants, []string{"search_records.acting_session"})
	expectFormerReplayGrants := func(t *testing.T, tx pgx.Tx, role string, columns map[string]bool) {
		t.Helper()
		if got := readableCredentials(columns); !slices.Equal(got, readerFormerReplayGrants) {
			t.Errorf("before the correction, reader can read withheld columns %v, want %v", got, readerFormerReplayGrants)
		}
		for _, name := range readerFormerReplayGrants {
			table, column, _ := strings.Cut(name, ".")
			query := "select " + column + " from public." + table + " limit 1"
			if err := readAs(t, tx, role, query); err != nil {
				t.Errorf("before the correction, %s as a member of dispatch_reader: %v", query, err)
			}
		}
	}
	for _, history := range []struct {
		name string
		test func(*testing.T)
		open func(*testing.T) *Store
	}{
		{name: "deployed cutover before the search upkeep tables", test: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterACutoverBeforeTheSearchUpkeepTables, open: func(t *testing.T) *Store {
			st := openMigratedTestStore(t, migrationBefore(t, searchUpkeepFirstVersion))
			if _, err := st.applyPending(t.Context(), shippedMigrations(t), func(version int) bool {
				return version > searchUpkeepLastVersion && version <= readerGrantVersion
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return st
		}},
		{name: "fresh version order", test: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaInVersionOrder, open: func(t *testing.T) *Store {
			before := migrationBefore(t, readerGrantVersion)
			st := openMigratedTestStore(t, before)
			applyAbove(t, st, migratedTemplates.migrations(t), before, migrationBefore(t, readerTaskRunStartsGrantVersion))
			if err := st.MigrateThrough(t.Context(), migrationBefore(t, readerTaskRunStartsGrantVersion)); err != nil {
				t.Fatal(err)
			}
			tx := readerTx(t, st)
			wantUnread := slices.Concat(readerRunReportColumns, readerIssueListColumns, readerColumnsBeforeTheCutover, readerTaskWorkflowColumnsBeforeTheAdditiveGrant, readerSessionMoveLegacyColumns, []string{
				"artifact_version_forms.task_run_starts",
				"issue_folds.key",
				"issue_folds.key_folded",
				"issue_folds.project_key",
				"issue_folds.title_folded",
				"issues_never_appended.key",
				"pull_request_heads.commit_keys",
				"pull_request_heads.commit_keys_base",
				"pull_request_heads.commit_keys_head",
				"pull_request_heads.commit_keys_version",
				"pull_request_heads.commit_trailer_keys",
				"pull_request_heads.read_inputs_digest",
			})
			wantUnread = append(wantUnread, readerLegionFenceColumns...)
			wantUnread = append(wantUnread, readerSearchColumns...)
			slices.Sort(wantUnread)
			columns := readColumnCensus(t, tx)
			if unread := unreadColumns(columns); !slices.Equal(unread, wantUnread) {
				t.Errorf("before the additive grant the census finds %v unread, want %v", unread, wantUnread)
			}
			role := readerProbeRole(t, tx)
			expectFormerReplayGrants(t, tx, role, columns)
			if err := readAs(t, tx, role, "select task_run_starts from public.artifact_version_forms limit 1"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("before the additive grant, read task_run_starts as a member of dispatch_reader: %v, want permission denied", err)
			}
			if err := readAs(t, tx, role, headRead); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("before the additive grant, %s as a member of dispatch_reader: %v, want permission denied", headRead, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return st
		}},
		{name: "deployed cutover late", test: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterALateCutover, open: func(t *testing.T) *Store {
			st := openMigratedTestStore(t, migrationBefore(t, readerGrantVersion))
			execScript(t, t.Context(), st, "create the read role", ensureReaderRoleSQL)
			execFixture(t, t.Context(), st, "add the columns of the replaced texts", `
				alter table server_processes add column keyword_spec_vectors integer not null default 0;
				alter table server_processes add column excerpts_owed_by_document boolean;
			`)
			if _, err := st.applyPending(t.Context(), shippedMigrations(t), func(version int) bool {
				return version > readerGrantVersion && version <= readerNewestOnMainAtTheCutoversMerge &&
					version != readerTaskRunStartsGrantVersion && version != readerRunReportsGrantVersion
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.MigrateThrough(t.Context(), readerGrantVersion); err != nil {
				t.Fatal(err)
			}
			tx := readerTx(t, st)
			role := readerProbeRole(t, tx)
			expectFormerReplayGrants(t, tx, role, readColumnCensus(t, tx))
			if err := readAs(t, tx, role, "select task_run_starts from public.artifact_version_forms limit 1"); err != nil {
				t.Errorf("after the late cutover, read task_run_starts as a member of dispatch_reader: %v", err)
			}
			if err := readAs(t, tx, role, headRead); err != nil {
				t.Errorf("after the late cutover, %s as a member of dispatch_reader: %v", headRead, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.MigrateThrough(t.Context(), migrationBefore(t, readerReplacedTextsGrantVersion)); err != nil {
				t.Fatal(err)
			}
			tx = readerTx(t, st)
			unreadBefore := unreadColumns(readColumnCensus(t, tx))
			unreadProcesses := slices.DeleteFunc(slices.Clone(unreadBefore), func(name string) bool {
				return !strings.HasPrefix(name, "server_processes.")
			})
			if !slices.Equal(unreadProcesses, readerColumnsOfReplacedTexts) {
				t.Errorf("before the grant of the replaced texts' columns the process census finds %v unread, want %v", unreadProcesses, readerColumnsOfReplacedTexts)
			}
			if err := readAs(t, tx, readerProbeRole(t, tx), everyProcess); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("before the grant of the replaced texts' columns, %s as a member of dispatch_reader: %v, want permission denied", everyProcess, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.MigrateThrough(t.Context(), readerReplacedTextsGrantVersion); err != nil {
				t.Fatal(err)
			}
			tx = readerTx(t, st)
			wantUnread := slices.DeleteFunc(unreadBefore, func(name string) bool {
				return slices.Contains(readerColumnsOfReplacedTexts, name)
			})
			if unread := unreadColumns(readColumnCensus(t, tx)); !slices.Equal(unread, wantUnread) {
				t.Errorf("the grant of the replaced texts changed the unread census to %v, want %v", unread, wantUnread)
			}
			if err := readAs(t, tx, readerProbeRole(t, tx), everyProcess); err != nil {
				t.Errorf("after the grant of the replaced texts' columns, %s as a member of dispatch_reader: %v", everyProcess, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return st
		}},
		{name: "deployed cutover before the issue-list tables", test: TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchemaAfterACutoverBeforeTheIssueListTables, open: func(t *testing.T) *Store {
			st := openMigratedTestStore(t, migrationBefore(t, issueListVersions[0]))
			if _, err := st.applyPending(t.Context(), shippedMigrations(t), func(version int) bool {
				return version < readerIssueListGrantVersion && !slices.Contains(issueListVersions, version)
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.MigrateThrough(t.Context(), migrationBefore(t, readerIssueListGrantVersion)); err != nil {
				t.Fatal(err)
			}
			tx := readerTx(t, st)
			unreadBefore := unreadColumns(readColumnCensus(t, tx))
			unreadLists := slices.DeleteFunc(slices.Clone(unreadBefore), func(name string) bool {
				return !slices.Contains(readerIssueListColumns, name)
			})
			if !slices.Equal(unreadLists, readerIssueListColumns) {
				t.Errorf("before the issue-list grant the census finds %v of its columns unread, want %v", unreadLists, readerIssueListColumns)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.MigrateThrough(t.Context(), readerIssueListGrantVersion); err != nil {
				t.Fatal(err)
			}
			tx = readerTx(t, st)
			wantUnread := slices.DeleteFunc(unreadBefore, func(name string) bool {
				return slices.Contains(readerIssueListColumns, name)
			})
			if unread := unreadColumns(readColumnCensus(t, tx)); !slices.Equal(unread, wantUnread) {
				t.Errorf("the issue-list grant changed the unread census to %v, want %v", unread, wantUnread)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			return st
		}},
	} {
		if history.test == nil {
			t.Fatalf("the history %q names no test of its own", history.name)
		}
		test := runtime.FuncForPC(reflect.ValueOf(history.test).Pointer()).Name()
		test = test[strings.LastIndex(test, ".")+1:]
		if !strings.HasPrefix(test, "TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema") {
			t.Fatalf("the history %q names %s, which runs no history of this list", history.name, test)
		}
		if other, taken := historyOf[test]; taken {
			t.Fatalf("the histories %q and %q both name %s", other, history.name, test)
		}
		historyOf[test] = history.name
		if test != t.Name() {
			continue
		}
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			tx := readerTx(t, history.open(t))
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
				"select task_base_refresh_after, task_base_route_event_at, task_base_route_read_at, task_repository_refresh_after, verified_repository_pull_repository_id, verified_repository_pull_request_id from public.pull_request_heads limit 1",
				"select verified_cross_repository, verified_pull_repository_id, verified_pull_request_id, verified_repository_head_sha, verified_repository_event_at, verified_repository_received_at from public.pull_request_window_facts limit 1",
				"select verified_pull_repository_id, verified_pull_request_id from public.merge_bot_pull_request_claims limit 1",
				"select activated_at, singleton from public.qualified_need_activation",
				"select key_owner, receipt_id, submitter_session from public.workflow_run_report_acceptances limit 1",
				"select code, issue_key, key_owner, launch, reason, run_id, status, submitter_session from public.workflow_run_report_refusals limit 1",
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
				"workflow_run_report_refusals.submitter_session",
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
		})
	}
	if historyOf[t.Name()] == "" {
		t.Fatal("no history names this test")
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

func TestTheReadRoleHasItsColumnsAgainAfterADownFileAndAMigrate(t *testing.T) {
	t.Parallel()
	for down, column := range map[string]string{
		"20261220171500_issue_list_times":    "issue_list_times.key",
		"20261228154500_request_invocations": "request_invocations.invocation_id",
	} {
		t.Run(down, func(t *testing.T) {
			t.Parallel()
			st := openTestStore(t)
			if err := runDownScript(t, st, down, psqlStops); err != nil {
				t.Fatal(err)
			}
			if _, left := readColumnCensus(t, st.Pool)[column]; left {
				t.Fatalf("control: the down file left %s in place", column)
			}
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			columns := readColumnCensus(t, st.Pool)
			if _, made := columns[column]; !made {
				t.Fatalf("the migrate after the down file did not make %s again", column)
			}
			if unread := unreadColumns(columns); len(unread) > 0 {
				t.Errorf("after the down file and a migrate, reader cannot read %v", unread)
			}
			if got := readableCredentials(columns); len(got) > 0 {
				t.Errorf("after the down file and a migrate, reader can read %v", got)
			}
		})
	}
}

func TestTheReadRoleReadsNoReplayKeyThatAnOlderReleaseStoredInTheAnswersHeaders(t *testing.T) {
	t.Parallel()
	before := migrationBefore(t, readerReplayKeyCopiesVersion)
	st := openMigratedTestStore(t, before)
	if _, err := st.Pool.Exec(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status, headers)
		values ('alice', 'planted-key', 'digest', 'POST', '/api/v1/issues', null, 201, '{"Content-Type":["application/json"],"Idempotency-Key":["planted-key"]}')`); err != nil {
		t.Fatal(err)
	}
	read := func() (string, error) {
		tx := readerTx(t, st)
		readerSQL(t, tx, "set local role "+readerProbeRole(t, tx))
		var key string
		err := tx.QueryRow(t.Context(), `select coalesce(headers #>> '{Idempotency-Key,0}', '') from public.request_keys`).Scan(&key)
		if rollback := tx.Rollback(t.Context()); rollback != nil {
			t.Fatal(rollback)
		}
		return key, err
	}
	if key, err := read(); err != nil || key != "planted-key" {
		t.Fatalf("control: before the migration a member of dispatch_reader reads the key %q (%v), want the planted one", key, err)
	}
	if err := st.MigrateThrough(t.Context(), readerReplayKeyCopiesVersion); err != nil {
		t.Fatal(err)
	}
	if key, err := read(); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("after the migration a member of dispatch_reader reads the key %q (%v), want permission denied", key, err)
	}
}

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

func TestTheReadRoleMigrationEndsTheFormerGrants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openMigratedTestStore(t, migrationBefore(t, readerGrantVersion))
	execScript(t, ctx, st, "grant the read role what it held before", ensureReaderRoleSQL+`
		grant select on all tables in schema public to dispatch_reader;
		alter default privileges grant select on tables to dispatch_reader;
		alter default privileges grant usage on schemas to dispatch_reader;
	`)
	asReader := func(query string) string {
		t.Helper()
		tx := readerTx(t, st)
		readerSQL(t, tx, "set local role "+readerProbeRole(t, tx))
		var got string
		if err := tx.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := asReader(readerLiveCheck); strings.HasPrefix(got, "0|") || !strings.HasSuffix(got, "|true") {
		t.Fatalf("control: before the migration a member of dispatch_reader reads %s through the live check, want table privileges and column privileges", got)
	}
	before := readText(t, st, readerWideGrants)
	for _, want := range []string{"table issues", "default r", "default n"} {
		if !strings.Contains(before, want) {
			t.Fatalf("control: the former grants read %q, want %q among them", before, want)
		}
	}
	if err := st.MigrateThrough(ctx, readerGrantVersion); err != nil {
		t.Fatal(err)
	}
	if after := readText(t, st, readerWideGrants); after != "" {
		t.Errorf("after the migration dispatch_reader still holds %s", after)
	}
	if got := asReader(readerLiveCheck); got != "0|true" {
		t.Errorf("after the migration a member of dispatch_reader reads %s through the live check, want 0|true", got)
	}
	if got := readText(t, st, `select concat_ws('|',
		has_column_privilege('dispatch_reader', 'public.agent_tokens', 'token_hash', 'SELECT'),
		has_column_privilege('dispatch_reader', 'public.issues', 'title', 'SELECT'))`); got != "f|t" {
		t.Errorf("token_hash|title readable = %s, want f|t", got)
	}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	readerSQL(t, tx, "create table planted_reader_table (client_secret text)")
	if err := readAs(t, tx, role, "select client_secret from planted_reader_table"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("a table made after the migration reads %v to a member of dispatch_reader, want permission denied", err)
	}
}

const readerLiveCheck = `select (select count(*) from information_schema.table_privileges where grantee = 'dispatch_reader')::text
	|| '|' || (select count(*) > 0 from information_schema.column_privileges where grantee = 'dispatch_reader')::text`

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
	st := openEmptyTestStore(t)
	applyTheFilesThrough(t, st, readerGrantVersion)
	columns := []string{"version", "applied_at", "name", "checksum", "applied_checksum"}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	for _, column := range columns {
		query := "select " + column + " from schema_migrations limit 0"
		if err := readAs(t, tx, role, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("after applying the migration files alone, %s as a member of dispatch_reader: %v, want permission denied", query, err)
		}
	}
	if err := readAs(t, tx, role, "select kind from component_depends limit 0"); err != nil {
		t.Fatalf("after applying the migration files alone, read component_depends.kind as a member of dispatch_reader: %v", err)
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

// applyTheFilesThrough applies every shipped file through version to st's empty database, one at
// a time in version order and at its text in this build, the files the baseline covers included:
// a database the pre-baseline set partly migrated still runs those files, not the baseline. Each
// file runs as the down-file ladder runs it, after the runner's per-step ledger check
// (applyRecheckingForTemplate): a file that writes a wrong row of schema_migrations fails the test
// at the next file, as it fails the runner, even when a later file puts the row right. The runner's
// per-step lock and pin are not what the test's first check is about.
func applyTheFilesThrough(t *testing.T, st *Store, version int) {
	t.Helper()
	if err := applyAboveWith(context.Background(), st, shippedMigrations(t), 0, version, applyRecheckingForTemplate); err != nil {
		t.Fatal(err)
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

func TestEachRankHistoryEndsWithTheReadRolesColumns(t *testing.T) {
	t.Parallel()
	for _, first := range []bool{false, true} {
		t.Run(map[bool]string{false: "the setting never run", true: "the column's first text run"}[first], func(t *testing.T) {
			t.Parallel()
			st := openBeforeTheRankOrderSetting(t, first)
			if err := st.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			tx := readerTx(t, st)
			columns := readColumnCensus(t, tx)
			if unread := unreadColumns(columns); len(unread) > 0 {
				t.Errorf("reader cannot read %v after the history's migrate", unread)
			}
			if got := readableCredentials(columns); len(got) > 0 {
				t.Errorf("reader can read credentials %v", got)
			}
			if _, legacy := columns["projects.rank_order"]; legacy != first {
				t.Fatalf("projects.rank_order exists = %v, want %v", legacy, first)
			}
			if !first {
				return
			}
			readerSQL(t, tx, "revoke select (rank_order) on projects from dispatch_reader")
			if unread := unreadColumns(readColumnCensus(t, tx)); !slices.Equal(unread, []string{"projects.rank_order"}) {
				t.Errorf("control: with rank_order's grant taken away the census finds %v, want projects.rank_order alone", unread)
			}
		})
	}
}
