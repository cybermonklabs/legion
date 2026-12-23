// Package genbytealg generates the overlay that pmdoc's counted test build compiles with, from the
// GOROOT that build compiles with: buildCounted writes it outside Bazel, and the command
// genbytealg/cmd in the Bazel action that builds pmdoc_counted_binary.
//
// For each search internal/bytealg writes in assembly on amd64 and arm64, for Compare and the
// runtime's cmpstring, and for SHA-256's block, the overlay builds the Go form instead, and each
// adds the bytes it read to a count. It refuses an internal/bytealg with a file or a function it
// has no rule for, such as a new assembly search: the count would not see a search there.
//
// The overlay also counts the builtins' work where the compiler sends it: the bytes copy and
// append move (runtime.memmove), the bytes == inspects up to the first word that differs
// (runtime.memequal, in Go), the bytes clear zeroes (runtime.memclrNoHeapPointers), and the
// groups, slots and calls of each map operation with the key bytes each of its hashes reads
// (internal/runtime/maps). Each count is a field of the goroutine that does the work, which only
// that goroutine starts, reads and stops; the runtime's own copies and zeroing for allocation,
// growth, collection and profiling go to entries that count nothing.
// The exact nil append that allocates bytes.growSlice's buffer also runs in that allocation
// path; its subsequent copy and explicit clears stay counted.
//
// An uninstrumented internal/coverage/cfile reader measures process-wide standard-library
// statement growth inside the operation window. It prepares metadata, weights, package IDs and
// counter sections before allocation and builtin counting starts.
//
// It also adds to pmdoc's tests the standard-library packages that pmdoc and each package it
// builds with import, and those each standard-library package of its build imports, as go list
// reads them in the same build. The tests hold the packages whose statements they count to that
// list.
package genbytealg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// countedArchitectures are those the counted build runs on: CI's arm64 test legs and amd64
// machines. On them the overlay builds the Go form of each search in place of its assembly;
// elsewhere internal/bytealg builds as GOROOT has it.
var countedArchitectures = []string{"amd64", "arm64"}

// countedFamilies are the searches and comparisons internal/bytealg writes in assembly on a counted
// architecture: <family>_generic.go holds the Go form, <family>_native.go declares the assembly,
// and <family>_<arch>.s and <family>_<arch>.go are the assembly and its settings. Without
// index_<arch>.go, MaxLen stays 0 and the standard library finds a longer separator by IndexByte
// and Rabin-Karp, as on an architecture with no assembly, so the Go form's Index, which panics, is
// never called.
var countedFamilies = []string{"indexbyte", "count", "index", "compare"}

// uncountedFamilies are laid out as countedFamilies are, and this rule leaves them in assembly:
// equal_<arch>.s is the runtime's memequal, which runtimeOverlay replaces with a Go form that
// counts the bytes it inspects.
var uncountedFamilies = []string{"equal"}

// goFiles hold searches written in Go on every architecture: Rabin-Karp's and the backward byte
// search.
var goFiles = []string{"bytealg.go", "lastindexbyte_generic.go"}

// otherArchitectures name the files of a family's assembly for an architecture the counted build
// does not run on, <family>_<arch>.s and <family>_<arch>.go. A name that ends in a GOARCH builds on
// that GOARCH alone; one in xForms builds where its //go:build line says.
var otherArchitectures = []string{"386", "arm", "loong64", "mips64x", "mipsx", "ppc64x", "riscv64", "s390x", "wasm"}

// xForms are the architectures a file named for two of them, such as index_ppc64x.go, is for.
var xForms = map[string][]string{
	"mips64x": {"mips64", "mips64le"},
	"mipsx":   {"mips", "mipsle"},
	"ppc64x":  {"ppc64", "ppc64le"},
}

// reading is how many bytes of its text a search or comparison read.
type reading int

const (
	// throughByte is a forward search for one byte: through its match, or every byte where there
	// is none.
	throughByte reading = iota
	// throughSeparator is a forward search for its second argument: through the end of its match,
	// or every byte where there is none.
	throughSeparator
	// backToMatch is a backward search: from the end back to its match, or every byte where there
	// is none.
	backToMatch
	// everyByte is a count, which reads every byte.
	everyByte
	// throughDifference is a comparison of two texts, a search for the first byte where they
	// differ: through that byte, or every byte of the shorter where there is none.
	throughDifference
)

