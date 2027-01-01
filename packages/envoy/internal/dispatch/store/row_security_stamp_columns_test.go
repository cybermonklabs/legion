//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func stampedTables() []string {
	var names []string
	for name, table := range RowSecurityClasses {
		if table.installed() && len(table.CustomKeyColumns) == 0 &&
			(len(table.Parents) != 0 || table.Owner != "" || table.Writer || table.HasTargets()) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

const (
	movedArtifact   = "93000000-0000-4000-8000-000000000001"
	movedVersion    = "93000000-0000-4000-8000-000000000002"
	movedAsk        = "93000000-0000-4000-8000-000000000003"
	movedComment    = "93000000-0000-4000-8000-000000000004"
	movedMessage    = "93000000-0000-4000-8000-000000000005"
	movedDefinition = "93000000-0000-4000-8000-000000000006"
	movedBroadcast  = "93000000-0000-4000-8000-000000000007"
	movedRequest    = "93000000-0000-4000-8000-000000000008"
	movedRun        = "93000000-0000-4000-8000-000000000009"
	movedResult     = "93000000-0000-4000-8000-00000000000a"
	movedHandoff    = "93000000-0000-4000-8000-00000000000b"
	sessionFile     = "93000000-0000-4000-8000-00000000000c"
	unusedID        = "93000000-0000-4000-8000-00000000000d"
)

func seedStampSources(t *testing.T, database *Store) {
	t.Helper()
	seedContentProjects(t, database)
	seedContentCatalog(t, database, slices.DeleteFunc(stampedTables(), func(name string) bool { return RowSecurityClasses[name].TargetOnly }))
	dropRowConstraints(t, database)
	changeRow(t, database, `alter table comment_list_marks disable trigger comment_list_marks_guard;
		alter table comment_watermarks disable trigger comment_watermarks_guard;
		alter table graph_tuples alter column who drop not null`)
	for _, statement := range []string{
		`update agent_sessions set seen_before = false`,
		`update delivery_intents set post_kind = 'comment', post_id = (select id from comments order by ctid limit 1)`,
		`update request_key_steps set entry = '{"key":"KEYCASE-1"}'`,
		`update request_keys set recovery = jsonb_build_object('message_id', (select id from messages order by ctid limit 1))`,
	} {
		contentExec(t, database, statement)
	}
	const writer = `{"kind":"user","id":"dave"}`
	const other = `{"kind":"user","id":"dave","project":"SEEDB"}`
	for _, row := range []struct {
		table string
		patch map[string]any
	}{
		{"agent_sessions", map[string]any{"id": "moved-session", "project_key": "SEEDB", "placed_by_broker": true, "person": "dave"}},
		{"agent_sessions", map[string]any{"id": "unplaced-session", "project_key": nil, "placed_by_broker": nil, "person": "dave"}},
		{"artifacts", map[string]any{"id": movedArtifact, "project_key": "SEEDB", "issue_key": nil, "session_id": nil, "slug": "moved", "name": "moved.md", "is_primary": false}},
		{"artifacts", map[string]any{"id": sessionFile, "project_key": nil, "issue_key": nil, "session_id": "unplaced-session", "slug": "session", "name": "session.md", "is_primary": false, "created_by": json.RawMessage(other)}},
		{"artifact_versions", map[string]any{"id": movedVersion, "artifact_id": movedArtifact, "authors": json.RawMessage("[" + writer + "]")}},
		{"asks", map[string]any{"id": movedAsk, "issue_key": "KEYCASE-2", "artifact_id": nil}},
		{"comments", map[string]any{"id": movedComment, "issue_key": "KEYCASE-2", "artifact_id": nil}},
		{"messages", map[string]any{"id": movedMessage, "issue_key": "KEYCASE-2", "broadcast_id": unusedID}},
		{"definitions", map[string]any{"id": movedDefinition, "artifact_id": movedArtifact, "person": "dave"}},
		{"broadcasts", map[string]any{"id": movedBroadcast, "author": json.RawMessage(other)}},
		{"going_requests", map[string]any{"id": movedRequest, "project": "SEEDB"}},
		{"going_requests", map[string]any{"id": unusedID, "project": "SEEDB"}},
		{"going_request_posts", map[string]any{"request_id": unusedID, "comment_id": nil, "message_id": movedMessage}},
		{"going_runs", map[string]any{"id": movedRun, "context": json.RawMessage(`{"project":"SEEDB"}`)}},
		{"going_plans", map[string]any{"run_id": movedRun}},
		{"going_plans", map[string]any{"plan": 2, "step": 2, "copied_project_keys": []string{"SEEDB"}}},
		{"going_plan_rows", map[string]any{"run_id": movedRun}},
		{"going_plan_rows", map[string]any{"plan": 2, "copied_project_keys": []string{"SEEDB"}}},
		{"going_plan_rows", map[string]any{"row": 2, "copied_project_keys": []string{"SEEDB"}}},
		{"check_results", map[string]any{"id": movedResult, "issue_key": "KEYCASE-2"}},
		{"handoffs", map[string]any{"id": movedHandoff, "issue_key": "KEYCASE-2"}},
		{"search_text_versions", map[string]any{"id": "KEYCASE-2", "project_key": "SEEDB"}},
		{"search_text_versions", map[string]any{"event_seq": 2, "project_key": "SEEDB"}},
		{"events", map[string]any{"id": 900000001, "seq": 900000001, "issue_key": "KEYCASE-2", "project_key": nil, "artifact_id": nil}},
		{"events", map[string]any{"id": 900000002, "seq": 900000002, "issue_key": "KEYCASE-2", "project_key": nil, "artifact_id": nil}},
		{"events", map[string]any{"id": 900000003, "seq": 900000003, "actor": json.RawMessage(`{"kind":"session","id":"unplaced-session","project":"SEEDB"}`)}},
		{"graph_nodes", map[string]any{"kind": "handoff", "id": movedHandoff}},
		{"graph_nodes", map[string]any{"kind": "person", "id": "stamp-person"}},
		{"workflow_nodes", map[string]any{"kind": "step", "id": "stamp-node", "made_by": json.RawMessage(writer)}},
		{"workflow_tuples", map[string]any{"seq": 900000001, "from_kind": "step", "from_id": "stamp-step", "kind": "part_of", "to_kind": "issue", "to_id": "KEYCASE-2"}},
		{"request_key_steps", map[string]any{"id": 900000002, "login": "dave", "entry": json.RawMessage(`{"key":"KEYCASE-2"}`)}},
		{"request_key_steps", map[string]any{"id": 900000003, "idempotency_key": "moved-key", "entry": json.RawMessage(`{"key":"KEYCASE-2"}`)}},
	} {
		if err := cloneStoredRow(t, database, row.table, row.patch); err != nil {
			t.Errorf("copy a row of %s into SEEDB: %v", row.table, err)
		}
	}
	contentExec(t, database, `delete from going_requests where id = $1`, unusedID)
	contentExec(t, database, `delete from graph_nodes where kind = 'interaction' and id = $1`, unusedID)
	contentExec(t, database, `delete from search_coverage_issues where key = 'KEYCASE-2'`)
	changeRow(t, database, `update graph_nodes set kind = kind where subject_project is null and owner is null;
		update graph_tuples set kind = kind where project_key is null and owner is null`)
	seedTargetSources(t, database)
}

func dropRowConstraints(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `do $$
declare held record;
begin
  for held in select conrelid::regclass as relation, conname from pg_constraint
    where connamespace = 'public'::regnamespace and conrelid <> 0 and contype in ('c', 'f') and conparentid = 0 loop
    execute format('alter table %s drop constraint if exists %I cascade', held.relation, held.conname);
  end loop;
end $$`)
}

