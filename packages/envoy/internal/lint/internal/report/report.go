package report

import (
	"fmt"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const ModulePath = "github.com/sjawhar/envoy"

func InModule(path string) bool {
	return path == ModulePath || strings.HasPrefix(path, ModulePath+"/")
}

type Site struct {
	Path   string
	Line   int
	Column int
}

func (s Site) String() string {
	return fmt.Sprintf("%s:%d:%d", s.Path, s.Line, s.Column)
}

// Reportf reports at pos in the file and at the line that hold it on disk, whatever a //line
// directive calls them: nogo keeps a rule to its files by the name its report gives. A position
// outside the module's files, such as one of a file cgo generates, keeps the name its directive
// gives.
func Reportf(pass *analysis.Pass, pos token.Pos, format string, args ...any) {
	if onDisk := pass.Fset.PositionFor(pos, false); onDisk != pass.Fset.Position(pos) {
		if _, inModule := SiteOf(pass, pos); inModule {
			pos = place(pass.Fset, onDisk.Filename, onDisk.Line, onDisk.Column)
		}
	}
	pass.Report(analysis.Diagnostic{Pos: pos, Message: pass.Analyzer.Name + ": " + fmt.Sprintf(format, args...)})
}

func SiteOf(pass *analysis.Pass, pos token.Pos) (site Site, ok bool) {
	dir, ok := moduleDir(pass)
	if !ok || !pos.IsValid() {
		return Site{}, false
	}
	position := pass.Fset.PositionFor(pos, false)
	rel, err := filepath.Rel(dir, position.Filename)
	if err != nil || !filepath.IsLocal(rel) {
		return Site{}, false
	}
	return Site{Path: filepath.ToSlash(rel), Line: position.Line, Column: position.Column}, true
}

func At(pass *analysis.Pass, site Site, format string, args ...any) error {
	if !filepath.IsLocal(filepath.FromSlash(site.Path)) || site.Line < 1 || site.Column < 1 {
		return fmt.Errorf("report: %s names no place in a file of module %s", site, ModulePath)
	}
	dir, ok := moduleDir(pass)
	if !ok {
		return fmt.Errorf("report: the files of package %s are not in a directory of module %s, so %s has no file to name", pass.Pkg.Path(), ModulePath, site)
	}
	Reportf(pass, place(pass.Fset, filepath.Join(dir, filepath.FromSlash(site.Path)), site.Line, site.Column), format, args...)
	return nil
}

func Absence(pass *analysis.Pass, at token.Pos, format string, args ...any) {
	if !at.IsValid() {
		at = firstPackageClause(pass)
	}
	Reportf(pass, at, format, args...)
}

func firstPackageClause(pass *analysis.Pass) token.Pos {
	type file struct {
		name   string
		clause token.Pos
	}
	files := make([]file, 0, len(pass.Files))
	for _, f := range pass.Files {
		files = append(files, file{name: pass.Fset.PositionFor(f.Package, false).Filename, clause: f.Package})
	}
	if len(files) == 0 {
		return token.NoPos
	}
	first := slices.MinFunc(files, func(a, b file) int {
		if aTest, bTest := strings.HasSuffix(a.name, "_test.go"), strings.HasSuffix(b.name, "_test.go"); aTest != bTest {
			if aTest {
				return 1
			}
			return -1
		}
		return strings.Compare(a.name, b.name)
	})
	return first.clause
}

func moduleDir(pass *analysis.Pass) (dir string, ok bool) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), ModulePath)
	if !ok || (within != "" && within[0] != '/') {
		return "", false
	}
	suffixes := []string{within}
	if trimmed, ok := strings.CutSuffix(within, "_test"); ok {
		suffixes = append(suffixes, trimmed)
	}
	for _, f := range pass.Files {
		fileDir := filepath.ToSlash(filepath.Dir(pass.Fset.PositionFor(f.Package, false).Filename))
		for _, suffix := range suffixes {
			if base, ok := strings.CutSuffix(fileDir, suffix); ok && base != "" {
				return filepath.FromSlash(base), true
			}
		}
	}
	return "", false
}

func place(fset *token.FileSet, name string, line, column int) token.Pos {
	size := line - 1 + column
	file := fset.AddFile(name, -1, size)
	starts := make([]int, line)
	for i := range starts {
		starts[i] = i
	}
	file.SetLines(starts)
	return file.Pos(size - 1)
}
