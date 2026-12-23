package textreaders

import (
	"fmt"
	"go/build"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"

	"golang.org/x/tools/go/analysis"
)

// CheckPassless applies the census to packages no Linux tag set builds. The caller must supply
// the module's complete declared Go sources: a nogo action holds only its package's sources, so
// another package's files cannot be read or tracked there.
func CheckPassless(root string, stale bool) ([]string, error) {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		return nil, fmt.Errorf("textreaders: module root: %w", err)
	}
	r := rule{readers: TextReaders, rawRead: rawReadOf(Messages), stale: stale}
	return r.checkPassless(root, build.Default.GOARCH, build.Default.ReleaseTags)
}

func (r rule) checkPassless(root, goarch string, releaseTags []string) ([]string, error) {
	fset := token.NewFileSet()
	files, err := passless(fset, root, goarch, releaseTags)
	if err != nil {
		return nil, err
	}
	var diagnostics []string
	pass := &analysis.Pass{
		Analyzer: Analyzer,
		Fset:     fset,
		Report: func(diagnostic analysis.Diagnostic) {
			position := fset.PositionFor(diagnostic.Pos, false)
			name, err := filepath.Rel(root, position.Filename)
			if err != nil {
				name = position.Filename
			}
			diagnostics = append(diagnostics, fmt.Sprintf("%s:%d:%d: %s", filepath.ToSlash(name), position.Line, position.Column, diagnostic.Message))
		},
	}
	for _, file := range files {
		if slices.Contains(Passed, path.Dir(file.path)) {
			continue
		}
		counts, _ := r.judge(pass, file)
		if r.stale {
			reportStale(pass, file, r.readers[file.path], counts)
		}
	}
	return diagnostics, nil
}
