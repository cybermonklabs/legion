package capabilitycensus

import (
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func sqlProgram(t *testing.T, path string, sources map[string]string) *program.Program {
	t.Helper()
	files := map[string]string{}
	for pkg, source := range sources {
		files[pkg+"/source.go"] = source
	}
	dir, cleanup, err := analysistest.WriteFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var prog *program.Program
	analyzer := &analysis.Analyzer{Name: "sqlprogram", Doc: "reads the program of an SQL fixture", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			prog = pass.ResultOf[program.Analyzer].(*program.Result).Program()
			return nil, nil
		}}
	analysistest.Run(t, dir, analyzer, path)
	if prog == nil {
		t.Fatal("the analyzer produced no program")
	}
	return prog
}

const sqlFormsPath = "github.com/sjawhar/envoy/internal/sqlforms"

const sqlForms = `package sqlforms

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type queryer interface { Exec(context.Context, string) (int, error) }

const rulePart = "first"
const factPart = "facts_hold"
func headParts() (rules []string, guard, facts string) { return []string{rulePart}, "guard_holds", factPart }
var headRules, headGuard, headFacts = headParts()
func HeadRules(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select '" + strings.Join(headRules, ",") + "'") }
func HeadGuard(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select 1 where " + headGuard) }
func HeadFacts(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select 1 where " + headFacts) }

const claimStatement = "select 3"
type seams struct { claimWalkStatement, boundStatement string }
type server struct { seams }
var configured = server{seams: seams{boundStatement: "select 5"}}
func send(ctx context.Context, q queryer, statement string) { _, _ = q.Exec(ctx, statement) }
func (s *server) Claim(ctx context.Context, q queryer) { func() { send(ctx, q, cmp.Or(s.claimWalkStatement, claimStatement)) }() }
func (s *server) Bound(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, s.boundStatement) }

const recipientKey = "root.key"
const recipientPart = " is not null"
func recipientSQL(alias string) string { return alias + ".id" + recipientPart }
func Recipients(ctx context.Context, q queryer) {
	filter := strings.NewReplacer("$1", recipientKey).Replace(recipientSQL("root"))
	_, _ = q.Exec(ctx, "select 1 from roots root where " + filter)
}

const mentionPart = "true"
func mentionSQL() string { return mentionPart }
func Mentions(ctx context.Context, q queryer) {
	arm := func(relation, predicate string) string { return "select 1 from " + relation + " where " + predicate }
	_, _ = q.Exec(ctx, arm("rows", mentionSQL()))
}

var definition = sync.OnceValue(func() string { return "definition-before" })
func Definition(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select '" + definition() + "'") }

var admittedKinds = sync.OnceValues(func() ([]string, string) { return []string{"ask"}, "'ask'" })
func Admitted(ctx context.Context, q queryer) {
	_, admitted := admittedKinds()
	_, _ = q.Exec(ctx, "select 1 where 'ask' in (" + admitted + ")")
}

func attachSQL(name string, version int) string { return "select '" + name + "' where " + strconv.Itoa(version) + " > 0" }
func Partition(ctx context.Context, q queryer, name string) { func() { _, _ = q.Exec(ctx, attachSQL(name, 1)) }() }

func versionNow() int { return 1 }
func Version(ctx context.Context, q queryer) { func() { _, _ = q.Exec(ctx, attachSQL("trees", versionNow())) }() }

const edgeRelation = "edges"
func targetArms() ([]string, bool) { return []string{"select 1 from " + edgeRelation}, true }
func countSQL() (string, bool) {
	arms, ok := targetArms()
	if !ok { return "", false }
	return "select count(*) from (" + strings.Join(arms, " union all ") + ") edge", true
}
func Counts(ctx context.Context, q queryer) {
	statement, _ := countSQL()
	_, _ = q.Exec(ctx, statement)
}

const answerKind = "answer"
var answerValues = [...]string{answerKind}
var answerRelations = [...]string{"selected"}
func answerKinds() []string {
	kinds := append(slices.Clone(answerValues[:]), answerRelations[:]...)
	slices.Sort(kinds)
	return kinds
}
var answerList = "'" + strings.Join(answerKinds(), "', '") + "'"
func Answers(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select 1 where 'answer' in (" + answerList + ")") }
`

