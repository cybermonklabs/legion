package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityColumn is one stored protection column and its PostgreSQL type.
type RowSecurityColumn struct {
	Name string
	Type string
}

// RowSecurityViewer names SQL expressions yielding projects, full membership, and person parties.
//
// AllPublic yields whether the reader is a full member while no project is private, who then reads each row that
// names a project. It asks the settings of a request, which every login may set for itself, so a rule for another
// login than the requests' leaves it empty.
//
// FewRows is set for a statement that finds its rows by their ids. It compares each with the list itself, since what
// PostgreSQL would make of the list to compare many rows would serve that one call.
//
// ClosedRepositories and HiddenNamedRepositories yield, as text[], the repositories that the source rule closes to this
// viewer and those that a project hidden from it names. A table that takes the source rule needs both.
//
// Anonymous excludes caller-owned search history, and each row that needs a repository list, without requiring owner-run
// helper privileges.
type RowSecurityViewer struct {
	Projects  string
	Open      string
	Parties   string
	Person    string
	Session   string
	AllPublic string
	FewRows   bool
	// Unfinished yields whether the reader reads a row that lacks a key which the key fill still owes it. Empty means every
	// full member, as Open says.
	Unfinished              string
	ClosedRepositories      string
	HiddenNamedRepositories string
	Anonymous               bool
}

var requestRowViewer = RowSecurityViewer{
	Projects:  "(select public.dispatch_viewer_projects())",
	Open:      "(select public.dispatch_viewer_open())",
	Parties:   "(select public.dispatch_viewer_parties())",
	AllPublic: "(select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))",

	ClosedRepositories:      "(select public." + viewerClosedRepositories + "())",
	HiddenNamedRepositories: "(select public." + viewerHiddenNamedRepositories + "())",
}

func (v RowSecurityViewer) forFewRows() RowSecurityViewer {
	v.FewRows = true
	return v
}

func (v RowSecurityViewer) whileAllPublic(column string) string {
	if v.AllPublic == "" {
		return ""
	}
	return "(" + column + " is not null and " + v.AllPublic + ") or "
}

func (v RowSecurityViewer) seesProject(key string) string {
	if v.FewRows {
		return v.whileAllPublic(key) + key + " = any((" + v.Projects + ")::text[])"
	}
	return v.whileAllPublic(key) + key + " in (select unnest((" + v.Projects + ")::text[]))"
}

func (v RowSecurityViewer) seesProjects(keys string) string {
	if v.FewRows {
		return v.whileAllPublic(keys) + keys + " <@ (" + v.Projects + ")::text[]"
	}
	return v.whileAllPublic(keys) + "((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest((" + v.Projects + ")::text[]) k) ?& " + keys +
		" and array_position(" + keys + ", null) is null)"
}

// RowSecurityColumns describes the stored protection columns from the canonical inventory.
func RowSecurityColumns(classes RowSecurityList, name string) []RowSecurityColumn {
	table := classes[name]
	if len(table.CustomKeyColumns) != 0 {
		return slices.Clone(table.CustomKeyColumns)
	}
	columns := classes.KeyColumns(name)
	result := make([]RowSecurityColumn, len(columns))
	for i, name := range columns {
		kind := "text"
		if name == table.PartiesColumn() || name == "target_project_keys" || name == "target_parties" {
			kind = "text[]"
		}
		if name == "target_owner_required" || name == "source_rule_required" || name == "words_unread" {
			kind = "boolean"
		}
		result[i] = RowSecurityColumn{Name: name, Type: kind}
	}
	return result
}

