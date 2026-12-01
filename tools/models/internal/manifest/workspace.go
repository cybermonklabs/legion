package manifest

import (
	"context"
	"encoding/json"
	"fmt"
	"go/version"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// GoWorkspace is the repository-local module closure needed by a Go check.
// Directories are repository-relative; Go is the highest module/workspace version.
type GoWorkspace struct {
	Directories  []string
	Inputs       []string
	Go           string
	replacements []goReplacement
	modulePaths  map[string]string
	links        map[string]string
	root         string
	roots        []string
}

type goReplacement struct {
	path, version, directory string
}

func goJSON(ctx context.Context, dir string, args []string, value any) error {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	data, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("go %s: %s", strings.Join(args, " "), OneLine(string(exit.Stderr)))
		}
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// Workspace reads Go's own JSON, not a second parser for go.mod or go.work.
// Every local replacement is checked, including unused and transitive replaces.
func Workspace(ctx context.Context, root string, modules ...string) (GoWorkspace, error) {
	return workspace(ctx, root, "", modules...)
}

// InTree reads patched metadata, relocating original absolute replacements
// before resolving them so discovery never reads the original module's files.
func (w GoWorkspace) InTree(ctx context.Context, tree string) (GoWorkspace, error) {
	return workspace(ctx, tree, w.root, w.roots...)
}

func workspace(ctx context.Context, root, original string, modules ...string) (GoWorkspace, error) {
	result := GoWorkspace{modulePaths: map[string]string{}, links: map[string]string{}, roots: modules}
	root, err := filepath.Abs(root)
	if err != nil {
		return result, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	result.root = root
	relocate := func(path string) (string, error) {
		if original != "" && filepath.IsAbs(path) && Within(original, path) {
			local, err := filepath.Rel(original, path)
			if err != nil {
				return "", err
			}
			path = filepath.Join(root, local)
		}
		if !Within(root, filepath.Clean(path)) {
			return "", fmt.Errorf("Go module %s is outside the repository", path)
		}
		return path, nil
	}
	active := map[string]bool{}
	var resolve func(string) (string, error)
	resolve = func(path string) (string, error) {
		path, err := relocate(path)
		if err != nil {
			return "", err
		}
		local, err := filepath.Rel(root, path)
		if err != nil {
			return "", err
		}
		current := root
		for _, part := range strings.Split(local, string(filepath.Separator)) {
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return "", err
			}
			if info.Mode()&os.ModeSymlink == 0 {
				continue
			}
			if active[current] {
				return "", fmt.Errorf("cyclic Go replacement symlink: %s", current)
			}
			target, err := os.Readlink(current)
			if err != nil {
				return "", err
			}
			destination := target
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(current), target)
			} else {
				target, err = relocate(target)
				if err != nil {
					return "", err
				}
				destination, err = filepath.Rel(filepath.Dir(current), target)
				if err != nil {
					return "", err
				}
			}
			active[current] = true
			target, err = resolve(target)
			delete(active, current)
			if err != nil {
				return "", err
			}
			link, _ := filepath.Rel(root, current)
			result.Inputs = append(result.Inputs, link)
			result.links[link] = destination
			current = target
		}
		return current, nil
	}
	newest := func(v string) {
		if v != "" && (result.Go == "" || version.Compare("go"+v, "go"+result.Go) > 0) {
			result.Go = v
		}
	}
	if RegularFile(filepath.Join(root, "go.work")) {
		var work struct{ Go string }
		if err := goJSON(ctx, root, []string{"work", "edit", "-json", filepath.Join(root, "go.work")}, &work); err != nil {
			return result, err
		}
		newest(work.Go)
	}
	seen := map[string]bool{}
	var visit func(string) (string, error)
	visit = func(directory string) (string, error) {
		full := directory
		if !filepath.IsAbs(full) {
			full = filepath.Join(root, full)
		}
		resolved, err := resolve(full)
		if err != nil {
			return "", err
		}
		local, err := filepath.Rel(root, resolved)
		if err != nil {
			return "", err
		}
		if seen[local] {
			return local, nil
		}
		seen[local] = true
		var mod struct {
			Module  struct{ Path string }
			Go      string
			Replace []struct {
				Old, New struct{ Path, Version string }
			}
		}
		if err := goJSON(ctx, resolved, []string{"mod", "edit", "-json"}, &mod); err != nil {
			return "", err
		}
		newest(mod.Go)
		result.Directories = append(result.Directories, local)
		result.modulePaths[local] = mod.Module.Path
		for _, replace := range mod.Replace {
			if replace.New.Version != "" {
				continue
			}
			target := replace.New.Path
			if !filepath.IsAbs(target) {
				target = filepath.Join(resolved, target)
			}
			target, err = relocate(target)
			if err != nil {
				return "", err
			}
			declared, _ := filepath.Rel(root, target)
			result.Inputs = append(result.Inputs, declared)
			directory, err := visit(target)
			if err != nil {
				return "", err
			}
			result.replacements = append(result.replacements, goReplacement{replace.Old.Path, replace.Old.Version, directory})
		}
		return local, nil
	}
	for _, module := range modules {
		if _, err := visit(module); err != nil {
			return result, err
		}
	}
	if result.Go == "" {
		result.Go = "1.21"
	}
	slices.Sort(result.Inputs)
	result.Inputs = slices.Compact(result.Inputs)
	return result, nil
}

// CopyLinks preserves immediate link targets and relative link text. Absolute
// targets are re-rooted into the copy without flattening replacement chains.
func (w GoWorkspace) CopyLinks(tree string) error {
	for _, name := range slices.Sorted(maps.Keys(w.links)) {
		link := filepath.Join(tree, name)
		target := w.links[name]
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			return err
		}
		if err := os.RemoveAll(link); err != nil {
			return err
		}
		if err := os.Symlink(target, link); err != nil {
			return err
		}
	}
	return nil
}

// Write places a workspace at tree, referring only to that tree's module copies.
func (w GoWorkspace) Write(tree, base string) error {
	var text strings.Builder
	fmt.Fprintf(&text, "go %s\n\nuse (\n", w.Go)
	for _, module := range w.Directories {
		fmt.Fprintf(&text, "\t%s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, module))))
	}
	text.WriteString(")\n")
	replaced := map[string]string{}
	for _, replace := range w.replacements {
		if w.modulePaths[replace.directory] == replace.path {
			continue // Workspace membership already resolves this identity locally.
		}
		key := replace.path + "\x00" + replace.version
		if previous, ok := replaced[key]; ok {
			if previous != replace.directory {
				return fmt.Errorf("conflicting local replacements for %s %s", replace.path, replace.version)
			}
			continue
		}
		replaced[key] = replace.directory
		fmt.Fprintf(&text, "\nreplace %s", strconv.Quote(replace.path))
		if replace.version != "" {
			fmt.Fprintf(&text, " %s", replace.version)
		}
		fmt.Fprintf(&text, " => %s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, replace.directory))))
	}
	return os.WriteFile(filepath.Join(tree, "go.work"), []byte(text.String()), 0o600)
}
