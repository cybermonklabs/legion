package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type loginCaseCopy struct {
	t        *testing.T
	database *store.Store
}

func (c loginCaseCopy) exec(sql string, args ...any) {
	c.t.Helper()
	if tag, err := c.database.Pool.Exec(c.t.Context(), sql, args...); err != nil || tag.RowsAffected() == 0 {
		c.t.Fatalf("%s: %d rows, %v", sql, tag.RowsAffected(), err)
	}
}

func (c loginCaseCopy) define(sql string) {
	c.t.Helper()
	if _, err := c.database.Pool.Exec(c.t.Context(), sql); err != nil {
		c.t.Fatalf("%s: %v", sql, err)
	}
}

func (c loginCaseCopy) read(sql string, args ...any) string {
	c.t.Helper()
	var found string
	if err := c.database.Pool.QueryRow(c.t.Context(), sql, args...).Scan(&found); err != nil {
		c.t.Fatalf("%s: %v", sql, err)
	}
	return found
}

func (c loginCaseCopy) copy(multiple int, private ...string) {
	c.t.Helper()
	if _, err := copyDatabase(c.t.Context(), newStoreTestCopyTarget(c.t, c.database), copyOptions{
		Multiple: multiple, PrivateProjects: private, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC(),
	}); err != nil {
		c.t.Fatalf("copyDatabase: %v", err)
	}
}

// holders answers, for each lower-case word, the columns of every table of every schema that hold
// it in any case.
func (c loginCaseCopy) holders(words []string) map[string][]string {
	c.t.Helper()
	ctx := c.t.Context()
	rows, err := c.database.Pool.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname), array_agg(a.attname::text order by a.attnum),
			array_agg(case when a.atttypid = 'bytea'::regtype then format('encode(t.%I, ''escape'')', a.attname) else format('t.%I::text', a.attname) end order by a.attnum)
		from pg_class c join pg_namespace n on n.oid = c.relnamespace join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind in ('r', 'm') and n.nspname <> 'information_schema' and not starts_with(n.nspname, 'pg_')
		group by 1 order by 1`)
	if err != nil {
		c.t.Fatal(err)
	}
	type searched struct {
		Table          string
		Columns, Texts []string
	}
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[searched])
	if err != nil {
		c.t.Fatal(err)
	}
	found := map[string][]string{}
	for _, table := range tables {
		values := make([]string, len(table.Columns))
		for i, column := range table.Columns {
			values[i] = "(" + sqlLiteral(column) + ", " + table.Texts[i] + ")"
		}
		rows, err := c.database.Pool.Query(ctx, fmt.Sprintf(`select w.word, v.name from %s t cross join lateral (values %s) v (name, held)
			join unnest($1::text[]) w (word) on strpos(lower(v.held), w.word) > 0 group by 1, 2 order by 1, 2`, table.Table, strings.Join(values, ", ")), words)
		if err != nil {
			c.t.Fatalf("search %s: %v", table.Table, err)
		}
		var word, column string
		if _, err := pgx.ForEachRow(rows, []any{&word, &column}, func() error {
			found[word] = append(found[word], strings.TrimPrefix(table.Table, "public.")+"."+column)
			return nil
		}); err != nil {
			c.t.Fatalf("search %s: %v", table.Table, err)
		}
	}
	return found
}

func loginVerdict(holders []string, related bool) string {
	switch {
	case len(holders) > 0:
		return "UNMASKED"
	case related:
		return "MASKED AND THE SAME"
	}
	return "MASKED BUT UNRELATED"
}

func TestTheCopyFindsAPersonsThreadsByTheLoginOfWhatTheyWrote(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	const question = "Which page comes first?"
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
		t.Run("answer in "+project, func(t *testing.T) {
			handler := newCopyTestServer(t, c.database)
			copyTestPost(t, handler, "/api/v1/issues/"+project+"-1/asks", `{"question":"`+question+`","urgency":"low","options":[{"label":"Yes","description":"Go on"}]}`)
			ask := c.read(`select id::text from asks where issue_key = $1 and question = $2`, project+"-1", question)
			copyTestPost(t, handler, "/api/v1/asks/"+ask+"/answer", `{"expected_edited_at":null,"selected":["Yes"]}`)
		})
	}
	c.exec(`with answered as (update asks set answer = jsonb_set(answer, '{user}', '"Quillon"') where issue_key = 'SHUT-1' returning id)
		update events e set actor = jsonb_set(e.actor, '{id}', '"Quillon"'), payload = jsonb_set(e.payload, '{answer,user}', '"Quillon"')
		from answered where e.type = 'ask.answered' and e.payload->>'id' = answered.id::text`)
	c.exec(`insert into asks (issue_key, author, question, state, answer)
		values ('SHUT-1', '{"kind":"user","id":"alice"}', 'Which door is open?', 'answered', '{"user": "Vexley", "selected": [], "text": "The left one.", "at": "2026-12-01T00:00:00Z"}')`)
	c.exec(`insert into comments (issue_key, author, body) values ('SHUT-1', '{"kind":"user","id":"Wrenfold"}', 'Seen.')`)
	c.exec(`insert into comments (issue_key, author, body) select 'SHUT-1', jsonb_build_object('kind', 'user', 'id', login), 'Seen.' from unnest(array['Alice', 'marlowe']) login`)
	c.exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue_key, seq + 2000, type, '{"kind":"user","id":"Marlowe"}', payload, notify, created_at
		from events where issue_key = 'OPEN-1' and starts_with(type, 'comment.') order by id limit 1`)
	private := []string{"quillon", "vexley", "wrenfold"}
	if got := c.read(`select count(*)::text from user_threads where login = any($1::text[])`, private); got != "3" {
		t.Fatalf("the source's user_threads names %s of %v in lower case, want each", got, private)
	}
	threads := c.read(`select (3 * count(*))::text from user_threads`)
	c.copy(copyTestMultiple, "SHUT")

	const written = `with written (thread, login) as (
			select id, author->>'id' from asks where author->>'kind' = 'user'
			union all select id, answer->>'user' from asks where answer is not null
			union all select coalesce(ask_id, reply_to, id), author->>'id' from comments where author->>'kind' = 'user')`
	holders := c.holders(private)
	related := c.read(written + ` select (count(*) = 0)::text from written w where not exists (
		select from user_threads u where u.thread_id = w.thread and u.login = user_threads_login(w.login))`)
	for _, login := range private {
		t.Logf("user_threads.login of %s: %s", login, loginVerdict(holders[login], related == "true"))
		if len(holders[login]) > 0 {
			t.Errorf("the copy holds %s in some case in %v, want it nowhere", login, holders[login])
		}
	}
	if got := c.read(written + ` select concat_ws(' ', (select count(*) from user_threads), count(*) filter (where not exists (
			select from user_threads u where u.thread_id = w.thread and u.login = user_threads_login(w.login)))) from written w`); got != threads+" 0" {
		t.Errorf("the copy's user_threads, and what a person wrote whose login has no row of its thread there, count %q, want %q", got, threads+" 0")
	}
	t.Logf("each thread of the private project's source rows, with its writers and the logins user_threads holds of it:\n%s", c.read(written+` select string_agg(line, e'\n') from (
		select concat_ws(' ', w.thread, 'written by', string_agg(distinct w.login, ','), '| user_threads', (select string_agg(u.login, ',' order by u.login) from user_threads u where u.thread_id = w.thread)) as line
		from written w where not exists (select from asks a where a.id = w.thread and a.issue_key like 'OPEN-%') and not exists (select from comments m where m.id = w.thread and m.issue_key like 'OPEN-%')
		group by w.thread order by w.thread) l`))
	if got := c.read(`select concat_ws(' ', count(*) filter (where author->>'id' = 'Alice'), count(*) filter (where author->>'id' = 'marlowe')) from comments`); got != "3 3" {
		t.Errorf("the private comments of the two people whom public rows hold in another case count %q, want %q", got, "3 3")
	}
}

type loginColumn struct {
	column string
	kind   loginColumnKind
	seed   string
}

type loginColumnKind int

const (
	loginFolded loginColumnKind = iota
	loginTyped
	loginProse
	loginPublic
	loginPrinted
)

