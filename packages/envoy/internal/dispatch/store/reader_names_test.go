package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// The words of the planted agent, its id, title, host and directory, and those of the private project, its key, its name
// and the title of its issue, stand nowhere else.
const (
	plantedID        = "quillfeatheragent"
	plantedTitle     = "zephyrinetitle"
	plantedHost      = "marmaladehost"
	plantedDirectory = "gossamerdirectory"
	plantedProject   = "VELLUM"
	plantedIssue     = plantedProject + "-7"
	plantedName      = "obsidianworks"
	plantedSubject   = "larkspursubject"
	plantedWords     = plantedID + "|" + plantedTitle + "|" + plantedHost + "|" + plantedDirectory + "|vellum|" + plantedName + "|" + plantedSubject
	plantedActor     = `{"kind":"session","id":"` + plantedID + `","origin":{"host":"` + plantedHost + `","machine":"` + plantedHost +
		`","cwd":"/` + plantedDirectory + `","session_title":"` + plantedTitle + `"},"project":"` + plantedProject + `","project_name":"` + plantedName +
		`","issue_key":"` + plantedIssue + `","title":"` + plantedSubject + `"}`
)

type plantedAgent struct {
	name, project string
	stored        bool
}

var hiddenAgents = []plantedAgent{
	{name: "of a private project", project: plantedProject, stored: true},
	{name: "of no project", stored: true},
	{name: "of which nothing is known"},
}

// readerPlants are the values that a constraint of a table wants in place of the agent alone, with what must stand
// beside them. Two columns that no row holds together are planted on two rows.
var readerPlants = map[string]string{
	"artifact_deletions.deleted_by": `'ACTOR', deleted_at = now()`,
	"artifacts.session_id": `'` + plantedID + `', ref_key = 'agent/` + plantedID + `/notes', issue_key = null, project_key = null, role = null
		where id = (select id from public.artifacts order by id limit 1)`,
	"asks.answer":   `'{"user":"owner","act":{"session":"` + plantedID + `"}}', state = 'answered' where id = (select id from public.asks order by id limit 1)`,
	"asks.approval": plantedApproval,
	"asks.resolution": `'{"kind":"resolved","actor":ACTOR}', state = 'resolved'
		where id = (select id from public.asks order by id desc limit 1)`,
	"block_refs.from_node":                `'agent/` + plantedID + `/notes#b-1'`,
	"comment_list_marks.issue_key":        `'` + plantedIssue + `', artifact_id = null`,
	"comment_watermarks.issue_key":        `'` + plantedIssue + `', artifact_id = null`,
	"comment_fallback_copies.destination": `'notifications.agent.` + plantedID + `.' || ctid::text`,
	"comment_fallback_copies.target": `'session:` + plantedID + `', session_id = null
		where ctid = (select min(ctid) from public.comment_fallback_copies)`,
	"delivery_pull_requests.attribution_title_keys": `array['` + plantedIssue + `'], attribution_cited_issues = '{}', attribution_branch_keys = '{}', attribution_commit_keys = '{}'`,
	"document_blocks.node_id":                       `'agent/` + plantedID + `/notes#b-1'`,
	"document_edit_notices.last_editor":             `'ACTOR', due_at = now()`,
	"events.issue_key":                              `'` + plantedIssue + `', project_key = null, artifact_id = null where id = (select max(id) from public.events)`,
	"events.project_key":                            `'` + plantedProject + `', issue_key = null, artifact_id = null where id = (select min(id) from public.events)`,
	"issues.claimed_by":                             `'ACTOR', claimed_at = now()`,
	"merge_bot_stagings.members":                    `'[ACTOR]'`,
	"near_copy_checks.issue_key":                    `'` + plantedIssue + `', outcome = 'passed', reason = null, spec = null`,
	"spec_check_run_reads.reason":                   `'` + plantedIssue + `', outcome = 'refused', reason_code = 'REFUSED', results = 0`,
	"request_keys.response":                         `convert_to('ACTOR', 'UTF8'), status = 200`,
	"request_keys.headers":                          `'ACTOR', status = 200`,
}

const plantedApproval = `'{"artifact_id":"00000000-0000-0000-0000-000000000001","name":"spec","version":1,"requested_version":1,"approved":{"by":ACTOR},
	"documents":[{"artifact_id":"00000000-0000-0000-0000-000000000001","name":"spec","version":1,"requested_version":1}]}', kind = 'approval'
	where id = (select id from public.asks order by id desc limit 1)`

// postWords are the words of a comment or a message. Dispatch itself writes some of them, and the rows of those go.
const postWords = "words of a comment or a message"