func seedTargetSources(t *testing.T, database *Store) {
	t.Helper()
	const repo, other = "acme/widgets", "SEEDB"
	commit := map[string]any{"repo": repo, "head_sha": "shared"}
	pullRequest := map[string]any{"repo": repo, "number": 1}
	run := map[string]any{"repo": repo, "run_id": 1}
	listed := []map[string]any{{"number": 1}}
	listedOther := []map[string]any{{"number": 2}}
	for _, row := range []struct {
		table  string
		values map[string]any
	}{
		{"pull_request_heads", map[string]any{"repo": repo, "number": 1, "head_sha": "shared", "state": "open", "issue_key": "KEYCASE-1"}},
		{"pull_request_heads", map[string]any{"repo": repo, "number": 2, "head_sha": "moved-key", "state": "open", "issue_key": "KEYCASE-2"}},
		{"pull_request_heads", map[string]any{"repo": repo, "number": 900000001, "head_sha": "far", "state": "open", "issue_key": "KEYCASE-2"}},
		{"pull_request_heads", map[string]any{"repo": other, "number": 1, "head_sha": "shared", "state": "open", "issue_key": "KEYCASE-2"}},
		{"delivery_pull_requests", map[string]any{"repo": repo, "number": 1, "issue_key": "KEYCASE-1"}},
		{"delivery_pull_requests", map[string]any{"repo": other, "number": 1, "issue_key": "KEYCASE-2"}},
		{"delivery_runs", map[string]any{"repo": repo, "run_id": 1, "pr_number": 1}},
		{"delivery_runs", map[string]any{"repo": repo, "run_id": 900000001, "pr_number": 2}},
		{"delivery_runs", map[string]any{"repo": other, "run_id": 1, "pr_number": 1}},
		{"delivery_run_jobs", run},
		{"delivery_run_warnings", run},
		{"deploys", map[string]any{"repo": repo, "source": "delivery_run", "run_id": 1, "commit_sha": "shared"}},
		{"delivery_changes", map[string]any{"repo": repo, "kind": "pull_request", "ref": "1"}},
		{"ci_check_runs", commit},
		{"ci_check_suites", commit},
		{"ci_commit_statuses", commit},
		{"ci_workflow_jobs", commit},
		{"ci_workflow_runs", commit},
		{"ci_workflow_runs", map[string]any{"repo": repo, "head_sha": "landed", "run_id": 900000001, "check_suite_id": 900000001, "on_default_branch": true, "event": "push"}},
		{"ci_merged_head_runs", map[string]any{"repo": repo, "pull_request": 1}},
		{"merge_bot_outcomes", pullRequest},
		{"merge_bot_pull_request_claims", map[string]any{"repo": repo, "number": 1, "body_issue_key": "KEYCASE-2"}},
		{"merge_bot_staging_left", map[string]any{"repo": repo, "number": 1, "issue_key": "KEYCASE-2"}},
		{"merge_bot_tells", pullRequest},
		{"merge_bot_tree_checks", map[string]any{"repo": repo, "head_sha": "shared", "members": listedOther}},
		{"merge_window_events", pullRequest},
		{"merge_window_label_writes", pullRequest},
		{"merge_window_stack_lending", map[string]any{"repo": repo, "lower_pr": 1, "lower_issue": "KEYCASE-1", "lender_issue": "KEYCASE-2"}},
		{"pull_request_event_window_checks", pullRequest},
		{"pull_request_former_heads", pullRequest},
		{"pull_request_reviews", pullRequest},
		{"pull_request_window_check_first_reads", pullRequest},
		{"pull_request_window_checks", pullRequest},
		{"pull_request_window_facts", pullRequest},
		{"pull_request_window_files", pullRequest},
		{"branch_commits", map[string]any{"repo": repo, "sha": "shared"}},
		{"merge_window_repositories", map[string]any{"repo": "acme/gadgets", "default_branch": "dave", "base_sha": "tip"}},
		{"ci_check_map_heads", map[string]any{"repo": repo, "commit_sha": "shared"}},
		{"ci_check_maps", map[string]any{"repo": repo, "commit_sha": "shared"}},
		{"commit_holds", map[string]any{"repo": repo, "commit_sha": "shared", "merge_sha": "none"}},
		{"commit_pull_reads", map[string]any{"repo": repo, "sha": "shared"}},
		{"merge_window_code_owners", map[string]any{"repo": repo}},
		{"merge_window_repositories", map[string]any{"repo": repo, "default_branch": "main", "base_sha": "tip"}},
		{"merge_window_merge_groups", map[string]any{"repo": repo, "head_ref": "refs/heads/gh-readonly-queue/main/pr-1-base", "head_sha": "none", "base_sha": "tip"}},
		{"merge_window_merge_groups", map[string]any{"repo": repo, "head_ref": "refs/heads/gh-readonly-queue/main/pr-2-base", "head_sha": "dave", "base_sha": "tip"}},
		{"merge_window_merge_groups", map[string]any{"repo": "acme/gadgets", "head_ref": "refs/heads/gh-readonly-queue/dave/pr-1-base", "head_sha": "none", "base_sha": "tip"}},
		{"merge_bot_stagings", map[string]any{"repo": repo, "members": listed, "commits": []any{}, "sha": "none"}},
		{"merge_bot_stagings", map[string]any{"repo": repo, "id": movedVersion, "members": listedOther, "commits": []any{}, "ended_at": "2026-01-01T00:00:00Z"}},
		{"merge_bot_merges", map[string]any{"repo": repo, "layers": listed}},
		{"merge_bot_run_causes", map[string]any{"repo": repo, "named": []int{1}, "group_sha": "missing"}},
		{"merge_bot_staging_cancels", map[string]any{"repo": repo, "run": 1}},
		{"merge_bot_staging_pushes", map[string]any{"repo": repo, "run": 1}},
	} {
		plant(t, database, row.table, row.values)
		// plant runs no trigger, and an update stamps a row without keys only as the fill of its table.
		contentExec(t, database, keyFillTableSetting(row.table)+"; update public."+row.table+" set repo = repo")
	}
	changeRow(t, database, `select public.fill_pull_request_item_claims(stored.repo, stored.number) from (
		select repo, number from public.pull_request_heads union select repo, number from public.delivery_pull_requests) stored`)
}

