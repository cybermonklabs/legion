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
	if model.Kind == "quint" {
		// Each Quint file the model imports from outside its directory, which validation requires
		// an inputs entry to name, goes into every stage's tree.
		imports, err := manifest.QuintImportsOutside(s.Root, filepath.Join(s.Root, model.Dir))
		if err != nil {
			return "", err
		}
		for _, imp := range imports {
			paths = append(paths, imp.Path)
		}
	}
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
	if opts.test != nil {
		test := *opts.test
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
		if model.Kind == "quint" {
			paths = append(paths, manifest.ToolRows)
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
	return tree, nil
}

func (s *session) populateTree(ctx context.Context, m manifest.Model, opts treeOptions, tree string, paths []string) error {
	if err := copyPaths(ctx, s.Root, tree, paths); err != nil {
		return err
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
			if err := copyPath(ctx, root, lake, filepath.Join(tree, lake), info, nil, true); err != nil {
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

func copyPaths(ctx context.Context, source, target string, paths []string) error {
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
		info, err := root.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := copyPath(ctx, root, p, filepath.Join(target, p), info, nil, false); err != nil {
			return err
		}
		if info.IsDir() {
			directories = append(directories, p)
		}
	}
	return nil
}

func copyPath(ctx context.Context, root *os.Root, source, target string, info fs.FileInfo, parents []fs.FileInfo, verbatim bool) error {
	if ctx.Err() != nil {
		return context.Cause(ctx)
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
			if !verbatim && (name == ".git" || name == ".jj" || name == "__pycache__" || name == ".lake") {
				continue
			}
			p := filepath.Join(source, name)
			if verbatim && entry.Type()&fs.ModeSymlink != 0 {
				link, err := root.Readlink(p)
				if err != nil {
					return err
				}
				if err := os.Symlink(link, filepath.Join(target, name)); err != nil {
					return err
				}
				continue
			}
			child, err := root.Stat(p)
			if err != nil {
				return err
			}
			if err := copyPath(ctx, root, p, filepath.Join(target, name), child, parents, verbatim); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("copy %s: not a regular file", source)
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