// RowSecurityPredicate renders the stored-key rule without parent lookups or per-row functions.
func RowSecurityPredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found {
		return "", fmt.Errorf("row security: unknown table %q", name)
	}
	if table.TargetOnly && !table.sourceRuled() {
		return "", fmt.Errorf("row security: %s has no installed home protection", name)
	}
	if len(table.CustomKeyColumns) != 0 && name != "search_records" && name != "search_opened_hits" {
		return "", fmt.Errorf("row security: %s has a specialized policy", name)
	}
	if viewer.Projects == "" || viewer.Open == "" || viewer.Parties == "" {
		return "", fmt.Errorf("row security: supply projects, full membership and person parties")
	}
	if name == "search_records" || name == "search_opened_hits" {
		return searchRecordPredicate(alias, viewer), nil
	}
	if table.Class == RowSecurityServer {
		return "false", nil
	}
	if table.Class == RowSecurityOpen {
		return "", fmt.Errorf("row security: nobody has judged whose rows %s holds", name)
	}
	if table.Class == RowSecurityNone {
		return "true", nil
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
	}
	if table.Class == RowSecurityBeside {
		return besidePredicate(name, alias, table.Beside, viewer), nil
	}
	if table.SourceRule && !viewer.Anonymous && (viewer.ClosedRepositories == "" || viewer.HiddenNamedRepositories == "") {
		return "", fmt.Errorf("row security: %s takes the source rule of its repository: supply the viewer's closed and hidden-named repositories", name)
	}
	if table.sourceRuled() {
		return sourceRulePredicate(table, name, column, viewer), nil
	}
	key := column(table.KeyColumn())
	home := viewer.seesProject(key)
	if classes.HoldsOwner(name) {
		owner, parties := column(table.OwnerColumn()), column(table.PartiesColumn())
		home += " or (" + key + " is null and ((" + viewer.Open + ") or (" + owner + " is not null and " + parties + " && (" + viewer.Parties + ")::text[])))"
	} else {
		home += " or (" + key + " is null and (" + viewer.Open + "))"
	}
	rule := "(" + home + ")"
	if table.NamedProjects != "" {
		rule += " and coalesce(" + ofRow(table.NamedProjects, column) + ", '{}') <@ (" + viewer.Projects + ")::text[]"
	}
	if !table.HasTargets() {
		return rule, nil
	}
	rule += " and " + rowSecurityTargetPredicate(table, column, viewer)
	if table.SourceRuleFor != "" {
		rule += " and " + sourceRulePredicate(table, name, column, viewer)
	}
	return rule, nil
}

// besidePredicate is whether the reader reads the row that a row of name is about. It asks with the reader's own rights, so
// the policy of beside.Table decides. A reader who sees every project also reads a row about one that is not stored.
func besidePredicate(name, alias string, beside RowSecurityParent, viewer RowSecurityViewer) string {
	// Inside the subquery a bare column would be the other row's.
	outer := cmp.Or(alias, name)
	column := func(column string) string { return pgx.Identifier{outer, column}.Sanitize() }
	everything := "(" + viewer.Open + ") and (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[]))"
	if viewer.AllPublic != "" {
		everything = viewer.AllPublic + " or " + everything
	}
	return "(" + everything + " or exists (select from public." + beside.Table + " p where " + ofRow(beside.On, column) + "))"
}

func rowSecurityTargetPredicate(table RowSecurityTable, column func(string) string, viewer RowSecurityViewer) string {
	target := column(table.TargetColumn())
	guard := target + " = '' or " + viewer.seesProject(target)
	if table.EachTarget {
		guard = viewer.seesProjects(target)
	}
	if table.EveryProjectReader {
		guard += " or ('" + EveryProjectTarget + "' = any(" + target + ") and (" + viewer.Open + ") and (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[])))"
	}
	owners := "not " + column("target_owner_required") + " or (" + viewer.Open + ") or " + column("target_parties") + " && (" + viewer.Parties + ")::text[]"
	return "((" + guard + ") or (" + target + " is null and (" + viewer.Open + "))) and ((" + owners + ") or (" + column("target_owner_required") + " is null and (" + viewer.Open + ")))"
}

