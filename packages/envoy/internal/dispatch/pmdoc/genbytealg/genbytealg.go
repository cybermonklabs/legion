package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// command runs this generator from the repository's root.
const command = "go -C packages/envoy run ./internal/dispatch/pmdoc/genbytealg"

// countedArchitectures are those the counted build runs on: CI's arm64 test legs and amd64
// machines. On them the overlay builds the Go form of each search in place of its assembly;
// elsewhere internal/bytealg builds as GOROOT has it.
var countedArchitectures = []string{"amd64", "arm64"}

// searchFamilies are the searches internal/bytealg writes in assembly on a counted architecture:
// <family>_generic.go holds the Go form, <family>_native.go declares the assembly, and
// <family>_<arch>.s and <family>_<arch>.go are the assembly and its settings. Without
// index_<arch>.go, MaxLen stays 0 and the standard library finds a longer separator by IndexByte
// and Rabin-Karp, as on an architecture with no assembly, so the Go form's Index, which panics, is
// never called.
var searchFamilies = []string{"indexbyte", "count", "index"}

// wrapped are the searches the overlay counts, by the file of their Go form: each becomes
// uncounted<name>, and <name> calls it and adds the bytes it read, which its answer gives. A
// forward search reads through its match, or to the end where there is none; a backward one reads
// from the end back to its match; and one that reads all reads every byte.
var wrapped = []struct {
	file, name, reads string
	// matchArgument is the argument whose length is a forward search's match, or -1 for one byte.
	matchArgument int
}{
	{"indexbyte_generic.go", "IndexByte", "forward", -1},
	{"indexbyte_generic.go", "IndexByteString", "forward", -1},
	{"count_generic.go", "Count", "all", 0},
	{"count_generic.go", "CountString", "all", 0},
	{"lastindexbyte_generic.go", "LastIndexByte", "backward", 0},
	{"lastindexbyte_generic.go", "LastIndexByteString", "backward", 0},
	{"bytealg.go", "IndexRabinKarp", "forward", 1},
	{"bytealg.go", "LastIndexRabinKarp", "backward", 0},
}

// countedFile is added to internal/bytealg: the count every wrapper adds to, and the function
// pmdoc's counted build reads it by.
const countedFile = "counted.go"

const countedSource = `package bytealg

import _ "unsafe" // for go:linkname

// searched is the bytes this package's searches have read in this process.
var searched uint64

// SearchedBytes is searched, which pmdoc's counted test build reads through a linkname.
//
//go:linkname SearchedBytes
func SearchedBytes() uint64 { return searched }

func countForward(length, found, match int) {
	if found < 0 {
		searched += uint64(length)
		return
	}
	searched += uint64(found + match)
}

func countBackward(length, found int) {
	if found < 0 {
		searched += uint64(length)
		return
	}
	searched += uint64(length - found)
}

func countAll(length int) {
	searched += uint64(length)
}
`

// testFile is added to pmdoc's test package in the counted build alone: it reads the count, which
// no other build of pmdoc's tests has.
const testFile = "counted_std_search_test.go"

const testSource = `package pmdoc

import _ "unsafe" // for go:linkname

//go:linkname stdSearchedBytes internal/bytealg.SearchedBytes
func stdSearchedBytes() uint64

func init() { countedStdSearched = stdSearchedBytes }
`

// manifest is manifest.json: what the overlay was written from and what it holds, which the
// counted build checks before it compiles.
type manifest struct {
	Go      string `json:"go"`
	Command string `json:"command"`
	// Sources is the SHA-256 of every file of GOROOT's internal/bytealg, by name.
	Sources map[string]string `json:"sources"`
	// Overlay is the SHA-256 of each file of this directory that the overlay puts in
	// internal/bytealg under the same name.
	Overlay map[string]string `json:"overlay"`
	// Removed are the files of internal/bytealg the overlay takes out.
	Removed []string `json:"removed"`
	// Tests is the SHA-256 of each file of this directory the overlay adds to pmdoc's tests.
	Tests map[string]string `json:"tests"`
}