// readerOtherText names the text columns in which neither an agent nor the key of another project stands but by the choice
// of whoever typed it, by what they hold. A name stands for the column of each table that has one, and table.column for one
// column.
var readerOtherText = map[string]string{
	"a person, or a group of persons":                                                           `asked_by asked_of asked_of_by assignee author author_login card_person default_assignee email github_login group_name holder_subject issuer kept_by login owner person population_authors principal reviewer status_creator_login sub`,
	"a word that the server chooses from a few":                                                 `accepted_as action actor_kind after_kind apply_step_conclusion approval_check_conclusion approver_kind attribution_source author_kind block_state caller_kind cause cause_kind ci_merged_head_runs.source class client command_outcome conclusion connected_only content_sha256_source delivery deploys.source discard_reason effect emits emits_fields ended_mode entry event event_type fallback_reason field from_kind gated_steps github_repository_observations.source held kind level member_kind merge_window_events.source mergeable method mode node_kind op operation outcome phase place podview_metric_cache.source post_kind principal_kind pull_request_attribution_moves.source read read_phase read_reasons read_stage reader reason_code refused_as refused_kind result_kinds review_decision rule rules run_kind scope scopes search_records.source shape source_kind source_relation started_mode state status step storage store stream suggested_kind surface table_name target_kind to_kind to_types tuple_kinds turn type unknown_reason unread urgency verdict visibility word_questions.source writing_check_events.route`,
	"the role of an agent, which says nothing of the agent that has it":                         `artifacts.role check_results.role filer_phase filer_role issue_role_holders.role issue_role_session_holders.role roles write_suggestions.role`,
	"a repository, a branch, a commit, a pull request, a check or another part of GitHub or CI": `after_repository app_id app_slug apply_step approval_check_head approval_check_name attribution_head_repo base_ref base_sha blob blob_sha branch cache_key cause_delivery check_key check_name check_subject ci_case ci_gave_up_sha ci_read_sha ci_workflow_runs.path closed_head commit commit_keys_base commit_keys_head commit_repo commit_sha completed conflicting_base_ref conflicting_head context covered_delivery cursor_repository default_branch default_repo delivery_guid delivery_id delivery_key deploy_merge_sha deploy_repo deploy_workflow_path excluded_repos failed_checks files first_base_sha first_branch_sha github_snippet_files.path github_snippet_refs.path group_sha head head_before_sha head_branch head_ref head_sha html_url installation job job_names labels last_commit last_tree_sha leg main_before merge_commit_sha merge_sha merge_window_code_owners.path mergeable_base_ref mergeable_head mergeable_unknown_base observed_at output_summary output_title pending pr_checks_rollup_job_name pr_checks_workflow_path previous_repository production_apply_step_name production_job_names program queried_repository queue_head raw_stream read_via ref renamed_to repo repository required_checks review_decision_head run run_id second_base_sha second_branch_sha sha source_guid source_key stack_base stack_base_ref stack_head stack_request stack_trunk staging_apply_job_name staging_e2e_job_name target_url test tests tree url waits work workflow workflow_path`,
	"the id of an item, a document or a block":                                                  `after_guid after_id after_owner artifact_id ask_block_refs.from_node ask_blocks.node_id ask_followers.node_address asks.node_address block_id block_refs.node_address carried_from check_block_id check_id checks ci_lane_controls.id comment_block_refs.from_node comment_blocks.node_id comment_id comments.node_address component_depends.from_id component_depends.to_id component_facts.id component_id components.id covers cursor document_blocks.node_address embeddings.id embeddings_project_key_backfill.id excerpt_block_id item_id key meaning_vectors.id meaning_vectors_fill.id message_block_refs.from_node message_blocks.node_id owner_id owner_key parent parent_block_id priority_id priority_nodes.id priority_tuples.from_id priority_tuples.to_id ref_key replies_to_block result_ids search_items.id search_items.node_id search_items_bm25_terms.id search_items_bm25_terms_fill.id search_items_fill.id search_text_versions.id search_text_versions_spec.id slug source_block_id source_id target_id text_key workflow_nodes.id workflow_tuples.from_id`,
	"a hash, a token or a random key":                                                           `applied_checksum backup_ref body_sha256 check_sha256 checksum config_fingerprint content_hash content_sha256 digest doc_update_row document_token embedded_hash envelope_id htu idempotency_key image_digest input jti owner_token prefix procedure_digest read_inputs_digest read_key request_digest send_request_key sha256 signing_keys spec_sha256 stamp summary_sha256 text_sha256 token token_id write_id`,
	"a process, a build, a model or a setting of the server":                                    `attempt_owner broker_revocations.subject browser_principals.subject build build_commit ci_event_parked.subject computed_build dashboard_assets.path dashboard_build dashboard_build_assets.path dead_model definition delivery_owed_envelopes.subject device_label durable embedder embedder_identity fan_out_cursor foreign_state_ids github_connections.subject github_pending_links.subject github_reader_proofs.subject identity lease lease_owner merge_bot_runner_events_parked.subject metric model origin pass pipeline_version previous_state_id previous_state_url set_by skipped_state_ids slack_channels source_machine state_id state_url stream_id version waiting_worker written_build`,
	"a text that somebody typed, or words from it":                                              `agent_answer agent_question answers artifact_reviews.reason artifact_versions.search ask_block_texts.text ask_blocks.excerpt asks.search body_from broadcasts.body check_program check_result_retractions.reason content description document_block_texts.text document_blocks.excerpt document_search.search draft fields file_text.text handoffs.body inputs instructions issue_components.reason issues.search label lexemes line log markdown mime name negative_control note observed outcome_detail paths prose question related_checks.search screenshots search_items.search search_items.text search_term_queue_sources.old_search spec spec_vector summary supertag terms title title_lexemes whole words`,
	postWords: `comment_block_texts.text comment_blocks.excerpt comments.body comments.search embeddings.embedding embeddings.text_snapshot message_blocks.excerpt messages.body messages.search post_body_history.body refs.excerpt_text search_term_queue.old_search search_text_versions.body search_text_versions.search`,
	"a reason or an error that names no agent and no other project": `architecture_sources.last_error ask_rewrites.reason check_states.reason ci_event_parked.error ci_event_parked.reason delivery_intents.reason delivery_owed_envelopes.last_error delivery_settings.last_error dispatch_refusal failure jobs_unfetchable_reason landing_failure legion_reads.error legion_reads.reason merge_bot_runner_events_parked.last_error merge_bot_staging_left.reason merge_bot_staging_pushes.reason merge_group_cancel_events.reason merge_window_event_gaps.reason merge_window_repairs.reason near_copy_checks.reason outbox_role_undelivered_notes.reason pull_request_reads_owed.reason refused_reason related_checks.reason retry_after revoked_reason route_roster.reason stop_reason unfetchable_reason waiting_reason word_questions.last_error`,
	"who may read the row":                              `comment_list_mark_scopes.parties comment_list_mark_sources.parties copied_parties copied_reader_people previous_parties reader_person recipient_person subject_parties target_parties writer_origin writer_person`,
	"a place in an order":                               `rank rank_order`,
	"an event of GitHub that the server could not take": `ci_event_parked.payload delivery_owed_envelopes.payload`,
}

type readerColumn struct {
	Table, Column, Type string
	Readable, Closed    bool
}

func (c readerColumn) name() string { return c.Table + "." + c.Column }

func (c readerColumn) json() bool { return c.Type == "jsonb" || c.Type == "json" }

func (c readerColumn) text() bool {
	return c.Type == "text" || c.Type == "text[]" || c.Type == "tsvector" || strings.HasPrefix(c.Type, "character") || c.vector()
}

