package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// stampForm tells the stamps of one table apart. A row belongs to the one whose condition on the new row it meets. fixed
// are the assignments of the keys that no source gives such a row.
type stampForm struct{ name, when, fixed string }

func (form stampForm) suffix() string {
	if form.name == "" {
		return ""
	}
	return "_" + form.name
}

func (form stampForm) rows(condition string) string {
	switch {
	case condition == "":
		condition = form.when
	case form.when != "":
		condition = "(" + form.when + ") and " + condition
	}
	if condition == "" {
		return "for each row"
	}
	return "for each row when (" + condition + ")"
}

func (form stampForm) triggerSQL(name string, columns []string) string {
	return fmt.Sprintf("create or replace trigger zz_row_security_stamp%[1]s before insert or update of %[2]s on public.%[3]s %[4]s execute function public.%[3]s%[1]s_row_security_stamp();\n",
		form.suffix(), quotedColumns(columns), name, form.rows(""))
}

func (l RowSecurityList) stampSQL(name string) (string, error) {
	switch table := l[name]; {
	case table.KeysOfParent:
		return l.parentKeysStampSQL(name)
	case table.WriterWhen != "":
		return l.stampsByWriterSQL(name)
	default:
		return l.oneStampSQL(name, stampForm{})
	}
}

func (l RowSecurityList) oneStampSQL(name string, form stampForm) (string, error) {
	table := l[name]
	cache, err := newStampSourceCache(l, name)
	if err != nil {
		return "", err
	}
	keys, err := l.keysOfRowFrom(name, true, true, true, false, cache)
	if err != nil {
		return "", err
	}
	freshKeys, err := l.keysOfRowFrom(name, false, true, false, false, cache)
	if err != nil {
		return "", err
	}
	fresh := "select * into k from (" + freshKeys + ") expected;\n"
	if table.HasTargets() && slices.ContainsFunc(table.edges(), func(parent RowSecurityParent) bool { return parent.Copy && l.gives(parent) }) {
		openKeys, err := l.keysOfRowFrom(name, false, false, false, false, cache)
		if err != nil {
			return "", err
		}
		fresh = "if array_position(t.copied_project_keys, null) is null then\n" + fresh + "else\nselect * into k from (" + openKeys + ") expected;\nend if;\n"
	}
	var body strings.Builder
	replaced, err := l.replacedColumns(name, form)
	if err != nil {
		return "", err
	}
	wasUnfilled := l.unfilledRow(name, "old")
	if table.Owner == deploymentOwned && slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool { return parent.Copy }) {
		wasUnfilled += " or old." + table.OwnerColumn() + " is not distinct from " + deploymentOwned
	}
	if l.missingSource(edgesThatCopy(table.Parents, true), nil) != "" {
		wasUnfilled += " or old." + table.KeyColumn() + " = '" + NobodyTarget + "'"
	}
	stored, err := l.storedKeysSQL(name)
	if err != nil {
		return "", err
	}
	body.WriteString(stored)
	fmt.Fprintf(&body, "if tg_op = 'UPDATE' then replacing := %s; copy_replacing := %s; was_unfilled := %s; end if;\n", changedColumns(replaced), changedColumns(table.CopyChanges), wasUnfilled)
	twin, err := l.factsOfTwinSQL(name)
	if err != nil {
		return "", err
	}
	body.WriteString(twin)
	body.WriteString(l.keptFactsSQL(name))
	left := l.leftToFill(name)
	if left != "" && !table.TargetOnly {
		body.WriteString("if tg_name = 'zz_row_security_stamp_unfilled' and not (" + l.unfilledKeys(name, "old") + ") and " + left + " then\n  return new;\nend if;\n")
	}
	if left != "" && table.TargetOnly {
		body.WriteString("if " + left + " then\n")
		for _, column := range l.KeyColumns(name) {
			fmt.Fprintf(&body, "  new.%[1]s := old.%[1]s;\n", column)
		}
		body.WriteString("  return new;\nend if;\n")
	}
	if name == "going_request_sources" || name == "going_request_posts" || name == "going_events" {
		body.WriteString("if tg_op = 'UPDATE' and copy_replacing then\n  new.copied_project_keys := null;\n  new.copied_owner_required := null;\n  new.copied_parties := null;\nend if;\n")
	}
	sessions, err := l.stampSessionSteps(name)
	if err != nil {
		return "", err
	}
	values, err := l.stampValueSteps(name)
	if err != nil {
		return "", err
	}
	if locks := sessions + values; locks != "" {
		body.WriteString("t := new;\n" + locks)
	}
	body.WriteString(l.markerSteps(name))
	owner := ""
	if table.Writer && !table.TargetOnly && table.Owner != "" {
		owner = cache.ownerValue(table.Owner)
	}
	scalarAt := body.Len()
	if table.Writer && !table.TargetOnly {
		actor := table.WriterActor
		if actor == "" {
			actor = "to_jsonb(t) -> 'author'"
		}
		writer := l.writerKeys(name)
		if owner != "" {
			writer = strings.ReplaceAll(writer, "("+table.Owner+")::text", "("+owner+")::text")
		}
		decision, addressed, recipient := "", "", "  new.recipient_project := recorded_writer.recipient_project;\n"
		if table.Recipient != "" {
			recipient, addressed = "", " or recorded_writer.project_key is null and recipient_awaited"
			if decision, err = table.recipientDecisionSQL(); err != nil {
				return "", err
			}
		}
		if table.FactsKeptWhen != "" {
			body.WriteString("if not facts_kept then\n")
		}
		fmt.Fprintf(&body, "t := new;\nif tg_op = 'INSERT' or replacing then\n  new.writer_origin := null;\n  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then\n    new.writer_project := public.dispatch_viewer_project();\n    new.writer_person := public.dispatch_viewer_person();\n    new.writer_recorded := true;\n  else\n    new.writer_project := (%s)->>'project';\n    new.writer_person := case when (%s)->>'kind' = 'user' then (%s)->>'id' end;\n    new.writer_recorded := false;\n  end if;\nelse\n  new.writer_origin := old.writer_origin;\nend if;\n%st := new;\nif tg_op = 'INSERT' or replacing or was_unfilled or new.writer_project_known is null then\n  select * into recorded_writer from %s;\n  awaited := recorded_writer.awaited%s;\nend if;\nif tg_op = 'INSERT' or replacing or new.writer_project_known is null then\n  new.writer_project := recorded_writer.writer_project;\n  new.writer_project_known := recorded_writer.writer_project_known;\n%send if;\n", actor, actor, actor, decision, writer, addressed, recipient)
		if table.FactsKeptWhen != "" {
			body.WriteString("end if;\n")
		}
	}
	body.WriteString("t := new;\n")
	guardParent := l.stampGuardsParent(name)
	readAt := body.Len()
	capture := ""
	if pending := l.markedCopyPending(name, "new"); pending != "" {
		body.WriteString("copy_pending := " + pending + ";\n")
		capture = " or copy_pending"
	}
	if table.HasTargets() {
		copied, err := l.targetRowsFrom(name, true, cache)
		if err != nil {
			return "", err
		}
		owners, err := l.ownerGuardRowsFrom(name, true, cache)
		if err != nil {
			return "", err
		}
		replacement := "copy_replacing"
		if recopiesEveryStamp(name) {
			replacement = "true"
		} else if name == "request_keys" {
			replacement = "replacing"
		}
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (%s)%s then\n  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select project from (%s) source where project <> '"+NobodyTarget+"') copied where project is not null and project <> '' order by project);\n  if not (%s) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;\nend if;\n", replacement, capture, copied, l.copiedSourcesReadyFrom(name, cache))
		ownerRows := owners + " union all select new.copied_parties as parties where new.copied_owner_required"
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (%s)%s then\n  if exists (select from (%s) copied) then\n    new.copied_parties := %s;\n    new.copied_owner_required := true;\n  else\n    new.copied_parties := '{}'::text[];\n    new.copied_owner_required := false;\n  end if;\nend if;\nt := new;\n", replacement, capture, ownerRows, ownerIntersection(ownerRows))
	}
	switch name {
	case "message_deliveries", "comment_deliveries":
		body.WriteString(table.errorAuthorOfTwinSQL())
		body.WriteString(errorAuthorStep)
	case "definitions":
		body.WriteString(answerAuthorStep)
	}
	var retained strings.Builder
	if !table.TargetOnly && (table.Writer || slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool { return parent.Copy })) {
		fields := []string{table.KeyColumn()}
		if l.HoldsOwner(name) {
			fields = append(fields, table.OwnerColumn(), table.PartiesColumn())
		}
		if table.Writer {
			fields = append(fields, "writer_decides", "writer_origin")
		}
		for _, field := range fields {
			fmt.Fprintf(&retained, "t.%s := old.%[1]s;\n", field)
		}
	}
	if table.SourceRuleFor != "" {
		for _, field := range []string{table.TargetColumn(), "target_owner_required", "target_parties", "source_rule_required", "words_unread"} {
			fmt.Fprintf(&retained, "t.%s := old.%[1]s;\n", field)
		}
	}
	kept := "select * into k from (" + keys + ") expected;\n"
	plainKeys := fresh == kept && retained.Len() == 0
	assignment := ""
	if table.primaryKeyRead && plainKeys {
		assignment = cache.projectAssignment(guardParent)
	}
	switch {
	case assignment != "":
		body.WriteString(assignment)
	case plainKeys:
		body.WriteString(fresh)
	default:
		fmt.Fprintf(&body, "if tg_op = 'INSERT' or was_unfilled or replacing then\n%selse\n%s%send if;\n", fresh, retained.String(), kept)
	}
	if assignment == "" {
		for _, column := range l.KeyColumns(name) {
			fmt.Fprintf(&body, "new.%s := k.key_%s;\n", column, column)
		}
	}
	if table.Writer && !table.TargetOnly {
		body.WriteString("new.writer_decides := k.key_writer_decides;\nnew.writer_origin := k.key_writer_origin;\n" + l.awaitedSessionStep(name, owner))
	}
	if left != "" && !table.TargetOnly {
		body.WriteString("if " + left + " then\n  new.source_rule_required := null;\n  new.words_unread := null;\nend if;\n")
	}
	switch name {
	case "message_deliveries", "comment_deliveries":
		body.WriteString(l.awaitedTextAuthorStep(name, "awaited"))
	case "definitions":
		body.WriteString(l.awaitedTextAuthorStep(name, "answer_awaited"))
	case "going_request_sources":
		body.WriteString(unnamedHolderStep)
	}
	body.WriteString(form.fixed + "return new;\n")
	reads, err := cache.readSQL(guardParent, table.primaryKeyRead)
	if err != nil {
		return "", err
	}
	plain, err := cache.plainStampSQL()
	if err != nil {
		return "", err
	}
	opened, closed := "", ""
	if plain != "" {
		opened, closed = "begin\n"+plain+"declare\n", ";\nend"
	}
	var renderedBody strings.Builder
	fmt.Fprintf(&renderedBody, "create or replace function public.%s_row_security_stamp() returns trigger\nlanguage plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%s as $$\ndeclare\n  t public.%s%%rowtype;\n%s  k record;\n  recorded_writer record;\n  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;\n", name+form.suffix(), table.planSettings(), name, opened)
	if twin != "" || table.ErrorAuthorFrom != "" {
		renderedBody.WriteString("  twin record;\n")
	}
	if table.FactsKeptWhen != "" {
		renderedBody.WriteString("  facts_kept boolean := false;\n")
	}
	switch {
	case name == "message_deliveries" || name == "comment_deliveries":
		renderedBody.WriteString("  awaited boolean := false; error_project text;\n")
	case name == "definitions":
		renderedBody.WriteString("  awaited boolean := false; answer_awaited boolean := false; answer_project text;\n")
	case table.Writer && !table.TargetOnly && table.Recipient != "":
		renderedBody.WriteString("  awaited boolean := false; recipient_awaited boolean := false;\n")
	case table.Writer && !table.TargetOnly:
		renderedBody.WriteString("  awaited boolean := false;\n")
	}
	renderedBody.WriteString(cache.declarations())
	renderedBody.WriteString("\nbegin\n")
	fullWay := renderedBody.Len()
	written := body.String()
	renderedBody.WriteString(written[:scalarAt])
	renderedBody.WriteString("t := new;\n")
	renderedBody.WriteString(cache.scalarSQL())
	renderedBody.WriteString(written[scalarAt:readAt])
	renderedBody.WriteString(reads)
	renderedBody.WriteString(written[readAt:])
	rendered := renderedBody.String()
	body.Reset()
	body.WriteString(rendered)
	columns, err := columnsRead(plain+rendered[fullWay:], "t", "new", "old")
	if err != nil {
		return "", fmt.Errorf("stamp %s: %w", name, err)
	}
	if form.when != "" {
		judged, err := columnsRead(form.when, "new")
		if err != nil {
			return "", fmt.Errorf("the condition on a row that %s stamps: %w", name+form.suffix(), err)
		}
		columns = slices.Compact(slices.Sorted(slices.Values(slices.Concat(columns, judged))))
	}
	body.WriteString("end" + closed + "\n$$;\n")
	fmt.Fprintf(&body, "revoke all on function public.%s_row_security_stamp() from public;\n", name+form.suffix())
	if table.TargetOnly {
		for _, source := range []string{table.KeyColumn(), table.OwnerColumn(), table.PartiesColumn()} {
			if slices.Contains(columns, source) {
				return "", fmt.Errorf("row security: the stamp of the target-only %s uses its source column %s", name, source)
			}
		}
	}
	body.WriteString(form.triggerSQL(name, columns))
	body.WriteString(l.unfilledTriggerIn(name, form))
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
	unfilled := l.unfilledKeys(name, row)
	switch table := l[name]; {
	case table.SourceRuleFor != "":
		unfilled = "(" + unfilled + ") or " + l.lacksSourceRule(name, func(column string) string { return row + "." + column })
	case table.SourceRule:
		unfilled = "(" + unfilled + ") or " + row + ".source_rule_required is null or " + row + ".words_unread is null"
	}
	return unfilled
}

