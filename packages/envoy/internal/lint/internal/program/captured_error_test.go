package program

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

// A named result a deferred literal reads is read through its assignments (value), while one whose
// address a deferred call takes is unread (pointer): the docs hooks hand logLoadFailure their
// result's value, so their returns are read.
func TestACapturedResultRemainsReadableWhenLoggingTakesItsValue(t *testing.T) {
	t.Parallel()
	const source = `package hooks
func failure() error { return nil }
func observe(error) {}
func observePointer(*error) {}
func value() (err error) {
	defer func() { observe(err) }()
	err = failure()
	return err
}
func pointer() (err error) {
	defer observePointer(&err)
	err = failure()
	return err
}
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "hooks.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}
	var config types.Config
	if _, err := config.Check("example.com/hooks", fset, []*ast.File{file}, info); err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "value" && fn.Name.Name != "pointer" {
			continue
		}
		sig := info.Defs[fn.Name].(*types.Func).Signature()
		sink := NewSink(info, fn.Body, sig)
		origins, readable := sink.CapturedError(sig.Results().At(0))
		if fn.Name.Name == "pointer" {
			if readable {
				t.Errorf("an escaped result is readable as %+v", origins)
			}
			continue
		}
		if !readable || len(origins) != 2 || origins[0].Kind != ReadNil || origins[1].Kind == ReadUnread || origins[1].Name != "example.com/hooks.failure" {
			t.Errorf("the value-taking logger's result origins = %+v, readable %t; want nil and failure's error", origins, readable)
		}
	}
}
