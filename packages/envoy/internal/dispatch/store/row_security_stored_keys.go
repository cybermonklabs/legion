package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityPlacement holds SQL expressions over row alias t describing whether a row's home key
// came from a parent or from its writer, and what project that writer named.
type RowSecurityPlacement struct {
	RowProject         string
	WriterDecides      string
	WriterProject      string
	WriterProjectKnown string
	WriterOrigin       string
	RecipientProject   string
}

var placedByOwner = RowSecurityPlacement{
	RowProject:         "null::text",
	WriterDecides:      "false",
	WriterProject:      "null::text",
	WriterProjectKnown: "true",
	WriterOrigin:       "'owner'",
	RecipientProject:   "null::text",
}

// RowSecurityStoredKeys is what the registry says of the keys that a row of one table stores, as SQL over row alias t.
// The migrations are rendered from it (RowSecurityMetadata), and `envoy-dispatch key-fill count` judges the rows by it.
type RowSecurityStoredKeys struct {
	Columns      []RowSecurityColumn
	Complete     string
	ExpectedKeys string
	Placement    RowSecurityPlacement
}

// RowSecurityStoredKeysOf returns the stored keys of table, and an error where the registry settles none.
func RowSecurityStoredKeysOf(classes RowSecurityList, table string) (RowSecurityStoredKeys, error) {
	entry, found := classes[table]
	if !found {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: unknown table %q", table)
	}
	if table == "issues" {
		return issueKeys(classes)
	}
	if entry.TargetOnly && !entry.sourceRuled() {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: %s keeps only its target, and its source is not settled", table)
	}
	if !entry.sourceRuled() && slices.ContainsFunc(entry.Parents, func(parent RowSecurityParent) bool { return parent.Table == "repo_projects" }) {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: %s has unresolved repository ownership authority; legacy routing is not ownership evidence", table)
	}
	if table == "search_records" || table == "search_opened_hits" {
		return searchRecordKeys(classes, table), nil
	}
	if len(entry.CustomKeyColumns) != 0 {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: %s lacks specialized metadata", table)
	}
	keys := RowSecurityStoredKeys{Columns: RowSecurityColumns(classes, table)}
	if !entry.Keyed() {
		keys.Placement = placedByOwner
		return keys, nil
	}
	if _, complete, ok := RowSecurityKeyCheck(classes, table); ok {
		keys.Complete = complete
		if slices.Contains(retainedDocumentRevisionTables, table) && entry.Owner != "" {
			keys.Complete = "(" + keys.Complete + ") and (t." + entry.KeyColumn() + " = '" + NobodyTarget + "' or " + documentRevisionSourceComplete(table) + ")"
		}
		if table == "going_request_sources" || table == "going_request_posts" || table == "going_events" {
			keys.Complete = "(" + keys.Complete + ") and (copied_project_keys is not null and array_position(copied_project_keys, null) is null or " +
				entry.holdsMarker("target_project_keys", []string{NobodyTarget}) + ")"
		}
	}
	expected, err := classes.keysOfRow(table, false)
	if err != nil {
		return RowSecurityStoredKeys{}, err
	}
	keys.ExpectedKeys = expected
	keys.Placement = classes.placementOfRow(table)
	return keys, nil
}

func issueKeys(classes RowSecurityList) (RowSecurityStoredKeys, error) {
	expected, err := RowSecurityExpectedKeys(classes, "issues")
	if err != nil {
		return RowSecurityStoredKeys{}, err
	}
	columns := RowSecurityColumns(classes, "issues")
	if len(columns) != 1 || columns[0].Name != "project_key" || columns[0].Type != "text" {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: issues require project_key as their only stored text key")
	}
	_, complete, ok := RowSecurityKeyCheck(classes, "issues")
	if !ok || complete == "" {
		return RowSecurityStoredKeys{}, fmt.Errorf("row security: issues has no stored-key completeness rule")
	}
	return RowSecurityStoredKeys{
		Columns:      columns,
		Complete:     complete,
		ExpectedKeys: expected,
		Placement:    classes.placementOfRow("issues"),
	}, nil
}

