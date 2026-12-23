// Package report writes every diagnostic of the module's code-rule analyzers (package lint). Each
// message starts with its analyzer's name, so the line go vet prints, "<file>:<line>:<column>:
// <message>", names the file, the line and the rule broken. A site in a file of another package,
// which a rule judged in the program's root package finds through facts, is reported at that
// file's own line (At), and something a rule needs and the package lacks is reported at the
// declaration that should hold it (Absence). It also declares the import path of each Dispatch
// package the refusal rules judge, so those rules spell no such path of their own.
package report

import (
	"fmt"
	"go/token"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// ModulePath is the import path of this module, packages/envoy: the module whose files a Site
// names, and whose packages the code rules read.
const ModulePath = "github.com/sjawhar/envoy"

// InModule is whether path is the import path of a package of the module.
func InModule(path string) bool {
	return path == ModulePath || strings.HasPrefix(path, ModulePath+"/")
}

// DispatchPrefix is the import path of the Dispatch server's directory, internal/dispatch, and the
// slash that starts the rest of the path of each package under it.
const DispatchPrefix = ModulePath + "/internal/dispatch/"

// APIPackage is the import path of the Dispatch server's package api, whose route files declare
// its routes and whose handlers write its answers.
const APIPackage = DispatchPrefix + "api"

// APICodePackage is the import path of package apicode, which declares each code a refusal
// carries.
const APICodePackage = APIPackage + "/apicode"

// APIRefusalPackage is the import path of package apirefusal, the one writer of the server's JSON
// refusals.
const APIRefusalPackage = DispatchPrefix + "apirefusal"

// DispatchProduction is whether path is a production package of the Dispatch server: a package
// under internal/dispatch none of whose path elements ends in "test", the suffix its test helpers
// are named with (apitest, files/filestest).
func DispatchProduction(path string) bool {
	rest, ok := strings.CutPrefix(path, DispatchPrefix)
	if !ok || rest == "" {
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if strings.HasSuffix(part, "test") {
			return false
		}
	}
	return true
}

// Site is a place in a file of the module, named the way a fact can carry it from the pass of the
// package that holds the file to the pass of a package that imports it: a token.Pos means
// nothing outside its own pass's file set.
type Site struct {
	// Path is the file's path relative to the module directory, packages/envoy, with slashes:
	// "internal/dispatch/api/server.go".
	Path string
	// Line and Column are the place in the file, each counted from 1, the column in bytes, as
	// token.Position counts them.
	Line   int
	Column int
}

// String gives the site as go vet prints a position: "<path>:<line>:<column>".
func (s Site) String() string {
	return fmt.Sprintf("%s:%d:%d", s.Path, s.Line, s.Column)
}

// Reportf reports a diagnostic at pos whose message is the analyzer's name, ": " and the
// formatted text.
func Reportf(pass *analysis.Pass, pos token.Pos, format string, args ...any) {
	pass.Report(analysis.Diagnostic{Pos: pos, Message: pass.Analyzer.Name + ": " + fmt.Sprintf(format, args...)})
}

// SiteOf names pos, a position in a file of the pass's own package, as a Site. It reads the
// file's own name and line, not those of a //line directive, so the path is a file of the
// module. ok is false when the pass's package is not a package of the module, or pos is not in a
// file under the module directory.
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

// At reports a diagnostic at site, which need not be in a file of the pass's package, with the
// message Reportf writes. It adds to pass.Fset a token.File named by the site's file, whose line
// table places the site's line and column, and reports at that position, so go vet prints the
// site's own file, line and column (driverutil.PrintPlain prints fset.Position of the diagnostic
// and reads that file for its context lines). The file's name is the site's path joined to the
// module directory, which the pass's package names: the directory of its own files less the
// package's path within the module. At returns an error, and reports nothing, for a site it
// cannot place: a path outside the module directory, a line or column below 1, or a pass whose
// package is not a package of the module.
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

// Absence reports something a rule needs and the pass's package lacks (a check deleted, a call
// missing) at at, the position of the declaration that should hold it. Where that declaration is
// gone too, at is token.NoPos, and the diagnostic is at the package clause of the package's first
// file by name, a non-test file where the package has one, so the package's pass and its test
// variant's pass name the same file.
func Absence(pass *analysis.Pass, at token.Pos, format string, args ...any) {
	if !at.IsValid() {
		at = firstPackageClause(pass)
	}
	Reportf(pass, at, format, args...)
}

// firstPackageClause returns the package clause of the pass's first file by name, preferring
// non-test files, or token.NoPos for a pass with no file.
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

// moduleDir returns the module directory of the pass's package: the directory of one of its
// files less the package's path within the module. An external test package, "<path>_test", has
// the directory of "<path>". ok is false when the package's path is not in the module or no file
// of the pass sits in the directory that path names.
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

// place adds to fset a file named name with a line table of line lines, the last of them column
// bytes long, and returns the position of that line's column.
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