func cloneStoredRow(t *testing.T, database *Store, table string, patch map[string]any) error {
	t.Helper()
	_, protection := rowSecurityStoredProtection(t, database, table)
	row := map[string]any{}
	for _, column := range protection {
		row[column] = nil
	}
	maps.Copy(row, patch)
	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}
	var columns string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, table).Scan(&columns); err != nil {
		return err
	}
	return pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(t.Context(), `insert into public.`+table+` (`+columns+`) overriding system value select `+columns+
			` from jsonb_populate_record(null::public.`+table+`, (select to_jsonb(held) from public.`+table+` held order by held.ctid limit 1) || $1::jsonb) patched`, encoded)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("copied %d rows", tag.RowsAffected())
		}
		return facts.Follow(t.Context(), tx)
	})
}

const directComment = `issue_key = null, artifact_id = null, direct_session_id = 'catalog-session', author = '{"kind":"user","id":"carol"}'`

const fileOfASession = `project_key = null, issue_key = null, session_id = 'catalog-session'`

const namesOtherIssue = `to_kind = 'issue', to_id = 'KEYCASE-2'`

const namesAuthor = `kind = 'authored_by', to_kind = 'person', to_id = 'stamp-person'`

const (
	copiesPullRequest   = `type = 'issue.deployed', payload = '{"repo":"acme/widgets","number":1}'`
	copiesLending       = `type = 'merge_window.stack_lending_changed', payload = '{"repo":"acme/widgets","lending":[{"lower":1,"lender":2}]}'`
	copiesMissingDeploy = `type = 'deploy.recorded', payload = '{"repo":"acme/widgets","program":"gone","commit":"gone"}'`
)

const ofGroupCommit = `head_sha = 'none'`