func searchRecordKeys(classes RowSecurityList, table string) RowSecurityStoredKeys {
	keys := RowSecurityStoredKeys{
		Columns: RowSecurityColumns(classes, table),
		Complete: `filter_project_keys is not null and array_position(filter_project_keys, null) is null` +
			` and not ('' = any(filter_project_keys)) and filter_projects_truncated is not null and names_project is not null` +
			` and maker_key is not null and maker_key <> '' and (maker_project_key is null or maker_project_key <> '')`,
		Placement: placedByOwner,
	}
	if table == "search_opened_hits" {
		keys.ExpectedKeys = `select r.filter_project_keys as key_filter_project_keys,` +
			` r.filter_projects_truncated as key_filter_projects_truncated, r.names_project as key_names_project,` +
			` r.maker_key as key_maker_key, r.maker_project_key as key_maker_project_key` +
			` from public.search_records r where r.id = t.search_id`
		keys.Placement.WriterOrigin = "case when exists (select from public.search_records r where r.id = t.search_id) then 'parent' else 'unknown' end"
		return keys
	}
	keys.ExpectedKeys = `select` +
		` array(select distinct key from (` +
		` select jsonb_array_elements_text(coalesce(t.filters->'projects', '[]'::jsonb)) as key` +
		` union all select t.filters->>'number_project' where t.filters ? 'number_project'` +
		` ) named where key is not null order by key) as key_filter_project_keys,` +
		` coalesce((t.filters->>'project_count')::integer, 0) > jsonb_array_length(coalesce(t.filters->'projects', '[]'::jsonb)) as key_filter_projects_truncated,` +
		` jsonb_array_length(coalesce(t.filters->'projects', '[]'::jsonb)) > 0 as key_names_project,` +
		` case when t.caller_kind = 'session' then 'session:' || t.caller_id` +
		` when t.caller_kind in ('user', 'token') or (t.caller_kind = 'broker-token' and t.caller_id not like 'service:%' and t.caller_id not like 'ci-results:%')` +
		` then 'person:' || public.user_threads_login(t.caller_id) else 'deployment' end as key_maker_key,` +
		` case when t.caller_kind = 'session' then case` +
		` when t.filter_project_keys is not null and t.filter_projects_truncated is not null and t.maker_key is not null then t.maker_project_key` +
		` when exists (select from public.agent_sessions s where s.id = t.caller_id)` +
		` then (select s.project_key from public.agent_sessions s where s.id = t.caller_id)` +
		` else '` + EveryProjectTarget + `' end end as key_maker_project_key`
	return keys
}

// differenceSQL is the condition under which a row t stores other keys than ExpectedKeys gives.
func (keys RowSecurityStoredKeys) differenceSQL() string {
	stored := make([]string, len(keys.Columns))
	expected := make([]string, len(keys.Columns))
	for index, column := range keys.Columns {
		stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
		expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
	}
	return "row(" + strings.Join(stored, ", ") + ") is distinct from (select row(" + strings.Join(expected, ", ") + ") from (" + keys.ExpectedKeys + ") k)"
}

func (l RowSecurityList) placementOfRow(name string) RowSecurityPlacement {
	table := l[name]
	placement := RowSecurityPlacement{
		RowProject:         "t." + table.KeyColumn(),
		WriterDecides:      "false",
		WriterProject:      "null::text",
		WriterProjectKnown: "true",
		WriterOrigin:       "'parent'",
		RecipientProject:   "null::text",
	}
	if table.TargetOnly {
		placement.RowProject, placement.WriterOrigin = "null::text", "'owner'"
	}
	if table.Writer {
		placement.WriterDecides = "t.writer_decides"
		placement.WriterProject = "t.writer_project"
		placement.WriterProjectKnown = "t.writer_project_known"
		placement.WriterOrigin = "t.writer_origin"
		placement.RecipientProject = "t.recipient_project"
		if table.WriterWhen != "" {
			placement.WriterDecides = "(" + table.WriterWhen + ") and t.writer_decides"
		}
	}
	return placement
}

