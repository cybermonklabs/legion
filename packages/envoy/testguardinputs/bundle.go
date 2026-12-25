package testguardinputs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

const (
	BundleEnv = "DISPATCH_GUARD_INPUTS"
	ModuleDir = "packages/envoy"
	Server    = "github.com/sjawhar/envoy/cmd/dispatch"
	Fixtures  = "github.com/sjawhar/envoy/internal/dispatch/api/testdata/writeguards"
)

type Module struct {
	Main bool
}

type Package struct {
	ImportPath string
	Dir        string
	GoFiles    []string
	Deps       []string
	Export     string
	Module     *Module
	DepOnly    bool
}

type manifest struct {
	Version   int
	ModuleDir string
	Flags     []string
	Patterns  []string
	Selected  []string
	Packages  []Package
}

type Listing struct {
	Flags    []string
	Patterns []string
	Packages []Package
}

func Patterns() []string {
	return []string{"./internal/dispatch/...", "./cmd/dispatch", "./internal/dispatch/api/testdata/writeguards"}
}

func List(goBin, checkout string, flags, patterns []string) (Listing, error) {
	fields := reflect.VisibleFields(reflect.TypeFor[Package]())
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.Name
	}
	args := append([]string{"list"}, flags...)
	args = append(args, "-deps", "-export", "-json="+strings.Join(names, ","))
	cmd := exec.Command(goBin, append(args, patterns...)...)
	cmd.Dir = filepath.Join(checkout, ModuleDir)
	cmd.Stderr = os.Stderr
	output, err := cmd.Output()
	if err != nil {
		return Listing{}, fmt.Errorf("%s: %w", cmd, err)
	}
	listing := Listing{Flags: flags, Patterns: patterns}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg Package
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return listing, nil
		} else if err != nil {
			return Listing{}, fmt.Errorf("decode go list: %w", err)
		}
		listing.Packages = append(listing.Packages, pkg)
	}
}

func FromEnvironment(checkout string) (map[string]Package, error) {
	bundle := os.Getenv(BundleEnv)
	workspace := os.Getenv("TEST_WORKSPACE")
	bazel := os.Getenv("TEST_TARGET") != "" || os.Getenv("TEST_SRCDIR") != "" || workspace != ""
	if !bazel && bundle == "" {
		listing, err := List("go", checkout, nil, Patterns())
		if err != nil {
			return nil, err
		}
		listed := make(map[string]Package, len(listing.Packages))
		for _, pkg := range listing.Packages {
			listed[pkg.ImportPath] = pkg
		}
		return listed, nil
	}
	if bundle == "" {
		return nil, fmt.Errorf("Bazel requires the declared %s bundle", BundleEnv)
	}
	if !filepath.IsAbs(bundle) {
		runfiles := os.Getenv("TEST_SRCDIR")
		if workspace == "" || runfiles == "" || !strings.HasPrefix(filepath.ToSlash(bundle), workspace+"/") {
			return nil, fmt.Errorf("%s names %s, which is no runfile of the workspace %q", BundleEnv, bundle, workspace)
		}
		bundle = filepath.Join(runfiles, filepath.FromSlash(bundle))
	}
	metadata, err := filepath.EvalSymlinks(filepath.Join(bundle, "packages.json"))
	if err != nil {
		return nil, fmt.Errorf("resolve guard input metadata: %w", err)
	}
	return Read(checkout, filepath.Dir(metadata))
}

