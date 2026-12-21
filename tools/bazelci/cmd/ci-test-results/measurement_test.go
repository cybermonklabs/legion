package main

import (
	"strings"
	"testing"
)

// smokeBuild is packages/envoy/internal/smoke/BUILD.bazel at b7563a8277b6f7c0f422231635dc920d5f053ce0.
const smokeBuild = `load("//bazel/go:defs.bzl", "go_test")
load("//bazel/go:srcs.bzl", "go_srcs")  # keep

go_test(
    name = "smoke_test",
    srcs = [
        "listener_test.go",
        "rdsbundle_test.go",
        "subject_not_deployed_test.go",
    ],
    data = [
        ":commands_go_srcs",  # keep
        "//packages/envoy:docker/rds-global-bundle.pem",  # keep
        # The image the tests run (ENVOY_SMOKE_IMAGE), which the envoy-smoke job builds before
        # them (//packages/envoy:smoke_image, in its smoke-image unit): a change to an input of the
        # image reaches these tests too.
        "//packages/envoy:smoke_image",  # keep
    ],
    # Its tests run the host go in the checkout (testcheckout), with the runner's module cache.
    tags = [
        "no-sandbox",
        "requires-network",
    ],  # keep
    deps = [
        "//packages/envoy/internal/bus",
        "//packages/envoy/internal/bus/bustest",
        "//packages/envoy/internal/cmdtest",
        "//packages/envoy/internal/contracts",
        "//packages/envoy/internal/testnats",
        "@com_github_docker_docker//api/types/container",
        "@com_github_nats_io_nats_go//:nats_go",
        "@com_github_testcontainers_testcontainers_go//:testcontainers-go",
        "@com_github_testcontainers_testcontainers_go//exec",
        "@com_github_testcontainers_testcontainers_go//network",
        "@com_github_testcontainers_testcontainers_go//wait",
        "@com_github_testcontainers_testcontainers_go_modules_nats//:nats",
    ],
)

# The systemroots probe rdsbundle_test.go builds with the host go (cmdtest.BuildCommand), as its
# sources (bazel/go:srcs.bzl): no test runs a binary Bazel built, so a run of smoke_test compiles
# nothing of it.
# keep
go_srcs(
    name = "commands_go_srcs",
    deps = [
        "//packages/envoy/internal/smoke/systemroots",
    ],
)
`

// busRules is packages/envoy/internal/bus/BUILD.bazel at b7563a8277b6f7c0f422231635dc920d5f053ce0,
// cut to its two test rules, the first cut to the arguments around its tags.
const busRules = `load("//bazel/go:defs.bzl", "anchored", "go_library", "go_test", "go_test_part")

go_test(
    name = "bus_test",
    embed = [":bus"],
    # Under --config=natslive its live tests start NATS containers through testcontainers.
    tags = [
        "no-sandbox",
        "requires-network",
    ],  # keep
    # forced-order.sh's runs of this package compile its tests (go_srcs of
    # //packages/envoy/scripts:forced_order_go_srcs).
    visibility = ["//packages/envoy/scripts:__pkg__"],  # keep
)

# The one test the race build cannot run (//go:build !race), in the plain build.
# keep
go_test_part(
    name = "bus_norace_test",
    of = "bus_test",
    args = [
        "-test.run",
        anchored(["TestHoldsSeedAllocatesAtMostOneCopyPerDecoding"]),
    ],
)
`

