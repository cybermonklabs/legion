// Package api holds the statements that lock an owner table's row, each refused or allowed.
package api

import (
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

// handoffIssue is the plant: an issue's row locked at the update level in a handoff's read.
func handoffIssue(query func(string, ...any)) {
	query(`select key from issues where key = $1 for update`) // want `^ownerlocks: the statement in handoffIssue locks a row of issues, artifacts, projects, asks at the update level, which the room lock's rule refuses: "select key from issues where key = \$1 for update"`
}

// lockIssue is one statement declared as a constant: its name and its value fold to the same
// statement, which is one offence, reported at the name.
const lockIssue = "select key from issues where key = $1 for update" // want `^ownerlocks: the statement in lockIssue locks a row of`

// issuesHead is a statement's head another statement is built on.
const issuesHead = "select key from issues where key = $1"

func shapes(query func(string, ...any)) {
	query("select id from asks where id = $1 for update")                               // want `^ownerlocks: the statement in shapes locks a row of`
	query("select id from asks where id = $1 for share")                                // allowed: asks are outside the owner-row rule
	query("select id from artifacts where id = $1 for key share")                       // want `^ownerlocks: the statement in shapes takes a row lock on issues, artifacts, projects outside the owner lock's own owner-row locks`
	query("select key from projects where key = $1 FOR NO KEY\n\tUPDATE")               // want `^ownerlocks: the statement in shapes takes a row lock on`
	query(issuesHead + " for no key update")                                            // want `^ownerlocks: the statement in shapes takes a row lock on`
	query("select id from artifacts a join " + docs.Projects + " p on true for share")  // want `^ownerlocks: the statement in shapes takes a row lock on`
	query("select id from message_deliveries where id = $1 for update")                 // allowed: no owner table
	query("select key from issues where key = $1")                                      // allowed: no row lock
	query("select key from issues " + strings.Join([]string{"for", "update"}, " "))     // want `^ownerlocks: the statement in shapes locks a row of`
	query("select key from projects for" + strings.Join([]string{"update"}, ""))        // want `^ownerlocks: the statement in shapes locks a row of`
	query("select key from issues " + strings.Join([]string{"for", "update"}, " "))     // allowed: the same statement in the same function is one offence, reported once above
	query("select key from issues " + strings.Repeat("for up", 1) + "date")             // allowed: a keyword split mid-word inside an unresolved operand never forms
	query("select id from artifacts where id = $1 for update")                          // want `^ownerlocks: the statement in shapes locks a row of`
	query("select d.id from message_deliveries d join issues i on true for share of d") // want `^ownerlocks: the statement in shapes takes a row lock on .*: "select d\.id from message_deliveries d join issues i on true for share of d"\.`
	query("select id from " + pick("issues", "notes") + " where id = $1 for share")     // want `^ownerlocks: the statement in shapes takes a row lock on`
}

// pick is an operand the fold cannot resolve: the literals within it fill its gap.
func pick(table, other string) string { return other }

// rowLock is the rule's own pattern, its words apart by \s+.
var rowLock = regexp.MustCompile(`\bfor\s+(?:update|share)\b.*\bissues\b`) // allowed: the pattern folds to no lock clause
