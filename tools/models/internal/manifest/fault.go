package manifest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func PatchRemovals(summary string) map[string]bool {
	removed := map[string]bool{}
	for line := range Lines(summary) {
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
	return removed
}

func (w GoWorkspace) FaultWorkspace(ctx context.Context, patch string) (GoWorkspace, error) {
	tree, err := os.MkdirTemp("", "model-fault-workspace-")
	if err != nil {
		return GoWorkspace{}, err
	}
	defer os.RemoveAll(tree)
	tree, err = filepath.EvalSymlinks(tree)
	if err != nil {
		return GoWorkspace{}, err
	}
	removed := map[string]bool{}
	fill := pinFill(w.root, tree, removed)
	base := w
	paths := []string{"go.work"}
	for _, directory := range w.Directories {
		for _, name := range []string{"go.mod", "go.sum"} {
			read, err := base.Resolve(filepath.Join(directory, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return GoWorkspace{}, err
			}
			paths = append(paths, read)
		}
	}
	touched, err := PatchPaths(filepath.Join(w.root, patch))
	if err != nil {
		return GoWorkspace{}, err
	}
	for name, created := range touched {
		if !created {
			paths = append(paths, name)
		}
	}
	for _, name := range paths {
		if _, err := fill(name); err != nil {
			return GoWorkspace{}, err
		}
	}
	if err := base.CopyLinks(tree); err != nil {
		return GoWorkspace{}, err
	}
	full := filepath.Join(w.root, patch)
	if _, err := gitApply(ctx, tree, "-p1", full); err != nil {
		return GoWorkspace{}, err
	}
	summary, err := gitApply(ctx, tree, "--summary", "-p1", full)
	if err != nil {
		return GoWorkspace{}, err
	}
	for name := range PatchRemovals(summary) {
		removed[name] = true
	}
	return w.InTree(ctx, tree, fill)
}

// GitApply is the git arguments that apply a fault patch: whitespace must match exactly and no
// attributes file applies, whatever git's settings say, as the placement checks
// (tests/models/agentsession/proof-controls-applies.sh) apply it, so a setting such as
// apply.whitespace=fix cannot move a hunk to another place.
var GitApply = []string{"-c", "core.attributesFile=" + os.DevNull, "-c", "apply.ignoreWhitespace=no", "-c", "apply.whitespace=nowarn", "apply"}

// GitApplyEnv makes env the environment of a fault patch's git apply in dir. It drops every GIT_
// variable, such as a GIT_CONFIG_PARAMETERS or GIT_WORK_TREE inherited from a git hook, then gives
// git no user or system config and no repository: a GIT_DIR that does not exist makes git treat dir
// as plain files wherever dir is. (GIT_CEILING_DIRECTORIES cannot do this for every dir, since it
// splits at a colon.)
func GitApplyEnv(env map[string]string, dir string) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	maps.DeleteFunc(env, func(key, _ string) bool { return strings.HasPrefix(key, "GIT_") })
	env["GIT_DIR"] = filepath.Join(dir, ".no-git-repository")
	env["GIT_CONFIG_GLOBAL"] = os.DevNull
	env["GIT_CONFIG_NOSYSTEM"] = "1"
}

// gitApplyEnviron is the process environment made by GitApplyEnv for a git apply in dir.
func gitApplyEnviron(dir string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if key, value, ok := strings.Cut(kv, "="); ok {
			env[key] = value
		}
	}
	GitApplyEnv(env, dir)
	environ := make([]string, 0, len(env))
	for _, key := range slices.Sorted(maps.Keys(env)) {
		environ = append(environ, key+"="+env[key])
	}
	return environ
}

func gitApply(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append(slices.Clone(GitApply), args...)...)
	cmd.Dir = dir
	cmd.Env = gitApplyEnviron(dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git apply %s: %s", strings.Join(args, " "), OneLine(string(out)))
	}
	return string(out), nil
}

func pinFill(root, tree string, skip map[string]bool) func(string) ([]string, error) {
	var fill func(name string) ([]string, error)
	fill = func(name string) ([]string, error) {
		name = filepath.Clean(name)
		if skip[name] {
			return nil, nil
		}
		source, target := filepath.Join(root, name), filepath.Join(tree, name)
		info, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, err
			}
			var links []string
			for _, pin := range []string{"go.mod", "go.sum"} {
				more, err := fill(filepath.Join(name, pin))
				if err != nil {
					return nil, err
				}
				links = append(links, more...)
			}
			return links, nil
		}
		if _, err := os.Lstat(target); err == nil {
			return nil, nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			text, err := os.Readlink(source)
			if err != nil {
				return nil, err
			}
			return []string{name}, os.Symlink(text, target)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", name)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(target, data, 0o600)
	}
	return fill
}