// searchRecordPredicate is the rule of a stored search and of the hits opened from it. A search without a project filter can
// name items of every project that its maker saw. So it is for its maker and for a reader of every project, as each full
// member is while nothing is private. names_project says whether it had such a filter: a number that was looked up in one
// project is none, although that project stands in filter_project_keys.
func searchRecordPredicate(alias string, viewer RowSecurityViewer) string {
	if viewer.Anonymous {
		return "false"
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
	}
	person, session := viewer.Person, viewer.Session
	if person == "" {
		person = "null::text"
	}
	if session == "" {
		session = "null::text"
	}
	filter, truncated, maker, makerProject := column("filter_project_keys"), column("filter_projects_truncated"), column("maker_key"), column("maker_project_key")
	everyProject := "(select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[]))"
	own := maker + " = 'person:' || (" + person + ") or " + maker + " = 'session:' || (" + session + ")"
	return "case when " + filter + " is null or " + truncated + " is null or " + maker + " is null then (" + viewer.readsUnfinished() + ") else " +
		"(" + viewer.seesProjects(filter) + ") and (cardinality(" + filter + ") > 0 or (" + viewer.Open + ")) and (" + column("names_project") + " or " + own + " or " + everyProject + ") and (not " + truncated + " or " + everyProject + ") and " +
		"(case when (" + viewer.Open + ") then " + maker + " not like 'session:%' or " + makerProject + " is null or " + viewer.seesProject(makerProject) +
		" or " + maker + " = 'session:' || (" + session + ") or " + makerProject + " = '" + EveryProjectTarget + "' and " + everyProject + " else " +
		own + " end) end"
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

type rowSecurityStatements struct {
	Columns map[string]string
	Stamps  string
	Grants  string
}

func rowSecuritySQL(classes RowSecurityList, tables []string) (rowSecurityStatements, error) {
	names := slices.Clone(tables)
	slices.Sort(names)
	names = slices.Compact(names)
	result := rowSecurityStatements{Columns: map[string]string{}}
	var stamps, triggers, grants strings.Builder
	appendTriggers := func(rendered string) {
		body, installed, found := strings.Cut(rendered, "\ncreate or replace trigger ")
		stamps.WriteString(body)
		if found {
			stamps.WriteByte('\n')
			triggers.WriteString("create or replace trigger " + installed)
		}
	}
	for _, name := range names {
		table, found := classes[name]
		if !found {
			return result, fmt.Errorf("row security: unknown table %q", name)
		}
		if len(table.CustomKeyColumns) != 0 {
			return result, fmt.Errorf("row security: %s has a specialized stamper", name)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		if table.Keyed() && !table.View && table.PartitionOf == "" {
			var additions, readable []string
			for _, column := range rowSecurityStoredColumns(classes, name) {
				quoted := pgx.Identifier{column.Name}.Sanitize()
				additions = append(additions, "add column if not exists "+quoted+" "+column.Type)
				readable = append(readable, quoted)
			}
			result.Columns[name] = fmt.Sprintf("alter table %s %s;\n", relation, strings.Join(additions, ", "))
			fmt.Fprintf(&grants, "    grant select (%s) on %s to dispatch_reader;\n", strings.Join(readable, ", "), relation)
			if !table.stampedLater && (len(table.Parents) != 0 || table.Owner != "" || table.Writer || table.Source || table.HasTargets()) {
				stamp, err := classes.stampSQL(name)
				if err != nil {
					return result, err
				}
				appendTriggers(stamp)
			}
		}
	}
	stamps.WriteString(classes.commentWatermarkSQL(names))
	active := activePropagationTables(classes)
	for _, parent := range slices.Sorted(maps.Keys(classes)) {
		propagate, err := classes.propagateSQL(parent, active)
		if err != nil {
			return result, err
		}
		appendTriggers(propagate)
	}
	result.Stamps = stamps.String() + triggers.String()
	result.Grants = readerColumnGrantsSQL(grants.String())
	return result, nil
}

func rowSecurityStoredColumns(classes RowSecurityList, name string) []RowSecurityColumn {
	table := classes[name]
	columns := RowSecurityColumns(classes, name)
	if table.HasTargets() {
		columns = append(columns, RowSecurityColumn{"copied_project_keys", "text[]"},
			RowSecurityColumn{"copied_owner_required", "boolean"}, RowSecurityColumn{"copied_parties", "text[]"})
	}
	if table.Writer && !table.TargetOnly {
		columns = append(columns, RowSecurityColumn{"writer_project", "text"}, RowSecurityColumn{"writer_person", "text"},
			RowSecurityColumn{"writer_recorded", "boolean"}, RowSecurityColumn{"writer_decides", "boolean"},
			RowSecurityColumn{"writer_project_known", "boolean"}, RowSecurityColumn{"writer_origin", "text"},
			RowSecurityColumn{"recipient_project", "text"})
		if table.Recipient != "" {
			columns = append(columns, recipientDecisionColumns...)
		}
	}
	return columns
}

func readerColumnGrantsSQL(grants string) string {
	if grants == "" {
		return ""
	}
	return "do $$\nbegin\n  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then\n" +
		grants + "  end if;\nend\n$$;\n"
}

// RowSecurityMigration is one generated, transactional schema change.
type RowSecurityMigration struct {
	Name string
	Up   string
	Down string
}

var contentStampedLater = append(slices.Clone(retainedDocumentRevisionTables), "issue_sessions", "search_coverage_issues")

func dropStampSQL(name string) string {
	return fmt.Sprintf("drop trigger zz_row_security_stamp on public.%[1]s;\ndrop trigger zz_row_security_stamp_unfilled on public.%[1]s;\ndrop function public.%[1]s_row_security_stamp();\n", name)
}

var contentStampsAlone = tableStage{
	Step: "content_row_security", First: "20261229080212", Wait: "1500ms",
	About: "The stored keys of %s are stamped from here on. One table alone can wait for its writers.",
}

// RowSecurityContentMigrations renders the functions and the triggers that fill the key columns, in that order.
func RowSecurityContentMigrations() ([]RowSecurityMigration, error) {
	classes := contentSQLRegistry()
	for _, name := range contentStampedLater {
		table := classes[name]
		table.stampedLater = true
		classes[name] = table
	}
	statements, err := rowSecuritySQL(classes, contentSQLTables())
	if err != nil {
		return nil, err
	}
	goingLocks, err := rowSecurityGoingLocks(classes, false)
	if err != nil {
		return nil, err
	}
	writerKeys, err := writerKeysSQL(classes)
	if err != nil {
		return nil, err
	}
	functions, triggers, alone := contentStamps(statements.Stamps + goingLocks)
	stamps, err := classes.tableMigrations(contentStampsAlone, alone)
	if err != nil {
		return nil, err
	}
	return append([]RowSecurityMigration{
		{Name: "20261229080205_content_writer_keys", Up: writerKeys},
		{Name: "20261229080210_content_row_security_functions", Up: functions},
		{Name: "20261229080211_content_row_security", Up: triggers},
	}, stamps...), nil
}

const (
	contentFunctionsHeader = "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n"
	contentStampsHeader    = "-- Stored content keys are stamped and propagated only after all protection columns exist.\nset local lock_timeout = '500ms';\n"
)

var contentReplacedFunctions = []string{"comment_list_marks_guard", "comment_side_table_watermark", "comment_watermarks_guard", "comments_watermark"}

var contentStampedAlone = []string{
	"doc_updates", "document_block_versions", "embedding_window_states", "embeddings", "events", "search_items", "write_suggestions",
}

func contentStamps(sql string) (functions, triggers string, alone map[string]string) {
	var installed strings.Builder
	alone = map[string]string{}
	sql = installedTrigger.ReplaceAllStringFunc(sql, func(trigger string) string {
		if table := installedTrigger.FindStringSubmatch(trigger)[1]; slices.Contains(contentStampedAlone, table) {
			alone[table] += trigger
		} else {
			installed.WriteString(trigger)
		}
		return ""
	})
	added, rest := functionsAhead(sql, contentReplacedFunctions)
	return contentFunctionsHeader + added, triggersAtOnce(contentStampsHeader + rest + installed.String()), alone
}
