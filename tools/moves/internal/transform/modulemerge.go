package transform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/version"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
)

func init() { Register(manifest.ModuleMerge, moduleMergeTree) }

// moduleMergeTree rewrites imports in the object store, then lets Go construct and tidy
// the root module in a disposable checkout. Only the resulting module files are read back.
func moduleMergeTree(ctx context.Context, r *gitx.Repo, tree string, m manifest.Manifest) (string, error) {
	tree, err := r.Tree(ctx, tree)
	if err != nil {
		return "", err
	}
	entries, err := r.LsTree(ctx, tree)
	if err != nil {
		return "", err
	}
	byPath := make(map[string]gitx.Entry, len(entries))
	for _, e := range entries {
		byPath[e.Path] = e
	}
	var folded []*modfile.File
	var pairs []renamePair
	for _, source := range m.Sources {
		name := path.Join(source, "go.mod")
		e, present := byPath[name]
		if !present {
			continue
		}
		data, err := r.Blob(ctx, e.OID)
		if err != nil {
			return "", err
		}
		f, err := modfile.Parse(name, data, nil)
		if err != nil {
			return "", err
		}
		if f.Module == nil {
			return "", fmt.Errorf("%s has no module directive", name)
		}
		folded = append(folded, f)
		pairs = append(pairs, renamePair{oldImport: f.Module.Mod.Path, newImport: m.Module + "/" + source})
	}
	// The source module files are gone after a fold. In particular, a second application
	// must not tidy a branch's already-folded root again or reinterpret its new imports.
	if len(folded) == 0 {
		return tree, nil
	}
	if _, present := byPath["go.mod"]; present {
		return "", occupiedDestination(ctx, m, []string{"go.mod"})
	}
	slices.SortFunc(pairs, func(a, b renamePair) int { return len(b.oldImport) - len(a.oldImport) })

	var edits []gitx.Edit
	deleted := map[string]bool{"go.sum": true, "go.work": true, "go.work.sum": true}
	for _, source := range m.Sources {
		for _, name := range []string{"go.mod", "go.sum", "go.work", "go.work.sum"} {
			deleted[path.Join(source, name)] = true
		}
	}
	for p := range deleted {
		if _, present := byPath[p]; present {
			edits = append(edits, gitx.Edit{Path: p, Delete: true})
		}
	}
	var prefixes []string
	var needles []textNeedle
	for _, p := range pairs {
		prefixes = append(prefixes, p.oldImport)
		needles = append(needles, textNeedle{old: p.oldImport, new: p.newImport, importPath: true})
	}
	hits, err := r.Grep(ctx, tree, prefixes, nil)
	if err != nil {
		return "", err
	}
	selected, err := manifest.Select(ctx, r, m.NonGoTargets, hits)
	if err != nil {
		return "", err
	}
	var oids []string
	var files []gitx.Entry
	for _, p := range hits {
		e := byPath[p]
		if !deleted[p] && e.Type == "blob" && e.Mode != "120000" && (strings.HasSuffix(p, ".go") || selected[p]) {
			files = append(files, e)
			oids = append(oids, e.OID)
		}
	}
	contents, err := r.Blobs(ctx, oids)
	if err != nil {
		return "", err
	}
	treeHas := func(p string) bool { _, present := byPath[p]; return present }
	var changed []gitx.Entry
	var written [][]byte
	for _, e := range files {
		original := contents[e.OID]
		var data []byte
		if strings.HasSuffix(e.Path, ".go") {
			data = rewriteGo(original, pairs, nil)
		} else {
			data = rewriteText(original, needles, treeHas, nil, nil)
		}
		if !bytes.Equal(data, original) {
			changed = append(changed, e)
			written = append(written, data)
		}
	}
	ids, err := r.HashBlobs(ctx, written)
	if err != nil {
		return "", err
	}
	for i, e := range changed {
		edits = append(edits, gitx.Edit{Path: e.Path, Mode: e.Mode, OID: ids[i]})
	}
	rewritten, err := r.EditTree(ctx, tree, edits)
	if err != nil {
		return "", err
	}
	scratch, err := os.MkdirTemp("", "legion-carry-module-merge-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := r.CheckoutTree(ctx, rewritten, scratch); err != nil {
		return "", err
	}
	// go mod edit requires a file; it writes every directive into this empty one.
	if err := os.WriteFile(filepath.Join(scratch, "go.mod"), nil, 0o666); err != nil {
		return "", err
	}
	// Go parses the map's replacements on their own and prints them without writing. Each
	// applies after the folded replacements, so the folded ones it supersedes are dropped.
	overridden := map[module.Version]bool{}
	if len(m.Replace) > 0 {
		mapEdit := []string{"mod", "edit", "-print"}
		for _, rep := range m.Replace {
			mapEdit = append(mapEdit, "-replace="+rep)
		}
		out, err := mergeGo(ctx, scratch, mapEdit...)
		if err != nil {
			return "", err
		}
		mapped, err := modfile.Parse("go.mod", out, nil)
		if err != nil {
			return "", err
		}
		for _, rep := range mapped.Replace {
			overridden[rep.Old] = true
		}
	}
	args, err := mergedModuleArgs(folded, pairs, m, overridden)
	if err != nil {
		return "", err
	}
	if _, err := mergeGo(ctx, scratch, append([]string{"mod", "edit"}, args...)...); err != nil {
		return "", err
	}
	if _, err := mergeGo(ctx, scratch, "mod", "tidy"); err != nil {
		return "", err
	}
	var moduleEdits []gitx.Edit
	for _, name := range []string{"go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(scratch, name))
		// go mod tidy writes no go.sum for a module with no dependencies, and the fold has
		// already deleted the root's.
		if errors.Is(err, os.ErrNotExist) && name == "go.sum" {
			continue
		}
		if err != nil {
			return "", err
		}
		oid, err := r.HashBlob(ctx, data)
		if err != nil {
			return "", err
		}
		moduleEdits = append(moduleEdits, gitx.Edit{Path: name, Mode: "100644", OID: oid})
	}
	return r.EditTree(ctx, rewritten, moduleEdits)
}

