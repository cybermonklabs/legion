package tables

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

const architectureDir = ".dispatch/architecture"
const envoyTree = "packages/envoy"

// Module is a note directly under dispatch-server. Paths includes its descendants' claims;
// DependsOn contains the note IDs from the module note, including any outside Dispatch.
type Module struct {
	ID        string
	Paths     []string
	DependsOn []string
}

type claimKind uint8

const (
	directoryClaim claimKind = iota
	fileClaim
	globClaim
)

type claim struct {
	path   string
	note   string
	module string
	kind   claimKind
	depth  int
}

func readArchitectureNotes(repo fs.FS) (notes.Model, error) {
	dir, err := fs.Sub(repo, architectureDir)
	if err != nil {
		return notes.Model{}, fmt.Errorf("%s: %w", architectureDir, err)
	}
	noteSet, err := notes.ReadSet(dir, architectureDir, notes.IsNote)
	if err != nil {
		return notes.Model{}, fmt.Errorf("%s: %w", architectureDir, err)
	}
	model, err := notes.Parse(noteSet.Files)
	if err != nil {
		return notes.Model{}, fmt.Errorf("%s: %w", architectureDir, err)
	}
	return model, nil
}

func (s *Set) readModules(repo fs.FS) error {
	model, err := readArchitectureNotes(repo)
	if err != nil {
		return err
	}
	return s.setModules(repo, model)
}

func (s *Set) setModules(repo fs.FS, model notes.Model) error {
	parents := make(map[string]string, len(model.Components))
	modules := make(map[string]int)
	for _, note := range model.Components {
		parents[note.ID] = note.Parent
		if note.Parent == "dispatch-server" {
			id, ok := strings.CutPrefix(note.ID, "dispatch-")
			if !ok || id == "" {
				return fmt.Errorf("%s.md: a note under dispatch-server must be named dispatch-<module>.md", note.ID)
			}
			modules[note.ID] = len(s.Modules)
			s.Modules = append(s.Modules, Module{ID: id, DependsOn: note.DependsOn})
		}
	}

	claimedBy := make(map[string]string)
	for _, note := range model.Components {
		var module *Module
		for id := note.ID; id != ""; id = parents[id] {
			if index, ok := modules[id]; ok {
				module = &s.Modules[index]
				break
			}
		}
		if module == nil {
			continue
		}
		for _, raw := range note.Paths {
			name := path.Clean(raw)
			if previous, ok := claimedBy[name]; ok {
				if previous != note.ID {
					return claimConflict(name, previous, note.ID)
				}
				continue
			}
			c, err := readClaim(repo, name, note.ID)
			if err != nil {
				return err
			}
			c.module = module.ID
			claimedBy[name] = note.ID
			module.Paths = append(module.Paths, raw)
			s.claims = append(s.claims, c)
		}
	}
	s.stores = sync.OnceValue(func() map[string][]string { return s.findStorePackages(repo) })
	return nil
}

func readClaim(repo fs.FS, name, note string) (claim, error) {
	c := claim{path: name, note: note}
	info, err := fs.Stat(repo, name)
	switch {
	case err == nil && info.IsDir():
		c.kind = directoryClaim
		if name != "." {
			c.depth = strings.Count(name, "/") + 1
		}
	case err == nil:
		c.kind = fileClaim
	case errors.Is(err, fs.ErrNotExist):
		c.kind = globClaim
		if _, err := path.Match(name, ""); err != nil {
			return claim{}, fmt.Errorf("%s.md: invalid path glob %q: %w", note, name, err)
		}
	default:
		return claim{}, fmt.Errorf("%s.md: read claim %q: %w", note, name, err)
	}
	return c, nil
}

// ModuleOf returns the most specific note's module, or an empty string for an unclaimed path.
// name is a file or directory path relative to the repository.
func (s *Set) ModuleOf(name string) (string, error) {
	name = path.Clean(name)
	if !fs.ValidPath(name) {
		return "", fmt.Errorf("%q is not a repository-relative path", name)
	}
	var best, tied *claim
	for i := range s.claims {
		c := &s.claims[i]
		if !c.matches(name) {
			continue
		}
		switch {
		case best == nil || c.rank() > best.rank():
			best, tied = c, nil
		case c.rank() == best.rank() && c.note != best.note:
			tied = c
		}
	}
	if tied != nil {
		return "", claimConflict(name, best.note, tied.note)
	}
	if best == nil {
		return "", nil
	}
	return best.module, nil
}

func (c claim) matches(name string) bool {
	switch c.kind {
	case directoryClaim:
		return c.path == "." || name == c.path || strings.HasPrefix(name, c.path) && name[len(c.path)] == '/'
	case fileClaim:
		return name == c.path
	default:
		matched, _ := path.Match(c.path, name) // readModules has checked the pattern.
		return matched
	}
}

func (c claim) rank() int {
	if c.kind == directoryClaim {
		return c.depth
	}
	return math.MaxInt // Any file or file glob beats any directory.
}

func claimConflict(name, first, second string) error {
	return fmt.Errorf("%q is claimed by both %s.md and %s.md", name, first, second)
}

// LintPackages reads the module notes in root and returns the sorted, non-overlapping
// Go package patterns used by the Dispatch lint.
func LintPackages(ctx context.Context, root string) ([]string, error) {
	repo := os.DirFS(root)
	var set Set
	if err := set.readModules(repo); err != nil {
		return nil, err
	}

	candidates := map[string]struct{}{}
	add := func(name string, directory bool) {
		if !directory {
			if !strings.HasSuffix(name, ".go") {
				return
			}
			name = path.Dir(name)
		}
		if name == envoyTree {
			candidates["./..."] = struct{}{}
		} else if rel, ok := strings.CutPrefix(name, envoyTree+"/"); ok {
			candidates["./"+rel+"/..."] = struct{}{}
		}
	}
	for _, c := range set.claims {
		if c.kind != globClaim {
			add(c.path, c.kind == directoryClaim)
			continue
		}
		matches, err := fs.Glob(repo, c.path)
		if err != nil {
			return nil, fmt.Errorf("%s.md: expand claim %q: %w", c.note, c.path, err)
		}
		for _, name := range matches {
			info, err := fs.Stat(repo, name)
			if err != nil {
				return nil, fmt.Errorf("%s.md: read claim match %q: %w", c.note, name, err)
			}
			add(name, info.IsDir())
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	// A package lists all its matching patterns, including overlapping ones.
	// -find asks Go to find the packages without loading their dependencies.
	args := []string{"-find", "-f", "{{range .Match}}{{println .}}{{end}}"}
	matches, err := goList(ctx, filepath.Join(root, envoyTree), append(args, slices.Sorted(maps.Keys(candidates))...))
	if err != nil {
		return nil, err
	}
	clear(candidates)
	for _, pattern := range matches {
		candidates[pattern] = struct{}{}
	}
	if _, ok := candidates["./..."]; ok {
		return []string{"./..."}, nil
	}
	patterns := slices.Sorted(maps.Keys(candidates))
	return slices.DeleteFunc(patterns, func(pattern string) bool {
		root := strings.TrimSuffix(strings.TrimPrefix(pattern, "./"), "/...")
		for dir := path.Dir(root); dir != "."; dir = path.Dir(dir) {
			if _, covered := candidates["./"+dir+"/..."]; covered {
				return true
			}
		}
		return false
	}), nil
}

func goList(ctx context.Context, dir string, args []string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil, fmt.Errorf("go list: %w: %s", err, exitErr.Stderr)
	}
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	return strings.Fields(string(out)), nil
}
