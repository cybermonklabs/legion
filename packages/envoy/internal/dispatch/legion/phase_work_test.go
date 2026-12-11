package legion

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// phaseWorkDay is the fixture's first moment.
var phaseWorkDay = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

// seedTitledIssueEvent seeds a root issue and one comment event a session wrote on it, stamping the
// given session title, which the phase-work read resolves.
func seedTitledIssueEvent(t *testing.T, database *store.Store, issue string, number int, session, title string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ($1, 'INFRA', $2, $1, 'in_progress', $1, '{"kind":"user","id":"alice"}'::jsonb, $3)`,
		issue, number, phaseWorkDay); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	actor := `{"kind":"session","id":"` + session + `","origin":{"session_title":"` + title + `"}}`
	if _, err := database.Pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, 1, 'comment.created', $2::jsonb, '{}'::jsonb, false, $3)`, issue, actor, phaseWorkDay); err != nil {
		t.Fatalf("seed %s's event on %s: %v", session, issue, err)
	}
}

// TestPhaseWorkKeysIgnoresTheLegionDaemonsOwnEvents: PhaseWorkKeys counts an issue as Legion phase
// work when a session titled `Legion <role> · <that issue>` wrote on it. The Legion daemon's own
// session (`legion-daemon:<PROJECT>`) stamps no title, so resolving it would read every event it
// wrote for nothing; readSessionIssues leaves it out before the title read (DaemonSession). This
// seeds the daemon an event carrying a role title for its issue, which the old code would have
// counted, and holds that PhaseWorkKeys does not. Its control is an ordinary session carrying the
// same shape of title on another issue, which PhaseWorkKeys does count.
func TestPhaseWorkKeysIgnoresTheLegionDaemonsOwnEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`); err != nil {
		t.Fatalf("seed project INFRA: %v", err)
	}
	seedTitledIssueEvent(t, database, "INFRA-9", 9, "legion-daemon:INFRA", "Legion architect · INFRA-9")
	seedTitledIssueEvent(t, database, "INFRA-8", 8, "s-worker", "Legion architect · INFRA-8")

	keys, err := PhaseWorkKeys(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the phase work: %v", err)
	}
	if _, ok := keys["INFRA-8"]; !ok {
		t.Errorf("PhaseWorkKeys left out INFRA-8, whose ordinary session carries an architect title: the control that the title path counts an issue at all (%v)", keys)
	}
	if _, ok := keys["INFRA-9"]; ok {
		t.Errorf("PhaseWorkKeys counted INFRA-9, whose only titled session is the daemon the skip must drop (%v)", keys)
	}
}

// The custom-plan setting and the two statements that read issue_sessions, as this package must
// send them, each normalized (normalizedSQL). legion/metrics holds the same two statements
// (headReadSessionIssuesSQL, headReadRoleEventsSQL), and legionfacts too (headStatements): the
// narrow shape of readSessionIssues and FirstSessionEvents. Each statement gives the planner a
// lower bound of its keys, computed from the keys themselves, which selects no row the keys do not.
const (
	headCustomPlanSetting     = `set local plan_cache_mode = force_custom_plan`
	headSessionIssuesSQL      = `with bounds as (select min(k) as lo from unnest($1::text[]) as t(k)) select issue_key, session_id from issue_sessions, bounds where issue_key >= bounds.lo and issue_key = any($1::text[])`
	headFirstSessionEventsSQL = `with bounds as (select min(k) as lo from unnest($1::text[]) as t(k)) select issue_key, session_id, first_at from issue_sessions, bounds where issue_key >= bounds.lo and issue_key = any($1::text[])`
)

// normalizedSQL is statement with each run of whitespace one space and none at either end.
func normalizedSQL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

// readsIssueSessions matches the text of a string that reads issue_sessions: the table after a
// `from` or a `join` of the same text (a read of it, alone, in a list of the from clause, in a
// join or in a subquery), or the table's name alone, which a statement put together from parts
// names it by. The parser leaves comments out of the tree it answers, so a comment that names the
// table is no string the inventory reads.
var readsIssueSessions = regexp.MustCompile(`(?is)\b(?:from|join)\b.*\bissue_sessions\b|^\s*"?issue_sessions"?\s*$`)

// sourceString is one string constant or literal of the package's source that reads
// issue_sessions (readsIssueSessions): where it is, its text, and the package-level constant it
// is the whole value of, "" where it is none.
type sourceString struct {
	pos            token.Pos
	text, constant string
}

// queueCall is one call of a batch's Queue: the batch it queues on, what its statement is - the
// constant it names, "" where it names none, and the position of the string literal it is, where
// it is one - and where the call is.
type queueCall struct {
	batch, constant string
	literal, at     token.Pos
}

// queues reports whether call queues one, by its constant or as the literal itself.
func (call queueCall) queues(one sourceString) bool {
	return (one.constant != "" && call.constant == one.constant) || (call.literal.IsValid() && call.literal == one.pos)
}

// issueSessionsInventory reads files, the parsed non-test files of one package, and answers every
// string that reads issue_sessions, and each way the package's reads of it differ from the two
// this package sends: every such string must be headSessionIssuesSQL or
// headFirstSessionEventsSQL, each of them held once, as the value of a package-level constant, and
// each queued in a pgx.Batch right after the one unexported constant of headCustomPlanSetting, on
// the same batch, in the function that sends that batch (SendBatch). The batch's implicit
// transaction ends the setting, so it reaches no other statement of the connection.
func issueSessionsInventory(fset *token.FileSet, files []*ast.File) (found []sourceString, problems []string) {
	constants := map[string]string{}
	constantOf := map[*ast.BasicLit]string{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, spec := range general.Specs {
				values := spec.(*ast.ValueSpec)
				for index, name := range values.Names {
					if index >= len(values.Values) {
						continue
					}
					literal, ok := values.Values[index].(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					text, err := strconv.Unquote(literal.Value)
					if err != nil {
						problems = append(problems, fmt.Sprintf("%s: unquote the constant %s: %v", fset.Position(literal.Pos()), name.Name, err))
						continue
					}
					constants[name.Name] = text
					constantOf[literal] = name.Name
				}
			}
		}
	}
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil || !readsIssueSessions.MatchString(text) {
				return true
			}
			found = append(found, sourceString{pos: literal.Pos(), text: text, constant: constantOf[literal]})
			return true
		})
	}

	want := []string{headFirstSessionEventsSQL, headSessionIssuesSQL}
	settings := map[string]bool{}
	for _, one := range found {
		at := fset.Position(one.pos)
		if !slices.Contains(want, normalizedSQL(one.text)) {
			problems = append(problems, fmt.Sprintf("%s reads issue_sessions and is neither of the two statements this package sends: %q", at, normalizedSQL(one.text)))
		}
		if one.constant == "" {
			problems = append(problems, fmt.Sprintf("%s is no constant's value", at))
		}
		setting, problem := queuedAfterTheSetting(fset, files, constants, one)
		if problem != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", at, problem))
			continue
		}
		settings[setting] = true
	}
	for _, statement := range want {
		held := 0
		for _, one := range found {
			if normalizedSQL(one.text) == statement {
				held++
			}
		}
		if held != 1 {
			problems = append(problems, fmt.Sprintf("the package holds %d strings of the statement %q, want 1", held, statement))
		}
	}
	if len(settings) > 1 {
		problems = append(problems, fmt.Sprintf("the reads are queued after different constants of the setting: %v", slices.Sorted(maps.Keys(settings))))
	}
	return found, problems
}

// queuedAfterTheSetting answers the constant of the setting that one is queued after, or why it
// is not queued as issueSessionsInventory requires: in a pgx.Batch the function declares, right
// after a Queue of an unexported constant whose value is headCustomPlanSetting on the same batch,
// in a function that sends that batch.
func queuedAfterTheSetting(fset *token.FileSet, files []*ast.File, constants map[string]string, one sourceString) (string, string) {
	settings := map[string]bool{}
	for _, file := range files {
		pgxName := importName(file, "github.com/jackc/pgx/v5", "pgx")
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			calls, batches, sent := batchCalls(function.Body, pgxName)
			for index, call := range calls {
				if !call.queues(one) {
					continue
				}
				where := fmt.Sprintf("%s queues it at %s", function.Name.Name, fset.Position(call.at))
				if !batches[call.batch] {
					return "", where + " on " + call.batch + ", which the function declares as no pgx.Batch"
				}
				if !sent[call.batch] {
					return "", where + " on the batch " + call.batch + ", which the function does not send (SendBatch)"
				}
				previous := -1
				for before := index - 1; before >= 0; before-- {
					if calls[before].batch == call.batch {
						previous = before
						break
					}
				}
				if previous < 0 {
					return "", where + " with no statement queued before it on " + call.batch
				}
				setting := calls[previous].constant
				if setting == "" || normalizedSQL(constants[setting]) != headCustomPlanSetting {
					return "", fmt.Sprintf("%s right after a statement that is no constant of %q", where, headCustomPlanSetting)
				}
				if ast.IsExported(setting) {
					return "", where + " after the exported constant " + setting + ", want an unexported one"
				}
				settings[setting] = true
			}
		}
	}
	switch len(settings) {
	case 0:
		return "", "no function queues it in a batch after the custom-plan setting"
	case 1:
		return slices.Collect(maps.Keys(settings))[0], ""
	default:
		return "", fmt.Sprintf("it is queued after different constants of the setting: %v", slices.Sorted(maps.Keys(settings)))
	}
}

// batchCalls reads body, a function's: every call of a Queue on a batch the function names, in
// the order of the source, with what it queues; which of the names a Queue is called on the
// function declares as a pgx.Batch (`&pgx.Batch{}`, `pgx.Batch{}`, `new(pgx.Batch)` or `var b
// pgx.Batch`); and which of them it sends (`SendBatch(ctx, b)` or `SendBatch(ctx, &b)`).
func batchCalls(body *ast.BlockStmt, pgxName string) (calls []queueCall, batches, sent map[string]bool) {
	batches, sent = map[string]bool{}, map[string]bool{}
	isBatchType := func(expression ast.Expr) bool {
		selector, ok := expression.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		return ok && pkg.Name == pgxName && selector.Sel.Name == "Batch"
	}
	isNewBatch := func(expression ast.Expr) bool {
		if unary, ok := expression.(*ast.UnaryExpr); ok && unary.Op == token.AND {
			expression = unary.X
		}
		if composite, ok := expression.(*ast.CompositeLit); ok {
			return isBatchType(composite.Type)
		}
		call, ok := expression.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return false
		}
		name, ok := call.Fun.(*ast.Ident)
		return ok && name.Name == "new" && isBatchType(call.Args[0])
	}
	nameOf := func(expression ast.Expr) string {
		if unary, ok := expression.(*ast.UnaryExpr); ok && unary.Op == token.AND {
			expression = unary.X
		}
		if ident, ok := expression.(*ast.Ident); ok {
			return ident.Name
		}
		return ""
	}
	ast.Inspect(body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for index, left := range node.Lhs {
				if index < len(node.Rhs) && isNewBatch(node.Rhs[index]) && nameOf(left) != "" {
					batches[nameOf(left)] = true
				}
			}
		case *ast.ValueSpec:
			for index, name := range node.Names {
				if (node.Type != nil && isBatchType(node.Type)) || (index < len(node.Values) && isNewBatch(node.Values[index])) {
					batches[name.Name] = true
				}
			}
		case *ast.CallExpr:
			selector, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch selector.Sel.Name {
			case "Queue":
				batch := nameOf(selector.X)
				if batch == "" || len(node.Args) == 0 {
					return true
				}
				call := queueCall{batch: batch, constant: nameOf(node.Args[0]), at: node.Pos()}
				if literal, ok := node.Args[0].(*ast.BasicLit); ok {
					call.literal = literal.Pos()
				}
				calls = append(calls, call)
			case "SendBatch":
				if len(node.Args) == 2 && nameOf(node.Args[1]) != "" {
					sent[nameOf(node.Args[1])] = true
				}
			}
		}
		return true
	})
	slices.SortFunc(calls, func(a, b queueCall) int { return int(a.at) - int(b.at) })
	return calls, batches, sent
}

