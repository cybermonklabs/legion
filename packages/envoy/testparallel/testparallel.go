// Package testparallel holds the rule of a package whose tests run beside each other, in this Go
// module or in any module of the repository that requires it (docs/testing.md, "A test in a
// package whose tests run beside each other"): each top-level test of the package calls
// t.Parallel() as its first statement, or gives the reason it cannot in a `// Not parallel:`
// comment on its first line. The reason names the call or the bound that makes the test serial,
// never a line of a file, which the next edit above that line makes false. A test that does
// neither runs alone, before every parallel test, for a reason nobody wrote down, and a lane that
// looks for the cause of a failure of its own then spends a round ruling it out. Require is the
// rule's check, which each such package runs from a test of its own. RequireTag is the same check
// over the test files of one build tag alone, which a package whose files of other builds do not
// keep the rule (cmd/dispatch) runs for the build it holds to it.
//
// The package is not internal, so a package of any module that requires this one (such as the
// daemon module) calls the same check.
package testparallel

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

type foundTest struct {
	file string
	line int
	name string
	note string
}

func (f foundTest) at() string {
	return f.file + ":" + strconv.Itoa(f.line) + " " + f.name
}

const (
	forgetsBoth  = "neither calls t.Parallel() as its first statement nor gives a reason in a `// Not parallel:` comment on its first line"
	contradicted = "calls t.Parallel() under a `// Not parallel:` comment"
	citesALine   = "names a line in its `// Not parallel:` comment, which the next edit above that line makes false: name the call or the bound, and write an address with its host"
)

// citedLine is a line a comment names: a file's, by colon or by GitHub's anchor (logtest.go:36,
// logtest.go#L36), a bare one (:85, after a space, a line's start or a parenthesis, so that an
// address's port such as 127.0.0.1:1 and a time such as 10:30 are not read as one), or one in
// words (line 85, lines 85-90, with any space between, a line break included). A bare address
// such as :8080 reads as a line, so a reason that names one writes it with its host (127.0.0.1:8080),
// which both reads better and keeps the rule. It is matched against the comment's text with each
// line's // dropped (ast.CommentGroup.Text), so a citation on the comment's second line counts as
// one on its first.
var citedLine = regexp.MustCompile(`(?im)\.go(?::|#L)\d+|(?:^|[\s(]):\d+\b|\blines?\s+\d+`)

// Require fails t, naming each top-level test of the package in dir that breaks the rule
// (serialTests), and logs each test that runs alone with the reason its first line gives. It also
// fails t when it cannot read the package's test files, and when it reads no test there, since a
// check that read nothing passes nothing.
func Require(t testing.TB, dir string) {
	t.Helper()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	read, broken, marked, err := serialTests(dir)
	report(t, dir, read, broken, marked, err)
}

// RequireTag is Require for the files of one build tag. It exists for a package whose test files of
// other builds do not keep the rule, as cmd/dispatch's do not: such a package cannot run Require,
// and can still hold one build's files to the rule. It selects those files as the configured
// planner's tag filter (configurations.TaggedFilter in tools/bazelci) does, so that it reads
// exactly the files whose tests that tag's CI unit runs: each _test.go file directly in dir whose
// `//go:build` line, in the comments before the package clause, reads the tag alone, or the tag
// joined with the module's base tag (`<tag> && testhooks` or `testhooks && <tag>`), whitespace
// aside, whatever the file's name. It fails t, naming the file, for each file whose constraint
// names the tag in any other shape (any other conjunction, a disjunction, a negation, a
// parenthesised form, which parses to the bare tag but is not its text), since that filter refuses
// such a file; it reads none of that file's tests. A file with no constraint, or one whose
// constraint does not name the tag, it passes over. Over the files it selects it reports as Require
// does, and it fails t when they hold no test.
func RequireTag(t testing.TB, dir, tag string) {
	t.Helper()
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	paths, err := testFiles(dir)
	if err != nil {
		t.Errorf("read the tests of %s: %v", dir, err)
		return
	}
	selected, misshapen, err := filesOfTag(paths, tag)
	if err != nil {
		t.Errorf("read the tests of %s: %v", dir, err)
		return
	}
	if len(misshapen) > 0 {
		t.Errorf("each of these test files of %s names the tag %s in a constraint other than `//go:build %s`, `//go:build %s && %s` or `//go:build %s && %s`:\n\t%s\n"+
			"the configured planner's tag filter (configurations.TaggedFilter in tools/bazelci) refuses such a file, which fails CI's planning before any test of the tag runs: put the tag's tests in a file constrained by one of those (%s is the module's base tag, which every go test of the module passes beside its own)",
			dir, tag, tag, tag, baseTag, baseTag, tag, strings.Join(misshapen, "\n\t"), baseTag)
	}
	read, broken, marked, err := serialTestsIn(selected)
	report(t, "the files of build tag "+tag+" in "+dir, read, broken, marked, err)
}