func (l RowSecurityList) storedKeysSQL(name string) (string, error) {
	table := l[name]
	if len(table.Upserted) == 0 {
		return "", nil
	}
	if !table.TargetOnly {
		return "", fmt.Errorf("row security: %s is Upserted and keeps more than its targets, which the stored row alone does not decide", name)
	}
	same := make([]string, len(table.Upserted))
	for index, column := range table.Upserted {
		same[index] = "held." + column + " = new." + column
	}
	row := "public." + name + " held where " + strings.Join(same, " and ")
	var from, into []string
	for _, column := range rowSecurityStoredColumns(l, name) {
		from, into = append(from, "held."+column.Name), append(into, "new."+column.Name)
	}
	return "if tg_op = 'INSERT' and current_setting('transaction_isolation') = 'read committed' then\n  perform 1 from " + row +
		" for key share;\n  if found then\n    select " + strings.Join(from, ", ") + " into " + strings.Join(into, ", ") + " from " + row +
		" and not (" + l.unfilledRow(name, "held") + ")\n      and array_position(held." + table.TargetColumn() +
		", null) is null and array_position(held.copied_project_keys, null) is null;\n    if found then return new; end if;\n  end if;\nend if;\n", nil
}

func (l RowSecurityList) unfilledKeys(name, row string) string {
	table := l[name]
	if table.TargetOnly {
		return row + "." + table.TargetColumn() + " is null"
	}
	unfilled := row + "." + table.KeyColumn() + " is null"
	if l.HoldsOwner(name) {
		unfilled += " and " + row + "." + table.OwnerColumn() + " is null"
	}
	if table.HasTargets() {
		unfilled = "(" + unfilled + ") or " + row + "." + table.TargetColumn() + " is null"
	}
	return unfilled
}

