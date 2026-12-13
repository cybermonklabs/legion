#!/usr/bin/env python3
"""Generate the audited abc7d87c input census, not execution or cache-pass evidence.

The numbered memberships below refer to target-source-research.md's historical
1-94 numbering, not to LIST offsets. LIST alone selects and orders retained rows.
Bazel CI shares partition labels; only cluster_test has multiple test shards.
"""

from collections import Counter
import json
from pathlib import Path
import re
import sys

sys.dont_write_bytecode = True

from declared_input_inventory import KINDS, load, read_list

BASE = "abc7d87cc9895afeb52951022a883f3075caaa26"
HERE = Path(__file__).resolve().parent
RESEARCH = HERE.parent / "target-source-research.md"

# route: host, logical configuration, workflow, source line ranges
ROUTES = {
    "P": ("linux-arm64", "ci", "private-names-port", "61-102"),
    "T": ("linux-arm64", "ci", "typecheck", "37-86"),
    "C": ("linux-arm64", "ci", "ci-filters", "37-79"),
    "U": ("linux-arm64", "ci", "test", "325-380"),
    "D": ("linux-x86_64", "ci", "daemon-go", "96-104,156-177,255-264"),
    "DR": ("linux-x86_64", "ci+race", "daemon-go", "283-332,424-433"),
    "DX": ("linux-x86_64", "ci+race", "daemon-go", "468-504,599-608"),
    "PP": ("linux-x86_64", "ci", "plugin-pack", "84-98,146-154"),
    "SM": ("linux-x86_64", "ci+e2e", "plugin-pack", "187-228,312-320"),
    "EGB": ("linux-x86_64", "ci", "envoy-go-build", "77-126,318-326"),
    "EGV": ("linux-x86_64", "ci+darwin-arm64-cross-vet", "envoy-go-build", "364-376"),
    "EGC": ("linux-x86_64", "ci", "envoy-go-checks", "48-83,111-140"),
    "EA": ("linux-arm64", "ci", "envoy-go", "203-252,313-322"),
    "EI": ("linux-arm64", "ci", "envoy-go", "352-385,440-478"),
    "ES": ("linux-arm64", "ci", "envoy-go", "509-551,609-618"),
    "ECM": ("linux-x86_64", "ci", "envoy-go-claim-model", "37-70,95-105"),
    "IB": ("linux-arm64", "ci+race", "envoy-infra-go", "143-166,202-216"),
    "IL": ("linux-arm64", "ci+natslive", "envoy-infra-go", "58-80,115-134"),
    "X": ("linux-arm64", "ci", "text-checks", "85-110,173-182"),
    "SS": ("linux-arm64", "ci", "envoy-session-stall", "37-86,247-254"),
    "R": ("linux-arm64", "ci", "envoy-e2e-local", "102-118,144-155"),
    "N-test": ("linux-arm64", "native-only+daily-ci", "test", "69-100,166-167,255-272,294-321"),
    "N-lint": ("linux-arm64", "native-only+daily-ci", "lint", "80-96,258-259,687-695"),
    "N-formal": ("linux-arm64", "native-only+daily-ci", "formal-models", "26-43,100-110,155-198"),
}
ROUTE_MEMBERS = {
    "P": {1}, "T": {9, 10}, "C": {8}, "U": {7},
    "D": {24, 25, 45, 46, 47, 48, 52, 53, 55, 57, 58, 59, 60, 61, 62},
    "DR": {39, 40, 41}, "DX": {44, 56}, "PP": {42}, "SM": {43},
    "EGB": {17, 18, 74, 75, 76, 77, 78, 84, 86, 87}, "EGV": {16},
    "EGC": {27}, "EA": {26, 63, 65, 66, 68}, "EI": {69, 70, 73},
    "ES": {11, 12, 13, 14, 15, 64}, "ECM": {71},
    "IB": {19, 20, 79, 80, 81, 82}, "IL": {80, 81},
    "X": {49, 50, 51, 54, 67, 72, 83, 85, 88, 89, 90, 91, 92, 93, 94},
    "SS": set(range(29, 37)), "R": {23},
    "N-test": {2, 3, 4, 5, 6, 28}, "N-lint": {38}, "N-formal": {21},
}

