package repositoryinputs

import (
	"path"
	"strings"
)

// GlobalFile identifies workspace files that can change every target's actions.
func GlobalFile(p string) bool {
	base := path.Base(p)
	switch base {
	case "MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod",
		".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum":
		return true
	}
	return strings.HasSuffix(base, ".bzl")
}
