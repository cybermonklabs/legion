//go:build !race

package api

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
)

const goingSkipSourcePath = "internal/dispatch/api/going.go"
const goingSkipInteractionPath = "internal/dispatch/graphstore/interaction.go"
const goingSkipScalarSQL = `select 1 from graph_nodes where kind = $1 and id = $2 for no key update skip locked`

var goingSkipSourceProof = sync.OnceValues(func() ([]string, error) {
	sources, err := sourcetest.CachedModuleSources()
	if err != nil {
		return nil, err
	}
	return goingNodeSkipFlowProblems(sources), nil
})

func init() {
	ruleProjectSourceInventories["the_going_node_skip_has_its_exact_caller_flow"] = func(t *testing.T, _ *ruleProjectInventory) {
		problems, err := goingSkipSourceProof()
		if err != nil {
			t.Fatal(err)
		}
		reportProjectProblems(t, problems)
	}
}

func goingNodeSkipSourceProblems(statement sourcetest.Statement) (reviewed bool, problems []string) {
	if statement.Path != goingSkipSourcePath ||
		!(statement.Value == "goingRunNodeTaken" || (statement.Function == "lockGoingRun" &&
			(sourcetest.SQLStart.MatchString(statement.SQL) || strings.Contains(strings.ToLower(statement.SQL), "skip locked")))) {
		return false, nil
	}
	proof, err := goingSkipSourceProof()
	if err != nil {
		problems = append(problems, statement.Site()+": cannot establish going-node source provenance: "+err.Error())
	}
	for _, problem := range proof {
		problems = append(problems, statement.Site()+": "+problem)
	}
	if goingSkipSQL(statement.SQL) != goingSkipScalarSQL {
		problems = append(problems, statement.Site()+": not the scalar full-(kind,id) graph_nodes FOR NO KEY UPDATE SKIP LOCKED statement")
	}
	return true, problems
}

func goingSkipSource(sources []sourcetest.Source, path string) *sourcetest.Source {
	for index := range sources {
		if ruleProjectPath(sources[index].Path) == path {
			return &sources[index]
		}
	}
	return nil
}

func goingSkipFunction(source *sourcetest.Source, name string) *ast.FuncDecl {
	if source != nil {
		for _, declaration := range source.File.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == name {
				return function
			}
		}
	}
	return nil
}

func goingSkipValue(source *sourcetest.Source, name string) ast.Expr {
	if source != nil {
		for _, declaration := range source.File.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.CONST {
				continue
			}
			for _, specification := range general.Specs {
				value, ok := specification.(*ast.ValueSpec)
				if ok && len(value.Names) == 1 && len(value.Values) == 1 && value.Names[0].Name == name {
					return value.Values[0]
				}
			}
		}
	}
	return nil
}

func goingSkipLiteral(expression ast.Expr) (string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(literal.Value)
	return value, err == nil
}

func goingSkipTokens(node ast.Node) string {
	var printed bytes.Buffer
	if err := printer.Fprint(&printed, token.NewFileSet(), node); err != nil {
		return ""
	}
	positions := token.NewFileSet()
	var lexer scanner.Scanner
	lexer.Init(positions.AddFile("flow.go", -1, printed.Len()), printed.Bytes(), nil, 0)
	var tokens strings.Builder
	for {
		_, kind, literal := lexer.Scan()
		if kind == token.EOF {
			return tokens.String()
		}
		if kind == token.STRING {
			value, err := strconv.Unquote(literal)
			if err != nil {
				return ""
			}
			literal = strconv.Quote(strings.Join(strings.Fields(value), " "))
		}
		tokens.WriteString(kind.String())
		tokens.WriteByte(':')
		tokens.WriteString(literal)
		tokens.WriteByte('\n')
	}
}

func goingSkipFlowMatches(function *ast.FuncDecl, prefix int, expected string) bool {
	if function == nil || function.Body == nil {
		return false
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), "expected.go", "package api\nfunc checked() {\n"+expected+"\n}", 0)
	if err != nil {
		panic(err)
	}
	actual := function.Body
	if prefix >= 0 {
		if len(actual.List) < prefix {
			return false
		}
		actual = &ast.BlockStmt{List: actual.List[:prefix]}
	}
	return goingSkipTokens(actual) == goingSkipTokens(parsed.Decls[0].(*ast.FuncDecl).Body)
}