# Direct source citations from the verified audit. Unqualified paths are in the
# target's package; // marks a repository-root path, not a Bazel label here.
DIRECT = {
    1: "check-private-names-port.test.sh#engine;check-private-names.sh;test-lib.sh",
    2: "check-biome-tree.test.sh:95-219;check-biome-tree.sh",
    3: "testcontainers_links.test.sh:67-214;testcontainers_links.py;go_build_tags.py",
    4: "check-go-work-sum.sh",
    5: "check-legion-release-paths.test.sh;check-legion-release-paths.sh",
    6: "release-build-legion.test.sh:73-167;release-build-legion.sh;release-push.sh",
    7: "release-push.sh#fold_check;//.github/changelog-packages",
    8: "testcontainers_links.py;go_build_tags.py",
    9: "BUILD.bazel:99-119",
    10: "//bazel/go/defs.bzl#go_vet_darwin;//.github/scripts/go_build_tags.py",
    11: "BUILD.bazel:980-998", 12: "BUILD.bazel:1001-1019",
    13: "BUILD.bazel:1025-1048", 14: "BUILD.bazel:1050-1073", 15: "BUILD.bazel:1075-1098",
    16: "//bazel/go/defs.bzl#go_vet_darwin;//.github/scripts/go_build_tags.py",
    17: "BUILD.bazel:1105-1126",
    18: "BUILD.bazel:1128-1168;//scripts/go-third-party-notices.sh;//.github/go-release-targets.json",
    19: "BUILD.bazel:91-112",
    20: "//bazel/go/defs.bzl#go_vet_darwin;//.github/scripts/go_build_tags.py",
    21: "lean/lean-toolchain;lean/Axioms.lean",
    23: "e2e-refill.sh;//scripts/lib/nats-host.sh#claim_nats_host",
    24: "forced-order.sh;//packages/envoy/internal/testnats/testdata/hooked",
    25: "forced-order.sh;//packages/envoy/internal/testnats/testdata/hooked",
    26: "sample_test.go:480",
    27: "cluster/cluster.test.sh;cluster/cluster.sh;cluster/render-nats.sh",
    28: "red-at-base.test.sh:870-1345;red-at-base.sh",
    29: "tests/envoy-channel-stall.test.ts;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    30: "src/__tests__/nats-stall.test.ts:77-97;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    31: "test/session-stall.ts#liveRig;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    32: "src/__tests__/nats-credential.test.ts#startCalloutHub",
    33: "src/__tests__/newer-subject-delivery.test.ts;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    34: "extensions/envoy.test.ts:2646;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    35: "extensions/role-topics.test.ts:408,475,508,566,611;//packages/envoy-client/test/envoy-stack.ts#startEnvoyStack",
    36: "scripts/smoke-role-takeover.sh#begin_row",
    38: "worker-tar.test.ts:50-327;script-functions.ts;//packages/test-fixtures/src/host-tools.ts#hostGate",
    39: "decision_senders_test.go#compiledImports;approved_version_news_live_test.go;test_groups.bzl",
    40: "decision_senders_test.go#compiledImports;test_groups.bzl#GROUPS[0]",
    41: "decision_senders_test.go#compiledImports;test_groups.bzl#GROUPS[1]",
    42: "test_groups.bzl:2020-2025;agentmodels_omp_test.go;plugin_test.go",
    43: "test_groups.bzl:2028-2033;step_models_live_test.go",
    44: "childstarts_test.go;claude_test.go",
    45: "childstarts_test.go",
    46: "order_test.go;planted_test.go;statements_test.go#typeCheck",
    47: "left_test.go#startLeftServers;leftsettings_test.go",
    48: "table_test.go;main_test.go",
    49: "table_test.go;BUILD.bazel:1-12",
    50: "BUILD.bazel:3-8",
    51: "claims_statements_test.go;claims_matcher_test.go;claimwalk/driver.go#Walk",
    52: "cli_test.go#buildLegion;release_list_test.go;claims_test.go",
    53: "held_reasons_test.go#heldReasonsIn;helpers_test.go",
    54: "plan_route_codes_test.go#loadCodeCensus",
    55: "clockwaits_test.go#wallClockWaits;bridge_test.go#TestMain",
    56: "commit_outcome_test.go",
    57: "fake_test.go#storageModuleDir;fake_test.go#readVectors;fake_test.go#readDummyAccount",
    58: "boundary_test.go#buildLegion;issue_suspend_test.go",
    59: "tmux_real_test.go",
    60: "shim_test.go",
    61: "BUILD.bazel#stream_test;//packages/envoy/testcheckout/testcheckout.go",
    62: "ssa_types_doc_test.go",
    63: "exec_wait_test.go#buildRecordingBackoff;brokercall_linux_test.go",
    64: "secret_test.go#startSecretBrokerWith;chain_test.go#chainRing",
    65: "BUILD.bazel:7-15;//packages/envoy/internal/cmdtest/cmdtest.go#Build",
    66: "storm_test.go:122-130;storm_process_test.go:82-93;decide_test.go#newSession",
    67: "comment_names_test.go#declaredGateNames;projection_writers_test.go#readProjectionWriters;server_test.go#TestMain",
    68: "BUILD.bazel:2010-2028;server_test.go#TestMain",
    69: "BUILD.bazel:2030-2046;server_test.go#TestMain",
    70: "spec_form_terms_counted_test.go#countedWalkBuild;server_test.go#TestMain",
    71: "BUILD.bazel:2073-2092;server_test.go#TestMain",
    72: "copy_lock_order_test.go;server_test.go#TestMain",
    73: "block_path_visits_test.go;room_heap_test.go:46;BUILD.bazel:464-474,598-621",
    74: "web_fixtures_test.go:29-47", 75: "BUILD.bazel:306-317",
    76: "main_test.go#testdataDir",
    77: "main_test.go;helpers_test.go#repository",
    78: "main_test.go#cmdtest.Build",
    79: "main_test.go#buildCLI",
    80: "dispatch_permissions_live_test.go#buildEnvoyCommand;//packages/envoy/internal/testnats/nats.go;//packages/envoy/internal/testpg/testpg.go",
    81: "clusteredhub_live_test.go#installTool;dispatch_frontdoor_test.go",
    82: "main_test.go#buildListener",
    83: "core_imports_test.go;gcp_imports_test.go#moduleDeps;test_executables_test.go",
    84: "members_test.go#TestEachHistoryOfThePackageIsAnInputType;imports_test.go",
    85: "test_support_test.go;agent_secrets_env_reads_test.go",
    86: "wirecheck_test.go#fixtureModule;wirecheck.go#Check",
    87: "clients_test.go#TestListenerClientsUseListenerwire",
    88: "main_test.go;jj_immutable_test.go;specifiers_test.go",
    89: "goextract_test.go",
    90: "check_test.go#TestMoveRegenerates;head_test.go",
    91: "goextract_test.go;typescript_test.go",
    92: "replacement_test.go:239",
    93: "tsbridge.go#Acquire;tsbridge.go#install;tsbridge.go#installed",
    94: "registry_test.go#TestRegistryMoves;//tools/moves/internal/check/head.go#Head;//tools/moves/internal/check/head.go#MergedRange;//tools/moves/internal/check/check.go#CheckRegenerates",
}
GO = ({1, 3, 4, 5, 6, 8, 9, 10, 11, 12, 13, 14, 15, 16, 18, 19, 20,
       23, 24, 25, 28, 32, 36, 39, 40, 41, 43, 44, 45, 46, 48, 49, 50,
       51, 52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 62, 63, 64, 65, 70,
       72, 76, 77, 78, 79, 80, 81, 82, 83, 84, 85, 86, 87, 88, 89, 90, 91, 92, 94})