// readsAnswer reports whether the bytes read follow from the search's answer, an index.
func (r reading) readsAnswer() bool {
	return r == throughByte || r == throughSeparator || r == backToMatch
}

// wrapped are the searches and comparisons the overlay counts, by the file of their Go form: each
// becomes uncounted<name>, and <name> calls it and adds the bytes it read.
var wrapped = []struct {
	file, name string
	reads      reading
}{
	{"indexbyte_generic.go", "IndexByte", throughByte},
	{"indexbyte_generic.go", "IndexByteString", throughByte},
	{"count_generic.go", "Count", everyByte},
	{"count_generic.go", "CountString", everyByte},
	{"lastindexbyte_generic.go", "LastIndexByte", backToMatch},
	{"lastindexbyte_generic.go", "LastIndexByteString", backToMatch},
	{"bytealg.go", "IndexRabinKarp", throughSeparator},
	{"bytealg.go", "LastIndexRabinKarp", backToMatch},
	{"compare_generic.go", "Compare", throughDifference},
	// runtime.cmpstring, which the compiler calls for <, <=, > and >= of two strings.
	{"compare_generic.go", "runtime_cmpstring", throughDifference},
}

// unwrapped are the other functions of the files the overlay knows, which it leaves uncounted:
// CompareString, which calls runtime_cmpstring; Equal, whose Go form is the runtime's memequal; the
// hashes of a separator; an allocation; the Go form of Index, which is never called
// (countedFamilies); and the assembly's declarations, settings and Go backups, which it leaves out
// with the assembly.
var unwrapped = []string{
	"CompareString", "abigen_runtime_cmpstring",
	"Equal", "abigen_runtime_memequal", "abigen_runtime_memequal_varlen",
	"hashStr", "hashStrRev", "MakeNoZero",
	"Index", "IndexString", "Cutover", "init", "countGeneric", "countGenericString",
}

// countedFile is added to internal/bytealg: the count every wrapper adds to, and the function the
// counted build reads it by.
const countedFile = "counted.go"

const countedSource = `package bytealg

import "unsafe"

//go:linkname searched runtime.pmdocCountedSearch
func searched(n uintptr)

func countForward(length, found, match int) {
	if found < 0 {
		searched(uintptr(length))
		return
	}
	searched(uintptr(found + match))
}

func countBackward(length, found int) {
	if found < 0 {
		searched(uintptr(length))
		return
	}
	searched(uintptr(length - found))
}

func countAll(length int) {
	searched(uintptr(length))
}

func countCompared(a, b string) {
	n := min(len(a), len(b))
	read := 0
	for read < n && a[read] == b[read] {
		read++
	}
	if read < n {
		read++
	}
	searched(uintptr(read))
}

// countComparedBytes is countCompared for Compare, whose Go form reads nothing of two slices that
// begin at the same byte.
func countComparedBytes(a, b []byte) {
	if len(a) == 0 || len(b) == 0 || &a[0] == &b[0] {
		return
	}
	countCompared(unsafe.String(&a[0], len(a)), unsafe.String(&b[0], len(b)))
}
`

// bytealgOverlay is what the counted build compiles in place of GOROOT's internal/bytealg.
type bytealgOverlay struct {
	// files are the overlay's files by name: each replaces the file of internal/bytealg of its
	// name, or is added to it.
	files map[string][]byte
	// removed are the files of internal/bytealg the overlay leaves out.
	removed []string
}

