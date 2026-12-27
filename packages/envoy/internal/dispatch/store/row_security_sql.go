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
	// Anonymous excludes caller-owned search history without requiring owner-run helper privileges.
	Anonymous bool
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
		if name == "target_owner_required" {
			kind = "boolean"
		}
		result[i] = RowSecurityColumn{Name: name, Type: kind}
	}
	return result
}

// RowSecurityReadRestrictionChanged renders changes to stored reader and copied-owner restrictions.
func RowSecurityReadRestrictionChanged(table RowSecurityTable) string {
	var changes []string
	if table.Reader {
		changes = append(changes, "old.reader_person is distinct from new.reader_person")
	}
	if table.HasTargets() {
		changes = append(changes, "old.copied_owner_required is distinct from new.copied_owner_required")
	}
	return strings.Join(changes, " or ")
}

// RowSecurityPredicate renders the stored-key rule without parent lookups or per-row functions.
func RowSecurityPredicate(classes RowSecurityList, name, alias string, viewer RowSecurityViewer) (string, error) {
	table, found := classes[name]
	if !found {
		return "", fmt.Errorf("row security: unknown table %q", name)
	}
	if table.TargetOnly {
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
	key := column(table.KeyColumn())
	home := key + " = any((" + viewer.Projects + ")::text[])"
	if classes.HoldsOwner(name) {
		owner, parties := column("owner"), column(table.PartiesColumn())
		home += " or (" + key + " is null and ((" + viewer.Open + ") or (" + owner + " is not null and " + parties + " && (" + viewer.Parties + ")::text[])))"
	} else {
		home += " or (" + key + " is null and (" + viewer.Open + "))"
	}
	if table.Reader {
		home = "(" + home + ") and (" + column("reader_person") + " is null or ('person:' || " + column("reader_person") + ") = any((" + viewer.Parties + ")::text[]))"
	}
	if !table.HasTargets() {
		return "(" + home + ")", nil
	}
	target := column(table.TargetColumn())
	if name == "search_term_queue" && table.Class == RowSecurityLink && table.EachTarget && table.Reader {
		home = "(" + home + ") and (" + key + " is not null or " + column("owner") + " is not null) and " +
			target + " is not null and " + column("target_owner_required") + " is not null and " + column("target_parties") + " is not null"
	}
	return "(" + home + ") and " + rowSecurityTargetPredicate(target, table.EachTarget, column, viewer), nil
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
	return rowSecurityTargetPredicate(column(table.TargetColumn()), table.EachTarget, column, viewer), nil
}

func rowSecurityTargetPredicate(target string, eachTarget bool, column func(string) string, viewer RowSecurityViewer) string {
	guard := target + " = '' or " + target + " = any((" + viewer.Projects + ")::text[])"
	if eachTarget {
		guard = target + " <@ (" + viewer.Projects + ")::text[]"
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
		filter + " <@ (" + viewer.Projects + ")::text[] and (cardinality(" + filter + ") > 0 or (" + viewer.Open + ")) and (not " + truncated + " or (select public.dispatch_projects_cover_all((" + viewer.Projects + ")::text[]))) and " +
		"(case when (" + viewer.Open + ") then " + maker + " not like 'session:%' or " + makerProject + " is null or " + makerProject + " = any((" + viewer.Projects + ")::text[]) else " +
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
	if !found || !table.Keyed() || table.TargetOnly || len(table.CustomKeyColumns) != 0 {
		return "", "", false
	}
	key := pgx.Identifier{table.KeyColumn()}.Sanitize()
	expression = key + " is not null and " + key + " <> ''"
	if classes.HoldsOwner(name) {
		parties := pgx.Identifier{table.PartiesColumn()}.Sanitize()
		expression = "num_nonnulls(" + key + ", owner) = 1 and (" + key + " is null or (" + key + " <> '' and " + parties + " is null)) and (owner is null or (owner <> '' and " + parties + " is not null))"
	}
	if table.HasTargets() {
		target := pgx.Identifier{table.TargetColumn()}.Sanitize()
		expression = "(" + expression + ") and " + target + " is not null and target_owner_required is not null and target_parties is not null"
		if table.EachTarget {
			expression += " and array_position(" + target + ", null) is null and not ('' = any(" + target + "))"
		}
	}
	if known := liveRowSecuritySourcesKnown(name, table, ""); known != "" {
		expression = "(" + expression + ") and " + known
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

// RowSecurityWriterSource returns whether no parent places t and its recorded writer's project expression.
func RowSecurityWriterSource(classes RowSecurityList, name string) (writerDecides, authorProject string, err error) {
	table, found := classes[name]
	if !found || !table.Writer {
		return "", "", fmt.Errorf("row security: %q has no writing credential", name)
	}
	var parents []string
	for _, parent := range table.Parents {
		parents = append(parents, "not exists (select from public."+parent.Table+" p where "+parent.On+")")
	}
	writerDecides = "true"
	if len(parents) != 0 {
		writerDecides = strings.Join(parents, " and ")
	}
	return writerDecides, "(select writer.project_key from " + classes.writerKeys(name) + " writer)", nil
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
			if len(table.Parents) != 0 || table.Owner != "" || table.Writer || table.Source || table.HasTargets() || table.Reader {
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
	var active []string
	for name, table := range classes {
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			active = append(active, name)
		}
	}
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
	if table.Reader {
		columns = append(columns, RowSecurityColumn{"copied_reader_people", "text[]"})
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
	if table.TargetOnly {
		return "", nil
	}
	relation := pgx.Identifier{"public", name}.Sanitize()
	if table.View {
		return fmt.Sprintf("alter view %s set (security_invoker = true);\n", relation), nil
	}
	predicate, err := RowSecurityPredicate(classes, name, "", RowSecurityViewer{
		Projects: "(select public.dispatch_viewer_projects())",
		Open:     "(select public.dispatch_viewer_open())",
		Parties:  "(select public.dispatch_viewer_parties())",
	})
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", relation)
	fmt.Fprintf(&sql, "create policy %s on %s to dispatch_app using (%s) with check (%s);\n", RowSecurityPolicyName, relation, predicate, predicate)
	if predicate == "false" {
		fmt.Fprintf(&sql, "revoke select, insert, update, delete on %s from dispatch_app;\n", relation)
	}
	fmt.Fprintf(&sql, "create policy dispatch_other_roles on %s using (not (select public.dispatch_request_role()));\n", relation)
	if policy, evidence := goingEvidenceReadPolicy(name); evidence {
		fmt.Fprintf(&sql, "create policy %s on %s as restrictive for SELECT to dispatch_app using (%s);\n", policy.Name, relation, policy.Using)
		reader := goingEvidenceReaderPolicy(name)
		fmt.Fprintf(&sql, "create policy %s on %s as restrictive for SELECT using (%s);\n", reader.Name, relation, reader.Using)
	}
	if policy, marks := ownAgentMarkReadPolicy(name); marks {
		fmt.Fprintf(&sql, "create policy %s on %s for SELECT to dispatch_app using (%s);\n", policy.Name, relation, policy.Using)
	}
	if name == "search_items" {
		source, err := RowSecuritySourcePredicate(classes, name, "s", RowSecurityViewer{
			Projects: "(select public.dispatch_viewer_projects())",
			Open:     "(select public.dispatch_viewer_open())",
			Parties:  "(select public.dispatch_viewer_parties())",
		})
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sql, "create or replace function public.dispatch_search_items_policy() returns text language sql immutable set search_path = pg_catalog, public, pg_temp as $policy$ select %s::text $policy$;\nrevoke all on function public.dispatch_search_items_policy() from public;\ngrant execute on function public.dispatch_search_items_policy() to dispatch_app;\n", "'"+strings.ReplaceAll(source, "'", "''")+"'")
	}
	if table.Retirable {
		if table.PartitionOf == "" {
			return "", fmt.Errorf("row security: retirable table %s has no parent", name)
		}
		return fmt.Sprintf("do $retention$\nbegin\n  perform 'public.%s'::regclass;\n  if to_regclass('public.%s') is not null then\n    execute $policy$%s$policy$;\n  end if;\nend $retention$;\n", table.PartitionOf, name, sql.String()), nil
	}
	return sql.String(), nil
}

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
	return fmt.Sprintf("do $partition$\nbegin\n  if (select relrowsecurity from pg_catalog.pg_class where oid = 'public.%s'::regclass) then\n    execute $policy$%s$policy$;\n  end if;\nend $partition$;\n", parent, policy), nil
}

var contentIsolatedTables = []string{
	"artifact_versions", "artifacts", "ask_block_texts", "ask_blocks", "asks",
	"comment_block_texts", "comment_blocks", "comments", "components", "document_block_texts",
	"document_blocks", "document_search", "embeddings", "events", "issue_component_members",
	"issue_components", "issue_links", "message_blocks", "messages", "projects",
}

var contentWriterColumns = map[string][]RowSecurityColumn{
	"asks":               {{"previous_project_key", "text"}, {"previous_parties", "text[]"}},
	"comment_deliveries": {{"error_author", "jsonb"}},
	"comments":           {{"previous_project_key", "text"}, {"previous_parties", "text[]"}},
	"message_deliveries": {{"error_author", "jsonb"}},
	"messages":           {{"previous_project_key", "text"}, {"previous_parties", "text[]"}},
	"request_keys":       {{"source_relation", "text"}, {"source_id", "text"}},
	"session_titles":     {{"writer_actor", "jsonb"}},
	"write_suggestions":  {{"suggested_project_key", "text"}},
}

// RowSecurityMigration is one generated, transactional schema change.
type RowSecurityMigration struct {
	Name string
	Up   string
}

func contentColumnMigrationName(index int, table string) string {
	return fmt.Sprintf("202612251924%02d_content_columns_%s", index+1, table)
}

func contentPolicyMigrationName(index int, table string) string {
	second := 13 + index
	if second >= 17 {
		second++
	}
	return fmt.Sprintf("202612251936%02d_content_policy_%s", second, table)
}

func contentRowSecurityLockTable(name string) (string, bool) {
	for index, table := range contentIsolatedTables {
		if name == contentColumnMigrationName(index, table)+".up.sql" ||
			name == contentPolicyMigrationName(index, table)+".up.sql" {
			return table, true
		}
	}
	return "", false
}

// RowSecurityContentMigrations renders columns before stampers and isolates each busy table's policies.
func RowSecurityContentMigrations() ([]RowSecurityMigration, error) {
	classes := beforeSessionTuples(contentSQLRegistry())
	statements, err := rowSecuritySQL(classes, contentSQLTables())
	if err != nil {
		return nil, err
	}
	goingLocks, err := rowSecurityGoingLocksSQL(classes)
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
	var migrations []RowSecurityMigration
	add := func(name, header, sql string) {
		migrations = append(migrations, RowSecurityMigration{Name: name,
			Up: "-- " + header + "\nset local lock_timeout = '500ms';\n" + sql})
	}
	isolated := func(parts map[string]string, column bool) {
		for index, table := range contentIsolatedTables {
			sql, found := parts[table]
			if !found {
				continue
			}
			name := contentPolicyMigrationName(index, table)
			header := "Stored-key policies restrict " + table + " without locking another existing table."
			if column {
				name = contentColumnMigrationName(index, table)
				header = "Nullable protection columns on " + table + " preserve older writers before stampers are installed."
			}
			add(name, header, sql)
			delete(parts, table)
		}
	}
	isolated(statements.Columns, true)
	var remaining strings.Builder
	for _, table := range slices.Sorted(maps.Keys(statements.Columns)) {
		remaining.WriteString(statements.Columns[table])
	}
	add("20261225192430_content_columns_other", "Nullable protection columns precede every content stamper.", remaining.String())
	migrations = append(migrations, RowSecurityMigration{Name: "20261225193554_content_writer_keys", Up: writerKeys},
		RowSecurityMigration{Name: "20261225193612_content_row_security", Up: contentStampsHeader + statements.Stamps + goingLocks})
	isolated(statements.Policies, false)
	remaining.Reset()
	for _, table := range slices.Sorted(maps.Keys(statements.Policies)) {
		remaining.WriteString(statements.Policies[table])
	}
	add("20261225193640_content_policy_other", "Stored-key policies restrict content while preserving non-request logins.", remaining.String())
	var grants strings.Builder
	for _, table := range slices.Sorted(maps.Keys(contentWriterColumns)) {
		var columns []string
		for _, column := range contentWriterColumns[table] {
			columns = append(columns, pgx.Identifier{column.Name}.Sanitize())
		}
		fmt.Fprintf(&grants, "    grant select (%s) on public.%s to dispatch_reader;\n", strings.Join(columns, ", "), table)
	}
	add("20261225193641_content_reader_columns", "Named operator grants follow the policies that protect their rows.",
		statements.Grants+readerColumnGrantsSQL(grants.String()))
	slices.SortFunc(migrations, func(left, right RowSecurityMigration) int { return strings.Compare(left.Name, right.Name) })
	return migrations, nil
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

const contentStampsHeader = "-- Stored content keys are stamped and propagated only after all protection columns exist.\nset local lock_timeout = '500ms';\n"

// RowSecurityReaderGrantsSQL grants the stored protection columns to an existing read role without changing row policies.
func RowSecurityReaderGrantsSQL(classes RowSecurityList, tables []string) (string, error) {
	names := slices.Clone(tables)
	slices.Sort(names)
	names = slices.Compact(names)
	var grants strings.Builder
	for _, name := range names {
		table, found := classes[name]
		if !found {
			return "", fmt.Errorf("row security: unknown table %q", name)
		}
		if len(table.CustomKeyColumns) != 0 {
			return "", fmt.Errorf("row security: %s has a specialized stamper", name)
		}
		if table.View || !table.Keyed() || table.PartitionOf != "" {
			continue
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		grants.WriteString("    grant select (")
		for index, column := range rowSecurityStoredColumns(classes, name) {
			if index != 0 {
				grants.WriteString(", ")
			}
			grants.WriteString(pgx.Identifier{column.Name}.Sanitize())
		}
		fmt.Fprintf(&grants, ") on %s to dispatch_reader;\n", relation)
	}
	if grants.Len() == 0 {
		return "", nil
	}
	return "do $$\nbegin\n  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then\n" +
		grants.String() + "  end if;\nend\n$$;\n", nil
}