type stampSource struct {
	RowSecurityParent
	When, Join string
	copied     bool
	live       bool
	reversed   bool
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
		sources[at].copied = sources[at].copied || added.copied
		if sources[at].Required == "" {
			sources[at].Required = added.Required
		}
	}
	for _, parent := range l[name].edges() {
		if l.gives(parent) {
			add(stampSource{RowSecurityParent: parent, live: !parent.Copy, copied: parent.Copy, reversed: parent.Copy && recopiesEveryStamp(name)})
		}
	}
	if answered := l[name].Answered; answered.Table != "" {
		add(stampSource{RowSecurityParent: answered, reversed: true})
	}
	return sources
}

func recopiesEveryStamp(name string) bool {
	return name == "broadcasts" || name == "going_requests"
}

var namedParentID = regexp.MustCompile(`\bp\.id = (\(t\.[a-z_]+ ->> '(?:[^']|'')+'\)|t\.[a-z_]+)(?:$|[[:space:]]+and\b|[[:space:]]+or\b)`)

func namedSession(edge RowSecurityParent) (named, session string, err error) {
	match := namedParentID.FindStringSubmatchIndex(edge.On)
	if match == nil {
		return "", "", fmt.Errorf("row security: the edge to %s on %q does not say which session it names", edge.Table, edge.On)
	}
	session = edge.On[match[2]:match[3]]
	named = edge.On[:match[0]] + session + " is not null" + edge.On[match[3]:]
	named = strings.ReplaceAll(named, "p.kind = ", "'session' = ")
	if left, err := columnsRead(named, "p"); err != nil || len(left) != 0 {
		return "", "", fmt.Errorf("row security: the edge to %s on %q names a session through %v (%v)", edge.Table, edge.On, left, err)
	}
	return named, session, nil
}

