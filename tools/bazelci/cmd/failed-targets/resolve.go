package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// resolveInputs returns the inputs, each read in the checkout at root, with every file they read
// that a change can touch: each symlink an input's path crosses, the file the path ends at, and each
// file under an input that is a directory. A symlink that leaves the checkout, to an absolute path
// or above root, and a path that resolves to nothing, are errors: no repository file names what
// they read.
func resolveInputs(root string, inputs []string) ([]string, error) {
	return newResolver(root).inputs(inputs)
}

type resolver struct {
	root                string
	paths               map[string]resolution
	dirsForCurrentInput map[string]bool
}

type resolution struct {
	files []string
	err   error
}

func newResolver(root string) *resolver {
	return &resolver{root: root, paths: map[string]resolution{}}
}

func (r *resolver) inputs(inputs []string) ([]string, error) {
	all := slices.Clone(inputs)
	var errs []string
	for _, p := range inputs {
		res, ok := r.paths[p]
		if !ok {
			r.dirsForCurrentInput = map[string]bool{}
			res.files, res.err = r.path(p)
			r.paths[p] = res
		}
		all = append(all, res.files...)
		if res.err != nil {
			errs = append(errs, res.err.Error())
		}
	}
	slices.Sort(all)
	all = slices.Compact(all)
	if len(errs) > 0 {
		return all, errors.New(strings.Join(errs, "; "))
	}
	return all, nil
}

func (r *resolver) path(rel string) ([]string, error) {
	var found []string
	done := ""
	rest := strings.Split(path.Clean(rel), "/")
	for links := 0; len(rest) > 0; {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if done == "" {
				return found, fmt.Errorf("%s leaves the checkout", rel)
			}
			if done = path.Dir(done); done == "." {
				done = ""
			}
			continue
		}
		next := path.Join(done, part)
		info, err := os.Lstat(filepath.Join(r.root, filepath.FromSlash(next)))
		if err != nil {
			return found, fmt.Errorf("%s does not resolve: %w", rel, err)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			done = next
			continue
		}
		if links++; links > 40 {
			return found, fmt.Errorf("%s crosses more than 40 symlinks", rel)
		}
		found = append(found, next)
		target, err := os.Readlink(filepath.Join(r.root, filepath.FromSlash(next)))
		if err != nil {
			return found, fmt.Errorf("%s: the symlink %s does not read: %w", rel, next, err)
		}
		if filepath.IsAbs(target) {
			return found, fmt.Errorf("%s: the symlink %s leaves the checkout, to %s", rel, next, target)
		}
		// The target is relative to the directory the link is in, which done is.
		rest = append(strings.Split(filepath.ToSlash(target), "/"), rest...)
	}
	info, err := os.Stat(filepath.Join(r.root, filepath.FromSlash(done)))
	if err != nil {
		return found, fmt.Errorf("%s does not resolve: %w", rel, err)
	}
	if !info.IsDir() {
		return append(found, done), nil
	}
	files, err := r.dir(done)
	if err != nil {
		return append(found, files...), fmt.Errorf("%s: %w", rel, err)
	}
	return append(found, files...), nil
}

func (r *resolver) dir(dir string) ([]string, error) {
	if r.dirsForCurrentInput[dir] {
		return nil, nil
	}
	r.dirsForCurrentInput[dir] = true
	var files []string
	err := filepath.WalkDir(filepath.Join(r.root, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(r.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			linked, err := r.path(rel)
			files = append(files, linked...)
			return err
		case d.IsDir():
			if rel != dir && r.dirsForCurrentInput[rel] {
				return filepath.SkipDir
			}
			r.dirsForCurrentInput[rel] = true
			return nil
		default:
			files = append(files, rel)
			return nil
		}
	})
	return files, err
}

// workspacePackages lists the packages of the workspace at root: each directory, relative to root
// with "" for root itself, that holds a BUILD or BUILD.bazel file, but the deleted packages and
// the directories REPO.bazel's ignore_directories names by name everywhere (version control and
// node_modules). Its other entries hold no tracked file, so no change removes a file there.
// Directory symlinks are not followed: leaving out their packages makes the reader's reach wider,
// not narrower.
func workspacePackages(root string, deleted []string) ([]string, error) {
	var err error
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("the workspace %s is not a directory", root)
	}
	var packages []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != root && (d.Name() == ".git" || d.Name() == ".jj" || d.Name() == "node_modules") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			info, err := os.Stat(p)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if !info.Mode().IsRegular() {
				return nil
			}
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() != "BUILD" && d.Name() != "BUILD.bazel" {
			return nil
		}
		if d.Type()&fs.ModeSymlink == 0 && !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); rel == "." {
			rel = ""
		}
		if !slices.Contains(deleted, rel) {
			packages = append(packages, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(packages)
	return slices.Compact(packages), nil
}
