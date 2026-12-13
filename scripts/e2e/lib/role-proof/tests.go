//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// goFile is one parsed Go file of a directory of the head tree.
type goFile struct {
	path       string
	file       *ast.File
	pkg        string
	test       bool
	imports    map[string]string
	constraint string
}

// goFunc is one function or method declaration; key is its name, or Recv.Name for a method.
type goFunc struct {
	file *goFile
	decl *ast.FuncDecl
	key  string
}

// goDir is one directory of the head tree read as Go: its files, its functions by package and
// name, its methods by receiver type and by name, the field types and first result types the
// reach walk follows a receiver through, the package its external tests test, and the facts of
// each function read so far.
type goDir struct {
	dir           string
	fset          *token.FileSet
	files         []*goFile
	funcs         map[string]map[string]*goFunc
	methods       map[string][]*goFunc
	methodsByType map[string]map[string]*goFunc
	fields        map[string]map[string]string
	embedded      map[string][]string
	underTest     string
	facts         map[*goFunc]*facts
	bubbleParams  map[bubbleKey][]int
	problems      []string
}

// loadDir parses every .go file of dir, but a file whose build constraint is ignore alone, which
// no build reads.
func (r *runner) loadDir(dir string) *goDir {
	if d, ok := r.dirs[dir]; ok {
		return d
	}
	d := &goDir{
		dir:           dir,
		fset:          token.NewFileSet(),
		funcs:         map[string]map[string]*goFunc{},
		methods:       map[string][]*goFunc{},
		methodsByType: map[string]map[string]*goFunc{},
		fields:        map[string]map[string]string{},
		embedded:      map[string][]string{},
		facts:         map[*goFunc]*facts{},
	}
	r.dirs[dir] = d
	entries, err := os.ReadDir(filepath.Join(r.headTree, filepath.FromSlash(dir)))
	if err != nil {
		d.problems = append(d.problems, fmt.Sprintf("cannot read the directory %s: %v", dir, err))
		return d
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || path.Ext(name) != ".go" {
			continue
		}
		rel := path.Join(dir, name)
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(rel)))
		if err != nil {
			d.problems = append(d.problems, fmt.Sprintf("cannot read %s: %v", rel, err))
			continue
		}
		parsed, err := parser.ParseFile(d.fset, rel, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			d.problems = append(d.problems, fmt.Sprintf("cannot parse %s: %v", rel, err))
			continue
		}
		f := &goFile{path: rel, file: parsed, pkg: parsed.Name.Name, test: strings.HasSuffix(name, "_test.go"), imports: map[string]string{}}
		f.constraint = buildConstraint(parsed)
		if f.constraint == "ignore" {
			continue
		}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			local := ""
			if spec.Name != nil {
				local = spec.Name.Name
			} else {
				local = r.packageName(importPath)
			}
			if local != "_" && local != "." {
				f.imports[local] = importPath
			}
		}
		d.files = append(d.files, f)
		if !strings.HasSuffix(f.pkg, "_test") {
			d.underTest = f.pkg
		}
		for _, declared := range parsed.Decls {
			switch decl := declared.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				entry := &goFunc{file: f, decl: decl, key: funcKey(decl)}
				if decl.Recv == nil {
					if d.funcs[f.pkg] == nil {
						d.funcs[f.pkg] = map[string]*goFunc{}
					}
					d.funcs[f.pkg][decl.Name.Name] = entry
					continue
				}
				d.methods[decl.Name.Name] = append(d.methods[decl.Name.Name], entry)
				receiver := receiverName(decl.Recv.List[0].Type)
				if d.methodsByType[receiver] == nil {
					d.methodsByType[receiver] = map[string]*goFunc{}
				}
				d.methodsByType[receiver][decl.Name.Name] = entry
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					typeSpec, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					structType, ok := typeSpec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					fields := map[string]string{}
					for _, field := range structType.Fields.List {
						fieldType := typeName(field.Type)
						if len(field.Names) == 0 {
							if fieldType != "" {
								d.embedded[typeSpec.Name.Name] = append(d.embedded[typeSpec.Name.Name], fieldType)
								fields[fieldType] = fieldType
							}
							continue
						}
						for _, fieldName := range field.Names {
							fields[fieldName.Name] = fieldType
						}
					}
					d.fields[typeSpec.Name.Name] = fields
				}
			}
		}
	}
	return d
}