// report is the verdict of Require and RequireTag on the tests read in where, which serialTests
// or serialTestsIn answered: it fails t when err says the tests could not be read, and when no
// test was read, since a check that read nothing passes nothing; it logs each test that runs
// alone with the reason its first line gives, and fails t naming each test that breaks the rule.
func report(t testing.TB, where string, read int, broken, marked []foundTest, err error) {
	t.Helper()
	switch {
	case err != nil:
		t.Errorf("read the tests of %s: %v", where, err)
		return
	case read == 0:
		t.Errorf("read no test in %s: the reading itself is broken, and a check that read nothing passes nothing", where)
		return
	}
	if len(marked) > 0 {
		t.Logf("%d of the %d tests in %s run alone, each for the reason on its first line:\n\t%s", len(marked), read, where,
			joined(marked, func(f foundTest) string { return f.at() + " (" + f.note + ")" }))
	}
	if len(broken) > 0 {
		t.Errorf("%d of the %d tests in %s break the rule of a package whose tests run beside each other:\n\t%s\n"+
			"call t.Parallel() first, or write on the test's first line `// Not parallel:` and the call or bound that keeps it from running beside the others, never a line (docs/testing.md)",
			len(broken), read, where, joined(broken, func(f foundTest) string { return f.at() + " " + f.note }))
	}
}

// joined is each of tests as line writes it, one to a line.
func joined(tests []foundTest, line func(foundTest) string) string {
	lines := make([]string, len(tests))
	for i, f := range tests {
		lines[i] = line(f)
	}
	return strings.Join(lines, "\n\t")
}

// serialTests answers how many top-level tests the package in dir holds, those that break the
// rule, and those that keep it by running alone for the reason their first line gives, each in
// file order. It reads every _test.go file of dir, whatever its build constraint: a file behind a
// tag such as e2e or multiprocess still runs in some lane, and its tests run beside each other
// there.
func serialTests(dir string) (read int, broken, marked []foundTest, err error) {
	paths, err := testFiles(dir)
	if err != nil {
		return 0, nil, nil, err
	}
	return serialTestsIn(paths)
}

// testFiles answers the _test.go files directly in dir, and an error when dir cannot be read.
func testFiles(dir string) ([]string, error) {
	// A directory that is not there globs to nothing, which would read as a package with no test.
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	return filepath.Glob(filepath.Join(dir, "*_test.go"))
}

// filesOfTag answers which of the test files at paths the CI unit of tag runs the tests of, by
// the configured planner's tag filter's reading. selected are those whose `//go:build` line reads
// the tag alone, or the tag joined with baseTag in either order, whitespace aside (tagOf).
// misshapen are the names of those whose constraint names the tag in any other shape, each with
// its `//go:build` line. It parses each file's package clause and the comments before it alone,
// since a constraint binds only there.
func filesOfTag(paths []string, tag string) (selected, misshapen []string, err error) {
	fset := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.PackageClauseOnly|parser.ParseComments)
		if err != nil {
			return nil, nil, err
		}
		line := goBuildLine(file)
		if line == "" {
			continue
		}
		if tagOf(strings.TrimSpace(strings.TrimPrefix(line, "//go:build"))) == tag {
			selected = append(selected, path)
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		// Eval asks ok of every tag of the expression, both sides of && and || included, so it
		// meets the tag under any operator and inside any parentheses.
		named := false
		expr.Eval(func(term string) bool {
			named = named || term == tag
			return false
		})
		if named {
			misshapen = append(misshapen, filepath.Base(path)+" ("+line+")")
		}
	}
	return selected, misshapen, nil
}

// baseTag is the envoy module's base build tag: every go test of the module passes it beside a
// tag of its own (`-tags memory,testhooks`), so a file of a tag that names a symbol only the test
// hooks' build declares carries `//go:build <tag> && testhooks`, which the tag's CI step selects
// (configurations.TaggedFilter in tools/bazelci).
const baseTag = "testhooks"

// joinedWithBase reads a constraint that joins one build tag with baseTag, in either order,
// whitespace around the `&&` aside: the first group or the second holds the other tag.
var joinedWithBase = regexp.MustCompile(`^(?:([[:alnum:]_.]+)[[:space:]]*&&[[:space:]]*` + baseTag +
	`|` + baseTag + `[[:space:]]*&&[[:space:]]*([[:alnum:]_.]+))$`)

// tagOf is the tag a constraint's text stands for in a run that passes baseTag, as
// configurations.TaggedFilter reads it: the other tag of `<tag> && testhooks` or
// `testhooks && <tag>`, and otherwise the text itself.
func tagOf(text string) string {
	if match := joinedWithBase.FindStringSubmatch(text); match != nil {
		return match[1] + match[2]
	}
	return text
}

// goBuildLine is file's first `//go:build` line among the comments before its package clause, the
// only place a constraint binds, or "" where it has none.
func goBuildLine(file *ast.File) string {
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) {
				return c.Text
			}
		}
	}
	return ""
}