// generate returns the overlay of dir, a GOROOT's src/internal/bytealg.
func generate(dir string) (bytealgOverlay, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return bytealgOverlay{}, err
	}
	sources := map[string][]byte{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		// Stat, not the entry's type: a Bazel action's sandbox links each file of the SDK it reads.
		info, err := os.Stat(path)
		if err != nil {
			return bytealgOverlay{}, err
		}
		if !info.Mode().IsRegular() {
			return bytealgOverlay{}, fmt.Errorf("%s holds %s, which is not a regular file", dir, entry.Name())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return bytealgOverlay{}, err
		}
		sources[entry.Name()] = data
	}
	if _, ok := sources[countedFile]; ok {
		return bytealgOverlay{}, fmt.Errorf("%s already holds %s, the file the overlay adds", dir, countedFile)
	}
	if err := checkLayout(sources); err != nil {
		return bytealgOverlay{}, fmt.Errorf("%s: %w", dir, err)
	}
	var overlay bytealgOverlay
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
	for _, family := range countedFamilies {
		for name, change := range map[string]func(constraint.Expr) constraint.Expr{
			family + "_generic.go": widen,
			family + "_native.go":  narrow,
		} {
			data, err := read(name)
			if err != nil {
				return bytealgOverlay{}, err
			}
			if edited[name], err = retag(data, change); err != nil {
				return bytealgOverlay{}, fmt.Errorf("%s: %w", name, err)
			}
		}
		for _, arch := range countedArchitectures {
			for _, extension := range []string{".s", ".go"} {
				name := family + "_" + arch + extension
				if _, ok := sources[name]; ok {
					overlay.removed = append(overlay.removed, name)
				}
			}
		}
	}
	slices.Sort(overlay.removed)
	for _, search := range wrapped {
		data, err := read(search.file)
		if err != nil {
			return bytealgOverlay{}, err
		}
		if edited[search.file], err = wrap(data, search.name, search.reads); err != nil {
			return bytealgOverlay{}, fmt.Errorf("%s: %w", search.file, err)
		}
	}
	edited[countedFile] = []byte(countedSource)
	overlay.files = map[string][]byte{}
	for name, data := range edited {
		header := "// Code generated by genbytealg. DO NOT EDIT.\n\n"
		if _, ok := sources[name]; ok {
			header = fmt.Sprintf("// Code generated by genbytealg from internal/bytealg/%s. DO NOT EDIT.\n\n", name)
		}
		formatted, err := format.Source(append([]byte(header), data...))
		if err != nil {
			return bytealgOverlay{}, fmt.Errorf("%s: %w", name, err)
		}
		overlay.files[name] = formatted
	}
	return overlay, nil
}

// reader is the test file of pmdoc, by its path from pmdoc's directory, that reads the counts.
// It is testdata, so only a build with the overlay compiles it, which Write adds to pmdoc's tests:
// no other build has the function it links to.
const reader = "testdata/bytealgcount/counted_std_search_test.go"

// importsFile is the test file Write adds to pmdoc's tests, whose init sets countedStdImported to
// the standard-library packages that pmdoc and each non-standard package of its build import, and
// countedStdImports to those each standard-library package of its build imports.
const importsFile = "counted_std_imports_test.go"

