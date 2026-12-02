// Package sqlcheck implements Dispatch's SQL placement and write-ownership lint.
package sqlcheck

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/analysis"
)

// Analyzer runs sqlowner with a root relative to the Envoy module directory.
// The golangci-lint plugin uses the configured root instead.
var Analyzer = newAnalyzer("../..", loadRecords)

func newAnalyzer(root string, load recordLoader) *analysis.Analyzer {
	scanner := sync.OnceValues(func() (*Scanner, error) { return newScanner(root, load) })
	functions := sync.OnceValue(func() error {
		s, err := scanner()
		if err != nil {
			return err
		}
		_, err = readBaseline(os.DirFS(s.root), path.Join(tables.BaselineDir, "functions.txt"))
		return err
	})
	return &analysis.Analyzer{
		Name: "sqlowner",
		Doc:  "keep Dispatch SQL in store packages and allow only a table's owner to write it",
		Run: func(pass *analysis.Pass) (any, error) {
			if len(pass.Files) == 0 {
				return nil, nil
			}
			if err := reportPackage(pass, scanner, functions); err != nil {
				pass.Reportf(pass.Files[0].Package, "sqlowner: %v", err)
			}
			return nil, nil
		},
	}
}

func reportPackage(pass *analysis.Pass, scanner func() (*Scanner, error), functions func() error) error {
	s, err := scanner()
	if err != nil {
		return err
	}
	result, err := s.Scan(pass.Fset, pass.Files, pass.TypesInfo, false)
	if err != nil || result.Package == "" {
		return err
	}
	if err := functions(); err != nil {
		return err
	}
	b, err := readBaseline(os.DirFS(s.root), path.Join(tables.BaselineDir, result.Package+".txt"))
	if err != nil {
		return err
	}
	seen := make(map[tables.BaselineKey]int)
	for _, f := range result.findings {
		a, listed := b[f.key]
		seen[f.key]++
		reason := ""
		switch {
		case !listed:
			reason = "holder is not in the baseline"
		case seen[f.key] > a.Sites:
			reason = fmt.Sprintf("baseline allows %d sites", a.Sites)
		default:
			for _, table := range f.writes {
				if !slices.Contains(a.Writes, table) {
					reason = fmt.Sprintf("table %q is not in the holder's baseline", table)
					break
				}
			}
		}
		if reason == "" {
			continue
		}
		pos := pass.Fset.PositionFor(f.pos, false)
		name, err := fsRel(s.root, pos.Filename)
		if err != nil {
			return err
		}
		pass.Report(analysis.Diagnostic{
			Pos: f.pos, Category: f.key.Rule,
			Message: fmt.Sprintf("sqlowner %s: %s: %s %s: %s; %s", f.key.Rule, name, f.key.Kind, f.key.Name, f.detail, reason),
		})
	}
	return nil
}

func readBaseline(repo fs.FS, name string) (tables.Baseline, error) {
	file, err := repo.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil // An absent baseline grants no allowance.
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var b tables.Baseline
	if path.Base(name) == "functions.txt" && path.Dir(name) == tables.BaselineDir {
		_, err = tables.ParseFunctionBaseline(file)
	} else {
		b, err = tables.ParseBaseline(file, IsRule)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return b, nil
}
