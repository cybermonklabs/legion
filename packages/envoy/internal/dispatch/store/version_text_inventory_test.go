// The inventory of every reader and writer of a version's text: a scan of the envoy module's Go
// source for SQL that names a text column of artifact_versions, or the table of the versions' forms,
// artifact_version_forms, outside the accessor package, internal/dispatch/versions, and a read of
// the database's catalog for each SQL function and trigger that reads one.

package store

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// versionTextColumns are the columns of artifact_versions that hold a version's text and its
// vector. Only the accessor package names them.
var versionTextColumns = map[string]bool{"markdown": true, "search": true}

// versionFormsTable is the table of each version's form (migration
// 20261222010748_artifact_versions_text_form): its delta, the byte length and SHA-256 of its text,
// and its schema version. Every column of it describes a version's text, so only the accessor
// package names the table at all.
const versionFormsTable = "artifact_version_forms"

// versionTextAccessorDir is the accessor package's directory, relative to the module root. The scan
// does not read it, and a constant or a call of it is text the scan does not open.
const versionTextAccessorDir = "internal/dispatch/versions"

// The scan reads the Go source with go/parser alone, no type check, so it runs in seconds. Each
// string expression in the code (a literal, a `+` chain, a fmt.Sprintf, a strings.Join of a literal
// list, a name of a string constant or variable) is evaluated to its text, with each package-level
// constant and variable it names resolved by import path and each local variable it names resolved
// to every value the function assigns it. A part the scan cannot read, a call or a parameter,
// stays a placeholder. The text is then read as SQL: its relations (after from, join, into, update,
// table, copy, truncate and using), the alias each one binds, and the columns it names, each in the
// query block it is written in.
//
// A text reports where it names artifact_versions as a relation and names one of
// versionTextColumns of it: unqualified in the block that reads the table, through an alias the
// text binds to it (`artifact_versions v`, `artifact_versions as v`, a lateral subquery or a CTE
// over it that passes the column through), or as artifact_versions.<column>; or where it selects *
// or <alias>.* from it. A CopyFrom into pgx.Identifier{"artifact_versions"} whose columns name one
// reports too, and one whose column list the scan cannot read whole reports artifact_versions. A
// text that names versionFormsTable as a relation reports it, whatever it reads or writes of the
// table, and so does a CopyFrom into pgx.Identifier{"artifact_version_forms"}.
//
// Three shapes hand a table to SQL that the scan cannot compose, and each reports the table it
// names, artifact_versions or versionFormsTable, among its columns. A call that the evaluation
// does not compose (any but fmt.Sprintf, strings.Join of a literal list and a call of the
// accessor) and that is no CopyFrom into a pgx.Identifier literal reports at the call where one of
// its arguments is exactly the table, with each version-text column that another argument, or an
// element of the list another argument is (a composite literal, or a variable assigned one), is
// exactly: the helper builds its SQL of its arguments. A pgx.Identifier with an element that is
// exactly the table reports at the literal, but for the one a CopyFrom takes as its table, which
// reports as above. A struct literal, keyed by field names or of a struct type the sources
// declare, reports at the literal where one of its string fields names the table as a word and
// another field names a version-text column as a word, bare or after an alias: a later function
// joins such fields into a statement. A field names only what the scan reads of it, so one that
// composes the accessor's text names no column; and a field that names both is a statement,
// judged as SQL on its own. Any other name of either table in no statement, such as a key of
// asof.CutReadTables or a struct field beside no field that names a version-text column, does not
// report.
//
// A listed reader (versionTextListedReaders) is one site of those three shapes, by its file, the
// function that holds it and its source text, that names artifact_versions and no version-text
// column through it, with the reason it stays: the test logs it rather than fail, and fails on an
// entry that matches no site or more than one.
//
// A text's finding is reported once, at the string expression that composes it: a statement built
// of two constants, one naming the column and one the relation, reports at the statement, while a
// statement that only quotes a constant (or a local variable) holding the whole violation leaves
// it to that constant's own declaration.

// versionTextSource is one parsed Go file with its import path and the import path each name it
// imports stands for.
type versionTextSource struct {
	importPath string
	display    string
	file       *ast.File
	imports    map[string]string
}

// versionTextFinding is one site that names a text column of artifact_versions, or
// versionFormsTable, outside the accessor: the string expression's file and line, the function (or
// package-level value) that holds it, the columns it names (`*` for a star, versionFormsTable for
// the table of the forms, and artifact_versions where a helper's argument, a pgx.Identifier or a
// struct field names that table), and the source text of each expression the scan reports there.
type versionTextFinding struct {
	path     string
	line     int
	function string
	columns  []string
	texts    []string
}

func (f versionTextFinding) String() string {
	return fmt.Sprintf("%s:%d %s: %s", f.path, f.line, f.function, strings.Join(f.columns, ", "))
}

// versionTextListedReaders are the sites of a helper's argument, a pgx.Identifier or a struct
// field that stay as they are, each by its file, the function (or package-level value) that holds
// it and its one expression's source text, with the reason it stays. Each names artifact_versions
// and no version-text column, and matches exactly one site.
var versionTextListedReaders = map[string]string{
	`internal/dispatch/asof/shadows.go shadows createdByTheCut("artifact_versions")`: `createdByTheCut("artifact_versions") is the as-of shadow of artifact_versions, the rows ` +
		`created by the cut with every column (select * from public.artifact_versions where created_at <= <cut>): ` +
		`a past-time read of version text reads that shadow through the accessor's own statements, and the shadow ` +
		`interprets no column of its own`,
}

// Every non-test Go file of the module reads and writes a version's text only through the
// accessor: each site the scan reports, but a listed reader, is a statement to move onto
// internal/dispatch/versions.
func TestEveryGoReaderOfVersionTextGoesThroughTheAccessor(t *testing.T) {
	t.Parallel()
	root, module := envoyModuleRoot(t)
	positions := token.NewFileSet()
	sources := moduleVersionTextSources(t, positions, root, module)
	// A scan of no file reports nothing, and so would pass whatever the module holds: the module
	// has thousands of non-test Go files, so fewer than a hundred is a walk that missed them.
	if len(sources) < 100 {
		t.Fatalf("the scan parsed %d non-test Go files under %s, want at least 100: it read too little of the module to hold it to anything", len(sources), root)
	}
	scan := newVersionTextScan(positions, sources, module+"/"+versionTextAccessorDir)
	listed := map[string]int{}
	for _, finding := range scan.findings() {
		key := finding.path + " " + finding.function + " " + strings.Join(finding.texts, " ")
		if reason, ok := versionTextListedReaders[key]; ok && len(finding.texts) == 1 && slices.Equal(finding.columns, []string{"artifact_versions"}) {
			listed[key]++
			t.Logf("%s:%d: %s names artifact_versions, a listed reader: %s", finding.path, finding.line, finding.function, reason)
			continue
		}
		t.Errorf("%s:%d: %s names %s, version text that only %s reads and writes: read it through that package",
			finding.path, finding.line, finding.function, strings.Join(finding.columns, ", "), versionTextAccessorDir)
	}
	for _, key := range slices.Sorted(maps.Keys(versionTextListedReaders)) {
		if listed[key] != 1 {
			t.Errorf("listed reader %s (%s) matches %d sites the scan reports, want exactly one: remove a stale entry, and list a reader by its one site", key, versionTextListedReaders[key], listed[key])
		}
	}
}

// versionTextFixtureModule is the import path the fixtures of TestTheVersionTextScannerFindsEachShape
// are read under: a fixture of package p is the package versiontext.example/p, so a fixture can
// compose a constant of another one, and versiontext.example/versions stands for the accessor.
const versionTextFixtureModule = "versiontext.example"

