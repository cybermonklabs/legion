package genbytealg

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
)

// sha256Overlay changes only SHA-256's block dispatch, not the digest or any other crypto code.
func sha256Overlay(root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, arch := range countedArchitectures {
		path := "crypto/internal/fips140/sha256/sha256block_" + arch + ".go"
		data, err := os.ReadFile(filepath.Join(root, "src", path))
		if err != nil {
			return nil, err
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		found := false
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Name.Name != "block" {
				continue
			}
			if fn.Body == nil || len(fn.Type.Params.List) != 2 || fn.Type.Results != nil {
				return nil, fmt.Errorf("%s: block has an unknown signature", path)
			}
			if fn.Type.Params.List[0].Names[0].Name != "dig" || fn.Type.Params.List[1].Names[0].Name != "p" {
				return nil, fmt.Errorf("%s: block has unknown parameters", path)
			}
			from, to := set.Position(fn.Body.Pos()).Offset, set.Position(fn.Body.End()).Offset
			data = append(append(data[:from:from], []byte("{ blockGeneric(dig, p); pmdocSHARead(uintptr(len(p) / chunk * chunk)) }")...), data[to:]...)
			found = true
		}
		if !found {
			return nil, fmt.Errorf("%s declares no block", path)
		}
		files[path] = data
	}
	files["crypto/internal/fips140/sha256/pmdoc_counted.go"] = []byte(`package sha256

import _ "unsafe"

//go:linkname pmdocSHARead runtime.pmdocCountedSearch
func pmdocSHARead(n uintptr)
`)
	return files, nil
}
