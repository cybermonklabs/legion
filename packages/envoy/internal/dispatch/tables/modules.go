package tables

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
)

const architectureDir = ".dispatch/architecture"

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

func (s *Set) readModules(repo fs.FS) error {
	dir, err := fs.Sub(repo, architectureDir)
	if err != nil {
		return fmt.Errorf("%s: %w", architectureDir, err)
	}
	noteSet, err := notes.ReadSet(dir, architectureDir, notes.IsNote)
	if err != nil {
		return fmt.Errorf("%s: %w", architectureDir, err)
	}
	model, err := notes.Parse(noteSet.Files)
	if err != nil {
		return fmt.Errorf("%s: %w", architectureDir, err)
	}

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
			c := claim{path: name, note: note.ID, module: module.ID}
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
					return fmt.Errorf("%s.md: invalid path glob %q: %w", note.ID, name, err)
				}
			default:
				return fmt.Errorf("%s.md: read claim %q: %w", note.ID, name, err)
			}
			claimedBy[name] = note.ID
			module.Paths = append(module.Paths, raw)
			s.claims = append(s.claims, c)
		}
	}
	s.stores = sync.OnceValue(func() map[string][]string { return s.findStorePackages(repo) })
	return nil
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
