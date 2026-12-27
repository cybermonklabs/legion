package ownerlocks

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/analysis"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
	"github.com/sjawhar/envoy/internal/lint/lockwaits"
)

var Analyzer = newAnalyzer(TriggerLocks)

func newAnalyzer(triggerLocks map[string]map[string][]string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "ownerlocks",
		Doc: "reports a statement of a non-test file that locks a row of issues, artifacts, projects or asks at the update level, or takes any row lock on issues, artifacts or projects outside OwnerRowLockSites, " +
			"but a lock of a trigger function that a migration installs that TriggerLocks names and a lock of a function that lockwaits.LockFunctions names, and an entry of TriggerLocks that names no lock",
		Requires: []*analysis.Analyzer{sqltext.Analyzer, lockwaits.TriggerTexts},
		Run:      func(pass *analysis.Pass) (any, error) { run(pass, triggerLocks); return nil, nil },
	}
}

// TriggerLocks names each lock of an owner's row in the text of a trigger function that Go writes
// for a migration to install, keyed by module-relative file and then by the function or
// package-level value that spells it. An entry names one lock, by a fragment of the SQL function's
// definition, or of the statement where the text is spliced into a function. A text whose table is
// a %s that its generator fills in counts as one of an owner's row.
//
// The rule refuses an entry whose text Go can send. It allows for key share, which a foreign key's
// check of the same parent takes too, and in a generated text only where the row is inserted, a
// column that names its source changed, it is replaced or it holds no keys yet. It allows for update
// only as the generated trigger's lock on the row that fired it (lockwaits.TriggerLock.UpgradeFault),
// after a test that a column of KeyColumns, or one that a join reads, changed. It allows a
// propagation's locks on the rows above and below that row (lockwaits.TriggerLock.PropagationFault)
// for an insert or the same change, each in its table's KeyOrder. Those locks, and the one of a read
// that locks its source rows, must be in the text of a trigger function and of no other function
// (lockwaits.Triggers.AssemblyFault). The rule does not read the order of one statement's locks
// against another's.
//
// In a text that is spliced into a function, dynamic SQL that names an owner's table and a write of one count as such a
// lock where the text takes any lock: a write locks its row, and the rule cannot read what dynamic SQL locks.
//
// A lock function that a migration installs needs no entry. The rule allows its key share forms
// (lockwaits.TriggerLock.LockFunctionFault) where Go cannot send the text and every function that it
// is in is one that lockwaits.LockFunctions names (lockwaits.Triggers.UnlistedFault).
var TriggerLocks = map[string]map[string][]string{
	"internal/dispatch/store/row_security_document_revisions.go": {
		"RowSecurityDocumentRevisionsSQL": {"function public.artifacts_question_revisions("},
		"documentRevisionBumpSQL": {
			"perform 1 from public.artifacts source where source.id = $1 for key share",
			"perform 1 from public.issues source where source.key = $1 for key share",
			"perform 1 from public.artifacts source where source.id = $2 for key share"},
		"documentRevisionMaintenanceSQL":       {"perform 1 from public.issues source where source.key = old.issue_key for key share"},
		"retainedArtifactQuestionRevisionsSQL": {"function public.artifacts_question_revisions("}},
	"internal/dispatch/store/row_security_issue_sessions.go": {
		"RowSecurityIssueSessionsSQL":     {"function public.recompute_issue_session(", "function public.events_issue_sessions_inserted("},
		"issueSessionsParentFunctionsSQL": {"function public.recompute_issue_session(", "function public.events_issue_sessions_inserted("}},
	"internal/dispatch/store/row_security_propagation.go": {
		"RowSecurityList.lockAbove":    {"perform 1 from public.%s p, (select (%s).*) t"},
		"RowSecurityList.lockBelow":    {"perform 1 from public.%s t, (select (%s).*) p"},
		"RowSecurityList.lockUpper":    {"perform 1 from (select t.* from public.%s t, (select (%s).*) p"},
		"RowSecurityList.propagateSQL": {"function public.%s_row_security_propagate("}},
	"internal/dispatch/store/row_security_stamp_sources.go": {
		"RowSecurityList.stampSourceReadSQL": {
			"perform 1 from public.%s p where %s order by %s for key share"}},
}