// generate returns the files of the overlay of dir, GOROOT's internal/bytealg of Go version,
// and its manifest.json, by name.
func generate(dir, version string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	m := manifest{Go: version, Command: command, Sources: map[string]string{}, Overlay: map[string]string{}, Tests: map[string]string{}}
	sources := map[string][]byte{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("%s holds %s, which is not a regular file", dir, entry.Name())
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		sources[entry.Name()] = data
		m.Sources[entry.Name()] = digest(data)
	}
	if _, ok := sources[countedFile]; ok {
		return nil, fmt.Errorf("%s already holds %s, the file the overlay adds", dir, countedFile)
	}
	edited := map[string][]byte{}
	read := func(name string) ([]byte, error) {
		if data, ok := edited[name]; ok {
			return data, nil
		}
		if data, ok := sources[name]; ok {
			return data, nil
		}
		return nil, fmt.Errorf("%s has no %s, which the overlay changes", dir, name)
	}
	for _, family := range searchFamilies {
		for name, change := range map[string]func(constraint.Expr) constraint.Expr{
			family + "_generic.go": widen,
			family + "_native.go":  narrow,
		} {
			data, err := read(name)
			if err != nil {
				return nil, err
			}
			if edited[name], err = retag(data, change); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
		}
		for _, arch := range countedArchitectures {
			for _, extension := range []string{".s", ".go"} {
				name := family + "_" + arch + extension
				if _, ok := sources[name]; ok {
					m.Removed = append(m.Removed, name)
				}
			}
		}
	}
	slices.Sort(m.Removed)
	for _, search := range wrapped {
		data, err := read(search.file)
		if err != nil {
			return nil, err
		}
		if edited[search.file], err = wrap(data, search.name, search.reads, search.matchArgument); err != nil {
			return nil, fmt.Errorf("%s: %w", search.file, err)
		}
	}
	files := map[string][]byte{}
	for name, data := range edited {
		header := fmt.Sprintf("// Code generated by %s from %s's internal/bytealg/%s. DO NOT EDIT.\n\n", command, version, name)
		formatted, err := format.Source(append([]byte(header), data...))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		files[name] = formatted
		m.Overlay[name] = digest(formatted)
	}
	for _, added := range []struct {
		name, source string
		into         map[string]string
	}{{countedFile, countedSource, m.Overlay}, {testFile, testSource, m.Tests}} {
		formatted, err := format.Source([]byte(fmt.Sprintf("// Code generated by %s. DO NOT EDIT.\n\n%s", command, added.source)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", added.name, err)
		}
		files[added.name] = formatted
		added.into[added.name] = digest(formatted)
	}
	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	files["manifest.json"] = append(encoded, '\n')
	return files, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// widen builds a Go form on the counted architectures too.
func widen(expr constraint.Expr) constraint.Expr {
	var archs constraint.Expr
	for _, arch := range countedArchitectures {
		var tag constraint.Expr = &constraint.TagExpr{Tag: arch}
		if archs == nil {
			archs = tag
		} else {
			archs = &constraint.OrExpr{X: archs, Y: tag}
		}
	}
	return &constraint.OrExpr{X: expr, Y: archs}
}

// narrow leaves the assembly's declarations out on the counted architectures.
func narrow(expr constraint.Expr) constraint.Expr {
	for _, arch := range countedArchitectures {
		expr = &constraint.AndExpr{X: expr, Y: &constraint.NotExpr{X: &constraint.TagExpr{Tag: arch}}}
	}
	return expr
}

// retag replaces src's one //go:build line with change of its expression.
func retag(src []byte, change func(constraint.Expr) constraint.Expr) ([]byte, error) {
	lines := bytes.Split(src, []byte("\n"))
	found := -1
	for index, line := range lines {
		if constraint.IsPlusBuild(string(line)) {
			return nil, fmt.Errorf("line %d is a +build line, which the overlay does not rewrite", index+1)
		}
		if constraint.IsGoBuild(string(line)) {
			if found >= 0 {
				return nil, fmt.Errorf("lines %d and %d are both //go:build lines", found+1, index+1)
			}
			found = index
		}
	}
	if found < 0 {
		return nil, fmt.Errorf("no //go:build line")
	}
	expr, err := constraint.Parse(string(lines[found]))
	if err != nil {
		return nil, err
	}
	lines[found] = []byte("//go:build " + change(expr).String())
	return bytes.Join(lines, []byte("\n")), nil
}

// wrap renames src's function name to uncounted<name> and adds name, which calls it and counts the
// bytes it read. The function must answer one int and take the searched text first.
func wrap(src []byte, name, reads string, matchArgument int) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var decl *ast.FuncDecl
	for _, each := range file.Decls {
		if fn, ok := each.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			decl = fn
		}
	}
	if decl == nil {
		return nil, fmt.Errorf("no func %s", name)
	}
	results := decl.Type.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) != 0 || fmt.Sprint(results.List[0].Type) != "int" {
		return nil, fmt.Errorf("func %s does not answer one int", name)
	}
	var params []string
	for _, field := range decl.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	if len(params) == 0 || matchArgument >= len(params) {
		return nil, fmt.Errorf("func %s takes %d arguments, not the text and what it searches for", name, len(params))
	}
	var signature bytes.Buffer
	if err := printer.Fprint(&signature, fset, &ast.FuncDecl{Name: ast.NewIdent(name), Type: decl.Type}); err != nil {
		return nil, err
	}
	decl.Name.Name = "uncounted" + name
	var out bytes.Buffer
	if err := printer.Fprint(&out, fset, file); err != nil {
		return nil, err
	}
	var count string
	switch reads {
	case "forward":
		match := "1"
		if matchArgument >= 0 {
			match = "len(" + params[matchArgument] + ")"
		}
		count = fmt.Sprintf("countForward(len(%s), answer, %s)", params[0], match)
	case "backward":
		count = fmt.Sprintf("countBackward(len(%s), answer)", params[0])
	case "all":
		count = fmt.Sprintf("countAll(len(%s))", params[0])
	default:
		return nil, fmt.Errorf("func %s reads %q", name, reads)
	}
	fmt.Fprintf(&out, "\n// %s is uncounted%s, and counts the bytes it read.\n%s {\n\tanswer := uncounted%s(%s)\n\t%s\n\treturn answer\n}\n",
		name, name, signature.String(), name, strings.Join(params, ", "), count)
	return out.Bytes(), nil
}
