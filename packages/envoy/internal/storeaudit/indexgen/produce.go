package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	lintsites "github.com/sjawhar/envoy/internal/lint/storesites"
	register "github.com/sjawhar/envoy/internal/storesites"
)

type declaration struct {
	pkg      string
	function string
}

func produceRoots(root string, list register.List, selection register.Selection, roots, sources []string) (*register.Index, error) {
	declared := map[declaration]bool{}
	untagged, err := indexOriginalRoots(root, list, selection, roots, "", declared)
	if err != nil {
		return nil, fmt.Errorf("original untagged source: %w", err)
	}
	index, err := indexOriginalRoots(root, list, selection, roots, "storeaudit", declared)
	if err != nil {
		return nil, fmt.Errorf("original storeaudit source: %w", err)
	}
	if err := refuseStaleEntries(list, declared, untagged, index); err != nil {
		return nil, err
	}
	dirs := map[string]bool{}
	for _, original := range []*register.Index{untagged, index} {
		for _, pkg := range original.Packages {
			rel, ok := strings.CutPrefix(pkg, "github.com/sjawhar/envoy/")
			if !ok {
				return nil, fmt.Errorf("semantic index package outside the module: %s", pkg)
			}
			dirs[rel] = true
		}
	}
	for _, dir := range []string{
		"internal/lint/storesites",
		"internal/lint/internal/report",
		"internal/storesites",
		"internal/storeaudit",
		"internal/storeaudit/indexgen",
		"internal/storeaudit/instrument",
		"internal/lint/storesites/testdata/fixtureregister",
	} {
		dirs[dir] = true
	}
	paths := []string{"go.mod", "go.sum", "internal/storesites/sites.json"}
	for _, path := range sources {
		if !localSource(path) || !strings.HasSuffix(path, ".go") {
			return nil, fmt.Errorf("semantic index invalid declared source %q", path)
		}
		dirs[filepath.ToSlash(filepath.Dir(path))] = true
	}
	for dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil {
			return nil, fmt.Errorf("semantic index source directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if !entry.IsDir() && strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
				paths = append(paths, dir+"/"+name)
			}
		}
	}
	if err := index.Bind(root, list, paths); err != nil {
		return nil, err
	}
	workspace := filepath.Clean(filepath.Join(root, "..", ".."))
	modules, err := workspaceModules(filepath.Join(workspace, "go.work"))
	if err != nil {
		return nil, err
	}
	inputs := []string{"go.work", "go.work.sum"}
	for _, module := range modules {
		if !filepath.IsLocal(module) {
			return nil, fmt.Errorf("semantic index workspace module is not local: %s", module)
		}
		inputs = append(inputs, filepath.ToSlash(filepath.Join(module, "go.mod")))
		sum := filepath.Join(module, "go.sum")
		if _, err := os.Stat(filepath.Join(workspace, sum)); err == nil {
			inputs = append(inputs, filepath.ToSlash(sum))
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if err := index.BindWorkspace(workspace, inputs); err != nil {
		return nil, err
	}
	return index, nil
}

func workspaceModules(path string) ([]string, error) {
	var stderr strings.Builder
	command := exec.Command("go", "work", "edit", "-json", path)
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("semantic index workspace: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var work struct {
		Use []struct{ DiskPath string }
	}
	if err := json.Unmarshal(out, &work); err != nil {
		return nil, fmt.Errorf("semantic index workspace: %w", err)
	}
	modules := make([]string, len(work.Use))
	for i, use := range work.Use {
		modules[i] = use.DiskPath
	}
	return modules, nil
}

func refuseStaleEntries(list register.List, declared map[declaration]bool, originals ...*register.Index) error {
	matched := map[register.SiteKey]bool{}
	for _, original := range originals {
		for _, site := range original.Sites {
			for _, key := range site.Keys {
				matched[key] = true
			}
		}
	}
	var stale []string
	for _, entry := range list.Sites {
		if declared[declaration{pkg: entry.Package, function: entry.Function}] && !matched[entry.SiteKey] {
			stale = append(stale, entry.SiteKey.String())
		}
	}
	if len(stale) != 0 {
		return fmt.Errorf("semantic index register entries match no original request in either selection: %s", strings.Join(stale, "\n"))
	}
	return nil
}

func indexOriginalRoots(root string, list register.List, selection register.Selection, roots []string, tags string, declared map[declaration]bool) (*register.Index, error) {
	env := append(os.Environ(), "CGO_ENABLED=0", "GOOS="+selection.GOOS, "GOARCH="+selection.GOARCH, "GOPACKAGESDRIVER=off")
	loaded, err := packages.Load(&packages.Config{Dir: root, Mode: packages.LoadAllSyntax, Env: env, Tests: false, BuildFlags: []string{"-tags=" + tags}}, roots...)
	if err != nil {
		return nil, fmt.Errorf("semantic index loading: %w", err)
	}
	if len(loaded) != len(roots) {
		return nil, fmt.Errorf("semantic index loaded %d roots, need %d", len(loaded), len(roots))
	}
	var problems []string
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		for _, problem := range pkg.Errors {
			problems = append(problems, problem.Error())
		}
	})
	if len(problems) != 0 {
		return nil, fmt.Errorf("semantic index loading: %s", strings.Join(problems, "\n"))
	}
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		if !strings.HasPrefix(pkg.PkgPath, modulePath+"/") {
			return
		}
		for _, name := range lintsites.OriginalDeclarationNames(pkg.Syntax) {
			declared[declaration{pkg: pkg.PkgPath, function: name}] = true
		}
	})
	analyzer := lintsites.SelectedOriginalIndexAnalyzer(list, roots)
	graph, err := checker.Analyze([]*analysis.Analyzer{analyzer}, loaded, &checker.Options{Sequential: true})
	if err != nil {
		return nil, fmt.Errorf("semantic index analysis: %w", err)
	}
	for action := range graph.All() {
		if action.Err != nil {
			problems = append(problems, action.Err.Error())
		}
		for _, diagnostic := range action.Diagnostics {
			problems = append(problems, diagnostic.Message)
		}
	}
	if len(problems) != 0 {
		return nil, fmt.Errorf("semantic index analysis: %s", strings.Join(problems, "\n"))
	}
	var parts []*register.Index
	seenRoots := map[string]bool{}
	for _, action := range graph.Roots {
		part, ok := action.Result.(*register.Index)
		if !ok || part == nil {
			return nil, fmt.Errorf("semantic index root %s returned no index", action.Package.PkgPath)
		}
		if !slices.Contains(roots, action.Package.PkgPath) || seenRoots[action.Package.PkgPath] {
			return nil, fmt.Errorf("semantic index has an unexpected or duplicate root %s", action.Package.PkgPath)
		}
		seenRoots[action.Package.PkgPath] = true
		parts = append(parts, part)
	}
	if len(seenRoots) != len(roots) {
		return nil, fmt.Errorf("semantic index analyzed %d roots, need %d", len(seenRoots), len(roots))
	}
	return lintsites.ComposeIndexes(selection, parts)
}