func TestAnEditBehindEachLiveSQLFormMovesItsPin(t *testing.T) {
	t.Parallel()
	baseline := newBuiltCode(sqlProgram(t, sqlFormsPath, map[string]string{sqlFormsPath: sqlForms}))
	for _, row := range []struct{ name, function, from, to, still string }{
		{name: "declared-collection-result", function: "HeadRules", from: `const rulePart = "first"`, to: `const rulePart = "second"`, still: "HeadGuard"},
		{name: "declared-later-result", function: "HeadFacts", from: `const factPart = "facts_hold"`, to: `const factPart = "facts_kept"`, still: "HeadGuard"},
		{name: "call-in-a-literal-of-cmp-or", function: "send", from: `const claimStatement = "select 3"`, to: `const claimStatement = "select 4"`},
		{name: "promoted-field", function: "server.Bound", from: `boundStatement: "select 5"`, to: `boundStatement: "select 6"`},
		{name: "opaque-method-argument", function: "Recipients", from: `const recipientPart = " is not null"`, to: `const recipientPart = " is null"`},
		{name: "opaque-method-receiver", function: "Recipients", from: `const recipientKey = "root.key"`, to: `const recipientKey = "root.id"`},
		{name: "dynamic-call-argument", function: "Mentions", from: `const mentionPart = "true"`, to: `const mentionPart = "false"`},
		{name: "function-variable", function: "Definition", from: `return "definition-before"`, to: `return "definition-after"`},
		{name: "function-variable-of-two-results", function: "Admitted", from: `return []string{"ask"}, "'ask'"`, to: `return []string{"issue"}, "'issue'"`},
		{name: "integer-result", function: "Version", from: `func versionNow() int { return 1 }`, to: `func versionNow() int { return 2 }`},
		{name: "statement-sent-in-a-literal", function: "Partition", from: `return "select '" + name`, to: `return "select ('" + name`},
		{name: "collection-of-a-local-supplier", function: "Counts", from: `const edgeRelation = "edges"`, to: `const edgeRelation = "links"`},
		{name: "collection-of-a-declared-supplier", function: "Answers", from: `const answerKind = "answer"`, to: `const answerKind = "response"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			if strings.Count(sqlForms, row.from) != 1 {
				t.Fatalf("the fixture holds no unique %q", row.from)
			}
			edited := newBuiltCode(sqlProgram(t, sqlFormsPath, map[string]string{sqlFormsPath: strings.Replace(sqlForms, row.from, row.to, 1)}))
			before, after := baseline.functionCode(sqlFormsPath+"."+row.function), edited.functionCode(sqlFormsPath+"."+row.function)
			if before == "" || after == "" || before == after {
				t.Errorf("an edit behind the SQL of %s has pin %q -> %q, want two different pins", row.function, before, after)
			}
			if row.still == "" {
				return
			}
			before, after = baseline.functionCode(sqlFormsPath+"."+row.still), edited.functionCode(sqlFormsPath+"."+row.still)
			if before == "" || before != after {
				t.Errorf("an edit behind another result moves the pin of %s: %q -> %q", row.still, before, after)
			}
		})
	}
}

func TestADeclaredResultRendersItsOwnText(t *testing.T) {
	t.Parallel()
	code := newBuiltCode(sqlProgram(t, sqlFormsPath, map[string]string{sqlFormsPath: sqlForms}))
	for name, want := range map[string]string{"HeadGuard": "select 1 where guard_holds", "HeadFacts": "select 1 where facts_hold"} {
		fn := code.funcs[sqlFormsPath+"."+name]
		if fn == nil || len(fn.Sent) != 1 {
			t.Fatalf("the fixture sends no one statement in %s", name)
		}
		if got, more := code.builtTexts(fn, &fn.Sent[0].Text); more || !slices.Equal(got, []string{want}) {
			t.Errorf("%s renders %q (more %t), want %q", name, got, more, want)
		}
	}
}

func TestAVariableOnlyInitAssignsIsALeafAndAnyOtherAssignmentRefusesAPin(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlinit"
	const other = "github.com/sjawhar/envoy/internal/sqlinitwriter"
	const source = `package sqlinit

import (
	"context"
	"strings"
)

type queryer interface { Exec(context.Context, string) (int, error) }

var Kinds []string
func init() { Kinds = []string{"ask"} }
func quote(kinds []string) string { return "'" + strings.Join(kinds, "', '") + "'" }
func Read(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select 1 where 'ask' in (" + quote(Kinds) + ")") }
`
	for _, row := range []struct {
		name, target string
		sources      map[string]string
		leaf         string
		refused      bool
	}{
		{name: "init-only", target: path, sources: map[string]string{path: source}, leaf: "which only init assigns"},
		{name: "function-of-its-package", target: path, sources: map[string]string{path: source + "func change() { Kinds = nil }\n"},
			leaf: "which a function of the module assigns", refused: true},
		{name: "function-of-another-package", target: other, sources: map[string]string{path: source,
			other: "package sqlinitwriter\n\nimport \"" + path + "\"\n\nfunc Change() { sqlinit.Kinds = nil }\n"},
			leaf: "which a function of the module assigns", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := newBuiltCode(sqlProgram(t, row.target, row.sources))
			fn := code.funcs[path+".Read"]
			if fn == nil || len(fn.Sent) != 1 {
				t.Fatal("the fixture sends no one statement in Read")
			}
			leaves, refusals := code.followFrom(fn, fn.Sent[0].Text, map[string]bool{}, false)
			if pin := code.functionCode(fn.Name); (len(refusals) > 0) != row.refused || (pin == "") != row.refused {
				t.Errorf("Read has refusals %q and pin %q, want refused %t", refusals, pin, row.refused)
			}
			if want := "the package-level variable " + path + ".Kinds, " + row.leaf; !slices.Contains(leaves, want) {
				t.Errorf("Read has leaves %q, want %q among them", leaves, want)
			}
		})
	}
}

func TestAFollowedCallReadsNoArgumentItsResultDrops(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/sqlarguments"
	const source = `package sqlarguments

import "context"

type queryer interface { Exec(context.Context, string) (int, error) }

var unused = "select 1"
func change() { unused = "select 2" }
func choose(_ string) string { return "true" }
func gated() string { return choose(unused) }
func Read(ctx context.Context, q queryer) { _, _ = q.Exec(ctx, "select 1 where " + gated()) }
`
	if pin := newBuiltCode(sqlProgram(t, path, map[string]string{path: source})).functionCode(path + ".Read"); pin == "" {
		t.Error("an argument the followed call's result drops refuses the pin of Read")
	}
}

func TestADepsReadPinOfADatabaseMethodCoversThatMethodAlone(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/indexer/indexer.go"
	const query = `const titleQuery = "select title from rows where key = $1"`
	const prefix = `const methodPrefix = "/* forwarded */ "`
	const method = "{ return p.pool.QueryRow(ctx, methodPrefix+sql, args...) }"
	const added = `
type forwardedPool struct{ pool *pgxpool.Pool }

` + prefix + `

func (p forwardedPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row ` + method + `

func readTitleWith(ctx context.Context, pool *pgxpool.Pool, sql, key string) error {
	var title string
	return forwardedPool{pool}.QueryRow(ctx, sql, key).Scan(&title)
}
`
	tree := editedTree(t, "forwards", file, "var title string\n\treturn pool.QueryRow(ctx, titleQuery, key).Scan(&title)",
		"return readTitleWith(ctx, pool, titleQuery, key)")
	path := filepath.Join(tree, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	edited, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := string(edited) + added
	pinsOf := func(source string) map[string]string {
		t.Helper()
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		var pins map[string]string
		analyzer := &analysis.Analyzer{Name: "depsreadpins", Doc: "reads the pins beneath ReadTitle", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				pins = programReads([]*program.Func{prog.Func(dispatchPath+"/indexer", "ReadTitle")}, nil, newBuiltCode(prog))
				return nil, nil
			}}
		analysistest.Run(t, tree, analyzer, dispatchPath+"/indexer")
		return pins
	}
	before := pinsOf(source)
	for _, row := range []struct {
		name, from, to string
		moves          map[string]bool
	}{
		{name: "a caller's statement", from: query, to: `const titleQuery = "select title from rows where key = $1 and title <> ''"`,
			moves: map[string]bool{"indexer.readTitleWith": true, "indexer.forwardedPool.QueryRow": false}},
		{name: "the method's statement constant", from: prefix, to: `const methodPrefix = "/* database */ "`,
			moves: map[string]bool{"indexer.readTitleWith": false, "indexer.forwardedPool.QueryRow": true}},
		{name: "the method", from: method, to: "{ return p.pool.QueryRow(ctx, methodPrefix+sql+\" \", args...) }",
			moves: map[string]bool{"indexer.readTitleWith": false, "indexer.forwardedPool.QueryRow": true}},
	} {
		if strings.Count(source, row.from) != 1 {
			t.Fatalf("the fixture holds no unique %q", row.from)
		}
		after := pinsOf(strings.Replace(source, row.from, row.to, 1))
		for name, moves := range row.moves {
			if before[name] == "" || after[name] == "" || (before[name] != after[name]) != moves {
				t.Errorf("an edit of %s has %s pinned %q -> %q, want movement %t", row.name, name, before[name], after[name], moves)
			}
		}
	}
}

func TestACarryPinCoversItsOwnCodeAndAHoldsPinTheSQLBehindIt(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/api/rows_held.go"
	const function = "func pinnedRefusal(move *pinnedMove) error {"
	const tail = `const heldTail = "1"`
	const query = `const heldQuery = "select 3"`
	tree := editedTree(t, "corpus/judgecarry", file, "import (\n\t\"errors\"", "import (\n\t\"errors\"\n\t\"context\"")
	path := filepath.Join(tree, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	edited, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.Replace(string(edited), function, tail+"\n\n"+query+"\n\nfunc heldSQL() string { return \"select \" + heldTail }\n\n"+function+
		"\n\tvar q interface { Exec(context.Context, string) (int, error) }\n\t_, _ = q.Exec(context.Background(), heldSQL())"+
		"\n\t_, _ = q.Exec(context.Background(), heldQuery)", 1)
	write := func(source string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(source)
	held, err := os.ReadFile(filepath.Join(tree, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	table := judgeCarryTable.census(string(held))
	table.Translations = maps.Clone(table.Translations)
	carried := SiteKey{Function: "api.pinnedRefusal", Form: `move.state == "earlier"`, Ordinal: 1}
	var mu sync.Mutex
	var pin string
	analysistest.Run(t, tree, &analysis.Analyzer{Name: "carrypin", Doc: "reads the carry pin of pinnedRefusal", Requires: []*analysis.Analyzer{program.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			if pass.Pkg.Path() != apiTree {
				return nil, nil
			}
			mu.Lock()
			defer mu.Unlock()
			r := &run{c: &checker{reader: &reader{pass: pass}}}
			object := types.NewFunc(token.NoPos, pass.Pkg, "pinnedRefusal", types.NewSignatureType(nil, nil, nil, nil, nil, false))
			pin = r.entryCode(newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program()), &node{name: "api.pinnedRefusal", object: object})
			return nil, nil
		}}, apiTree)
	if len(pin) != 16 {
		t.Fatalf("pinnedRefusal has the carry pin %q, want a code hash", pin)
	}
	table.Translations[carried] = Translation{Reason: "a row of this test", Code: pin}
	reported := func() (carry []string, hold string) {
		t.Helper()
		const holds = "pins the code of api.pinnedRefusal as f2d04ebce7d4238f in Holds"
		for _, line := range linttest.Reported(t, tree, newAnalyzer(table), linttest.Unmatched, apiTree) {
			if strings.Contains(line, "api.pinnedRefusal: the entry of Census.Translations") && strings.Contains(line, "and that code now hashes to ") {
				carry = append(carry, line)
			}
			if !strings.Contains(line, "api.reachProbe: ") {
				continue
			}
			if strings.Contains(line, "cannot pin the required code of api.pinnedRefusal in Holds") {
				hold = "refused"
			}
			if strings.Contains(line, holds) {
				_, now, _ := strings.Cut(line, "and that code now hashes to ")
				hold, _, _ = strings.Cut(now, ": ")
			}
		}
		return carry, hold
	}
	carry, before := reported()
	if len(carry) != 0 || len(before) != 16 {
		t.Fatalf("the unedited fixture reports the carry pin %q and hashes the hold to %q", carry, before)
	}
	for _, edit := range [][2]string{{tail, `const heldTail = "2"`}, {query, `const heldQuery = "select 4"`}} {
		write(strings.Replace(source, edit[0], edit[1], 1))
		if carry, after := reported(); len(carry) != 0 || len(after) != 16 || after == before {
			t.Errorf("an edit of %s reports the carry pin %q and hashes the hold %q -> %q, want the hold alone to move", edit[0], carry, before, after)
		}
	}
	write(strings.Replace(source, tail, "var heldTail = \"1\"\n\nfunc changeHeldTail() { heldTail = \"2\" }", 1))
	if carry, after := reported(); len(carry) != 0 || after != "refused" {
		t.Errorf("an assigned variable behind the helper reports the carry pin %q and the hold as %q, want the hold alone refused", carry, after)
	}
	write(strings.Replace(source, "the issue is refused before its move is planned\")\n\t}\n\treturn pinnedDeeper(move)",
		"the issue is refused before the move is planned\")\n\t}\n\treturn pinnedDeeper(move)", 1))
	if carry, _ := reported(); len(carry) != 1 {
		t.Errorf("an edit of pinnedRefusal itself reports the carry pin %q, want one stale pin", carry)
	}
}

func TestAHoldsPinOfADatabaseMethodCoversThatMethodAlone(t *testing.T) {
	t.Parallel()
	const file = "internal/dispatch/api/rows_held.go"
	const function = "func pinnedRefusal(move *pinnedMove) error {"
	const tail = `const heldTail = "1"`
	const prefix = `const methodPrefix = "/* held */ "`
	const send = "return q.Exec(ctx, methodPrefix+sql)"
	tree := editedTree(t, "corpus/judgecarry", file, "import (\n\t\"errors\"", "import (\n\t\"errors\"\n\t\"context\"")
	path := filepath.Join(tree, "src", "github.com", "sjawhar", "envoy", filepath.FromSlash(file))
	edited, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	source := strings.Replace(string(edited), function, tail+"\n\n"+prefix+"\n\ntype heldPool struct{ move *pinnedMove }\n\n"+
		"func (p heldPool) Exec(ctx context.Context, sql string) (int, error) {\n\tvar q interface { Exec(context.Context, string) (int, error) }\n\t"+send+"\n}\n\n"+function+
		"\n\t_, _ = heldPool{move: move}.Exec(context.Background(), \"select \"+heldTail)", 1)
	held, err := os.ReadFile(filepath.Join(tree, "stops_held.txt"))
	if err != nil {
		t.Fatal(err)
	}
	table := judgeCarryTable.census(string(held))
	pinOf := func(source string) string {
		t.Helper()
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, line := range linttest.Reported(t, tree, newAnalyzer(table), linttest.Unmatched, apiTree) {
			if strings.Contains(line, "api.reachProbe: ") && strings.Contains(line, "pins no code of api.heldPool.Exec in Holds") {
				_, now, _ := strings.Cut(line, "and that code now hashes to ")
				pin, _, _ := strings.Cut(now, ": ")
				return pin
			}
		}
		return ""
	}
	before := pinOf(source)
	if len(before) != 16 {
		t.Fatalf("the hold asks for the pin %q of heldPool.Exec, want a code hash", before)
	}
	if after := pinOf(strings.Replace(source, tail, `const heldTail = "2"`, 1)); after != before {
		t.Errorf("an edit of a caller's statement has heldPool.Exec pinned %q -> %q, want no movement", before, after)
	}
	if after := pinOf(strings.Replace(source, prefix, `const methodPrefix = "/* read */ "`, 1)); len(after) != 16 || after == before {
		t.Errorf("an edit of heldPool.Exec's statement constant has it pinned %q -> %q, want two different pins", before, after)
	}
	if after := pinOf(strings.Replace(source, send, "return q.Exec(ctx, methodPrefix+sql+\" \")", 1)); len(after) != 16 || after == before {
		t.Errorf("an edit of heldPool.Exec has it pinned %q -> %q, want two different pins", before, after)
	}
}
