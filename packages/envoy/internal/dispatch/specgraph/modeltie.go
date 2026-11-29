package specgraph

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Tie gives the paths the models command reads for t. The Go package closures use the same
// reader as GoTies, but from each test's module with GOWORK=off, as the models command runs them.
func (m *ModelCode) Tie(t Test, reads TestReads) Tie {
	model, err := m.find(t)
	if err != nil {
		return Tie{Why: err.Error()}
	}
	if model == nil {
		return Tie{Why: fmt.Sprintf("%s has no property for %q", modelManifestPath, t.Selector)}
	}

	root, err := os.OpenRoot(m.Dir)
	if err != nil {
		return Tie{Why: err.Error()}
	}
	defer root.Close()
	paths := []string{modelManifestPath, "tests/models/models.py"}
	modelPaths := append([]string{model.Dir}, model.Code...)
	for _, fault := range model.Faults {
		modelPaths = append(modelPaths, fault.Patch)
	}
	for _, input := range model.Inputs {
		modelPaths = append(modelPaths, input.Path)
	}
	for _, path := range modelPaths {
		if !modelRepoPath(path) {
			return Tie{Why: fmt.Sprintf("%s: %q is not a repository path", modelManifestPath, path)}
		}
		info, err := root.Stat(filepath.FromSlash(path))
		if err != nil {
			return Tie{Why: err.Error()}
		}
		if info.IsDir() {
			path += "/**"
		}
		paths = append(paths, path)
	}
	for _, test := range model.GoTests {
		pkg := strings.TrimPrefix(test.Package, "./")
		if (test.Module != "." && (!modelRepoPath(test.Module) || strings.HasPrefix(test.Module, "-"))) ||
			(pkg != "." && !modelRepoPath(pkg)) || strings.HasPrefix(test.Package, "-") {
			return Tie{Why: fmt.Sprintf("%s: invalid Go test module %q or package %q", modelManifestPath, test.Module, test.Package)}
		}
		tie := goTestTie(test.Module, test.Package, []string{"GOWORK=off"}, reads)
		if !tie.Known {
			return tie
		}
		paths = append(paths, tie.Paths...)
	}
	tie, err := NewTie(paths)
	if err != nil {
		return Tie{Why: err.Error()}
	}
	return tie
}

// modelRepoPath takes literal paths from the manifest, not the globs a tie can hold.
func modelRepoPath(path string) bool {
	return isRepoPath(path) && filepath.IsLocal(filepath.FromSlash(path)) && !strings.ContainsAny(path, "*\\\x00\r\n")
}
