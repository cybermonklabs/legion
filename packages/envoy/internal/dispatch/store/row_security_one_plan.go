//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	planOnceSetting    = "set plan_cache_mode = force_generic_plan"
	searchIndexSetting = "set enable_seqscan = off"
)

// onePlanSettings has a function plan each statement once in a connection. PL/pgSQL plans it anew at each of its first five
// runs otherwise, which costs a save more than the statements themselves.
//
// PostgreSQL keeps the one plan until a table is analyzed. Made on a table of a few rows it would read the whole table, also
// when the table has grown, so the function also searches an index where there is one.
const onePlanSettings = " " + planOnceSetting + " " + searchIndexSetting

// plannedOnceBefore are the functions whose first file has them plan once already.
var plannedOnceBefore = []string{"comments_row_security_stamp()", "embeddings_row_security_stamp()", "events_row_security_stamp()"}

// droppedWhileServing are the stamps of the two tables that a running server drops once nothing reads them. No migration drops
// them, so a deployed database can lack a stamp that every fresh one has.
var droppedWhileServing = []string{"embedding_issue_sources_row_security_stamp()", "search_coverage_issues_row_security_stamp()"}

const onePlanHead = `-- 20261231060000_one_plan.up.sql: the functions that give a row its keys plan each statement once in a connection.
-- PL/pgSQL plans a statement anew at each of its first five runs, so a connection's first saves pay for it again and again.
-- PostgreSQL keeps the one plan until a table is analyzed. Made on a table of a few rows it would read the whole table, also
-- when the table has grown, so these functions search the index from the start (enable_seqscan).
-- The functions that pass keys on are not here: they write, and the triggers of others would run with these settings.
-- The stamps of going_plan_rows and search_text_versions_spec are not here either. Each looks up a whole key, and another
-- index serves only a part of it. While that part has about one row both cost the same, so the one plan can take that index
-- and keep it when the part has many rows.
-- This changes settings of functions. It changes no function's text and no trigger, and it locks no table.
`

const onePlanDownHead = `-- Takes the settings away. The stamps of comments, embeddings and events had the first one before and keep it.
`

// beforeOnePlan is the registry that renders the files older than 20261231060000_one_plan.
func beforeOnePlan(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	markOnePlan(classes, false)
	markPrimaryKeyRead(classes, false)
	return classes
}

func RowSecurityOnePlanSQL() (string, error) {
	return onePlanHead + onePlanStatements(func(string) string { return onePlanSettings }), nil
}

func RowSecurityOnePlanDownSQL() (string, error) {
	return onePlanDownHead + onePlanStatements(func(function string) string {
		if slices.Contains(plannedOnceBefore, function) {
			return " reset enable_seqscan"
		}
		return " reset plan_cache_mode reset enable_seqscan"
	}), nil
}

func onePlanStatements(change func(function string) string) string {
	var sql strings.Builder
	for _, function := range firstOnePlanFunctions {
		statement := "alter function public." + function + change(function) + ";\n"
		if slices.Contains(droppedWhileServing, function) {
			statement = "do $$ begin\n  if to_regprocedure('public." + function + "') is not null then\n    " + statement + "  end if;\nend $$;\n"
		}
		sql.WriteString(statement)
	}
	return sql.String()
}

const primaryKeyReadHead = `-- A stamp that joins a source by id alone reads it by id in its own statement after the existing conditional FOR KEY SHARE statement.
-- An update that keeps its parent can still read it without locking when the existing guard skips the lock.
-- A stamp that uses its only parent to get the project key can assign that key directly.
-- This migration replaces 72 function definitions and preserves their locks, lock order, trigger definitions, and settings.
`

const primaryKeyReadDownHead = `-- Restores the 72 previous function bodies with plan_cache_mode = force_generic_plan and enable_seqscan = off.
-- This drops no data and changes no trigger. It deletes its version row so the next upgrade applies the migration again.
`

const primaryKeyReadDownTail = "delete from public.schema_migrations where version = 20261231231143;\n"

func RowSecurityPrimaryKeyReadSQL() (string, error) {
	sql, err := primaryKeyReadStatements(false)
	if err != nil {
		return "", err
	}
	return primaryKeyReadHead + sql, nil
}

func RowSecurityPrimaryKeyReadDownSQL() (string, error) {
	sql, err := primaryKeyReadStatements(true)
	if err != nil {
		return "", err
	}
	return primaryKeyReadDownHead + sql + primaryKeyReadDownTail, nil
}

func primaryKeyReadStatements(down bool) (string, error) {
	tables := stampTables(firstOnePlanFunctions)
	classes, installedClasses := maps.Clone(RowSecurityClasses), contentInstalledRegistry()
	for _, name := range tables {
		installed, found := installedClasses[name]
		if !found {
			return "", fmt.Errorf("row security: no installed class for %s", name)
		}
		table := classes[name]
		table.OneArtifactSearch = installed.OneArtifactSearch
		classes[name] = table
	}
	const end = "\n$$;\n"
	var sql strings.Builder
	for _, name := range tables {
		before, err := classes.renderStampSQL(name, false)
		if err != nil {
			return "", err
		}
		after, err := classes.renderStampSQL(name, true)
		if err != nil {
			return "", err
		}
		if before == after {
			continue
		}
		if slices.Contains(droppedWhileServing, name+"_row_security_stamp()") {
			return "", fmt.Errorf("row security: cannot replace the stamp of %s because the server can drop its table", name)
		}
		beforeBody, beforeTail, beforeFound := strings.Cut(before, end)
		afterBody, afterTail, afterFound := strings.Cut(after, end)
		if !beforeFound || !afterFound {
			return "", fmt.Errorf("row security: no stamp function body for %s", name)
		}
		if beforeTail != afterTail {
			return "", fmt.Errorf("row security: primary-key read changes the statements after the stamp body for %s", name)
		}
		rendered := afterBody
		if down {
			rendered = beforeBody
		}
		sql.WriteString(rendered + end)
	}
	return sql.String(), nil
}
