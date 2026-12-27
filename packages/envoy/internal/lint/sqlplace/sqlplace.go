// Package sqlplace keeps the SQL of Dispatch's server in its store packages, the directories whose
// names end in store and what is below them. The linter forbidigo refuses pgx, database/sql and the store's database
// handles in every other file. files.txt lists the files that may still use them, and only gets
// shorter.
package sqlplace

import (
	_ "embed"
	"go/ast"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ashanbrown/forbidigo/v2/pkg/analyzer"
	"golang.org/x/tools/go/analysis"
)

const module = "github.com/sjawhar/envoy/"

var (
	//go:embed files.txt
	listed string

	server  = regexp.MustCompile(`^(internal/dispatch|cmd/dispatch[^/]*|going)(/|$)`)
	allowed = regexp.MustCompile(`(store|test)(/|$)`)
	linter  = newLinter()
)

// Analyzer is the rule for //bazel/go:nogo and cmd/code-rules.
var Analyzer = &analysis.Analyzer{
	Name: "sqlplace",
	Doc:  "keeps the SQL of Dispatch's server in its store packages",
	Run:  run,
}

func newLinter() *analysis.Analyzer {
	linter := analyzer.NewAnalyzer()
	flags := map[string][]string{
		"analyze_types": {"true"},
		"permit":        {"false"},
		"p": {
			`{p: '\.', pkg: '^(github\.com/jackc/pgx/|database/sql$)', msg: "only a store package uses the database driver; call a function of the owner's store package"}`,
			`{p: '^store\.(Store\.Pool|(New)?(Pool|LeasePool|WriteBatch|Queryer|LockWaiter|OwnerLocker)(\.\w+)?|(Query|Exec|Queue)\w*)$', pkg: '^github\.com/sjawhar/envoy/internal/dispatch/store$', msg: "only a store package takes a database handle; call a function of the owner's store package"}`,
			`{p: '\.(Query|QueryRow|Exec|SendBatch|CopyFrom|Begin|BeginTx|Acquire|AcquireFunc|Queue|QueueLockWait)$', pkg: '^github\.com/sjawhar/envoy/', msg: "only a store package runs SQL; call a function of the owner's store package"}`,
			`{p: '^\w+\.\w*([Qq]uery?er|[Qq]uerier|[Ee]xecer|[Bb]eginner|[Qq]ueryRower)$', pkg: '^github\.com/sjawhar/envoy/', msg: "only a store package takes a database handle; call a function of the owner's store package"}`,
		},
	}
	for name, values := range flags {
		for _, value := range values {
			if err := linter.Flags.Set(name, value); err != nil {
				panic(err)
			}
		}
	}
	return linter
}

func run(pass *analysis.Pass) (any, error) {
	dir := strings.TrimSuffix(strings.TrimPrefix(pass.Pkg.Path(), module), "_test")
	if !server.MatchString(dir) || allowed.MatchString(dir) {
		return nil, nil
	}
	name := func(node ast.Node) string {
		return path.Join(dir, filepath.Base(pass.Fset.Position(node.Pos()).Filename))
	}
	files := strings.Fields(listed)
	used := make(map[string]bool)
	inner := *pass
	inner.Files = slices.DeleteFunc(slices.Clone(pass.Files), func(file *ast.File) bool {
		return strings.HasSuffix(name(file), "_test.go")
	})
	inner.Report = func(found analysis.Diagnostic) {
		file := path.Join(dir, filepath.Base(pass.Fset.Position(found.Pos).Filename))
		used[file] = true
		if !slices.Contains(files, file) {
			pass.Report(found)
		}
	}
	if _, err := linter.Run(&inner); err != nil {
		return nil, err
	}
	for _, file := range inner.Files {
		if slices.Contains(files, name(file)) && !used[name(file)] {
			pass.Reportf(file.Package, "%s no longer uses the database: delete its line from %sinternal/lint/sqlplace/files.txt", name(file), "packages/envoy/")
		}
	}
	return nil, nil
}