// Write prepares a private GOROOT beside path and writes go's overlay JSON at path for pmdoc's
// added tests. The cover subprocess reads GOROOT files directly, so every generated SDK source
// must exist in that private root rather than only in the overlay.
func Write(ctx context.Context, root, pmdoc, path string) error {
	bytealg := filepath.Join(root, "src", "internal", "bytealg")
	overlay, err := generate(bytealg)
	if err != nil {
		return err
	}
	imports, err := listImports(ctx, root, pmdoc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	replace := map[string]string{filepath.Join(pmdoc, filepath.Base(reader)): filepath.Join(pmdoc, reader)}
	add := func(name string, content []byte, replaced string) error {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			return err
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, content, 0o644); err != nil {
			return err
		}
		replace[replaced] = file
		return nil
	}
	sources := map[string][]byte{}
	for name, content := range overlay.files {
		sources[filepath.Join("src", "internal", "bytealg", name)] = content
	}
	for _, generate := range []func(string) (map[string][]byte, error){runtimeOverlay, bytesOverlay, coverageOverlay, sha256Overlay} {
		files, err := generate(root)
		if err != nil {
			return err
		}
		for name, content := range files {
			sources[filepath.Join("src", name)] = content
		}
	}
	if err := add(importsFile, imports, filepath.Join(pmdoc, importsFile)); err != nil {
		return err
	}
	for _, name := range overlay.removed {
		sources[filepath.Join("src", "internal", "bytealg", name)] = nil
	}
	if err := writeGOROOT(root, filepath.Join(dir, "goroot"), sources); err != nil {
		return err
	}
	encoded, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

// listImports is importsFile's source: go list, with root's go command and standard library, of the
// package in pmdoc and every package it builds with.
func listImports(ctx context.Context, root, pmdoc string) ([]byte, error) {
	list := exec.CommandContext(ctx, filepath.Join(root, "bin", "go"), "list", "-race=false", "-deps",
		"-json=ImportPath,Name,Standard,Imports", ".")
	list.Dir = pmdoc
	list.Env = append(os.Environ(), "GOROOT="+root, "GOTOOLCHAIN=local")
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w\n%s", list, err, stderr.Bytes())
	}
	type listed struct {
		ImportPath, Name string
		Standard         bool
		Imports          []string
	}
	var packages []listed
	standard := map[string]bool{}
	for decoder := json.NewDecoder(bytes.NewReader(out)); decoder.More(); {
		var next listed
		if err := decoder.Decode(&next); err != nil {
			return nil, fmt.Errorf("read %s: %w", list, err)
		}
		packages = append(packages, next)
		standard[next.ImportPath] = next.Standard
	}
	if len(packages) == 0 {
		return nil, errors.New(list.String() + " listed no package")
	}
	// -deps lists each package after the packages it imports, so the package in pmdoc last.
	listedRoot := packages[len(packages)-1]
	if listedRoot.Standard {
		return nil, fmt.Errorf("%s listed %s last, a standard-library package, not the package in %s", list, listedRoot.ImportPath, pmdoc)
	}
	standardImports := func(p listed) []string {
		var imported []string
		for _, name := range p.Imports {
			if standard[name] {
				imported = append(imported, name)
			}
		}
		return imported
	}
	roots := map[string]bool{}
	for _, p := range packages {
		if !p.Standard {
			for _, imported := range standardImports(p) {
				roots[imported] = true
			}
		}
	}
	var src bytes.Buffer
	fmt.Fprintf(&src, "// Code generated by genbytealg from go list. DO NOT EDIT.\n\npackage %s\n\nfunc init() {\n", listedRoot.Name)
	fmt.Fprintf(&src, "countedStdImported = %#v\ncountedStdImports = map[string][]string{\n", slices.Sorted(maps.Keys(roots)))
	for _, p := range packages {
		if p.Standard {
			fmt.Fprintf(&src, "%q: %#v,\n", p.ImportPath, standardImports(p))
		}
	}
	src.WriteString("}\n}\n")
	return format.Source(src.Bytes())
}

// checkLayout refuses a file and a function that the overlay has no rule for, whatever the build
// constraints of the file: either could hold a search the count would not see.
func checkLayout(sources map[string][]byte) error {
	built := map[string]bool{}
	for _, name := range goFiles {
		built[name] = true
	}
	other := map[string]string{}
	for _, family := range slices.Concat(countedFamilies, uncountedFamilies) {
		built[family+"_generic.go"], built[family+"_native.go"] = true, true
		for _, arch := range countedArchitectures {
			built[family+"_"+arch+".s"], built[family+"_"+arch+".go"] = true, true
		}
		for _, arch := range otherArchitectures {
			other[family+"_"+arch+".s"], other[family+"_"+arch+".go"] = arch, arch
		}
	}
	functions := map[string]bool{}
	for _, name := range unwrapped {
		functions[name] = true
	}
	for _, search := range wrapped {
		functions[search.name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if arch, ok := other[name]; ok {
			if err := checkOtherArchitecture(name, arch, sources[name]); err != nil {
				return err
			}
			continue
		}
		if !built[name] {
			return fmt.Errorf("genbytealg has no rule for %s: a search it holds would not be counted", name)
		}
		if filepath.Ext(name) != ".go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && !functions[fn.Name.Name] {
				return fmt.Errorf("%s declares func %s, and genbytealg has no rule for it: were it a search, the count would not see it", name, fn.Name.Name)
			}
		}
	}
	return nil
}

