package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

func (l RowSecurityList) stampSQL(name string) (string, error) {
	table := l[name]
	if table.RetainedComment {
		if sql, found, err := RowSecurityRetainedCommentStampSQL(name); found || err != nil {
			return sql, err
		}
	}
	if name == "search_term_queue" && table.Class == RowSecurityLink && table.EachTarget && table.Reader {
		return searchTermQueueStampSQL(), nil
	}
	keys, err := l.keysOfRow(name, true)
	if err != nil {
		return "", err
	}
	freshKeys, err := l.keysOfRowWithCopies(name, false, false)
	if err != nil {
		return "", err
	}
	planCache := ""
	if slices.Contains(graphRowSecurityRelations, name) {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	var body strings.Builder
	fmt.Fprintf(&body, "create or replace function public.%s_row_security_stamp() returns trigger\nlanguage plpgsql security definer set search_path = pg_catalog, public, pg_temp%s as $$\ndeclare t public.%s; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;\nbegin\n", name, planCache, name)
	unfilled := "old." + table.KeyColumn() + " is null"
	if l.HoldsOwner(name) {
		unfilled += " and old.owner is null"
	}
	if table.HasTargets() {
		unfilled = "(" + unfilled + ") or old." + table.TargetColumn() + " is null"
	}
	fmt.Fprintf(&body, "if tg_op = 'UPDATE' then replacing := %s; copy_replacing := %s; was_unfilled := %s; end if;\n", sourceChanged(name), changedColumns(table.CopyChanges), unfilled)
	if table.Writer {
		actor := table.WriterActor
		if actor == "" {
			actor = "to_jsonb(t) -> 'author'"
		}
		fmt.Fprintf(&body, "t := new;\nif tg_op = 'INSERT' or replacing then\n  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then\n    new.writer_project := public.dispatch_viewer_project();\n    new.writer_person := public.dispatch_viewer_person();\n    new.writer_recorded := true;\n  else\n    new.writer_project := (%s)->>'project';\n    new.writer_person := case when (%s)->>'kind' = 'user' then (%s)->>'id' end;\n    new.writer_recorded := false;\n  end if;\nend if;\nt := new;\nselect * into recorded_writer from %s;\nif tg_op = 'INSERT' or replacing or new.writer_project_known is null then\n  new.writer_project := recorded_writer.writer_project;\n  new.writer_project_known := recorded_writer.writer_project_known;\n  new.recipient_project := recorded_writer.recipient_project;\nend if;\n", actor, actor, actor, l.writerKeys(name))
	}
	if name == "asks" || name == "comments" || name == "messages" {
		fmt.Fprintf(&body, "if replacing then new.previous_project_key := old.%s; new.previous_parties := old.parties; end if;\n", table.KeyColumn())
	}
	body.WriteString("t := new;\n")
	body.WriteString(liveRowSecuritySourceGuard(name, table))
	guardParent := requiresParent(name)
	switch name {
	case "question_document_revisions", "question_version_revisions", "question_owner_revisions":
		guardParent = table.Owner != ""
	case "search_coverage_issues":
		guardParent = l["search_term_queue"].Class == RowSecurityLink
	case "issue_sessions":
		guardParent = table.ParentGuard
	}
	for _, parent := range slices.Concat(table.Parents, table.Targets) {
		if l[parent.Table].Unkeyed {
			continue
		}
		lock := " for key share"
		if name == "search_coverage_issues" && parent.Table == "issues" {
			lock = ""
		}
		fmt.Fprintf(&body, "perform 1 from public.%s p where %s%s;\n", parent.Table, parent.On, lock)
		if parent.Required != "" && (guardParent || table.Surface == "live" || name == "events" && parent.Table == "events") {
			when := "tg_op = 'INSERT' or replacing"
			if table.Surface == "live" || name == "events" && parent.Table == "events" {
				when += " or copy_replacing"
			}
			fmt.Fprintf(&body, "if (%s) and (%s) and not found then\n  raise exception 'the named parent of %s is missing' using errcode = 'foreign_key_violation';\nend if;\n", when, parent.Required, name)
		}
	}
	if name == "messages" {
		body.WriteString("perform 1 from public.messages parent where parent.id = new.in_reply_to for key share;\n")
	}
	if name == "comments" {
		body.WriteString("perform 1 from public.comments parent where parent.id = new.reply_to for key share;\nperform 1 from public.asks parent where parent.id = new.ask_id for key share;\n")
	}
	if table.Reader {
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then\n  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all %s) readers where person is not null order by person);\nend if;\nt := new;\n", l.readerRows(name, true))
		if name == "request_keys" {
			fmt.Fprintf(&body, "if replacing then new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all %s) readers where person is not null order by person); end if;\nt := new;\n", l.readerRows(name, true))
		}
	}
	if table.HasTargets() {
		copied, err := l.targetRows(name, true)
		if err != nil {
			return "", err
		}
		owners, err := l.ownerGuardRows(name, true)
		if err != nil {
			return "", err
		}
		replacement := "copy_replacing"
		if name == "broadcasts" || name == "going_requests" {
			replacement = "true"
		} else if name == "request_keys" {
			replacement = "replacing"
		}
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (%s) then\n  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all %s) copied where project is not null and project <> '' order by project);\n  if not (%s) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;\nend if;\n", replacement, copied, l.copiedSourcesReady(name))
		ownerRows := owners + " union all select new.copied_parties as parties where new.copied_owner_required"
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (%s) then\n  new.copied_parties := %s;\n  new.copied_owner_required := exists (select from (%s) copied);\nend if;\nt := new;\n", replacement, ownerIntersection(ownerRows), ownerRows)
	}
	if name == "message_deliveries" || name == "comment_deliveries" {
		body.WriteString("if new.error is not null then\n  if tg_op = 'INSERT' or new.error is distinct from old.error or new.error_author is distinct from old.error_author then\n    new.copied_project_keys := coalesce((select array_agg(distinct project order by project) from unnest(new.copied_project_keys || array[coalesce(public.dispatch_viewer_project(), new.error_author->>'project', (select held.project_key from public.agent_sessions held where new.error_author->>'kind' = 'session' and held.id = new.error_author->>'id' and held.placed_by_broker), '')]) project where project is distinct from ''), '{}');\n    t := new;\n  end if;\nend if;\n")
	}
	fmt.Fprintf(&body, "if tg_op = 'INSERT' or was_unfilled or replacing then\nselect * into k from (%s) expected;\nelse\nselect * into k from (%s) expected;\nend if;\n", freshKeys, keys)
	for _, column := range l.KeyColumns(name) {
		fmt.Fprintf(&body, "new.%s := k.key_%s;\n", column, column)
	}
	if table.Writer {
		body.WriteString("new.writer_decides := k.key_writer_decides;\nnew.writer_origin := k.key_writer_origin;\n")
	}
	body.WriteString("return new;\nend\n$$;\n")
	fmt.Fprintf(&body, "revoke all on function public.%s_row_security_stamp() from public;\n", name)
	fmt.Fprintf(&body, "create or replace trigger zz_row_security_stamp before insert or update on public.%s for each row execute function public.%s_row_security_stamp();\n", name, name)
	return body.String(), nil
}

