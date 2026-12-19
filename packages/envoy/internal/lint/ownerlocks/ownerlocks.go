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
// outside the owner-row locks the owner lock's own code takes (OwnerRowLockSites). A writer
// serialises on its owner's advisory lock (store.LockOwner), which assigns no transaction id; a
// row lock does, so one taken in a transaction's read phase would hold that id across everything
// the read phase does, and an owner row locked by a writer that skips the advisory lock no longer
// excludes the read phase of one that takes it. Asks are outside the second rule, which names
// issues, artifacts and projects alone.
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
// advisory lock it takes first; the store's four owner lock levels, the package-level variables
// ownerLockExclusive, ownerLockShared and ownerLockTry, whose row locks are the statements the
// owner lock runs right after its advisory lock, before the read it guards, while its fleet read
// answers that a process of an earlier build is live (store.lockOwnerRows), and
// ownerLockSharedTry, whose share lock that skips a locked row a held transaction's owner call
// runs the same way on the rows of the owners it holds shared, trying them without waiting
// (store.tryOwnerRows); and an issue create's share lock of its parent's row
// (server.createIssueFrom, the create both versions run). That one runs only with the
// parent-status rule on, in the create's write phase, after the update of the project's
// next_number gave the transaction its id, as the statement just before the issue's insert. It
// orders the create against a close of that parent: a close whose update ran first makes it wait
// and read `done`, and a create whose share lock ran first makes the close's update wait, and the
// close's second read then sees the new child. It takes no lock in the read phase and replaces no
// advisory lock. Every other declaration and function of ownerlock.go is under the rule.
var OwnerRowLockSites = map[string][]string{
	"internal/dispatch/api/issue_create.go": {"server.createIssueFrom"},
	"internal/dispatch/events/broker.go":    {"lockEventOwner"},
	"internal/dispatch/store/ownerlock.go":  {"ownerLockExclusive", "ownerLockShared", "ownerLockTry", "ownerLockSharedTry"},
}

// ownerLockTables are the tables the room lock's rule covers: the two owner rows of a document,
// the project they belong to, and asks, a foreign-key parent a settlement holds across the room
// lock.
var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

// ownerRowTables are the tables whose rows are owners (store.LockOwner): an issue, a document no
// issue owns, a project.
var ownerRowTables = []string{"issues", "artifacts", "projects"}

// The clauses and tables the rules read, their words apart by \s+ so this source folds to no
// lock clause of its own.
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
		// One statement written twice where it is declared (a constant's name and its value)
		// is one offence, reported where it is first found.
		seen := map[string]bool{}
		for _, statement := range file.Statements() {
			// Both lock clauses open with "for" and a space, the fold's one space between words.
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
				report.Reportf(pass, statement.Expr.Pos(), "%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner; store.ownerLockExclusive, ownerLockShared, ownerLockTry and ownerLockSharedTry; api's server.createIssueFrom): %q. "+
					"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
					place(statement), strings.Join(ownerRowTables, ", "), statement.Text)
			}
		}
	}
	return nil, nil
}

// locksTableAtItsLevel reports whether a lock clause of statement that clause matches has a table
// that table matches in the query level it locks (lockedLevel).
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

// lockedLevel is the text of statement a lock clause at offset at is matched against. A clause
// locks rows of its own select's from: each table there, and each table of a subquery or a view
// there, but no table of a WITH query the select reads, which locks rows only by a clause of its
// own. So a clause inside parentheses - a WITH query's body, a subquery - is matched against the
// closest group around it, the groups nested in it included, which holds the whole of its select.
// A clause outside every group is matched against the whole statement, its WITH queries and the
// subqueries of its conditions included, which is wider than the rows it locks; so is any clause of
// a statement whose parentheses or quotes do not pair up (sqlGroups), as a splice of an unresolved
// operand's literals can leave them.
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

// sqlGroups returns the span of each parenthesised group of statement, the offsets of its "(" and
// its ")", and whether the statement's parentheses and quotes pair up. A parenthesis inside a
// quoted literal or identifier is no group's; a quote doubled inside a literal, which escapes it,
// closes the literal and opens it again, which leaves the pairing as it was.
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

// ownerRowLockSite is whether statement, in the file at path within the module, is in a function
// or a package-level value OwnerRowLockSites allows. An entry names a file by the end of its
// path.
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

// where is the function or the package-level value statement is declared in, or "".
func where(statement sqltext.Statement) string {
	if statement.Function != "" {
		return statement.Function
	}
	return statement.Value
}

// place names where statement is, as a message opens with it.
func place(statement sqltext.Statement) string {
	if name := where(statement); name != "" {
		return "the statement in " + name
	}
	return "the statement"
}
