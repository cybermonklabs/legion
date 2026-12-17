// Command go-cache-imports prints the packages @go_build_cache//:build_cache compiles into the
// declared go's shared build cache: sorted, one a line, the import paths that the Go files under
// the given directories import, test files included, which are not in a module go.work uses.
// Standard library packages are among them; cgo's "C" is not.
//
//	go-cache-imports <go.work> <dir>...
//
// A file counts where `go build` of the target platform would read it (go/build's MatchFile, from
// GOOS, GOARCH and CGO_ENABLED as go reads them). A directory go ignores (testdata, vendor, a name
// starting with . or _) is skipped, as is one with a go.mod of its own below a given directory: a
// module of its own, whose packages a build of the workspace does not compile.
package main

import (
	"bufio"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: go-cache-imports <go.work> <dir>...")
		os.Exit(2)
	}
	imports, err := cacheImports(build.Default, os.Args[1], os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-cache-imports:", err)
		os.Exit(1)
	}
	out := bufio.NewWriter(os.Stdout)
	for _, path := range imports {
		fmt.Fprintln(out, path)
	}
	if err := out.Flush(); err != nil {
		fmt.Fprintln(os.Stderr, "go-cache-imports:", err)
		os.Exit(1)
	}
}

// cacheImports is the sorted set of import paths the files under dirs import that are in no module
// of work, but "C".
func cacheImports(ctx build.Context, work string, dirs []string) ([]string, error) {
	modules, err := workspaceModules(work)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, root := range dirs {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if path == root {
					return nil
				}
				if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") {
				return nil
			}
			match, err := ctx.MatchFile(filepath.Dir(path), name)
			if err != nil || !match {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, spec := range file.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return fmt.Errorf("%s: %w", fset.Position(spec.Pos()), err)
				}
				if imported != "C" && !inModule(imported, modules) {
					found[imported] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	imports := make([]string, 0, len(found))
	for path := range found {
		imports = append(imports, path)
	}
	sort.Strings(imports)
	return imports, nil
}

// workspaceModules is the module path of each directory go.work's use directives name.
func workspaceModules(work string) ([]string, error) {
	data, err := os.ReadFile(work)
	if err != nil {
		return nil, err
	}
	var dirs []string
	block := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.SplitN(line, "//", 2)[0])
		switch {
		case line == "use (":
			block = true
		case block && line == ")":
			block = false
		case block && line != "":
			dirs = append(dirs, line)
		case strings.HasPrefix(line, "use "):
			dirs = append(dirs, strings.TrimSpace(strings.TrimPrefix(line, "use ")))
		}
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("%s uses no module", work)
	}
	modules := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		module, err := modulePath(filepath.Join(filepath.Dir(work), dir, "go.mod"))
		if err != nil {
			return nil, err
		}
		modules = append(modules, module)
	}
	return modules, nil
}

// modulePath is the path a go.mod's module directive gives.
func modulePath(gomod string) (string, error) {
	data, err := os.ReadFile(gomod)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(strings.SplitN(line, "//", 2)[0])
		if len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`), nil
		}
	}
	return "", fmt.Errorf("%s has no module directive", gomod)
}

func inModule(path string, modules []string) bool {
	for _, module := range modules {
		if path == module || strings.HasPrefix(path, module+"/") {
			return true
		}
	}
	return false
}
