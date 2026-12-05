package tables

import (
	"io/fs"
	"path"
	"slices"
	"strings"
)

const dispatchDir = "packages/envoy/internal/dispatch"

// IsStoreFile says whether name is directly in a package named store or ending in store.
func IsStoreFile(name string) bool {
	return strings.HasSuffix(path.Base(path.Dir(name)), "store")
}

// StorePlace gives the repository-relative store and module note to use when adding a store.
func StorePlace(owner string) (store, note string) {
	return path.Join(dispatchDir, "domains", owner, "store"), path.Join(architectureDir, "dispatch-"+owner+".md")
}

// IsTestSupport takes a repository-relative package directory, not a source filename.
func IsTestSupport(name string) bool {
	for dir := path.Clean(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if strings.HasSuffix(path.Base(dir), "test") {
			return true
		}
		switch dir {
		case dispatchDir + "/testlimits", dispatchDir + "/benchtime", "packages/envoy/internal/tests3":
			return true
		}
	}
	return false
}

// StorePackages returns the sorted repository-relative directories of stores held by owner.
// A module holds a store if it claims any of the package's Go files.
func (s *Set) StorePackages(owner string) []string {
	return slices.Clone(s.stores()[owner])
}

func (s *Set) findStorePackages(repo fs.FS) map[string][]string {
	stores := make(map[string][]string)
	type placement struct{ module, dir string }
	seen := make(map[placement]bool)
	add := func(name string) {
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || !IsStoreFile(name) {
			return
		}
		owner, err := s.ModuleOf(name)
		if err != nil || owner == "" {
			return
		}
		dir := path.Dir(name)
		p := placement{owner, dir}
		if !seen[p] {
			stores[owner] = append(stores[owner], dir)
			seen[p] = true
		}
	}
	visited := make(map[string]bool)
	for _, c := range s.claims {
		switch c.kind {
		case fileClaim:
			add(c.path)
		case globClaim:
			matches, _ := fs.Glob(repo, c.path) // A valid glob skips paths it cannot read.
			for _, name := range matches {
				info, err := fs.Stat(repo, name)
				if err == nil && !info.IsDir() {
					add(name)
				}
			}
		case directoryClaim:
			// Store locations are diagnostic suggestions. An unreadable directory supplies none.
			_ = fs.WalkDir(repo, c.path, func(name string, entry fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if entry.IsDir() {
					if entry.Name() == "testdata" || visited[name] {
						return fs.SkipDir
					}
					visited[name] = true
				} else {
					add(name)
				}
				return nil
			})
		}
	}
	for _, paths := range stores {
		slices.Sort(paths)
	}
	return stores
}
