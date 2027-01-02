package main

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	dumpStarts = "-- PostgreSQL database dump"
	dumpStops  = "-- PostgreSQL database dump complete"
)

var writtenAnew = regexp.MustCompile(`(?i)^(?:set\s+local\s+check_function_bodies|update)\b`)

func copiedStatements(baseline string, opened []string) []string {
	var outside strings.Builder
	dumped := false
	for line := range strings.Lines(baseline) {
		switch strings.TrimRight(line, "\r\n") {
		case dumpStarts:
			dumped = true
		case dumpStops:
			dumped = false
		default:
			if !dumped {
				outside.WriteString(line)
			}
		}
	}
	return slices.DeleteFunc(pgmigrate.Statements(outside.String()), func(statement string) bool {
		return writtenAnew.MatchString(statement) || rightsShow(rightOf(statement), opened)
	})
}

func rightOf(statement string) *pg_query.GrantStmt {
	if !dumpedRight.MatchString(strings.ToUpper(statement)) {
		return nil
	}
	parsed, err := pgquery.Parse(statement)
	if err != nil {
		return nil
	}
	return parsed.Stmts[0].Stmt.GetGrantStmt()
}

func rightsShow(s *pg_query.GrantStmt, opened []string) bool {
	switch {
	case s == nil || s.Targtype != pg_query.GrantTargetType_ACL_TARGET_OBJECT:
		return false
	case s.IsGrant:
		return true
	case s.Objtype == pg_query.ObjectType_OBJECT_FUNCTION:
		return !slices.ContainsFunc(s.Grantees, func(grantee *pg_query.Node) bool { return !isPublic(grantee) })
	case s.Objtype == pg_query.ObjectType_OBJECT_TABLE || s.Objtype == pg_query.ObjectType_OBJECT_SEQUENCE:
		return !s.GrantOption && !slices.ContainsFunc(s.Objects, func(object *pg_query.Node) bool {
			relation := object.GetRangeVar()
			return relation.GetSchemaname() != "" && relation.GetSchemaname() != "public" || slices.Contains(runnerTables, relation.GetRelname())
		}) && !slices.ContainsFunc(s.Grantees, func(grantee *pg_query.Node) bool {
			return !isPublic(grantee) && !slices.Contains(opened, grantee.GetRoleSpec().GetRolename())
		})
	}
	return false
}

func checkRepeats(log io.Writer, source []pgmigrate.Migration, baseline pgmigrate.Migration, lists declarations) []finding {
	older, ok := pgmigrate.NewestBaseline(source)
	if !ok {
		return nil
	}
	copied, held := copiedStatements(older.SQL, openedGrantees(baseline, lists.guards)), pgmigrate.Statements(baseline.SQL)
	_, _ = fmt.Fprintf(log, "coverage: asked for %d statements of %s\n", len(copied), older.Name)
	newer := filesBetween(source, older, baseline)
	var findings []finding
	for _, statement := range copied {
		if slices.Contains(held, statement) || slices.Contains(lists.retired, statement) {
			continue
		}
		if file := namesFunctionsOf(newer, rightOf(statement)); file != "" {
			_, _ = fmt.Fprintf(log, "prove: %s names the function of a REVOKE that %s holds and the new baseline does not: %s. This line is for the reviewer of the cut. Write it into %s now, because the commit of the cut takes that text\n",
				file, older.Name, strings.Join(strings.Fields(statement), " "), readsFile)
			continue
		}
		findings = append(findings, finding{"coverage", fmt.Sprintf("the baseline does not repeat a statement of %s, the newest baseline of the source commit. If a later migration dropped its object, add the whole statement to retired, in the lists shipped of %s: %s", older.Name, choicesPath, statement)})
	}
	return findings
}

func filesBetween(source []pgmigrate.Migration, older, baseline pgmigrate.Migration) []pgmigrate.Migration {
	return slices.DeleteFunc(slices.Clone(source), func(m pgmigrate.Migration) bool {
		return m.Baseline != nil || coversVersion(older, m.Version) || !coversVersion(baseline, m.Version)
	})
}

func namesFunctionsOf(files []pgmigrate.Migration, revoke *pg_query.GrantStmt) string {
	if revoke == nil || revoke.IsGrant || revoke.Objtype != pg_query.ObjectType_OBJECT_FUNCTION || revoke.Targtype != pg_query.GrantTargetType_ACL_TARGET_OBJECT {
		return ""
	}
	for _, m := range files {
		named := objectsNamedIn(pgmigrate.WithoutComments(m.SQL))
		if !slices.ContainsFunc(revoke.Objects, func(object *pg_query.Node) bool { return !named(object) }) {
			return m.Name
		}
	}
	return ""
}
