package sqlsites

import (
	"context"
	"encoding/json"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/tools/go/packages"
)

// ExportImporter imports packages from the export data that go_export_data (bazel/go/export_data.bzl)
// declares in manifest, a path below srcdir.
func ExportImporter(srcdir, manifest string, fset *token.FileSet) (types.Importer, error) {
	encoded, err := os.ReadFile(filepath.Join(srcdir, manifest))
	if err != nil {
		return nil, err
	}
	var exports struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(encoded, &exports); err != nil {
		return nil, err
	}
	return importer.ForCompiler(fset, "gc", func(name string) (io.ReadCloser, error) {
		if file, ok := exports.Packages[name]; ok {
			return os.Open(filepath.Join(srcdir, file))
		}
		files, err := filepath.Glob(filepath.Join(srcdir, exports.Stdlib, "linux_"+runtime.GOARCH+"*", name+".a"))
		if err != nil {
			return nil, err
		}
		if len(files) != 1 {
			return nil, fmt.Errorf("found %d compiled archives for %s, want exactly one", len(files), name)
		}
		return os.Open(files[0])
	}), nil
}

// GoImporter imports packages from the export data that the go command, run in dir, builds for
// patterns and for each package that they import.
func GoImporter(ctx context.Context, dir string, fset *token.FileSet, patterns ...string) (types.Importer, error) {
	loaded, err := packages.Load(&packages.Config{
		Context: ctx,
		Dir:     dir,
		Env:     append(os.Environ(), "GOOS=linux"),
		Mode:    packages.NeedName | packages.NeedExportFile | packages.NeedImports | packages.NeedDeps,
	}, patterns...)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		files[pkg.PkgPath] = pkg.ExportFile
		if len(pkg.Errors) > 0 && err == nil {
			err = fmt.Errorf("build %s: %w", pkg.PkgPath, pkg.Errors[0])
		}
	})
	if err != nil {
		return nil, err
	}
	return importer.ForCompiler(fset, "gc", func(name string) (io.ReadCloser, error) {
		if files[name] == "" {
			return nil, fmt.Errorf("the go command built no export data for %s", name)
		}
		return os.Open(files[name])
	}), nil
}