// The scan reports each shape of a read or a write of version text that a fixture holds, and each
// shape that hands a table of it to SQL the scan cannot compose, and reports none of the texts that
// name artifact_versions and no text column of it.
func TestTheVersionTextScannerFindsEachShape(t *testing.T) {
	t.Parallel()
	// want is, for each fixture, every finding the scan must report in it, and no other.
	want := map[string][]string{
		// Positive: each is reported.
		"alias_column.go.txt":       {"alias_column.go.txt:8 loadVersion: markdown"},
		"unqualified_column.go.txt": {"unqualified_column.go.txt:8 editNoticeVersionMarkdown: markdown"},
		"select_star.go.txt":        {"select_star.go.txt:11 loadArtifactsByRefKey: *"},
		"lateral_alias.go.txt":      {"lateral_alias.go.txt:6 owedCopiesQuery: markdown"},
		"composed_constant.go.txt":  {"composed_constant.go.txt:14 artifactVersionsStatement: markdown"},
		"var_query.go.txt":          {"var_query.go.txt:4 storedDecisionsQuery: markdown"},
		"insert_markdown.go.txt":    {"insert_markdown.go.txt:5 versionInsert: markdown"},
		"update_search.go.txt":      {"update_search.go.txt:8 setVersionVector: search"},
		"table_qualified.go.txt":    {"table_qualified.go.txt:4 latestText: markdown"},
		"copy_from.go.txt":          {"copy_from.go.txt:11 writeVersions: markdown"},
		// The table of the versions' forms, named as a relation (by a constant, with a star, by
		// a truncate) and as the table of a CopyFrom: every column of it describes a version's
		// text. Its name as a map key, a relation of no statement, is not reported.
		"form_table.go.txt": {
			"form_table.go.txt:10 deltaOf: artifact_version_forms",
			"form_table.go.txt:14 formsWithVersions: artifact_version_forms",
			"form_table.go.txt:27 writeForms: artifact_version_forms",
			"form_table.go.txt:32 emptyForms: artifact_version_forms",
		},
		// A table handed to SQL the scan cannot compose: as a helper's argument beside a column,
		// beside a call with another table and column that is not reported, through a constant
		// with no column, and as the table of the forms; beside a list literal or a local list
		// that holds a column; as a pgx.Identifier a later CopyFrom takes; and in a struct field
		// beside a field that names a column, the fields named or in order.
		"helper_argument.go.txt": {"helper_argument.go.txt:10 versionMarkdown: artifact_versions, markdown"},
		"helper_list.go.txt": {
			"helper_list.go.txt:12 versionTexts: artifact_versions, markdown",
			"helper_list.go.txt:17 versionVectors: artifact_versions, search",
		},
		"helper_source.go.txt":       {"helper_source.go.txt:28 treeSources: artifact_versions, markdown"},
		"helper_constant.go.txt":     {"helper_constant.go.txt:17 versionCount: artifact_versions"},
		"helper_forms.go.txt":        {"helper_forms.go.txt:9 emptyForms: artifact_version_forms"},
		"identifier_variable.go.txt": {"identifier_variable.go.txt:10 versionsTable: artifact_versions"},
		"struct_fields.go.txt": {
			"struct_fields.go.txt:8 versionSource: artifact_versions, markdown",
			"struct_fields.go.txt:16 vectorSource: artifact_versions, search",
		},
		// A CopyFrom into artifact_versions whose column list the scan cannot read whole names the
		// table: a list the accessor returns, and a local an append extends. A wrapper's CopyFrom
		// whose table is a string is a helper's call, with the columns of its list.
		"copy_from_accessor_columns.go.txt": {"copy_from_accessor_columns.go.txt:14 writeBaseVersions: artifact_versions"},
		"copy_from_appended_columns.go.txt": {"copy_from_appended_columns.go.txt:13 writeVersionsWithText: artifact_versions"},
		"copy_from_wrapper.go.txt":          {"copy_from_wrapper.go.txt:13 writeTexts: artifact_versions, markdown"},
		// Negative: none is reported.
		"document_search_beside.go.txt": nil,
		"comments_search.go.txt":        nil,
		"delete_versions.go.txt":        nil,
		"metadata_columns.go.txt":       nil,
		"insert_pattern.go.txt":         nil,
		"relation_size.go.txt":          nil,
		"accessor_constant.go.txt":      nil,
		// Negative shapes of a table handed on: a fmt.Sprintf the scan composes and reads as SQL,
		// a call of the accessor, a helper's call with another table, a struct whose fields name
		// another table or take the column from the accessor, and a list of statements.
		"sprintf_table.go.txt":          nil,
		"accessor_argument.go.txt":      nil,
		"helper_comments.go.txt":        nil,
		"struct_comments.go.txt":        nil,
		"struct_accessor_column.go.txt": nil,
		"statement_list.go.txt":         nil,
		// The packages the fixtures above compose: model's fragment names no relation, and the
		// accessor is not scanned.
		"model.go.txt":    nil,
		"versions.go.txt": nil,
	}
	names, err := filepath.Glob(filepath.Join("testdata", "versiontext", "*.go.txt"))
	if err != nil {
		t.Fatalf("list the fixtures: %v", err)
	}
	positions := token.NewFileSet()
	var sources []versionTextSource
	for _, name := range names {
		base := filepath.Base(name)
		if _, listed := want[base]; !listed {
			t.Errorf("fixture %s has no row in this test's table", base)
		}
		file, err := parser.ParseFile(positions, base, readVersionTextFile(t, name), parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		sources = append(sources, versionTextSource{
			importPath: versionTextFixtureModule + "/" + file.Name.Name,
			display:    base,
			file:       file,
		})
	}
	for base := range want {
		if !slices.ContainsFunc(sources, func(source versionTextSource) bool { return source.display == base }) {
			t.Errorf("the table names fixture %s, which testdata/versiontext does not hold", base)
		}
	}
	got := map[string][]string{}
	for _, finding := range newVersionTextScan(positions, sources, versionTextFixtureModule+"/versions").findings() {
		got[finding.path] = append(got[finding.path], finding.String())
	}
	for base, findings := range want {
		if !slices.Equal(got[base], findings) {
			t.Errorf("%s: the scan reports %q, want %q", base, got[base], findings)
		}
	}
}

func readVersionTextFile(t *testing.T, name string) []byte {
	t.Helper()
	content, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return content
}

// envoyModuleRoot is the directory of the go.mod that holds this package, and its module path.
func envoyModuleRoot(t *testing.T) (string, string) {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("working directory: %v", err)
	}
	for {
		if module, ok := goModulePath(t, dir); ok {
			return dir, module
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

// goModulePath is the module path of dir's go.mod, and false when dir holds none.
func goModulePath(t *testing.T, dir string) (string, bool) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if os.IsNotExist(err) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read %s/go.mod: %v", dir, err)
	}
	for line := range strings.Lines(string(content)) {
		if module, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.Trim(strings.TrimSpace(module), `"`), true
		}
	}
	t.Fatalf("%s/go.mod names no module", dir)
	return "", false
}

// moduleVersionTextSources parses every non-test Go file under root, skipping each testdata
// directory, each directory the go tool ignores (a name that starts with . or _) and the accessor
// package. A directory with a go.mod of its own (infra) is read under its own module path.
func moduleVersionTextSources(t *testing.T, positions *token.FileSet, root, module string) []versionTextSource {
	t.Helper()
	modules := map[string]string{".": module}
	var sources []versionTextSource
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			base := entry.Name()
			if rel != "." && (base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") || rel == versionTextAccessorDir) {
				return filepath.SkipDir
			}
			if rel != "." {
				if nested, ok := goModulePath(t, name); ok {
					modules[rel] = nested
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(positions, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		sources = append(sources, versionTextSource{importPath: versionTextImportPath(modules, path.Dir(rel)), display: rel, file: file})
		return nil
	})
	if err != nil {
		t.Fatalf("parse the module's source: %v", err)
	}
	return sources
}

// versionTextImportPath is the import path of the package in dir, relative to the module root:
// the path of the nearest module at or above it, and dir's path below that module's root.
func versionTextImportPath(modules map[string]string, dir string) string {
	for at := dir; ; at = path.Dir(at) {
		if module, ok := modules[at]; ok {
			if at == dir {
				return module
			}
			below := dir
			if at != "." {
				below = strings.TrimPrefix(dir, at+"/")
			}
			return module + "/" + below
		}
	}
}

// versionTextScan is the scan of one set of sources.
type versionTextScan struct {
	positions *token.FileSet
	accessor  string
	sources   []versionTextSource
	// values holds each package-level string constant and variable that is a literal or a `+` of
	// literals and names, by import path and name: a name declared in two files of one package
	// under different build tags has two.
	values map[string]map[string][]versionTextDeclaration
	// lists holds each package-level variable whose value is a composite literal, for the column
	// list of a CopyFrom.
	lists map[string]map[string]*ast.CompositeLit
	// structTypes holds each package-level type whose declaration is a struct, a slice, an array or
	// a map, by import path and name, with whether it is a struct: a literal of a struct type is a
	// struct literal whether or not it names its fields.
	structTypes map[string]map[string]bool
	resolved    map[ast.Expr][]versionTextValue
	resolving   map[ast.Expr]bool
}

type versionTextDeclaration struct {
	source *versionTextSource
	value  ast.Expr
}

func newVersionTextScan(positions *token.FileSet, sources []versionTextSource, accessor string) *versionTextScan {
	scan := &versionTextScan{
		positions:   positions,
		accessor:    accessor,
		sources:     sources,
		values:      map[string]map[string][]versionTextDeclaration{},
		lists:       map[string]map[string]*ast.CompositeLit{},
		structTypes: map[string]map[string]bool{},
		resolved:    map[ast.Expr][]versionTextValue{},
		resolving:   map[ast.Expr]bool{},
	}
	packages := map[string]string{}
	for _, source := range sources {
		packages[source.importPath] = source.file.Name.Name
	}
	for index := range scan.sources {
		source := &scan.sources[index]
		source.imports = map[string]string{}
		for _, spec := range source.file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			name := packages[imported]
			switch {
			case spec.Name != nil:
				name = spec.Name.Name
			case name == "":
				name = versionTextPackageName(imported)
			}
			source.imports[name] = imported
		}
		for _, declared := range source.file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if ok && general.Tok == token.TYPE {
				for _, spec := range general.Specs {
					declaredType := spec.(*ast.TypeSpec)
					switch declaredType.Type.(type) {
					case *ast.StructType, *ast.ArrayType, *ast.MapType:
						if scan.structTypes[source.importPath] == nil {
							scan.structTypes[source.importPath] = map[string]bool{}
						}
						_, isStruct := declaredType.Type.(*ast.StructType)
						scan.structTypes[source.importPath][declaredType.Name.Name] = isStruct
					}
				}
				continue
			}
			if !ok || (general.Tok != token.CONST && general.Tok != token.VAR) {
				continue
			}
			for _, spec := range general.Specs {
				values := spec.(*ast.ValueSpec)
				if len(values.Names) != len(values.Values) {
					continue
				}
				for index, name := range values.Names {
					value := values.Values[index]
					if list, ok := value.(*ast.CompositeLit); ok {
						if scan.lists[source.importPath] == nil {
							scan.lists[source.importPath] = map[string]*ast.CompositeLit{}
						}
						scan.lists[source.importPath][name.Name] = list
						continue
					}
					if !versionTextConstantShape(value) {
						continue
					}
					if scan.values[source.importPath] == nil {
						scan.values[source.importPath] = map[string][]versionTextDeclaration{}
					}
					scan.values[source.importPath][name.Name] = append(scan.values[source.importPath][name.Name], versionTextDeclaration{source: source, value: value})
				}
			}
		}
	}
	return scan
}

// versionTextPackageName is the name an import of a package outside the scanned sources binds:
// its last path element, or the one before a major version suffix (github.com/jackc/pgx/v5).
func versionTextPackageName(imported string) string {
	elements := strings.Split(imported, "/")
	name := elements[len(elements)-1]
	if len(elements) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = elements[len(elements)-2]
	}
	return name
}

// versionTextConstantShape is whether value is a literal or a `+` of literals and names, the
// values the table of package-level strings holds.
func versionTextConstantShape(value ast.Expr) bool {
	switch node := value.(type) {
	case *ast.BasicLit:
		return node.Kind == token.STRING
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		_, ok := node.X.(*ast.Ident)
		return ok
	case *ast.ParenExpr:
		return versionTextConstantShape(node.X)
	case *ast.BinaryExpr:
		return node.Op == token.ADD && versionTextConstantShape(node.X) && versionTextConstantShape(node.Y)
	}
	return false
}