// buildConstraint is the //go:build line of a file, or "".
func buildConstraint(file *ast.File) string {
	for _, group := range file.Comments {
		if group.Pos() > file.Package {
			break
		}
		for _, comment := range group.List {
			if constraint.IsGoBuild(comment.Text) {
				if expr, err := constraint.Parse(comment.Text); err == nil {
					return expr.String()
				}
			}
		}
	}
	return ""
}

// packageName is the name a file uses for an import with no alias: the package clause of the
// head tree's directory for one of its modules, and the last element of the path otherwise, less
// a major version element, a .go or .vN suffix and a go- prefix.
func (r *runner) packageName(importPath string) string {
	if name, ok := r.packageNames[importPath]; ok {
		return name
	}
	name := ""
	if dir, ok := r.dirOfImport(importPath); ok {
		entries, _ := os.ReadDir(filepath.Join(r.headTree, filepath.FromSlash(dir)))
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(r.headTree, filepath.FromSlash(dir), entry.Name()), nil, parser.PackageClauseOnly)
			if err == nil {
				name = parsed.Name.Name
				break
			}
		}
	}
	if name == "" {
		elements := strings.Split(importPath, "/")
		name = elements[len(elements)-1]
		if len(elements) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = elements[len(elements)-2]
		}
		name = strings.TrimSuffix(name, ".go")
		if at := strings.Index(name, ".v"); at > 0 {
			name = name[:at]
		}
		name = strings.ReplaceAll(strings.TrimPrefix(name, "go-"), "-", "_")
	}
	r.packageNames[importPath] = name
	return name
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	return receiverName(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func receiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverName(t.X)
	case *ast.IndexExpr:
		return receiverName(t.X)
	case *ast.IndexListExpr:
		return receiverName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return "?"
}

// isTest reports whether a declaration is a top-level test go test runs: TestXxx, no receiver,
// one parameter.
func isTest(fn *ast.FuncDecl) bool {
	name := fn.Name.Name
	if fn.Recv != nil || !strings.HasPrefix(name, "Test") || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	if rest := name[len("Test"):]; rest != "" {
		first, _ := utf8.DecodeRuneInString(rest)
		if unicode.IsLower(first) {
			return false
		}
	}
	return true
}

type testEntry struct {
	Package        string   `json:"package"`
	File           string   `json:"file"`
	Name           string   `json:"name"`
	Line           int      `json:"line"`
	Constraint     string   `json:"build_constraint,omitempty"`
	Selected       []string `json:"selected_because"`
	LogicPackage   bool     `json:"logic_package"`
	BoundaryImport []string `json:"package_boundary_imports"`
	Helpers        []string `json:"helpers"`
	RealNATS       []string `json:"real_nats"`
	Socket         []string `json:"socket"`
	SynctestSocket []string `json:"synctest_socket"`
	Synctest       []string `json:"synctest"`
	ClocktestFake  []string `json:"clocktest_fake"`
}

