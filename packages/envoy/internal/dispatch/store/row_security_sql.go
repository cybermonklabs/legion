package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// RowSecurityPolicyName is the request policy installed by RowSecuritySQL.
const RowSecurityPolicyName = "dispatch_row_security"

// RowSecurityColumn is one stored protection column and its PostgreSQL type.
type RowSecurityColumn struct {
	Name string
	Type string
}

// RowSecurityViewer names SQL expressions yielding projects, full membership, and person parties.
type RowSecurityViewer struct {
	Projects string
	Open     string
	Parties  string
	Person   string
	Session  string
	// AllPublic yields whether the reader is a full member while no project is private, who then reads each row that
	// names a project. It asks the settings of a request, which every login may set for itself, so a rule for another
	// login than the requests' leaves it empty.
	AllPublic string
	// FewRows is set for a statement that finds its rows by their ids. It compares each with the list itself, since what
	// PostgreSQL would make of the list to compare many rows would serve that one call.
	FewRows bool
	// ClosedRepositories and HiddenNamedRepositories yield, as text[], the repositories that the source rule closes to
	// this viewer and those that a project hidden from it names. A table that takes the source rule needs both.
	ClosedRepositories, HiddenNamedRepositories string
	// Marks yields, as text[], the marks of undecided sessions that this viewer passes (SessionUseViewerMarksSQL). Only the
	// list of second projects is compared with them. An empty one passes none, so the writer of a marked row misses it too.
	Marks string
	// Anonymous excludes caller-owned search history, and each row that needs a repository list, without requiring
	// owner-run helper privileges.
	Anonymous bool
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

// seesProject is whether the reader sees the project of a row. PostgreSQL makes a hash table of the subquery, and would
// compare a row with each entry of an array. The cast lets a caller give a bare parameter, whose type unnest cannot tell.
func (v RowSecurityViewer) seesProject(key string) string {
	if v.FewRows {
		return v.whileAllPublic(key) + key + " = any((" + v.Projects + ")::text[])"
	}
	return v.whileAllPublic(key) + key + " in (select unnest((" + v.Projects + ")::text[]))"
}

// seesProjects is whether the reader sees every project that a row lists. A null in the list stands for a project that
// is not known, and ?& passes over it. The subquery names no column of the row, or the policy of a partitioned table
// could not be copied onto a partition.
func (v RowSecurityViewer) seesProjects(keys string) string {
	if v.FewRows {
		return v.whileAllPublic(keys) + keys + " <@ (" + v.Projects + ")::text[]"
	}
	return v.whileAllPublic(keys) + "((select coalesce(jsonb_object_agg(k, 1), '{}') from unnest((" + v.Projects + ")::text[]) k) ?& " + keys +
		" and array_position(" + keys + ", null) is null)"
}

// seesDecidedProjects is seesProjects for a list that can hold marks of undecided sessions. A reader passes the marks of
// its own entries, and a reader of every project passes each mark, but no other reserved key. An anonymous viewer calls no
// helper, so it passes no mark.
func (v RowSecurityViewer) seesDecidedProjects(keys string) string {
	projects, marks := "("+v.Projects+")::text[]", v.Marks
	if marks == "" {
		marks = "'{}'"
	}
	marks = "(" + marks + ")::text[]"
	var listed, everyListed string
	if v.FewRows {
		listed = keys + " <@ (" + projects + " || " + marks + ")"
		everyListed = "('" + EveryProjectTarget + "' = any(" + projects + ") and public.session_use_unmarked(" + keys + ") <@ " + projects + ")"
	} else {
		held := func(keys string) string {
			return "(select coalesce(jsonb_object_agg(k, 1), '{}') from unnest(" + keys + ") k)"
		}
		listed = "(" + held(projects+" || "+marks) + " ?& " + keys + " and array_position(" + keys + ", null) is null)"
		everyListed = "((select '" + EveryProjectTarget + "' = any(" + projects + ")) and " + held(projects) +
			" ?& public.session_use_unmarked(" + keys + ") and array_position(" + keys + ", null) is null)"
	}
	if v.Anonymous {
		return v.whileAllPublic(keys) + listed
	}
	return v.whileAllPublic(keys) + listed + " or " + everyListed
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
	if table.Class == RowSecurityNone {
		return "true", nil
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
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
		owner, parties := column("owner"), column(table.PartiesColumn())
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

// RowSecurityTargetPredicate renders only installed stored-target protection, without home or reader checks.
func RowSecurityTargetPredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found {
		return "", fmt.Errorf("row security: unknown table %q", name)
	}
	if len(table.CustomKeyColumns) != 0 {
		return "", fmt.Errorf("row security: %s has a specialized policy", name)
	}
	if !table.installed() || !table.HasTargets() {
		return "", fmt.Errorf("row security: %s has no installed target protection", name)
	}
	if viewer.Projects == "" || viewer.Open == "" || viewer.Parties == "" {
		return "", fmt.Errorf("row security: supply projects, full membership and person parties")
	}
	column := func(name string) string {
		if alias == "" {
			return pgx.Identifier{name}.Sanitize()
		}
		return pgx.Identifier{alias, name}.Sanitize()
	}
	return rowSecurityTargetPredicate(table, column, viewer), nil
}

func rowSecurityTargetPredicate(table RowSecurityTable, column func(string) string, viewer RowSecurityViewer) string {
	target := column(table.TargetColumn())
	guard := target + " = '' or " + viewer.seesProject(target)
	if table.EachTarget {
		if guard = viewer.seesProjects(target); table.Undecided {
			guard = viewer.seesDecidedProjects(target)
		}
	}
	if table.EveryProjectReader {
		guard += " or ('" + EveryProjectTarget + "' = any(" + target + ") and (" + viewer.Open + ") and (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[])))"
	}
	owners := "not " + column("target_owner_required") + " or (" + viewer.Open + ") or " + column("target_parties") + " && (" + viewer.Parties + ")::text[]"
	return "((" + guard + ") or (" + target + " is null and (" + viewer.Open + "))) and ((" + owners + ") or (" + column("target_owner_required") + " is null and (" + viewer.Open + ")))"
}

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
	return "case when " + filter + " is null or " + truncated + " is null or " + maker + " is null then (" + viewer.Open + ") else " +
		"(" + viewer.seesProjects(filter) + ") and (cardinality(" + filter + ") > 0 or (" + viewer.Open + ")) and (not " + truncated + " or (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[]))) and " +
		"(case when (" + viewer.Open + ") then " + maker + " not like 'session:%' or " + makerProject + " is null or " + viewer.seesProject(makerProject) + " else " +
		maker + " = 'person:' || (" + person + ") or " + maker + " = 'session:' || (" + session + ") end) end"
}

// RowSecuritySearchPoliciesSQL renders fixed policies for the specialized search record tables.
func RowSecuritySearchPoliciesSQL() (string, error) {
	var sql strings.Builder
	for _, name := range []string{"search_records", "search_opened_hits"} {
		metadata := searchRecordMetadata(RowSecurityClasses, name)
		relation := pgx.Identifier{"public", name}.Sanitize()
		fmt.Fprintf(&sql, "alter table %s enable row level security;\n", relation)
		for _, policy := range metadata.Policies {
			roles := make([]string, len(policy.Roles))
			for i, role := range policy.Roles {
				roles[i] = pgx.Identifier{role}.Sanitize()
			}
			fmt.Fprintf(&sql, "create policy %s on %s for %s to %s", pgx.Identifier{policy.Name}.Sanitize(), relation, policy.Command, strings.Join(roles, ", "))
			if policy.Using != "" {
				fmt.Fprintf(&sql, " using (%s)", policy.Using)
			}
			if policy.WithCheck != "" {
				fmt.Fprintf(&sql, " with check (%s)", policy.WithCheck)
			}
			sql.WriteString(";\n")
		}
	}
	return sql.String(), nil
}

// RowSecuritySourcePredicate applies a server cache's stored source rule without exposing its identity rows.
func RowSecuritySourcePredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found || !table.Source {
		return "", fmt.Errorf("row security: %q has no stored source rule", name)
	}
	copy := maps.Clone(classes)
	table.Class, table.Source = RowSecurityLink, false
	copy[name] = table
	return RowSecurityPredicate(copy, name, alias, viewer)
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
		parties := pgx.Identifier{table.PartiesColumn()}.Sanitize()
		expression = "num_nonnulls(" + key + ", owner) = 1 and (" + key + " is null or (" + key + " <> '' and " + parties + " is null)) and (owner is null or (owner <> '' and " + parties + " is not null))"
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
	if known := liveRowSecuritySourcesKnown(name, table, ""); known != "" {
		expression = "(" + expression + ") and " + known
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
	Columns  map[string]string
	Stamps   string
	Policies map[string]string
	Grants   string
}

func rowSecuritySQL(classes RowSecurityList, tables []string) (rowSecurityStatements, error) {
	names := slices.Clone(tables)
	slices.Sort(names)
	names = slices.Compact(names)
	result := rowSecurityStatements{Columns: map[string]string{}, Policies: map[string]string{}}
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
		policy, err := rowSecurityPolicySQL(classes, name)
		if err != nil {
			return result, err
		}
		result.Policies[name] = policy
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

func rowSecurityPolicySQL(classes RowSecurityList, name string) (string, error) {
	table := classes[name]
	if table.TargetOnly && !table.sourceRuled() {
		return "", nil
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	if table.View {
		return fmt.Sprintf("alter view %s set (security_invoker = true);\n", relation), nil
	}
	policies, err := rowSecurityPolicies(classes, name)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", relation)
	for _, policy := range policies {
		sql.WriteString(policy.createSQL(relation))
	}
	if policies[0].Using == "false" {
		fmt.Fprintf(&sql, "revoke select, insert, update, delete on %s from dispatch_app;\n", relation)
	}
	if name == "search_items" {
		policy, err := searchItemsPolicySQL(classes)
		if err != nil {
			return "", err
		}
		sql.WriteString(policy)
	}
	if table.Retirable {
		if table.PartitionOf == "" {
			return "", fmt.Errorf("row security: retirable table %s has no parent", name)
		}
		return fmt.Sprintf("do $retention$\nbegin\n  perform 'public.%s'::regclass;\n  if to_regclass('public.%s') is not null then\n    execute $policy$%s$policy$;\n  end if;\nend $retention$;\n", table.PartitionOf, name, sql.String()), nil
	}
	return sql.String(), nil
}

func searchItemsPolicySQL(classes RowSecurityList) (string, error) {
	source, err := RowSecuritySourcePredicate(classes, "search_items", "s", requestRowViewer)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("create or replace function public.dispatch_search_items_policy() returns text language sql immutable set search_path = pg_catalog, public, pg_temp as $policy$ select %s::text $policy$;\nrevoke all on function public.dispatch_search_items_policy() from public;\ngrant execute on function public.dispatch_search_items_policy() to dispatch_app;\n", "'"+strings.ReplaceAll(source, "'", "''")+"'"), nil
}

// rowSecurityPartitionSQL protects a partition that a server makes. The policy's text takes its rights from RequestRole
// alone, and the run of migrations that would make the rights of OpenRole equal is over.
func rowSecurityPartitionSQL(classes RowSecurityList, parent, name string) (string, error) {
	table, found := classes[parent]
	if !found {
		return "", fmt.Errorf("row security: unknown partitioned table %q", parent)
	}
	partitions := maps.Clone(classes)
	table.PartitionOf = parent
	partitions[name] = table
	policy, err := rowSecurityPolicySQL(partitions, name)
	if err != nil {
		return "", err
	}
	if table.Class == RowSecurityServer {
		policy += fmt.Sprintf("revoke all on %s from %s;\n", pgx.Identifier{"public", name}.Sanitize(), OpenRole)
	}
	return fmt.Sprintf("do $partition$\nbegin\n  if (select relrowsecurity from pg_catalog.pg_class where oid = 'public.%s'::regclass) then\n    execute $policy$%s$policy$;\n  end if;\nend $partition$;\n", parent, policy), nil
}

var contentWriterColumns = map[string][]RowSecurityColumn{
	"comment_deliveries": {{"error_author", "jsonb"}},
	"message_deliveries": {{"error_author", "jsonb"}},
	"request_keys":       {{"source_relation", "text"}, {"source_id", "text"}},
	"session_titles":     {{"writer_actor", "jsonb"}},
	"write_suggestions":  {{"suggested_project_key", "text"}},
}

// RowSecurityMigration is one generated, transactional schema change.
type RowSecurityMigration struct {
	Name string
	Up   string
	Down string
}

// contentStampedLater are the tables whose stamp needs what a later migration makes, and which that migration stamps.
// Until then their rows get no keys, and the key fill finds them. It would pass over a row with the keys of an earlier
// stamp.
var contentStampedLater = append(slices.Clone(retainedDocumentRevisionTables), "issue_sessions", "search_coverage_issues")

func dropStampSQL(name string) string {
	return fmt.Sprintf("drop trigger zz_row_security_stamp on public.%[1]s;\ndrop trigger zz_row_security_stamp_unfilled on public.%[1]s;\ndrop function public.%[1]s_row_security_stamp();\n", name)
}

var (
	contentColumns = tableStage{
		Step: "content_columns", First: "20261225192500", Other: "20261225192430", Wait: "3s",
		About:      "Nullable protection columns on %s preserve older writers before stampers are installed.",
		AboutOther: "Nullable protection columns precede every content stamper.",
	}
	contentPolicies = tableStage{
		Step: "content_policy", First: "20261225193700", Other: "20261225193640", Wait: "3s",
		About:      "Stored-key policies restrict %s without locking another existing table.",
		AboutOther: "Stored-key policies restrict content while preserving non-request logins.",
	}
	contentStampsAlone = tableStage{
		Step: "content_row_security", First: "20261225193620", Wait: "1500ms",
		About: "The stored keys of %s are stamped from here on. One table alone can wait for its writers.",
	}
)

// RowSecurityContentMigrations renders the columns, the functions and triggers that fill them, the policies that read
// them, and the grants to named operators, in that order.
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
	// This stage has the same text on every branch. The joined stage installs the guarded form.
	goingLocks, err := rowSecurityGoingLocks(classes, false)
	if err != nil {
		return nil, err
	}
	writerKeys, err := writerKeysSQL(classes)
	if err != nil {
		return nil, err
	}
	for table, columns := range contentWriterColumns {
		for _, column := range columns {
			statements.Columns[table] += fmt.Sprintf("alter table public.%s add column %s %s;\n", table, column.Name, column.Type)
		}
	}
	columns, err := classes.tableMigrations(contentColumns, statements.Columns)
	if err != nil {
		return nil, err
	}
	policies, err := classes.tableMigrations(contentPolicies, statements.Policies)
	if err != nil {
		return nil, err
	}
	var grants strings.Builder
	for _, table := range slices.Sorted(maps.Keys(contentWriterColumns)) {
		var columns []string
		for _, column := range contentWriterColumns[table] {
			columns = append(columns, pgx.Identifier{column.Name}.Sanitize())
		}
		fmt.Fprintf(&grants, "    grant select (%s) on public.%s to dispatch_reader;\n", strings.Join(columns, ", "), table)
	}
	functions, triggers, alone := contentStamps(statements.Stamps + goingLocks)
	stamps, err := classes.tableMigrations(contentStampsAlone, alone)
	if err != nil {
		return nil, err
	}
	return slices.Concat(columns, []RowSecurityMigration{
		{Name: "20261225193554_content_writer_keys", Up: writerKeys},
		{Name: "20261225193611_content_row_security_functions", Up: functions},
		{Name: "20261225193612_content_row_security", Up: triggers},
	}, stamps, policies, []RowSecurityMigration{{Name: "20261225194000_content_reader_columns",
		Up: "-- Named operator grants follow the policies that protect their rows.\nset local lock_timeout = '500ms';\n" +
			statements.Grants + readerColumnGrantsSQL(grants.String())}}), nil
}

// RowSecuritySQL renders columns before triggers, then policies and named operator grants.
func RowSecuritySQL(classes RowSecurityList, tables []string) (string, error) {
	statements, err := rowSecuritySQL(classes, tables)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, name := range slices.Sorted(maps.Keys(statements.Columns)) {
		sql.WriteString(statements.Columns[name])
	}
	sql.WriteString(statements.Stamps)
	for _, name := range slices.Sorted(maps.Keys(statements.Policies)) {
		sql.WriteString(statements.Policies[name])
	}
	sql.WriteString(statements.Grants)
	return sql.String(), nil
}

const (
	contentFunctionsHeader = "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n"
	contentStampsHeader    = "-- Stored content keys are stamped and propagated only after all protection columns exist.\nset local lock_timeout = '500ms';\n"
)

// contentReplacedFunctions had triggers before the content stamps.
var contentReplacedFunctions = []string{"comment_list_marks_guard", "comment_side_table_watermark", "comment_watermarks_guard", "comments_watermark"}

// contentStampedAlone are the tables whose writers seldom leave them free at one moment, so that a lock on every table at
// once is refused again and again. Their triggers may come after those of a table that takes its keys from them: beside a
// parent without keys a stamp stores none, and the key fill, which starts after the last migration, fills both.
var contentStampedAlone = []string{
	"doc_updates", "document_block_versions", "embedding_window_states", "embeddings", "events", "search_items", "write_suggestions",
}

// contentStamps takes the triggers out before the split: a trigger stands behind its function, whose part would take it
// along. alone holds the triggers of each table of contentStampedAlone.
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