// findings are the sites of every source outside the accessor, sorted by file and line.
func (s *versionTextScan) findings() []versionTextFinding {
	type key struct {
		path     string
		line     int
		function string
	}
	columns := map[key]map[string]bool{}
	expressions := map[key][]ast.Expr{}
	for index := range s.sources {
		source := &s.sources[index]
		if source.importPath == s.accessor {
			continue
		}
		record := func(at ast.Expr, function string, named map[string]bool) {
			site := key{path: source.display, line: s.positions.Position(at.Pos()).Line, function: function}
			if columns[site] == nil {
				columns[site] = map[string]bool{}
			}
			if !slices.Contains(expressions[site], at) {
				expressions[site] = append(expressions[site], at)
			}
			for column := range named {
				columns[site][column] = true
			}
		}
		for _, declared := range source.file.Decls {
			switch decl := declared.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					s.walk(source, collectVersionTextLocals(decl), decl, versionTextFunctionName(decl), record)
				}
			case *ast.GenDecl:
				if decl.Tok != token.CONST && decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					values := spec.(*ast.ValueSpec)
					names := make([]string, len(values.Names))
					for index, name := range values.Names {
						names[index] = name.Name
					}
					for index, value := range values.Values {
						name := strings.Join(names, ", ")
						if len(values.Values) == len(values.Names) {
							name = names[index]
						}
						s.walk(source, collectVersionTextLocals(value), value, name, record)
					}
				}
			}
		}
	}
	findings := make([]versionTextFinding, 0, len(columns))
	for site, named := range columns {
		finding := versionTextFinding{path: site.path, line: site.line, function: site.function}
		for column := range named {
			finding.columns = append(finding.columns, column)
		}
		sort.Strings(finding.columns)
		for _, expression := range expressions[site] {
			var text strings.Builder
			if err := printer.Fprint(&text, s.positions, expression); err != nil {
				text.Reset()
				fmt.Fprintf(&text, "<%T the printer refused: %v>", expression, err)
			}
			finding.texts = append(finding.texts, text.String())
		}
		findings = append(findings, finding)
	}
	sort.Slice(findings, func(left, right int) bool {
		if findings[left].path != findings[right].path {
			return findings[left].path < findings[right].path
		}
		if findings[left].line != findings[right].line {
			return findings[left].line < findings[right].line
		}
		return findings[left].function < findings[right].function
	})
	return findings
}

// versionTextFunctionName is a function's name, with its receiver's type for a method.
func versionTextFunctionName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	receiver := decl.Recv.List[0].Type
	for {
		switch node := receiver.(type) {
		case *ast.StarExpr:
			receiver = node.X
			continue
		case *ast.IndexExpr:
			receiver = node.X
			continue
		case *ast.IndexListExpr:
			receiver = node.X
			continue
		case *ast.Ident:
			return node.Name + "." + decl.Name.Name
		}
		return decl.Name.Name
	}
}

// walk evaluates each string expression under root, the largest one first: a `+` chain is one
// statement, and its parts are not statements of their own, but a part it cannot read (a call's
// arguments) is walked again for the strings inside it. It also reads each CopyFrom, each call it
// does not compose for a helper's arguments, and each composite literal for a pgx.Identifier and
// for a struct's fields.
func (s *versionTextScan) walk(source *versionTextSource, locals *versionTextLocals, root ast.Node, function string, record func(ast.Expr, string, map[string]bool)) {
	// copied holds the table of each CopyFrom under root, which copyFromColumns judges: ast.Inspect
	// reaches a call before its arguments.
	copied := map[ast.Expr]bool{}
	ast.Inspect(root, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if named := s.copyFromColumns(source, locals, call); len(named) > 0 {
				record(call, function, named)
			}
			judge := versionTextEvaluation{scan: s, source: source, locals: locals}
			if table, ok := judge.copyFromTable(call); ok {
				copied[table] = true
			}
		}
		expression, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		var unread []ast.Expr
		evaluation := versionTextEvaluation{scan: s, source: source, locals: locals, site: expression.Pos(), unread: &unread}
		if list, ok := expression.(*ast.CompositeLit); ok {
			if named := evaluation.identifierTable(list); len(named) > 0 && !copied[list] {
				record(list, function, named)
			}
			if named := evaluation.structFields(list); len(named) > 0 {
				record(list, function, named)
			}
		}
		values, ok := evaluation.value(expression)
		if !ok {
			if call, ok := expression.(*ast.CallExpr); ok {
				if named := evaluation.helperArguments(call); len(named) > 0 {
					record(call, function, named)
				}
			}
			return true
		}
		if named := versionTextViolations(values, expression.Pos()); len(named) > 0 {
			record(expression, function, named)
		}
		for _, part := range unread {
			s.walk(source, locals, part, function, record)
		}
		return false
	})
}

// versionTextPiece is a run of a text: its words, or a mark for a part the scan does not read,
// with the string expression that wrote it.
type versionTextPiece struct {
	text   string
	mark   byte
	origin token.Pos
}

const (
	// versionTextUnread marks a part that is not constant: a call, a parameter, a runtime value.
	versionTextUnread byte = 1
	// versionTextAccessor marks a constant or a call of the accessor package, whose SQL the scan
	// does not open.
	versionTextAccessor byte = 2
	// maxVersionTextAlternatives bounds the texts one expression evaluates to, where it names
	// local variables that are assigned more than one value.
	maxVersionTextAlternatives = 16
)

// versionTextValue is one text an expression can evaluate to.
type versionTextValue []versionTextPiece

// versionTextEvaluation evaluates the expressions of one source. site is the string expression
// being evaluated: each literal it holds is a piece of that site, and each constant or variable it
// names brings the pieces of that name's own site.
type versionTextEvaluation struct {
	scan   *versionTextScan
	source *versionTextSource
	locals *versionTextLocals
	site   token.Pos
	unread *[]ast.Expr
}

func (e versionTextEvaluation) value(expression ast.Expr) ([]versionTextValue, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return nil, false
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return nil, false
		}
		return []versionTextValue{{{text: text, origin: e.site}}}, true
	case *ast.ParenExpr:
		return e.value(node.X)
	case *ast.Ident:
		if e.locals != nil {
			if values, local := e.locals.value(e, node.Name); local {
				return values, values != nil
			}
		}
		return e.scan.packageValue(e.source.importPath, node.Name)
	case *ast.SelectorExpr:
		imported, ok := e.imported(node.X)
		if !ok {
			return nil, false
		}
		if imported == e.scan.accessor {
			return e.marked(versionTextAccessor), true
		}
		return e.scan.packageValue(imported, node.Sel.Name)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return nil, false
		}
		left, leftOK := e.value(node.X)
		right, rightOK := e.value(node.Y)
		if !leftOK && !rightOK {
			return nil, false
		}
		if !leftOK {
			left = e.unreadPart(node.X)
		}
		if !rightOK {
			right = e.unreadPart(node.Y)
		}
		return joinVersionTextValues(left, right), true
	case *ast.CallExpr:
		return e.call(node)
	}
	return nil, false
}

// imported is the import path a package name stands for in this source, where no local variable
// of the function takes the name.
func (e versionTextEvaluation) imported(expression ast.Expr) (string, bool) {
	name, ok := expression.(*ast.Ident)
	if !ok || (e.locals != nil && e.locals.declares(name.Name)) {
		return "", false
	}
	imported, ok := e.source.imports[name.Name]
	return imported, ok
}

func (e versionTextEvaluation) marked(mark byte) []versionTextValue {
	return []versionTextValue{{{mark: mark, origin: e.site}}}
}

// unreadPart is the placeholder of a part the scan cannot read, which the walk reads again for
// the strings inside it.
func (e versionTextEvaluation) unreadPart(part ast.Expr) []versionTextValue {
	if e.unread != nil {
		*e.unread = append(*e.unread, part)
	}
	return e.marked(versionTextUnread)
}