// testInventory reads the affected tests: every top-level test of a changed _test.go file the
// head holds, and every test of a directory with a changed non-test Go file whose reach takes in
// a function or method that file's change added or altered. For each, it walks the functions and
// methods of its own directory that it reaches, and records what reaches real NATS, a socket,
// testing/synctest and clocktest.Fake.
func (r *runner) testInventory(changes []change) []testEntry {
	changedTests := map[string]bool{}
	changedSymbols := map[string]map[string]string{}
	dirs := map[string]bool{}
	for _, c := range changes {
		if c.status[0] == 'D' || path.Ext(c.path) != ".go" {
			continue
		}
		dir := path.Dir(c.path)
		if strings.HasSuffix(c.path, "_test.go") {
			changedTests[c.path] = true
			dirs[dir] = true
			continue
		}
		old := ""
		switch c.status[0] {
		case 'M', 'T':
			old = c.path
		case 'R':
			old = c.old
		}
		symbols, err := r.changedFuncs(c.path, old)
		if err != nil {
			r.finding("boundary", "%s: cannot tell which of its functions changed: %v", c.path, err)
			r.finding("clock", "%s: cannot tell which of its functions changed: %v", c.path, err)
			continue
		}
		if len(symbols) == 0 {
			continue
		}
		if changedSymbols[dir] == nil {
			changedSymbols[dir] = map[string]string{}
		}
		maps.Copy(changedSymbols[dir], symbols)
		dirs[dir] = true
	}
	var entries []testEntry
	sortedDirs := slices.Sorted(maps.Keys(dirs))
	r.readLogicPackages(sortedDirs)
	for _, dir := range sortedDirs {
		d := r.loadDir(dir)
		for _, problem := range d.problems {
			r.finding("boundary", "%s: the test inventory is incomplete: %s", dir, problem)
			r.finding("clock", "%s: the test inventory is incomplete: %s", dir, problem)
		}
		info := r.logic[dir]
		logic, boundary := info.logic, info.boundary
		for _, f := range d.files {
			if !f.test {
				continue
			}
			for _, declared := range f.file.Decls {
				fn, ok := declared.(*ast.FuncDecl)
				if !ok || fn.Body == nil || !isTest(fn) {
					continue
				}
				var because []string
				if changedTests[f.path] {
					because = append(because, "declared in a changed test file")
				}
				test := &goFunc{file: f, decl: fn, key: fn.Name.Name}
				found := r.reachOf(d, test, changedSymbols[dir])
				if len(found.touched) > 0 {
					because = append(because, "reaches what the change altered: "+strings.Join(slices.Sorted(maps.Keys(found.touched)), ", "))
				}
				if len(because) == 0 {
					continue
				}
				entry := testEntry{
					Package:        dir,
					File:           f.path,
					Name:           fn.Name.Name,
					Line:           d.fset.Position(fn.Pos()).Line,
					Constraint:     f.constraint,
					Selected:       because,
					LogicPackage:   logic,
					BoundaryImport: boundary,
					Helpers:        sortedKeys(found.helpers),
					SynctestSocket: sortedKeys(found.bubbleSocket),
					RealNATS:       sortedKeys(found.nats),
					Socket:         sortedKeys(found.socket),
					Synctest:       sortedKeys(found.synctest),
					ClocktestFake:  sortedKeys(found.clock),
				}
				where := fmt.Sprintf("%s:%d %s", entry.File, entry.Line, entry.Name)
				switch {
				case len(entry.RealNATS) > 0 && info.problem != "":
					r.finding("boundary", "%s: reaches real NATS (%s), and whether %s is a logic package cannot be read: %s", where, strings.Join(entry.RealNATS, "; "), dir, info.problem)
				case logic && len(entry.RealNATS) > 0:
					r.finding("boundary", "%s: a test of the logic package %s reaches real NATS: %s", where, dir, strings.Join(entry.RealNATS, "; "))
				}
				if len(entry.SynctestSocket) > 0 {
					r.finding("clock", "%s: runs under testing/synctest (%s) and reaches a socket (%s); a socket deadline test uses clocktest.Fake", where, strings.Join(entry.Synctest, "; "), strings.Join(entry.SynctestSocket, "; "))
				}
				entries = append(entries, entry)
			}
		}
	}
	slices.SortFunc(entries, func(a, b testEntry) int {
		if n := strings.Compare(a.File, b.File); n != 0 {
			return n
		}
		return a.Line - b.Line
	})
	return entries
}

// logicInfo is the boundary row's reading of one directory: whether it is a logic package, what
// makes it none, and why it could not be read.
type logicInfo struct {
	logic    bool
	boundary []string
	problem  string
}