var loginColumns = []loginColumn{
	{"user_threads.login", loginFolded, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		select {login}, id, 'comment', {project}, {issue}, now() from comments where issue_key = {issue} limit 1`},
	{"user_issue_state.login", loginFolded, `insert into user_issue_state (login, issue_key) values ({login}, {issue})`},
	{"user_ask_snooze.login", loginFolded, `insert into user_ask_snooze (login, ask_id, snoozed_until) select {login}, id, now() from asks where issue_key = {issue}`},
	{"user_document_reads.login", loginFolded, `insert into user_document_reads (login, artifact_id, version) select {login}, id, 1 from artifacts where issue_key = {issue} and is_primary`},
	{"answer_agreements.login", loginFolded, `insert into answer_agreements (login, ask_id, answer_event_id, answer_at)
		select {login}, id, (select min(id) from events where issue_key = {issue}), now() from asks where issue_key = {issue}`},
	{"item_person_mentions.login", loginFolded, `insert into item_person_mentions (comment_id, login, writer) select id, {login}, author from comments where issue_key = {issue} limit 1`},
	{"decision_keeps.kept_by", loginFolded, `insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		select id, 'b1', repeat('a', 64), 1, {login} from artifacts where issue_key = {issue} and is_primary`},
	{"issues.assignee", loginFolded, `update issues set assignee = {login} where key = {issue}`},
	{"asks.asked_of", loginFolded, `update asks set asked_of = {login} where issue_key = {issue}`},
	{"asks.asked_of_by", loginFolded, `update asks set asked_of_by = {login} where issue_key = {issue}`},
	{"projects.owner", loginFolded, `update projects set owner = {login} where key = {project}`},
	{"projects.default_assignee", loginFolded, `update projects set default_assignee = {login} where key = {project}`},
	{"project_access.principal", loginFolded, `insert into project_access (project_key, principal_kind, principal, added_by) values ({project}, 'person', {login}, '{"kind":"user","id":"alice"}')`},
	{"project_access_changes.principal", loginFolded, `insert into project_access_changes (event_id, principal) select min(id), {login} from events where issue_key = {issue}`},
	{"project_access_changes.owner", loginFolded, `insert into project_access_changes (event_id, owner) select max(id), {login} from events where issue_key = {issue}`},
	{"project_privacy_preparations.asked_by", loginFolded, `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ({project}, 1, 'committed', {login}, now())`},
	{"core_outage_items.assignee", loginFolded, `insert into core_outage_items (project, item, assignee, dispatch_issue, ended) values ({project}, 1, {login}, {issue}, true)`},
	{"going_requests.card_person", loginFolded, `insert into going_requests (author, project, words, ends_at, card_person) values ('{"kind":"user","id":"alice"}', {project}, 'Which lane runs last?', now(), {login})`},
	{"graph_nodes.parties", loginFolded, `update graph_nodes set parties = array['person:' || {login}] where kind = 'issue' and id = {issue}`},
	{"graph_nodes.id, a person's node", loginFolded, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('person', {login}, 'person', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`},
	{"graph_tuples.to_id", loginFolded, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('issue', {issue}, 'authored_by', 'person', {login}, now(), '{"kind":"user","id":"alice"}', 0)`},
	{"doc_pending_authors.actor_id", loginFolded, `insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through)
		select id, 'user', {login}, created_by, 0 from artifacts where issue_key = {issue} and is_primary`},
	{"near_copy_checks.actor_id", loginFolded, `insert into near_copy_checks (project_key, actor_kind, actor_id, outcome, force, title, spec_sha256, issue_key, refuse_score, nudge_score)
		values ({project}, 'user', {login}, 'passed', false, 'Which lane runs last?', repeat('a', 64), {issue}, 1, 1)`},
	{"related_checks.actor_id", loginFolded, `insert into related_checks (project_key, source_kind, source_issue_key, actor_kind, actor_id, outcome, search, total_ms) values ({project}, 'issue', {issue}, 'user', {login}, 'none', 'keywords_only', 1)`},
	{"write_suggestions.actor_id", loginFolded, `insert into write_suggestions (source_kind, source_issue_key, actor_kind, actor_id, role, rank, suggested_kind, suggested_id) values ('issue', {issue}, 'user', {login}, 'related', 1, 'issue', {issue})`},
	{"workflow_run_report_refusals.key_owner", loginFolded, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ({issue}, md5('run-{n}')::uuid, 1, 'build', 'implementer', {n}, 1, 'ses-{n}', gen_random_uuid());
		insert into workflow_run_report_refusals (key_owner, request_key, request_digest, issue_key, run_id, launch, submitter_session, status, code, reason)
		values ({login}, 'key-{n}', 'digest', {issue}, md5('run-{n}')::uuid, 1, 'ses-{n}', 409, 'stale', 'The report is stale.')`},
	{"workflow_run_report_acceptances.key_owner", loginFolded, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ({issue}, md5('run-{n}')::uuid, 1, 'build', 'implementer', {n}, 1, 'ses-{n}', gen_random_uuid());
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks) values ({issue}, md5('run-{n}')::uuid, 1, 'Report', 'pass', '', '{}');
		insert into workflow_run_report_acceptances (key_owner, request_key, request_digest, submitter_session, receipt_id, original_reply)
		select {login}, 'key-{n}', 'digest', 'ses-{n}', id, convert_to('{}', 'UTF8') from workflow_run_reports where run_id = md5('run-{n}')::uuid`},

	{"people.email", loginFolded, `insert into people (email) values ({login})`},
	{"access_groups.owner", loginFolded, `insert into access_groups (name, owner) values ('group-{n}', {login})`},
	{"access_group_members.person", loginFolded, `with made as (insert into access_groups (name, owner) values ('group-{n}', 'alice') returning name) insert into access_group_members (group_name, person) select name, {login} from made`},
	{"session_owners.login", loginFolded, `insert into session_owners (session_id, login) values (gen_random_uuid()::text, {login})`},
	{"user_agent_pin.login", loginFolded, `insert into user_agent_pin (login, session_id, pinned_at) values ({login}, gen_random_uuid()::text, now())`},
	{"user_agent_read.login", loginFolded, `insert into user_agent_read (login, session_id, read_through) values ({login}, gen_random_uuid()::text, now())`},
	{"user_agent_reply_read.login", loginFolded, `insert into user_agent_reply_read (login, session_id, reply_id) values ({login}, gen_random_uuid()::text, gen_random_uuid())`},
	{"user_agent_state.login", loginFolded, `insert into user_agent_state (login, session_id, cleared_before) values ({login}, gen_random_uuid()::text, now())`},
	{"user_agent_thread_dismissed.login", loginFolded, `insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ({login}, gen_random_uuid(), now())`},

	{"people.name", loginTyped, `insert into people (email, name) values ('person-{n}@example.com', {login})`},
	{"broadcasts.author", loginTyped, `insert into broadcasts (author, body, delivery) values (jsonb_build_object('kind', 'user', 'id', {login}), 'Seen.', 'aside')`},
	{"delivery_session_groups.created_by", loginTyped, `insert into delivery_session_groups (name, created_by, updated_by) values ('group-{n}', jsonb_build_object('kind', 'user', 'id', {login}), '{"kind":"user","id":"alice"}')`},
	{"deploys.recorded_by", loginTyped, `insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by) values ('octo/app', 'dispatch-{n}', repeat('a', 40), now(), 'route', jsonb_build_object('kind', 'user', 'id', {login}))`},
	{"new_issue_settings.updated_by", loginTyped, `insert into new_issue_settings as s (label, session, updated_by) values ('New', 'none', jsonb_build_object('kind', 'user', 'id', {login}))
		on conflict (singleton) do update set updated_by = s.updated_by || jsonb_build_object('owner', {login})`},
	{"delivery_settings.population_authors", loginTyped, `insert into delivery_settings as s (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, updated_by, production_job_names, population_authors)
		values ('octo/app', 'deploy.yaml', 'checks.yaml', '{"kind":"user","id":"alice"}', '{deploy}', array[{login}]) on conflict (singleton) do update set population_authors = s.population_authors || {login}::text`},
	{"pull_request_reviews.reviewer", loginTyped, `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at) values ('octo/app', {n}, {login}, {n}, 'APPROVED', repeat('a', 40), now())`},
	{"ci_check_maps.status_creator_login", loginTyped, `insert into ci_check_maps (repo, commit_sha, blob_sha, apps, status_creator_login, status_creator_id) values ('octo/app-{n}', repeat('a', 40), repeat('b', 40), '[]', {login}, {n})`},
	{"merge_window_code_owners.content", loginTyped, `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values ('octo/app-{n}', repeat('a', 40), 'CODEOWNERS', '* ' || {login}, '', now())`},
	{"pull_request_window_facts.approval_history", loginTyped, `insert into pull_request_window_facts (repo, number, head_sha, approval_history) values ('octo/app', {n}, repeat('a', 40), jsonb_build_array(jsonb_build_object('login', {login})))`},
	{"delivery_pull_requests.author", loginTyped, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ('octo/app', {n}, 'Lane {n}', 'https://github.com/octo/app/pull/{n}', {login}, {issue})`},
	{"delivery_pull_requests.author, of a public issue", loginTyped, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values ('octo/app-public', {n}, 'Lane {n}', 'https://github.com/octo/app-public/pull/{n}', {login}, 'OPEN-1')`},
	{"pull_request_heads.pull_request_author", loginTyped, `insert into pull_request_heads (repo, number, head_sha, state, issue_key, pull_request_author) values ('octo/app-{n}', {n}, repeat('a', 40), 'open', {issue}, {login})`},
	{"workflow_task_pull_requests.original_author", loginTyped, `insert into workflow_task_pull_requests (repo, number, issue_key, task_key, original_author) values ('octo/app-{n}', {n}, {issue}, 'lane-{n}', {login})`},
	{"artifact_versions.authors", loginTyped, `update artifact_versions set authors = jsonb_build_array(jsonb_build_object('kind', 'user', 'id', {login}))
		where artifact_id = (select id from artifacts where issue_key = {issue} and is_primary)`},

	{"comments.body, a private mention", loginProse, `insert into comments (issue_key, author, body) values ({issue}, '{"kind":"user","id":"alice"}', 'Ask dispatch://person/' || {login} || ' first.')`},
	{"events.payload, a private assignee", loginProse, `insert into events (issue_key, seq, type, actor, payload, notify) values ({issue}, 5000 + {n}, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('assignee', {login}), false)`},

	{"comments.author, a public comment", loginPublic, `insert into comments (issue_key, author, body) values ('OPEN-1', jsonb_build_object('kind', 'user', 'id', {login}), 'Seen.')`},
	{"priority_nodes.attributes, an owner", loginPublic, `insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('priority', gen_random_uuid()::text, 'priority', 'project', 'live', jsonb_build_object('title', 'Lane {n}', 'owner', {login}), now(), '{"kind":"user","id":"alice"}', 0)`},

	{"comments.body, a public mention", loginPrinted, `insert into comments (issue_key, author, body) values ('OPEN-1', '{"kind":"user","id":"alice"}', 'Ask dispatch://person/' || {login} || ' first.')`},
	{"search_records.caller_id, a public record", loginPublic, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (gen_random_uuid(), now(), '/api/v1/search', 'user', {login}, 'web', 'lane', false, '{}', true, 1, 0, false, 'plain', '{}', '{}', '[]', 1, 'ok', '1')`},
}

