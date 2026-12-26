package store

import (
	"fmt"
	"maps"
	"regexp"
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
	var body strings.Builder
	planCache := ""
	if name == "comments" || name == "events" || slices.Contains(graphRowSecurityRelations, name) {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	fmt.Fprintf(&body, "create or replace function public.%s_row_security_stamp() returns trigger\nlanguage plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$\ndeclare t public.%s; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true;\nbegin\n", name, planCache, name)
	unfilled := l.unfilledRow(name, "old")
	replaced, err := l.replacedColumns(name)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&body, "if tg_op = 'UPDATE' then replacing := %s; copy_replacing := %s; was_unfilled := %s; end if;\n", changedColumns(replaced), changedColumns(table.CopyChanges), unfilled)
	if name == "going_request_sources" || name == "going_request_posts" || name == "going_events" {
		body.WriteString("if tg_op = 'UPDATE' and copy_replacing then\n  new.copied_project_keys := null;\n  new.copied_owner_required := null;\n  new.copied_parties := null;\n  new.copied_reader_people := null;\nend if;\n")
	}
	sessions, err := l.stampSessionSteps(name)
	if err != nil {
		return "", err
	}
	if sessions != "" {
		body.WriteString("t := new;\n" + sessions)
	}
	if table.Writer && !table.TargetOnly {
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
	locks, err := l.stampLocks(name, guardParent)
	if err != nil {
		return "", err
	}
	body.WriteString(locks)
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
		if recopiesEveryStamp(name) {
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
	var retained strings.Builder
	if !table.TargetOnly && (table.Writer || slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool { return parent.Copy })) {
		fields := []string{table.KeyColumn()}
		if l.HoldsOwner(name) {
			fields = append(fields, "owner", table.PartiesColumn())
		}
		if table.Writer {
			fields = append(fields, "writer_decides", "writer_origin")
		}
		for _, field := range fields {
			fmt.Fprintf(&retained, "t.%s := old.%[1]s;\n", field)
		}
	}
	fmt.Fprintf(&body, "if tg_op = 'INSERT' or was_unfilled or replacing then\nselect * into k from (%s) expected;\nelse\n%sselect * into k from (%s) expected;\nend if;\n", freshKeys, retained.String(), keys)
	for _, column := range l.KeyColumns(name) {
		fmt.Fprintf(&body, "new.%s := k.key_%s;\n", column, column)
	}
	if table.Writer && !table.TargetOnly {
		body.WriteString("new.writer_decides := k.key_writer_decides;\nnew.writer_origin := k.key_writer_origin;\n")
	}
	body.WriteString("return new;\n")
	rendered := body.String()
	columns, err := columnsRead(rendered[strings.Index(rendered, "\nbegin\n"):], "t", "new", "old")
	if err != nil {
		return "", fmt.Errorf("stamp %s: %w", name, err)
	}
	body.WriteString("end\n$$;\n")
	fmt.Fprintf(&body, "revoke all on function public.%s_row_security_stamp() from public;\n", name)
	if table.TargetOnly {
		for _, source := range []string{table.KeyColumn(), "owner", table.PartiesColumn()} {
			if slices.Contains(columns, source) {
				return "", fmt.Errorf("row security: the stamp of the target-only %s uses its source column %s", name, source)
			}
		}
	}
	fmt.Fprintf(&body, "create or replace trigger zz_row_security_stamp before insert or update of %s on public.%s for each row execute function public.%s_row_security_stamp();\n", quotedColumns(columns), name, name)
	fmt.Fprintf(&body, "create or replace trigger zz_row_security_stamp_unfilled before update on public.%s for each row when ((%s) and (%s)) execute function public.%s_row_security_stamp();\n", name, unfilled, l.unfilledRow(name, "new"), name)
	if name == "agent_sessions" {
		fmt.Fprintf(&body, `create or replace function public.agent_sessions_first_use() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if not exists (select from public.agent_sessions held where held.id = new.id) then
    perform pg_advisory_xact_lock(%d, hashtext(new.id));
  end if;
  return new;
end
$$;
revoke all on function public.agent_sessions_first_use() from public;
create or replace trigger agent_sessions_first_use before insert on public.agent_sessions for each row execute function public.agent_sessions_first_use();
`, SessionLockNamespace)
	}
	return body.String(), nil
}

func (l RowSecurityList) unfilledRow(name, row string) string {
	table := l[name]
	if table.TargetOnly {
		return row + "." + table.TargetColumn() + " is null"
	}
	unfilled := row + "." + table.KeyColumn() + " is null"
	if l.HoldsOwner(name) {
		unfilled += " and " + row + ".owner is null"
	}
	if table.HasTargets() {
		unfilled = "(" + unfilled + ") or " + row + "." + table.TargetColumn() + " is null"
	}
	return unfilled
}

// stampSource is one parent row that a stamp of a table reads, under every edge that names it by the same condition.
type stampSource struct {
	RowSecurityParent
	// live says that the row's keys follow the source's.
	live bool
	// reversed says that the source's own Changes stamp the row again.
	reversed bool
}

func (l RowSecurityList) stampSources(name string) []stampSource {
	var sources []stampSource
	add := func(added stampSource) {
		at := slices.IndexFunc(sources, func(held stampSource) bool { return held.Table == added.Table && held.On == added.On })
		if at < 0 {
			sources = append(sources, added)
			return
		}
		sources[at].live = sources[at].live || added.live
		sources[at].reversed = sources[at].reversed || added.reversed
		if sources[at].Required == "" {
			sources[at].Required = added.Required
		}
	}
	for _, parent := range l[name].edges() {
		if l.gives(parent) {
			add(stampSource{RowSecurityParent: parent, live: !parent.Copy, reversed: parent.Copy && recopiesEveryStamp(name)})
		}
	}
	switch name {
	case "messages":
		add(stampSource{RowSecurityParent: rowOf("messages", "p.id = t.in_reply_to"), reversed: true})
	case "comments":
		add(stampSource{RowSecurityParent: rowOf("comments", "p.id = t.reply_to"), reversed: true})
		add(stampSource{RowSecurityParent: rowOf("asks", "p.id = t.ask_id"), reversed: true})
	}
	return sources
}

func recopiesEveryStamp(name string) bool {
	return name == "broadcasts" || name == "going_requests"
}

// lockCondition is when a stamp of name locks source. A stamp that takes no lock is ordered by its own row's lock,
// because the source's propagation stamps the row again, so it refuses a source that no propagation covers.
func (l RowSecurityList) lockCondition(name string, source stampSource) (string, error) {
	table := l[name]
	named, err := columnsRead(source.On, "t")
	if err != nil {
		return "", err
	}
	when := "tg_op = 'INSERT' or replacing or copy_replacing"
	if len(named) != 0 {
		when += " or " + changedColumns(named)
	}
	if source.live || source.reversed {
		propagation, err := l.propagateSQL(source.Table, []string{name, source.Table})
		if err != nil {
			return "", err
		}
		if !(source.live && strings.Contains(propagation, l.restampBelow(name, "new", source.On))) &&
			!(source.reversed && strings.Contains(propagation, "update public."+name+" p set ")) {
			return "", fmt.Errorf("row security: a stamp of %s reads %s without a lock, and no change of %s stamps %[1]s again", name, source.Table, source.Table)
		}
		return when, nil
	}
	when += " or was_unfilled"
	if table.HasTargets() {
		when += " or new.copied_project_keys is null or new.copied_owner_required is null"
	}
	if table.Reader {
		when += " or new.copied_reader_people is null"
	}
	return when, nil
}

var namedParentID = regexp.MustCompile(`\bp\.id = (t\.[a-z_]+)`)

// namedSession returns the condition under which an edge names a session, and the column that holds the session's id.
func namedSession(edge RowSecurityParent) (named, session string, err error) {
	id := namedParentID.FindStringSubmatch(edge.On)
	if id == nil {
		return "", "", fmt.Errorf("row security: the edge to %s on %q does not say which session it names", edge.Table, edge.On)
	}
	named = strings.Replace(edge.On, id[0], id[1]+" is not null", 1)
	named = strings.ReplaceAll(named, "p.kind = ", "'session' = ")
	if left, err := columnsRead(named, "p"); err != nil || len(left) != 0 {
		return "", "", fmt.Errorf("row security: the edge to %s on %q names a session through %v (%v)", edge.Table, edge.On, left, err)
	}
	return named, id[1], nil
}

// stampSessionSteps orders a row that names a session with no row yet against that session's first use, whose
// propagation cannot see an uncommitted row. The probe that stampLocks renders for the same edge is the second look.
func (l RowSecurityList) stampSessionSteps(name string) (string, error) {
	var sql strings.Builder
	for _, source := range l.stampSources(name) {
		if !source.live || source.Table != "agent_sessions" && source.Table != "graph_nodes" {
			continue
		}
		when, err := l.lockCondition(name, source)
		if err != nil {
			return "", err
		}
		named, session, err := namedSession(source.RowSecurityParent)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sql, "if (%s) and (%s) then\n  perform 1 from public.agent_sessions named where named.id = %s for key share;\n  if not found then\n    perform pg_advisory_xact_lock_shared(%d, hashtext(%s));\n  end if;\nend if;\n", when, named, session, SessionLockNamespace, session)
	}
	return sql.String(), nil
}