// KeysOwedSQL is the condition on a row t of the table under which the key fill, comparing every row, would write other
// keys into it. It reads and locks nothing. A table without keys of this list, and one whose keys its own columns state
// (CustomKeyColumns), gives an error.
//
// A row that keeps a key on purpose is not owed, so a count of 0 says nothing of these:
//   - A row that its writer places keeps the placement that it stored: what an agent wrote before its session had a
//     project stays the agent's own, though the session has one now.
//   - Copied text keeps the projects of the text at the time of the copy, and of the agent that wrote it.
//   - A row whose source is missing keeps its mark.
//   - A row that still has no keys because nothing says what it was made from, such as the steps of a run that noted no
//     sources, has none to be owed. RowSecurityMetadata.Complete is not true for it, so a count has to name it apart.
func (l RowSecurityList) KeysOwedSQL(name string) (string, error) {
	table, found := l[name]
	if !found || !table.installed() || len(table.CustomKeyColumns) != 0 {
		return "", fmt.Errorf("row security: %s has no keys that the list gives", name)
	}
	keys, stale, err := l.staleKeys(name, false)
	if err != nil {
		return "", err
	}
	owed := "exists (select from (" + keys + ") k where " + stale + ")"
	if waits := waitingRows(name); waits != "" {
		owed += " and not (" + waits + ")"
	}
	return owed, nil
}

// RowSecurityKeyCheck describes the later-release completeness check without installing it.
func RowSecurityKeyCheck(classes RowSecurityList, name string) (checkName, expression string, ok bool) {
	table, found := classes[name]
	if !found || !table.Keyed() || table.TargetOnly && !table.sourceRuled() || len(table.CustomKeyColumns) != 0 {
		return "", "", false
	}
	if table.sourceRuled() {
		return name + "_row_security_key_check", sourceRuleKeyCheck(table), true
	}
	key := pgx.Identifier{table.KeyColumn()}.Sanitize()
	expression = key + " is not null and " + key + " <> ''"
	if classes.HoldsOwner(name) {
		owner, parties := pgx.Identifier{table.OwnerColumn()}.Sanitize(), pgx.Identifier{table.PartiesColumn()}.Sanitize()
		expression = "num_nonnulls(" + key + ", " + owner + ") = 1 and (" + key + " is null or (" + key + " <> '' and " + parties + " is null)) and (" + owner + " is null or (" + owner + " <> '' and " + parties + " is not null))"
	}
	if table.HasTargets() {
		target := pgx.Identifier{table.TargetColumn()}.Sanitize()
		if markers := table.ownMarkers(); len(markers) != 0 && !classes.HoldsOwner(name) {
			expression = "(" + expression + ") or " + table.holdsMarker(target, markers)
		}
		expression = "(" + expression + ") and " + target + " is not null and target_owner_required is not null and target_parties is not null"
		if table.EachTarget {
			expression += " and array_position(" + target + ", null) is null and not ('' = any(" + target + "))"
		}
	}
	if table.SourceRuleFor != "" {
		expression = "(" + expression + ") and not (" + classes.lacksSourceRule(name, bareColumn) + ")"
	}
	return name + "_row_security_key_check", expression, true
}

// RowSecurityExpectedKeys returns a SELECT of key_<column> values for the source row aliased t.
func RowSecurityExpectedKeys(classes RowSecurityList, table string) (string, error) {
	if entry, found := classes[table]; !found || !entry.Keyed() || len(entry.CustomKeyColumns) != 0 {
		return "", fmt.Errorf("row security: %q has no generic stored keys", table)
	}
	return classes.keysOfRow(table, false)
}

func (l RowSecurityList) keysOfRow(name string, copying bool) (string, error) {
	return l.keysOfRowFrom(name, copying, copying, true, false, nil)
}

func (t RowSecurityTable) sourceRuled() bool {
	return t.SourceRule && t.SourceRuleFor == "" && t.Class != RowSecurityServer
}

func documentRevisionSourceComplete(name string) string {
	document := "(exists (select from public.artifacts source where source.id = t.artifact_id and num_nonnulls(source.subject_project, source.owner) = 1) or (not exists (select from public.artifacts source where source.id = t.artifact_id) and " + documentRevisionRemovalSource() + "))"
	if name == "question_owner_revisions" {
		return "((t.issue_key is not null and exists (select from public.issues source where source.key = t.issue_key and source.project_key is not null)) or (t.issue_key is null and " + document + "))"
	}
	return document
}

func sourceRuleKeyCheck(table RowSecurityTable) string {
	target := pgx.Identifier{table.TargetColumn()}.Sanitize()
	return target + " is not null and array_position(" + target + ", null) is null and not ('' = any(" + target + "))" +
		" and target_owner_required is not null and target_parties is not null and source_rule_required is not null and words_unread is not null"
}

func bareColumn(column string) string { return column }