const loginCaseFirstSeq = 1000

// printedLoginColumns are the columns that hold a login which a public comment's text alone prints: the
// text, and the search index that the server builds from it.
var printedLoginColumns = []string{"comments.body", "comments.search", "search_items.search", "search_items.text", "search_term_stats.lexeme", "search_word_counts.word"}

// TestNoLetterCaseOfAPrivateLoginStaysInTheCopy seeds each column that stores a login twice, for
// two people whom an event of a private issue names too. The first is spelled in the event in
// another case than in the column, the second in the same case. The first one's name has two words, each
// of which a public login has too. The copy holds neither login in any
// case, and the column and the event name one made-up login, unless the column's row is a public
// project's or a person's own node: then the event keeps the login as it spells it. A public text that no
// row lists the people of keeps the login that it prints, which proves nothing: the event names a made-up one.
func TestNoLetterCaseOfAPrivateLoginStaysInTheCopy(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	projects := []string{"SPLT", "SAME"}
	for _, project := range append([]string{"OPEN"}, projects...) {
		writeSmallCopySource(t, c.database, project, 1)
		c.exec(`insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which door is open?')`, project+"-1")
	}
	person := func(n int) string {
		name := "vex" + string(rune('a'+n/26)) + string(rune('a'+n%26))
		if projects[n%len(projects)] == "SAME" {
			return name + "ley"
		}
		return name + ".ley"
	}
	capital := func(name string) string { return strings.ToUpper(name[:1]) + name[1:] }
	anchor := func(issue string, seq int, login string) {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'comment.created', jsonb_build_object('kind', 'user', 'id', $3::text), '{}', false)`, issue, seq, login)
	}
	anchor("OPEN-1", 2*loginCaseFirstSeq, "kim.ley@example.com")
	var names, spelled []string
	for i, column := range loginColumns {
		for j, project := range projects {
			n := len(projects)*i + j
			name := person(n)
			if first, _, two := strings.Cut(name, "."); two {
				anchor("OPEN-1", 2*loginCaseFirstSeq+1+n, first+".stone@example.com")
			}
			names = append(names, name)
			stored, other := name, capital(name)
			if column.kind == loginTyped {
				stored, other = other, stored
			}
			if project == "SAME" {
				other = stored
			}
			spelled = append(spelled, other)
			issue := project + "-1"
			anchor(issue, loginCaseFirstSeq+n, other+"@example.com")
			c.exec(strings.NewReplacer("{login}", sqlLiteral(stored+"@example.com"), "{issue}", sqlLiteral(issue), "{project}", sqlLiteral(project), "{n}", strconv.Itoa(n+1)).Replace(column.seed))
		}
	}
	const serverWord = "grant"
	if !copyServerVocabulary[serverWord] {
		t.Fatalf("%q is no word of the server's vocabulary", serverWord)
	}
	serverWordSeq := loginCaseFirstSeq + len(names)
	anchor("SPLT-1", serverWordSeq, capital(serverWord)+"@example.com")
	c.exec(`insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through) values ($1, gen_random_uuid(), 'comment', 'SPLT', 'SPLT-1', now())`, serverWord+"@example.com")
	source := c.holders(names)
	for i, name := range names {
		column := strings.Split(loginColumns[i/2].column, ",")[0]
		if !slices.Contains(source[name], column) {
			t.Errorf("the source holds %s in %v, not in the seeded column %s", name, source[name], column)
		}
	}
	schema, err := readCopyIDSchema(context.Background(), c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	byTable, err := keptTextColumns(context.Background(), c.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	read := map[string][]string{}
	for _, table := range copyIDTables(schema, byTable) {
		for _, column := range table.columns {
			read[table.name] = append(read[table.name], column.name)
		}
	}
	for table, columns := range copyLogins {
		for column := range columns {
			if !slices.Contains(read[table], column) {
				t.Errorf("copyLogins names %s.%s, which the id rule does not read", table, column)
			}
		}
	}
	c.copy(2, projects...)

	image := func(seq int) string {
		return c.read(`select string_agg(distinct split_part(actor->>'id', '@', 1), ',') from events where seq = $1`, seq)
	}
	holders := c.holders(names)
	var table strings.Builder
	fmt.Fprintf(&table, "%-40s %-9s %-22s %s\n", "column", "owned", "another case", "the same case (control)")
	for i, column := range loginColumns {
		place := strings.Split(column.column, ",")[0]
		tableName, columnName, _ := strings.Cut(place, ".")
		var verdicts [2]string
		for j := range projects {
			n := len(projects)*i + j
			held := holders[names[n]]
			masked := image(loginCaseFirstSeq + n)
			related := c.read(fmt.Sprintf(`select exists (select from %s t where strpos(lower(t.%s::text), lower($1)) > 0)::text`, quoteIdent(tableName), quoteIdent(columnName)), masked) == "true"
			verdicts[j] = loginVerdict(held, related)
			if column.kind == loginProse && len(held) == 0 {
				verdicts[j] = "MASKED AS PROSE"
			}
			if column.kind == loginPublic {
				if masked != spelled[n] {
					t.Errorf("%s holds %s, and the private event's %s reads %s, want it kept", column.column, names[n], spelled[n], masked)
				}
				verdicts[j] = "READABLE IN BOTH"
			}
			if column.kind == loginPrinted {
				if masked == spelled[n] || !slices.Equal(held, printedLoginColumns) {
					t.Errorf("%s: the copy holds %s in %v, want %v, and the private event's %s reads %s, want another", column.column, names[n], held, printedLoginColumns, spelled[n], masked)
				}
				verdicts[j] = "PRINTED ALONE"
			}
			if column.kind == loginPublic || column.kind == loginPrinted || verdicts[j] == "MASKED AND THE SAME" || verdicts[j] == "MASKED AS PROSE" {
				continue
			}
			spelled := "another case than"
			if j == 1 {
				spelled = "the same case as"
			}
			t.Errorf("%s, in %s the private event: %s, held in %v", column.column, spelled, verdicts[j], held)
		}
		owned := "no owner"
		if schema.holdsPrivateRows(tableName, nil) {
			owned = "owned"
		}
		fmt.Fprintf(&table, "%-40s %-9s %-22s %s\n", column.column, owned, verdicts[0], verdicts[1])
	}
	t.Logf("each column that stores a login, after the copy:\n%s", table.String())
	if kept := c.read(`select count(*)::text from user_threads where starts_with(login, $1)`, serverWord+"@"); kept != "0" {
		t.Errorf("%s rows of user_threads hold the login %s@, a word of the server's vocabulary, whose private event names %s", kept, serverWord, image(serverWordSeq))
	}
}

// TestALoginThatOneColumnAloneHoldsIsReplaced gives each of these columns, in a private project's row, a
// login that nothing else names and whose every word a public login has too. The copy holds none of them.
func TestALoginThatOneColumnAloneHoldsIsReplaced(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	writeSmallCopySource(t, c.database, "SHUT", 1)
	logins := map[string]string{
		"pull_request_heads.pull_request_author":      "ann-hale",
		"workflow_task_pull_requests.original_author": "bob-hale",
		"workflow_run_report_acceptances.key_owner":   "eve.hale@example.com",
		"workflow_run_report_refusals.key_owner":      "fern.hale@example.com",
	}
	for i, login := range []string{"ann.stone@example.com", "bob.stone@example.com", "eve.stone@example.com", "fern.stone@example.com", "kim.hale@example.com"} {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('OPEN-1', $1, 'comment.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`, loginCaseFirstSeq+i, login)
	}
	for i, column := range loginColumns {
		if login := logins[column.column]; login != "" {
			c.exec(strings.NewReplacer("{login}", sqlLiteral(login), "{issue}", sqlLiteral("SHUT-1"), "{n}", strconv.Itoa(i+1)).Replace(column.seed))
		}
	}
	names := slices.Sorted(maps.Values(logins))
	source := c.holders(names)
	for column, login := range logins {
		if held := source[login]; !slices.Equal(held, []string{column}) {
			t.Errorf("the source holds %s in %v, want it in %s alone", login, held, column)
		}
	}
	c.copy(1, "SHUT")

	for login, held := range c.holders(names) {
		t.Errorf("the copy holds %s in %v", login, held)
	}
}

