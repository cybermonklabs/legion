package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

# The one test the race build cannot run (//go:build !race), for envoy-go's race-impossible unit.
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

// raceDocsWorkflow is a job of ci-job-envoy-go-race-docs.yaml at b7563a8277b6f7c0f422231635dc920d5f053ce0,
// cut to the steps around its test step.
const raceDocsWorkflow = `name: envoy-go-race-docs
on:
  workflow_call:
jobs:
  envoy-go-race-docs:
    name: envoy-go-race-docs (leg ${{ matrix.leg }})
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - name: Check the service allows this lane's Dispatch processes
        run: .github/scripts/pg-connection-ceiling.sh "${{ job.services.postgres.id }}"
      - name: Race-test the document service
        run: |
          set -o pipefail
          go test -json -race -count=1 -timeout 60m
        working-directory: packages/envoy
`

// uploadStep is the go-test-events-upload step as the workflows at that commit declare it.
const uploadStep = `      - name: Upload the go test events
        if: always()
        uses: ./.github/actions/go-test-events-upload
        with:
          check-run-id: ${{ job.check_run_id }}
`

func TestClassifyWorkflowAcceptsOnlyOneAddedUploadStep(t *testing.T) {
	t.Parallel()
	var declared []any
	if err := yaml.Unmarshal([]byte(uploadStep), &declared); err != nil || len(declared) != 1 {
		t.Fatalf("the declared upload step parses as %v (%v), want one step", declared, err)
	}
	check := "        run: .github/scripts/pg-connection-ceiling.sh \"${{ job.services.postgres.id }}\"\n"
	for _, c := range []struct {
		name, head, class string
	}{
		{"the upload step after the test step", raceDocsWorkflow + "\n      # Keep each Go run's test2json events, including on failure.\n" + uploadStep, "upload-overlay"},
		{"if: false joined to the step before it", strings.Replace(raceDocsWorkflow, check, check+"        if: false\n"+uploadStep, 1), "other"},
		{"the upload step with another condition", raceDocsWorkflow + strings.Replace(uploadStep, "always()", "success()", 1), "other"},
		{"two upload steps", raceDocsWorkflow + uploadStep + uploadStep, "other"},
		{"the upload step and another runner", strings.Replace(raceDocsWorkflow, "ubuntu-24.04", "ubuntu-24.04-arm", 1) + uploadStep, "other"},
	} {
		if class, reason := classifyWorkflow([]byte(raceDocsWorkflow), []byte(c.head), declared); class != c.class {
			t.Errorf("%s: %s (%s), want %s", c.name, class, reason, c.class)
		}
	}
}
