package repositoryinputs

import (
	"path"
	"slices"
	"strings"
)

var GlobalNames = []string{"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", "WORKSPACE.bzlmod",
	".bazelversion", ".bazelrc", ".bazelignore", "go.work", "go.work.sum", "go.mod", "go.sum"}

// .bazelrc's imports (bazel/rc/<concern>.bazelrc) are Bazel's configuration as .bazelrc is.
var GlobalSuffixes = []string{".bzl", ".bazelrc"}

// GlobalFile identifies workspace files that can change every target's actions.
func GlobalFile(p string) bool {
	base := path.Base(p)
	if slices.Contains(GlobalNames, base) {
		return true
	}
	for _, suffix := range GlobalSuffixes {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}