// TestARowTheServerWritesBesideAnAuthorProvesNoLoginPublic gives people the rows that the server writes
// beside an author whoever may read what they wrote. Harrowgate writes a private comment by hand and
// Kestrelby one through a session, Ainderby's private message reaches a session, whose node names the
// sender, Pennyfold's role has a node and a page, and Larkmoor's one node is reserved for its author.
// The copy holds none of them in any letter case in any column of any table, and each one's rows name
// one made-up login, but for an event's payload, which the scrub replaces as text. Burneston and
// Thirlby, who have the same rows and one public comment or event, keep their logins in every spelling.
// No tuple names a person or a session that the graph does not hold.
func TestARowTheServerWritesBesideAnAuthorProvesNoLoginPublic(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	writeSmallCopySource(t, c.database, "SHUT", 1)
	private, public := []string{"harrowgate", "kestrelby", "ainderby", "pennyfold", "larkmoor"}, []string{"burneston", "thirlby"}
	address := func(name string) string { return strings.ToUpper(name[:1]) + name[1:] + "@example.com" }
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, c.database)
		for _, comment := range [][2]string{{"harrowgate", "SHUT-1"}, {"burneston", "SHUT-1"}, {"burneston", "OPEN-1"}, {"thirlby", "SHUT-1"}} {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+comment[1]+"/comments", strings.NewReader(`{"body":"Seen."}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", address(comment[0]))
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusCreated {
				t.Fatalf("a comment of %s -> %d: %s", comment[0], answer.Code, answer.Body.String())
			}
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	facts := func(nodes []graphstore.Node, tuples []graphstore.Tuple, claims []graphstore.Claim) {
		arms, params, err := graphstore.WriteArms(1, nodes, tuples, claims)
		if err != nil {
			t.Fatal(err)
		}
		c.exec("with "+arms+" select 1", params...)
	}
	now := time.Now()
	for name, session := range map[string]string{"kestrelby": "ses-kilnfold", "burneston": "ses-cowgarth"} {
		owner := address(name)
		actor := model.Actor{Kind: "session", ID: session, Owner: &owner, Act: &model.ActorAct{Session: session}}
		var comment string
		if err := c.database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ('SHUT-1', $1, 'Seen.') returning id::text`, actor).Scan(&comment); err != nil {
			t.Fatal(err)
		}
		node, tuples := graphstore.CommentFacts(nil, comment, actor, now, graphstore.NoEvent, "", "", "SHUT", nil)
		authors, authored, named := graphstore.AuthorFacts(graphstore.KindComment, comment, actor, now, graphstore.NoEvent)
		if !named || len(authors) != 2 {
			t.Fatalf("a session of %s names %d nodes, want the session's and the person's", name, len(authors))
		}
		facts(append(authors, node), append(tuples, authored...), nil)
	}
	sender := model.Actor{Kind: "user", ID: address("ainderby")}
	facts([]graphstore.Node{graphstore.SessionNode("ses-receiver", sender, now, graphstore.NoEvent)}, nil, nil)
	nodes, claims := graphstore.RoleFacts(nil, nil, "lane-keeper", model.Actor{Kind: "user", ID: address("pennyfold")}, now, graphstore.NoEvent)
	facts(nodes, nil, claims)
	c.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('lens', gen_random_uuid()::text, 'lens', 'author', 'live', now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0)`, address("larkmoor"))
	for i, name := range slices.Concat(private, public) {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('SHUT-1', $1, 'comment.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`, loginCaseFirstSeq+i, address(name))
		c.exec(`insert into people (email) values ($1) on conflict (email) do update set email = excluded.email`, name+"@example.com")
		c.exec(`insert into session_owners (session_id, login) values (gen_random_uuid()::text, $1)`, name+"@example.com")
	}
	c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('OPEN-1', $1, 'comment.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`, 2*loginCaseFirstSeq, address("thirlby"))
	c.exec(`insert into issue_role_holders (issue_key, role, session) values ('SHUT-1', 'release', 'harrowgate-lane')`)

	const (
		derived = `(select 'node' as what, kind, id, made_by::text as held from graph_nodes where kind in ('person', 'session', 'role', 'page')
			union all select 'tuple', from_kind || ' ' || kind, from_id, to_id || ' ' || who::text from graph_tuples where from_kind in ('person', 'session', 'role', 'page')
			union all select 'person', '', email, '' from people)`
		counted = `select string_agg(concat_ws(' ', what, kind, n), ', ' order by what, kind) from (select what, kind, count(*) as n from ` + derived + ` d group by 1, 2) c`
		gone    = `select count(*)::text from graph_tuples t where t.to_kind in ('person', 'session') and not exists (select from graph_nodes n where n.kind = t.to_kind and n.id = t.to_id)
			or t.from_kind in ('person', 'session', 'role', 'page') and not exists (select from graph_nodes n where n.kind = t.from_kind and n.id = t.from_id)`
	)
	named := func(names []string) string {
		return c.read(`select coalesce(string_agg(concat_ws(' ', what, kind, id, held), e'\n' order by what, kind, id, held), '') from `+derived+` d
			where exists (select from unnest($1::text[]) n where strpos(lower(concat_ws(' ', id, held)), n) > 0)`, names)
	}
	rows, publicRows := c.read(counted), named(public)
	if got := c.read(gone); got != "0" {
		t.Fatalf("%s tuples of the source name a node that it does not hold", got)
	}
	source := c.holders(private)
	for name, wanted := range map[string][]string{
		"harrowgate": {"graph_nodes.id", "graph_nodes.made_by", "graph_tuples.from_id", "graph_tuples.to_id", "graph_tuples.who", "people.email"},
		"kestrelby":  {"graph_nodes.id", "graph_nodes.made_by", "graph_tuples.to_id", "graph_tuples.who", "people.email"},
		"ainderby":   {"graph_nodes.made_by", "people.email"},
		"pennyfold":  {"graph_nodes.made_by", "graph_tuples.who", "people.email"},
	} {
		for _, column := range wanted {
			if !slices.Contains(source[name], column) {
				t.Errorf("the source holds %s in %v, not in %s", name, source[name], column)
			}
		}
	}
	c.copy(1, "SHUT")

	holders := c.holders(private)
	var images []string
	for i, name := range private {
		if len(holders[name]) > 0 {
			t.Errorf("the copy holds %s, whom no row that others see names, in %v", name, holders[name])
		}
		image := strings.ToLower(c.read(`select string_agg(distinct actor->>'id', ',') from events where seq = $1`, loginCaseFirstSeq+i))
		images = append(images, image)
		word, _, _ := strings.Cut(image, "@")
		held := c.holders([]string{word})[word]
		for _, column := range source[name] {
			table, stored, _ := strings.Cut(column, ".")
			if slices.Contains(copyEmptyOf(table), stored) {
				if left := c.read(`select count(` + quoteIdent(stored) + `)::text from ` + quoteIdent(table)); left != "0" {
					t.Errorf("the copy holds %s values in %s, where the source holds the login of %s, want none", left, column, name)
				}
				continue
			}
			if column != "events.payload" && !slices.Contains(held, column) {
				t.Errorf("the copy holds the made-up name of %s in %v, not in %s, where the source holds the login", name, held, column)
			}
		}
	}
	if slices.Sort(images); len(slices.Compact(images)) != len(private) {
		t.Errorf("the made-up logins are %v, want one for each of %d people", images, len(private))
	}
	if got := c.read(gone); got != "0" {
		t.Errorf("%s tuples of the copy name a node that it does not hold", got)
	}
	if got := c.read(counted); got != rows {
		t.Errorf("the copy holds the rows %s, want %s", got, rows)
	}
	if got := named(public); got != publicRows {
		t.Errorf("the rows beside the two people whom others see read\n%s\nwant\n%s", got, publicRows)
	}
	for i, name := range public {
		if got := c.read(`select string_agg(distinct actor->>'id', ',') from events where seq = $1`, loginCaseFirstSeq+len(private)+i); got != address(name) {
			t.Errorf("the private event of %s reads %s, want it kept", name, got)
		}
	}
}

