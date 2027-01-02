//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const searchNothingPrivate = "(select not coalesce(public.dispatch_privacy_active(), true))"

func (v RowSecurityViewer) forFewRows() RowSecurityViewer {
	v.FewRows = true
	return v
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

func rowSecuritySQL(classes RowSecurityList, tables []string, stampedLater ...string) (rowSecurityStatements, error) {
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
			if !slices.Contains(stampedLater, name) && (len(table.Parents) != 0 || table.Owner != "" || table.Writer || table.Source || table.HasTargets()) {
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
		columns = append(columns, writerColumns...)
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

// RowSecurityContentSQL renders the functions and the triggers that fill the key columns.
func RowSecurityContentSQL() (string, error) {
	classes := contentFinalRegistry()
	statements, err := rowSecuritySQL(classes, contentSQLTables(), contentStampedLater...)
	if err != nil {
		return "", err
	}
	goingLocks, err := rowSecurityGoingLocks(classes)
	if err != nil {
		return "", err
	}
	writerKeys, err := writerKeysSQL(classes)
	if err != nil {
		return "", err
	}
	return writerKeys + statements.Stamps + goingLocks, nil
}

func dropStampSQL(name string) string {
	return fmt.Sprintf("drop trigger zz_row_security_stamp on public.%[1]s;\ndrop trigger zz_row_security_stamp_unfilled on public.%[1]s;\ndrop function public.%[1]s_row_security_stamp();\n", name)
}
