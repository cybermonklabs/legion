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

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

type treeOptions struct {
	lean, axioms bool
	test         *manifest.GoTest
	quintTests   []string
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

func (s *session) tree(ctx context.Context, model manifest.Model, opts treeOptions) (string, error) {
	paths := append([]string{model.Dir}, opts.quintTests...)
	if opts.lean || opts.test != nil {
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
		if err != nil {
			return "", err
		}
		for dir, embeds := range packages {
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
	tree, err := os.MkdirTemp(s.work, "tree-")
	if err != nil {
		return "", err
	}
	if err := copyPaths(s.Root, tree, paths); err != nil {
		os.RemoveAll(tree)
		return "", err
	}
	return tree, nil
}

func copyPaths(source, target string, paths []string) error {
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
		if err := copyPath(root, p, filepath.Join(target, p), info, nil); err != nil {
			return err
		}
		if info.IsDir() {
			directories = append(directories, p)
		}
	}
	return nil
}

func copyPath(root *os.Root, source, target string, info fs.FileInfo, parents []fs.FileInfo) error {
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
			name := entry.Name()
			if name == ".git" || name == ".jj" || name == "__pycache__" || name == ".lake" {
				continue
			}
			p := filepath.Join(source, name)
			child, err := root.Stat(p)
			if err != nil {
				return err
			}
			if err := copyPath(root, p, filepath.Join(target, name), child, parents); err != nil {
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