func TestClassifyBuildAcceptsOnlyExternalTagsOnTestRules(t *testing.T) {
	t.Parallel()
	tagsBlock := "    # Its tests run the host go in the checkout (testcheckout), with the runner's module cache.\n    tags = [\n        \"no-sandbox\",\n        \"requires-network\",\n    ],  # keep\n"
	untagged := strings.Replace(smokeBuild, tagsBlock, "", 1)
	if untagged == smokeBuild {
		t.Fatal("the smoke BUILD file has no tags block to remove")
	}
	edit := func(base, old, new string) string {
		t.Helper()
		out := strings.Replace(base, old, new, 1)
		if out == base {
			t.Fatalf("%q is not in the file", old)
		}
		return out
	}
	smokeTagged := edit(smokeBuild, `        "no-sandbox",`, "        \"external\",\n        \"no-sandbox\",")
	busTagged := edit(busRules, `        "no-sandbox",`, "        \"external\",\n        \"no-sandbox\",")
	noraceArgs := "        anchored([\"TestHoldsSeedAllocatesAtMostOneCopyPerDecoding\"]),\n    ],\n"
	// A comment line right after a statement, before a blank line or the end, is that statement's
	// own After comment, which buildtools' FormatString does not print.
	smokeNoted := smokeBuild + "# The probe's sources end the package.\n"
	for _, c := range []struct {
		name, base, head, class, reason string
	}{
		{"a new element of a tags list", smokeBuild, smokeTagged, "external-tag", ""},
		{"the list rewritten on one line", smokeBuild, edit(smokeBuild, "tags = [\n        \"no-sandbox\",\n        \"requires-network\",\n    ],", `tags = ["external", "no-sandbox", "requires-network"],`), "external-tag", ""},
		{"a new tags attribute with Gazelle's keep", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    tags = [\"external\"],  # keep\n    deps = [\n        \"//packages/envoy/internal/bus\","), "external-tag", ""},
		{"external on both test rules of one file", busRules, edit(busTagged, noraceArgs, noraceArgs+"    tags = [\"external\"],  # keep\n"), "external-tag", ""},
		{"a trailing keep on the added element", smokeBuild, edit(smokeBuild, `        "no-sandbox",`, "        \"external\",  # keep\n        \"no-sandbox\","), "external-tag", ""},
		{"a whole-line keep above the tags line", smokeBuild, edit(smokeTagged, "    tags = [\n", "    # keep\n    tags = [\n"), "other", `rule go_test "smoke_test"`},
		{"a whole-line keep after the tags", smokeBuild, edit(smokeTagged, "    ],  # keep\n    deps = [", "    ],  # keep\n    # keep\n    deps = ["), "other", `rule go_test "smoke_test"`},
		{"a whole-line keep above a new tags attribute", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    # keep\n    tags = [\"external\"],\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", `rule go_test "smoke_test"`},
		{"two trailing keeps on a new tags attribute", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    tags = [\n        \"external\",  # keep\n    ],  # keep\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", `rule go_test "smoke_test"`},
		{"a comment between a new tags name and its equals sign", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    tags  # Measured alone.\n    = [\"external\"],\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", ""},
		{"a comment on a new tags argument's equals line", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    tags = [  # Measured alone.\n        \"external\",\n    ],\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", ""},
		{"a comment inside a new tags argument's list", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    tags = [\n        \"external\",\n        # Measured alone.\n    ],\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", ""},
		{"a trailing comment that is more than keep", smokeBuild, edit(smokeBuild, `        "no-sandbox",`, "        \"external\",  # keep it\n        \"no-sandbox\","), "other", `rule go_test "smoke_test"`},
		{"external in another list of the rule", smokeBuild, edit(smokeBuild, `        "listener_test.go",`, "        \"external\",\n        \"listener_test.go\","), "other", `rule go_test "smoke_test"`},
		{"external on a rule that is not a test", smokeBuild, edit(smokeBuild, `    name = "commands_go_srcs",`, "    name = \"commands_go_srcs\",\n    tags = [\"external\"],"), "other", "is not a test rule"},
		{"another tag beside external", smokeBuild, edit(smokeBuild, `        "no-sandbox",`, "        \"external\",\n        \"manual\",\n        \"no-sandbox\","), "other", `rule go_test "smoke_test"`},
		{"external in place of another tag", smokeBuild, edit(smokeBuild, `        "no-sandbox",`, `        "external",`), "other", `rule go_test "smoke_test"`},
		{"a new tags attribute with another comment", untagged, edit(untagged, "    deps = [\n        \"//packages/envoy/internal/bus\",", "    # Measured alone.\n    tags = [\"external\"],\n    deps = [\n        \"//packages/envoy/internal/bus\","), "other", `rule go_test "smoke_test"`},
		{"a changed comment beside the tag", smokeBuild, edit(smokeTagged, "# keep\ngo_srcs(", "# keep this\ngo_srcs("), "other", `rule go_srcs "commands_go_srcs"`},
		{"a tag and an edited trailing comment on another statement", smokeBuild, edit(smokeTagged, `"go_srcs")  # keep`, `"go_srcs")  # keep: the probe's sources`), "other", "the statement at line 2"},
		{"a tag and an edited comment after another statement", smokeNoted, edit(smokeTagged+"# The probe's sources end the package.\n", "end the package", "close the package"), "other", `rule go_srcs "commands_go_srcs"`},
		{"a tag on one rule and a changed argument on another", busRules, edit(busTagged, `"-test.run",`, `"-test.skip",`), "other", `rule go_test_part "bus_norace_test"`},
	} {
		class, reason := classifyBuild("BUILD.bazel", []byte(c.base), []byte(c.head))
		if class != c.class || !strings.Contains(reason, c.reason) {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, class, reason, c.class, c.reason)
		}
	}
}

// TestOtherReasonReadsOnlyModifiedRegularBuildFiles checks the reason a measurement commit's
// changed file is other before its contents are read: every file but a modified, regular,
// non-executable BUILD.bazel or BUILD file, a workflow among them, has one.
func TestOtherReasonReadsOnlyModifiedRegularBuildFiles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, oldMode, newMode, status, path, reason string
	}{
		{"a modified BUILD.bazel file", "100644", "100644", "M", "packages/envoy/internal/smoke/BUILD.bazel", ""},
		{"a modified BUILD file", "100644", "100644", "M", "tools/BUILD", ""},
		{"a modified workflow", "100644", "100644", "M", ".github/workflows/ci.yaml", "not a BUILD file"},
		{"a modified composite action", "100644", "100644", "M", ".github/actions/bazel-test/action.yml", "not a BUILD file"},
		{"a modified file named like a BUILD file", "100644", "100644", "M", "docs/BUILD.md", "not a BUILD file"},
		{"an added BUILD.bazel file", "000000", "100644", "A", "packages/envoy/new/BUILD.bazel", "status A, not a modification"},
		{"a deleted BUILD.bazel file", "100644", "000000", "D", "packages/envoy/old/BUILD.bazel", "status D, not a modification"},
		{"a BUILD.bazel file made executable", "100644", "100755", "M", "tools/BUILD.bazel", "mode 100644 becomes 100755"},
		{"an executable BUILD.bazel file", "100755", "100755", "M", "tools/BUILD.bazel", "mode 100755, not a regular file"},
		{"a BUILD.bazel symbolic link", "120000", "120000", "M", "tools/BUILD.bazel", "mode 120000, not a regular file"},
	} {
		if reason := otherReason(c.oldMode, c.newMode, c.status, c.path); reason != c.reason {
			t.Errorf("%s: %q, want %q", c.name, reason, c.reason)
		}
	}
}