// serialTestsIn is serialTests over the test files at paths: how many top-level tests they hold,
// those that break the rule, and those that run alone for the reason their first line gives, each
// in file order.
func serialTestsIn(paths []string) (read int, broken, marked []foundTest, err error) {
	fset := token.NewFileSet()
	for _, path := range paths {
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return 0, nil, nil, err
		}
		name := filepath.Base(path)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			param, ok := testParam(fn)
			if !ok {
				continue
			}
			read++
			at := foundTest{file: name, line: fset.Position(fn.Pos()).Line, name: fn.Name.Name}
			reason, says, text := notParallelReason(file, fn.Body)
			cited := citedLine.FindString(text)
			switch {
			case says && callsParallel(param, fn.Body):
				at.note = contradicted
				broken = append(broken, at)
			case callsParallelFirst(param, fn.Body):
			case reason == "":
				at.note = forgetsBoth
				broken = append(broken, at)
			case cited != "":
				at.note = citesALine + " (" + strings.TrimSpace(cited) + ")"
				broken = append(broken, at)
			default:
				at.note = reason
				marked = append(marked, at)
			}
		}
	}
	return read, broken, marked, nil
}

// testParam answers whether fn is a function go test runs as a test, by go test's own rule
// (cmd/go's isTestFunc): TestXxx, where Xxx does not start with a lower-case letter, with no
// result and one parameter of type *T or *<name>.T, since how a file imported testing (as
// testing, under another name or with a dot) the declaration alone does not say. It also answers
// that parameter's name, nil where the parameter has none.
func testParam(fn *ast.FuncDecl) (*ast.Ident, bool) {
	rest, ok := strings.CutPrefix(fn.Name.Name, "Test")
	if !ok || fn.Recv != nil || fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return nil, false
	}
	if first, _ := utf8.DecodeRuneInString(rest); unicode.IsLower(first) {
		return nil, false
	}
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return nil, false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return nil, false
	}
	switch named := star.X.(type) {
	case *ast.Ident:
		ok = named.Name == "T"
	case *ast.SelectorExpr:
		ok = named.Sel.Name == "T"
	default:
		ok = false
	}
	if !ok || len(params[0].Names) == 0 {
		return nil, ok
	}
	return params[0].Names[0], true
}

func callsParallelFirst(param *ast.Ident, body *ast.BlockStmt) bool {
	if param == nil || len(body.List) == 0 {
		return false
	}
	statement, ok := body.List[0].(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := ast.Unparen(statement.X).(*ast.CallExpr)
	return ok && isParallelOf(param, call.Fun)
}

// callsParallel is whether body, at any depth, names Parallel on param: a call of it, or the
// method value taken to call later (p := t.Parallel). A function literal that declares a parameter
// of param's name, as a subtest's func(t *testing.T) does, is passed over, since that name is
// another *testing.T there and a subtest may run in parallel under a serial test; one that
// captures param is read as the test's own code. Every other statement is read, a branch of an if
// included: a test that says it is not parallel and calls t.Parallel() anywhere in its own code
// says the opposite of what it does, whatever guards the call.
func callsParallel(param *ast.Ident, body *ast.BlockStmt) bool {
	if param == nil {
		return false
	}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		// ast.Inspect visits a node's later siblings whatever this returns: once found, this guard
		// ends the walk's work there.
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.FuncLit:
			return !declares(n.Type, param.Name)
		case *ast.SelectorExpr:
			if isParallelOf(param, n) {
				found = true
			}
		}
		return true
	})
	return found
}

func isParallelOf(param *ast.Ident, expr ast.Expr) bool {
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Parallel" {
		return false
	}
	receiver, ok := ast.Unparen(selector.X).(*ast.Ident)
	return ok && receiver.Name == param.Name
}

func declares(fn *ast.FuncType, name string) bool {
	for _, field := range fn.Params.List {
		for _, n := range field.Names {
			if n.Name == name {
				return true
			}
		}
	}
	return false
}

// notParallelReason reads the first comment of body, before its first statement: says is whether
// that comment's first line opens with `Not parallel:`, reason is the rest of that line, "" where
// the line gives none, and text is the whole comment group with each line's // dropped
// (ast.CommentGroup.Text), which citedLine reads. The first line is read as written
// (ast.Comment.Text), since ast.CommentGroup.Text drops a group's empty leading lines and would
// read a reason under an empty `//` as the first line's.
func notParallelReason(file *ast.File, body *ast.BlockStmt) (reason string, says bool, text string) {
	end := body.Rbrace
	if len(body.List) > 0 {
		end = body.List[0].Pos()
	}
	for _, group := range file.Comments {
		if group.Pos() >= end {
			break
		}
		if group.Pos() > body.Lbrace {
			line, _, _ := strings.Cut(group.List[0].Text, "\n")
			line = strings.TrimPrefix(strings.TrimPrefix(line, "//"), "/*")
			rest, opens := strings.CutPrefix(strings.TrimSpace(line), "Not parallel:")
			if !opens {
				return "", false, ""
			}
			return strings.TrimSpace(strings.TrimSuffix(rest, "*/")), true, group.Text()
		}
	}
	return "", false, ""
}
