package transform

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

// Import identifies an import by its repository-relative file and package directory.
type Import struct {
	File    string `json:"file"`
	Package string `json:"package"`
}

// ImportChange replaces an input import with imports in the pure kind output.
type ImportChange struct {
	From Import   `json:"from"`
	To   []Import `json:"to"`
}

// PackageChange records a package directory moved by a directory rename.
type PackageChange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Origins describes substitutions before patches and identities removed by the transform.
type Origins struct {
	Imports         []ImportChange  `json:"imports"`
	Packages        []PackageChange `json:"packages"`
	Dropped         []Import        `json:"dropped"`
	DroppedPackages []string        `json:"dropped_packages"`
}

type importOrigin struct{ file, imported, destination string }

type originTrace struct {
	files     map[string][]string
	pairs     []renamePair
	rewritten map[string][2]string
	extracted []importOrigin
	packages  []PackageChange
}

type originTraceKey struct{}

func traceOf(ctx context.Context) *originTrace {
	trace, _ := ctx.Value(originTraceKey{}).(*originTrace)
	return trace
}

type patchTrace struct {
	dropped         *[]Import
	droppedPackages *[]string
	eligible        func(string) bool
}

type patchTraceKey struct{}

func patchTraceOf(ctx context.Context) *patchTrace {
	trace, _ := ctx.Value(patchTraceKey{}).(*patchTrace)
	return trace
}

// ApplyWithOrigins applies the existing kind and patches without Bazel formatting.
// Patches can remove origins, but cannot supply an origin for an added import.
func ApplyWithOrigins(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest, eligible func(string) bool) (string, Origins, error) {
	trace := &originTrace{files: map[string][]string{}, rewritten: map[string][2]string{}}
	kind, err := applyKind(context.WithValue(ctx, originTraceKey{}, trace), r, tree, m)
	if err != nil {
		return "", Origins{}, err
	}
	origins, err := trace.origins(ctx, r, tree, kind, eligible)
	if err != nil {
		return "", Origins{}, err
	}
	patched := kind
	if len(m.Patches) > 0 {
		patches := &patchTrace{dropped: &origins.Dropped, droppedPackages: &origins.DroppedPackages, eligible: eligible}
		patched, err = applyPatches(context.WithValue(ctx, patchTraceKey{}, patches), r, kind, m)
	}
	slices.SortFunc(origins.Dropped, compareOriginImport)
	origins.Dropped = slices.Compact(origins.Dropped)
	slices.Sort(origins.DroppedPackages)
	origins.DroppedPackages = slices.Compact(origins.DroppedPackages)
	return patched, origins, err
}