var markerVariables = map[string]string{NobodyTarget: "marked_nobody", EveryProjectTarget: "marked_every_project"}

func (l RowSecurityList) markerSteps(name string) string {
	table := l[name]
	markers := table.ownMarkers()
	if len(markers) == 0 {
		return ""
	}
	var sql strings.Builder
	sql.WriteString("t := new;\n")
	outdated := make([]string, len(markers))
	for index, marker := range markers {
		fmt.Fprintf(&sql, "%s := coalesce((%s), false);\n", markerVariables[marker], table.markerWhen(marker))
		outdated[index] = "(" + table.holdsMarker("old."+table.TargetColumn(), []string{marker}) + ") and not " + markerVariables[marker]
	}
	if slices.ContainsFunc(table.edges(), func(parent RowSecurityParent) bool { return parent.Copy }) {
		fmt.Fprintf(&sql, "if tg_op = 'UPDATE' and not was_unfilled then was_unfilled := %s; end if;\n", strings.Join(outdated, " or "))
	}
	return sql.String()
}

func (l RowSecurityList) stampSessionSteps(name string) (string, error) {
	sessions, err := l.stampSessionPlan(name)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, session := range sessions {
		lock := l.sourceLock(session.Source, l.stampGuardsParent(name))
		if !lock.held() {
			continue
		}
		when, err := l.lockCondition(name, session.Source, lock)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sql, "if (%s) and (%s) then\n  perform 1 from public.agent_sessions named where named.id = %s for key share;\n  if not found then\n    perform pg_advisory_xact_lock_shared(%d, hashtext(%s));\n  end if;\nend if;\n", when, session.Named, session.Session, SessionLockNamespace, session.Session)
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

func (l RowSecurityList) replacedColumns(name string, form stampForm) ([]string, error) {
	table, replaced := l[name], slices.Clone(replacedContent[name+form.suffix()])
	if !slices.Contains(messageTables, name) && !table.readsMessage() {
		replaced = slices.DeleteFunc(replaced, func(column string) bool { return column == "message_id" })
	}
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
		if !slices.Contains(replaced, column) && !recordsRecipientDecision(table, column) {
			replaced = append(replaced, column)
		}
	}
	return replaced, nil
}

var replacedContent = map[string][]string{
	"messages":                    {"author", "body", "issue_key", "target", "in_reply_to", "replies_to_quote", "replies_to_block"},
	"comments":                    {"issue_key", "artifact_id"},
	"comments_" + directStamp:     {"author", "body", "direct_session_id", "answers", "reply_to", "replies_to_quote", "replies_to_block"},
	"asks":                        {"issue_key", "artifact_id"},
	"events":                      {"actor", "payload", "type", "issue_key", "artifact_id", "project_key"},
	"artifact_versions":           {"authors", "artifact_id", "number"},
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