var stampStates = map[string][]string{
	"agent_sessions": {`project_key = null`},
	"messages": {
		`issue_key = null, author = '{"kind":"user","id":"carol"}'`,
		`in_reply_to = '` + movedMessage + `', replies_to_quote = null, replies_to_block = null`,
		`issue_key = 'KEYCASE-2' then copied_project_keys = '{ALPHA}'`,
		`author = '{"kind":"system","id":"dispatch-reviewer"}', body = (select id || ' again, so that' from asks where id <> '` + movedAsk + `' limit 1)`,
	},
	"comments": {
		`issue_key = null`,
		directComment,
		directComment + `, answers = '` + movedComment + `', replies_to_quote = null, replies_to_block = null`,
		directComment + `, answers = null, reply_to = null, replies_to_quote = 'quoted'`,
		directComment + `, copied_owner_required = true`,
		directComment + ` then author = '{"kind":"system","id":"dispatch-reviewer"}', body = (select id || ' again, so that' from asks where id <> '` + movedAsk + `' limit 1)`,
	},
	"comment_list_marks":      {`issue_key = null`},
	"comment_watermarks":      {`issue_key = null`},
	"asks":                    {`issue_key = null`},
	"artifacts":               {fileOfASession + `, created_by = '{"kind":"user","id":"dave","project":"SEEDB"}'`, fileOfASession + ` then id = '` + movedHandoff + `'`},
	"artifact_reviews":        {`artifact_id = '` + sessionFile + `'`},
	"artifact_versions":       {`artifact_id = '` + sessionFile + `'`},
	"decision_keeps":          {`artifact_id = '` + sessionFile + `'`},
	"definitions":             {`artifact_id = null, ask_id = null`},
	"user_document_reads":     {`artifact_id = '` + sessionFile + `'`},
	"going_requests":          {`project = ''`},
	"going_runs":              {`context = '{}'`},
	"events":                  {`type = 'comment.created', issue_key = null, payload = '{}'`, `issue_key = null, payload = '{"id":"` + movedComment + `"}'`, `issue_key = null, actor = '{"kind":"user","id":"carol"}'`, copiesPullRequest, copiesLending, copiesMissingDeploy},
	"going_events":            {`data = '{"kind":"issue","id":"KEYCASE-2"}'`, `name = 'item', data = '{"kind":"issue","id":"KEYCASE-1"}'`},
	"going_plan_rows":         {`row = 3`},
	"going_request_sources":   {`item_id = '` + movedComment + `'`},
	"going_request_posts":     {`message_id = null`},
	"kept_delivery_expiries":  {`post_id = '` + movedComment + `'`},
	"deploys":                 {`commit_sha = 'gone'`},
	"delivery_intents":        {`post_id = '` + movedComment + `'`},
	"embedding_window_states": {`owner_key = 'comment/` + movedComment + `#b1'`},
	"embeddings":              {`id = 'comment/` + movedComment + `#b1'`},
	"search_items":            {`id = '` + movedComment + `'`},
	"search_text_versions":    {`kind = 'comment', id = '` + movedComment + `', project_key = ''`},
	"word_questions": {
		`event_id = 900000001`,
		`source = 'event', project = null`,
		`source = 'none', event_id = null, project = null, person = 'carol'`,
	},
	"write_suggestions": {
		`source_issue_key = null`,
		`source_issue_key = null, source_artifact_id = null`,
		`suggested_id = 'moved-session', suggested_project_key = null, suggested_issue_key = null`,
	},
	"question_owner_revisions": {`issue_key = null`},
	"item_person_mentions":     {`comment_id = null`, `comment_id = null, ask_id = null`},
	"post_body_history":        {`comment_id = null`},
	"user_threads": {
		`login = 'stamp-thread-reader', kind = 'comment', thread_id = '` + movedComment + `'`,
		`login = 'stamp-thread-reader', kind = 'message', thread_id = '` + movedMessage + `'`,
		`login = 'stamp-thread-reader', thread_id = '` + movedHandoff + `', project_key = 'NONE'`,
	},
	"session_titles": {`writer_actor = '{"kind":"user","id":"carol"}'`},
	"request_keys":   {`recovery = '{}', source_relation = 'messages'`, `recovery = '{}', source_id = '` + movedMessage + `'`},

	"ask_block_refs":     {namesOtherIssue},
	"block_refs":         {namesOtherIssue, namesAuthor},
	"comment_block_refs": {namesOtherIssue},
	"message_block_refs": {namesOtherIssue},
	"refs":               {`from_kind = 'issue', from_id = 'KEYCASE-1', ` + namesOtherIssue},
	"priority_tuples":    {`from_kind = 'issue', from_id = 'KEYCASE-1', ` + namesOtherIssue},
	"graph_nodes":        {`kind = 'interaction', id = '` + unusedID + `'`, `kind = 'message', id = '` + movedMessage + `'`, `kind = 'note', id = 'unplaced-note', project_key = null, made_by = '{"kind":"user","id":"carol"}'`},
	"graph_tuples": {
		`from_kind = 'handoff', from_id = '` + movedHandoff + `', ` + namesOtherIssue,
		`from_kind = 'note', from_id = 'missing-node', to_kind = 'note', to_id = 'missing-target', who = '{"kind":"user","id":"carol"}'`,
		`to_kind = 'issue', to_id = 'KEYCASE-1', copied_owner_required = true, copied_parties = '{person:carol}'`,
		namesAuthor,
		`kind = 'authored_by', asserted = true, to_kind = 'session', to_id = 'unplaced-session', who = '{"kind":"session","id":"unplaced-session","project":"SEEDB"}'`,
		`kind = 'authored_by', asserted = true, to_kind = 'session', to_id = 'unplaced-session', who = null, source_event = 900000003`,
	},
	"workflow_nodes": {`kind = 'step', id = 'stamp-step'`},
	"workflow_tuples": {
		`from_kind = 'step', from_id = 'stamp-node', ` + namesOtherIssue,
		`from_kind = 'step', from_id = 'missing-node', to_kind = 'step', to_id = 'missing-target', who = '{"kind":"user","id":"carol"}'`,
	},
	"ci_check_runs":         {ofGroupCommit},
	"ci_check_suites":       {ofGroupCommit},
	"ci_workflow_jobs":      {ofGroupCommit},
	"ci_workflow_runs":      {ofGroupCommit + `, event = 'push', on_default_branch = false`, ofGroupCommit + `, event = 'pull_request', on_default_branch = true`},
	"merge_bot_tree_checks": {`members = '[]'`},
	"delivery_changes": {
		`kind = 'pull_request', repo = 'acme/widgets', ref = '1', copied_owner_required = true`,
		`kind = 'run', repo = 'acme/widgets', ref = '900000001'`,
		`kind = 'issue_facts', repo = 'SEEDB', ref = 'KEYCASE-1'`,
	},
	"delivery_pull_requests":     {`item_words_unread = false`},
	"delivery_runs":              {`pr_number = null`, `pr_number = null, head_sha = 'none', head_branch = 'main', event = 'push'`},
	"branch_commits":             {`sha = 'none', branch = 'main', on_branch = false`, `sha = 'none', repo = 'acme/gadgets', branch = 'work', on_branch = true`},
	"merge_window_stack_lending": {`lower_pr = 0, lender_pr = 0`, `lender_pr = 1, lower_issue = '', lender_issue = ''`},
	"pull_request_heads":         {`item_words_unread = false`},
	"pull_request_items":         {`item_words_unread = false`},
}