func requiresParent(name string) bool {
	return slices.Contains([]string{
		"messages", "comments", "asks", "artifact_versions", "check_results", "check_result_retractions",
		"going_plans", "going_plan_rows", "going_plan_landings", "going_request_posts", "going_request_sources", "going_events", "going_run_events",
		"going_run_steps", "handoffs", "write_suggestions", "issue_task_progress_rules",
		"check_states", "check_state_sets", "comment_fallback_copies", "document_search",
		"embedding_issue_sources", "event_write_ids", "issue_facts", "issue_filings",
		"message_send_request_keys", "reference_excerpt_freshness", "reference_excerpt_owed",
		"user_agent_thread_dismissed", "search_text_versions_spec", "search_coverage_issues",
		"question_document_revisions", "question_version_revisions", "question_owner_revisions",
	}, name)
}

func changedColumns(columns []string) string {
	if len(columns) == 0 {
		return "false"
	}
	changes := make([]string, len(columns))
	for i, column := range columns {
		changes[i] = "new." + column + " is distinct from old." + column
	}
	return "(" + strings.Join(changes, " or ") + ")"
}

func sourceChanged(name string) string {
	fields := map[string][]string{
		"messages":                    {"author", "body", "issue_key", "target", "in_reply_to", "replies_to_quote", "replies_to_block"},
		"comments":                    {"author", "body", "issue_key", "artifact_id", "answers", "reply_to", "ask_id", "replies_to_quote", "replies_to_block"},
		"asks":                        {"author", "question", "options", "issue_key", "artifact_id"},
		"events":                      {"actor", "payload", "type", "issue_key", "artifact_id", "project_key"},
		"artifact_versions":           {"authors", "markdown", "content", "artifact_id", "number"},
		"artifacts":                   {"created_by", "name", "session_id", "project_key", "issue_key"},
		"session_titles":              {"title", "titled_at", "writer_actor"},
		"broadcasts":                  {"author", "body"},
		"message_deliveries":          {"message_id"},
		"comment_deliveries":          {"comment_id"},
		"delivery_intents":            {"post_kind", "post_id"},
		"graph_tuples":                {"from_kind", "from_id", "to_kind", "to_id", "who"},
		"post_body_history":           {"comment_id", "message_id", "body"},
		"going_runs":                  {"context", "issues", "words"},
		"going_requests":              {"author", "project", "words"},
		"going_plan_landings":         {"run_id", "plan", "row"},
		"going_request_sources":       {"request_id"},
		"request_keys":                {"recovery", "source_relation", "source_id"},
		"check_states":                {"issue_key", "check_artifact_id"},
		"check_state_sets":            {"issue_key", "check_artifact_id"},
		"comment_fallback_copies":     {"comment_id"},
		"document_search":             {"artifact_id"},
		"embedding_issue_sources":     {"key"},
		"event_write_ids":             {"issue_key"},
		"issue_facts":                 {"issue_key", "root_key"},
		"issue_filings":               {"issue_key", "filer_issue", "root_key"},
		"message_send_request_keys":   {"message_id"},
		"reference_excerpt_freshness": {"artifact_id"},
		"reference_excerpt_owed":      {"artifact_id"},
		"user_agent_thread_dismissed": {"message_id"},
		"search_text_versions_spec":   {"id", "event_seq"},
		"question_document_revisions": {"artifact_id"},
		"question_version_revisions":  {"artifact_id"},
		"question_owner_revisions":    {"issue_key", "artifact_id"},
		"issue_sessions":              {"issue_key"},
		"search_coverage_issues":      {"key"},
	}
	return changedColumns(fields[name])
}