// call evaluates fmt.Sprintf, strings.Join of a literal list, and a call of the accessor package,
// whose SQL it does not open. Any other call is not text the scan reads.
func (e versionTextEvaluation) call(call *ast.CallExpr) ([]versionTextValue, bool) {
	function, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	imported, ok := e.imported(function.X)
	if !ok {
		return nil, false
	}
	switch {
	case imported == e.scan.accessor:
		for _, argument := range call.Args {
			e.unreadPart(argument)
		}
		return e.marked(versionTextAccessor), true
	case imported == "fmt" && function.Sel.Name == "Sprintf" && len(call.Args) > 0:
		return e.sprintf(call)
	case imported == "strings" && function.Sel.Name == "Join" && len(call.Args) == 2:
		list, ok := call.Args[0].(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		separator := e.part(call.Args[1])
		joined := []versionTextValue{{}}
		for index, element := range list.Elts {
			if index > 0 {
				joined = joinVersionTextValues(joined, separator)
			}
			joined = joinVersionTextValues(joined, e.part(element))
		}
		return joined, true
	}
	return nil, false
}

// part is an expression's texts, or the placeholder of one the scan cannot read.
func (e versionTextEvaluation) part(expression ast.Expr) []versionTextValue {
	if values, ok := e.value(expression); ok {
		return values
	}
	return e.unreadPart(expression)
}

// sprintf evaluates fmt.Sprintf: each verb of its format takes the text of its argument.
func (e versionTextEvaluation) sprintf(call *ast.CallExpr) ([]versionTextValue, bool) {
	formats, ok := e.value(call.Args[0])
	if !ok {
		return nil, false
	}
	arguments := make([][]versionTextValue, len(call.Args)-1)
	for index, argument := range call.Args[1:] {
		arguments[index] = e.part(argument)
	}
	var results []versionTextValue
	for _, format := range formats {
		result := []versionTextValue{{}}
		next := 0
		for _, piece := range format {
			if piece.mark != 0 {
				result = joinVersionTextValues(result, []versionTextValue{{piece}})
				continue
			}
			text := piece.text
			for {
				at := strings.IndexByte(text, '%')
				if at < 0 {
					result = joinVersionTextValues(result, []versionTextValue{{{text: text, origin: piece.origin}}})
					break
				}
				result = joinVersionTextValues(result, []versionTextValue{{{text: text[:at], origin: piece.origin}}})
				verb := at + 1
				for verb < len(text) && strings.IndexByte("+-# 0123456789.[]*", text[verb]) >= 0 {
					verb++
				}
				if verb >= len(text) {
					break
				}
				switch {
				case text[verb] == '%':
					result = joinVersionTextValues(result, []versionTextValue{{{text: "%", origin: piece.origin}}})
				case next < len(arguments):
					result = joinVersionTextValues(result, arguments[next])
					next++
				default:
					result = joinVersionTextValues(result, e.marked(versionTextUnread))
				}
				text = text[verb+1:]
			}
		}
		results = appendVersionTextValues(results, result)
	}
	return results, true
}

// joinVersionTextValues is every text of left followed by every text of right, at most
// maxVersionTextAlternatives of them.
func joinVersionTextValues(left, right []versionTextValue) []versionTextValue {
	joined := make([]versionTextValue, 0, min(len(left)*len(right), maxVersionTextAlternatives))
	for _, first := range left {
		for _, second := range right {
			if len(joined) == maxVersionTextAlternatives {
				return joined
			}
			joined = append(joined, append(slices.Clip(first), second...))
		}
	}
	return joined
}

func appendVersionTextValues(values, more []versionTextValue) []versionTextValue {
	for _, value := range more {
		if len(values) == maxVersionTextAlternatives {
			break
		}
		values = append(values, value)
	}
	return values
}

// fromSite is values with each piece written by site: the pieces a name brings into an expression
// are its declaration's, which reports what they hold on their own.
func fromSite(values []versionTextValue, site token.Pos) []versionTextValue {
	moved := make([]versionTextValue, len(values))
	for index, value := range values {
		moved[index] = make(versionTextValue, len(value))
		for at, piece := range value {
			piece.origin = site
			moved[index][at] = piece
		}
	}
	return moved
}

// packageValue is the texts of a package-level constant or variable.
func (s *versionTextScan) packageValue(importPath, name string) ([]versionTextValue, bool) {
	var values []versionTextValue
	for _, declared := range s.values[importPath][name] {
		values = appendVersionTextValues(values, s.declarationValue(declared))
	}
	return values, len(values) > 0
}

func (s *versionTextScan) declarationValue(declared versionTextDeclaration) []versionTextValue {
	if values, ok := s.resolved[declared.value]; ok {
		return values
	}
	site := declared.value.Pos()
	if s.resolving[declared.value] {
		return []versionTextValue{{{mark: versionTextUnread, origin: site}}}
	}
	s.resolving[declared.value] = true
	evaluation := versionTextEvaluation{scan: s, source: declared.source, site: site}
	values, ok := evaluation.value(declared.value)
	delete(s.resolving, declared.value)
	if !ok {
		values = []versionTextValue{{{mark: versionTextUnread, origin: site}}}
	}
	values = fromSite(values, site)
	s.resolved[declared.value] = values
	return values
}

// versionTextLocals are the names a function declares, with every value it assigns each one; a
// nil value is one the scan cannot read (a parameter, a call's result). The function's scopes are
// one: a name declared twice in it has the values of both.
type versionTextLocals struct {
	assigned map[string][]ast.Expr
	values   map[string][]versionTextValue
	visiting map[string]bool
}

func collectVersionTextLocals(root ast.Node) *versionTextLocals {
	locals := &versionTextLocals{assigned: map[string][]ast.Expr{}, values: map[string][]versionTextValue{}, visiting: map[string]bool{}}
	assign := func(name *ast.Ident, value ast.Expr) {
		if name.Name != "_" {
			locals.assigned[name.Name] = append(locals.assigned[name.Name], value)
		}
	}
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				assign(name, nil)
			}
		}
	}
	ast.Inspect(root, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncDecl:
			fields(node.Recv)
		case *ast.FuncType:
			fields(node.Params)
			fields(node.Results)
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				name, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				switch {
				case node.Tok != token.DEFINE && node.Tok != token.ASSIGN:
					// x += y keeps x's values; y is a string expression of its own.
					if _, declared := locals.assigned[name.Name]; !declared {
						assign(name, nil)
					}
				case len(node.Lhs) == len(node.Rhs):
					assign(name, node.Rhs[index])
				default:
					assign(name, nil)
				}
			}
		case *ast.ValueSpec:
			for index, name := range node.Names {
				switch {
				case len(node.Values) == len(node.Names):
					assign(name, node.Values[index])
				case len(node.Values) == 0:
					if _, declared := locals.assigned[name.Name]; !declared && name.Name != "_" {
						locals.assigned[name.Name] = nil
					}
				default:
					assign(name, nil)
				}
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{node.Key, node.Value} {
				if name, ok := target.(*ast.Ident); ok {
					assign(name, nil)
				}
			}
		}
		return true
	})
	return locals
}

func (l *versionTextLocals) declares(name string) bool {
	_, declared := l.assigned[name]
	return declared
}

// value is every text the function assigns name, each piece written by the assignment's own
// right-hand side, and nil when none of them is text; false when the function declares no such name.
func (l *versionTextLocals) value(e versionTextEvaluation, name string) ([]versionTextValue, bool) {
	assigned, declared := l.assigned[name]
	if !declared {
		return nil, false
	}
	if values, ok := l.values[name]; ok {
		return values, true
	}
	if l.visiting[name] {
		return nil, true
	}
	l.visiting[name] = true
	var values []versionTextValue
	known := false
	for _, expression := range assigned {
		if expression == nil {
			values = appendVersionTextValues(values, []versionTextValue{{{mark: versionTextUnread, origin: e.site}}})
			continue
		}
		site := expression.Pos()
		evaluation := versionTextEvaluation{scan: e.scan, source: e.source, locals: l, site: site}
		assignedValues, ok := evaluation.value(expression)
		if !ok {
			values = appendVersionTextValues(values, []versionTextValue{{{mark: versionTextUnread, origin: site}}})
			continue
		}
		known = true
		values = appendVersionTextValues(values, fromSite(assignedValues, site))
	}
	delete(l.visiting, name)
	if !known {
		values = nil
	}
	l.values[name] = values
	return values, true
}

// copyFromColumns is the version-text columns that a CopyFrom into
// pgx.Identifier{"artifact_versions"} names in its column list, and versionFormsTable for a
// CopyFrom into pgx.Identifier{"artifact_version_forms"}, whatever its columns. Where the scan
// cannot read the whole column list (a call such as the accessor's CopyColumns, a parameter, a
// local assigned anything but a literal, an element that is not plain text), the CopyFrom names
// the table itself, artifact_versions, as a helper's argument or a pgx.Identifier does.
func (s *versionTextScan) copyFromColumns(source *versionTextSource, locals *versionTextLocals, call *ast.CallExpr) map[string]bool {
	evaluation := versionTextEvaluation{scan: s, source: source, locals: locals, site: call.Pos()}
	table, ok := evaluation.copyFromTable(call)
	if !ok {
		return nil
	}
	names, ok := evaluation.value(table.Elts[len(table.Elts)-1])
	if !ok {
		return nil
	}
	if slices.ContainsFunc(names, func(name versionTextValue) bool { return versionTextPlain(name) == versionFormsTable }) {
		return map[string]bool{versionFormsTable: true}
	}
	if !slices.ContainsFunc(names, func(name versionTextValue) bool { return versionTextPlain(name) == "artifact_versions" }) {
		return nil
	}
	named := map[string]bool{}
	elements, whole := s.listElements(source, locals, call.Args[2])
	for _, column := range elements {
		values, ok := evaluation.value(column)
		if !ok || len(values) == 0 {
			whole = false
			continue
		}
		for _, value := range values {
			text := versionTextPlain(value)
			if text == "" {
				whole = false
			} else if name := strings.ToLower(text); versionTextColumns[name] {
				named[name] = true
			}
		}
	}
	if !whole {
		named["artifact_versions"] = true
	}
	return named
}

// copyFromTable is the table of a CopyFrom with a table and a column list whose table is a
// pgx.Identifier literal: the call copyFromColumns judges.
func (e versionTextEvaluation) copyFromTable(call *ast.CallExpr) (*ast.CompositeLit, bool) {
	function, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || function.Sel.Name != "CopyFrom" || len(call.Args) < 3 {
		return nil, false
	}
	table, ok := call.Args[1].(*ast.CompositeLit)
	if !ok || len(table.Elts) == 0 || !e.pgxIdentifier(table) {
		return nil, false
	}
	return table, true
}

// pgxIdentifier is whether list is an Identifier of a package imported from github.com/jackc/pgx.
func (e versionTextEvaluation) pgxIdentifier(list *ast.CompositeLit) bool {
	identifier, ok := list.Type.(*ast.SelectorExpr)
	if !ok || identifier.Sel.Name != "Identifier" {
		return false
	}
	imported, ok := e.imported(identifier.X)
	return ok && strings.HasPrefix(imported, "github.com/jackc/pgx")
}

// versionTextTableName is whether name is artifact_versions or versionFormsTable.
func versionTextTableName(name string) bool {
	return name == "artifact_versions" || name == versionFormsTable
}

// identifierTable is the table a pgx.Identifier names where one of its elements is exactly
// artifact_versions or versionFormsTable.
func (e versionTextEvaluation) identifierTable(list *ast.CompositeLit) map[string]bool {
	if !e.pgxIdentifier(list) {
		return nil
	}
	var named map[string]bool
	for _, element := range list.Elts {
		values, _ := e.value(element)
		for _, value := range values {
			if text := versionTextPlain(value); versionTextTableName(text) {
				if named == nil {
					named = map[string]bool{}
				}
				named[text] = true
			}
		}
	}
	return named
}