func goingSkipReferences(sources []sourcetest.Source, name string) int {
	count := 0
	for _, source := range sources {
		if !strings.HasPrefix(ruleProjectPath(source.Path), "internal/dispatch/api/") || source.File.Name.Name != "api" {
			continue
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
			if identifier, ok := node.(*ast.Ident); ok && identifier.Name == name {
				count++
			}
			return true
		})
	}
	return count
}

func goingNodeSkipFlowProblems(sources []sourcetest.Source) []string {
	var problems []string
	goingSource := goingSkipSource(sources, goingSkipSourcePath)
	interaction := goingSkipSource(sources, goingSkipInteractionPath)
	reasoning := goingSkipSource(sources, "internal/dispatch/graphstore/reasoning.go")
	if goingSource == nil || interaction == nil || reasoning == nil {
		return []string{"the going consumer, its graphstore lock/WriteRun source or KindInteraction source is missing"}
	}
	boundGraphstore := false
	for _, imported := range goingSource.File.Imports {
		path, err := strconv.Unquote(imported.Path.Value)
		if err == nil && path == "github.com/sjawhar/envoy/internal/dispatch/graphstore" &&
			(imported.Name == nil || imported.Name.Name == "graphstore") {
			boundGraphstore = true
		}
	}
	if !boundGraphstore {
		problems = append(problems, "the going sender's graphstore import is unresolved or aliases another package")
	}
	lockSQL, known := goingSkipLiteral(goingSkipValue(interaction, "NodeRowLockSQL"))
	if !known || goingSkipSQL(lockSQL) != strings.TrimSuffix(goingSkipScalarSQL, " skip locked") {
		problems = append(problems, "NodeRowLockSQL is not the exact scalar full-(kind,id) FOR NO KEY UPDATE lock")
	}
	kind, known := goingSkipLiteral(goingSkipValue(reasoning, "KindInteraction"))
	if !known || kind != "interaction" {
		problems = append(problems, "KindInteraction is not the fixed interaction kind")
	}
	assembled, ok := goingSkipValue(goingSource, "goingRunNodeTaken").(*ast.BinaryExpr)
	if !ok || assembled.Op != token.ADD {
		problems = append(problems, "goingRunNodeTaken is not NodeRowLockSQL plus its literal SKIP LOCKED suffix")
	} else {
		selector, selected := assembled.X.(*ast.SelectorExpr)
		qualifier := ""
		if selected {
			if identifier, ok := selector.X.(*ast.Ident); ok {
				qualifier = identifier.Name
			}
		}
		suffix, literal := goingSkipLiteral(assembled.Y)
		if !selected || qualifier != "graphstore" || selector.Sel.Name != "NodeRowLockSQL" || !literal || suffix != " skip locked" {
			problems = append(problems, "goingRunNodeTaken has an unresolved alias or a changed lock/suffix")
		}
	}
	for name, expected := range map[string]int{"goingRunNodeTaken": 2, "lockGoingRun": 3, "beginGoingFrame": 3} {
		if references := goingSkipReferences(sources, name); references != expected {
			problems = append(problems, fmt.Sprintf("%s has %d references, want its declaration and only the reviewed sending/calling flow (%d references)", name, references, expected))
		}
	}
	for _, signature := range []struct {
		source           *sourcetest.Source
		name, parameters string
	}{
		{goingSource, "lockGoingRun", "(ctx context.Context, tx pgx.Tx, requestID string) error"},
		{goingSource, "beginGoingFrame", "(ctx context.Context, pool *store.Pool, requestID string) (pgx.Tx, error)"},
		{goingSource, "appendGoingEvent", "(ctx context.Context, pool *store.Pool, requestID string, event going.Event) (int, error)"},
		{goingSource, "goRunGone", "(ctx context.Context, pool *store.Pool, id string) (goingRunGone, error)"},
		{interaction, "LockInteraction", "(ctx context.Context, tx pgx.Tx, run string) (bool, error)"},
		{interaction, "WriteRun", "(ctx context.Context, tx pgx.Tx, id string) (RunWritten, error)"},
	} {
		function := goingSkipFunction(signature.source, signature.name)
		expected, err := parser.ParseFile(token.NewFileSet(), "signature.go", "package api\nfunc checked"+signature.parameters+" {}", 0)
		if err != nil {
			panic(err)
		}
		if function == nil || goingSkipTokens(function.Type) != goingSkipTokens(expected.Decls[0].(*ast.FuncDecl).Type) {
			problems = append(problems, signature.name+": the reviewed transaction/identity signature changed")
		}
	}
	for _, flow := range []struct {
		source   *sourcetest.Source
		function string
		prefix   int
		body     string
	}{
		{goingSource, "lockGoingRun", -1, `
			locked, err := graphstore.LockInteraction(ctx, tx, requestID)
			if err != nil || locked { return err }
			written, err := graphstore.WriteRun(ctx, tx, requestID)
			if err != nil { return err }
			if !written.Held { return errGoingRunGone }
			taken, err := tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, requestID)
			if err != nil { return fmt.Errorf("lock the interaction node of run %s: %w", requestID, err) }
			if taken.RowsAffected() == 0 { return errGoingRunNodeHeld }
			return nil`},
		{goingSource, "beginGoingFrame", -1, `
			tx, err := pool.Begin(store.WithoutBeforeCommit(ctx))
			if err != nil { return nil, fmt.Errorf("begin a frame of run %s: %w", requestID, err) }
			if err := lockGoingRun(ctx, tx, requestID); err != nil {
				_ = tx.Rollback(ctx)
				return nil, err
			}
			return tx, nil`},
		{goingSource, "appendGoingEvent", 6, `
			data, err := json.Marshal(event.Data)
			if err != nil { return 0, err }
			tx, err := beginGoingFrame(ctx, pool, requestID)
			if errors.Is(err, errGoingRunNodeHeld) { tx, err = beginGoingFrame(ctx, pool, requestID) }
			if err != nil { return 0, err }
			defer tx.Rollback(ctx)`},
		{goingSource, "goRunGone", 6, `
			tx, err := pool.Begin(ctx)
			if err != nil { return goingRunGone{}, fmt.Errorf("begin the end of run %s: %w", id, err) }
			defer tx.Rollback(ctx)
			err = lockGoingRun(ctx, tx, id)
			if errors.Is(err, errGoingRunGone) || errors.Is(err, errGoingRunNodeHeld) { return goingRunGone{}, nil }
			if err != nil { return goingRunGone{}, err }`},
		{interaction, "LockInteraction", -1, `
			tag, err := tx.Exec(ctx, NodeRowLockSQL, KindInteraction, run)
			if err != nil { return false, fmt.Errorf("lock the interaction node of run %s: %w", run, err) }
			return tag.RowsAffected() == 1, nil`},
		{interaction, "WriteRun", 8, `
			var run Interaction
			var author []byte
			err := tx.QueryRow(ctx, ` + "`select id::text, author, project, words, created_at, ends_at from going_requests where id = $1::uuid for no key update`" + `, id).Scan(&run.ID, &author, &run.Project, &run.Words, &run.At, &run.EndsAt)
			if errors.Is(err, pgx.ErrNoRows) { return RunWritten{}, nil }
			if err != nil { return RunWritten{}, fmt.Errorf("read run %s: %w", id, err) }
			_, stored, err := ReadNode[InteractionAttributes](ctx, tx, KindInteraction, run.ID)
			if err != nil { return RunWritten{}, err }
			if stored { return RunWritten{Held: true}, nil }`},
	} {
		if !goingSkipFlowMatches(goingSkipFunction(flow.source, flow.function), flow.prefix, flow.body) {
			problems = append(problems, flow.function+": unresolved going-node identity, existing-node, rollback, sweep or single-retry flow")
		}
	}
	return problems
}