// importName is the name file imports path under, or fallback where it names none of its own.
func importName(file *ast.File, path, fallback string) string {
	for _, spec := range file.Imports {
		if imported, err := strconv.Unquote(spec.Path.Value); err == nil && imported == path && spec.Name != nil {
			return spec.Name.Name
		}
	}
	return fallback
}

// parseInventorySource parses source, one file's text, as the inventory reads a file.
func parseInventorySource(t *testing.T, fset *token.FileSet, name, source string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(fset, name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	return file
}

// inventoryControl is a package of three readers of issue_sessions that the inventory must judge:
// the narrow readSessionIssues queued as this package must queue it, FirstSessionEvents sent on
// its own as a pool.Query, and a new reader that joins the table. Its doc comments name the table
// in the words of a statement, which no inventory may list.
const inventoryControl = "package legion\n\n" +
	"import (\n\t\"context\"\n\n\t\"github.com/jackc/pgx/v5\"\n)\n\n" +
	"// customPlans is queued before each read; a doc comment that says `select issue_key from issue_sessions` reads nothing.\n" +
	"const customPlans = `" + headCustomPlanSetting + "`\n\n" +
	"const sessionIssues = `" + headSessionIssuesSQL + "`\n\n" +
	"const firstSessionEvents = `" + headFirstSessionEventsSQL + "`\n\n" +
	"// batched reads from issue_sessions in a batch.\n" +
	"func batched(ctx context.Context, pool *store.Pool, issues []string) error {\n" +
	"\tbatch := &pgx.Batch{}\n\tbatch.Queue(customPlans)\n\tbatch.Queue(sessionIssues, issues)\n" +
	"\treturn pool.SendBatch(ctx, batch).Close()\n}\n\n" +
	"func unbatched(ctx context.Context, pool *store.Pool, issues []string) error {\n" +
	"\t_, err := pool.Query(ctx, firstSessionEvents, issues)\n\treturn err\n}\n\n" +
	"func joined(ctx context.Context, pool *store.Pool) error {\n" +
	"\t_, err := pool.Query(ctx, `select count(*) from events join issue_sessions using (issue_key)`)\n\treturn err\n}\n"

// TestEveryReadOfIssueSessionsPlansForItsValues (ca-custom-only, a requirement over a class):
// every string of this package's non-test files that reads issue_sessions is one of the two
// statements this package sends, the narrow shape of readSessionIssues and FirstSessionEvents
// (headSessionIssuesSQL, headFirstSessionEventsSQL), each a constant queued in a pgx.Batch right
// after the one unexported constant of the custom-plan setting (headCustomPlanSetting) in the
// function that sends that batch, so each read plans for its keys on every call. This package
// owns issue_sessions and holds every statement that reads it, so a new reader of the table lands
// in this list. The package's files are listed by go/build and parsed by go/parser, which keeps
// no comment, so a comment that names the table is not a reader.
//
// Its control is a package of three readers (inventoryControl): the batched read passes, the read
// sent on its own and the new reader that joins the table fail, and its doc comments are listed as
// no reader.
func TestEveryReadOfIssueSessionsPlansForItsValues(t *testing.T) {
	t.Parallel()
	listed, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("list the Go files of package legion: %v", err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range listed.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		t.Fatal("go/build listed no Go file of package legion")
	}
	found, problems := issueSessionsInventory(fset, files)
	for _, one := range found {
		t.Logf("%s reads issue_sessions (constant %q): %s", fset.Position(one.pos), one.constant, normalizedSQL(one.text))
	}
	for _, problem := range problems {
		t.Error(problem)
	}
	t.Logf("read %d non-test files of package legion, %d strings read issue_sessions", len(files), len(found))

	// Each string of the control that reads issue_sessions, by its text, and what the inventory
	// must say of it: nothing of the batched read, and the fault of each other one.
	controlFaults := map[string]string{
		headSessionIssuesSQL:      "",
		headFirstSessionEventsSQL: "no function queues it in a batch after the custom-plan setting",
		`select count(*) from events join issue_sessions using (issue_key)`: "is neither of the two statements this package sends",
	}
	controlSet := token.NewFileSet()
	controlFound, controlProblems := issueSessionsInventory(controlSet, []*ast.File{parseInventorySource(t, controlSet, "control.go", inventoryControl)})
	if len(controlFound) != len(controlFaults) {
		t.Errorf("the control holds %d strings that read issue_sessions and doc comments in the words of a read, and the inventory listed %d: %v",
			len(controlFaults), len(controlFound), controlFound)
	}
	for _, one := range controlFound {
		fault, known := controlFaults[normalizedSQL(one.text)]
		if !known {
			t.Errorf("the inventory listed %q, which is none of the control's three reads", one.text)
			continue
		}
		at := controlSet.Position(one.pos).String()
		of := func(problem string) bool {
			return strings.HasPrefix(problem, at+" ") || strings.HasPrefix(problem, at+":")
		}
		switch {
		case fault == "" && slices.ContainsFunc(controlProblems, of):
			t.Errorf("the inventory of the control faulted the read at %s, which is queued as this package must queue it: %v", at, controlProblems)
		case fault != "" && !slices.ContainsFunc(controlProblems, func(problem string) bool { return of(problem) && strings.Contains(problem, fault) }):
			t.Errorf("the inventory of the control did not say the read at %s %s, so it cannot tell that read from one this package must send: %v", at, fault, controlProblems)
		}
	}
	t.Logf("the control's inventory failed as it must:\n  %s", strings.Join(controlProblems, "\n  "))
}
