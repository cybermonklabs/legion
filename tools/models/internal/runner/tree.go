package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

type treeOptions struct {
	lean, axioms bool
	test         *manifest.GoTest
	extra        []string
	patched      map[string]bool
	fault, warm  string
	workspace    *manifest.GoWorkspace
}

func (s *session) inputs(model manifest.Model, use string) []string {
	var paths []string
	for _, input := range model.Inputs {
		if input.Use == use && (input.Depth == "ci" || s.options.Depth == "deep") {
			paths = append(paths, input.Path)
		}
	}
	return paths
}

// Quint callers can still enumerate their verdict rows without a tree when the limit ends.
func (s *session) quintTree(ctx context.Context, model manifest.Model, opts treeOptions) (string, error) {
	tree, err := s.tree(ctx, model, opts)
	if err != nil && limitDetail(ctx, "") != "" {
		return "", nil
	}
	return tree, err
}

func (s *session) tree(ctx context.Context, model manifest.Model, opts treeOptions) (string, error) {
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	paths := append([]string{model.Dir}, opts.extra...)
	copyCode := opts.lean || opts.test != nil
	for path := range opts.patched {
		paths = append(paths, path)
		copyCode = copyCode || slices.ContainsFunc(model.Code, func(code string) bool { return manifest.Within(code, path) })
	}
	if copyCode {
		paths = append(paths, model.Code...)
	}
	if opts.axioms {
		paths = append(paths, model.Lean.AxiomsScript)
	}
	var workspace manifest.GoWorkspace
	if opts.test != nil {
		test := *opts.test
		modules := []string{test.Module}
		if manifest.RegularFile(filepath.Join(s.Root, "tools/go.mod")) {
			modules = append(modules, "tools")
			paths = append(paths, "tools/go.mod", "tools/go.sum", "tools/models")
		}
		var err error
		workspace, err = manifest.Workspace(ctx, s.Root, modules...)
		if err != nil {
			return "", err
		}
		opts.workspace = &workspace
		for _, directory := range workspace.Directories[1:] {
			if directory != "tools" || test.Module == "tools" {
				paths = append(paths, directory)
			}
		}
		paths = append(paths, manifest.Path, manifest.ToolRows, ".github/actions/install-model-tools", ".github/scripts/ci-tools.sh", "go.work", "go.work.sum")
		if manifest.RegularFile(filepath.Join(s.Root, manifest.Path)) {
			inputs, err := manifest.ValidationInputs(ctx, s.Root)
			if err != nil {
				return "", err
			}
			paths = append(paths, inputs...)
		}
		paths = append(paths, filepath.Join(test.Module, "go.mod"), filepath.Join(test.Module, "go.sum"), filepath.Join(test.Module, test.Package, "testdata"))
		paths = append(paths, s.inputs(model, "go-test-data")...)
		packages, err := s.Packages(ctx, test)
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if err != nil {
			return "", err
		}
		for dir, embeds := range packages {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			entries, err := os.ReadDir(filepath.Join(s.Root, dir))
			if err != nil {
				return "", err
			}
			for _, entry := range entries {
				p := filepath.Join(dir, entry.Name())
				if manifest.RegularFile(filepath.Join(s.Root, p)) {
					paths = append(paths, p)
				}
			}
			for _, file := range embeds {
				paths = append(paths, filepath.Join(dir, file))
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	tree, err := os.MkdirTemp(s.work, "tree-")
	if err != nil {
		return "", err
	}
	if err := s.populateTree(ctx, model, opts, tree, paths); err != nil {
		os.RemoveAll(tree)
		return "", err
	}
	if opts.test != nil {
		if opts.fault != "" {
			// The copy plan came from the checkout before the patch. A patched
			// go.mod or go.work may name a module no input names, so the
			// patched workspace is read with the copy still open: each module
			// it reaches that the tree lacks is copied now, over no patched
			// file and without a path the patch removed.
			removed, err := s.patchRemovals(ctx, tree, opts.fault)
			if err == nil {
				workspace, err = workspace.InTree(ctx, tree, func(path string) ([]string, error) {
					var links []string
					err := copyPaths(ctx, s.Root, tree, []string{path}, copyMode{keep: true, removed: removed, links: &links})
					return links, err
				})
			}
			if err == nil {
				err = workspace.CopyLinks(tree)
			}
			if err != nil {
				os.RemoveAll(tree)
				return "", err
			}
		}
		// The tree holds the members' go.mod files as the checkout does, so Go
		// applies their replacements itself; Mirror points the absolute ones
		// at the tree.
		err := workspace.Write(tree, tree)
		if err == nil {
			err = workspace.Mirror(ctx, tree)
		}
		if err != nil {
			os.RemoveAll(tree)
			return "", err
		}
	}
	return tree, nil
}

// patchRemovals names the paths a fault's patch deletes or renames away, as
// git apply reads the patch. Its summary writes " delete [mode <mode>] <path>"
// for a deletion and " rename <old> => <new> (<score>%)" for a rename, with
// the leading directories the two share written once, as "<dir>/{<old> => <new>}".
func (s *session) patchRemovals(ctx context.Context, tree, patch string) (map[string]bool, error) {
	out := s.capture(ctx, checker.Command{Args: []string{"git", "apply", "--summary", "-p1", filepath.Join(s.Root, patch)}, Dir: tree, Env: s.env})
	if out.Problem != "" {
		return nil, errors.New(out.Problem)
	}
	if out.Code != 0 {
		return nil, fmt.Errorf("git apply could not read the patch: %s", manifest.OneLine(out.Text))
	}
	removed := map[string]bool{}
	for line := range manifest.Lines(out.Text) {
		if name, ok := strings.CutPrefix(line, " delete mode "); ok {
			if _, name, ok = strings.Cut(name, " "); ok {
				removed[filepath.Clean(name)] = true
			}
		} else if name, ok := strings.CutPrefix(line, " delete "); ok {
			removed[filepath.Clean(name)] = true
		} else if names, ok := strings.CutPrefix(line, " rename "); ok {
			if end := strings.LastIndex(names, " ("); end >= 0 {
				names = names[:end]
			}
			shared := ""
			if open := strings.Index(names, "{"); open >= 0 && strings.HasSuffix(names, "}") {
				shared, names = names[:open], names[open+1:len(names)-1]
			}
			if old, _, ok := strings.Cut(names, " => "); ok {
				removed[filepath.Clean(shared+old)] = true
			}
		}
	}
	return removed, nil
}

func (s *session) populateTree(ctx context.Context, m manifest.Model, opts treeOptions, tree string, paths []string) error {
	var links []string
	mode := copyMode{}
	if opts.workspace != nil {
		// Copy what the kernel reads. os.Root follows at most eight links and
		// refuses an absolute target inside the repository, where the walk
		// follows the kernel's 40 and takes such a target. So the copy follows
		// no link: it takes each listed path where the walk resolves it, and
		// writes each link it meets inside a directory as a link, which the
		// walk then follows, so that the copy takes what the link leads to.
		// CopyLinks makes each link the walk passed through as the kernel
		// reads it.
		paths = slices.Clone(paths)
		for i, p := range paths {
			read, err := opts.workspace.Resolve(p)
			if errors.Is(err, fs.ErrNotExist) {
				continue // copyPaths leaves out a path the checkout does not hold.
			}
			if err != nil {
				return err
			}
			paths[i] = read
		}
		mode.links = &links
	}
	if err := copyPaths(ctx, s.Root, tree, paths, mode); err != nil {
		return err
	}
	if opts.workspace != nil {
		// A link's target may hold what an earlier pass copied, as a link to
		// an ancestor of an input does, so the later passes keep each path
		// the tree holds: both copies come from one checkout.
		mode.keep = true
		copied := slices.Clone(paths)
		for len(links) > 0 {
			var next []string
			for _, link := range links {
				read, err := opts.workspace.Resolve(link)
				if errors.Is(err, fs.ErrNotExist) {
					continue // A link that leads nowhere stays one, as in the checkout.
				}
				if err != nil {
					return err
				}
				if !slices.ContainsFunc(copied, func(p string) bool { return manifest.Within(p, read) }) {
					copied, next = append(copied, read), append(next, read)
				}
			}
			links = nil
			if err := copyPaths(ctx, s.Root, tree, next, mode); err != nil {
				return err
			}
		}
		if err := opts.workspace.CopyLinks(tree); err != nil {
			return err
		}
	}
	if opts.warm != "" {
		lake := filepath.Join(m.Dir, ".lake")
		source := filepath.Join(opts.warm, lake)
		if info, err := os.Stat(source); err == nil && info.IsDir() {
			root, err := os.OpenRoot(opts.warm)
			if err != nil {
				return err
			}
			defer root.Close()
			if err := copyPath(ctx, root, lake, filepath.Join(tree, lake), info, nil, copyMode{verbatim: true}); err != nil {
				return err
			}
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if opts.fault != "" {
		out := s.capture(ctx, checker.Command{Args: []string{"git", "apply", "-p1", filepath.Join(s.Root, opts.fault)}, Dir: tree, Env: s.env})
		if out.Problem != "" {
			return errors.New(out.Problem)
		}
		if out.Incomplete() || out.Code != 0 {
			return fmt.Errorf("patch did not apply in the copy: %s", manifest.OneLine(out.Text))
		}
	}
	return ctx.Err()
}

// copyMode says how the copy reads the source and what it leaves in the target.
type copyMode struct {
	verbatim bool            // copy a link as a link, and the build directories a warm tree needs
	keep     bool            // leave a path the target holds already, such as one a fault's patch wrote
	removed  map[string]bool // leave out a path a fault's patch deleted or renamed away
	links    *[]string       // copy a link as a link, and add its path here for the walk to follow
}

// asLinks says whether the copy writes a link as a link, rather than copying
// what os.Root reads through it.
func (mode copyMode) asLinks() bool { return mode.verbatim || mode.links != nil }

func copyPaths(ctx context.Context, source, target string, paths []string, mode copyMode) error {
	paths = slices.Clone(paths)
	for i, p := range paths {
		paths[i] = filepath.Clean(p)
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	slices.SortStableFunc(paths, func(a, b string) int { return strings.Count(a, "/") - strings.Count(b, "/") })
	root, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer root.Close()
	var directories []string
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if slices.ContainsFunc(directories, func(dir string) bool { return manifest.Within(dir, p) }) {
			continue
		}
		stat := root.Stat
		if mode.asLinks() {
			stat = root.Lstat
		}
		info, err := stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := copyPath(ctx, root, p, filepath.Join(target, p), info, nil, mode); err != nil {
			return err
		}
		if info.IsDir() {
			directories = append(directories, p)
		}
	}
	return nil
}

func copyPath(ctx context.Context, root *os.Root, source, target string, info fs.FileInfo, parents []fs.FileInfo, mode copyMode) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if mode.removed[source] {
		return nil
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return copyLink(root, source, target, mode)
	}
	if info.IsDir() {
		for _, parent := range parents {
			if os.SameFile(parent, info) {
				return fmt.Errorf("copy %s: directory link forms a cycle", source)
			}
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return err
		}
		entries, err := fs.ReadDir(root.FS(), source)
		if err != nil {
			return err
		}
		parents = append(parents, info)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			if !mode.verbatim && (name == ".git" || name == ".jj" || name == "__pycache__" || name == ".lake") {
				continue
			}
			p := filepath.Join(source, name)
			stat := root.Stat
			if mode.asLinks() {
				stat = root.Lstat
			}
			child, err := stat(p)
			if err != nil {
				return err
			}
			if err := copyPath(ctx, root, p, filepath.Join(target, name), child, parents, mode); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("copy %s: not a regular file", source)
	}
	if mode.keep {
		if _, err := os.Lstat(target); err == nil {
			return nil // The tree holds this file; a fault's patch may have written it.
		}
	}
	in, err := root.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := copyFile(in, target, info.Mode().Perm()); err != nil {
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

// copyLink writes the link source at target with the text it holds in the
// source, and adds it to the links the walk follows.
func copyLink(root *os.Root, source, target string, mode copyMode) error {
	if mode.links != nil {
		*mode.links = append(*mode.links, source)
	}
	if mode.keep {
		if _, err := os.Lstat(target); err == nil {
			return nil // The tree holds this path; a fault's patch may have written it.
		}
	}
	text, err := root.Readlink(source)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	return os.Symlink(text, target)
}

func copyFile(in io.Reader, target string, mode fs.FileMode) (err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}()
	_, err = io.Copy(file, in)
	return err
}