func (l RowSecurityList) stampLocks(name string, guardParent bool) (string, error) {
	var sql strings.Builder
	for _, source := range l.stampSources(name) {
		when, err := l.lockCondition(name, source)
		if err != nil {
			return "", err
		}
		if name == "search_coverage_issues" && source.Table == "issues" {
			fmt.Fprintf(&sql, "if %s then\n  perform 1 from public.%s p where %s;\n", when, source.Table, source.On)
		} else {
			fmt.Fprintf(&sql, "if %s then\n  perform 1 from public.%s p where %s for key share;\n", when, source.Table, source.On)
		}
		live := l[name].Surface == "live" || name == "events" && source.Table == "events"
		if source.Required != "" && (guardParent || live) {
			written := "tg_op = 'INSERT' or replacing"
			if live {
				written += " or copy_replacing"
			}
			fmt.Fprintf(&sql, "  if (%s) and (%s) and not found then\n    raise exception 'the named parent of %s is missing' using errcode = 'foreign_key_violation';\n  end if;\n", written, source.Required, name)
		}
		sql.WriteString("end if;\n")
	}
	return sql.String(), nil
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

// replacedColumns are the columns whose change makes a write a replacement, which records its credential. Beside the
// row's content, they hold what a writer's placement is read from, or the row would keep its former writer's keys.
func (l RowSecurityList) replacedColumns(name string) ([]string, error) {
	table, replaced := l[name], slices.Clone(replacedContent[name])
	if !table.Writer || table.TargetOnly {
		return replaced, nil
	}
	placement := l.writerKeys(name)
	for _, parent := range table.Parents {
		placement += " " + parent.On
	}
	columns, err := columnsRead(placement, "t")
	if err != nil {
		return nil, err
	}
	for _, column := range columns {
		if !slices.Contains(replaced, column) {
			replaced = append(replaced, column)
		}
	}
	return replaced, nil
}

var replacedContent = map[string][]string{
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
	"going_request_sources":       {"request_id", "kind", "item_id"},
	"going_request_posts":         {"request_id", "comment_id", "message_id"},
	"going_events":                {"request_id", "name", "data"},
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

func (l RowSecurityList) restampBelow(child, row, on string) string {
	key := pgx.Identifier{l.KeyColumns(child)[0]}.Sanitize()
	return fmt.Sprintf("update public.%s t set %s = t.%s from (select (%s).*) p where %s;", child, key, key, row, on)
}

func (l RowSecurityList) restampAbove(target, row, on string) string {
	key := pgx.Identifier{l.KeyColumns(target)[0]}.Sanitize()
	return fmt.Sprintf("update public.%s p set %s = p.%s from (select (%s).*) t where %s;", target, key, key, row, on)
}

func (l RowSecurityList) propagateSQL(parent string, installed []string) (string, error) {
	above := l[parent]
	if !above.Keyed() || above.Unkeyed && !above.TargetOnly || above.View || above.PartitionOf != "" || len(above.CustomKeyColumns) != 0 {
		return "", nil
	}
	var below, left, inserted, reverse, joins []string
	joined := func(on, row string) error {
		columns, err := columnsRead(on, row)
		joins = append(joins, columns...)
		return err
	}
	for _, child := range slices.Sorted(maps.Keys(l)) {
		table := l[child]
		if !slices.Contains(installed, child) || !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 {
			continue
		}
		for _, source := range table.edges() {
			if source.Table != parent || source.Copy || above.TargetOnly && !source.Second {
				continue
			}
			statement := l.restampBelow(child, "new", source.On)
			if slices.Contains(below, statement) {
				continue
			}
			if err := joined(source.On, "p"); err != nil {
				return "", err
			}
			below = append(below, statement)
			left = append(left, l.restampBelow(child, "old", source.On))
			if parent == "agent_sessions" || parent == "artifact_versions" && child == "artifacts" {
				inserted = append(inserted, statement)
			}
		}
	}
	if slices.Contains(installed, parent) {
		for _, changed := range above.Changes {
			if target, found := l[changed.Table]; found && target.installed() {
				if err := joined(changed.On, "t"); err != nil {
					return "", err
				}
				reverse = append(reverse, l.restampAbove(changed.Table, "new", changed.On))
				left = append(left, l.restampAbove(changed.Table, "old", changed.On))
			}
		}
	}
	if len(below)+len(reverse) == 0 {
		return "", nil
	}
	slices.Sort(joins)
	joins = slices.Compact(joins)
	passed := slices.Clone(l.KeyColumns(parent))
	for _, column := range joins {
		if !slices.Contains(passed, column) {
			passed = append(passed, column)
		}
	}
	planCache := ""
	if parent == "comments" || slices.Contains(graphRowSecurityRelations, parent) {
		planCache = " set plan_cache_mode = force_generic_plan"
	}
	return fmt.Sprintf(`create or replace function public.%s_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$
begin
if tg_op = 'INSERT' then
%s
else
  if not %s then return null; end if;
  perform 1 from public.%s held where held.ctid = new.ctid for update;
%s
  if %s then
%s
  end if;
end if;
%s
return null;
end
$$;
revoke all on function public.%s_row_security_propagate() from public;
create or replace trigger zz_row_security_propagate after insert or update on public.%s for each row execute function public.%s_row_security_propagate();
`, parent, planCache, strings.Join(inserted, "\n"), changedColumns(passed), parent, strings.Join(below, "\n"), changedColumns(joins), strings.Join(left, "\n"), strings.Join(reverse, "\n"), parent, parent, parent), nil
}
