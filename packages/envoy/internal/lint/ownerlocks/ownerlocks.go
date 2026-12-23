// Package ownerlocks holds two prohibitions over every statement of the module, each a lock of
// an owner table's row.
//
// The first is the room lock's rule (lockDocumentRoom, internal/dispatch/docs/persistence.go):
// no statement locks issues, artifacts, projects or asks at the update level, the strongest row
// lock. Under it a foreign key's key-share lock waits, and a durable writer holding the room lock
// then deadlocks against whoever holds the owner row.
//
// The second is the owner lock's (internal/dispatch/store/ownerlock.go): no statement takes a row
// lock of any level (update, no key update, share or key share) on issues, artifacts or projects
// outside the write-phase exceptions (OwnerRowLockSites). A writer serialises on its owner's
// advisory lock (store.LockOwner), which assigns no transaction id; a row lock does, so taking one
// in a transaction's read phase would hold that id across every read. An owner row locked by a
// writer that skips the advisory lock no longer excludes a reader that takes it. Asks are outside
// the second rule, which names issues, artifacts and projects alone.
//
// The rule reads each statement as package sqltext folds it, in every non-test file of the
// module: a lock clause spelled in a string literal, or in a chain of literals, constants and
// package-level variables, and, for an operand the fold cannot resolve, the literals within it,
// so strings.Join([]string{"for", "update"}, " ") beside an owner table is read. A keyword split
// mid-word inside an operand the fold cannot resolve never forms, and keeping such a site off a
// row lock is a review matter.
//
// The match is conservative, and the message prints the statement, because which row a lock
// clause takes is a property of the query around it. A clause is matched against the query level
// it locks (lockedLevel): inside parentheses, the closest group around it - a WITH query's body or
// a subquery, its own subqueries included - and outside every group, the whole statement. Postgres
// applies a clause to its own select's from, the subqueries and views there included, and never to
// a WITH query that select reads, so an owner table that only a sibling WITH query reads is
// outside the clause's level: internal/dispatch/embedqueue's claimOwedStatement, whose WITH query
// due locks owed rows at the update level while its WITH query item joins issues, is no offence. A
// lock clause with no `of` locks rows in every table of the from, so an owner table reached through
// a join is really locked. Three shapes can be reported without a real offence, each with its tell
// in the printed statement: a lock `of <alias>` where the alias names a table outside the rule and
// an owner table is merely joined beside it; a statement whose gap the literals of an unresolved
// operand filled with an owner table's name or a lock clause the query never assembles; and a
// clause outside every parenthesis, or in a statement whose parentheses or quotes do not pair up,
// with an owner table only in a WITH query, in a subquery of a condition or past the unpaired
// mark, whose tell is an owner table inside parentheses the clause stands outside of. The
// parentheses and quotes of a spliced literal count as the statement's own: where they pair up
// around a clause the query never puts in parentheses, they set the clause apart from the table,
// which is a review matter too.
package ownerlocks

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each statement that locks an owner table's row the rule refuses.
var Analyzer = &analysis.Analyzer{
	Name:     "ownerlocks",
	Doc:      "reports a statement of a non-test file that locks a row of issues, artifacts, projects or asks at the update level, or takes any row lock on issues, artifacts or projects outside OwnerRowLockSites",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// OwnerRowLockSites are the places allowed a row lock on an owner table, keyed by the file of the
// module that declares them, each named as sqltext names where a statement is: a function, a
// method as "Recv.Name", or a package-level value. They are the events' lockEventOwner, which
// takes the row at the no-key-update level when the transaction appends, under the owner's
// advisory lock it takes first.
var OwnerRowLockSites = map[string][]string{
	"internal/dispatch/events/broker.go": {"lockEventOwner"},
}

var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

var ownerRowTables = []string{"issues", "artifacts", "projects"}

var (
	updateClause   = regexp.MustCompile(`\bfor\s+update\b`)
	rowLockClause  = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b`)
	ownerLockTable = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
)

func run(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		seen := map[string]bool{}
		for _, statement := range file.Statements() {
			if !strings.Contains(statement.Text, "for ") {
				continue
			}
			offence := where(statement) + ": " + statement.Text
			if seen[offence] {
				continue
			}
			if locksTableAtItsLevel(statement.Text, updateClause, ownerLockTable) {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s locks a row of %s at the update level, which the room lock's rule refuses: %q. "+
					"Take a weaker level, unless the transaction deletes the row or changes a key column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom",
					place(statement), strings.Join(ownerLockTables, ", "), statement.Text)
				continue
			}
			if locksTableAtItsLevel(statement.Text, rowLockClause, ownerRowTable) && !ownerRowLockSite(site.Path, statement) {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner): %q. "+
					"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
					place(statement), strings.Join(ownerRowTables, ", "), statement.Text)
			}
		}
	}
	return nil, nil
}

func locksTableAtItsLevel(statement string, clause, table *regexp.Regexp) bool {
	clauses := clause.FindAllStringIndex(statement, -1)
	if clauses == nil {
		return false
	}
	groups, paired := sqlGroups(statement)
	for _, at := range clauses {
		if table.MatchString(lockedLevel(statement, groups, paired, at[0])) {
			return true
		}
	}
	return false
}

func lockedLevel(statement string, groups [][2]int, paired bool, at int) string {
	if !paired {
		return statement
	}
	level, innermost := statement, -1
	for _, group := range groups {
		if group[0] < at && at < group[1] && group[0] > innermost {
			level, innermost = statement[group[0]:group[1]+1], group[0]
		}
	}
	return level
}

func sqlGroups(statement string) ([][2]int, bool) {
	var groups [][2]int
	var open []int
	var quote byte
	for at := range len(statement) {
		mark := statement[at]
		switch {
		case quote != 0:
			if mark == quote {
				quote = 0
			}
		case mark == '\'' || mark == '"':
			quote = mark
		case mark == '(':
			open = append(open, at)
		case mark == ')':
			if len(open) == 0 {
				return nil, false
			}
			groups = append(groups, [2]int{open[len(open)-1], at})
			open = open[:len(open)-1]
		}
	}
	return groups, quote == 0 && len(open) == 0
}

func ownerRowLockSite(path string, statement sqltext.Statement) bool {
	for file, sites := range OwnerRowLockSites {
		if !strings.HasSuffix("/"+path, "/"+file) {
			continue
		}
		if statement.Function != "" && slices.Contains(sites, statement.Function) ||
			statement.Value != "" && slices.Contains(sites, statement.Value) {
			return true
		}
	}
	return false
}

func where(statement sqltext.Statement) string {
	if statement.Function != "" {
		return statement.Function
	}
	return statement.Value
}

func place(statement sqltext.Statement) string {
	if name := where(statement); name != "" {
		return "the statement in " + name
	}
	return "the statement"
}
