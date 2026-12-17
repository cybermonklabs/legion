package repositoryinputs

import (
	"path"
	"slices"
)

// GlobalNames are the base names of the workspace files that can change every target's actions.
// A Starlark file is none of them: it changes the targets whose packages load it, which
// `bazel query 'buildfiles(...)'` names, and every target where MODULE.bazel loads it
// (ModuleStarlark).
var GlobalNames = []string{"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod",
	".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum"}

// GlobalFile identifies workspace files that can change every target's actions.
func GlobalFile(p string) bool {
	return slices.Contains(GlobalNames, path.Base(p))
}