// helperArguments is, for a call the evaluation does not compose, the table one of its arguments
// is exactly, artifact_versions or versionFormsTable, with each version-text column that another
// argument, or an element of the list another argument is, is exactly: the helper builds SQL of
// them that the scan does not follow. A CopyFrom into a pgx.Identifier literal is
// copyFromColumns's to read.
func (e versionTextEvaluation) helperArguments(call *ast.CallExpr) map[string]bool {
	if _, judged := e.copyFromTable(call); judged {
		return nil
	}
	var tables, columns []string
	for _, argument := range call.Args {
		values, _ := e.value(argument)
		for _, value := range values {
			text := versionTextPlain(value)
			if versionTextTableName(text) {
				tables = append(tables, text)
			} else if column := strings.ToLower(text); versionTextColumns[column] {
				columns = append(columns, column)
			}
		}
		elements, _ := e.scan.listElements(e.source, e.locals, argument)
		for _, element := range elements {
			values, _ := e.value(element)
			for _, value := range values {
				if column := strings.ToLower(versionTextPlain(value)); versionTextColumns[column] {
					columns = append(columns, column)
				}
			}
		}
	}
	if len(tables) == 0 {
		return nil
	}
	named := map[string]bool{}
	for _, name := range tables {
		named[name] = true
	}
	for _, name := range columns {
		named[name] = true
	}
	return named
}

// structFields is the tables and the version-text columns a struct literal names in two different
// string fields: artifact_versions or versionFormsTable as a word of one field, and a version-text
// column as a word of another.
func (e versionTextEvaluation) structFields(list *ast.CompositeLit) map[string]bool {
	if !e.structLiteral(list) {
		return nil
	}
	fieldTables := make([][]string, len(list.Elts))
	fieldColumns := make([][]string, len(list.Elts))
	for index, element := range list.Elts {
		if field, ok := element.(*ast.KeyValueExpr); ok {
			element = field.Value
		}
		values, _ := e.value(element)
		for _, value := range values {
			for _, word := range versionTextWords(value) {
				if versionTextTableName(word) {
					fieldTables[index] = append(fieldTables[index], word)
				} else if versionTextColumns[word] {
					fieldColumns[index] = append(fieldColumns[index], word)
				}
			}
		}
	}
	var named map[string]bool
	for tableField, tables := range fieldTables {
		for columnField, columns := range fieldColumns {
			if tableField == columnField || len(tables) == 0 || len(columns) == 0 {
				continue
			}
			if named == nil {
				named = map[string]bool{}
			}
			for _, name := range tables {
				named[name] = true
			}
			for _, name := range columns {
				named[name] = true
			}
		}
	}
	return named
}

// structLiteral is whether list is a struct literal: of a struct type, or, where the sources do
// not declare its type a slice, an array or a map, with each element keyed by a field's name. A
// list of statements is no struct literal.
func (e versionTextEvaluation) structLiteral(list *ast.CompositeLit) bool {
	switch node := list.Type.(type) {
	case *ast.StructType:
		return true
	case *ast.ArrayType, *ast.MapType:
		return false
	case *ast.Ident:
		if isStruct, declared := e.scan.structTypes[e.source.importPath][node.Name]; declared {
			return isStruct
		}
	case *ast.SelectorExpr:
		if imported, ok := e.imported(node.X); ok {
			if isStruct, declared := e.scan.structTypes[imported][node.Sel.Name]; declared {
				return isStruct
			}
		}
	}
	for _, element := range list.Elts {
		field, ok := element.(*ast.KeyValueExpr)
		if !ok {
			return false
		}
		if _, ok := field.Key.(*ast.Ident); !ok {
			return false
		}
	}
	return len(list.Elts) > 0
}

// versionTextWords is each word of the text value holds where the scan reads it: a part it does
// not read names nothing.
func versionTextWords(value versionTextValue) []string {
	var text strings.Builder
	for _, piece := range value {
		if piece.mark != 0 {
			text.WriteByte(' ')
			continue
		}
		text.WriteString(piece.text)
	}
	var words []string
	for _, token := range lexVersionTextSQL(text.String()) {
		if token.kind == versionTextWord {
			words = append(words, token.text)
		}
	}
	return words
}

// versionTextPlain is a text whose every piece the scan reads, and "" for one with a placeholder.
func versionTextPlain(value versionTextValue) string {
	var text strings.Builder
	for _, piece := range value {
		if piece.mark != 0 {
			return ""
		}
		text.WriteString(piece.text)
	}
	return text.String()
}

// listElements is the elements of a composite literal, or of the composite literals a local or
// package-level variable it names is assigned, and whether they are the whole list: not for any
// other expression, nor for a local with any value that is not a literal (a parameter, a call's
// result, an append).
func (s *versionTextScan) listElements(source *versionTextSource, locals *versionTextLocals, expression ast.Expr) ([]ast.Expr, bool) {
	switch node := expression.(type) {
	case *ast.CompositeLit:
		return node.Elts, true
	case *ast.Ident:
		if locals != nil && locals.declares(node.Name) {
			var elements []ast.Expr
			whole := true
			for _, assigned := range locals.assigned[node.Name] {
				list, ok := assigned.(*ast.CompositeLit)
				if !ok {
					whole = false
					continue
				}
				elements = append(elements, list.Elts...)
			}
			return elements, whole
		}
		if list, ok := s.lists[source.importPath][node.Name]; ok {
			return list.Elts, true
		}
	case *ast.SelectorExpr:
		evaluation := versionTextEvaluation{scan: s, source: source, locals: locals}
		if imported, ok := evaluation.imported(node.X); ok {
			if list, ok := s.lists[imported][node.Sel.Name]; ok {
				return list.Elts, true
			}
		}
	}
	return nil, false
}

// versionTextViolations is the version-text columns each text of a string expression at site
// names of artifact_versions, and versionFormsTable where the text names it as a relation, leaving
// out each one whose relation and column are both written by one other site, which reports it
// itself.
func versionTextViolations(values []versionTextValue, site token.Pos) map[string]bool {
	var named map[string]bool
	for _, value := range values {
		var text strings.Builder
		starts := make([]int, len(value))
		for index, piece := range value {
			starts[index] = text.Len()
			switch piece.mark {
			case versionTextUnread:
				text.WriteString(" \x01 ")
			case versionTextAccessor:
				text.WriteString(" \x02 ")
			default:
				text.WriteString(piece.text)
			}
		}
		sql := text.String()
		var violations []versionTextViolation
		if lower := strings.ToLower(sql); strings.Contains(lower, "artifact_versions") || strings.Contains(lower, versionFormsTable) {
			violations = readVersionTextSQL(sql).violations
		}
		origin := func(span [2]int) token.Pos {
			first := sort.Search(len(starts), func(index int) bool { return starts[index] > span[0] }) - 1
			last := sort.Search(len(starts), func(index int) bool { return starts[index] >= span[1] }) - 1
			for index := first + 1; index <= last; index++ {
				if value[index].origin != value[first].origin {
					return site
				}
			}
			return value[first].origin
		}
		for _, violation := range violations {
			if from := origin(violation.column); from != site && from == origin(violation.relation) {
				continue
			}
			if named == nil {
				named = map[string]bool{}
			}
			named[violation.name] = true
		}
	}
	return named
}

// The SQL reader. It reads a text as a sequence of tokens, with each parenthesis that opens a
// query (select, with, values, insert, update, delete, table) a block, each block split into
// scopes at `;`, union, intersect and except, and each scope with the relations its from-items
// bind. It reads only what the violations need: it never decides that a text is SQL, and a text
// that is not is a text with no relation.

// The kinds of a versionTextToken.
const (
	versionTextWord byte = iota + 1
	versionTextPunct
	versionTextQuoted
	versionTextNumber
	versionTextParam
	versionTextUnreadToken
	versionTextAccessorToken
)

// versionTextToken is one token of a text: a word (lowercased; a quoted identifier as written), a
// punctuation mark, a quoted string, a number, a parameter, or the mark of a part the scan does
// not read, with its byte offsets in the text.
type versionTextToken struct {
	kind  byte
	text  string
	start int
	end   int
}

// versionTextReserved are the words that end a from-item, so none is taken for an alias.
var versionTextReserved = func() map[string]bool {
	reserved := map[string]bool{}
	for _, word := range strings.Fields(`add all alter and any array as asc between by case column conflict constraint
		cross default delete desc distinct do drop else end except exists false fetch filter for from full group having
		if ilike in inner insert intersect into is join lateral left like limit natural not nothing null nulls offset on
		only or order outer over partition returning right select set similar some stdin stdout table tablesample then
		to true union update using values when where window with within`) {
		reserved[word] = true
	}
	return reserved
}()

// versionTextRelation is a relation a scope binds: its alias (the table's name where it has none),
// and whether it is artifact_versions itself (relation is the token that names it) or a derived
// table or CTE (derived is the parenthesis of its query).
type versionTextRelation struct {
	alias    string
	versions bool
	relation int
	derived  int
}

// versionTextScope is one query of a block: the block's open parenthesis (-1 for the whole text),
// the scope the block is written in, its first token, the tokens written in it at its own level,
// and the relations its from-items bind.
type versionTextScope struct {
	block     int
	parent    int
	first     int
	tokens    []int
	relations []versionTextRelation
}

// derivedVersionText is what a derived table passes on from artifact_versions: relation is the
// token of the artifact_versions it reads (-1 for none); all, that its select list passes every
// column (`*`, `v.*`); open, that its select list holds a part the scan cannot read; text, each
// output column by name and whether it is a version-text column passed through.
type derivedVersionText struct {
	relation int
	all      bool
	open     bool
	text     map[string]bool
}

// versionTextViolation is one read of a version-text column (name, or `*`): the byte spans of the
// token that names the column and of the artifact_versions it is read from.
type versionTextViolation struct {
	name     string
	column   [2]int
	relation [2]int
}

// versionTextSQL is one text read as SQL. By token: group is the innermost open parenthesis around
// it (-1 for none), blockOf the innermost one that opens a query, scopeOf its scope, and bound
// whether it names a relation, an alias or a CTE rather than a column. closing is each open
// parenthesis's close, block whether it opens a query, ctes each block's CTEs by name, and
// derived what each derived table passes on.
type versionTextSQL struct {
	tokens     []versionTextToken
	group      []int
	closing    map[int]int
	block      map[int]bool
	blockOf    []int
	scopeOf    []int
	scopes     []versionTextScope
	bound      []bool
	ctes       map[int]map[string]int
	derived    map[int]*derivedVersionText
	violations []versionTextViolation
}