var stampValues = map[string][]string{
	"uuid": {movedArtifact, movedVersion, movedAsk, movedComment, movedMessage, movedDefinition, movedBroadcast, movedRequest, movedRun, movedResult, movedHandoff, sessionFile, unusedID},
	"text": {
		"SEEDB", "KEYCASE-2", "moved-session", "dave", "moved-key", "session", "issue", "comment", "comment_block", "message", "project", "event", "item",
		"comments", "messages", "comment.created", "person:dave", "session:moved-session", "quoted", "credential",
		movedArtifact, movedComment, movedMessage, "define:" + movedDefinition, "comment/" + movedComment + "#b1",
		movedAsk + " again, so that",
	},
	"jsonb": {
		`{"kind":"user","id":"dave","project":"SEEDB"}`, `[{"kind":"user","id":"dave","project":"SEEDB"}]`, `{"kind":"user","id":"dave"}`,
		`{"project":"SEEDB"}`, `{"kind":"issue","id":"KEYCASE-2"}`, `{"id":"` + movedMessage + `"}`, `{"id":"` + movedComment + `"}`,
		`{"message_id":"` + movedMessage + `"}`, `{"key":"KEYCASE-2"}`, `{"plan":"1"}`, `{"source":"going_requests"}`, `{}`, `[{"number":2}]`,
	},
	"boolean": {"true", "false"},
	"text[]":  {`{SEEDB}`, `{KEYCASE-2}`, `{person:dave}`, `{dave}`, `{}`},
	"integer": {"2", "1"}, "bigint": {"900000001", "1"}, "smallint": {"2", "1"},
	"double precision": {"2"}, "real": {"2"}, "numeric": {"2"}, "bytea": {`\x02`}, "tsvector": {"moved"}, "date": {"2026-03-04"},
	"timestamp with time zone": {"2026-03-04T05:06:07Z", "2025-12-31T00:00:00Z"}, "interval": {"2 minutes"}, "xid8": {"900000001"}, "json": {`{"moved":true}`},
	"integer[]": {"{2}"}, "bigint[]": {"{2}", "{900000001}"}, "uuid[]": {"{" + movedArtifact + "}"},
}

const copiedOnce = "the row keeps the protection that it copied when it was written, and no later write of this column copies again"

var stampUnmoved = map[string]string{
	"agent_sessions.first_at":               "the stamp passes it to dispatch_session_reader_person, which no longer reads it",
	"check_results.carried_from":            copiedOnce,
	"check_results.check_block_id":          copiedOnce,
	"check_results.created_at":              copiedOnce,
	"check_results.event_seq":               copiedOnce,
	"check_results.id":                      copiedOnce,
	"doc_checkpoints.artifact_id":           copiedOnce,
	"doc_snapshots.artifact_id":             copiedOnce,
	"doc_updates.artifact_id":               copiedOnce,
	"document_block_texts.artifact_id":      copiedOnce,
	"document_block_texts.version":          copiedOnce,
	"document_indexed_versions.artifact_id": copiedOnce,
	"document_indexed_versions.version":     copiedOnce,
	"going_run_events.data":                 copiedOnce,
	"going_run_events.name":                 copiedOnce,
	"going_runs.continues":                  copiedOnce,
	"going_runs.issues":                     copiedOnce,
	"comments.body":                         copiedOnce,
	"messages.body":                         copiedOnce,
	"request_key_steps.entry":               copiedOnce,
}

type stampColumn struct {
	name, kind string
	required   bool
}

func stampReads(ctx context.Context, tx pgx.Tx, table, expected string, columns []stampColumn) (map[string]bool, error) {
	if _, err := tx.Exec(ctx, `create temporary view stamp_expected as select k.* from public.`+table+` t cross join lateral (`+expected+`) k`); err != nil {
		return nil, err
	}
	var printed string
	if err := tx.QueryRow(ctx, `select pg_get_viewdef('pg_temp.stamp_expected'::regclass)`).Scan(&printed); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `drop view stamp_expected`); err != nil {
		return nil, err
	}
	reads := map[string]bool{}
	for _, found := range printedRowColumn.FindAllStringSubmatch(printed, -1) {
		if found[1] == "*" {
			for _, column := range columns {
				reads[column.name] = true
			}
		}
		reads[strings.Trim(found[1], `"`)] = true
	}
	delete(reads, "*")
	return reads, nil
}

var printedRowColumn = regexp.MustCompile(`\bt\.(\*|"[^"]+"|\w+)`)

var errStampTried = errors.New("the write was tried")

type stampedRow struct{ keys, want, value, written string }

func stampMetadata(t *testing.T, database *Store, table string) (metadata RowSecurityMetadata, protection []string) {
	t.Helper()
	if !RowSecurityClasses[table].TargetOnly {
		protection, _ = rowSecurityStoredProtection(t, database, table)
		return rowSecurityMetadataOf(t, table), protection
	}
	expected, err := RowSecurityExpectedKeys(RowSecurityClasses, table)
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, table) {
		protection = append(protection, column.Name)
	}
	return RowSecurityMetadata{Columns: RowSecurityColumns(RowSecurityClasses, table), ExpectedKeys: expected}, protection
}

func everyPlace(int) bool { return true }