STDLIB_FIXTURE_GO = {3, 5, 6, 28, 86}
BUN_RULE = {29, 30, 31, 32, 33, 34, 35, 38}
HOST_BUN = {2, 28, 36, 42, 43, 60, 88, 89, 90, 91, 93, 94}
GIT = {1, 2, 5, 7, 28, 52, 60, 67, 77, 78, 88, 89, 90, 91, 94}
JJ = {52, 60, 88, 89, 90, 91, 94}
SHELL = set(range(1, 22)) | {23, 24, 25, 27, 28, 36, 38, 78}
STACK_DIRECTORY = {29, 30, 31, 33, 34, 35}
JOB_SERVICES = {
    "daemon-postgres": {39, 40, 41, 43, 44, 46, 48, 52, 53, 56, 58},
    "broker-postgres": {39, 40, 41, 63},
    "dispatch-postgres": {65, 68, 70, 71, 73},
    "dispatch-pg-stat": {69},
}
SERVICE_DETAILS = {
    "daemon-postgres": "LEGION_TEST_PG_DSN; localhost:5432; external job endpoint, not a target-owned NATS fixture",
    "broker-postgres": "BROKER_TEST_DATABASE_URL; localhost:5432; selected broker-store readers",
    "dispatch-postgres": "DISPATCH_TEST_DATABASE_URL; localhost:5432; storetest eager startup when configured and selected database readers",
    "dispatch-pg-stat": "DISPATCH_TEST_DATABASE_URL_FROM=DISPATCH_PG_STAT_DATABASE_URL; localhost:5433; pg_stat_statements and pg_textsearch",
}