func readVersionTextSQL(text string) *versionTextSQL {
	a := &versionTextSQL{
		tokens:  lexVersionTextSQL(text),
		closing: map[int]int{},
		block:   map[int]bool{},
		ctes:    map[int]map[string]int{},
		derived: map[int]*derivedVersionText{},
	}
	count := len(a.tokens)
	a.group = make([]int, count)
	a.blockOf = make([]int, count)
	a.scopeOf = make([]int, count)
	a.bound = make([]bool, count)
	var open []int
	for index := range a.tokens {
		top := -1
		if len(open) > 0 {
			top = open[len(open)-1]
		}
		a.group[index] = top
		switch {
		case a.punct(index, "("):
			open = append(open, index)
			a.closing[index] = count
			a.block[index] = slices.Contains([]string{"select", "with", "values", "insert", "update", "delete", "table"}, a.word(index+1))
		case a.punct(index, ")") && len(open) > 0:
			a.closing[top] = index
			open = open[:len(open)-1]
			a.group[index] = -1
			if len(open) > 0 {
				a.group[index] = open[len(open)-1]
			}
		}
	}
	segments := map[int]int{}
	ids := map[[2]int]int{}
	for index := range a.tokens {
		block := a.group[index]
		for block >= 0 && !a.block[block] {
			block = a.group[block]
		}
		a.blockOf[index] = block
		separator := a.group[index] == block && (a.punct(index, ";") || slices.Contains([]string{"union", "intersect", "except"}, a.word(index)))
		if separator {
			segments[block]++
		}
		key := [2]int{block, segments[block]}
		id, ok := ids[key]
		if !ok {
			parent := -1
			if block >= 0 {
				parent = a.scopeOf[block]
			}
			id = len(a.scopes)
			ids[key] = id
			a.scopes = append(a.scopes, versionTextScope{block: block, parent: parent, first: -1})
		}
		a.scopeOf[index] = id
		if a.group[index] == block {
			a.scopes[id].tokens = append(a.scopes[id].tokens, index)
			if a.scopes[id].first < 0 && !separator {
				a.scopes[id].first = index
			}
		}
	}
	for id := range a.scopes {
		a.readCTEs(id)
	}
	for id := range a.scopes {
		a.readRelations(id)
	}
	a.readColumns()
	return a
}

func lexVersionTextSQL(text string) []versionTextToken {
	var tokens []versionTextToken
	identifier := func(c byte) bool {
		return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
	}
	for at := 0; at < len(text); {
		c := text[at]
		start := at
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			at++
		case c == '-' && at+1 < len(text) && text[at+1] == '-':
			for at < len(text) && text[at] != '\n' {
				at++
			}
		case c == '/' && at+1 < len(text) && text[at+1] == '*':
			end := strings.Index(text[at+2:], "*/")
			if end < 0 {
				at = len(text)
			} else {
				at += end + 4
			}
		case c == '\'':
			at++
			for at < len(text) {
				if text[at] == '\'' {
					if at+1 < len(text) && text[at+1] == '\'' {
						at += 2
						continue
					}
					at++
					break
				}
				at++
			}
			tokens = append(tokens, versionTextToken{kind: versionTextQuoted, start: start, end: at})
		case c == '"':
			end := strings.IndexByte(text[at+1:], '"')
			if end < 0 {
				at = len(text)
			} else {
				at += end + 2
			}
			tokens = append(tokens, versionTextToken{kind: versionTextWord, text: strings.Trim(text[start:at], `"`), start: start, end: at})
		case identifier(c) && (c < '0' || c > '9'):
			for at < len(text) && identifier(text[at]) {
				at++
			}
			tokens = append(tokens, versionTextToken{kind: versionTextWord, text: strings.ToLower(text[start:at]), start: start, end: at})
		case c >= '0' && c <= '9':
			for at < len(text) && (identifier(text[at]) || text[at] == '.') {
				at++
			}
			tokens = append(tokens, versionTextToken{kind: versionTextNumber, text: text[start:at], start: start, end: at})
		case c == '$' && at+1 < len(text) && text[at+1] >= '0' && text[at+1] <= '9':
			at++
			for at < len(text) && text[at] >= '0' && text[at] <= '9' {
				at++
			}
			tokens = append(tokens, versionTextToken{kind: versionTextParam, text: text[start:at], start: start, end: at})
		case c == ':' && at+1 < len(text) && text[at+1] == ':':
			at += 2
			tokens = append(tokens, versionTextToken{kind: versionTextPunct, text: "::", start: start, end: at})
		case c == '\x01':
			at++
			tokens = append(tokens, versionTextToken{kind: versionTextUnreadToken, start: start, end: at})
		case c == '\x02':
			at++
			tokens = append(tokens, versionTextToken{kind: versionTextAccessorToken, start: start, end: at})
		default:
			at++
			tokens = append(tokens, versionTextToken{kind: versionTextPunct, text: text[start:at], start: start, end: at})
		}
	}
	return tokens
}

func (a *versionTextSQL) word(index int) string {
	if index < 0 || index >= len(a.tokens) || a.tokens[index].kind != versionTextWord {
		return ""
	}
	return a.tokens[index].text
}

func (a *versionTextSQL) punct(index int, text string) bool {
	return index >= 0 && index < len(a.tokens) && a.tokens[index].kind == versionTextPunct && a.tokens[index].text == text
}

// alias is whether the token at index can be an alias: a word that is not reserved.
func (a *versionTextSQL) alias(index int) bool {
	word := a.word(index)
	return word != "" && !versionTextReserved[word]
}

// level is whether the token at index is written in its block itself, not inside a function's
// or an expression's parentheses.
func (a *versionTextSQL) level(index int) bool {
	return a.group[index] == a.blockOf[index]
}

func (a *versionTextSQL) span(index int) [2]int {
	return [2]int{a.tokens[index].start, a.tokens[index].end}
}

// readCTEs reads the WITH list a scope starts with: each name binds the query in its parentheses
// for the block's scopes and those nested in them.
func (a *versionTextSQL) readCTEs(id int) {
	at := a.scopes[id].first
	if at < 0 || a.word(at) != "with" {
		return
	}
	at++
	if a.word(at) == "recursive" {
		at++
	}
	for a.alias(at) {
		name := a.word(at)
		a.bound[at] = true
		at++
		if a.punct(at, "(") && !a.block[at] {
			at = a.closing[at] + 1
		}
		if a.word(at) != "as" {
			return
		}
		at++
		if a.word(at) == "not" {
			at++
		}
		if a.word(at) == "materialized" {
			at++
		}
		if !a.punct(at, "(") {
			return
		}
		block := a.scopes[id].block
		if a.ctes[block] == nil {
			a.ctes[block] = map[string]int{}
		}
		a.ctes[block][name] = at
		at = a.closing[at] + 1
		if !a.punct(at, ",") {
			return
		}
		at++
	}
}

func (a *versionTextSQL) cte(name string, id int) (int, bool) {
	for scope := id; scope >= 0; scope = a.scopes[scope].parent {
		if paren, ok := a.ctes[a.scopes[scope].block][name]; ok {
			return paren, true
		}
	}
	return 0, false
}

// readRelations reads the from-items of a scope: after from (not `is distinct from`), join and
// using, with each one after a comma; after insert into, update (not `for update` or `do update`),
// table, copy and truncate.
func (a *versionTextSQL) readRelations(id int) {
	for _, at := range a.scopes[id].tokens {
		switch a.word(at) {
		case "from", "join", "using":
			if a.word(at-1) == "distinct" {
				continue
			}
			for next := a.relation(at+1, id, "from", false); a.punct(next, ",") && a.level(next) && a.scopeOf[next] == id; {
				next = a.relation(next+1, id, "from", false)
			}
		case "into":
			if prior := a.word(at - 1); prior == "insert" || prior == "merge" {
				a.relation(at+1, id, "into", false)
			}
		case "update":
			if !slices.Contains([]string{"for", "key", "do", "no", "share"}, a.word(at-1)) {
				a.relation(at+1, id, "update", false)
			}
		case "table":
			a.relation(at+1, id, "table", at == a.scopes[id].first)
		case "copy", "truncate":
			a.relation(at+1, id, a.word(at), false)
		}
	}
}

// relation reads the from-item at index and binds it in scope id; it returns the index after it.
// A function in FROM (unnest(...) as copied(pattern)), and a part the scan cannot read, binds an
// alias that names no relation the scan follows.
func (a *versionTextSQL) relation(at, id int, keyword string, statement bool) int {
	for a.word(at) == "only" || a.word(at) == "lateral" {
		at++
	}
	if at >= len(a.tokens) {
		return at
	}
	relation := versionTextRelation{relation: -1, derived: -1}
	followed := true
	switch {
	case a.punct(at, "("):
		if !a.block[at] {
			return a.closing[at] + 1
		}
		relation.derived = at
		at = a.closing[at] + 1
	case a.alias(at):
		name, named := a.word(at), at
		a.bound[at] = true
		at++
		for a.punct(at, ".") && a.word(at+1) != "" {
			name, named = a.word(at+1), at+1
			a.bound[at+1] = true
			at += 2
		}
		if a.punct(at, "(") && keyword == "from" {
			followed = false
			at = a.closing[at] + 1
			break
		}
		relation.alias = name
		switch name {
		case "artifact_versions":
			relation.versions, relation.relation = true, named
		case versionFormsTable:
			// Every column of the table describes a version's text, so to name it as a relation is
			// to read or write version text.
			a.violations = append(a.violations, versionTextViolation{name: versionFormsTable, column: a.span(named), relation: a.span(named)})
		default:
			if paren, ok := a.cte(name, id); ok {
				relation.derived = paren
			}
		}
	case a.tokens[at].kind == versionTextUnreadToken || a.tokens[at].kind == versionTextAccessorToken:
		at++
		followed = false
	default:
		return at
	}
	if a.word(at) == "as" {
		at++
	}
	if a.alias(at) {
		relation.alias = a.word(at)
		a.bound[at] = true
		at++
		if a.punct(at, "(") && !a.block[at] {
			for inside := at + 1; inside < a.closing[at] && inside < len(a.tokens); inside++ {
				a.bound[inside] = true
			}
			at = a.closing[at] + 1
		}
	}
	if !followed {
		return at
	}
	a.scopes[id].relations = append(a.scopes[id].relations, relation)
	if relation.versions {
		if keyword == "into" {
			a.scopes[id].relations = append(a.scopes[id].relations, versionTextRelation{alias: "excluded", versions: true, relation: relation.relation, derived: -1})
		}
		// TABLE artifact_versions, and COPY of the table with no column list, are every column.
		if (keyword == "table" && statement) || (keyword == "copy" && !a.punct(at, "(")) {
			a.violations = append(a.violations, versionTextViolation{name: "*", column: a.span(relation.relation), relation: a.span(relation.relation)})
		}
	}
	return at
}

