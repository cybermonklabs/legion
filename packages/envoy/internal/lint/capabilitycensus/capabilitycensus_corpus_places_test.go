package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

type corpusPlace struct {
	subject string
	corpusSpan
	more []corpusSpan
}

type corpusSpan struct {
	file        string
	first, last int
}

func (place corpusPlace) holds(file string, line int) bool {
	for _, span := range append([]corpusSpan{place.corpusSpan}, place.more...) {
		if file == span.file && line >= span.first && line <= span.last {
			return true
		}
	}
	return false
}

type corpusDiagnostic struct {
	file    string
	line    int
	message string
}

var corpusMarker = regexp.MustCompile(`^corpus(\+?): (\S+)$`)

func corpusPlaces(t *testing.T, dir string) map[string]corpusPlace {
	t.Helper()
	module := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath))
	places := map[string]corpusPlace{}
	more := map[string][]corpusSpan{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(module, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(module, path)
		if err != nil {
			return err
		}
		mark := func(doc *ast.CommentGroup, subject string, node ast.Node) {
			if doc == nil {
				return
			}
			for _, comment := range doc.List {
				match := corpusMarker.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(comment.Text, "//")))
				if match == nil {
					continue
				}
				span := corpusSpan{
					file:  filepath.ToSlash(relative),
					first: fset.Position(node.Pos()).Line, last: fset.Position(node.End()).Line,
				}
				if match[1] == "+" {
					more[match[2]] = append(more[match[2]], span)
					continue
				}
				if _, twice := places[match[2]]; twice {
					t.Errorf("%s names corpus row %s a second time", relative, match[2])
				}
				places[match[2]] = corpusPlace{subject: subject, corpusSpan: span}
			}
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				mark(decl.Doc, file.Name.Name+"."+receiverName(decl)+decl.Name.Name, decl)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != 1 {
						continue
					}
					doc := value.Doc
					if doc == nil && len(decl.Specs) == 1 {
						doc = decl.Doc
					}
					mark(doc, file.Name.Name+"."+value.Names[0].Name, decl)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, spans := range more {
		place, ok := places[key]
		if !ok {
			t.Errorf("a // corpus+: line adds to row %s, which no // corpus: line names", key)
			continue
		}
		place.more = spans
		places[key] = place
	}
	return places
}

func receiverName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return ""
	}
	typ := decl.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	switch typ := typ.(type) {
	case *ast.IndexExpr:
		return fmt.Sprint(typ.X) + "."
	case *ast.IndexListExpr:
		return fmt.Sprint(typ.X) + "."
	}
	return fmt.Sprint(typ) + "."
}

var corpusLine = regexp.MustCompile(`^[^:]+: (\S+):(\d+): (capabilitycensus: .*)$`)

type corpusTree struct {
	once        sync.Once
	places      map[string]corpusPlace
	diagnostics []corpusDiagnostic
}

func (tree *corpusTree) read(t *testing.T, name string) {
	tree.once.Do(func() {
		dir := filepath.Join(analysistest.TestData(), "corpus", name)
		tree.places = corpusPlaces(t, dir)
		table, ok := corpusTables[name]
		if !ok {
			t.Errorf("no census table is written for corpus tree %s", name)
		}
		pins, err := os.ReadFile(filepath.Join(dir, "stops_held.txt"))
		if err != nil {
			t.Fatal(err)
		}
		census := table.census(string(pins))
		if _, err := os.Stat(filepath.Join(dir, "migrations")); err == nil {
			read := readMigrations(t, filepath.Join(dir, "migrations"))
			census.Views, census.ReadFunctions = read.views, read.functions
			for _, fault := range read.faults {
				t.Errorf("the %s tree's migrations: %s", name, fault)
			}
		}
		for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
			match := corpusLine.FindStringSubmatch(line)
			if match == nil {
				t.Errorf("a report of the census over the %s tree reads %q, which names no file and line", name, line)
				continue
			}
			number, _ := strconv.Atoi(match[2])
			tree.diagnostics = append(tree.diagnostics, corpusDiagnostic{file: match[1], line: number, message: match[3]})
		}
	})
}

func (tree *corpusTree) in(place corpusPlace) []corpusDiagnostic {
	var found []corpusDiagnostic
	for _, diagnostic := range tree.diagnostics {
		if place.holds(diagnostic.file, diagnostic.line) {
			found = append(found, diagnostic)
		}
	}
	return found
}
