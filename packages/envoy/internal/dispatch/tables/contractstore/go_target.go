package contractstore

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// dispatchStore is the package that opens Dispatch's database, below the root of its module.
const dispatchStore = "/internal/dispatch/store"

// dispatchSetting is a setting that names Dispatch's own database.
var dispatchSetting = regexp.MustCompile(`^(DISPATCH_([A-Z]+_)*)?DATABASE_URL$`)

// testDatabase is the package that makes the database which a test tool works on.
const testDatabase = "/testpg/testdb"

type goPackage struct {
	files   []*sourceFile
	imports []string
	main    bool
	// opens marks a package that can open Dispatch's database, and makes one that makes its own.
	opens, makes bool
	// client marks a package that names a database client, and hands one that can hand a text on: it
	// names a client, starts a command or writes a file.
	client, hands bool
}

// foreign marks the Go sources whose statements the search leaves out. The Go reader judges each
// statement that its programs run, so what is left there matters only where the package can hand a
// text on. No other statement counts unless a program holds it together with a package that opens
// Dispatch's database, and that program makes no database of its own.
func (t *sourceTree) foreign(judged Judged) {
	packages := t.goPackages()
	served, near, apart := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for name, held := range packages {
		if !held.main {
			continue
		}
		reached, opens, makes := reachedPackages(packages, name)
		into := near
		switch {
		case judged.program(name):
			into = served
		case makes:
			into = apart
		case !opens:
			continue
		}
		for _, name := range reached {
			into[name] = true
		}
	}
	for name, held := range packages {
		for _, file := range held.files {
			file.foreign = served[name] && !held.hands || !served[name] && !near[name] && (apart[name] || !held.client)
		}
	}
}

// Programs lists the programs of a module that open Dispatch's database, as package patterns. A tool
// that makes the database it works on is none of them, nor is one that needs a build tag.
func Programs(module fs.FS) ([]string, error) {
	tree := &sourceTree{files: map[string]*sourceFile{}}
	err := fs.WalkDir(module, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if base := path.Base(name); base == "testdata" || generatedDirectory(base) {
				return fs.SkipDir
			}
			return nil
		}
		if path.Base(name) != "go.mod" && (path.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go")) {
			return nil
		}
		data, err := fs.ReadFile(module, name)
		if err != nil {
			return err
		}
		file := &sourceFile{name: name, text: string(data), language: sourceLanguage(name, "")}
		if file.language == "go" && !buildsAlone(file.text) {
			return nil
		}
		if file.language == "go" {
			file.read()
		}
		tree.files[name] = file
		tree.names = append(tree.names, name)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the programs: %w", err)
	}
	packages := tree.goPackages()
	var programs []string
	for name, held := range packages {
		if !held.main || tree.nested(name) {
			continue
		}
		if _, opens, makes := reachedPackages(packages, name); opens && !makes {
			programs = append(programs, "./"+name)
		}
	}
	slices.Sort(programs)
	return programs, nil
}

// nested reports a directory of another module below the root.
func (t *sourceTree) nested(directory string) bool {
	for ; directory != "."; directory = path.Dir(directory) {
		if t.files[path.Join(directory, "go.mod")] != nil {
			return true
		}
	}
	return false
}

// buildsAlone reports a file that the server's build holds without a build tag of its own.
func buildsAlone(text string) bool {
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if constraint.IsGoBuild(line) {
			expression, err := constraint.Parse(line)
			return err == nil && expression.Eval(func(tag string) bool {
				return tag == "linux" || tag == "unix" || tag == "amd64" || tag == "gc" || strings.HasPrefix(tag, "go1.")
			})
		}
	}
	return true
}

func reachedPackages(packages map[string]*goPackage, main string) (reached []string, opens, makes bool) {
	reached = []string{main}
	seen := map[string]bool{main: true}
	for index := 0; index < len(reached); index++ {
		held := packages[reached[index]]
		if held == nil {
			continue
		}
		opens, makes = opens || held.opens, makes || held.makes
		for _, imported := range held.imports {
			if imported != "" && !seen[imported] {
				seen[imported] = true
				reached = append(reached, imported)
			}
		}
	}
	return reached, opens, makes
}