// readLogicPackages applies the boundary row's definition to each directory: a logic package has
// a non-test Go file, and its non-test build reaches no github.com/nats-io/... package, by its own
// import or through the repository's packages it imports, transitively. go list -deps in each
// module reads the default build of every directory with a non-test Go file at once.
func (r *runner) readLogicPackages(dirs []string) {
	roots := map[module]map[string]string{}
	for _, dir := range dirs {
		d := r.loadDir(dir)
		if !slices.ContainsFunc(d.files, func(f *goFile) bool { return !f.test }) {
			r.logic[dir] = logicInfo{boundary: []string{"(no non-test Go file)"}}
			continue
		}
		mod, ok := r.moduleOf(dir)
		if !ok {
			r.logic[dir] = logicInfo{boundary: []string{}, problem: "it is in no Go module of the head tree"}
			continue
		}
		importPath := mod.path
		if dir != mod.dir {
			importPath = path.Join(mod.path, strings.TrimPrefix(dir, mod.dir+"/"))
			if mod.dir == "." {
				importPath = path.Join(mod.path, dir)
			}
		}
		if roots[mod] == nil {
			roots[mod] = map[string]string{}
		}
		roots[mod][dir] = importPath
	}
	for _, mod := range slices.SortedFunc(maps.Keys(roots), func(a, b module) int { return strings.Compare(a.dir, b.dir) }) {
		args := append([]string{"list", "-e", "-deps", "-json=ImportPath,Imports,Error"}, slices.Sorted(maps.Values(roots[mod]))...)
		stdout := r.runGo(mod, "go-list-deps-", args)
		packages := map[string]listedPackage{}
		decoder := json.NewDecoder(bytes.NewReader(stdout))
		for {
			var pkg listedPackage
			if err := decoder.Decode(&pkg); err != nil {
				break
			}
			packages[pkg.ImportPath] = pkg
		}
		// natsVia names the github.com/nats-io/... package a package reaches through the
		// repository's packages, in the order go list sorts each package's imports, or "". Go's
		// imports form no cycle, so each package is read once.
		reached := map[string]string{}
		var natsVia func(importPath string) string
		natsVia = func(importPath string) string {
			if strings.HasPrefix(importPath, "github.com/nats-io/") {
				return importPath
			}
			if via, ok := reached[importPath]; ok {
				return via
			}
			via := ""
			if _, inRepository := r.dirOfImport(importPath); inRepository {
				for _, imported := range packages[importPath].Imports {
					if via = natsVia(imported); via != "" {
						break
					}
				}
			}
			reached[importPath] = via
			return via
		}
		for dir, importPath := range roots[mod] {
			pkg, ok := packages[importPath]
			switch {
			case !ok:
				r.logic[dir] = logicInfo{boundary: []string{}, problem: fmt.Sprintf("go list -deps gave no answer for %s (logs/%s)", importPath, goRunLog("go-list-deps-", mod, "err"))}
				continue
			case pkg.Error != nil:
				r.logic[dir] = logicInfo{boundary: []string{}, problem: "go list -deps: " + strings.Join(strings.Fields(strings.ReplaceAll(pkg.Error.Err, r.headTree, "<head>")), " ")}
				continue
			}
			var boundary []string
			for _, imported := range slices.Sorted(slices.Values(pkg.Imports)) {
				switch via := natsVia(imported); {
				case via == imported:
					boundary = append(boundary, imported)
				case via != "":
					boundary = append(boundary, imported+" (reaches "+via+")")
				}
			}
			if boundary == nil {
				boundary = []string{}
			}
			r.logic[dir] = logicInfo{logic: len(boundary) == 0, boundary: boundary}
		}
	}
}

// changedFuncs names the functions and methods of a changed non-test Go file whose declaration
// the head added or whose text differs from the base's file at old ("" for an added file).
func (r *runner) changedFuncs(file, old string) (map[string]string, error) {
	head, err := funcTexts(filepath.Join(r.headTree, filepath.FromSlash(file)))
	if err != nil {
		return nil, err
	}
	base := map[string]string{}
	if old != "" {
		base, err = funcTexts(filepath.Join(r.baseTree, filepath.FromSlash(old)))
		if err != nil {
			return nil, fmt.Errorf("the base's %s: %w", old, err)
		}
	}
	changed := map[string]string{}
	for key, text := range head {
		if base[key] != text {
			changed[key] = file
		}
	}
	return changed, nil
}

func funcTexts(file string) (map[string]string, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	texts := map[string]string{}
	for _, declared := range parsed.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok {
			texts[funcKey(fn)] = string(src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset])
		}
	}
	return texts, nil
}
