package ownerlocks

import (
	"go/ast"
	"go/constant"
	"go/types"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/analysis"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "ownerlocks",
	Doc:      "reports a statement of a non-test file that locks a row of issues, artifacts, projects or asks at the update level, or takes any row lock on issues, artifacts or projects outside OwnerRowLockSites",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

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

// Excluded names each package, with the packages under it, whose statements the rule does not
// read, with the reason.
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
			update := updateClause.MatchString(statement.Text) && ownerLockTable.MatchString(statement.Text)
			row := rowLockClause.MatchString(statement.Text) && ownerRowTable.MatchString(statement.Text)
			if !update && !row {
				continue
			}
			if text, complete := constantStatement(pass, statement); complete {
				if parsedUpdate, parsedRow, known := selectOwnerLocks(text); known {
					update, row = parsedUpdate, parsedRow
				}
			}
			if update {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s locks a row of %s at the update level, which the room lock's rule refuses: %q. "+
					"Take a weaker level, unless the transaction deletes the row or changes a key column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom",
					place(statement), strings.Join(ownerLockTables, ", "), statement.Text)
				continue
			}
			if row && !ownerRowLockSite(site.Path, statement) {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner): %q. "+
					"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
					place(statement), strings.Join(ownerRowTables, ", "), statement.Text)
			}
		}
	}
	return nil, nil
}

func constantStatement(pass *analysis.Pass, statement sqltext.Statement) (string, bool) {
	if text, ok := astread.StringValue(pass, statement.Expr); ok {
		return text, true
	}
	if name, ok := statement.Expr.(*ast.Ident); ok {
		if object, ok := pass.TypesInfo.ObjectOf(name).(*types.Const); ok && object.Val().Kind() == constant.String {
			return constant.StringVal(object.Val()), true
		}
	}
	return "", false
}

func selectOwnerLocks(sql string) (update, row, known bool) {
	if strings.ContainsAny(sql, "%\x00") {
		return false, false, false
	}
	defer func() {
		if recover() != nil {
			known = false
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil || len(tree.GetStmts()) == 0 {
		return false, false, false
	}
	for _, statement := range tree.GetStmts() {
		if statement.GetStmt().GetSelectStmt() == nil {
			return false, false, false
		}
	}
	known = visitOwnerLocks(tree.ProtoReflect(), 0, &update, &row)
	return update, row, known
}

const maxLockDepth = 128

func visitOwnerLocks(message protoreflect.Message, depth int, update, row *bool) bool {
	if depth > maxLockDepth {
		return false
	}
	switch node := message.Interface().(type) {
	case *pg_query.SelectStmt:
		if node.GetWithClause() != nil || node.GetIntoClause() != nil || node.GetOp() != pg_query.SetOperation_SETOP_NONE {
			return false
		}
		if !selectLockTargets(node, depth, update, row) {
			return false
		}
	case *pg_query.RangeSubselect:
		return false
	}
	known := true
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for i := range list.Len() {
				if !visitOwnerLocks(list.Get(i).Message(), depth+1, update, row) {
					known = false
					break
				}
			}
		default:
			known = visitOwnerLocks(value.Message(), depth+1, update, row)
		}
		return known
	})
	return known
}

func selectLockTargets(selected *pg_query.SelectStmt, depth int, update, row *bool) bool {
	if len(selected.GetLockingClause()) == 0 {
		return true
	}
	relations := map[string]string{}
	for _, from := range selected.GetFromClause() {
		if !addLockRelations(from, depth+1, relations) {
			return false
		}
	}
	for _, clause := range selected.GetLockingClause() {
		lock := clause.GetLockingClause()
		switch lock.GetStrength() {
		case pg_query.LockClauseStrength_LCS_FORUPDATE,
			pg_query.LockClauseStrength_LCS_FORNOKEYUPDATE,
			pg_query.LockClauseStrength_LCS_FORSHARE,
			pg_query.LockClauseStrength_LCS_FORKEYSHARE:
		default:
			return false
		}
		if len(lock.GetLockedRels()) == 0 {
			for _, table := range relations {
				*update = *update || lock.GetStrength() == pg_query.LockClauseStrength_LCS_FORUPDATE && slices.Contains(ownerLockTables, table)
				*row = *row || slices.Contains(ownerRowTables, table)
			}
			continue
		}
		for _, target := range lock.GetLockedRels() {
			relation := target.GetRangeVar()
			if relation == nil || relation.GetSchemaname() != "" || relation.GetCatalogname() != "" {
				return false
			}
			table, resolved := relations[relation.GetRelname()]
			if !resolved {
				return false
			}
			*update = *update || lock.GetStrength() == pg_query.LockClauseStrength_LCS_FORUPDATE && slices.Contains(ownerLockTables, table)
			*row = *row || slices.Contains(ownerRowTables, table)
		}
	}
	return true
}

func addLockRelations(node *pg_query.Node, depth int, relations map[string]string) bool {
	if depth > maxLockDepth {
		return false
	}
	if relation := node.GetRangeVar(); relation != nil {
		alias := relation.GetRelname()
		if relation.GetAlias() != nil {
			alias = relation.GetAlias().GetAliasname()
		}
		if alias == "" || relation.GetRelname() == "" {
			return false
		}
		if _, duplicate := relations[alias]; duplicate {
			return false
		}
		relations[alias] = strings.ToLower(relation.GetRelname())
		return true
	}
	if join := node.GetJoinExpr(); join != nil && join.GetAlias() == nil && join.GetJoinUsingAlias() == nil {
		return addLockRelations(join.GetLarg(), depth+1, relations) && addLockRelations(join.GetRarg(), depth+1, relations)
	}
	return false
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