func (trace *originTrace) origins(ctx context.Context, r *gitx.Repo, before, after string, eligible func(string) bool) (Origins, error) {
	changed, err := r.DiffPaths(ctx, before, after)
	if err != nil {
		return Origins{}, err
	}
	entries, err := r.LsTree(ctx, before)
	if err != nil {
		return Origins{}, err
	}
	if err := refuseSymlinkImporters(entries, eligible); err != nil {
		return Origins{}, err
	}
	old, err := readOriginEntries(ctx, r, entries)
	if err != nil {
		return Origins{}, err
	}
	nextEntries, err := r.LsTree(ctx, after)
	if err != nil {
		return Origins{}, err
	}
	if err := refuseSymlinkImporters(nextEntries, eligible); err != nil {
		return Origins{}, err
	}
	next, err := readOriginEntries(ctx, r, nextEntries)
	if err != nil {
		return Origins{}, err
	}
	files := map[string]bool{}
	for _, file := range changed {
		files[file] = true
	}
	for file := range trace.files {
		files[file] = true
	}
	for _, origin := range trace.extracted {
		files[origin.file] = true
	}
	lostImports := map[string]bool{}
	result := Origins{
		Imports: []ImportChange{}, Packages: append([]PackageChange{}, trace.packages...),
		Dropped: []Import{}, DroppedPackages: []string{},
	}
	for dir := range old.packageDirs {
		if !next.packageDirs[dir] {
			result.DroppedPackages = append(result.DroppedPackages, dir)
		}
	}
	for imported, packages := range old.packages {
		if slices.ContainsFunc(packages, func(pkg originPackage) bool { return !next.packageDirs[pkg.dir] }) {
			lostImports[imported] = true
		}
	}
	importers, err := r.Grep(ctx, before, slices.Sorted(maps.Keys(lostImports)), []string{"*.go"})
	if err != nil {
		return Origins{}, err
	}
	for _, file := range importers {
		files[file] = true
	}
	for file := range files {
		if _, exists := old.entries[file]; !exists || !eligible(file) {
			delete(files, file)
		}
	}
	paths := slices.Sorted(maps.Keys(files))
	if err := old.load(ctx, r, paths); err != nil {
		return Origins{}, err
	}
	for _, file := range paths {
		imports, err := old.imports(ctx, r, file)
		if err != nil {
			return Origins{}, err
		}
		for _, imported := range imports {
			dir := old.packageDir(file, imported)
			if dir == "" {
				if old.localImport(file, imported, eligible) {
					return Origins{}, fmt.Errorf("provenance source %s: cannot resolve preexisting local import %q to a package directory", file, imported)
				}
				continue
			}
			change := ImportChange{From: Import{file, dir}}
			targets, moved := trace.files[file]
			if !moved {
				targets = []string{file}
			}
			rewritten, _ := rewriteImportPath(imported, trace.pairs)
			add := func(destination, wanted string, requirePackageMove bool) error {
				if !eligible(destination) {
					return nil
				}
				found, err := next.imports(ctx, r, destination)
				if err != nil {
					return err
				}
				if slices.Contains(found, wanted) {
					if pkg := next.packageDir(destination, wanted); pkg != "" {
						if requirePackageMove && pkg != change.From.Package &&
							!slices.Contains(trace.packages, PackageChange{From: change.From.Package, To: pkg}) {
							return nil
						}
						value := Import{destination, pkg}
						if !slices.Contains(change.To, value) {
							change.To = append(change.To, value)
						}
					}
				}
				return nil
			}
			for _, destination := range targets {
				if err := add(destination, rewritten, true); err != nil {
					return Origins{}, err
				}
				if pair, ok := trace.rewritten[destination]; ok && imported == pair[0] {
					if err := add(destination, pair[1], false); err != nil {
						return Origins{}, err
					}
				}
			}
			for _, origin := range trace.extracted {
				if origin.file == file && origin.imported == imported {
					if err := add(origin.destination, imported, false); err != nil {
						return Origins{}, err
					}
				}
			}
			slices.SortFunc(change.To, compareOriginImport)
			if len(change.To) != 1 || change.To[0] != change.From {
				result.Imports = append(result.Imports, change)
			}
		}
	}
	slices.SortFunc(result.Packages, func(a, b PackageChange) int {
		return strings.Compare(a.From+"\x00"+a.To, b.From+"\x00"+b.To)
	})
	result.Packages = slices.Compact(result.Packages)
	return result, nil
}

// Removals records exact imports and package directories that no longer exist.
type Removals struct {
	Imports  []Import
	Packages []string
}

// RemovedBetween compares consecutive program trees without granting substitutions.
func RemovedBetween(ctx context.Context, r *gitx.Repo, before, after string, eligible func(string) bool) (Removals, error) {
	changed, err := r.DiffPaths(ctx, before, after)
	if err != nil {
		return Removals{}, err
	}
	entries, err := r.LsTree(ctx, before)
	if err != nil {
		return Removals{}, err
	}
	nextEntries, err := r.LsTree(ctx, after)
	if err != nil {
		return Removals{}, err
	}
	if err := refuseSymlinkImporters(nextEntries, eligible); err != nil {
		return Removals{}, err
	}
	if !slices.ContainsFunc(changed, func(file string) bool {
		return strings.HasSuffix(file, ".go") || path.Base(file) == "go.mod" || file == "go.work"
	}) {
		return Removals{}, nil
	}
	old, err := readOriginEntries(ctx, r, entries)
	if err != nil {
		return Removals{}, err
	}
	next, err := readOriginEntries(ctx, r, nextEntries)
	if err != nil {
		return Removals{}, err
	}
	for _, entry := range entries {
		if entry.Mode == "120000" && eligible(entry.Path) {
			if _, exists := next.entries[entry.Path]; exists {
				return Removals{}, fmt.Errorf("provenance source %s is not a regular file", entry.Path)
			}
		}
	}
	imports, err := removedImports(ctx, r, old, next, changed, eligible)
	if err != nil {
		return Removals{}, err
	}
	remaining := next.packageDirs
	result := Removals{Imports: imports}
	for dir := range old.packageDirs {
		if !remaining[dir] {
			result.Packages = append(result.Packages, dir)
		}
	}
	slices.Sort(result.Packages)
	return result, nil
}