// mergedModuleArgs retains the folded build lists as inputs to Go's own tidy. Go, not
// this function, decides which requirements and checksums the rewritten source needs.
// overridden holds the old side of each map replacement, which supersedes the folded
// replacements of that module version, or of every version where it names none.
func mergedModuleArgs(folded []*modfile.File, pairs []renamePair, m manifest.Manifest, overridden map[module.Version]bool) ([]string, error) {
	internal := make(map[string]bool, len(folded))
	for _, f := range folded {
		internal[f.Module.Mod.Path] = true
	}
	var goVersion, toolchain string
	requires := map[string]string{}
	tools := map[string]bool{}
	replaces := map[module.Version]module.Version{}
	for _, f := range folded {
		if f.Go != nil && version.Compare("go"+f.Go.Version, "go"+goVersion) > 0 {
			goVersion = f.Go.Version
		}
		// The first toolchain is kept, even default, which is no version; a higher version replaces it.
		if f.Toolchain != nil && (toolchain == "" || version.Compare(f.Toolchain.Name, toolchain) > 0) {
			toolchain = f.Toolchain.Name
		}
		for _, req := range f.Require {
			if !internal[req.Mod.Path] && semver.Compare(req.Mod.Version, requires[req.Mod.Path]) > 0 {
				requires[req.Mod.Path] = req.Mod.Version
			}
		}
		for _, tool := range f.Tool {
			mapped, _ := rewriteImportPath(tool.Path, pairs)
			tools[mapped] = true
		}
		for _, rep := range f.Replace {
			// Local directories cease to be module dependencies after the fold, and the map's
			// replacements supersede the folded ones they match.
			if rep.New.Version == "" || overridden[rep.Old] || overridden[module.Version{Path: rep.Old.Path}] {
				continue
			}
			if previous, present := replaces[rep.Old]; present && previous != rep.New {
				return nil, fmt.Errorf("folded modules have conflicting replacements for %s: %s and %s; the map's replace must name the final one", rep.Old, previous, rep.New)
			}
			replaces[rep.Old] = rep.New
		}
	}
	args := []string{"-module=" + m.Module}
	if goVersion != "" {
		args = append(args, "-go="+goVersion)
	}
	if toolchain != "" {
		args = append(args, "-toolchain="+toolchain)
	}
	for _, p := range slices.Sorted(maps.Keys(requires)) {
		args = append(args, "-require="+p+"@"+requires[p])
	}
	for _, p := range slices.Sorted(maps.Keys(tools)) {
		args = append(args, "-tool="+p)
	}
	var replacements []string
	for old, new := range replaces {
		from := old.Path
		if old.Version != "" {
			from += "@" + old.Version
		}
		replacements = append(replacements, "-replace="+from+"="+new.Path+"@"+new.Version)
	}
	slices.Sort(replacements)
	args = append(args, replacements...)
	for _, rep := range m.Replace {
		args = append(args, "-replace="+rep)
	}
	for _, ignore := range m.Ignore {
		args = append(args, "-ignore="+ignore)
	}
	return args, nil
}

func mergeGo(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	// Proxy, cache, checksum and toolchain settings are the caller's environment's. A workspace or
	// -modfile from outside the scratch checkout must not select another module file. An empty
	// GOFLAGS falls back to the go env file's, so that file is not read (GOENV=off).
	cmd.Env = append(os.Environ(), "GOWORK=off", "GO111MODULE=on", "GOFLAGS=", "GOENV=off")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s%s", strings.Join(args, " "), err, out, stderr.Bytes())
	}
	return out, nil
}
