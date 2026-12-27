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
	for _, n := range names {
		if !n.in(printed) {
			silent++
			fmt.Fprintf(out, "%s:%d\t%s\n", n.file, n.line, n.name)
		}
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

// constantName is one name in the source. test is the top-level test it stands in, or empty.
type constantName struct {
	file string
	line int
	name string
	test string
}

// in reports whether a printed line is for the name: the line of its place, or the name of a
// subtest that ends with it, below its own test where it stands in one.
func (n constantName) in(printed []string) bool {
	last := "/" + rewrite(n.name)
	place := fmt.Sprintf("/%s:%d%s", n.file, n.line, last)
	if n.name == "" {
		last = "/#00"
	}
	return slices.ContainsFunc(printed, func(name string) bool {
		if strings.HasPrefix(name, "?") {
			return strings.HasSuffix(name, place)
		}
		return strings.HasSuffix(name, last) && (n.test == "" || strings.HasPrefix(name, n.test+"/"))
	})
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
			test := ""
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && isTest(fn.Name.Name) {
				test = fn.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !registers(call) {
					return true
				}
				for _, arg := range call.Args {
					if name, ok := text(arg, constants); ok {
						at := fset.PositionFor(call.Pos(), false)
						out = append(out, constantName{filepath.Base(at.Filename), at.Line, name, test})
					}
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
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" && len(call.Args) == 2 {
		return !isBenchmark(sel.X)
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