func (l RowSecurityList) propagateSQL(parent string, installed []string) (string, error) {
	above := l[parent]
	if !above.Keyed() || above.Unkeyed || above.View || above.PartitionOf != "" || len(above.CustomKeyColumns) != 0 {
		return "", nil
	}
	var live, inserted []string
	for _, child := range slices.Sorted(maps.Keys(l)) {
		table := l[child]
		if !slices.Contains(installed, child) || !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 {
			continue
		}
		for _, source := range slices.Concat(table.Parents, table.Targets) {
			if source.Table != parent || source.Copy {
				continue
			}
			key := pgx.Identifier{table.KeyColumn()}.Sanitize()
			statement := fmt.Sprintf("update public.%s t set %s = t.%s from (select (new).*) p where %s;", child, key, key, source.On)
			live = append(live, statement)
			if parent == "artifact_versions" && child == "artifacts" {
				inserted = append(inserted, statement)
			}
		}
	}
	var reverse []string
	if slices.Contains(installed, parent) {
		for _, changed := range above.Changes {
			if target, found := l[changed.Table]; found && target.Keyed() && !target.Unkeyed && (target.Surface == "" || target.Activated) {
				key := pgx.Identifier{target.KeyColumn()}.Sanitize()
				reverse = append(reverse, fmt.Sprintf("update public.%s p set %s = p.%s from (select (new).*) t where %s;", changed.Table, key, key, changed.On))
			}
		}
	}
	if len(live)+len(reverse) == 0 {
		return "", nil
	}
	var changed []string
	for _, column := range l.KeyColumns(parent) {
		changed = append(changed, "old."+column+" is distinct from new."+column)
	}
	if len(reverse) != 0 {
		changed = append(changed, "to_jsonb(old) is distinct from to_jsonb(new)")
	}
	planCache := ""
	if slices.Contains(graphRowSecurityRelations, parent) {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp%s as $$
begin
if tg_op = 'INSERT' then
%s
else
  if not (%s) then return null; end if;
  perform 1 from public.%s held where held.ctid = new.ctid for update;
%s
end if;
%s
return null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.%s for each row execute function public.%s_row_security_propagate();
`, parent, planCache, strings.Join(inserted, "\n"), strings.Join(changed, " or "), parent, strings.Join(live, "\n"), strings.Join(reverse, "\n"), parent, parent, parent), nil
}
