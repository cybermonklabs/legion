// Command silentnames reads what `testkeys keys` printed for the test binary of a directory and
// lists each constant subtest name in the directory's source that no line of it holds: a name with
// neither a key nor a reason why it has none.
//
// Usage:
//
//	testkeys keys ./dir | silentnames [-tags LIST] <dir>
//
// It goes by syntax alone, so it finds a name whatever the tool made of it: a constant string that a
// call gives to a method named Run together with one other argument, or that any call gives beside
// a function literal which takes a *testing.T.
//
// Each place in the source needs a line of its own: two places never share one line, so a line
// cannot hide that another is missing. A place below subtests of constant names takes only a line
// below those names, with any number that testing adds to each, and below its own test where the
// test of the call is that of the test function.
package main

import (
	"bufio"
	"cmp"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

func main() {
	tags := flag.String("tags", "", "the build tags of the test binary, with commas between them")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: testkeys keys ./dir | silentnames [-tags LIST] <dir>")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	silent, err := run(os.Stdout, os.Stdin, flag.Arg(0), strings.Split(*tags, ","))
	if err != nil {
		fmt.Fprintln(os.Stderr, "silentnames:", err)
		os.Exit(1)
	}
	if silent > 0 {
		os.Exit(1)
	}
}

func run(out io.Writer, keys io.Reader, dir string, tags []string) (silent int, err error) {
	printed, err := readNames(keys)
	if err != nil {
		return 0, err
	}
	names, err := scan(dir, tags)
	if err != nil {
		return 0, err
	}
	for _, n := range unmatched(names, printed) {
		silent++
		fmt.Fprintf(out, "%s:%d\t%s\n", n.file, n.line, n.name)
	}
	fmt.Fprintf(out, "%d constant names of subtests in %s, %d without a line\n", len(names), dir, silent)
	return silent, nil
}

// readNames are the names of the lines that testkeys printed, each before its key or its reason.
func readNames(keys io.Reader) ([]string, error) {
	var out []string
	lines := bufio.NewScanner(keys)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if name, _, ok := strings.Cut(lines.Text(), "\t"); ok {
			out = append(out, name)
		}
	}
	if len(out) == 0 && lines.Err() == nil {
		return nil, fmt.Errorf("standard input holds no line of testkeys")
	}
	return out, lines.Err()
}

// constantName is one name in the source. test is the top-level test it stands in, or empty. path
// is the names of the subtests it stands below, its own last, and anchored says that the first of
// them is a subtest of test itself.
type constantName struct {
	file     string
	line     int
	name     string
	test     string
	path     []string
	anchored bool
}

// numbered is what testing can add to a name: a number for each registration of the same name
// before it.
const numbered = `(?:#[0-9]{2,})`

// in reports whether a printed line can be for the name: the line of its place, or the name of a
// subtest that ends with its path, below its own test where it is anchored there.
func (n constantName) in() func(printed string) bool {
	place := fmt.Sprintf("/%s:%d/%s", n.file, n.line, rewrite(n.name))
	var parts []string
	for _, name := range n.path {
		if name == "" {
			// testing numbers the empty name from #00.
			parts = append(parts, numbered+"+")
		} else {
			parts = append(parts, regexp.QuoteMeta(rewrite(name))+numbered+"*")
		}
	}
	start := "/"
	if n.anchored {
		start = "^" + regexp.QuoteMeta(n.test) + "/"
	}
	pattern := regexp.MustCompile(start + strings.Join(parts, "/") + "$")
	last := rewrite(n.name)
	return func(printed string) bool {
		if strings.HasPrefix(printed, "?") {
			return strings.HasSuffix(printed, place)
		}
		return strings.Contains(printed, last) && pattern.MatchString(printed)
	}
}

// unmatched are the names that get no line when each line serves one name at most: the names that
// a matching of the most names to lines leaves over (Kuhn's augmenting paths).
func unmatched(names []constantName, printed []string) []constantName {
	lines := make([][]int, len(names))
	for i, n := range names {
		in := n.in()
		for j, p := range printed {
			if in(p) {
				lines[i] = append(lines[i], j)
			}
		}
	}
	owner := make([]int, len(printed))
	for j := range owner {
		owner[j] = -1
	}
	var take func(i int, seen []bool) bool
	take = func(i int, seen []bool) bool {
		for _, j := range lines[i] {
			if seen[j] {
				continue
			}
			seen[j] = true
			if owner[j] < 0 || take(owner[j], seen) {
				owner[j] = i
				return true
			}
		}
		return false
	}
	var out []constantName
	for i, n := range names {
		if !take(i, make([]bool, len(printed))) {
			out = append(out, n)
		}
	}
	return out
}