func (trace *patchTrace) patched(ctx context.Context, r *gitx.Repo, before, after string) error {
	if trace == nil || trace.dropped == nil {
		return nil
	}
	removed, err := RemovedBetween(ctx, r, before, after, trace.eligible)
	if err == nil {
		*trace.dropped = append(*trace.dropped, removed.Imports...)
		*trace.droppedPackages = append(*trace.droppedPackages, removed.Packages...)
	}
	return err
}

func removedImports(ctx context.Context, r *gitx.Repo, old, next *originTree, changed []string, eligible func(string) bool) ([]Import, error) {
	resolutionChanged := old.workspace != next.workspace || !maps.Equal(old.modules, next.modules) ||
		slices.ContainsFunc(changed, func(file string) bool { return path.Base(file) == "go.mod" || file == "go.work" })
	if !resolutionChanged {
		for imported, candidates := range old.packages {
			for _, candidate := range next.packages[imported] {
				if !slices.Contains(candidates, candidate) {
					resolutionChanged = true
					break
				}
			}
			if resolutionChanged {
				break
			}
		}
	}
	if resolutionChanged {
		changed = slices.Sorted(maps.Keys(old.entries))
	}
	changed = slices.DeleteFunc(changed, func(file string) bool {
		entry, exists := old.entries[file]
		return !exists || entry.Mode == "120000" || !eligible(file)
	})
	if err := old.load(ctx, r, changed); err != nil {
		return nil, err
	}
	for file, imports := range old.parsed {
		before := old.entries[file]
		after, exists := next.entries[file]
		if exists && before.Type == "blob" && before.Mode != "120000" &&
			after.OID == before.OID && after.Type == before.Type && after.Mode == before.Mode {
			next.parsed[file] = imports
		}
	}
	var dropped []Import
	for _, file := range changed {
		was, err := old.imports(ctx, r, file)
		if err != nil {
			return nil, err
		}
		var now []string
		loaded := false
		for _, imported := range was {
			dir := old.packageDir(file, imported)
			if dir == "" && old.localImport(file, imported, eligible) {
				return nil, fmt.Errorf("provenance source %s: cannot resolve preexisting local import %q to a package directory", file, imported)
			}
			if dir == "" {
				continue
			}
			if !loaded {
				now, err = next.imports(ctx, r, file)
				if err != nil {
					return nil, err
				}
				loaded = true
			}
			if !slices.ContainsFunc(now, func(p string) bool { return next.packageDir(file, p) == dir }) {
				dropped = append(dropped, Import{file, dir})
			}
		}
	}
	return dropped, nil
}

// ImporterEligibility selects Go importers using crossing-scan rules inside scanRoot.
// An empty root preserves the exclusions used outside an explicit scan root.
func ImporterEligibility(scanRoot string) func(string) bool {
	return func(file string) bool {
		return originProgramFile(file, scanRoot)
	}
}

func originProgramFile(file, scanRoot string) bool {
	scoped := scanRoot != "" && (scanRoot == "." || manifest.Under(file, scanRoot))
	if scoped && scanRoot != "." {
		file = strings.TrimPrefix(file, scanRoot+"/")
	}
	base := path.Base(file)
	if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, "_") {
		return false
	}
	for part := range strings.SplitSeq(file, "/") {
		if part == "testdata" || part == "node_modules" || strings.HasPrefix(part, ".") ||
			(!scoped && strings.HasPrefix(part, "_")) {
			return false
		}
	}
	return true
}

