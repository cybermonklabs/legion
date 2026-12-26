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
	guard := target + " = '' or " + target + " = any((" + viewer.Projects + ")::text[])"
	if table.EachTarget {
		guard = target + " <@ (" + viewer.Projects + ")::text[]"
	}
	owners := "not " + column("target_owner_required") + " or (" + viewer.Open + ") or " + column("target_parties") + " && (" + viewer.Parties + ")::text[]"
	return "(" + home + ") and ((" + guard + ") or (" + target + " is null and (" + viewer.Open + "))) and ((" + owners + ") or (" + column("target_owner_required") + " is null and (" + viewer.Open + ")))", nil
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
	if !found || !table.Keyed() || len(table.CustomKeyColumns) != 0 {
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

// RowSecuritySQL renders fixed migration SQL for stamping, propagation, request policies and named read-role grants.
// It executes no SQL and installs no constraint or foreign key on unfilled rows.
func RowSecuritySQL(classes RowSecurityList, tables []string) (string, error) {
	names := slices.Clone(tables)
	slices.Sort(names)
	names = slices.Compact(names)
	var sql strings.Builder
	for _, name := range names {
		table, found := classes[name]
		if !found {
			return "", fmt.Errorf("row security: unknown table %q", name)
		}
		if len(table.CustomKeyColumns) != 0 {
			return "", fmt.Errorf("row security: %s has a specialized stamper", name)
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		if table.View {
			fmt.Fprintf(&sql, "alter view %s set (security_invoker = true);\n", relation)
			continue
		}
		if table.Keyed() && table.PartitionOf == "" {
			for _, column := range RowSecurityColumns(classes, name) {
				columnName := pgx.Identifier{column.Name}.Sanitize()
				fmt.Fprintf(&sql, "alter table %s add column if not exists %s %s;\n", relation, columnName, column.Type)
			}
			if table.HasTargets() {
				fmt.Fprintf(&sql, "alter table %s add column if not exists copied_project_keys text[], add column if not exists copied_owner_required boolean, add column if not exists copied_parties text[];\n", relation)
			}
			if table.Writer {
				fmt.Fprintf(&sql, "alter table %s add column if not exists writer_project text, add column if not exists writer_person text, add column if not exists writer_recorded boolean, add column if not exists writer_decides boolean, add column if not exists writer_project_known boolean, add column if not exists writer_origin text, add column if not exists recipient_project text;\n", relation)
			}
			if table.Reader {
				fmt.Fprintf(&sql, "alter table %s add column if not exists copied_reader_people text[];\n", relation)
			}
			if len(table.Parents) != 0 || table.Owner != "" || table.Writer || table.Source || table.HasTargets() || table.Reader {
				stamp, err := classes.stampSQL(name)
				if err != nil {
					return "", err
				}
				sql.WriteString(stamp)
			}
		}
		predicate, err := RowSecurityPredicate(classes, name, "", RowSecurityViewer{
			Projects: "(select public.dispatch_viewer_projects())",
			Open:     "(select public.dispatch_viewer_open())",
			Parties:  "(select public.dispatch_viewer_parties())",
		})
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sql, "alter table only %s enable row level security;\n", relation)
		fmt.Fprintf(&sql, "create policy %s on %s to dispatch_app using (%s) with check (%s);\n", RowSecurityPolicyName, relation, predicate, predicate)
		fmt.Fprintf(&sql, "create policy dispatch_other_roles on %s using (not (select public.dispatch_request_role()));\n", relation)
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
	}
	sql.WriteString(classes.commentWatermarkSQL(names))
	active := make([]string, 0, len(classes))
	for name, table := range classes {
		if !table.Unkeyed && (table.Surface == "" || table.Activated) && table.Keyed() && !table.View && table.PartitionOf == "" && len(table.CustomKeyColumns) == 0 {
			active = append(active, name)
		}
	}
	for _, parent := range slices.Sorted(maps.Keys(classes)) {
		propagate, err := classes.propagateSQL(parent, active)
		if err != nil {
			return "", err
		}
		sql.WriteString(propagate)
	}
	readerGrants, err := RowSecurityReaderGrantsSQL(classes, names)
	if err != nil {
		return "", err
	}
	sql.WriteString(readerGrants)
	return sql.String(), nil
}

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
		for index, column := range RowSecurityColumns(classes, name) {
			if index != 0 {
				grants.WriteString(", ")
			}
			grants.WriteString(pgx.Identifier{column.Name}.Sanitize())
		}
		if table.HasTargets() {
			grants.WriteString(", copied_project_keys, copied_owner_required, copied_parties")
		}
		if table.Writer {
			grants.WriteString(", writer_project, writer_person, writer_recorded, writer_decides, writer_project_known, writer_origin, recipient_project")
		}
		if table.Reader {
			grants.WriteString(", copied_reader_people")
		}
		fmt.Fprintf(&grants, ") on %s to dispatch_reader;\n", relation)
	}
	if grants.Len() == 0 {
		return "", nil
	}
	return "do $$\nbegin\n  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then\n" +
		grants.String() + "  end if;\nend\n$$;\n", nil
}