// goPackages reads each Go package by its directory. Files of several packages in one directory are
// no package together, so each is one alone.
func (t *sourceTree) goPackages() map[string]*goPackage {
	modules, names := map[string]string{}, map[string]map[string]bool{}
	parsed := map[string]*ast.File{}
	for _, name := range t.names {
		file := t.files[name]
		if path.Base(name) == "go.mod" {
			if match := goModule.FindStringSubmatch(file.text); match != nil {
				modules[match[1]] = path.Dir(name)
			}
		}
		if file.language != "go" || file.exclusion != "" || file.independent {
			continue
		}
		syntax, err := parser.ParseFile(token.NewFileSet(), name, file.text, parser.ImportsOnly)
		if err != nil {
			syntax = nil
		} else {
			if names[path.Dir(name)] == nil {
				names[path.Dir(name)] = map[string]bool{}
			}
			names[path.Dir(name)][syntax.Name.Name] = true
		}
		parsed[name] = syntax
	}
	packages := map[string]*goPackage{}
	for name, syntax := range parsed {
		file, key := t.files[name], path.Dir(name)
		if len(names[key]) > 1 {
			key = name
		}
		held := packages[key]
		if held == nil {
			held = &goPackage{}
			packages[key] = held
		}
		held.files = append(held.files, file)
		if syntax == nil {
			held.hands = true
			continue
		}
		held.main = held.main || syntax.Name.Name == "main"
		for _, imported := range syntax.Imports {
			if name, err := strconv.Unquote(imported.Path.Value); err == nil {
				held.opens = held.opens || strings.HasSuffix(name, dispatchStore)
				held.makes = held.makes || strings.HasSuffix(name, testDatabase)
				held.hands = held.hands || name == "os/exec"
				held.imports = append(held.imports, localPackage(modules, name))
			}
		}
		for _, part := range file.tokens {
			if part.string {
				held.opens = held.opens || dispatchSetting.MatchString(part.value)
				held.client = held.client || slices.Contains(clientNames, part.value) || clientLine.MatchString(part.value)
			}
		}
		held.hands = held.hands || held.client
		for index := 2; index < len(file.tokens); index++ {
			held.hands = held.hands || fileWriters[file.tokens[index].value] && file.tokens[index-1].value == "." && file.tokens[index-2].value == "os"
		}
	}
	return packages
}

// clientLine is a command that starts a client with an argument, and not a sentence that names one.
var clientLine = regexp.MustCompile(`(?m)(?:^|[;&|(]|\b(?:exec|env|sudo)\s)\s*(?:[A-Za-z_]+=\S*\s+)*(?:psql|pg_dump|pg_dumpall|pg_restore|pgbench)\s+["'$\x00-]`)

// fileWriters are the functions of os that open a file to write.
var fileWriters = map[string]bool{"WriteFile": true, "Create": true, "CreateTemp": true, "OpenFile": true}

// Judged is what the Go reader read of a revision: each text of a statement, and the programs that
// run them, as directories of the tree. A directory that ends in "..." is every program below it.
type Judged struct {
	Texts    string
	Programs []string
	// Sites holds the place of each execution that the reader judged whole, as file:line.
	Sites map[string]bool
}

func (j Judged) program(directory string) bool {
	return slices.ContainsFunc(j.Programs, func(program string) bool {
		below, all := strings.CutSuffix(program, "...")
		return directory == program || all && strings.HasPrefix(directory+"/", below)
	})
}

var goModule = regexp.MustCompile(`(?m)^module\s+(\S+)`)

// localPackage finds the directory of an imported package that the tree holds.
func localPackage(modules map[string]string, name string) string {
	for module := name; module != "." && module != "/"; module = path.Dir(module) {
		if directory, ok := modules[module]; ok {
			return path.Join(directory, strings.TrimPrefix(name, module))
		}
	}
	return ""
}