def unique(values):
    return list(dict.fromkeys(values))


def research_rows():
    rows = {}
    for line_number, line in enumerate(RESEARCH.read_text(encoding="utf-8").splitlines(), 1):
        match = re.match(r"\| (\d+) `(//[^`]+)` \|", line)
        if match:
            columns = line.split(" | ")
            number = int(match[1])
            rows[match[2]] = (number, line_number, columns[2:])
    return rows


def source_path(package, citation):
    return citation[2:] if citation.startswith("//") else package + "/" + citation


def target_inventory(list_row, research):
    label = list_row["label"]
    number, line_number, notes = research[label]
    package, target_name = label[2:].split(":")
    build = package + "/BUILD.bazel#" + target_name
    # A named rule is an exact source anchor even where the audit gives no line range.
    build_match = re.search(r"`BUILD\.bazel:([0-9]+(?:-[0-9]+)?(?:,[0-9]+(?:-[0-9]+)?)*)[;`#]", notes[0])
    if build_match:
        build = package + "/BUILD.bazel:" + build_match[1]
    direct = [source_path(package, part) for part in DIRECT[number].split(";")]
    source_refs = unique([build, *direct])
    route_keys = [key for key, members in ROUTE_MEMBERS.items() if number in members]
    inputs = []

    def add(input_id, kind, description, sources=None, declaration=None, routes=None):
        entry = {
            "id": input_id, "kind": kind, "audit_status": "audited",
            "description": description, "sources": unique(sources or source_refs),
            "declared": declaration is not None, "declaration": declaration or [],
        }
        if routes is not None:
            entry["applies_to_routes"] = routes
        inputs.append(entry)

    declaration = [build]
    if list_row["macro"] in {"go_test", "go_test_part"}:
        declaration += ["bazel/go/defs.bzl:76-86"]
        if list_row["macro"] == "go_test_part":
            declaration += ["bazel/go/defs.bzl:99-128"]
    elif list_row["macro"] == "bun_test":
        declaration += ["bazel/bun/defs.bzl#bun_test", "bazel/bun/defs.bzl#_runner_test"]
    else:
        declaration += ["bazel/sh/defs.bzl#" + list_row["macro"]] if list_row["macro"] in {"harness_test", "step_test"} else ["bazel/go/defs.bzl#go_vet_darwin"]
    add("declared-test-files", "checkout",
        "The selected test's compiled sources, package-local fixture files and explicitly named data; this does not declare ambient tool caches, node_modules, checkout membership or history.",
        declaration=declaration)

    # Configuration arguments/env are action inputs, not declarations of the bytes
    # reached through a cache path, HOME, an executable directory or a service URL.
    for key in route_keys:
        _, _, workflow, lines = ROUTES[key]
        workflow_ref = f".github/workflows/ci-job-{workflow}.yaml:{lines}"
        add("configuration-" + key, "configuration",
            "Existing target selection, arguments, build tags, environment and route flags; retain the full population described in population_notes.",
            [build, workflow_ref], [build, workflow_ref, ".github/actions/bazel-test/action.yml"], [key])

    live_routes = ["IL"] if number in {80, 81} else None
    if number in GO:
        add("host-go-sdk", "tool", "Runtime go compiler/list/vet/build/install and SDK/export-data tools; the registered compile-time rules_go SDK does not declare this host command.", routes=live_routes)
        if number not in STDLIB_FIXTURE_GO:
            add("go-module-bytes", "download", "External module source, go.mod, sums and export/build inputs read through the job's module cache or fetched on a miss; go_srcs supplies workspace files, not external repository bytes.",
                [*source_refs, "bazel/go/srcs.bzl#_go_srcs_impl"], routes=live_routes)
    if number in SHELL:
        add("host-shell-utilities", "tool", "Bash/sh and the real shell/checker utilities used by the audited command; injected test stand-ins are not additional live tools.")
    if number in GIT:
        add("host-git", "tool", "Real git executable; generated fixture histories do not imply a real-checkout history requirement.")
    if number in JJ:
        add("host-jj", "tool", "Real jj executable for selected workspace, immutable, carry or move-verifier cases.")
    if number in BUN_RULE:
        add("pinned-bun", "tool", "The existing architecture-specific pinned Bun executable.",
            [*source_refs, "bazel/bun/defs.bzl#_PINS", "bazel/bun/repositories.bzl#_bun_toolchain_impl"],
            [build, "bazel/bun/defs.bzl#_PINS", "bazel/bun/defs.bzl#_runner_test"])
        add("bun-install-manifests", "checkout", "The existing lockfile, workspace manifests, patches and local install inputs, not the installed dependency bytes.",
            [*source_refs, "bazel/bun/defs.bzl#_INSTALL"],
            [build, "bazel/bun/defs.bzl#_INSTALL", "bazel/bun/defs.bzl#_runner_test"])
        add("installed-bun-dependency-bytes", "download", "The installed dependency store and workspace node_modules reached beside @bun_deps package.json are not exported as action data; a declared package.json/lockfile is not the installed byte closure.",
            [*source_refs, "bazel/bun/repositories.bzl#_bun_install_impl", "bazel/bun/defs.bzl#_INSTALL", "bazel/bun/runner.sh"])
    if number in HOST_BUN:
        add("host-bun", "tool", "Bun invoked by the shell, Go helper, real agent/plugin runtime or TypeScript bridge, not through this target's Bun rule tool input.")
        if number != 28:
            add("host-bun-dependencies", "download", "Installed job/plugin dependency bytes, or the tsbridge embedded-lock TypeScript 5.9.3 installation; root manifests alone do not declare these bytes.")
    if number in STACK_DIRECTORY:
        add("envoy-stack-binaries", "tool", "The job-provided LEGION_ENVOY_STACK_BIN regular-file natsd/listener directory; passing its path and declaring Go sources does not declare its executable bytes.",
            [*source_refs, ".github/workflows/ci-job-envoy-session-stall.yaml:63-86"])
    if number in {31, 35, 36, 42, 43}:
        add("real-agent-runtime-and-plugin-products", "tool", "Real installed OMP and the selected plugin products/child entrypoints; Claude/channel runtime where the selected source requires it. These are not the tests' fake agents.")
    if number in {42, 43}:
        add("agent-home-settings", "configuration", "The real runtime's HOME contents/configuration; passing --test_env=HOME declares the path value, not files read beneath it.")
    if number == 2:
        add("host-biome", "tool", "The platform Biome executable and installed dependencies linked from the real checkout node_modules.")
        add("checkout-node-modules", "checkout", "The job's installed checkout node_modules symlinked into generated repositories.")
    if number == 4:
        add("workspace-sync-download-graph", "download", "All four workspace module manifests/sums and every downloaded go.mod/version required by go work sync, including noncompiled graph versions.")
    if number == 7:
        add("host-changie", "tool", "The changie executable installed by the job.")
        add("head-changelog-facts", "history", "Exact HEAD fragment membership/content, package list and changie render/config facts; a working-tree glob is not HEAD.")
    if number == 17:
        add("host-gofmt", "tool", "The setup-go SDK's gofmt executable; formatting does not need a module-proxy service.")
    if number == 18:
        add("notices-go-licenses", "download", "The pinned go-licenses installed by scripts/go-third-party-notices.sh --install, plus that tool's module graph.")
        add("jq-and-archive-tools", "tool", "Real jq and tar for both Linux architecture archives and notice generation/listing.")
    if number == 21:
        add("lean-lake-toolchain", "tool", "Elan/lake and Lean leanprover/lean4:v4.35.0 for the ARM64 native/daily route.")
        add("lean-toolchain-download", "download", "The Lean toolchain fetched by Elan/lake on a miss; lean-toolchain text does not declare archive/runtime bytes.")
    if number == 23:
        add("refill-process-tools", "tool", "Real curl, flock, jq and setsid; nested listener/natsd/refillrig/loopbackhost builds are covered by the runtime Go inputs.")
    if number in {24, 25}:
        add("race-c-toolchain", "tool", "CGO C compiler/linker bytes used by the forced-order -race build, plus patch/jq utilities.")
        add("hooked-nats-replacement-source", "download", "Copied nats-server module/dependencies and hook patch/measure inputs; server 2.15.3 and its bumps for the second label, workspace-linked version for the first.")
    if number == 27:
        add("pinned-helm", "tool", "Real Helm 3.20.2 and sha256sum for fresh chart rendering; kubectl/gh/curl/go/git/uv/dispatch are test stand-ins.")
        add("helm-fallback-module", "download", "The go run helm.sh/helm/v3/cmd/helm@v3.20.2 fallback's tool/module bytes if the pinned host Helm is absent; this is a source-audited conditional read, not a claim it ran in CI.")
    if number == 32:
        add("credential-callout-build-inputs", "checkout", "startCalloutHub's separate natsd/calloutd build source closure is declared through nats_credential_go_srcs; the host SDK and module bytes remain separate undeclared inputs.",
            declaration=[build, "packages/envoy/BUILD.bazel#nats_credential_go_srcs"])
    if number == 36:
        add("takeover-process-tools", "tool", "Real OMP/Claude channel process tools, curl/jq and go-built natsd/listener used by the shell smoke.")
    if number == 38:
        add("worker-tar-host-elf-tools", "tool", "Real readelf, tar and dynamic-ELF /bin/sh bytes; nm and patch failure/application stand-ins are not live tool requirements.")
    if number == 47:
        add("docker-engine-and-cli", "tool", "The real Docker CLI/engine used by startLeftServers, with its UID, socket and container settings.")
        add("left-settings-images", "image", "Exact Postgres16Image and PoolImage (PgBouncer 1.25.2) bytes; these are target-owned containers, not the daemon job database.")
    if number == 57:
        add("cloud-storage-module-fixtures", "download", "cloud-storage module internal/test/conformance/v4_signatures.json and service-account fixture, not merely the compiled Go library archive.")
    if number == 59:
        add("real-tmux", "tool", "The real tmux executable/server; stand-in Go programs alone cannot satisfy the real-tmux gates.")
    if number == 67:
        add("tracked-source-membership", "checkout", "Real checkout discovery and git ls-files membership for *.go/*.ts/*.tsx used by declaredGateNames; generated/untracked source is not an equivalent census.")
    if number == 68:
        add("xid-host-kernel-facilities", "configuration",
            "TestXidWindow.* with DISPATCH_XID_REQUIRE_GAP_JUDGMENT=1 reads the scheduler/procfs thread clocks, /proc/sys/kernel/numa_balancing and /sys/devices/system/node/online. With balancing on a multi-node host it requires get_mempolicy, set_mempolicy and mbind and reads /proc/self/maps; Measure fails when required gap judgment is unavailable. These are non-service host inputs; this records no claim about the CI host's facilities.",
            [*source_refs,
             "packages/envoy/internal/dispatch/api/BUILD.bazel:2010-2023",
             "packages/envoy/internal/dispatch/api/xid_window_test.go:104-115",
             "packages/envoy/internal/dispatch/store/storetest/xidwindow_measure.go:37-48",
             "packages/envoy/internal/dispatch/store/storetest/xidwindow_threadclock_linux.go:276-320,368-402"])
    if number in {39, 40, 41, 43, 56, 65, 80, 81, 82}:
        image_routes = ["IL"] if number in {80, 81} else None
        add("testnats-container-runtime", "tool", "Docker/testcontainers engine/config used for target-owned NATS fixtures, not an external broker endpoint.", routes=image_routes)
        add("testnats-images", "image", "Selected digest-pinned testnats NATS image/server variants; preserve the source-selected Image/HubImage/LegacyImage population.",
            [*source_refs, "packages/envoy/internal/testnats/nats.go#Image", "packages/envoy/internal/testnats/nats.go#HubImage", "packages/envoy/internal/testnats/nats.go#LegacyImage"], routes=image_routes)
    if number == 80:
        add("core-postgres-fallback-image", "image", "testpg.Image for core's target-owned natslive Postgres fallback when LEGION_TEST_DATABASE_URL is not supplied, not a published-image or registry-copy test.",
            [*source_refs, "packages/envoy/internal/testpg/testpg.go#Image"], routes=["IL"])
    if number == 81:
        add("live-installed-go-tools", "download", "installTool's go install into temporary GOBIN with GOWORK=off for exporter/reloader and their module bytes.", routes=["IL"])
        add("live-frontdoor-shell-tools", "tool", "Real shell/curl/openssl/base64/date/sed/tr/grep paths reached by the live frontdoor/configuration tests.", routes=["IL"])
    if number == 94:
        add("registry-maps-and-tree-blobs", "checkout", "Every map and source/destination/tree blob inspected by regenerate/untouched verification; BUILD does not explicitly declare the maps/history edge.")
        add("registry-revision-history", "history", "Real HEAD, event/ref mode, origin/main, merge base, relevant first-parent commits/parents and their examined blobs; missing-history refusals must remain.")
    for service, members in JOB_SERVICES.items():
        if number in members:
            refs = list(source_refs)
            if service.startswith("dispatch-"):
                refs.append("packages/envoy/internal/dispatch/store/storetest/storetest.go#Main")
            add(service, "service", SERVICE_DETAILS[service], refs)

    configurations = []
    for key in route_keys:
        platform, configuration, workflow, lines = ROUTES[key]
        if number == 9:
            configuration = "ci+e2e"
        if number == 10:
            configuration = "ci+darwin-arm64-cross-vet"
        if number == 20:
            configuration = "ci+race+darwin-arm64-cross-vet"
        entry = {
            "platform": platform, "configuration": configuration,
            "audit_status": "audited", "sources": [build, f".github/workflows/ci-job-{workflow}.yaml:{lines}"],
            "route": key,
            "input_ids": [item["id"] for item in inputs if key in item.get("applies_to_routes", route_keys)],
            "executions": [{"run": 1, "shard": shard, "attempt": 1} for shard in range(1, 5 if number == 27 else 2)],
        }
        if key.startswith("N-"):
            entry["route_status"] = "native-only at the base; shared daily Bazel proof is required but no daily comparison route exists at this commit"
        if key in {"D", "DR"}:
            entry["share_semantics"] = "All three CI shares partition reached labels; this target executes in one share, not three test shards."
        configurations.append(entry)

    absence = {
        "tool": "No additional host executable is read by this selected compiled-test population; self-reexecution uses the already declared test binary.",
        "download": "No additional downloaded/module/install bytes are read by the selected body; generated stdlib-only fixture modules and local stand-ins are not downloads.",
        "checkout": "No ambient checkout read beyond the explicitly declared selected sources/fixtures.",
        "history": "No real repository revision-history read; any git histories/worktrees are generated by the tests.",
        "configuration": "No extra ambient configuration beyond the recorded target arguments/environment and route.",
        "image": "No container-image bytes are read by this selected population; local HTTP/NATS/self-reexec processes and fake cluster tools are not image readers.",
        "service": "No external job-service endpoint is reached by the selected population; target-owned loopback/process/container fixtures are not job services. API source parts run on X with database environment absent.",
    }
    audits = {}
    for kind in KINDS:
        entries = [item for item in inputs if item["kind"] == kind]
        audits[kind] = {"complete": True,
                        "sources": unique([source for item in entries for source in item["sources"]] or source_refs),
                        "none_reason": None if entries else absence[kind]}
    return {
        "label": label, "audit_status": "audited", "sources": unique([*source_refs, *[source for config in configurations for source in config["sources"]]]),
        "research_source": f"target-source-research.md:{line_number}",
        "historical_row": number,
        "population_notes": notes[-1].removesuffix(" |"),
        "read_exec_notes": notes[0], "service_notes": notes[1],
        "inputs": inputs, "input_audits": audits, "configurations": configurations,
    }