func TestTheGoingNodeSkipAdmissionRejectsOtherStatementsAndFlows(t *testing.T) {
	t.Parallel()
	sources := sourceFacts(t).sources
	if problems := goingNodeSkipFlowProblems(sources); len(problems) != 0 {
		t.Fatalf("actual going source is not proven: %v", problems)
	}
	for _, site := range []sourcetest.Statement{
		{Path: goingSkipSourcePath, Value: "goingRunNodeTaken", SQL: goingSkipScalarSQL},
		{Path: goingSkipSourcePath, Function: "lockGoingRun", SQL: goingSkipScalarSQL},
	} {
		if reviewed, problems := goingNodeSkipSourceProblems(site); !reviewed || len(problems) != 0 {
			t.Fatalf("actual going declaration/send was not admitted: reviewed=%t problems=%v", reviewed, problems)
		}
		for _, sql := range []string{
			strings.Replace(goingSkipScalarSQL, "no key update", "update", 1),
			strings.Replace(goingSkipScalarSQL, "no key update", "share", 1),
			strings.Replace(goingSkipScalarSQL, "graph_nodes where", "graph_nodes n where", 1),
			strings.Replace(goingSkipScalarSQL, "kind = $1 and ", "", 1),
			goingSkipScalarSQL + "; select 1",
		} {
			control := site
			control.SQL = sql
			if reviewed, problems := goingNodeSkipSourceProblems(control); !reviewed || len(problems) == 0 {
				t.Errorf("named-site statement control passed: %+v", control)
			}
		}
	}
	for _, statement := range []sourcetest.Statement{
		{Path: "internal/dispatch/api/unreviewed.go", Function: "thirdSkip", SQL: goingSkipScalarSQL},
		{Path: goingSkipSourcePath, Function: "anotherGoingFunction", SQL: goingSkipScalarSQL},
		{Path: goingSkipSourcePath, Value: "anotherNodeSkip", SQL: goingSkipScalarSQL},
		{Path: "internal/dispatch/api/unreviewed.go", Function: "strongerSkip", SQL: strings.Replace(goingSkipScalarSQL, "no key update", "update", 1)},
	} {
		if reviewed, _ := goingNodeSkipSourceProblems(statement); reviewed {
			t.Errorf("third source skip was admitted: %+v", statement)
		}
		if problems := skipSourceProblems(statement, map[string]map[string]bool{"graph_nodes": {"kind": true, "id": true}}); len(problems) == 0 {
			t.Errorf("the ordinary inventory lost its third/stronger-source-skip rejection: %+v", statement)
		}
	}
	projectControl(t, "skipsIssue", func(statement sourcetest.Statement) []string {
		return skipSourceProblems(statement, map[string]map[string]bool{"issues": {"key": true}})
	})
	for _, control := range []struct{ name, path, before, after string }{
		{"unresolved_lock_alias", goingSkipSourcePath, "graphstore.NodeRowLockSQL +", "unknownNodeLock +"},
		{"wrong_kind", goingSkipSourcePath, "tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, requestID)", "tx.Exec(ctx, goingRunNodeTaken, graphstore.KindMessage, requestID)"},
		{"noncanonical_sender_id", goingSkipSourcePath, "tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, requestID)", "tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, strings.ToUpper(requestID))"},
		{"missing_rollback", goingSkipSourcePath, "_ = tx.Rollback(ctx)", "_ = err"},
		{"retry_on_the_wrong_error", goingSkipSourcePath, "errors.Is(err, errGoingRunNodeHeld)", "errors.Is(err, errGoingRunGone)"},
		{"a_second_retry", goingSkipSourcePath, "tx, err := beginGoingFrame(ctx, pool, requestID)", "tx, err := beginGoingFrame(ctx, pool, requestID); tx, err = beginGoingFrame(ctx, pool, requestID)"},
		{"sweep_no_longer_defers", goingSkipSourcePath, "errors.Is(err, errGoingRunGone) || errors.Is(err, errGoingRunNodeHeld)", "errors.Is(err, errGoingRunGone)"},
		{"third_use", goingSkipSourcePath, "", "\nfunc unreviewedGoingSkip(ctx context.Context, tx pgx.Tx, id string) { tx.Exec(ctx, goingRunNodeTaken, graphstore.KindInteraction, id) }\n"},
		{"stronger_node_lock", goingSkipInteractionPath, "select 1 from graph_nodes where kind = $1 and id = $2 for no key update", "select 1 from graph_nodes where kind = $1 and id = $2 for update"},
		{"noncanonical_row_id", goingSkipInteractionPath, "select id::text, author, project, words, created_at, ends_at", "select upper(id::text), author, project, words, created_at, ends_at"},
		{"missing_existing_node_held", goingSkipInteractionPath, "return RunWritten{Held: true}, nil", "return RunWritten{}, nil"},
	} {
		t.Run(control.name, func(t *testing.T) {
			original := goingSkipSource(sources, control.path)
			var text bytes.Buffer
			if err := printer.Fprint(&text, original.Positions, original.File); err != nil {
				t.Fatal(err)
			}
			changed := text.String() + control.after
			if control.before != "" {
				if !strings.Contains(text.String(), control.before) {
					t.Fatalf("the source mutation no longer finds %q", control.before)
				}
				changed = strings.Replace(text.String(), control.before, control.after, 1)
			}
			positions := token.NewFileSet()
			file, err := parser.ParseFile(positions, original.Path, changed, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			mutated := slices.Clone(sources)
			for index := range mutated {
				if mutated[index].Path == original.Path {
					mutated[index] = sourcetest.Source{Path: original.Path, File: file, Positions: positions}
				}
			}
			if problems := goingNodeSkipFlowProblems(mutated); len(problems) == 0 {
				t.Fatal("the source-flow mutation was admitted")
			}
		})
	}
}