// TestARowOfOneReaderProvesNoLoginPublic seeds each table whose row only the person it names may read
// with three people's rows on a public issue. A private event names the first two with a capital, and a
// public one names the second. No other row names the third. The copy holds the first and the third in
// no letter case, and the first one's rows name the login that the private event names; the second
// stays readable. Each keeps its count of rows.
func TestARowOfOneReaderProvesNoLoginPublic(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
		c.exec(`insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Which door is open?')`, project+"-1")
	}
	event := func(issue string, seq int, login string) {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'comment.created', jsonb_build_object('kind', 'user', 'id', $3::text), '{}', false)`, issue, seq, login+"@example.com")
	}
	tables := []string{"answer_agreements", "user_ask_snooze", "user_document_reads", "user_issue_state", "user_threads"}
	alone := func(i int) string { return "wick" + string(rune('a'+i)) + "holme" }
	known := func(i int) string { return "strath" + string(rune('a'+i)) + "more" }
	only := func(i int) string { return "thorn" + string(rune('a'+i)) + "wold" }
	var names []string
	for i, table := range tables {
		at := slices.IndexFunc(loginColumns, func(column loginColumn) bool { return column.column == table+".login" })
		if at < 0 {
			t.Fatalf("loginColumns seeds no %s.login", table)
		}
		seed := func(name string) {
			names = append(names, name)
			c.exec(strings.NewReplacer("{login}", sqlLiteral(name+"@example.com"), "{issue}", "'OPEN-1'", "{project}", "'OPEN'").Replace(loginColumns[at].seed))
		}
		for j, name := range []string{alone(i), known(i)} {
			seed(name)
			event("SHUT-1", loginCaseFirstSeq+2*i+j, strings.ToUpper(name[:1])+name[1:])
		}
		seed(only(i))
		event("OPEN-1", 2*loginCaseFirstSeq+i, known(i))
	}
	c.copy(2, "SHUT")

	holders := c.holders(names)
	for i, table := range tables {
		for _, name := range []string{alone(i), only(i)} {
			if held := holders[name]; len(held) > 0 {
				t.Errorf("the copy holds %s, whom only %s names on public content, in %v", name, table, held)
			}
		}
		if got := c.read(`select concat_ws(' ', count(*), count(distinct login)) from ` + quoteIdent(table) + ` where login <> 'alice'`); got != "6 3" {
			t.Errorf("%s holds %s rows and people, want the three people's and their replicas'", table, got)
		}
		for j, want := range []string{"", "Strath" + known(i)[len("strath"):] + "@example.com"} {
			actor := c.read(`select string_agg(distinct actor->>'id', ',') from events where seq = $1`, loginCaseFirstSeq+2*i+j)
			if want != "" && actor != want {
				t.Errorf("the private event reads %s, want %s, whom a public event names", actor, want)
			}
			if rows := c.read(`select count(*)::text from `+quoteIdent(table)+` where login = lower($1)`, actor); rows != "2" {
				t.Errorf("%s holds %s rows of %s, want the source's and its replica's", table, rows, actor)
			}
		}
	}
}

// TestAPersonsOwnMarkIsReadableWhereItsEventIs marks public content through the server. It writes an
// event for a mark of an issue or an ask, which it gives to everybody who sees the project, and none
// for a document's read or an agreement with an answer: no other person reads who made those.
func TestAPersonsOwnMarkIsReadableWhereItsEventIs(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	marks := []struct {
		table, person, path, body, kept string
		shown                           bool
	}{
		{"user_document_reads", "wickaholme", "/api/v1/me/documents/{document}/read", `{"version":1}`, "artifact_id, version", false},
		{"answer_agreements", "wickbholme", "/api/v1/asks/{answered}/agreement", `{"answer_event_id":{answer},"agreed":true}`, "ask_id, answer_event_id", false},
		{"user_issue_state", "wickcholme", "/api/v1/me/issues/OPEN-1/state", `{"pinned":true}`, "issue_key, pinned, last_read_seq, dismissed, seq", true},
		{"user_ask_snooze", "wickdholme", "/api/v1/me/asks/{open}/snooze", `{"snoozed_until":"2099-01-01T00:00:00Z"}`, "ask_id", true},
	}
	var log string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, c.database)
		send := func(person, method, path, body string) string {
			request := httptest.NewRequest(method, path, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Dispatch-User", person+"@example.com")
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, request)
			if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
				t.Fatalf("%s %s of %s -> %d: %s", method, path, person, answer.Code, answer.Body.String())
			}
			return answer.Body.String()
		}
		for _, question := range []string{"Which door is open?", "Which door is shut?"} {
			copyTestPost(t, handler, "/api/v1/issues/OPEN-1/asks", `{"question":"`+question+`","urgency":"low","options":[{"label":"Yes","description":"Go on"}]}`)
		}
		ask := func(question string) string {
			return c.read(`select id::text from asks where issue_key = 'OPEN-1' and question = $1`, question)
		}
		answered := ask("Which door is open?")
		copyTestPost(t, handler, "/api/v1/asks/"+answered+"/answer", `{"expected_edited_at":null,"selected":["Yes"]}`)
		fill := strings.NewReplacer("{answered}", answered, "{open}", ask("Which door is shut?"),
			"{document}", c.read(`select id::text from artifacts where issue_key = 'OPEN-1' and is_primary`),
			"{answer}", c.read(`select id::text from events where type = 'ask.answered' and payload->>'id' = $1`, answered))
		for _, mark := range marks {
			send(mark.person, http.MethodPut, fill.Replace(mark.path), fill.Replace(mark.body))
		}
		log = send("bystander", http.MethodGet, "/api/v1/events/log?after=0", "")
	})
	if t.Failed() {
		t.FailNow()
	}
	var names, kept []string
	for _, mark := range marks {
		names = append(names, mark.person)
		kept = append(kept, c.read(`select concat_ws(' ', `+mark.kept+`) from `+quoteIdent(mark.table)+` where login = $1`, mark.person+"@example.com"))
		if shown := strings.Contains(log, mark.person); shown != mark.shown {
			t.Errorf("the event log names %s, who wrote to %s, to another person: %t, want %t", mark.person, mark.table, shown, mark.shown)
		}
	}
	c.copy(2, "SHUT")

	holders := c.holders(names)
	for i, mark := range marks {
		if readable := len(holders[mark.person]) > 0; readable != mark.shown {
			t.Errorf("the copy holds %s, who wrote to %s, in %v, want readable %t", mark.person, mark.table, holders[mark.person], mark.shown)
		}
		if got := c.read(`select concat_ws(' ', count(*), count(*) filter (where concat_ws(' ', `+mark.kept+`) = $1)) from `+quoteIdent(mark.table), kept[i]); got != "2 1" {
			t.Errorf("%s holds %s rows and rows that read %q, want the source's as it was and its replica's", mark.table, got, kept[i])
		}
	}
}

// TestASearchRecordProvesNothingPublicButItsCaller searches, as Alice, for what Quenby wrote, who only asked
// the assistant, and nobody else sees that. No project is private, so the record is one that everybody may
// read. The copy holds Quenby's login in no letter case, and the record still names the document that it
// found and the person who asked.
func TestASearchRecordProvesNothingPublicButItsCaller(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	asked := c.run("Quenby@example.com", "Which lane?")
	c.exec(`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		select gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'web', 'the ledger', false, '{"projects":["OPEN"],"project_count":1,"author":"quenby@example.com"}', true, 2, 0, false, 'plain',
			'{document,document}', array[id::text, ref_key], '[]', 1, 'ok', '1' from artifacts where issue_key = 'OPEN-1' and is_primary`)
	if held := c.holders([]string{"quenby"})["quenby"]; !slices.Contains(held, "search_records.filters") {
		t.Fatalf("the source holds quenby in %v, not in search_records.filters", held)
	}
	c.copy(1, []string{}...)

	if held := c.holders([]string{"quenby"})["quenby"]; len(held) > 0 {
		t.Errorf("the copy holds quenby in %v", held)
	}
	if got := c.read(`select concat_ws(' ', r.caller_id, r.words, r.result_ids[2] = a.ref_key, lower(n.made_by->>'id') = r.filters->>'author')
		from search_records r join artifacts a on a.id::text = r.result_ids[1] join graph_nodes n on n.kind = 'interaction' and n.id = $1`, asked); got != "alice the ledger t t" {
		t.Errorf("the record reads its caller, its words, and whether it names the document and the person who asked as %q", got)
	}
}

// TestTheAuthorASearchAsksForIsALoginThatProvesNothing searches the private and the public project for
// what a person wrote, each time in another letter case. A name that no public row proves has one
// made-up login in both records and in a private event, the vocabulary's word grant as an address too. A
// person whom a public event names, or who searched the public project, is readable in each spelling.
func TestTheAuthorASearchAsksForIsALoginThatProvesNothing(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	people := []struct {
		private, public, event, issue, caller string
		readable                              bool
	}{
		{private: "ramsholt", event: "Ramsholt", issue: "SHUT-1"},
		{private: "selworthy", public: "Selworthy"},
		{private: "Grant", public: "grant"},
		{private: "tindale", public: "TINDALE", event: "Tindale", issue: "OPEN-1", readable: true},
		{private: "Uldale", public: "uldale", caller: "uldale", readable: true},
	}
	id := func(person, n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", 10*person+n) }
	search := func(id, caller, project, author string) {
		c.exec(`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
			values ($1::uuid, now(), '/api/v1/search', 'user', $2, 'web', 'the lane', false, jsonb_strip_nulls(jsonb_build_object('projects', jsonb_build_array($3::text), 'project_count', 1, 'author', nullif($4::text, '@example.com'))), true, 1, 0, false, 'plain', '{}', '{}', '[]', 1, 'ok', '1')`,
			id, caller, project, author+"@example.com")
	}
	for i, p := range people {
		search(id(i, 0), "alice", "SHUT", p.private)
		search(id(i, 1), "alice", "OPEN", p.public)
		if p.caller != "" {
			search(id(i, 2), p.caller+"@example.com", "OPEN", "")
		}
		if p.event != "" {
			c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ($1, $2, 'comment.created', jsonb_build_object('kind', 'user', 'id', $3::text), '{}', false)`,
				p.issue, loginCaseFirstSeq+i, p.event+"@example.com")
		}
	}
	c.copy(1, "SHUT")

	images := map[string]string{}
	for i, p := range people {
		var logins []string
		for _, held := range []struct{ was, now string }{
			{p.private, c.read(`select filters->>'author' from search_records where id = $1::uuid`, id(i, 0))},
			{p.public, c.read(`select coalesce(filters->>'author', '') from search_records where id = $1::uuid`, id(i, 1))},
			{p.caller, c.read(`select coalesce((select caller_id from search_records where id = $1::uuid), '')`, id(i, 2))},
			{p.event, c.read(`select coalesce((select actor->>'id' from events where seq = $1), '')`, loginCaseFirstSeq+i)},
		} {
			if held.was == "" {
				continue
			}
			logins = append(logins, held.now)
			if kept := held.now == held.was+"@example.com"; kept != p.readable {
				t.Errorf("the copy reads %s as %s, want it kept %t", held.was, held.now, p.readable)
			}
		}
		for _, login := range logins {
			if !strings.EqualFold(login, logins[0]) {
				t.Errorf("the rows of %s read %v, want one login", p.private, logins)
			}
		}
		if other, taken := images[strings.ToLower(logins[0])]; taken {
			t.Errorf("%s and %s both read %s", p.private, other, logins[0])
		}
		images[strings.ToLower(logins[0])] = p.private
	}
}

