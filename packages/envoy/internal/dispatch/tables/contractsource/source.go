package contractsource

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"golang.org/x/tools/go/packages"
)

// ModuleRoot is the Go module of a repository archive, or root itself for a standalone module.
func ModuleRoot(root string) string {
	if info, err := os.Stat(filepath.Join(root, "packages", "envoy", "go.mod")); err == nil && info.Mode().IsRegular() {
		return filepath.Join(root, "packages", "envoy")
	}
	return root
}

// Excluded reports a path no earlier build's operational code reads: version control data,
// generated output, installed packages and test-only inputs.
func Excluded(name string) bool {
	for _, segment := range strings.Split(name, "/") {
		switch {
		case segment == ".git", segment == ".codegraph", segment == "node_modules", segment == "testdata", strings.HasPrefix(segment, "bazel-"):
			return true
		}
	}
	return strings.HasSuffix(name, "_test.go")
}

// RepositoryFiles binds every source kind, producer scripts outside the Go module included. A
// symbolic link binds its target's name; the target's content is bound where it is itself a file.
func RepositoryFiles(repo fs.FS) (map[string]string, error) {
	files := map[string]string{}
	err := fs.WalkDir(repo, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && Excluded(name) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		var data []byte
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := fs.ReadLink(repo, name)
			if err != nil {
				return err
			}
			if path.IsAbs(target) || !fs.ValidPath(path.Join(path.Dir(name), target)) {
				return fmt.Errorf("%s links outside the source tree, so its content is not bound to the revision", name)
			}
			data = []byte("symlink\x00" + target)
		case entry.Type().IsRegular():
			if data, err = fs.ReadFile(repo, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is not a regular file, so its content is not bound to the revision", name)
		}
		sum := sha256.Sum256(data)
		files[name] = hex.EncodeToString(sum[:])
		return nil
	})
	return files, err
}

func sourceDigests(files map[string]string) (string, string) {
	source, dependencies := sha256.New(), sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		digest := source
		if moduleFiles[path.Base(name)] {
			digest = dependencies
		}
		fmt.Fprintf(digest, "%q %s\n", name, files[name])
	}
	return hex.EncodeToString(source.Sum(nil)), hex.EncodeToString(dependencies.Sum(nil))
}

// operationalPackages is Dispatch's scope in a repository: the packages its historical module
// notes claim, with every package of the module they import or that imports them, since a shared
// handle stays Dispatch's. A standalone module is operational as a whole.
func operationalPackages(program *Program) (map[string]bool, error) {
	pkgs, err := inventoryPackages(program)
	if err != nil {
		return nil, err
	}
	module := map[string]*packages.Package{}
	for _, pkg := range pkgs {
		if pkg.Module != nil && pkg.Module.Main {
			module[pkg.PkgPath] = pkg
		}
	}
	result := map[string]bool{}
	if ModuleRoot(program.Root) == program.Root {
		for name := range module {
			result[name] = true
		}
		return result, nil
	}
	claims, err := tables.ReadModules(os.DirFS(program.Root))
	if err != nil {
		return nil, fmt.Errorf("historical Dispatch ownership: %w", err)
	}
	claimed := map[string]bool{}
	for name, pkg := range module {
		for _, file := range pkg.CompiledGoFiles {
			rel, err := filepath.Rel(program.Root, file)
			if err != nil {
				return nil, err
			}
			dir := path.Dir(filepath.ToSlash(rel))
			if !tables.IsTestSupport(dir) && claims.PackageModule(dir) != "" {
				claimed[name] = true
			}
		}
	}
	var imported func(string)
	imported = func(name string) {
		if result[name] || module[name] == nil {
			return
		}
		result[name] = true
		for _, dependency := range module[name].Imports {
			imported(dependency.PkgPath)
		}
	}
	for name := range claimed {
		imported(name)
	}
	reaches := map[string]bool{}
	var reaching func(string) bool
	reaching = func(name string) bool {
		if known, ok := reaches[name]; ok {
			return known
		}
		reaches[name] = claimed[name]
		for _, dependency := range module[name].Imports {
			if module[dependency.PkgPath] != nil && reaching(dependency.PkgPath) {
				reaches[name] = true
			}
		}
		return reaches[name]
	}
	for name := range module {
		if reaching(name) {
			result[name] = true
		}
	}
	return result, nil
}