// reads is the token of the artifact_versions whose column a read of column (or of `*`) through
// relation reads, or -1 where the read reads no version text.
func (a *versionTextSQL) reads(relation versionTextRelation, column string) int {
	if relation.versions {
		return relation.relation
	}
	if relation.derived < 0 {
		return -1
	}
	derived := a.derivedOf(relation.derived)
	if derived.relation < 0 {
		return -1
	}
	passes, named := derived.text[column]
	switch {
	case column == "*":
		passes = derived.all || derived.open
		for _, text := range derived.text {
			passes = passes || text
		}
	case !named:
		passes = derived.all || derived.open
	}
	if passes {
		return derived.relation
	}
	return -1
}

// derivedOf reads what the query in the parenthesis at paren passes on from artifact_versions.
func (a *versionTextSQL) derivedOf(paren int) *derivedVersionText {
	if derived, ok := a.derived[paren]; ok {
		return derived
	}
	derived := &derivedVersionText{relation: -1, text: map[string]bool{}}
	a.derived[paren] = derived
	first := -1
	for id := range a.scopes {
		if a.scopes[id].block != paren {
			continue
		}
		if first < 0 {
			first = id
		}
		for _, relation := range a.scopes[id].relations {
			if derived.relation < 0 {
				if relation.versions {
					derived.relation = relation.relation
				} else if relation.derived >= 0 {
					derived.relation = a.derivedOf(relation.derived).relation
				}
			}
		}
	}
	if derived.relation >= 0 {
		a.readSelectList(first, derived)
	}
	return derived
}

// readSelectList reads the output columns of scope id's select list into derived.
func (a *versionTextSQL) readSelectList(id int, derived *derivedVersionText) {
	tokens := a.scopes[id].tokens
	start := slices.IndexFunc(tokens, func(at int) bool { return a.word(at) == "select" })
	if start < 0 {
		return
	}
	var items [][2]int
	begin := tokens[start] + 1
	if a.word(begin) == "distinct" {
		begin++
		if a.word(begin) == "on" && a.punct(begin+1, "(") {
			begin = a.closing[begin+1] + 1
		}
	} else if a.word(begin) == "all" {
		begin++
	}
	end := tokens[len(tokens)-1] + 1
	for _, at := range tokens[start+1:] {
		if at < begin {
			continue
		}
		if slices.Contains([]string{"from", "into", "where", "group", "having", "order", "limit", "offset", "window", "for"}, a.word(at)) {
			end = at
			break
		}
		if a.punct(at, ",") {
			items = append(items, [2]int{begin, at})
			begin = at + 1
		}
	}
	items = append(items, [2]int{begin, end})
	for _, item := range items {
		a.readOutput(id, item[0], item[1], derived)
	}
}

func (a *versionTextSQL) readOutput(id, begin, end int, derived *derivedVersionText) {
	switch count := end - begin; {
	case count <= 0:
		return
	case count == 1 && a.punct(begin, "*"):
		derived.all = true
		return
	case count == 3 && a.word(begin) != "" && a.punct(begin+1, ".") && a.punct(begin+2, "*"):
		if relation := a.resolve(a.word(begin), id); relation != nil && a.reads(*relation, "*") >= 0 {
			derived.all = true
		}
		return
	}
	name, expression := "", end
	if end-begin >= 2 && a.alias(end-1) {
		switch prior := end - 2; {
		case a.word(prior) == "as":
			name, expression = a.word(end-1), prior
		case a.alias(prior) || a.punct(prior, ")") || a.tokens[prior].kind == versionTextQuoted:
			name, expression = a.word(end-1), end-1
		}
	}
	column, passes := "", false
	switch {
	case expression-begin == 3 && a.word(begin) != "" && a.punct(begin+1, ".") && a.word(begin+2) != "":
		column = a.word(begin + 2)
		if relation := a.resolve(a.word(begin), id); relation != nil && versionTextColumns[column] {
			passes = a.reads(*relation, column) >= 0
		}
	case expression-begin == 1 && a.word(begin) != "":
		column = a.word(begin)
		for _, relation := range a.scopes[id].relations {
			passes = passes || (versionTextColumns[column] && a.reads(relation, column) >= 0)
		}
	}
	if name == "" {
		name = column
	}
	if name == "" {
		for at := begin; at < expression; at++ {
			derived.open = derived.open || a.tokens[at].kind == versionTextUnreadToken
		}
		return
	}
	derived.text[name] = derived.text[name] || passes
}

// resolve is the relation alias names in scope id or a scope around it.
func (a *versionTextSQL) resolve(alias string, id int) *versionTextRelation {
	for scope := id; scope >= 0; scope = a.scopes[scope].parent {
		relations := a.scopes[scope].relations
		for index := len(relations) - 1; index >= 0; index-- {
			if relations[index].alias == alias {
				return &relations[index]
			}
		}
	}
	return nil
}

// readColumns finds each version-text column the text names of artifact_versions, and each star
// that selects one.
func (a *versionTextSQL) readColumns() {
	add := func(name string, at, relation int) {
		a.violations = append(a.violations, versionTextViolation{name: name, column: a.span(at), relation: a.span(relation)})
	}
	for at, token := range a.tokens {
		column := token.kind == versionTextWord && versionTextColumns[token.text]
		star := a.punct(at, "*")
		if !column && !star {
			continue
		}
		name := token.text
		if a.punct(at-1, ".") && a.word(at-2) != "" {
			qualifier := a.word(at - 2)
			if qualifier == "artifact_versions" {
				for _, scope := range a.scopes {
					if index := slices.IndexFunc(scope.relations, func(relation versionTextRelation) bool { return relation.versions }); index >= 0 {
						add(name, at, scope.relations[index].relation)
						break
					}
				}
				continue
			}
			if relation := a.resolve(qualifier, a.scopeOf[at]); relation != nil {
				if read := a.reads(*relation, name); read >= 0 {
					add(name, at, read)
				}
			}
			continue
		}
		if column && (a.bound[at] || a.punct(at+1, ".") || a.punct(at+1, "(") || a.word(at-1) == "as" || a.punct(at-1, "::")) {
			continue
		}
		if star {
			listed := a.punct(at-1, ",") || slices.Contains([]string{"select", "distinct", "all", "returning"}, a.word(at-1))
			if !a.level(at) || !listed {
				continue
			}
		}
		for _, relation := range a.scopes[a.scopeOf[at]].relations {
			if read := a.reads(relation, name); read >= 0 {
				add(name, at, read)
				break
			}
		}
	}
}

// The SQL objects that read version text. TestEverySQLObjectThatReadsVersionTextIsAnAccessorFunctionOrPinned
// reads every function of schema public, and every trigger on artifact_versions and on
// artifact_version_forms. A function reads version text where its body names a version-text
// column as a word and also names artifact_versions, or is a trigger function attached to either
// table, or names artifact_version_forms at all, every column of which describes a version's text.
// Each such function is an accessor function or a pinned reader; each accessor function and each
// pinned reader, read or not by that rule, has the body of its pin; and each trigger is pinned. So
// a new read added to any of them, or a new object that reads, fails the test.

// versionTextAccessorFunctions are the accessor's SQL functions, each by the md5 of its prosrc.
var versionTextAccessorFunctions = map[string]string{
	"artifact_version_text":           "0b965a52b67fd892934e17c30fd464c1",
	"artifact_version_search":         "1a84c8088adc1535a3c8f5b19fab39e5",
	"artifact_version_text_sha256":    "0dc6268b8e15037eebe453a20d488d57",
	"artifact_versions_search":        "6c4473abb0a915466d1f2ce360999da8",
	"artifact_versions_issues_search": "e0a724bd713da695e88fbc5ef1820b8b",
}

// versionTextPinnedReaders are the SQL functions that read version text and stay as they are, each
// by the md5 of its prosrc, with the reason it stays.
var versionTextPinnedReaders = map[string]struct{ md5, reason string }{
	"issue_embedding_spec": {
		md5:    "5621ca9febdbb132063030088a349ff0",
		reason: "it reads the newest version, which every form keeps whole; changing it would empty embedding_issue_sources",
	},
	"search_coverage_issue_refresh": {
		md5:    "e7c1aeadd1cd63c2f1be9d6385d372ad",
		reason: "it reads text only through issue_embedding_spec",
	},
	"artifact_versions_document_search": {
		md5:    "5da9d6cb2ff1e9afe31a3d6438ed32d6",
		reason: "it reads new.search of a whole row, under its trigger's when (new.markdown is not null)",
	},
	"search_upkeep_artifact_versions_mark": {
		md5: "9a9d23456f2ae90054a0bdff7d0cd4a8",
		reason: "it keeps an issue_text mark's text from old.markdown and old_rows.markdown before the row changes or goes, " +
			"where no accessor read could rebuild a deleted row; a mark names its issue's newest version, which every form keeps whole, " +
			"and the update of markdown that makes a row a delta runs this function, which keeps the whole text then",
	},
	"search_upkeep_preserve_truncated_markdown": {
		md5: "9ff089d0a480bf1b01db46a7598994ab",
		reason: "before a truncate it keeps the text of each issue_text mark's version, which is whole, or became a delta " +
			"only after search_upkeep_artifact_versions_mark kept its whole text, which this insert leaves as it is",
	},
}