// vector says whether the column holds a text's meaning as numbers, in which no word can be found.
func (c readerColumn) vector() bool {
	return strings.HasPrefix(c.Type, "vector") || strings.HasPrefix(c.Type, "halfvec")
}

func readerColumns(t *testing.T, tx pgx.Tx) []readerColumn {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select root.relname::text, a.attname::text, format_type(a.atttypid, a.atttypmod),
			has_column_privilege('dispatch_reader', root.oid, a.attnum, 'select'), `+readerClosedColumns(RowSecurityClasses)+`
		from pg_class root join pg_attribute a on a.attrelid = root.oid and a.attnum > 0 and not a.attisdropped
		where root.relnamespace = 'public'::regnamespace and root.relkind in ('r', 'p') and not root.relispartition order by 1, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[readerColumn])
	if err != nil {
		t.Fatal(err)
	}
	return columns
}

func readerLogin(t *testing.T, tx pgx.Tx) string {
	t.Helper()
	login := "read_login_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	readerExec(t, tx, `create role `+login+` nologin nosuperuser nobypassrls; grant `+login+` to current_user with set true, inherit false;
		grant dispatch_row_limited, dispatch_reader to `+login+` with inherit true`)
	return login
}

func readerSweep(t *testing.T, tx pgx.Tx, login string) (shown, refused []string) {
	t.Helper()
	return readerSearch(t, tx, login, plantedWords)
}

func readerShows(t *testing.T, tx pgx.Tx, login, words string) []string {
	t.Helper()
	shown, _ := readerSearch(t, tx, login, words)
	return shown
}

// readerSearch reads, as the login, every column that it may read of every table, partition and view. It answers the
// columns in which one of the words shows, and the views that refuse the login although it may read them.
func readerSearch(t *testing.T, tx pgx.Tx, login, words string) (shown, refused []string) {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select c.relname::text, c.relkind = 'v', array_agg(a.attname::text order by a.attnum), array_agg(a.atttypid = 'bytea'::regtype order by a.attnum)
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and has_column_privilege($1, c.oid, a.attnum, 'select')
		group by c.relname, c.relkind order by c.relname`, login)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct {
		Name    string
		View    bool
		Columns []string
		Binary  []bool
	}
	relations, err := pgx.CollectRows(rows, pgx.RowToStructByPos[relation])
	if err != nil {
		t.Fatal(err)
	}
	readerExec(t, tx, `set local role `+login)
	defer readerExec(t, tx, `reset role`)
	for _, relation := range relations {
		reads := make([]string, len(relation.Columns))
		for index, column := range relation.Columns {
			value := "held." + pgx.Identifier{column}.Sanitize()
			if relation.Binary[index] {
				value = "encode(" + value + ", 'escape')"
			}
			reads[index] = fmt.Sprintf(`case when bool_or(lower(%s::text) ~ '%s') then '%s' end`, value, words, column)
		}
		var found []string
		statement := `select array_remove(array[` + strings.Join(reads, ", ") + `], null) from public.` + pgx.Identifier{relation.Name}.Sanitize() + ` held`
		err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error { return tx.QueryRow(t.Context(), statement).Scan(&found) })
		switch {
		case relation.View && ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege):
			refused = append(refused, relation.Name)
		case err != nil:
			t.Errorf("read %s as the login: %v", relation.Name, err)
		}
		for _, column := range found {
			shown = append(shown, relation.Name+"."+column)
		}
	}
	return shown, refused
}

func seedReaderRows(t *testing.T, database *Store) {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(t.Context())) }()
	if err := seedEveryTable(func(string, ...any) {})(t.Context(), conn); err != nil {
		t.Fatalf("the seed leaves a table empty: %v", err)
	}
	if _, err := conn.Exec(t.Context(), `insert into public.projects (key, name, default_assignee, visibility)
		values ('PUB', 'Public', 'owner', 'public'), ('`+plantedProject+`', '`+plantedName+`', 'owner', 'private')`); err != nil {
		t.Fatal(err)
	}
}

// ofNoProject says whether no row of the table is ever a project's, so that the login reads none.
func ofNoProject(name string) bool {
	table := RowSecurityClasses[name]
	return table.Class == RowSecurityOwned && len(table.Parents) == 0 && table.Owner != "" && !table.Writer && name != "agent_sessions"
}

// readerReadsNoRow says whether the login reads no row of the table, whatever stands in it.
func readerReadsNoRow(t *testing.T, name string) bool {
	t.Helper()
	if slices.Contains(readerWithheld, name) {
		return true
	}
	if RowSecurityClasses[name].Unkeyed {
		return false
	}
	predicate, err := readerPredicate(RowSecurityClasses, name, "")
	if err != nil {
		t.Fatal(err)
	}
	return predicate == "false" || ofNoProject(name)
}

// publishReaderRows gives each row to the public project, but for a row that is always its agent's or no project's. The
// private issue comes after them, with the triggers off, so that no copy of it is given away with the rest. The marks of
// a comment list have a trigger that runs even then.
func publishReaderRows(t *testing.T, tx pgx.Tx, agent plantedAgent, columns []readerColumn) {
	t.Helper()
	stored := `insert into public.agent_sessions (id, project_key, owner, parties) values
		('` + plantedID + `', nullif('` + agent.project + `', ''), case when '` + agent.project + `' = '' then 'session:` + plantedID + `' end, case when '` + agent.project + `' = '' then '{}'::text[] end)`
	if agent.stored {
		readerExec(t, tx, stored)
	}
	for name, table := range RowSecurityClasses {
		if table.View || table.PartitionOf != "" || name == "projects" || name == "agent_sessions" || len(table.CustomKeyColumns) != 0 {
			continue
		}
		project := "'PUB'"
		switch {
		case ofNoProject(name):
			project = "null"
		case table.agentOwned():
			project = "nullif('" + agent.project + "', '')"
		}
		values := map[string]string{
			table.KeyColumn(): project + "::text", "owner": "case when " + project + " is null then 'session:" + plantedID + "' end",
			table.PartiesColumn(): "case when " + project + " is null then '{}'::text[] end", "reader_person": "null",
			"target_project_key": "''", "target_project_keys": "'{}'", "target_owner_required": "false", "target_parties": "'{}'",
		}
		var set []string
		for _, key := range RowSecurityColumns(RowSecurityClasses, name) {
			if slices.ContainsFunc(columns, func(column readerColumn) bool { return column.Table == name && column.Column == key.Name }) {
				set = append(set, pgx.Identifier{key.Name}.Sanitize()+" = "+values[key.Name])
			}
		}
		if len(set) == 0 {
			continue
		}
		if second := table.secondProject(); second != "" {
			set = append(set, second+" = case when "+second+" is not null then 'PUB' end")
		}
		if err := setReaderRows(t, tx, name, strings.Join(set, ", ")); err != nil {
			t.Errorf("give the rows of %s to the project: %v", name, err)
		}
	}
	readerExec(t, tx, `update public.graph_nodes set visibility = 'project';
		insert into public.issues (key, project_key, number, title, created_by, rank)
		values ('`+plantedIssue+`', '`+plantedProject+`', 7, '`+plantedSubject+`', '{"kind":"user","id":"owner"}', '00000007');
		alter table public.comment_list_marks disable trigger comment_list_marks_guard;
		alter table public.comment_watermarks disable trigger comment_watermarks_guard`)
}

