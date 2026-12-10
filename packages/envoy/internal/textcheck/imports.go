package textcheck

import (
	"fmt"
	"go/build"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// PackageImports names one package and the direct imports of its non-test default build.
type PackageImports struct {
	ImportPath string
	Imports    []string
}

// ModuleImports enumerates the default build's non-test imports without loading dependencies.
// root must be the root of modulePath, not a directory below it. Like Go's ./... walk, it leaves
// out nested modules, vendor, testdata and dot- or underscore-prefixed directories, and reads a
// package under node_modules as that walk lists it.
func ModuleImports(root, modulePath string) ([]PackageImports, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	modules := 0
	for line := range strings.SplitSeq(string(mod), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "module" {
			continue
		}
		modules++
		if len(fields) != 2 {
			return nil, fmt.Errorf("%s/go.mod has an invalid module declaration: %q", root, line)
		}
		declared := fields[1]
		if strings.HasPrefix(declared, `"`) {
			declared, err = strconv.Unquote(declared)
			if err != nil {
				return nil, err
			}
		}
		if modulePath == "" || declared != modulePath {
			return nil, fmt.Errorf("%s/go.mod declares module %q, want %q", root, declared, modulePath)
		}
	}
	if modules != 1 {
		return nil, fmt.Errorf("%s/go.mod has %d module declarations, want one for %s", root, modules, modulePath)
	}
	context := build.Default
	var packages []PackageImports
	err = filepath.WalkDir(root, func(dir string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		if dir != root {
			name := entry.Name()
			if name == "vendor" || name == "testdata" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
				return filepath.SkipDir
			} else if !os.IsNotExist(err) {
				return err
			}
		}
		pkg, err := context.ImportDir(dir, 0)
		if _, noGo := err.(*build.NoGoError); noGo {
			return nil
		}
		if err != nil {
			return err
		}
		// A directory with only test files is not a non-test package.
		if len(pkg.GoFiles)+len(pkg.CgoFiles) == 0 {
			return nil
		}
		relative, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		packages = append(packages, PackageImports{
			ImportPath: path.Join(modulePath, filepath.ToSlash(relative)), Imports: pkg.Imports,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the module's imports under %s: %w", root, err)
	}
	if len(packages) == 0 {
		return nil, fmt.Errorf("the module under %s has no non-test package", root)
	}
	return packages, nil
}