// TestAPrivateLoginIsReplacedWholeInAText names private logins of whose words public logins have most. Each
// word of a private name is replaced, a letter and a number too, and the domain where no public login has it,
// but for its last word. A text keeps a longer address, a public login, and a word that stands alone.
func TestAPrivateLoginIsReplacedWholeInAText(t *testing.T) {
	t.Parallel()
	ids := &copyPrivateIDs{seed: 7, taken: map[string]bool{}, words: map[string]string{"Vexley": "Quorbit", "vexley": "quorbit"}, logins: map[string]string{}}
	read := &copyReadLogins{private: map[string]bool{}, public: map[string]bool{"eve.marsh@example.com": true, "eve.marsh@": true, "@example.com": true}}
	for _, login := range []string{
		"ann.hale@example.com", "marsh@example.com", "j.smith@example.com", "lane.42@example.com", "vexley@example.com",
		"amy.reed@mail.example.org", "fern-marsh", "grant",
	} {
		read.private[login] = true
		for _, word := range copyWords(login) {
			ids.taken[word] = true
		}
	}
	if err := ids.nameLogins(read); err != nil {
		t.Fatal(err)
	}
	for login := range read.private {
		made := ids.logins[login]
		name, domain, _ := strings.Cut(login, "@")
		was, is, replaced := copyWords(login), copyWords(made), len(copyWords(name))
		if domain == "mail.example.org" {
			replaced = len(was) - 1
		}
		if marks := copyLoginWord.ReplaceAllString(login, ""); len(is) != len(was) || copyLoginWord.ReplaceAllString(made, "") != marks {
			t.Errorf("%s is made %s, want the same marks between its words", login, made)
			continue
		}
		for i := range was {
			if (is[i] != was[i]) != (i < replaced) {
				t.Errorf("%s is made %s, want its first %d words replaced and no other", login, made, replaced)
				break
			}
		}
	}
	ann, fern, marsh := ids.logins["ann.hale@example.com"], ids.logins["fern-marsh"], ids.logins["marsh@example.com"]
	name, _, _ := strings.Cut(ann, "@")
	const kept = "x.ann.hale@example.com ann.hale@example.com.org ann.hale-lane ann hale Hale @marsh"
	for text, want := range map[string]string{
		kept:                   kept,
		"ann.hale@example.com": ann,
		"ANN.HALE@EXAMPLE.COM": strings.ToUpper(ann),
		"Ask person:ann.hale@example.com or 'ann.hale@example.com'.": "Ask person:" + ann + " or '" + ann + "'.",
		"https://host/open?next=%2Fann.hale%40example.com%2Fopen":    "https://host/open?next=%2F" + strings.Replace(ann, "@", "%40", 1) + "%2Fopen",
		"ann.hale/fix-door fern-marsh/fix-door":                      name + "/fix-door " + fern + "/fix-door",
		"marsh@example.com eve.marsh@example.com":                    marsh + " eve.marsh@example.com",
		"https://host/marsh%40example.com":                           "https://host/" + strings.Replace(marsh, "@", "%40", 1),
		"Vexley wrote to vexley@example.com":                         "Quorbit wrote to quorbit@example.com",
		"grant @grant":                                               "grant @" + ids.logins["grant"],
	} {
		if got := ids.text(text); got != want {
			t.Errorf("the id rule reads %q as %q, want %q", text, got, want)
		}
	}
}