var OwnerRowLockSites = map[string][]string{
	"internal/dispatch/events/broker.go":               {"lockEventOwner"},
	"internal/dispatch/store/issue_last_event_fill.go": {"writeIssueLastEventIDs"},
}

var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

var ownerRowTables = []string{"issues", "artifacts", "projects"}

var (
	updateClause   = regexp.MustCompile(`\bfor\s+update\b`)
	rowLockClause  = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b`)
	ownerLockTable = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
	splicedText    = regexp.MustCompile(`^\s*(?:perform|if)\b`)
	hiddenRowLock  = regexp.MustCompile(`\bexecute\b[^;]*\b(?:` + strings.Join(ownerRowTables, "|") + `)\b` +
		`|\b(?:delete from|update) (?:only )?(?:public\.)?(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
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

type rule struct {
	pass     *analysis.Pass
	listed   map[string]map[string][]string
	folded   *sqltext.Result
	triggers *lockwaits.Triggers
	files    map[string]*ast.File
	named    map[entry]map[string]bool
	assigned map[types.Object]values
	passed   map[types.Object]values
	declared map[*types.Func]*ast.FuncDecl
}

type entry struct {
	file, location, fragment string
}

func run(pass *analysis.Pass, listed map[string]map[string][]string) {
	if excluded(strings.TrimSuffix(pass.Pkg.Path(), "_test")) {
		return
	}
	r := &rule{
		pass: pass, listed: listed, folded: pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		triggers: pass.ResultOf[lockwaits.TriggerTexts].(*lockwaits.Triggers),
		files:    map[string]*ast.File{}, named: map[entry]map[string]bool{},
	}
	statements := map[string][]sqltext.Statement{}
	for _, file := range r.folded.Files {
		if file.Test {
			continue
		}
		if site, ok := report.SiteOf(pass, file.Syntax.Package); ok {
			r.files[site.Path], statements[site.Path] = file.Syntax, file.Statements()
		}
	}
	for _, file := range slices.Sorted(maps.Keys(r.files)) {
		seen := map[string]bool{}
		for _, statement := range statements[file] {
			if !strings.Contains(statement.Text, "for ") {
				continue
			}
			text, _ := r.folded.Text(statement.Expr)
			locks := lockwaits.TriggerLocks(text)
			if len(locks) == 0 {
				locks = []lockwaits.TriggerLock{{Statement: statement.Text}}
			}
			refused := false
			check := func(lock lockwaits.TriggerLock) {
				offence := where(statement) + ": " + lock.Statement
				refusal := r.refusal(file, statement, lock)
				refused = refused || refusal != ""
				if refusal != "" && !seen[offence] {
					seen[offence] = true
					report.Reportf(pass, statement.Expr.Pos(), "%s", refusal)
				}
			}
			for _, lock := range locks {
				check(lock)
			}
			if !refused && splicedText.MatchString(statement.Text) && hiddenRowLock.MatchString(statement.Text) {
				check(lockwaits.TriggerLock{Statement: statement.Text})
			}
		}
	}
	for _, sent := range r.triggers.Sent {
		if at, ok := report.SiteOf(pass, sent.At); ok {
			report.Reportf(pass, sent.At, "%s holds the trigger function's text of %s, which only a migration may install, and Go can send it: %s", at.Path, sent.Site, sent.How)
		}
	}
	r.reportStale()
}

func (r *rule) refusal(file string, statement sqltext.Statement, lock lockwaits.TriggerLock) string {
	update, row := r.locksAnOwnerRow(statement, lock)
	var refused string
	switch {
	case update:
		refused = fmt.Sprintf("%s locks a row of %s at the update level, which the room lock's rule refuses: %q. "+
			"Take a weaker level, unless the transaction deletes the row or changes a key column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom",
			place(statement), strings.Join(ownerLockTables, ", "), lock.Statement)
	case row && !ownerRowLockSite(file, statement):
		refused = fmt.Sprintf("%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner): %q. "+
			"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
			place(statement), strings.Join(ownerRowTables, ", "), lock.Statement)
	default:
		return ""
	}
	var names []string
	for _, fragment := range r.listed[file][where(statement)] {
		if !strings.Contains(lock.Statement, fragment) {
			continue
		}
		names = append(names, strconv.Quote(fragment))
		at := entry{file: file, location: where(statement), fragment: fragment}
		if r.named[at] == nil {
			r.named[at] = map[string]bool{}
		}
		r.named[at][lock.Statement] = true
	}
	switch {
	case len(names) > 1:
		return fmt.Sprintf("%s, and %d entries of ownerlocks.TriggerLocks name it (%s): make each name one lock", refused, len(names), strings.Join(names, ", "))
	case len(names) == 1:
		if fault := r.fault(statement, lock, update); fault != "" {
			return refused + ", and its entry of ownerlocks.TriggerLocks does not hold: " + fault
		}
		return ""
	case lock.LockFunctionFault() == "":
		if fault := r.unlistedFault(statement); fault != "" {
			return refused + ", no entry of ownerlocks.TriggerLocks names it, and " + fault
		}
		return ""
	case lock.InATriggerFunction():
		return refused + ", and no entry of ownerlocks.TriggerLocks names it"
	}
	return refused
}

func (r *rule) locksAnOwnerRow(statement sqltext.Statement, lock lockwaits.TriggerLock) (update, row bool) {
	if generated := generatedRowLock.FindStringSubmatch(lock.Statement); generated != nil {
		return generated[1] == "update", true
	}
	update = updateClause.MatchString(lock.Statement) && ownerLockTable.MatchString(lock.Statement)
	row = rowLockClause.MatchString(lock.Statement) && ownerRowTable.MatchString(lock.Statement)
	if !update && !row {
		return false, false
	}
	if !lock.InATriggerFunction() {
		if parsedUpdate, parsedRow, known := statementOwnerLocks(r.pass, statement); known {
			return parsedUpdate, parsedRow
		}
		return update, row
	}
	if !strings.HasPrefix(lock.Statement, "create ") {
		if parsedUpdate, parsedRow, known := performOwnerLocks(lock.Statement); known {
			return parsedUpdate, parsedRow
		}
	}
	if text, complete := constantStatement(r.pass, statement); complete {
		if parsedUpdate, parsedRow, known := selectOwnerLocks(text); known {
			return parsedUpdate, parsedRow
		}
	}
	return update, row
}

func (r *rule) fault(statement sqltext.Statement, lock lockwaits.TriggerLock, update bool) string {
	propagation := lock.PropagationFault() == ""
	var fault string
	switch {
	case propagation:
	case update:
		fault = lock.UpgradeFault()
	default:
		fault = lock.KeyShareFault()
	}
	if fault == "" && (update || generatedRowLock.MatchString(lock.Statement)) {
		fault = r.guardFault(statement, update, propagation)
	}
	if fault != "" {
		return fault
	}
	if use := r.triggers.SentBy(statement.Expr); use != "" {
		return "Go can send it: " + use
	}
	if propagation || lock.ReadsItsSource() {
		return r.triggers.AssemblyFault(statement.Expr)
	}
	return ""
}

func (r *rule) unlistedFault(statement sqltext.Statement) string {
	if use := r.triggers.SentBy(statement.Expr); use != "" {
		return "Go can send it: " + use
	}
	return r.triggers.UnlistedFault(statement.Expr)
}

func (r *rule) reportStale() {
	for _, file := range slices.Sorted(maps.Keys(r.listed)) {
		if report.ModulePath+"/"+path.Dir(file) != r.pass.Pkg.Path() {
			continue
		}
		for _, location := range slices.Sorted(maps.Keys(r.listed[file])) {
			at := r.declarationOf(file, location)
			for _, fragment := range r.listed[file][location] {
				switch locks := len(r.named[entry{file: file, location: location, fragment: fragment}]); locks {
				case 0:
					report.Absence(r.pass, at, "%s %s is in ownerlocks.TriggerLocks, but the rule finds no lock of an owner's row there that its entry %q names: drop the entry, or name the text the lock moved to",
						file, location, fragment)
				case 1:
				default:
					report.Absence(r.pass, at, "%s %s's entry %q in ownerlocks.TriggerLocks names %d locks: make it name one", file, location, fragment, locks)
				}
			}
		}
	}
}

func (r *rule) declarationOf(file, location string) token.Pos {
	if object := r.pass.Pkg.Scope().Lookup(location); object != nil {
		return object.Pos()
	}
	return astread.DeclarationOf(r.files[file], location[strings.LastIndex(location, ".")+1:])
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