func Read(checkout, bundle string) (map[string]Package, error) {
	file, err := os.Open(filepath.Join(bundle, "packages.json"))
	if err != nil {
		return nil, fmt.Errorf("open guard input metadata: %w", err)
	}
	defer file.Close()
	var metadata manifest
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&metadata); err != nil {
		return nil, fmt.Errorf("decode guard input metadata: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("guard input metadata must contain one JSON object")
	}
	if metadata.Version != 1 || metadata.ModuleDir != ModuleDir || !slices.Equal(metadata.Patterns, Patterns()) {
		return nil, fmt.Errorf("guard input metadata has an unsupported version, module or package selection")
	}
	listed := make(map[string]Package, len(metadata.Packages))
	for _, pkg := range metadata.Packages {
		if pkg.ImportPath == "" {
			return nil, fmt.Errorf("guard input metadata has an empty import path")
		}
		if _, exists := listed[pkg.ImportPath]; exists {
			return nil, fmt.Errorf("guard input metadata repeats %s", pkg.ImportPath)
		}
		if pkg.Module != nil && pkg.Module.Main {
			dir, err := confinedPath(checkout, pkg.Dir)
			if err != nil {
				return nil, fmt.Errorf("source directory of %s: %w", pkg.ImportPath, err)
			}
			for _, name := range pkg.GoFiles {
				source, err := confinedPath(dir, name)
				if err != nil {
					return nil, fmt.Errorf("selected source of %s: %w", pkg.ImportPath, err)
				}
				if err := regularFile(source); err != nil {
					return nil, fmt.Errorf("selected source of %s: %w", pkg.ImportPath, err)
				}
			}
			pkg.Dir = dir
		} else if pkg.Dir != "" {
			return nil, fmt.Errorf("guard input metadata has an external source directory for %s", pkg.ImportPath)
		}
		if pkg.Export != "" {
			export, err := confinedPath(bundle, pkg.Export)
			if err != nil {
				return nil, fmt.Errorf("export of %s: %w", pkg.ImportPath, err)
			}
			if err := regularFile(export); err != nil {
				return nil, fmt.Errorf("export of %s: %w", pkg.ImportPath, err)
			}
			pkg.Export = export
		} else if pkg.ImportPath != "unsafe" && (pkg.Module == nil || !pkg.Module.Main) {
			return nil, fmt.Errorf("guard input metadata has no export data for %s", pkg.ImportPath)
		}
		listed[pkg.ImportPath] = pkg
	}
	selected := make(map[string]bool, len(metadata.Selected))
	for _, path := range metadata.Selected {
		pkg, ok := listed[path]
		if selected[path] || !ok || pkg.DepOnly || pkg.Module == nil || !pkg.Module.Main {
			return nil, fmt.Errorf("guard input metadata has an invalid selected package %s", path)
		}
		selected[path] = true
	}
	for _, pkg := range metadata.Packages {
		if !pkg.DepOnly && !selected[pkg.ImportPath] {
			return nil, fmt.Errorf("guard input metadata omits selected package %s", pkg.ImportPath)
		}
	}
	for _, path := range []string{Server, Fixtures} {
		pkg, ok := listed[path]
		if !ok || pkg.DepOnly || pkg.Module == nil || !pkg.Module.Main || len(pkg.GoFiles) == 0 {
			return nil, fmt.Errorf("guard input metadata has no complete root package %s", path)
		}
	}
	for _, pkg := range listed {
		for _, path := range pkg.Deps {
			if _, ok := listed[path]; !ok {
				return nil, fmt.Errorf("guard input metadata omits dependency %s of %s", path, pkg.ImportPath)
			}
		}
	}
	return listed, nil
}

func CompilerImporter(fset *token.FileSet, listed map[string]Package) types.Importer {
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		pkg, ok := listed[path]
		if !ok || pkg.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(pkg.Export)
	})
}

func confinedPath(root, relative string) (string, error) {
	clean := filepath.Clean(relative)
	if relative == "" || filepath.IsAbs(relative) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || strings.Contains(relative, "\\") {
		return "", fmt.Errorf("path %q is not confined to its declared root", relative)
	}
	path := filepath.Join(root, clean)
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	within, err := filepath.Rel(resolvedRoot, resolved)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q resolves outside its declared root", relative)
	}
	return path, nil
}

func regularFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("%s is not a nonempty regular file", path)
	}
	return nil
}
