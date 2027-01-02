//go:build testhooks

package store

import (
	"cmp"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	readLoginPolicyName = "dispatch_read_login"

	readRulesOn  = "dispatch_read_rules_on"
	readClosedOn = "dispatch_read_closed_on"
)

// publicProjects are the projects that the read login may see. What its rules ask about a row stands in functions that run
// with the rights of the login, under its own rules. A rule that named their tables itself would lock each of them while
// its migration stops the reads of a busy table.
const publicProjects = "((select public.dispatch_read_public_projects())::text[])"

// readLoginPolicy is the read login's policy on a table, and none for a table that holds nothing of a project, a person
// or an agent.
//
// PostgreSQL answers the two functions whose names end in planned while it plans, because they are declared immutable.
// While the rules are off, the columns of the row then leave the plan, so a count of the table still reads an index alone.
// While they are on, a closed table is refused before PostgreSQL looks at a row: an error that came from a row would tell
// whether a hidden one has a certain key. Each policy asks again when the statement runs, so a plan from before the rules
// were on shows no hidden row.
func (l RowSecurityList) readLoginPolicy(name string) (policy RowSecurityPolicy, ruled bool, err error) {
	table := l[name]
	if table.View || table.Class == RowSecurityNone {
		return RowSecurityPolicy{}, false, nil
	}
	root := cmp.Or(table.PartitionOf, name)
	policy = RowSecurityPolicy{Name: readLoginPolicyName, Command: "SELECT", Roles: []string{readRole, LimitedReaderRole}}
	if function := readLoginTables[root]; function != "" {
		asked := fmt.Sprintf("(%s, %t)", QuoteLiteral(root), function == readClosedOn)
		policy.Using = "public.dispatch_reads_table_planned" + asked + " and (select public.dispatch_reads_table" + asked + ")"
		return policy, true, nil
	}
	if !l.judgedByKeys(root) {
		return RowSecurityPolicy{}, false, fmt.Errorf("read login: no stored key judges the rows of %s, so name it in readLoginTables", name)
	}
	predicate, err := l.readLoginPredicate(root)
	if err != nil {
		return RowSecurityPolicy{}, false, err
	}
	policy.Using = "(select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and " + predicate + ")"
	return policy, true, nil
}

func (l RowSecurityList) judgedByKeys(name string) bool {
	table := l[name]
	return table.installed() && !table.TargetOnly && len(table.CustomKeyColumns) == 0
}

// readLoginPredicate is what the read login may read of a table while its rules are on. Every login may set the settings
// of a request for itself, so the rule asks for none of them.
func (l RowSecurityList) readLoginPredicate(name string) (string, error) {
	column := func(column string) string { return pgx.Identifier{name, column}.Sanitize() }
	if name == "projects" {
		return column("visibility") + " = 'public'", nil
	}
	table := l[name]
	predicate, err := RowSecurityPredicate(l, name, name, RowSecurityViewer{
		Projects: "(select public.dispatch_read_public_projects())", Open: "false", Parties: "array[]::text[]", Anonymous: true,
	})
	if err != nil {
		return "", fmt.Errorf("read login: %w", err)
	}
	if table.SourceRuleFor != "" {
		predicate += " and (not (" + ofRow(table.SourceRuleFor, column) + ") or " + column("source_rule_required") + " is false and " + column("words_unread") + " is false)"
	}
	if name == "events" {
		predicate += " and " + column("type") + " <> 'merge_bot.group_recorded'"
	}
	return predicate + readLoginKeyRule(name, column) + readLoginNodeRule(name, column) +
		readLoginAgentRule(name, column) + readLoginPostRule(name, column), nil
}

// readLoginPolicySQL renders the read login's policy on a table for the migration that makes the table or changes its
// rule.
func (l RowSecurityList) readLoginPolicySQL(name string) (string, error) {
	policy, ruled, err := l.readLoginPolicy(name)
	if err != nil || !ruled {
		return "", err
	}
	return policy.createSQL(pgx.Identifier{"public", name}.Sanitize()), nil
}
