// Package genbytealg generates the overlay of GOROOT's internal/bytealg that pmdoc's counted test
// build compiles, from the GOROOT that build compiles with: buildCounted writes it outside Bazel,
// and the command genbytealg/cmd in the Bazel action that builds pmdoc_counted_binary.
// For each search internal/bytealg writes in assembly on amd64 and arm64, the overlay builds the Go
// form instead, and each search it holds adds the bytes it read to one count, which the counted
// build reads (SearchedBytes). It refuses an internal/bytealg with a file or a function it has no
// rule for, such as a new assembly search: the count would not see a search there.
package genbytealg

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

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

// comparisonFamilies are laid out as searchFamilies are, and stay in assembly: they compare two
// texts rather than search one, and the count leaves them out, as it leaves out the runtime's
// copies.
var comparisonFamilies = []string{"compare", "equal"}

// goFiles hold searches written in Go on every architecture: Rabin-Karp's and the backward byte
// search.
var goFiles = []string{"bytealg.go", "lastindexbyte_generic.go"}

// reading is how many bytes of its text a search read, which its answer gives.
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
)

// wrapped are the searches the overlay counts, by the file of their Go form: each becomes
// uncounted<name>, and <name> calls it and adds the bytes it read.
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
}

// unwrapped are the other functions of the files the overlay knows, which it leaves uncounted:
// the comparisons; the hashes of a separator; an allocation; the Go form of Index, which is never
// called (searchFamilies); and the assembly's settings and Go backups, which it leaves out with
// the assembly.
var unwrapped = []string{
	"Compare", "CompareString", "runtime_cmpstring", "abigen_runtime_cmpstring",
	"Equal", "abigen_runtime_memequal", "abigen_runtime_memequal_varlen",
	"hashStr", "hashStrRev", "MakeNoZero",
	"Index", "IndexString", "Cutover", "init", "countGeneric", "countGenericString",
}

// countedFile is added to internal/bytealg: the count every wrapper adds to, and the function the
// counted build reads it by.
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

// Overlay is what the counted build compiles in place of GOROOT's internal/bytealg.
type Overlay struct {
	// Files are the overlay's files by name: each replaces the file of internal/bytealg of its
	// name, or is added to it.
	Files map[string][]byte
	// Removed are the files of internal/bytealg the overlay leaves out.
	Removed []string
}

// Generate returns the overlay of dir, a GOROOT's src/internal/bytealg.
func Generate(dir string) (Overlay, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return Overlay{}, err
	}
	sources := map[string][]byte{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		// Stat, not the entry's type: a Bazel action's sandbox links each file of the SDK it reads.
		info, err := os.Stat(path)
		if err != nil {
			return Overlay{}, err
		}
		if !info.Mode().IsRegular() {
			return Overlay{}, fmt.Errorf("%s holds %s, which is not a regular file", dir, entry.Name())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return Overlay{}, err
		}
		sources[entry.Name()] = data
	}
	if _, ok := sources[countedFile]; ok {
		return Overlay{}, fmt.Errorf("%s already holds %s, the file the overlay adds", dir, countedFile)
	}
	if err := checkLayout(dir, sources); err != nil {
		return Overlay{}, fmt.Errorf("%s: %w", dir, err)
	}
	var overlay Overlay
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
				return Overlay{}, err
			}
			if edited[name], err = retag(data, change); err != nil {
				return Overlay{}, fmt.Errorf("%s: %w", name, err)
			}
		}
		for _, arch := range countedArchitectures {
			for _, extension := range []string{".s", ".go"} {
				name := family + "_" + arch + extension
				if _, ok := sources[name]; ok {
					overlay.Removed = append(overlay.Removed, name)
				}
			}
		}
	}
	slices.Sort(overlay.Removed)
	for _, search := range wrapped {
		data, err := read(search.file)
		if err != nil {
			return Overlay{}, err
		}
		if edited[search.file], err = wrap(data, search.name, search.reads); err != nil {
			return Overlay{}, fmt.Errorf("%s: %w", search.file, err)
		}
	}
	edited[countedFile] = []byte(countedSource)
	overlay.Files = map[string][]byte{}
	for name, data := range edited {
		header := "// Code generated by genbytealg. DO NOT EDIT.\n\n"
		if _, ok := sources[name]; ok {
			header = fmt.Sprintf("// Code generated by genbytealg from internal/bytealg/%s. DO NOT EDIT.\n\n", name)
		}
		formatted, err := format.Source(append([]byte(header), data...))
		if err != nil {
			return Overlay{}, fmt.Errorf("%s: %w", name, err)
		}
		overlay.Files[name] = formatted
	}
	return overlay, nil
}