func scan(dir string, tags []string) ([]constantName, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	built := build.Default
	built.BuildTags = append(slices.Clone(built.BuildTags), tags...)
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		if match, err := built.MatchFile(dir, e.Name()); err != nil {
			return nil, err
		} else if !match {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	constants := map[string]string{}
	for _, f := range files {
		for name, obj := range f.Scope.Objects {
			if value, ok := text(&ast.Ident{Name: name, Obj: obj}, constants); ok {
				constants[name] = value
			}
		}
	}
	var out []constantName
	for _, f := range files {
		for _, d := range f.Decls {
			fn, _ := d.(*ast.FuncDecl)
			test := ""
			if fn != nil && fn.Recv == nil && isTest(fn.Name.Name) {
				test = fn.Name.Name
			}
			// below holds, for the closure of each call of Run with a constant name, the name its
			// subtests stand below.
			below := map[*ast.FuncLit]constantName{}
			ast.PreorderStack(d, nil, func(n ast.Node, stack []ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !registers(call) {
					return true
				}
				for i, arg := range call.Args {
					name, ok := text(arg, constants)
					if !ok {
						continue
					}
					at := fset.PositionFor(call.Pos(), false)
					c := constantName{file: filepath.Base(at.Filename), line: at.Line, name: name, test: test, path: []string{name}}
					if !isRun(call) || i != 0 {
						out = append(out, c)
						continue
					}
					switch around, from := of(call, fn, stack, below); {
					case from == fromTest:
						c.anchored = test != ""
					case from == fromSubtest:
						c.path, c.anchored = append(slices.Clone(around.path), name), around.anchored
					}
					if lit, ok := call.Args[1].(*ast.FuncLit); ok {
						below[lit] = c
					}
					out = append(out, c)
				}
				return true
			})
		}
	}
	slices.SortStableFunc(out, func(x, y constantName) int {
		return cmp.Or(strings.Compare(x.file, y.file), cmp.Compare(x.line, y.line))
	})
	return out, nil
}

const (
	fromElsewhere = iota
	fromTest
	fromSubtest
)

// of says whose test a call of Run registers with: the parameter of the function fn that holds
// the call, that of the closure of a subtest of a constant name, which it gives back, or another.
func of(call *ast.CallExpr, fn *ast.FuncDecl, stack []ast.Node, below map[*ast.FuncLit]constantName) (constantName, int) {
	t, ok := call.Fun.(*ast.SelectorExpr).X.(*ast.Ident)
	if !ok || t.Obj == nil {
		return constantName{}, fromElsewhere
	}
	field, ok := t.Obj.Decl.(*ast.Field)
	if !ok {
		return constantName{}, fromElsewhere
	}
	if fn != nil && slices.Contains(fn.Type.Params.List, field) {
		return constantName{}, fromTest
	}
	for _, n := range stack {
		if lit, ok := n.(*ast.FuncLit); ok && slices.Contains(lit.Type.Params.List, field) {
			if around, ok := below[lit]; ok {
				return around, fromSubtest
			}
		}
	}
	return constantName{}, fromElsewhere
}

func isRun(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Run" && len(call.Args) == 2
}

func isTest(name string) bool {
	for _, kind := range []string{"Test", "Fuzz"} {
		if rest, ok := strings.CutPrefix(name, kind); ok && (rest == "" || !unicode.IsLower([]rune(rest)[0])) {
			return true
		}
	}
	return false
}

// text is the value of a string literal, of a constant that names one, or of a sum of these.
// constants holds those that a file of the package declares for the others.
func text(e ast.Expr, constants map[string]string) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			value, err := strconv.Unquote(e.Value)
			return value, err == nil
		}
	case *ast.Ident:
		// The parser resolves an identifier that its own file declares.
		if e.Obj == nil {
			value, ok := constants[e.Name]
			return value, ok
		}
		if spec, ok := e.Obj.Decl.(*ast.ValueSpec); ok && e.Obj.Kind == ast.Con {
			for i, name := range spec.Names {
				if name.Name == e.Name && i < len(spec.Values) {
					return text(spec.Values[i], constants)
				}
			}
		}
	case *ast.ParenExpr:
		return text(e.X, constants)
	case *ast.BinaryExpr:
		x, okX := text(e.X, constants)
		y, okY := text(e.Y, constants)
		return x + y, okX && okY && e.Op == token.ADD
	}
	return "", false
}

func registers(call *ast.CallExpr) bool {
	if isRun(call) {
		return !isBenchmark(call.Fun.(*ast.SelectorExpr).X)
	}
	return slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
		lit, ok := arg.(*ast.FuncLit)
		return ok && len(lit.Type.Params.List) == 1 && isTesting(lit.Type.Params.List[0].Type, "T")
	})
}

// isBenchmark reports whether an expression is a parameter *testing.B. A benchmark runs only when
// asked for, and has no key.
func isBenchmark(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok || id.Obj == nil {
		return false
	}
	field, ok := id.Obj.Decl.(*ast.Field)
	return ok && isTesting(field.Type, "B")
}

func isTesting(e ast.Expr, name string) bool {
	ptr, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := ptr.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == name
}

// rewrite is the name that testing gives a subtest registered under s, from src/testing/match.go.
func rewrite(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
