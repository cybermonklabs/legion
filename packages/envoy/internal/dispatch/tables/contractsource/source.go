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

// RepositoryFiles binds canonical source bytes and link text only after verifying target closure.
func RepositoryFiles(repo fs.FS) (map[string]string, error) {
	files := map[string]string{}
	seen := map[string]bool{}
	targets := map[string]string{}
	err := fs.WalkDir(repo, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("duplicate historical source path %q", name)
		}
		seen[name] = true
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
			if err := WalkSourceLink(repo, name, func(alias, target string) error {
				targets[target] = alias
				return nil
			}); err != nil {
				return err
			}
			target, err := fs.ReadLink(repo, name)
			if err != nil {
				return err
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
	if err != nil {
		return files, err
	}
	for _, target := range slices.Sorted(maps.Keys(targets)) {
		if files[target] == "" {
			return files, fmt.Errorf("source link %q resolves to %q, which has no canonical source identity", targets[target], target)
		}
	}
	return files, nil
}

// WalkSourceLink verifies a link's protected closure and visits each alias with its canonical file.
// The supplied filesystem must remain unchanged throughout the walk and subsequent reads.
func WalkSourceLink(repo fs.FS, name string, visit func(alias, target string) error) error {
	if !fs.ValidPath(name) || name == "." || strings.Contains(name, "\\") {
		return fmt.Errorf("invalid source link path %q", name)
	}
	if Excluded(name) {
		return nil
	}
	links, ok := repo.(fs.ReadLinkFS)
	if !ok {
		return fmt.Errorf("source link %q: filesystem does not expose non-following link metadata", name)
	}
	active := map[string]bool{}
	remaining := 100000
	var walk func(string, string, int) error
	walk = func(alias, source string, depth int) error {
		remaining--
		if remaining < 0 || depth > 256 {
			return fmt.Errorf("source link %q: closure depth or entry limit at %q -> %q", name, alias, source)
		}
		target, info, err := resolveSourceLink(links, source)
		if err != nil {
			return fmt.Errorf("source link %q, alias %q: %w", name, alias, err)
		}
		if !info.IsDir() {
			if visit != nil {
				return visit(alias, target)
			}
			return nil
		}
		if active[target] {
			return fmt.Errorf("source link %q: directory cycle at %q -> %q", name, alias, target)
		}
		active[target] = true
		defer delete(active, target)
		entries, err := fs.ReadDir(repo, target)
		if err != nil {
			return fmt.Errorf("source link %q, alias %q -> %q: %w", name, alias, target, err)
		}
		if len(entries) > remaining {
			return fmt.Errorf("source link %q: closure entry limit at %q -> %q", name, alias, target)
		}
		seen := map[string]bool{}
		for _, entry := range entries {
			base := entry.Name()
			if !fs.ValidPath(base) || base == "." || strings.ContainsAny(base, "/\\") || seen[base] {
				return fmt.Errorf("source link %q: invalid or duplicate target entry %q in %q", name, base, target)
			}
			seen[base] = true
			child := path.Join(target, base)
			if Excluded(child) {
				continue
			}
			if err := walk(path.Join(alias, base), child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(name, name, 0)
}

func resolveSourceLink(repo fs.ReadLinkFS, name string) (string, fs.FileInfo, error) {
	var resolved, trace []string
	pending := strings.Split(name, "/")
	followed := 0
	fail := func(reason string) (string, fs.FileInfo, error) {
		return "", nil, fmt.Errorf("resolve %q (%s): %s", name, strings.Join(trace, "; "), reason)
	}
	for len(pending) != 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return fail("target escapes the source tree")
			}
			resolved = resolved[:len(resolved)-1]
			continue
		}
		candidate := strings.Join(append(resolved, part), "/")
		if Excluded(candidate) {
			return fail(fmt.Sprintf("target %q is excluded and not bound to the revision", candidate))
		}
		info, err := repo.Lstat(candidate)
		if err != nil {
			return fail(fmt.Sprintf("target %q: %v", candidate, err))
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, err := repo.ReadLink(candidate)
			if err != nil {
				return fail(fmt.Sprintf("link %q: %v", candidate, err))
			}
			trace = append(trace, fmt.Sprintf("%q -> %q", candidate, target))
			followed++
			if followed > 40 {
				return fail("link cycle or depth limit exceeds 40 links")
			}
			if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\\x00") {
				return fail("invalid or absolute link target leaves the source tree")
			}
			pending = append(strings.Split(target, "/"), pending...)
			continue
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return fail(fmt.Sprintf("target %q has unsupported source mode %s", candidate, info.Mode()))
		}
		if !info.IsDir() && len(pending) != 0 {
			return fail(fmt.Sprintf("target component %q is not a directory", candidate))
		}
		resolved = append(resolved, part)
		if len(pending) == 0 {
			return candidate, info, nil
		}
	}
	target := strings.Join(resolved, "/")
	if target == "" {
		target = "."
	}
	info, err := repo.Lstat(target)
	if err != nil {
		return fail(fmt.Sprintf("target %q: %v", target, err))
	}
	return target, info, nil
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