func compareOriginImport(a, b Import) int {
	return strings.Compare(a.File+"\x00"+a.Package, b.File+"\x00"+b.Package)
}

type originPackage struct{ dir, module string }

type originTree struct {
	entries          map[string]gitx.Entry
	packages         map[string][]originPackage
	modules          map[string]string
	modulePaths      map[string]string
	replacements     map[string][]*modfile.Replace
	workspace        bool
	parsed           map[string][]string
	packageDirs      map[string]bool
	workReplacements []*modfile.Replace
}

func refuseSymlinkImporters(entries []gitx.Entry, eligible func(string) bool) error {
	for _, entry := range entries {
		if entry.Mode == "120000" && eligible(entry.Path) {
			return fmt.Errorf("provenance source %s is not a regular file", entry.Path)
		}
	}
	return nil
}

func readOriginEntries(ctx context.Context, r *gitx.Repo, entries []gitx.Entry) (*originTree, error) {
	out := &originTree{
		entries:      map[string]gitx.Entry{},
		packages:     map[string][]originPackage{},
		modulePaths:  map[string]string{},
		replacements: map[string][]*modfile.Replace{},
		parsed:       map[string][]string{},
		packageDirs:  map[string]bool{},
	}
	var moduleEntries []gitx.Entry
	var oids []string
	for _, entry := range entries {
		out.entries[entry.Path] = entry
		if path.Base(entry.Path) == "go.mod" && entry.Type == "blob" && entry.Mode != "120000" {
			moduleEntries = append(moduleEntries, entry)
			oids = append(oids, entry.OID)
		}
	}
	work, workspace := out.entries["go.work"]
	if workspace {
		if work.Type != "blob" || work.Mode == "120000" {
			return nil, fmt.Errorf("provenance workspace go.work is not a regular file")
		}
		oids = append(oids, work.OID)
		out.workspace = true
	}
	blobs, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	var used map[string]bool
	if workspace {
		f, err := modfile.ParseWork("go.work", blobs[work.OID], nil)
		if err != nil {
			return nil, err
		}
		out.workReplacements = f.Replace
		used = map[string]bool{}
		for _, use := range f.Use {
			used[path.Clean(use.Path)] = true
		}
	}
	modules := map[string]string{}
	out.modules = modules
	for _, entry := range moduleEntries {
		dir := path.Dir(entry.Path)
		out.modulePaths[dir] = modfile.ModulePath(blobs[entry.OID])
		if !workspace || used[dir] {
			modules[dir] = out.modulePaths[dir]
		}
		if f, err := modfile.Parse(entry.Path, blobs[entry.OID], nil); err == nil {
			out.replacements[dir] = f.Replace
		}
	}
	dirs := map[string]bool{}
	for _, entry := range entries {
		name := path.Base(entry.Path)
		if entry.Type != "blob" || entry.Mode == "120000" || !strings.HasSuffix(name, ".go") ||
			strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "_") || strings.HasPrefix(name, ".") {
			continue
		}
		dir := path.Dir(entry.Path)
		if dirs[dir] {
			continue
		}
		dirs[dir] = true
		out.packageDirs[dir] = true
		root, ok := moduleRoot(out.entries, dir)
		if !ok || modules[root] == "" {
			continue
		}
		rel := dir
		if root != "." {
			rel = strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
		}
		imported := path.Join(modules[root], rel)
		out.packages[imported] = append(out.packages[imported], originPackage{dir, root})
	}
	return out, nil
}

