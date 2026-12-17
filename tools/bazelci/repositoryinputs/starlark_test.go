package repositoryinputs

import (
	"os"
	"slices"
	"testing"
)

// MODULE.bazel's Starlark is each file a use_repo_rule or a use_extension names, through the
// module's own name and a relative load too, and each main-repository file those load; a file of
// another repository is no file of the checkout.
func TestModuleStarlarkFollowsMODULEBazelsLoads(t *testing.T) {
	root := t.TempDir()
	put(t, root, "MODULE.bazel", `module(name = "fixture")
r = use_repo_rule("//bazel:rule.bzl", "r")
ext = use_extension("@fixture//bazel/ext:ext.bzl", "ext")
other = use_extension("@other//:ext.bzl", "other")
`)
	put(t, root, "bazel/rule.bzl", "load(\":shared.bzl\", \"x\")\nload(\"@bazel_tools//tools/build_defs/repo:http.bzl\", \"http_archive\")\n")
	put(t, root, "bazel/shared.bzl", "x = 1\n")
	put(t, root, "bazel/ext/ext.bzl", "load(\"//bazel:shared.bzl\", \"x\")\nload(\":deeper.bzl\", \"y\")\n")
	put(t, root, "bazel/ext/deeper.bzl", "y = 2\n")
	put(t, root, "bazel/unloaded.bzl", "z = 3\n")
	got, err := ModuleStarlark(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"bazel/ext/deeper.bzl", "bazel/ext/ext.bzl", "bazel/rule.bzl", "bazel/shared.bzl"}; !slices.Equal(got, want) {
		t.Fatalf("ModuleStarlark = %q, want %q", got, want)
	}
}

// A file MODULE.bazel loads that the checkout lacks is an error, not an empty list.
func TestModuleStarlarkRefusesAMissingFile(t *testing.T) {
	root := t.TempDir()
	put(t, root, "MODULE.bazel", "r = use_repo_rule(\"//bazel:rule.bzl\", \"r\")\n")
	if got, err := ModuleStarlark(root); err == nil {
		t.Fatalf("ModuleStarlark = %q with no bazel/rule.bzl", got)
	}
}

// The checkout's own MODULE.bazel loads its repository rules and extensions, and none is a
// package's load, so the writer makes each an input of every failed target.
func TestModuleStarlarkOfTheCheckout(t *testing.T) {
	root := os.Getenv("REPOSITORY_INPUTS_ROOT")
	if root == "" {
		root = "../../.."
	}
	got, err := ModuleStarlark(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"bazel/ci_tools.bzl", "bazel/postgres/extensions.bzl"} {
		if !slices.Contains(got, want) {
			t.Errorf("ModuleStarlark lacks %s: %q", want, got)
		}
	}
	if slices.Contains(got, "bazel/go/defs.bzl") {
		t.Errorf("ModuleStarlark holds a macro file only packages load: %q", got)
	}
	t.Logf("MODULE.bazel loads %d Starlark files of the checkout: %q", len(got), got)
}
