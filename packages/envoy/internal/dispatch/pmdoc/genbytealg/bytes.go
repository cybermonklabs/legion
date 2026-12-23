package genbytealg

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
)

// Source contracts compare syntax rather than comments and spacing.
func syntax(n ast.Node) string {
	var out bytes.Buffer
	if err := printer.Fprint(&out, token.NewFileSet(), n); err != nil {
		panic(err)
	}
	return out.String()
}

// A duplicate declaration cannot safely identify a producer or layout contract.
func declarations(file *ast.File) map[string]ast.Node {
	named := map[string]ast.Node{}
	add := func(name string, n ast.Node) {
		if _, twice := named[name]; twice {
			n = nil
		}
		named[name] = n
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			name := decl.Name.Name
			if decl.Recv != nil {
				name = syntax(decl.Recv.List[0].Type) + "." + name
			}
			add(name, decl)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					add(spec.Name.Name, spec)
				case *ast.ValueSpec:
					for _, name := range spec.Names {
						add(name.Name, spec)
					}
				}
			}
		}
	}
	return named
}

// An unfamiliar producer or runtime layout must fail before the counted binary is built.
func readKnown(root, path, known string) ([]byte, *token.FileSet, map[string]ast.Node, error) {
	data, err := os.ReadFile(filepath.Join(root, "src", path))
	if err != nil {
		return nil, nil, nil, err
	}
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, nil, err
	}
	want, err := parser.ParseFile(token.NewFileSet(), path, known, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, nil, err
	}
	got := declarations(file)
	for name, decl := range declarations(want) {
		if have := got[name]; have == nil || syntax(have) != syntax(decl) {
			return nil, nil, nil, fmt.Errorf("%s has no %s of the shape the counted overlay knows", path, name)
		}
	}
	return data, set, got, nil
}

// The allocation expression is the only growSlice operation moved out of bytes.
const bytesGrowSlice = `package bytes

func growSlice(b []byte, n int) []byte {
	defer func() {
		if recover() != nil {
			panic(ErrTooLarge)
		}
	}()
	c := len(b) + n
	if c < 2*cap(b) {
		c = 2 * cap(b)
	}
	b2 := append([]byte(nil), make([]byte, c)...)
	i := copy(b2, b)
	return b2[:i]
}
`

// The compiler clears append-of-make in its caller even when growslice allocated fresh storage.
// Keeping only this producer in the runtime leaves the following copy and every user clear counted.
func bytesOverlay(root string) (map[string][]byte, error) {
	const path = "bytes/buffer.go"
	data, set, decls, err := readKnown(root, path, bytesGrowSlice)
	if err != nil {
		return nil, err
	}
	allocation := decls["growSlice"].(*ast.FuncDecl).Body.List[3].(*ast.AssignStmt).Rhs[0]
	s := runtimeSource{data: data}
	s.change(set, allocation.Pos(), allocation.End(), "pmdocMakeBuffer(c)")
	replaced, err := s.finish()
	if err != nil {
		return nil, err
	}
	return map[string][]byte{path: replaced, "bytes/pmdoc_counted.go": []byte(bytesCountedSource)}, nil
}

const bytesCountedSource = `package bytes

import _ "unsafe"

// Only bytes.growSlice's syntactically checked fresh allocation uses this entry.
//
//go:linkname pmdocMakeBuffer runtime.pmdocMakeBuffer
func pmdocMakeBuffer(c int) []byte
`
