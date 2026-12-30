// Command mutate writes the lease part once more, with every small wrong change in the functions that it is given. Each
// change has a number, and only the one whose number is set takes effect, so that one build plays them all.
//
//	go run ./mutate FROM TO FUNCTION...
//
// A function that is written NAME... stands for itself and each function of the part that it calls, also through another.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type change struct {
	function, place, text string
}

type rewriter struct {
	files    *token.FileSet
	function string
	file     string
	changes  []change
	first    int // the number of the first change that is not noted yet
}

func (r *rewriter) text(n ast.Node) string {
	var b bytes.Buffer
	if err := format.Node(&b, r.files, n); err != nil {
		panic(err)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// notes gives the changes the next numbers and returns the first of them.
func (r *rewriter) notes(at ast.Node, texts ...string) ast.Expr {
	first := len(r.changes) + 1
	for _, text := range texts {
		r.changes = append(r.changes, change{r.function, fmt.Sprintf("%s:%d", r.file, r.files.Position(at.Pos()).Line), text})
	}
	return &ast.BasicLit{Kind: token.INT, Value: strconv.Itoa(first)}
}

func call(name string, args ...ast.Expr) ast.Expr {
	return &ast.CallExpr{Fun: ast.NewIdent(name), Args: args}
}

func lazy(e ast.Expr) ast.Expr {
	return &ast.FuncLit{
		Type: &ast.FuncType{Params: &ast.FieldList{}, Results: &ast.FieldList{List: []*ast.Field{{Type: ast.NewIdent("bool")}}}},
		Body: &ast.BlockStmt{List: []ast.Stmt{&ast.ReturnStmt{Results: []ast.Expr{e}}}},
	}
}

func isNil(e ast.Expr) bool { i, ok := e.(*ast.Ident); return ok && i.Name == "nil" }

var whos = []string{"leaseNobody", "leaseOurs", "leaseTwin", "leaseOther", "leaseHidden", "leaseUnknown", "leaseAgain"}

func (r *rewriter) expr(e ast.Expr) ast.Expr {
	switch e := e.(type) {
	case *ast.ParenExpr:
		e.X = r.expr(e.X)
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			text := r.text(e)
			n := r.notes(e, text+" without the !")
			return call("wrongNot", n, r.expr(e.X))
		}
		if e.Op != token.AND {
			e.X = r.expr(e.X)
		}
	case *ast.BinaryExpr:
		return r.binary(e)
	case *ast.CallExpr:
		if f, ok := e.Fun.(*ast.Ident); ok && (f.Name == "max" || f.Name == "min") && len(e.Args) == 2 {
			text := r.text(e)
			n := r.notes(e, text+" becomes "+r.text(e.Args[0]), text+" becomes "+r.text(e.Args[1]))
			x, y := r.expr(e.Args[0]), r.expr(e.Args[1])
			return call("wrongOfTwo", n, call(f.Name, x, y), x, y)
		}
		for i := range e.Args {
			e.Args[i] = r.expr(e.Args[i])
		}
	case *ast.CompositeLit:
		for _, x := range e.Elts {
			if kv, ok := x.(*ast.KeyValueExpr); ok {
				kv.Value = r.expr(kv.Value)
			}
		}
	case *ast.FuncLit:
		r.block(e.Body)
	case *ast.SelectorExpr:
		e.X = r.expr(e.X)
	case *ast.Ident:
		if slices.Contains(whos, e.Name) {
			other := "leaseUnknown"
			if e.Name == other {
				other = "leaseNobody"
			}
			return call("wrongWho", r.notes(e, e.Name+" becomes "+other), ast.NewIdent(e.Name), ast.NewIdent(other))
		}
	}
	return e
}

func (r *rewriter) binary(e *ast.BinaryExpr) ast.Expr {
	text := r.text(e)
	becomes := func(op string) string { return text + " with " + op }
	switch e.Op {
	case token.LAND, token.LOR:
		other, name := "||", "wrongAnd"
		if e.Op == token.LOR {
			other, name = "&&", "wrongOr"
		}
		n := r.notes(e, becomes(other), text+" without its right side", text+" without its left side")
		return call(name, n, lazy(r.expr(e.X)), lazy(r.expr(e.Y)))
	case token.EQL, token.NEQ:
		n := r.notes(e, text+" the other way round")
		if isNil(e.X) || isNil(e.Y) {
			return call("wrongNot", n, call("isNot", e))
		}
		name := map[token.Token]string{token.EQL: "wrongEqual", token.NEQ: "wrongUnequal"}[e.Op]
		return call(name, n, r.expr(e.X), r.expr(e.Y))
	case token.LSS, token.LEQ, token.GTR, token.GEQ:
		name := map[token.Token]string{token.LSS: "wrongLess", token.LEQ: "wrongAtMost", token.GTR: "wrongMore", token.GEQ: "wrongAtLeast"}[e.Op]
		edge := map[token.Token]string{token.LSS: "<=", token.LEQ: "<", token.GTR: ">=", token.GEQ: ">"}[e.Op]
		return call(name, r.notes(e, becomes(edge), text+" the other way round"), r.expr(e.X), r.expr(e.Y))
	}
	e.X, e.Y = r.expr(e.X), r.expr(e.Y)
	return e
}

func (r *rewriter) condition(e ast.Expr, what string) ast.Expr {
	text := r.text(e)
	return call("wrongIf", r.notes(e, what+" "+text+": never", what+" "+text+": always"), lazy(r.expr(e)))
}

func (r *rewriter) block(b *ast.BlockStmt) { b.List = r.statements(b.List) }

func (r *rewriter) statements(all []ast.Stmt) (out []ast.Stmt) {
	for _, s := range all {
		out = append(out, r.statement(s)...)
	}
	return out
}

func (r *rewriter) guarded(s ast.Stmt, what string) ast.Stmt {
	n := r.notes(s, what+" is left out")
	return &ast.IfStmt{Cond: call("isRight", n), Body: &ast.BlockStmt{List: []ast.Stmt{s}}}
}

func (r *rewriter) statement(s ast.Stmt) []ast.Stmt {
	switch s := s.(type) {
	case *ast.ExprStmt:
		text := r.text(s)
		n := r.guarded(s, text)
		s.X = r.expr(s.X)
		return []ast.Stmt{n}
	case *ast.AssignStmt:
		if s.Tok != token.ASSIGN {
			for i := range s.Rhs {
				s.Rhs[i] = r.expr(s.Rhs[i])
			}
			return []ast.Stmt{s}
		}
		if len(s.Lhs) == len(s.Rhs) {
			for i := range s.Rhs {
				n := r.notes(s, r.text(s.Lhs[i])+" = "+r.text(s.Rhs[i])+" is left out")
				old := s.Lhs[i]
				s.Rhs[i] = call("wrongKept", n, old, r.expr(s.Rhs[i]))
			}
		}
		return []ast.Stmt{s}
	case *ast.IfStmt:
		if s.Init != nil {
			s.Init = r.statement(s.Init)[0]
		}
		s.Cond = r.condition(s.Cond, "if")
		r.block(s.Body)
		switch e := s.Else.(type) {
		case *ast.BlockStmt:
			r.block(e)
		case *ast.IfStmt:
			s.Else = r.statement(e)[0]
		}
	case *ast.SwitchStmt:
		if s.Init != nil {
			s.Init = r.statement(s.Init)[0]
		}
		for _, c := range s.Body.List {
			c := c.(*ast.CaseClause)
			if s.Tag == nil {
				for i := range c.List {
					c.List[i] = r.condition(c.List[i], "case")
				}
			}
			c.Body = r.statements(c.Body)
		}
	case *ast.ReturnStmt:
		if len(s.Results) == 0 {
			return []ast.Stmt{r.guarded(s, "return")}
		}
		for i, e := range s.Results {
			if b, ok := e.(*ast.BinaryExpr); ok && slices.Contains([]token.Token{token.LAND, token.LOR, token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ}, b.Op) {
				s.Results[i] = r.condition(e, "return")
				continue
			}
			s.Results[i] = r.expr(e)
		}
	case *ast.ForStmt:
		r.block(s.Body)
	case *ast.RangeStmt:
		r.block(s.Body)
	case *ast.BlockStmt:
		r.block(s)
	}
	return []ast.Stmt{s}
}

const helpers = `// Written by mutate. Each function below does what is right, but for the change whose number is set.
package part

import (
	"cmp"
	"reflect"
)

var mutant int

func SetMutant(n int) { mutant = n }

// matters has each change that would have given another value at its own place. It is noted only while mutant is -1, when
// everything is right.
var matters = map[int]bool{}

func Matters() map[int]bool {
	all := matters
	matters = map[int]bool{}
	return all
}

func notes(n int, differs bool) {
	if differs && mutant == -1 {
		matters[n] = true
	}
}

func isRight(n int) bool {
	notes(n, true)
	return mutant != n
}

func isNot(is bool) bool { return !is }

func wrongNot(n int, x bool) bool {
	notes(n, true)
	return x == (mutant == n)
}

func wrongIf(n int, is func() bool) bool {
	switch mutant {
	case n:
		return false
	case n + 1:
		return true
	}
	right := is()
	notes(n, right)
	notes(n+1, !right)
	return right
}

func wrongAnd(n int, a, b func() bool) bool {
	switch mutant {
	case n:
		return a() || b()
	case n + 1:
		return a()
	case n + 2:
		return b()
	}
	if !a() {
		notes(n, true)
		notes(n+2, true)
		return false
	}
	right := b()
	notes(n, !right)
	notes(n+1, !right)
	return right
}

func wrongOr(n int, a, b func() bool) bool {
	switch mutant {
	case n:
		return a() && b()
	case n + 1:
		return a()
	case n + 2:
		return b()
	}
	if a() {
		notes(n, true)
		notes(n+2, true)
		return true
	}
	right := b()
	notes(n, right)
	notes(n+1, right)
	return right
}

func wrongEqual[T comparable](n int, a, b T) bool {
	notes(n, true)
	return (a == b) != (mutant == n)
}

func wrongUnequal[T comparable](n int, a, b T) bool {
	notes(n, true)
	return (a != b) != (mutant == n)
}

func wrongLess[T cmp.Ordered](n int, a, b T) bool {
	notes(n, a == b)
	notes(n+1, true)
	switch mutant {
	case n:
		return a <= b
	case n + 1:
		return a >= b
	}
	return a < b
}

func wrongAtMost[T cmp.Ordered](n int, a, b T) bool {
	notes(n, a == b)
	notes(n+1, true)
	switch mutant {
	case n:
		return a < b
	case n + 1:
		return a > b
	}
	return a <= b
}

func wrongMore[T cmp.Ordered](n int, a, b T) bool { return wrongLess(n, b, a) }

func wrongAtLeast[T cmp.Ordered](n int, a, b T) bool { return wrongAtMost(n, b, a) }

func wrongOfTwo[T comparable](n int, right, a, b T) T {
	notes(n, a != right)
	notes(n+1, b != right)
	switch mutant {
	case n:
		return a
	case n + 1:
		return b
	}
	return right
}

func wrongWho(n int, right, wrong leaseWho) leaseWho {
	notes(n, true)
	if mutant == n {
		return wrong
	}
	return right
}

func wrongKept[T any](n int, old, now T) T {
	if mutant == -1 {
		notes(n, !reflect.DeepEqual(old, now))
	}
	if mutant == n {
		return old
	}
	return now
}

`

// withCalled puts each function that a name with ... calls in its place, in the order in which the calls stand. watch.go
// is not the part's own.
func withCalled(names []string, files []*ast.File, wanted []string) (all []string) {
	calls := map[string][]string{}
	for i, f := range files {
		for _, d := range f.Decls {
			d, ok := d.(*ast.FuncDecl)
			if !ok || filepath.Base(names[i]) == "watch.go" {
				continue
			}
			calls[d.Name.Name] = append(calls[d.Name.Name], d.Name.Name)
			ast.Inspect(d.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch f := c.Fun.(type) {
					case *ast.Ident:
						calls[d.Name.Name] = append(calls[d.Name.Name], f.Name)
					case *ast.SelectorExpr:
						calls[d.Name.Name] = append(calls[d.Name.Name], f.Sel.Name)
					}
				}
				return true
			})
		}
	}
	for _, name := range wanted {
		name, isWhole := strings.CutSuffix(name, "...")
		from := len(all)
		if !slices.Contains(all, name) {
			all = append(all, name)
		}
		for i := from; isWhole && i < len(all); i++ {
			for _, called := range calls[all[i]] {
				if calls[called] != nil && !slices.Contains(all, called) {
					all = append(all, called)
				}
			}
		}
	}
	return all
}

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: mutate FROM TO FUNCTION...")
		os.Exit(2)
	}
	from, to, functions := os.Args[1], os.Args[2], os.Args[3:]
	r, found := &rewriter{files: token.NewFileSet()}, map[string]bool{}
	names, err := filepath.Glob(filepath.Join(from, "*.go"))
	if err != nil || len(names) == 0 {
		fmt.Fprintln(os.Stderr, "mutate: nothing in", from, err)
		os.Exit(1)
	}
	names = slices.DeleteFunc(names, func(name string) bool { return filepath.Base(name) == "mutant.go" })
	parsed := make([]*ast.File, len(names))
	for i, name := range names {
		if parsed[i], err = parser.ParseFile(r.files, name, nil, parser.SkipObjectResolution); err != nil {
			fmt.Fprintln(os.Stderr, "mutate:", err)
			os.Exit(1)
		}
	}
	functions = withCalled(names, parsed, functions)
	for i, name := range names {
		f := parsed[i]
		r.file = filepath.Base(name)
		for _, d := range f.Decls {
			if d, ok := d.(*ast.FuncDecl); ok && slices.Contains(functions, d.Name.Name) && r.file != "watch.go" {
				r.function, found[d.Name.Name] = d.Name.Name, true
				r.block(d.Body)
			}
		}
		var b bytes.Buffer
		if err := format.Node(&b, r.files, f); err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(to, filepath.Base(name)), b.Bytes(), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "mutate:", err)
			os.Exit(1)
		}
	}
	for _, name := range functions {
		if !found[name] {
			fmt.Fprintf(os.Stderr, "mutate: there is no function %s\n", name)
			os.Exit(1)
		}
	}
	b := bytes.NewBufferString(helpers)
	fmt.Fprintf(b, "// Mutants has for each change its function, its place and what is wrong. The first one stands for no change.\nvar Mutants = [][3]string{\n\t{},\n")
	for _, c := range r.changes {
		fmt.Fprintf(b, "\t{%q, %q, %q},\n", c.function, c.place, c.text)
	}
	fmt.Fprintln(b, "}")
	if err := os.WriteFile(filepath.Join(to, "mutant.go"), b.Bytes(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "mutate:", err)
		os.Exit(1)
	}
	fmt.Printf("%d changes in %d functions: %s\n", len(r.changes), len(functions), strings.Join(functions, ", "))
}