// Reader is the test file of pmdoc, by its path from pmdoc's directory, that reads SearchedBytes.
// It is testdata, so only a build with the overlay compiles it, which Write adds to pmdoc's tests:
// no other build has the function it links to.
const Reader = "testdata/bytealgcount/counted_std_search_test.go"

// Write generates the overlay of goroot's internal/bytealg and writes it for go's -overlay flag:
// its files into the directory of path, and at path the JSON that replaces the files of
// internal/bytealg beneath root, the directory the build names goroot by, and adds Reader to the
// tests of the package in pmdoc. Each argument is an absolute path.
func Write(goroot, root, pmdoc, path string) error {
	overlay, err := Generate(filepath.Join(goroot, "src", "internal", "bytealg"))
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	bytealg := filepath.Join(root, "src", "internal", "bytealg")
	replace := map[string]string{filepath.Join(pmdoc, filepath.Base(Reader)): filepath.Join(pmdoc, Reader)}
	for name, content := range overlay.Files {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, content, 0o644); err != nil {
			return err
		}
		replace[filepath.Join(bytealg, name)] = file
	}
	for _, name := range overlay.Removed {
		replace[filepath.Join(bytealg, name)] = ""
	}
	encoded, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

// checkLayout refuses a file that builds on a counted architecture and a function that the
// overlay has no rule for: either could hold a search the count would not see.
func checkLayout(dir string, sources map[string][]byte) error {
	known := map[string]bool{}
	for _, name := range goFiles {
		known[name] = true
	}
	for _, family := range slices.Concat(searchFamilies, comparisonFamilies) {
		known[family+"_generic.go"], known[family+"_native.go"] = true, true
		for _, arch := range countedArchitectures {
			known[family+"_"+arch+".s"], known[family+"_"+arch+".go"] = true, true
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
		if !known[name] {
			for _, arch := range countedArchitectures {
				context := build.Default
				context.GOARCH = arch
				builds, err := context.MatchFile(dir, name)
				if err != nil {
					return err
				}
				if builds {
					return fmt.Errorf("%s builds on %s, and genbytealg has no rule for it: a search it holds would not be counted", name, arch)
				}
			}
			continue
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
// bytes it read. The function must take the searched text and what it searches for, and answer
// one int.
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
		return nil, fmt.Errorf("func %s does not answer one int", name)
	}
	if result, ok := results.List[0].Type.(*ast.Ident); !ok || result.Name != "int" {
		return nil, fmt.Errorf("func %s does not answer one int", name)
	}
	var params []string
	for _, field := range decl.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	if len(params) != 2 {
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
	case throughByte:
		count = fmt.Sprintf("countForward(len(%s), answer, 1)", params[0])
	case throughSeparator:
		count = fmt.Sprintf("countForward(len(%s), answer, len(%s))", params[0], params[1])
	case backToMatch:
		count = fmt.Sprintf("countBackward(len(%s), answer)", params[0])
	case everyByte:
		count = fmt.Sprintf("countAll(len(%s))", params[0])
	}
	fmt.Fprintf(&out, "\n// %s is uncounted%s, and counts the bytes it read.\n%s {\n\tanswer := uncounted%s(%s)\n\t%s\n\treturn answer\n}\n",
		name, name, signature.String(), name, strings.Join(params, ", "), count)
	return out.Bytes(), nil
}