// checkOtherArchitecture refuses a file named for arch, an architecture the counted build does not
// run on, that could build on a counted architecture: one named for two architectures (xForms)
// whose //go:build line names a tag other than theirs, or holds on a counted architecture.
func checkOtherArchitecture(name, arch string, src []byte) error {
	pair, ok := xForms[arch]
	if !ok {
		return nil
	}
	_, _, expr, err := buildLine(src)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	var tags []string
	var collect func(constraint.Expr)
	collect = func(expr constraint.Expr) {
		switch expr := expr.(type) {
		case *constraint.TagExpr:
			tags = append(tags, expr.Tag)
		case *constraint.NotExpr:
			collect(expr.X)
		case *constraint.AndExpr:
			collect(expr.X)
			collect(expr.Y)
		case *constraint.OrExpr:
			collect(expr.X)
			collect(expr.Y)
		}
	}
	collect(expr)
	for _, tag := range tags {
		if !slices.Contains(pair, tag) {
			return fmt.Errorf("%s is for %s, and its //go:build line names %s too: it could build on a counted architecture", name, strings.Join(pair, " and "), tag)
		}
	}
	for _, counted := range countedArchitectures {
		if expr.Eval(func(tag string) bool { return tag == counted }) {
			return fmt.Errorf("%s is for %s, and its //go:build line %s holds on %s", name, strings.Join(pair, " and "), expr, counted)
		}
	}
	return nil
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

// buildLine finds src's one //go:build line and parses it.
func buildLine(src []byte) (lines [][]byte, found int, expr constraint.Expr, err error) {
	lines = bytes.Split(src, []byte("\n"))
	found = -1
	for index, line := range lines {
		if constraint.IsPlusBuild(string(line)) {
			return nil, 0, nil, fmt.Errorf("line %d is a +build line, which genbytealg does not read", index+1)
		}
		if constraint.IsGoBuild(string(line)) {
			if found >= 0 {
				return nil, 0, nil, fmt.Errorf("lines %d and %d are both //go:build lines", found+1, index+1)
			}
			found = index
		}
	}
	if found < 0 {
		return nil, 0, nil, errors.New("no //go:build line")
	}
	expr, err = constraint.Parse(string(lines[found]))
	return lines, found, expr, err
}

// retag replaces src's one //go:build line with change of its expression.
func retag(src []byte, change func(constraint.Expr) constraint.Expr) ([]byte, error) {
	lines, found, expr, err := buildLine(src)
	if err != nil {
		return nil, err
	}
	lines[found] = []byte("//go:build " + change(expr).String())
	return bytes.Join(lines, []byte("\n")), nil
}

// wrap renames src's function name to uncounted<name> and adds name, which calls it and counts the
// bytes it read. The function must take the text and what it searches for or compares the text
// with, and answer one value: an int where the bytes read follow from it (reading.readsAnswer).
func wrap(src []byte, name string, reads reading) ([]byte, error) {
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
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) != 0 {
		return nil, fmt.Errorf("func %s does not answer one value", name)
	}
	if result, ok := results.List[0].Type.(*ast.Ident); reads.readsAnswer() && (!ok || result.Name != "int") {
		return nil, fmt.Errorf("func %s does not answer one int", name)
	}
	var params []string
	for _, field := range decl.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	if len(params) != 2 {
		return nil, fmt.Errorf("func %s takes %d arguments, not the text and what it searches for or compares it with", name, len(params))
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
	case throughByte:
		count = fmt.Sprintf("countForward(len(%s), answer, 1)", params[0])
	case throughSeparator:
		count = fmt.Sprintf("countForward(len(%s), answer, len(%s))", params[0], params[1])
	case backToMatch:
		count = fmt.Sprintf("countBackward(len(%s), answer)", params[0])
	case everyByte:
		count = fmt.Sprintf("countAll(len(%s))", params[0])
	case throughDifference:
		compared := "countCompared"
		if _, ok := decl.Type.Params.List[0].Type.(*ast.ArrayType); ok {
			compared = "countComparedBytes"
		}
		count = fmt.Sprintf("%s(%s, %s)", compared, params[0], params[1])
	}
	fmt.Fprintf(&out, "\n// %s is uncounted%s, and counts the bytes it read.\n%s {\n\tanswer := uncounted%s(%s)\n\t%s\n\treturn answer\n}\n",
		name, name, signature.String(), name, strings.Join(params, ", "), count)
	return out.Bytes(), nil
}
