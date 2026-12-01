package manifest

import (
	"context"
	"encoding/json"
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// GoWorkspace is the repository-local module closure needed by a Go check.
// Directories are repository-relative; Go is the highest module/workspace version.
type GoWorkspace struct {
	Directories []string
	Go          string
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
	var result GoWorkspace
	root, err := filepath.Abs(root)
	if err != nil {
		return result, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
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
	var visit func(string) error
	visit = func(directory string) error {
		full := filepath.Join(root, directory)
		if filepath.IsAbs(directory) {
			full = directory
		}
		// Check lexical escapes before resolving, to name even a nonexistent target.
		if !Within(root, filepath.Clean(full)) {
			return fmt.Errorf("Go module %s is outside the repository", directory)
		}
		resolved, err := filepath.EvalSymlinks(full)
		if err != nil {
			return err
		}
		if !Within(root, resolved) {
			return fmt.Errorf("Go module %s is outside the repository", directory)
		}
		local, err := filepath.Rel(root, resolved)
		if err != nil {
			return err
		}
		if seen[local] {
			return nil
		}
		seen[local] = true
		var mod struct {
			Go      string
			Replace []struct {
				Old, New struct{ Path, Version string }
			}
		}
		if err := goJSON(ctx, resolved, []string{"mod", "edit", "-json"}, &mod); err != nil {
			return err
		}
		newest(mod.Go)
		result.Directories = append(result.Directories, local)
		for _, replace := range mod.Replace {
			if replace.New.Version != "" {
				continue
			}
			target := replace.New.Path
			if !filepath.IsAbs(target) {
				target = filepath.Join(resolved, target)
			}
			if !Within(root, filepath.Clean(target)) {
				return fmt.Errorf("%s/go.mod replaces %s with %s, which is outside the repository", local, replace.Old.Path, replace.New.Path)
			}
			if err := visit(target); err != nil {
				return err
			}
		}
		return nil
	}
	for _, module := range modules {
		if err := visit(module); err != nil {
			return result, err
		}
	}
	if result.Go == "" {
		result.Go = "1.21"
	}
	return result, nil
}

// Write places a workspace at tree, referring only to that tree's module copies.
func (w GoWorkspace) Write(tree, base string) error {
	var text strings.Builder
	fmt.Fprintf(&text, "go %s\n\nuse (\n", w.Go)
	for _, module := range w.Directories {
		fmt.Fprintf(&text, "\t%s\n", strconv.Quote(filepath.ToSlash(filepath.Join(base, module))))
	}
	text.WriteString(")\n")
	return os.WriteFile(filepath.Join(tree, "go.work"), []byte(text.String()), 0o600)
}
