package ownerlocks

import (
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "ownerlocks",
	Doc:      "reports a statement of a non-test file that locks a row of issues, artifacts, projects or asks at the update level, or takes any row lock on issues, artifacts or projects outside OwnerRowLockSites",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

// OwnerRowLockSites are the functions that may lock a row of issues, artifacts or projects. The two of
// coverage.go read issues and lock rows of embeddings alone.
var OwnerRowLockSites = map[string][]string{
	"internal/dispatch/embedqueue/coverage.go":         {"coverPass", "repairStaleIssues"},
	"internal/dispatch/events/broker.go":               {"lockEventOwner"},
	"internal/dispatch/store/issue_last_event_fill.go": {"writeIssueLastEventIDs"},
}

// generatedTriggers begins the path of each file of the generator that writes the SQL of triggers
// and of functions into migrations. Two of the files, row_security_copy_refresh.go and
// row_security_live_fill.go, also send SQL from Go, and take their locks through the lock-wait
// helpers.
const generatedTriggers = "internal/dispatch/store/row_security_"

var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

var ownerRowTables = []string{"issues", "artifacts", "projects"}

var (
	updateClause   = regexp.MustCompile(`\bfor\s+update\b`)
	rowLockClause  = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b`)
	ownerLockTable = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
)

// Excluded names each package, with the packages under it, whose statements the rule does not
// read, with the reason. Nor does it read the files that write trigger text for a migration
// (store's row_security_*.go), since the server never sends that text.
var Excluded = map[string]string{
	report.ModulePath + "/internal/lint": "the code-rule analyzers hold the statements their rules are about as data, such as " +
		"lockwaits.Exemptions' row locks, and send no statement to Postgres",
}

func excluded(path string) bool {
	for prefix := range Excluded {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	if excluded(strings.TrimSuffix(pass.Pkg.Path(), "_test")) {
		return nil, nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok || strings.HasPrefix(site.Path, generatedTriggers) {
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
			if updateClause.MatchString(statement.Text) && ownerLockTable.MatchString(statement.Text) {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s locks a row of %s at the update level, which the room lock's rule refuses: %q. "+
					"Take a weaker level, unless the transaction deletes the row or changes a key column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom",
					place(statement), strings.Join(ownerLockTables, ", "), statement.Text)
				continue
			}
			if rowLockClause.MatchString(statement.Text) && ownerRowTable.MatchString(statement.Text) && !ownerRowLockSite(site.Path, statement) {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner; store.writeIssueLastEventIDs): %q. "+
					"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
					place(statement), strings.Join(ownerRowTables, ", "), statement.Text)
			}
		}
	}
	return nil, nil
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