// setReaderRows sets the columns on every row of the table, or on one row alone where a key lets no two rows have them.
func setReaderRows(t *testing.T, tx pgx.Tx, table, set string) error {
	t.Helper()
	relation := "public." + pgx.Identifier{table}.Sanitize()
	attempt := func(statement string) error {
		return pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), statement); return err })
	}
	err := attempt(`update ` + relation + ` set ` + set)
	if ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		return attempt(`delete from ` + relation + ` where ctid <> (select min(ctid) from ` + relation + `); update ` + relation + ` set ` + set)
	}
	return err
}

// plantedValue is what the column is set to: the agent, or the key of the private project or of its issue.
func plantedValue(column readerColumn) string {
	word := plantedID
	switch {
	case strings.Contains(column.Column, "project"):
		word = plantedProject
	case readerKey.MatchString(column.Column), slices.Contains(readerKeyColumns, column.name()), slices.Contains(readerNamedIssues[column.Table], column.Column):
		word = plantedIssue
	}
	switch {
	case readerPlants[column.name()] != "":
		return strings.ReplaceAll(readerPlants[column.name()], "ACTOR", plantedActor)
	case column.json():
		return "'" + plantedActor + "'"
	case column.Type == "bytea":
		return "convert_to('" + plantedActor + "', 'UTF8')"
	case column.Type == "text[]":
		return "array['" + word + "']"
	}
	return "'" + word + "'"
}

// plantAgent writes the planted value into each of the columns, and answers what refused it.
func plantAgent(t *testing.T, tx pgx.Tx, columns []readerColumn) map[string]error {
	t.Helper()
	refused := map[string]error{}
	for _, column := range columns {
		if err := setReaderRows(t, tx, column.Table, pgx.Identifier{column.Column}.Sanitize()+" = "+plantedValue(column)); err != nil {
			refused[column.name()] = err
		}
	}
	for name, nodes := range readerNamedNodes {
		for _, node := range nodes {
			if err := setReaderRows(t, tx, name, node[0]+" = 'session'"); err != nil {
				refused[name+"."+node[1]] = err
			}
		}
	}
	return refused
}