// stampProblems writes the columns of table whose place writes picks, and names the others in left.
func stampProblems(t *testing.T, database *Store, table string, everyColumn bool, writes func(place int) bool) (wrong, unmoved, putBack, left []string) {
	t.Helper()
	ctx := t.Context()
	metadata, protection := stampMetadata(t, database, table)
	stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
	for i, column := range metadata.Columns {
		stored[i] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[i] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select attname::text, format_type(atttypid, null), attnotnull from pg_attribute
			where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attidentity <> 'a' order by attnum`, table)
		if err != nil {
			return err
		}
		columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (column stampColumn, err error) {
			err = row.Scan(&column.name, &column.kind, &column.required)
			return column, err
		})
		if err != nil {
			return err
		}
		reads, err := stampReads(ctx, tx, table, metadata.ExpectedKeys, columns)
		if err != nil {
			return fmt.Errorf("read which columns the keys of %s use: %w", table, err)
		}
		var written []stampColumn
		for place, column := range columns {
			if writes(place) {
				written = append(written, column)
			} else {
				left = append(left, column.name)
			}
		}
		columns = written
		seeded := "t." + pgx.Identifier{RowSecurityClasses[table].KeyColumn()}.Sanitize() + " is not distinct from 'SEEDA'"
		if RowSecurityClasses[table].TargetOnly {
			seeded = "coalesce('SEEDA' = any(t." + pgx.Identifier{RowSecurityClasses[table].TargetColumn()}.Sanitize() + "), false)"
		}
		var others []string
		if err := tx.QueryRow(ctx, `select coalesce((array_agg(t.ctid::text order by (`+seeded+`) desc, t.ctid))[2:], '{}') from public.`+table+` t`).Scan(&others); err != nil {
			return err
		}
		held := " t.ctid <> all('{}'::tid[])"
		if len(others) != 0 {
			held = " t.ctid <> all(array['" + strings.Join(others, "', '") + "']::tid[])"
		}
		read := func(q pgx.Tx, column, kind string, value *string) (row stampedRow, err error) {
			err = q.QueryRow(ctx, "select jsonb_build_array("+strings.Join(stored, ", ")+")::text, (select jsonb_build_array("+strings.Join(expected, ", ")+
				") from ("+metadata.ExpectedKeys+") k)::text, coalesce((to_jsonb(t) -> $1::text)::text, 'null'), coalesce(to_jsonb($2::text::"+kind+")::text, 'null') from public."+
				table+" t where"+held, column, value).Scan(&row.keys, &row.want, &row.value, &row.written)
			return row, err
		}

		states := append([]string{""}, stampStates[table]...)
		if RowSecurityClasses[table].HasTargets() {
			states = append(states, "copied_owner_required = true")
		}
		if reads["owner"] {
			states = append(states, pgx.Identifier{RowSecurityClasses[table].KeyColumn()}.Sanitize()+` = null, owner = 'session:catalog-session', parties = '{}'`)
		}
		moved, stood, replaced, failed, tried := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]int{}
		for _, state := range states {
			err := pgx.BeginFunc(ctx, tx, func(formed pgx.Tx) error {
				if state != "" {
					for step := range strings.SplitSeq(state, " then ") {
						if _, err := formed.Exec(ctx, "update public."+table+" t set "+step+" where"+held); err != nil {
							return err
						}
					}
				}
				before, err := read(formed, "", "text", nil)
				if err != nil {
					return err
				}
				if before.keys != before.want {
					wrong = append(wrong, fmt.Sprintf("%s after %q holds %s, want %s", table, state, before.keys, before.want))
					return errStampTried
				}
				for _, column := range columns {
					protects := slices.Contains(protection, column.name)
					if failed[column.name] || moved[column.name] && !everyColumn || !reads[column.name] && !protects && !everyColumn {
						continue
					}
					values, known := stampValues[column.kind]
					if !known {
						wrong = append(wrong, fmt.Sprintf("%s.%s has the type %s, for which stampValues holds no value", table, column.name, column.kind))
						failed[column.name] = true
						continue
					}
					if !reads[column.name] {
						values = values[:min(len(values), 2)]
					}
					written := make([]*string, 0, len(values)+1)
					for i := range values {
						written = append(written, &values[i])
					}
					if !column.required {
						written = append(written, nil)
					}
					assignment := pgx.Identifier{column.name}.Sanitize() + " = $1::text::" + column.kind
					if table == "ask_blocks" && column.name == "ask_id" {
						assignment += ", node_id = 'ask/' || $1::text || '#' || t.block_id"
					}
					now, err := read(formed, column.name, "text", nil)
					if err != nil {
						return err
					}
					for _, value := range written {
						err := pgx.BeginFunc(ctx, formed, func(try pgx.Tx) error {
							tag, err := try.Exec(ctx, "update public."+table+" t set "+assignment+" where"+held, value)
							if err != nil || tag.RowsAffected() != 1 {
								return errors.Join(err, errStampTried)
							}
							after, err := read(try, column.name, column.kind, value)
							if err != nil {
								return err
							}
							tried[column.name]++
							moved[column.name] = moved[column.name] || after.want != now.want
							stood[column.name] = stood[column.name] || after.value != now.value
							replaced[column.name] = replaced[column.name] || after.value == now.value && after.written != now.value
							if after.keys != after.want {
								wrong = append(wrong, fmt.Sprintf("%s.%s = %s after %q leaves %s, want %s", table, column.name, shownValue(value), state, after.keys, after.want))
								failed[column.name] = true
							}
							return errStampTried
						})
						if !errors.Is(err, errStampTried) && ReadSQLState(err).PgError() == nil {
							return fmt.Errorf("write %s.%s = %s after %q: %w", table, column.name, shownValue(value), state, err)
						}
						if failed[column.name] || moved[column.name] && !everyColumn {
							break
						}
					}
				}
				return errStampTried
			})
			if err != nil && !errors.Is(err, errStampTried) {
				if ReadSQLState(err).PgError() == nil {
					return err
				}
				wrong = append(wrong, fmt.Sprintf("%s refuses the form %q: %v", table, state, err))
			}
		}
		for _, column := range columns {
			if !reads[column.name] || moved[column.name] || failed[column.name] {
				continue
			}
			if replaced[column.name] && !stood[column.name] {
				putBack = append(putBack, column.name)
				continue
			}
			unmoved = append(unmoved, fmt.Sprintf("%s.%s (%s, %d writes)", table, column.name, column.kind, tried[column.name]))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return wrong, unmoved, putBack, left
}

func quoteLiteral(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func shownValue(value *string) string {
	if value == nil {
		return "null"
	}
	return quoteLiteral(*value)
}

const stampParts = 6

func stampPart(part int) []string {
	var tables []string
	shared := slices.DeleteFunc(stampedTables(), func(name string) bool { return stampAloneTests[name] != nil })
	for i, name := range shared {
		if i%stampParts == part {
			tables = append(tables, name)
		}
	}
	return tables
}

var stampPartTests = [stampParts]func(*testing.T){
	TestEveryWriteThatChangesARowsKeysStampsItInPartOne,
	TestEveryWriteThatChangesARowsKeysStampsItInPartTwo,
	TestEveryWriteThatChangesARowsKeysStampsItInPartThree,
	TestEveryWriteThatChangesARowsKeysStampsItInPartFour,
	TestEveryWriteThatChangesARowsKeysStampsItInPartFive,
	TestEveryWriteThatChangesARowsKeysStampsItInPartSix,
}

var stampAloneTests = map[string][]func(*testing.T){
	"comments":     {TestEveryWriteThatChangesARowsKeysStampsItInCommentsPartOne, TestEveryWriteThatChangesARowsKeysStampsItInCommentsPartTwo},
	"events":       {TestEveryWriteThatChangesARowsKeysStampsItInEvents},
	"messages":     {TestEveryWriteThatChangesARowsKeysStampsItInMessages},
	"request_keys": {TestEveryWriteThatChangesARowsKeysStampsItInRequestKeys},
}

// TestEveryWriteThatChangesARowsKeysStampsItInPartOne and the parts after it write one column at a time and compare the
// row's keys with the expected ones. The checks, the foreign keys and the guards of the comment lists are off, because
// they judge a whole row and would refuse most of these writes. An UPDATE OF trigger reads the statement and not what
// another trigger set, so a table with such a trigger has every column written.
func TestEveryWriteThatChangesARowsKeysStampsItInPartOne(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(0))
}

func TestEveryWriteThatChangesARowsKeysStampsItInPartTwo(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(1))
}

func TestEveryWriteThatChangesARowsKeysStampsItInPartThree(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(2))
}

func TestEveryWriteThatChangesARowsKeysStampsItInPartFour(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(3))
}

func TestEveryWriteThatChangesARowsKeysStampsItInPartFive(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(4))
}

func TestEveryWriteThatChangesARowsKeysStampsItInPartSix(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, stampPart(5))
}

// TestEveryWriteThatChangesARowsKeysStampsItInEvents is the parts' check of events alone, one of
// the tables whose writes take longest, so that no part holds two of them.
func TestEveryWriteThatChangesARowsKeysStampsItInEvents(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, []string{"events"})
}

// TestEveryWriteThatChangesARowsKeysStampsItInCommentsPartOne is the parts' check of every second column of comments, and
// PartTwo that of the columns between them: comments alone has too many writes for one test.
func TestEveryWriteThatChangesARowsKeysStampsItInCommentsPartOne(t *testing.T) {
	t.Parallel()
	requireWritesStamp(t, []string{"comments"}, func(place int) bool { return place%2 == 0 })
}

func TestEveryWriteThatChangesARowsKeysStampsItInCommentsPartTwo(t *testing.T) {
	t.Parallel()
	requireWritesStamp(t, []string{"comments"}, func(place int) bool { return place%2 == 1 })
}

// TestEveryWriteThatChangesARowsKeysStampsItInMessages is the parts' check of messages alone.
func TestEveryWriteThatChangesARowsKeysStampsItInMessages(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, []string{"messages"})
}

// TestEveryWriteThatChangesARowsKeysStampsItInRequestKeys is the parts' check of request_keys
// alone.
func TestEveryWriteThatChangesARowsKeysStampsItInRequestKeys(t *testing.T) {
	t.Parallel()
	requireEveryWriteStamps(t, []string{"request_keys"})
}

func TestTheStampPartsHoldEveryStampedTable(t *testing.T) {
	t.Parallel()
	var held []string
	for part, test := range stampPartTests {
		if test == nil {
			t.Errorf("no test writes part %d", part)
		}
		held = append(held, stampPart(part)...)
	}
	for table := range stampAloneTests {
		held = append(held, table)
	}
	slices.Sort(held)
	if tables := stampedTables(); !slices.Equal(held, tables) {
		t.Errorf("the parts and the tables written alone hold %v, want each of %v once", held, tables)
	}
	for name := range stampUnmoved {
		if table, _, _ := strings.Cut(name, "."); !slices.Contains(held, table) {
			t.Errorf("stampUnmoved explains %s, whose table has no generated stamp", name)
		}
	}
}

func requireEveryWriteStamps(t *testing.T, tables []string) {
	t.Helper()
	requireWritesStamp(t, tables, everyPlace)
}

func requireWritesStamp(t *testing.T, tables []string, writes func(place int) bool) {
	t.Helper()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	beginKeyFills(t, database)
	seedStampSources(t, database)

	rows, err := database.Pool.Query(t.Context(), `select distinct c.relname::text from pg_trigger g join pg_class c on c.oid = g.tgrelid
		where not g.tgisinternal and g.tgtype & 19 = 19 and g.tgname not like 'zz\_row\_security\_stamp%' and c.relname = any($1::text[])`, tables)
	if err != nil {
		t.Fatal(err)
	}
	triggered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"artifacts", "session_titles"} {
		if slices.Contains(tables, table) && !slices.Contains(triggered, table) {
			t.Errorf("the catalog names no other BEFORE UPDATE trigger on %s: %v", table, triggered)
		}
	}

	explained, elsewhere := map[string]bool{}, map[string]bool{}
	for _, table := range tables {
		wrong, unmoved, putBack, left := stampProblems(t, database, table, slices.Contains(triggered, table), writes)
		for _, column := range left {
			elsewhere[table+"."+column] = true
		}
		for _, problem := range wrong {
			t.Error(problem)
		}
		for _, column := range unmoved {
			name, _, _ := strings.Cut(column, " ")
			explained[name] = true
			if stampUnmoved[name] == "" || strings.HasSuffix(column, " 0 writes)") {
				t.Errorf("no write of %s changed the keys that read it", column)
			}
		}
		for _, column := range putBack {
			entry := RowSecurityClasses[table]
			retained := !entry.TargetOnly && (entry.Writer || slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Copy })) &&
				slices.Contains([]string{entry.KeyColumn(), "owner", entry.PartiesColumn(), "writer_decides", "writer_origin"}, column)
			writerRecord := entry.Writer && slices.Contains([]string{"writer_project", "writer_person", "writer_recorded"}, column)
			decided := recordsRecipientDecision(entry, column)
			kept := entry.SourceRuleFor != "" &&
				slices.Contains([]string{entry.TargetColumn(), "target_owner_required", "target_parties", "source_rule_required", "words_unread"}, column)
			copiesNothing := entry.KeysOfParent && strings.HasPrefix(column, "copied_")
			unnamedHolderMark := entry.NobodyWhen == unnamedHolder && column == entry.TargetColumn()
			if !retained && !writerRecord && !decided && !kept && !copiesNothing && !unnamedHolderMark {
				t.Errorf("the stamp of %s puts back every value written to %s, which is neither retained protection, nor its writing credential, nor what its recipient gave it, nor the copy that such a row never makes, nor the mark of an unnamed holder", table, column)
			}
		}
	}
	for name := range stampUnmoved {
		if table, _, _ := strings.Cut(name, "."); slices.Contains(tables, table) && !explained[name] && !elsewhere[name] {
			t.Errorf("stampUnmoved explains %s, whose writes do change its row's keys", name)
		}
	}
}

// TestAStampListWithoutOneColumnLeavesOtherKeys: the expected keys of a copied source read the stored copy, so a copy
// that the stamp missed shows as a column that moves nothing.
func TestAStampListWithoutOneColumnLeavesOtherKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	seedStampSources(t, database)
	for _, removed := range []struct{ holds, table, column string }{
		{"parent", "handoffs", "issue_key"},
		{"writer", "messages", "author"},
		{"copy", "delivery_intents", "post_id"},
		{"protection", "handoffs", "project_key"},
		{"target", "pull_request_reviews", "number"},
	} {
		t.Run(removed.holds, func(t *testing.T) {
			named := func(problem string) bool {
				return strings.HasPrefix(problem, removed.table+"."+removed.column+" ")
			}
			wrong, unmoved, _, _ := stampProblems(t, database, removed.table, false, everyPlace)
			if len(wrong) != 0 || slices.ContainsFunc(unmoved, named) {
				t.Fatalf("the whole list already leaves other keys, or keys that %s does not move: %v %v", removed.column, wrong, unmoved)
			}
			var listed []string
			if err := database.Pool.QueryRow(t.Context(), `select array_agg(quote_ident(a.attname) order by a.attname) from pg_trigger g
				join pg_attribute a on a.attrelid = g.tgrelid and a.attnum = any(g.tgattr)
				where g.tgrelid = ('public.' || $1)::regclass and g.tgname = 'zz_row_security_stamp' and a.attname <> $2`, removed.table, removed.column).Scan(&listed); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, "create or replace trigger zz_row_security_stamp before insert or update of "+strings.Join(listed, ", ")+
				" on public."+removed.table+" for each row execute function public."+removed.table+"_row_security_stamp()")
			wrong, unmoved, _, _ = stampProblems(t, database, removed.table, false, everyPlace)
			if !slices.ContainsFunc(slices.Concat(wrong, unmoved), named) {
				t.Errorf("without %s in its list, %s keeps the expected keys: %v %v", removed.column, removed.table, wrong, unmoved)
			}
			stamp, err := RowSecurityClasses.stampSQL(removed.table)
			if err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, stamp)
		})
	}
}

// The expected keys read the stored writer, so they cannot show that a write failed to record who made it.
func TestEveryReplacementOfContentRecordsItsCredential(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LetRowsDiffer(t, database.Pool)
	var tables []string
	for _, name := range stampedTables() {
		if RowSecurityClasses[name].Writer {
			tables = append(tables, name)
		}
	}
	seedStampSources(t, database)
	record := func(t *testing.T, table, column, kind string) (string, bool) {
		t.Helper()
		var writer string
		wrote := false
		err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_project', 'GAMMA', true),
				set_config('dispatch.viewer_person', 'erin', true), set_config('dispatch.viewer_sees', 'SEEDA,SEEDB,GAMMA', true)`); err != nil {
				return err
			}
			for _, value := range append(slices.Clone(stampValues[kind]), "content by another credential") {
				err := pgx.BeginFunc(t.Context(), tx, func(try pgx.Tx) error {
					return try.QueryRow(t.Context(), "update public."+table+" t set "+pgx.Identifier{column}.Sanitize()+" = ("+quoteLiteral(value)+")::"+kind+
						" where t.ctid = (select ctid from public."+table+" order by ctid limit 1) and t."+pgx.Identifier{column}.Sanitize()+" is distinct from ("+quoteLiteral(value)+")::"+kind+
						" returning concat_ws(' ', writer_project, writer_person, writer_recorded)").Scan(&writer)
				})
				if err == nil {
					wrote = true
					return errStampTried
				}
				if ReadSQLState(err).PgError() == nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			return errStampTried
		})
		if !errors.Is(err, errStampTried) {
			t.Fatal(err)
		}
		return writer, wrote
	}
	for _, table := range tables {
		columns := replacedContent[table]
		if RowSecurityClasses[table].WriterWhen != "" {
			columns = replacedContent[table+"_"+directStamp]
			changeRow(t, database, "update public."+table+" set "+directComment)
		}
		for _, column := range columns {
			var kind string
			if err := database.Pool.QueryRow(t.Context(), `select format_type(atttypid, null) from pg_attribute where attrelid = ('public.' || $1)::regclass and attname = $2`, table, column).Scan(&kind); err != nil {
				t.Fatal(err)
			}
			if writer, wrote := record(t, table, column, kind); !wrote || writer != "GAMMA erin t" {
				t.Errorf("a write of %s.%s recorded the credential %q (written %t), want GAMMA erin t", table, column, writer, wrote)
			}
		}
	}
	changeRow(t, database, `create or replace trigger zz_row_security_stamp before insert or update of author on public.messages for each row execute function public.messages_row_security_stamp()`)
	if writer, wrote := record(t, "messages", "body", "text"); !wrote || writer == "GAMMA erin t" {
		t.Errorf("without body in its list, a message still records the credential of a new body: %q (written %t)", writer, wrote)
	}
}