// TestALoginThatNoPublicRowHoldsIsReplacedThoughItsWordsArePublic has public logins with each word of four
// others, and no private project. Ann Hale and Marsh ask the assistant, Bob Stone reads a public document,
// and the delivery settings alone name stone-marsh. The copy gives each of the four another login. Ann Hale's
// is the same in her person's row, her session, a search for what she wrote and the cause of a failed read,
// where her address is part of a URL, as Marsh's is in another. The copy keeps every public login.
func TestALoginThatNoPublicRowHoldsIsReplacedThoughItsWordsArePublic(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	public := []string{"ann.stone@example.com", "bob.hale@example.com", "eve.marsh@example.com"}
	for i, login := range public {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('OPEN-1', $1, 'comment.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`, loginCaseFirstSeq+i, login)
	}
	ann, marsh := c.run("Ann.Hale@Example.com", "Which lane?"), c.run("marsh@example.com", "Which door?")
	c.exec(`insert into people (email) values ('ann.hale@example.com')`)
	c.exec(`insert into session_owners (session_id, login) values ('ses-of-hale', 'ann.hale@example.com')`)
	c.exec(`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, pipeline_version)
		values (gen_random_uuid(), now(), '/api/v1/search', 'user', 'alice', 'web', 'the lane', false, '{"projects":["OPEN"],"project_count":1,"author":"ann.hale@example.com"}', true, 1, 0, false, 'plain', '{}', '{}', '[]', 1, 'ok', '1')`)
	const body = "https://host/people/%[1]s%%40example.com of eve.marsh@example.com, %[1]s/fix-door, Ann Hale"
	const link = "https://host/people/%s%%40example.com"
	c.exec(`insert into github_read_attempts (read, at, succeeded, cause) values ('delivery_reconcile', now(), false, $1), ('ci_reconcile', now(), false, $2)`, fmt.Sprintf(body, "ann.hale"), fmt.Sprintf(link, "marsh"))
	c.reads("bob.stone")
	c.exec(`insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, updated_by, production_job_names, population_authors)
		values ('octo/app', 'deploy.yaml', 'checks.yaml', '{"kind":"user","id":"alice"}', '{deploy}', '{stone-marsh}')`)
	c.copy(1)

	const asked = `select made_by->>'id' from graph_nodes where kind = 'interaction' and id = $1`
	made := map[string]string{
		"ann.hale@example.com":  strings.ToLower(c.read(asked, ann)),
		"marsh@example.com":     c.read(asked, marsh),
		"bob.stone@example.com": c.readers(),
		"stone-marsh":           c.read(`select array_to_string(population_authors, ' ') from delivery_settings`),
	}
	for login, image := range made {
		name, domain, _ := strings.Cut(login, "@")
		imageName, imageDomain, _ := strings.Cut(image, "@")
		was, is := copyWords(name), copyWords(imageName)
		if len(is) != len(was) || imageDomain != domain || slices.ContainsFunc(is, func(word string) bool { return slices.Contains(was, word) }) {
			t.Errorf("the copy reads %s as %s, want another word for each of its name", login, image)
		}
	}
	image := made["ann.hale@example.com"]
	name, _, _ := strings.Cut(image, "@")
	if held := c.holders([]string{"ann.hale"})["ann.hale"]; len(held) > 0 {
		t.Errorf("the copy holds ann.hale in %v", held)
	}
	if got := c.read(`select concat_ws(' ', (select count(*) from people where email = $1), (select count(*) from session_owners where login = $1),
			(select count(*) from search_records where filters->>'author' = $1), (select count(*) from going_requests where lower(author->>'id') = $1))`, image); got != "1 1 1 1" {
		t.Errorf("people, session_owners, search_records and going_requests hold %s rows of %s, want one each", got, image)
	}
	marshName, _, _ := strings.Cut(made["marsh@example.com"], "@")
	if got, want := c.read(`select string_agg(cause, ' ' order by length(cause) desc) from github_read_attempts`), fmt.Sprintf(body, name)+" "+fmt.Sprintf(link, marshName); got != want {
		t.Errorf("the causes of the failed reads are %q, want %q", got, want)
	}
	for i, login := range public {
		if got := c.read(`select string_agg(actor->>'id', ' ') from events where seq = $1`, loginCaseFirstSeq+i); got != login {
			t.Errorf("the public event of %s reads %s", login, got)
		}
	}
}

// TestASettingProvesNoLoginPublicButTheServersOwn names the App that the server writes as, GitHub's own and
// four people as authors of the delivery settings. One of the people also makes the commit statuses of a
// repository and another owns its code. A person's login is replaced in each place alike, though the
// copy keeps each word of three of them.
func TestASettingProvesNoLoginPublicButTheServersOwn(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	const server = 2
	authors := []string{"legion-implementer[bot]", "github-actions[bot]", "fern-marsh", "page-lane", "grant", "may"}
	for _, word := range []string{"page", "lane", "grant", "may"} {
		if !copyServerVocabulary[word] {
			t.Fatalf("%q is no word of the server's vocabulary", word)
		}
	}
	c.exec(`insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, updated_by, production_job_names, population_authors)
		values ('octo/app', 'deploy.yaml', 'checks.yaml', '{"kind":"user","id":"alice"}', '{deploy}', $1)`, authors)
	for i, login := range []string{"github-actions[bot]", "page-lane"} {
		c.exec(`insert into ci_check_maps (repo, commit_sha, blob_sha, apps, status_creator_login, status_creator_id) values ('octo/app', repeat('a', 40), repeat($2::text, 40), '[]', $1, 7)`, login, strconv.Itoa(i))
	}
	c.exec(`insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values ('octo/app', repeat('a', 40), 'CODEOWNERS', '/grant @grant @octo/team', '', now())`)
	c.copy(1)

	copied := strings.Fields(c.read(`select array_to_string(population_authors, ' ') from delivery_settings`))
	if len(copied) != len(authors) {
		t.Fatalf("the settings name %v, want an author for each of %v", copied, authors)
	}
	for i, login := range authors {
		if (copied[i] == login) != (i < server) {
			t.Errorf("the settings name %s as %s, want the server's and GitHub's own kept and no other", login, copied[i])
		}
	}
	if got, want := c.read(`select string_agg(status_creator_login, ' ' order by blob_sha) from ci_check_maps`), "github-actions[bot] "+copied[3]; got != want {
		t.Errorf("the check maps name %q, want %q", got, want)
	}
	if got, want := c.read(`select content from merge_window_code_owners`), "/grant @"+copied[4]+" @octo/team"; got != want {
		t.Errorf("the code owners read %q, want %q", got, want)
	}
}

// TestAnAnswerOfManyLinesIsStillJSONInTheCopy gives a run that its author alone reads an answer of many
// lines, so an escaped newline stands before a word in the frame that its graph tuple holds as text.
func TestAnAnswerOfManyLinesIsStillJSONInTheCopy(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	writeSmallCopySource(t, c.database, "OPEN", 1)
	const lines = 12
	answer := strings.Repeat("Quokka lane of the answer\n", lines) + "Quokka"
	run := c.run("alice", "Which lane?", answer)
	c.copy(1)

	const frames = `from graph_tuples t join going_events e on e.request_id::text = t.from_id where t.kind = 'frame' and t.from_id = $1`
	if got := c.read(`select concat_ws(' ', count(*), bool_and(t.to_id = `+graphstore.FrameValueSQL("e.sequence", "e.name", "e.data")+`)) `+frames, run); got != "1 t" {
		t.Errorf("the run's frame and whether it is its event's read %q, want one that is", got)
	}
	if got := c.read(`select t.to_id::jsonb #>> '{data,text}' `+frames, run); strings.Count(got, "\n") != lines || strings.Contains(strings.ToLower(got), "quokka") {
		t.Errorf("the answer reads %q, want %d lines of made-up words", got, lines+1)
	}
}

// TestAPrivateLoginInAPlansTaskIsReplacedWhole names a person in a task of a private plan, behind an & that
// Go's JSON escapes. Public logins have each word of theirs, so no word alone is replaced. The plan's value and
// its node name the login that the person's private event has in the copy, and the server reads the plan.
func TestAPrivateLoginInAPlansTaskIsReplacedWhole(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	for i, login := range []string{"ann.stone@example.com", "bob.hale@example.com"} {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('OPEN-1', $1, 'comment.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`, loginCaseFirstSeq+i, login)
	}
	const planID, privateSeq = "34671590-1234-4234-8234-123456789abc", 2 * loginCaseFirstSeq
	c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('SHUT-1', $1, 'comment.created', '{"kind":"user","id":"ann.hale@example.com"}', '{}', false)`, privateSeq)
	ctx := t.Context()
	tx, err := c.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, _, err := workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
		ID: planID, Issue: "SHUT-1", Project: new("SHUT"), Source: new("owner"), Generation: new(int64(1)),
		Document: workflowstore.PlanDocument{ArtifactID: "44671590-1234-4234-8234-123456789abc", Version: 1},
		Tasks:    []workflowstore.PlanTask{{ID: "build", Role: "implementer", Agent: "main&ann.hale@example.com", Text: "Open the lane.\nThen close it."}},
	}, model.Actor{Kind: "session", ID: "legion-daemon:SHUT", Proven: true}, time.Now().UTC().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	const value = `from workflow_tuples where from_id = $1 and kind = 'tasks' and to_kind = 'value'`
	if raw := c.read(`select to_id `+value, planID); !strings.Contains(raw, `main\u0026ann.hale@example.com`) {
		t.Fatalf("the plan's value is %s, want the login behind an escape", raw)
	}
	c.copy(1, "SHUT")

	made := c.read(`select actor->>'id' from events where seq = $1`, privateSeq)
	if name, _, _ := strings.Cut(made, "@"); slices.Contains(copyWords(name), "ann") || slices.Contains(copyWords(name), "hale") {
		t.Errorf("the private event names %s, want another word for each of the name", made)
	}
	if got := c.read(`select to_id::jsonb #>> '{0,agent}' `+value, planID); got != "main&"+made {
		t.Errorf("the plan's value names %s, want main&%s", got, made)
	}
	if got := c.read(`select attributes #>> '{tasks,0,agent}' from workflow_nodes where kind = 'plan' and id = $1`, planID); got != "main&"+made {
		t.Errorf("the plan's node names %s, want main&%s", got, made)
	}
	issue := c.read(`select issue_key from events where seq = $1`, privateSeq)
	plans, err := workflowstore.IssuesPlans(ctx, c.database.Pool, []string{issue})
	if err != nil {
		t.Fatal(err)
	}
	if held := plans[issue].Versions; len(held) != 1 || len(held[0].Plan.Tasks) != 1 || held[0].Plan.Tasks[0].Agent != "main&"+made {
		t.Errorf("the server reads the plan as %+v, want one version of one task for main&%s", held, made)
	}
}

// reads seeds a public document's read by each person: a row that proves no login public.
func (c loginCaseCopy) reads(names ...string) {
	c.t.Helper()
	for _, name := range names {
		c.exec(`insert into user_document_reads (login, artifact_id, version) select $1, id, 1 from artifacts where issue_key = 'OPEN-1' and is_primary`, name+"@example.com")
	}
}

func (c loginCaseCopy) readers() string {
	c.t.Helper()
	return c.read(`select coalesce(string_agg(distinct login, ' ' order by login), '') from user_document_reads where login <> 'alice'`)
}

// run writes a person's request to the assistant and the text frames of its answer, with the graph facts that
// the server writes of them.
func (c loginCaseCopy) run(author, words string, answers ...string) string {
	c.t.Helper()
	ctx := c.t.Context()
	run := c.read(`insert into going_requests (author, project, words, ends_at)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), '', $2, now() + interval '1 hour') returning id::text`, author, words)
	for i, answer := range answers {
		c.exec(`insert into going_events (request_id, sequence, name, data) values ($1::uuid, $2, 'text', jsonb_build_object('text', $3::text))`, run, i+1, answer)
	}
	tx, err := c.database.Pool.Begin(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || written.Nodes == 0 {
		c.t.Fatalf("WriteRun = %+v, %v", written, err)
	}
	if err := tx.Commit(ctx); err != nil {
		c.t.Fatal(err)
	}
	return run
}

// TestAPersonAPublicEventNamesKeepsTheirLogin names people in public events alone, in the fields that the
// server shows to everybody who reads the event: three by hand, and through the server Fawcettby, whom a
// comment mentions, and Gunnerside, on whom a project's unowned work lands, in an event of the form without
// thread_logins, which older events have. Two more mentions have one proof each: an older one, of Lunedale,
// has no row, and Hawesgate does not see the project, so her comment's event lists her nowhere. Ingramdale
// and Keldthwaite are named in the first two ways in the private project alone, and no event names Eppleworth.
func TestAPersonAPublicEventNamesKeepsTheirLogin(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	public := map[string][]string{
		"brackenby": {"user_document_reads.login"}, "cotherstone": {"user_document_reads.login"}, "dalesworth": {"user_document_reads.login"},
		"fawcettby":  {"item_person_mentions.login", "user_threads.login"},
		"gunnerside": {"projects.default_assignee", "user_document_reads.login"},
		"hawesgate":  {"item_person_mentions.login"},
		"lunedale":   {"user_threads.login"},
	}
	private := []string{"eppleworth", "ingramdale", "keldthwaite"}
	for i, named := range [][3]string{
		{"issue.updated", "assignee", "brackenby"}, {"ask.created", "asked_of", "cotherstone"}, {"ask.updated", "asked_of_by", "dalesworth"},
	} {
		c.exec(`insert into events (issue_key, seq, type, actor, payload, notify)
			values ('OPEN-1', $1, $2, '{"kind":"user","id":"alice"}', jsonb_build_object($3::text, $4::text), false)`, loginCaseFirstSeq+i, named[0], named[1], named[2]+"@example.com")
	}
	c.exec(`insert into people (email, member_kind) select name || '@example.com', case name when 'hawesgate' then 'restricted' else 'full' end
		from unnest(array['fawcettby', 'gunnerside', 'hawesgate', 'ingramdale', 'keldthwaite', 'lunedale']) name`)
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, c.database)
		for _, mention := range [][2]string{{"OPEN", "fawcettby"}, {"OPEN", "lunedale"}, {"OPEN", "hawesgate"}, {"SHUT", "hawesgate"}, {"SHUT", "ingramdale"}} {
			copyTestPost(t, handler, "/api/v1/issues/"+mention[0]+"-1/comments", `{"body":"[@Keeper](dispatch://person/`+mention[1]+`@example.com) has the lane."}`)
		}
		for project, name := range map[string]string{"OPEN": "gunnerside", "SHUT": "keldthwaite"} {
			copyTestSend(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", `{"assignee":"`+name+`@example.com"}`)
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	c.exec(`update events set payload = payload - 'thread_logins' where type = 'settings.project_default_assignee.updated'`)
	c.exec(`delete from item_person_mentions where login = 'lunedale@example.com'`)
	if got := c.read(`select coalesce(string_agg(concat_ws(' ', e.issue_key, l.login), ', ' order by e.id), '') from events e
		cross join lateral jsonb_array_elements_text(e.payload->'thread_logins') l (login) where l.login <> 'alice'`); got != "OPEN-1 fawcettby@example.com, OPEN-1 lunedale@example.com, SHUT-1 ingramdale@example.com" {
		t.Fatalf("the source's events list %q beside Alice, want the three people who see what mentions them", got)
	}
	c.reads("brackenby", "cotherstone", "dalesworth", "eppleworth", "gunnerside")
	c.copy(1, "SHUT")

	holders := c.holders(slices.Concat(slices.Collect(maps.Keys(public)), private))
	for name, columns := range public {
		for _, column := range columns {
			if !slices.Contains(holders[name], column) {
				t.Errorf("the copy holds %s, whom public content names, in %v, not in %s", name, holders[name], column)
			}
		}
	}
	for _, name := range private {
		if len(holders[name]) > 0 {
			t.Errorf("the copy holds %s, whom no public content names, in %v", name, holders[name])
		}
	}
	if got := c.read(`select string_agg(concat_ws(' ', u.login = m.login, m.login like '%@example.com'), ', ') from item_person_mentions m
		join user_threads u on u.thread_id = m.comment_id and u.login <> 'alice' where m.login <> 'fawcettby@example.com'`); got != "t t" {
		t.Errorf("the thread and the mention of the private comment name one made-up login: %q, want once", got)
	}
}

// TestAPrivateRowThatProvesNothingHidesNoProof gives one person a tuple of a public issue, which proves
// the login public, and the same tuple of a page of a private project, which proves nothing.
func TestAPrivateRowThatProvesNothingHidesNoProof(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	c.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, project_key, made_at, made_by, source_event)
		values ('page', 'page-of-shut', 'page', 'project', 'live', 'SHUT', now(), '{"kind":"user","id":"alice"}', 0)`)
	c.exec(`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select kind, id, 'mentions', 'person', 'fernhollow@example.com', now(), '{"kind":"user","id":"alice"}', 0, true
		from (values ('issue', 'OPEN-1'), ('page', 'page-of-shut')) n (kind, id)`)
	c.reads("fernhollow")
	c.copy(1, "SHUT")

	if got := c.readers(); got != "fernhollow@example.com" {
		t.Errorf("the reads name %q, want fernhollow@example.com, whom a tuple of a public issue names", got)
	}
}

// TestARenamedPersonsNameIsGoneAndAResumeKeepsTheMadeUpLogin stops the copy after the id rule's
// transaction, at the first write that follows it to people, and starts it again.
func TestARenamedPersonsNameIsGoneAndAResumeKeepsTheMadeUpLogin(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	c.reads("gilmonby")
	c.exec(`insert into events (issue_key, seq, type, actor, payload, notify) values ('OPEN-1', $1, 'comment.created', '{"kind":"user","id":"hunderthwaite@example.com"}', '{}', false)`, loginCaseFirstSeq)
	c.exec(`insert into people (email, name, refresh_token, confirmed_at) values ('gilmonby@example.com', 'Odalys Quarrington', 'made-up', now()), ('hunderthwaite@example.com', 'Perrin Ravensworth', 'made-up', now())`)
	c.define(`create function loadtest_stop_after_rename() returns trigger language plpgsql as $$ begin raise exception 'stop after the rename'; end $$`)
	c.define(`create trigger loadtest_stop_after_rename before update of confirmed_at on people for each row execute function loadtest_stop_after_rename()`)
	opts := copyOptions{CopyID: "login-rename-resume", Multiple: 1, PrivateProjects: []string{"SHUT"}, SkipMigrate: true, RecoveryPoint: time.Now().Add(-72 * time.Hour).UTC()}
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, c.database), opts); err == nil || !strings.Contains(err.Error(), "stop after the rename") {
		t.Fatalf("the copy stopped after the rename = %v", err)
	}
	made := c.readers()
	if made == "gilmonby@example.com" || !strings.HasSuffix(made, "@example.com") {
		t.Fatalf("the reads name %q where the copy stopped, want one made-up login", made)
	}
	c.define(`drop trigger loadtest_stop_after_rename on people`)
	if _, err := copyDatabase(t.Context(), newStoreTestCopyTarget(t, c.database), opts); err != nil {
		t.Fatalf("the resumed copy: %v", err)
	}

	if got := c.readers(); got != made {
		t.Errorf("the reads name %q after the resume, want %q as before it", got, made)
	}
	if got := c.read(`select coalesce(string_agg(concat_ws(' ', email, coalesce(name, 'nobody')), ', ' order by name nulls first), '') from people where email = any($1::text[])`,
		[]string{made, "hunderthwaite@example.com"}); got != made+" nobody, hunderthwaite@example.com Perrin Ravensworth" {
		t.Errorf("people holds %q, want no name beside the made-up login and the other name kept", got)
	}
	for word, held := range c.holders([]string{"gilmonby", "odalys", "quarrington"}) {
		t.Errorf("the copy holds %s of a renamed person in %v", word, held)
	}
}

// TestAShortPartOfALoginEndsWhereEveryShortWordIsHeld gives a table all 676 words of two letters, so no
// other word of two letters can stand for the first part of a private login.
func TestAShortPartOfALoginEndsWhereEveryShortWordIsHeld(t *testing.T) {
	t.Parallel()
	c := loginCaseCopy{t, storetest.Open(t)}
	for _, project := range []string{"OPEN", "SHUT"} {
		writeSmallCopySource(t, c.database, project, 1)
	}
	c.exec(`insert into dashboard_assets (path, content, size, sha256)
		select '/loadtest/short-words.txt', convert_to(held, 'UTF8'), octet_length(held), sha256(convert_to(held, 'UTF8'))
		from (select string_agg(chr(a) || chr(b), ' ') from generate_series(97, 122) a, generate_series(97, 122) b) w (held)`)
	c.reads("qz.thornwold")
	c.exec(`insert into people (email) values ('qz.thornwold@example.com')`)
	c.exec(`insert into session_owners (session_id, login) values ('ses-of-qz', 'qz.thornwold@example.com')`)
	c.copy(1, "SHUT")

	made := c.readers()
	first, rest, dotted := strings.Cut(made, ".")
	if !dotted || len(first) <= 2 || strings.HasPrefix(rest, "thornwold") || strings.Contains(made, " ") {
		t.Errorf("the reads name %q, want one made-up login whose first part is longer than two letters", made)
	}
	if got := c.read(`select concat_ws(' ', (select count(*) from people where email = $1), (select count(*) from session_owners where login = $1))`, made); got != "1 1" {
		t.Errorf("people and session_owners hold %s rows of %q, want one each", got, made)
	}
}