func (tree *originTree) packageDir(file, imported string) string {
	root, ok := moduleRoot(tree.entries, path.Dir(file))
	if !ok {
		if candidates := tree.packages[imported]; tree.workspace && len(candidates) == 1 {
			return candidates[0].dir
		}
		return ""
	}
	if tree.modulePaths[root] == "" {
		return ""
	}
	if tree.modules[root] == "" {
		if manifest.Under(imported, tree.modulePaths[root]) {
			dir := path.Join(root, strings.TrimPrefix(imported, tree.modulePaths[root]))
			if owner, ok := moduleRoot(tree.entries, dir); ok && owner == root && tree.packageDirs[dir] {
				return dir
			}
		}
		for _, replacement := range tree.replacements[root] {
			if replacement.Old.Version != "" && manifest.Under(imported, replacement.Old.Path) {
				return ""
			}
		}
		return tree.replacedPackageDir(root, imported)
	}
	candidates := tree.packages[imported]
	if !tree.workspace {
		for _, candidate := range candidates {
			if candidate.module == root {
				return candidate.dir
			}
		}
		return tree.replacedPackageDir(root, imported)
	}
	if len(candidates) == 1 {
		return candidates[0].dir
	}
	return tree.replacedPackageDir(root, imported)
}

func (tree *originTree) applicableReplacements(root string) [2][]*modfile.Replace {
	replacements := [2][]*modfile.Replace{tree.replacements[root]}
	if tree.modules[root] != "" {
		replacements[1] = tree.workReplacements
	}
	return replacements
}

func (tree *originTree) replacedPackageDir(root, imported string) string {
	var replacement *modfile.Replace
	for _, candidates := range tree.applicableReplacements(root) {
		for _, candidate := range candidates {
			if candidate.Old.Version == "" && manifest.Under(imported, candidate.Old.Path) &&
				(replacement == nil || len(candidate.Old.Path) >= len(replacement.Old.Path)) {
				replacement = candidate
			}
		}
	}
	if replacement == nil || replacement.New.Version != "" {
		return ""
	}
	target := replacement.New.Path
	if target != "." && target != ".." && !strings.HasPrefix(target, "./") && !strings.HasPrefix(target, "../") {
		return ""
	}
	base := root
	if slices.Contains(tree.workReplacements, replacement) {
		base = "."
	}
	target = path.Join(base, target)
	if target == ".." || strings.HasPrefix(target, "../") {
		return ""
	}
	dir := target
	if suffix := strings.TrimPrefix(imported, replacement.Old.Path); suffix != "" {
		dir = path.Join(target, suffix)
	}
	if owner, ok := moduleRoot(tree.entries, dir); ok && owner == target && tree.packageDirs[dir] && tree.modulePaths[target] != "" {
		return dir
	}
	return ""
}

func (tree *originTree) localImport(file, imported string, eligible func(string) bool) bool {
	for root, module := range tree.modulePaths {
		if module != "" && !manifest.Under(root, manifest.RegistryDir) &&
			eligible(path.Join(root, "module.go")) && manifest.Under(imported, module) {
			return true
		}
	}
	root, _ := moduleRoot(tree.entries, path.Dir(file))
	for _, replacements := range tree.applicableReplacements(root) {
		for _, replacement := range replacements {
			if replacement.New.Version == "" && manifest.Under(imported, replacement.Old.Path) {
				return true
			}
		}
	}
	return false
}

func (tree *originTree) load(ctx context.Context, r *gitx.Repo, files []string) error {
	var oids []string
	for _, file := range files {
		entry, exists := tree.entries[file]
		if !exists || !strings.HasSuffix(file, ".go") {
			continue
		}
		if entry.Type != "blob" || entry.Mode == "120000" {
			return fmt.Errorf("provenance source %s is not a regular file", file)
		}
		oids = append(oids, entry.OID)
	}
	blobs, err := r.Blobs(ctx, oids)
	if err != nil {
		return err
	}
	for _, file := range files {
		entry, exists := tree.entries[file]
		if !exists || !strings.HasSuffix(file, ".go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, blobs[entry.OID], parser.ImportsOnly)
		if err != nil {
			return err
		}
		var imports []string
		for _, spec := range parsed.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !slices.Contains(imports, value) {
				imports = append(imports, value)
			}
		}
		tree.parsed[file] = imports
	}
	return nil
}

func (tree *originTree) imports(ctx context.Context, r *gitx.Repo, file string) ([]string, error) {
	if imports, ok := tree.parsed[file]; ok {
		return imports, nil
	}
	if err := tree.load(ctx, r, []string{file}); err != nil {
		return nil, err
	}
	return tree.parsed[file], nil
}