def main():
    listing, labels = read_list(HERE.parent / "list-v4.raw")
    baseline = load(HERE / "baseline-dispositions.v1.json")
    research = research_rows()
    inventory = {
        "schema": 1, "commit": BASE, "matched_base": BASE,
        "evidence_kind": "source-audit-not-runtime-results",
        "list_content_sha256": listing["content_sha256"],
        "source_audit_document": "target-source-research.md",
        "configuration_audit_document": "ci-surface-research.md:65-103",
        "targets": [target_inventory(row, research) for row in listing["rows"]],
    }
    retirements = {"schema": 1, "matched_base": BASE, "rows": [
        {"label": label, "disposition": "retained"} for label in labels
    ] + [
        {"label": row["label"], "disposition": "retired", "commit": baseline["retirement_commit"],
         "case_inventory": row["case_inventory"], "execution_evidence": [], "replacement": None}
        for row in baseline["retirements"]
    ]}
    for filename, document in (("base-inventory.v1.json", inventory), ("base-retirements.v1.json", retirements)):
        (HERE / filename).write_text(json.dumps(document, indent=2, ensure_ascii=False, allow_nan=False) + "\n", encoding="utf-8")
    counts = Counter("declared" if item["declared"] else "undeclared" for target in inventory["targets"] for item in target["inputs"])
    only_services = [target["label"] for target in inventory["targets"]
                     if (unmet := [item for item in target["inputs"] if not item["declared"]])
                     and all(item["kind"] == "service" for item in unmet)]
    print(json.dumps({"audited_targets": len(inventory["targets"]),
                      "configurations": sum(len(target["configurations"]) for target in inventory["targets"]),
                      "expected_executions": sum(len(config["executions"]) for target in inventory["targets"] for config in target["configurations"]),
                      "inputs": dict(counts), "retirement_rows": len(retirements["rows"]),
                      "only_unmet_need_is_job_service": only_services}, indent=2))


if __name__ == "__main__":
    main()