// readerRules are the login's rule on every table that has its keys.
func readerRules(t *testing.T) string {
	t.Helper()
	rules, err := ReadLoginSQL(keyedTables())
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func readerNames(t *testing.T) string {
	t.Helper()
	names, err := ReadLoginNamesSQL()
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func without(columns, others []string) []string {
	return slices.DeleteFunc(slices.Clone(columns), func(column string) bool { return slices.Contains(others, column) })
}

func readerGrant(column string) string {
	name, column, _ := strings.Cut(column, ".")
	return "grant select (" + pgx.Identifier{column}.Sanitize() + ") on public." + pgx.Identifier{name}.Sanitize() + " to dispatch_reader;"
}

// readerNamingRows are the columns that name an agent, a second project or another issue and stay open, because the rule
// of the table leaves out the row. What a row's stored keys come from is not among them.
func readerNamingRows() []string {
	rows := readerAgentRows(RowSecurityClasses)
	for name, table := range RowSecurityClasses {
		if second := table.secondProject(); second != "" {
			rows = append(rows, name+"."+second)
		}
	}
	for name, columns := range readerNamedIssues {
		for _, column := range columns {
			rows = append(rows, name+"."+column)
		}
	}
	return rows
}

func readerTable(column string) string {
	name, _, _ := strings.Cut(column, ".")
	return name
}

func TestTheReadLoginReadsNoHiddenAgent(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	for _, agent := range hiddenAgents {
		t.Run(agent.name, func(t *testing.T) {
			tx := readerTx(t, database)
			login := readerLogin(t, tx)
			columns := readerColumns(t, tx)
			rows := readerNamingRows()
			var closed, vectors []string
			planted := slices.DeleteFunc(slices.Clone(columns), func(column readerColumn) bool {
				if column.Closed && column.Readable {
					closed = append(closed, column.name())
				}
				if column.vector() {
					vectors = append(vectors, column.name())
				}
				return column.vector() || !(column.Closed && column.Readable) && !slices.Contains(rows, column.name()) || column.Table == "agent_sessions" && column.Column == "id"
			})
			readerExec(t, tx, `set local session_replication_role = replica`)
			publishReaderRows(t, tx, agent, columns)
			refused := plantAgent(t, tx, planted)
			readerExec(t, tx, `set local session_replication_role = origin`)
			readerExec(t, tx, readerRules(t))

			// Every column shows what was planted while its table hides no row for it and the column is not closed yet.
			readerExec(t, tx, `savepoint census`)
			for _, name := range rows {
				readerExec(t, tx, `drop policy if exists `+readLoginPolicy+` on public.`+pgx.Identifier{readerTable(name)}.Sanitize())
			}
			reached, _ := readerSweep(t, tx, login)
			for _, name := range without(slices.Concat(closed, rows), append(reached, vectors...)) {
				if !readerReadsNoRow(t, readerTable(name)) && (agent.stored || readerTable(name) != "agent_sessions") {
					t.Errorf("the seed does not reach %s: %v", name, refused[name])
				}
			}
			readerExec(t, tx, `rollback to savepoint census`)

			open, refusing := readerSweep(t, tx, login)
			readerExec(t, tx, readerNames(t))
			shown, broken := readerSweep(t, tx, login)
			if len(shown) > 0 {
				t.Errorf("the login reads a planted word in %d columns:\n%s", len(shown), strings.Join(shown, "\n"))
			}
			if broken = without(broken, refusing); len(broken) > 0 {
				t.Errorf("the closed columns take the views %q from the login", broken)
			}
			t.Logf("%d columns are closed, and %d name by a row that goes; on these rows the login would read a planted word in %d columns", len(closed), len(rows), len(reached))

			readerExec(t, tx, `set local role `+login)
			for _, name := range closed {
				table, column, _ := strings.Cut(name, ".")
				readerDenied(t, tx, `select `+pgx.Identifier{column}.Sanitize()+` from public.`+pgx.Identifier{table}.Sanitize()+` limit 1`)
			}
			readerExec(t, tx, `reset role`)

			for _, control := range []string{"comments.author", "check_results.session", "comments.writer_project", "core_outage_effects.subject"} {
				readerExec(t, tx, `savepoint control; `+readerGrant(control))
				if shown, _ := readerSweep(t, tx, login); !slices.Equal(shown, []string{control}) {
					t.Errorf("control: with %s granted back the sweep names %q", control, shown)
				}
				readerExec(t, tx, `rollback to savepoint control`)
			}
			for _, name := range closed {
				if slices.Contains(open, name) {
					readerExec(t, tx, readerGrant(name))
				}
			}
			if shown, _ := readerSweep(t, tx, login); !slices.Equal(shown, open) {
				t.Errorf("control: with the columns granted back the sweep names %q, want %q", shown, open)
			}
		})
	}
}

// TestEveryColumnOfTheReadLoginIsJudged: a column that a migration adds is closed, or this test names it.
func TestEveryColumnOfTheReadLoginIsJudged(t *testing.T) {
	t.Parallel()
	tx := readerTx(t, openTestStore(t))
	columns := readerColumns(t, tx)
	rows := slices.Concat(readerNamingRows(), readerKeyRows(RowSecurityClasses))
	stands := map[string]bool{}
	named := map[string]bool{}
	for _, column := range columns {
		stands[column.name()] = true
		if _, open := readerOpenValues[column.name()]; open && !column.json() && column.Type != "bytea" {
			t.Errorf("readerOpenValues names %s, which is of the type %s, so its name decides and not that list", column.name(), column.Type)
		}
		named[column.Column] = named[column.Column] || column.text() && (column.Closed || slices.Contains(rows, column.name()))
	}
	judged := map[string]bool{}
	for held, names := range readerOtherText {
		for name := range strings.FieldsSeq(names) {
			if named[name] {
				t.Errorf("%s is said to hold %s in every table, and one table has an agent under that name: name the other tables' columns", name, held)
			}
			judged[name] = true
		}
	}
	for _, names := range [][]string{slices.Collect(maps.Keys(readerOpenValues)), readerAgentColumns, readerKeyColumns, readerNamingRows()} {
		for _, name := range names {
			if !stands[name] {
				t.Errorf("a list names %s, and there is no such column", name)
			}
		}
	}
	unjudged := func(columns []readerColumn) []string {
		var names []string
		for _, column := range columns {
			key := slices.ContainsFunc(rowSecurityStoredColumns(RowSecurityClasses, column.Table), func(key RowSecurityColumn) bool { return key.Name == column.Column })
			if column.Readable && column.text() && !column.Closed && !key && !readerKey.MatchString(column.Column) && !slices.Contains(rows, column.name()) && !judged[column.name()] && !judged[column.Column] {
				names = append(names, column.name())
			}
		}
		return names
	}
	if names := unjudged(columns); len(names) > 0 {
		t.Errorf("the login reads the text columns %q, and nobody has said whether an agent or the key of another project can stand in them: close each one where it can (readerAgentColumns, readerKeyColumns), and name the others in readerOtherText", names)
	}
	readerExec(t, tx, `alter table public.issues add column planted_note text, add column planted_session text, add column planted_frame jsonb, add column planted_issue_key text;
		grant select (planted_note, planted_session, planted_frame, planted_issue_key) on public.issues to dispatch_reader`)
	columns = readerColumns(t, tx)
	if names := unjudged(columns); !slices.Equal(names, []string{"issues.planted_note"}) {
		t.Errorf("control: with four new columns the test names %q, want issues.planted_note", names)
	}
	readerExec(t, tx, readerNames(t))
	for _, column := range readerColumns(t, tx) {
		if strings.HasPrefix(column.Column, "planted_") && column.Column != "planted_note" && column.Readable {
			t.Errorf("control: the new column %s stays open to the login", column.name())
		}
	}
}

// TestTheOperatorsReadsWithTheNamesClosed: each read of the operators still finds a row of a public project. A read that
// answers nothing gives no error, so it counts as one that the operators lost, and push_subscriptions is the one: its
// rule lets no row through.
func TestTheOperatorsReadsWithTheNamesClosed(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	tx := readerTx(t, database)
	login := readerLogin(t, tx)
	for _, query := range refusedReads {
		if err := readAs(t, tx, login, query); err != nil {
			t.Errorf("control: without the login's rules %s: %v", query, err)
		}
	}
	columns := readerColumns(t, tx)
	readerExec(t, tx, `set local session_replication_role = replica`)
	publishReaderRows(t, tx, plantedAgent{}, columns)
	readerExec(t, tx, readerRules(t)+readerNames(t))
	for _, query := range refusedReads {
		if err := readAs(t, tx, login, query); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("%s = %v, want permission denied", query, err)
		}
	}
	for _, query := range operatorsReads {
		if err := readAs(t, tx, login, query); err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		readerExec(t, tx, `savepoint answer; set local role `+login)
		found := readerStrings(t, tx, `select (count(*) > 0)::text from (`+query+`) answer`)[0]
		readerExec(t, tx, `rollback to savepoint answer`)
		if want := strconv.FormatBool(!strings.Contains(query, "public.push_subscriptions")); found != want {
			t.Errorf("%s finds a row: %s, want %s", query, found, want)
		}
	}
}

// TestTheReadLoginReadsNoLinkOfAnAgentThatLeftForAPrivateProject: while the mark of such an agent is open, its links
// still carry the public project in their stored keys.
func TestTheReadLoginReadsNoLinkOfAnAgentThatLeftForAPrivateProject(t *testing.T) {
	t.Parallel()
	const agent = "moved-agent"
	database := openTestStore(t)
	setSessionHistory(t, database, "-infinity")
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'owner', 'public'), ('PRIV', 'Private', 'owner', 'private')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PUB-1', 'PUB', 1, 'An issue', '{"kind":"user","id":"carol"}', 'a')`)
	sessionTupleUse(t, database, agent, "PUB")
	sessionTupleNode(t, database, "session", agent)
	sessionTupleNode(t, database, "issue", "PUB-1")
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select from_kind, from_id, 'mentions', to_kind, to_id, now() + n * interval '1 microsecond', '{"kind":"user","id":"carol"}', 0
		from generate_series(1, 101) n, (values ('issue', 'PUB-1', 'session', $1::text), ('session', $1, 'issue', 'PUB-1')) link (from_kind, from_id, to_kind, to_id)`, agent)
	const links = `from public.graph_tuples where (from_kind = 'session' and from_id = '` + agent + `' or to_kind = 'session' and to_id = '` + agent + `')`
	read := func(rule string) string {
		t.Helper()
		tx := readerTx(t, database)
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		login := readerLogin(t, tx)
		readerExec(t, tx, readerRules(t)+readerNames(t))
		if rule != "" {
			readerExec(t, tx, `alter policy `+readLoginPolicy+` on public.graph_tuples using (`+rule+`)`)
		}
		readerExec(t, tx, `set local role `+login)
		return readerStrings(t, tx, `select count(*) filter (where from_kind = 'session') || ' from it, ' || count(*) filter (where to_kind = 'session') || ' to it' `+links)[0]
	}
	const all, none = "101 from it, 101 to it", "0 from it, 0 to it"
	if got := read(""); got != all {
		t.Fatalf("before the agent moves the login reads the links %s, want %s", got, all)
	}
	changeRow(t, database, `update agent_sessions set project_key = 'PRIV' where id = $1`, agent)
	if !sessionTupleMarked(t, database, agent) {
		t.Fatal("the move leaves no mark, so the links have their new keys already")
	}
	readerWantStrings(t, database.Pool, `select count(*)::text `+links+` and 'PRIV' = any(target_project_keys || project_key)`, []string{"0"})
	if got := read(""); got != none {
		t.Errorf("with the agent in a private project the login reads the links %s", got)
	}
	stored, err := RowSecurityPredicate(RowSecurityClasses, "graph_tuples", "", RowSecurityViewer{
		Projects: "array(select home.key from public.projects home where home.visibility = 'public')", Open: "false", Parties: "array[]::text[]", Anonymous: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(stored); got != all {
		t.Errorf("control: by the stored project alone the login reads the links %s, want %s", got, all)
	}
}

func TestTheReadLoginReadsARowThatNamesAnAgentOnlyOfAPublicProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	tx := readerTx(t, database)
	login := readerLogin(t, tx)
	columns := readerColumns(t, tx)
	readerExec(t, tx, `set local session_replication_role = replica`)
	publishReaderRows(t, tx, plantedAgent{}, columns)
	readerExec(t, tx, `insert into public.agent_sessions (id, project_key, owner, parties) values ('public-agent', 'PUB', null, null),
		('private-agent', '`+plantedProject+`', null, null), ('projectless-agent', null, 'session:projectless-agent', '{}')`)
	agents := []struct {
		id    string
		shown bool
	}{
		{"public-agent", true}, {"private-agent", false}, {"projectless-agent", false}, {"unknown-agent", false},
		{"legion-daemon:PUB", true}, {"legion-daemon:" + plantedProject, false}, {"legion-daemon:GONE", false},
	}
	readerExec(t, tx, readerRules(t)+readerNames(t))

	type way struct{ table, column, set string }
	var ways []way
	for table, nodes := range readerNamedNodes {
		for _, node := range nodes {
			ways = append(ways, way{table, node[1], node[0] + ` = 'session', ` + node[1] + ` = 'AGENT'`},
				way{table, node[1], node[0] + ` = 'artifact', ` + node[1] + ` = 'agent/AGENT/notes'`})
		}
	}
	for table, column := range readerNamedAgents {
		set := column + ` = 'AGENT'`
		if table == "artifacts" {
			set = strings.ReplaceAll("session_id = "+readerPlants["artifacts.session_id"], plantedID, "AGENT")
		}
		ways = append(ways, way{table, column, set})
	}
	for table, column := range readerNamedAddresses {
		ways = append(ways, way{table, column, column + ` = 'agent/AGENT/notes#b-1'`})
	}
	roles := []way{}
	for table, nodes := range readerNamedNodes {
		for _, node := range nodes {
			roles = append(roles, way{table, node[1], node[0] + ` = 'role', ` + node[1] + ` = 'AGENT'`})
			ways = append(ways, way{table, node[1], node[0] + ` = 'page', ` + node[1] + ` = 'session/AGENT'`})
		}
	}
	seen := func(way way, agent string) (rows int) {
		t.Helper()
		readerExec(t, tx, `savepoint named`)
		defer readerExec(t, tx, `rollback to savepoint named; reset role`)
		if err := setReaderRows(t, tx, way.table, strings.ReplaceAll(way.set, "AGENT", agent)); err != nil {
			t.Fatalf("name %s in %s: %v", agent, way.table, err)
		}
		readerExec(t, tx, `set local role `+login)
		if err := tx.QueryRow(t.Context(), `select count(*) from public.`+way.table+` where `+way.column+` like '%'||$1||'%'`, agent).Scan(&rows); err != nil {
			t.Fatalf("read %s: %v", way.table, err)
		}
		return rows
	}
	for _, way := range ways {
		for _, agent := range agents {
			if rows := seen(way, agent.id); (rows > 0) != agent.shown {
				t.Errorf("the login reads %d rows of %s with %s for %s, want some = %v", rows, way.table, way.set, agent.id, agent.shown)
			}
		}
	}
	for _, way := range roles {
		for role, shown := range map[string]bool{"reviewer": true, "legion-pub-pub-2-tester": true, "legion-pub-controller": true, "legion-vellum-vellum-7-tester": false, "legion-vellum-controller": false} {
			if rows := seen(way, role); (rows > 0) != shown {
				t.Errorf("the login reads %d rows of %s with %s for %s, want some = %v", rows, way.table, way.set, role, shown)
			}
		}
	}

	forPrivate := strings.NewReplacer("exists (select from public.agent_sessions agent", "not exists (select from public.agent_sessions agent", "home.visibility = 'public'))", "home.visibility = 'private'))")
	asked := map[string]bool{}
	for _, way := range ways {
		if !asked[way.table] {
			asked[way.table] = true
			rule, err := readerPredicate(RowSecurityClasses, way.table, "")
			if err != nil {
				t.Fatal(err)
			}
			readerExec(t, tx, `alter policy `+readLoginPolicy+` on public.`+way.table+` using (`+forPrivate.Replace(rule)+`)`)
		}
		if rows := seen(way, "unknown-agent"); rows == 0 {
			t.Errorf("control: with a rule of %s that asks for a private agent, the row with %s stays hidden", way.table, way.set)
		}
	}
}

// TestTheReadLoginReadsNoRowThatNamesAHiddenProject: a column with the key of a project or an issue stays open to the login
// only because its rule asks for that project, or because the row's stored keys, as the server computes them, hold it.
func TestTheReadLoginReadsNoRowThatNamesAHiddenProject(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	tx := readerTx(t, database)
	login := readerLogin(t, tx)
	columns := readerColumns(t, tx)
	readerExec(t, tx, `set local session_replication_role = replica`)
	publishReaderRows(t, tx, plantedAgent{}, columns)
	readerExec(t, tx, readerRules(t))
	asked, held := 0, 0
	for _, column := range columns {
		table, relation, quoted := RowSecurityClasses[column.Table], "public."+pgx.Identifier{column.Table}.Sanitize(), pgx.Identifier{column.Column}.Sanitize()
		if table.Unkeyed || len(table.CustomKeyColumns) != 0 || readerReadsNoRow(t, column.Table) {
			continue
		}
		named := column.Column == table.secondProject() || slices.Contains(readerNamedIssues[column.Table], column.Column)
		if !named && !slices.Contains(table.keyedColumns(), column.Column) {
			continue
		}
		value := plantedValue(column)
		if readerPlants[column.name()] == "" && !named {
			value += " where " + quoted + " is not null"
		}
		readerExec(t, tx, `savepoint named`)
		if err := setReaderRows(t, tx, column.Table, quoted+" = "+value); err != nil {
			t.Fatalf("name the private project in %s: %v", column.name(), err)
		}
		rows := func() (count int) {
			t.Helper()
			readerExec(t, tx, `savepoint read; set local role `+login)
			if err := tx.QueryRow(t.Context(), `select count(*) from `+relation+` where `+quoted+`::text ~ '`+plantedProject+`'`).Scan(&count); err != nil {
				t.Fatalf("read %s: %v", column.name(), err)
			}
			readerExec(t, tx, `rollback to savepoint read`)
			return count
		}
		if named {
			asked++
			if count := rows(); count != 0 {
				t.Errorf("the login reads %d rows with the private project in %s", count, column.name())
			}
			rule, err := readerPredicate(RowSecurityClasses, column.Table, "")
			if err != nil {
				t.Fatal(err)
			}
			own := pgx.Identifier{column.Table, column.Column}.Sanitize()
			unasked := strings.NewReplacer("coalesce("+own+" = any(", "coalesce(null = any(", "coalesce(substring("+own+" from ", "coalesce(substring(null from ").Replace(rule)
			readerExec(t, tx, `alter policy `+readLoginPolicy+` on `+relation+` using (`+unasked+`)`)
			if rows() == 0 {
				t.Errorf("control: with a rule that does not ask for %s the login reads no row that names the private project", column.name())
			}
			readerExec(t, tx, `rollback to savepoint named`)
			continue
		}
		held++
		expected, err := RowSecurityExpectedKeys(RowSecurityClasses, column.Table)
		if err != nil {
			t.Fatal(err)
		}
		var set, keys []string
		for _, key := range RowSecurityColumns(RowSecurityClasses, column.Table) {
			set, keys = append(set, pgx.Identifier{key.Name}.Sanitize()), append(keys, "expected.key_"+key.Name)
		}
		if rows() == 0 {
			t.Errorf("control: before the stored keys follow %s the login reads no row that names the private project", column.name())
		}
		readerExec(t, tx, `update `+relation+` t set (`+strings.Join(set, ", ")+`) = (select `+strings.Join(keys, ", ")+` from (`+expected+`) expected)`)
		if count := rows(); count != 0 {
			t.Errorf("the login reads %d rows with the private project in %s although their stored keys follow it", count, column.name())
		}
		readerExec(t, tx, `rollback to savepoint named`)
	}
	if asked == 0 || held == 0 {
		t.Fatalf("the rule asks for %d columns and the stored keys hold %d: the test found none", asked, held)
	}
	t.Logf("the rule asks for the project of %d columns, and the stored keys hold it for %d", asked, held)
}

// TestTheReadLoginReadsNoHiddenNameInATextOfDispatch writes texts that Dispatch itself writes on a public issue, and lets
// every row that keeps words of a post keep them. A text that names something hidden goes with each of its copies.
func TestTheReadLoginReadsNoHiddenNameInATextOfDispatch(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	tx := readerTx(t, database)
	login := readerLogin(t, tx)
	columns := readerColumns(t, tx)
	readerExec(t, tx, `set local session_replication_role = replica`)
	publishReaderRows(t, tx, hiddenAgents[0], columns)
	readerExec(t, tx, `insert into public.agent_sessions (id, project_key, owner, parties) values ('public-agent', 'PUB', null, null)`)
	readerExec(t, tx, readerRules(t)+readerNames(t))
	const statusRule, outbox = `{"kind":"system","id":"parent-status-rule"}`, `{"kind":"system","id":"dispatch-outbox"}`
	undelivered := func(role, line string) string {
		return "Dispatch did not deliver 1 event to role `" + role + "`. Dispatch kept each event for the role for an hour at a time, and no session took the role:\n\n- event 4 (comment.created)" + line + ": kept 1 time, and no session took it\n"
	}
	texts := []struct {
		what, post, author, body, word string
		shown                          bool
	}{
		{"a status comment that names a private child", "comment", statusRule, "Dispatch moved this issue from `todo` to `in_progress` in the write that reopened " + plantedIssue + " below it.", plantedIssue, false},
		{"a status comment that names public children", "comment", statusRule, "Dispatch's status change of PUB-1 with its children:\n\n- PUB-2 moved from `todo` to `done`\n- PUB-3 moved from `todo` to `done`", "PUB-3", true},
		{"a comment of the merge bot", "comment", `{"kind":"system","id":"merge-bot"}`, "#7 left merge bot staging 4 with " + plantedIssue + ".", plantedIssue, true},
		{"a comment that a person typed", "comment", `{"kind":"user","id":"owner"}`, "See " + plantedIssue + ".", plantedIssue, true},
		{"an undelivered role of a private issue", "message", outbox, undelivered("legion-vellum-vellum-7-tester", ", dispatch://PUB-1/comment/00000000-0000-4000-8000-000000000001"), "legion-vellum", false},
		{"an undelivered document of a private project", "message", outbox, undelivered("reviewer", ", on the document dispatch://"+plantedProject+"/artifact/notes"), plantedProject + "/artifact", false},
		{"an undelivered document of a hidden agent", "message", outbox, undelivered("reviewer", ", on the document dispatch://agent/"+plantedID+"/artifact/notes"), plantedID, false},
		{"an undelivered document of a public agent", "message", outbox, undelivered("legion-pub-pub-2-tester", ", on the document dispatch://agent/public-agent/artifact/notes"), "public-agent", true},
	}
	for _, text := range texts {
		t.Run(text.what, func(t *testing.T) {
			readerExec(t, tx, `savepoint text`)
			defer readerExec(t, tx, `rollback to savepoint text; reset role`)
			posts := text.post + "s"
			ids := readerStrings(t, tx, `select id::text from public.`+posts+` order by id limit 1`)
			if len(ids) != 1 {
				t.Fatalf("the seed has no %s", text.post)
			}
			quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
			written := `author = ` + quote(text.author) + `, body = ` + quote(text.body)
			if text.author == outbox {
				written += `, undelivered_role = 'reviewer', undelivered_event_ids = '{4}'`
			}
			readerExec(t, tx, `update public.`+posts+` set `+written+` where id = '`+ids[0]+`'`)
			var want []string
			for _, column := range columns {
				if !slices.Contains(strings.Fields(readerOtherText[postWords]), column.name()) || column.vector() {
					continue
				}
				named, copies := readerPostWords[column.Table]
				if !copies && column.Table != posts {
					if column.Table != "comments" && column.Table != "messages" {
						t.Errorf("%s holds words of a post, and the rule of its table does not ask for one", column.Table)
					}
					continue
				}
				value := quote(text.body)
				if column.Type == "tsvector" {
					// A text search parser parts the key of an issue at its dash.
					value = "array_to_tsvector(array[" + quote(strings.ToLower(text.word)) + "])"
				}
				set := pgx.Identifier{column.Column}.Sanitize() + " = " + value
				if !copies {
					set += " where id = '" + ids[0] + "'"
				}
				for _, columns := range named {
					switch {
					case columns[0] != "":
						set += ", " + columns[0] + " = '" + text.post + "', " + columns[1] + " = '" + ids[0] + "'"
					case columns[1] == text.post+"_id":
						set += ", " + columns[1] + " = '" + ids[0] + "'"
					case len(named) == 1:
						set = ""
					default:
						set += ", " + columns[1] + " = null"
					}
				}
				if set == "" {
					continue
				}
				if err := setReaderRows(t, tx, column.Table, set); err != nil {
					t.Errorf("keep the text in %s: %v", column.name(), err)
				}
				want = append(want, column.name())
			}
			show := func() []string {
				t.Helper()
				return without(readerShows(t, tx, login, strings.ToLower(text.word)), []string{posts + ".id"})
			}
			shown := show()
			if text.shown {
				if missing := without(want, shown); len(missing) > 0 {
					t.Errorf("the login does not read the text in %q", missing)
				}
				return
			}
			if len(shown) > 0 {
				t.Errorf("the login reads the text in %q", shown)
			}
			rule, err := readerPredicate(RowSecurityClasses, posts, "")
			if err != nil {
				t.Fatal(err)
			}
			readerExec(t, tx, `savepoint control; alter policy `+readLoginPolicy+` on public.`+posts+` using (`+strings.ReplaceAll(rule, "not exists (select from regexp_matches(", "true or not exists (select from regexp_matches(")+`)`)
			if missing := without(want, show()); len(missing) > 0 {
				t.Errorf("control: with a rule of %s that does not ask for the names in the text the sweep misses %q", posts, missing)
			}
			readerExec(t, tx, `rollback to savepoint control`)
			for name := range readerPostWords {
				held := slices.DeleteFunc(slices.Clone(want), func(column string) bool { return readerTable(column) != name })
				if len(held) == 0 {
					continue
				}
				rule, err := readerPredicate(RowSecurityClasses, name, "")
				if err != nil {
					t.Fatal(err)
				}
				readerExec(t, tx, `savepoint control; alter policy `+readLoginPolicy+` on public.`+name+` using (`+strings.ReplaceAll(rule, "exists (select from public."+posts+" post", "true or exists (select from public."+posts+" post")+`)`)
				if shown := show(); !slices.Equal(shown, held) {
					t.Errorf("control: with a rule of %s that does not ask for the %s the sweep names %q, want %q", name, text.post, shown, held)
				}
				readerExec(t, tx, `rollback to savepoint control`)
			}
		})
	}
}