// versionTextPinnedTriggers are the triggers on artifact_versions and on artifact_version_forms,
// each by its exact pg_get_triggerdef: a row trigger on an insert of a whole row or on an update of
// markdown, a statement trigger that counts the table's rows, a trigger whose function is a pinned
// reader (search upkeep's, which keep a mark's text before its version row changes or goes), or a
// row trigger whose function reads no version text (artifact_versions_question_revisions moves the
// question-map revisions of the row's document and of its (artifact_id, number) slot, and its WHEN
// compares old.markdown with new.markdown alone, so a delta row's write moves them as a whole row's
// does; task_progress_owe_versions reads the newest version's number alone). No trigger is on
// artifact_version_forms.
var versionTextPinnedTriggers = map[string]string{
	"artifact_versions_block_index_owed":              `CREATE TRIGGER artifact_versions_block_index_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION document_block_versions_owe()`,
	"artifact_versions_document_search":               `CREATE TRIGGER artifact_versions_document_search AFTER INSERT OR UPDATE OF markdown, search ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION artifact_versions_document_search()`,
	"artifact_versions_issue_embeddings_enqueue":      `CREATE TRIGGER artifact_versions_issue_embeddings_enqueue AFTER INSERT ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION embeddings_enqueue_issue_spec()`,
	"artifact_versions_issues_search":                 `CREATE TRIGGER artifact_versions_issues_search AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION artifact_versions_issues_search()`,
	"artifact_versions_question_revisions_changed":    `CREATE TRIGGER artifact_versions_question_revisions_changed AFTER UPDATE OF artifact_id, number, markdown ON public.artifact_versions FOR EACH ROW WHEN (((old.artifact_id IS DISTINCT FROM new.artifact_id) OR (old.number IS DISTINCT FROM new.number) OR (old.markdown IS DISTINCT FROM new.markdown))) EXECUTE FUNCTION artifact_versions_question_revisions()`,
	"artifact_versions_question_revisions_written":    `CREATE TRIGGER artifact_versions_question_revisions_written AFTER INSERT OR DELETE ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION artifact_versions_question_revisions()`,
	"artifact_versions_refs_forms_owed":               `CREATE TRIGGER artifact_versions_refs_forms_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION refs_forms_owe_version()`,
	"artifact_versions_refs_grammar_owed":             `CREATE TRIGGER artifact_versions_refs_grammar_owed AFTER INSERT ON public.artifact_versions FOR EACH ROW WHEN ((new.markdown IS NOT NULL)) EXECUTE FUNCTION refs_grammar_owe_version()`,
	"artifact_versions_search":                        `CREATE TRIGGER artifact_versions_search BEFORE INSERT OR UPDATE OF markdown ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION artifact_versions_search()`,
	"artifact_versions_version_count_delete":          `CREATE TRIGGER artifact_versions_version_count_delete AFTER DELETE ON public.artifact_versions REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION artifact_versions_version_count()`,
	"artifact_versions_version_count_insert":          `CREATE TRIGGER artifact_versions_version_count_insert AFTER INSERT ON public.artifact_versions REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION artifact_versions_version_count()`,
	"search_coverage_artifact_versions_delete":        `CREATE TRIGGER search_coverage_artifact_versions_delete AFTER DELETE ON public.artifact_versions REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_count_rows('document_version')`,
	"search_coverage_artifact_versions_insert":        `CREATE TRIGGER search_coverage_artifact_versions_insert AFTER INSERT ON public.artifact_versions REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_count_rows('document_version')`,
	"search_coverage_artifact_versions_rows":          `CREATE TRIGGER search_coverage_artifact_versions_rows AFTER INSERT OR DELETE OR UPDATE OF markdown ON public.artifact_versions FOR EACH ROW EXECUTE FUNCTION search_coverage_artifact_versions_refresh()`,
	"search_coverage_artifact_versions_truncate":      `CREATE TRIGGER search_coverage_artifact_versions_truncate AFTER TRUNCATE ON public.artifact_versions FOR EACH STATEMENT EXECUTE FUNCTION search_coverage_truncated('document_version')`,
	"search_upkeep_artifact_versions_before_truncate": `CREATE TRIGGER search_upkeep_artifact_versions_before_truncate BEFORE TRUNCATE ON public.artifact_versions FOR EACH STATEMENT EXECUTE FUNCTION search_upkeep_preserve_truncated_markdown()`,
	"search_upkeep_artifact_versions_delete":          `CREATE TRIGGER search_upkeep_artifact_versions_delete AFTER DELETE ON public.artifact_versions REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION search_upkeep_artifact_versions_mark()`,
	"search_upkeep_artifact_versions_insert":          `CREATE TRIGGER search_upkeep_artifact_versions_insert AFTER INSERT ON public.artifact_versions REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION search_upkeep_artifact_versions_mark()`,
	"search_upkeep_artifact_versions_truncate":        `CREATE TRIGGER search_upkeep_artifact_versions_truncate AFTER TRUNCATE ON public.artifact_versions FOR EACH STATEMENT EXECUTE FUNCTION search_upkeep_truncated('document_version')`,
	"search_upkeep_artifact_versions_update":          `CREATE TRIGGER search_upkeep_artifact_versions_update AFTER UPDATE OF markdown ON public.artifact_versions FOR EACH ROW WHEN ((old.markdown IS DISTINCT FROM new.markdown)) EXECUTE FUNCTION search_upkeep_artifact_versions_mark()`,
	"task_progress_owe_versions":                      `CREATE CONSTRAINT TRIGGER task_progress_owe_versions AFTER INSERT ON public.artifact_versions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION task_progress_owe()`,
}

var (
	versionTextColumnWord   = regexp.MustCompile(`\b(` + strings.Join(slices.Sorted(maps.Keys(versionTextColumns)), "|") + `)\b`)
	versionTextRelationWord = regexp.MustCompile(`\bartifact_versions\b`)
	versionFormsTableWord   = regexp.MustCompile(`(?i)\b` + versionFormsTable + `\b`)
)

// versionTextTables is the SQL list of the two tables a trigger that reads version text is on:
// artifact_version_forms through to_regclass, which is null on a database that has no such table.
const versionTextTables = `('public.artifact_versions'::regclass, to_regclass('public.` + versionFormsTable + `'))`

func TestEverySQLObjectThatReadsVersionTextIsAnAccessorFunctionOrPinned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.prosrc, md5(p.prosrc),
		       exists (select 1 from pg_trigger t
		                where t.tgrelid in `+versionTextTables+` and t.tgfoid = p.oid and not t.tgisinternal)
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public'
		 order by p.proname, 2`)
	if err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var name, signature, body, sum string
		var attached bool
		if err := rows.Scan(&name, &signature, &body, &sum, &attached); err != nil {
			t.Fatalf("scan a function: %v", err)
		}
		found[name] = true
		if want, ok := versionTextAccessorFunctions[name]; ok {
			if sum != want {
				t.Errorf("accessor function %s has a body other than its pin: md5 %s, pinned %s; its body:\n%s", signature, sum, want, body)
			}
			continue
		}
		if pin, ok := versionTextPinnedReaders[name]; ok {
			if sum != pin.md5 {
				t.Errorf("pinned reader %s (%s) has a body other than its pin: md5 %s, pinned %s; its body:\n%s", signature, pin.reason, sum, pin.md5, body)
			}
			continue
		}
		if (versionTextColumnWord.MatchString(body) && (attached || versionTextRelationWord.MatchString(body))) ||
			versionFormsTableWord.MatchString(body) {
			t.Errorf("SQL function %s reads version text and is neither an accessor function nor a pinned reader (md5 %s); its body:\n%s", signature, sum, body)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the functions of schema public: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextAccessorFunctions)) {
		if !found[name] {
			t.Errorf("accessor function %s is missing", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextPinnedReaders)) {
		if !found[name] {
			t.Errorf("pinned reader %s (%s) is missing: remove its pin", name, versionTextPinnedReaders[name].reason)
		}
	}

	rows, err = store.Pool.Query(ctx, `
		select t.tgname, t.tgrelid::regclass::text, pg_get_triggerdef(t.oid)
		  from pg_trigger t
		 where t.tgrelid in `+versionTextTables+` and not t.tgisinternal
		 order by t.tgname`)
	if err != nil {
		t.Fatalf("read the triggers on artifact_versions and %s: %v", versionFormsTable, err)
	}
	triggers := map[string]bool{}
	for rows.Next() {
		var name, table, definition string
		if err := rows.Scan(&name, &table, &definition); err != nil {
			t.Fatalf("scan a trigger: %v", err)
		}
		triggers[name] = true
		want, ok := versionTextPinnedTriggers[name]
		switch {
		case !ok:
			t.Errorf("trigger %s on %s is not pinned: %s", name, table, definition)
		case definition != want:
			t.Errorf("trigger %s on %s is not its pin:\n got %s\nwant %s", name, table, definition, want)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the triggers on artifact_versions and %s: %v", versionFormsTable, err)
	}
	for _, name := range slices.Sorted(maps.Keys(versionTextPinnedTriggers)) {
		if !triggers[name] {
			t.Errorf("pinned trigger %s is not on artifact_versions", name)
		}
	}
}

// versionTextReadFunctions are the functions the version-form migrations create or replace that a
// read statement calls; the trigger functions they replace are left out.
var versionTextReadFunctions = []string{"artifact_version_search", "artifact_version_text", "artifact_version_text_sha256"}

// TestTheVersionTextFunctionsAreParallelSafe: each function a read statement calls to read a
// version is declared parallel safe (pg_proc.proparallel 's'). A statement that calls a function
// that is not parallel safe gets no parallel plan, and every statement that composes
// versions.TextOf, the search statement among them, calls artifact_version_text.
func TestTheVersionTextFunctionsAreParallelSafe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(ctx, `
		select p.proname, p.oid::regprocedure::text, p.proparallel::text
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public' and p.proname = any($1)
		 order by p.proname, 2`, versionTextReadFunctions)
	if err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	found := map[string]bool{}
	for rows.Next() {
		var name, signature, parallel string
		if err := rows.Scan(&name, &signature, &parallel); err != nil {
			t.Fatalf("scan a function: %v", err)
		}
		found[name] = true
		if parallel != "s" {
			t.Errorf("function %s has proparallel %q; want 's' (parallel safe)", signature, parallel)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the parallel safety of the version text functions: %v", err)
	}
	for _, name := range versionTextReadFunctions {
		if !found[name] {
			t.Errorf("function %s is missing", name)
		}
	}
}
