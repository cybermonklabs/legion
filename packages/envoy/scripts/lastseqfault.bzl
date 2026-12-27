"""lastseqfault_tests: the targets that run one package's LoadLastSeq fault trials
(internal/lastseqfault's Run) through forced-order.sh -binaries, each target one trial on build
(1) and on build (2), the hooked build without the fix, and on each build the census target that
checks the targets hold each trial of each case once."""

load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/tools:defs.bzl", "with_tools_test")

_SERVER_SRCS_ENV = "LASTSEQFAULT_NATS_SERVER_SRCS"

def _words(text):
    out = ""
    for i in range(len(text)):
        letter = text[i]
        if letter.isupper() and i > 0:
            out += "_"
        out += letter.lower()
    return out

def _fault_test(name, binaries, package, data, tests, env):
    with_tools_test(
        name = name,
        size = "small",
        args = [
            "-binaries",
            "$(rootpath %s)" % binaries,
            "-tests",
            tests,
            package,
        ],
        data = [binaries] + data,
        env = env,
        tags = ["block-network"],
        test = ":forced-order.sh",
        tools = ["jq"],
    )

def _without_fix_test(name, binaries, listing, package, data, tests, env):
    with_tools_test(
        name = name,
        size = "small",
        args = [
            "$(rootpath //packages/envoy/internal/lastseqfault/window/cmd/secondbuild)",
            "$(rootpath %s)" % listing,
            "$(rootpath %s)" % binaries,
            tests,
            package,
        ],
        data = [
            binaries,
            listing,
            "//packages/envoy/internal/lastseqfault/window/cmd/secondbuild",
        ] + data,
        env = env,
        tags = ["block-network"],
        test = ":lastseqfault-without-fix.sh",
        tools = ["jq"],
    )

def lastseqfault_tests(name, binaries, without_fix_binaries, package, srcs, data, cases):
    """One target per trial on each build, and each build's census target.

    A trial target runs `forced-order.sh -tests <case>/<trial>`; it is named for the case, without
    its TestLastSeqFaultThe prefix, and the trial: `<name>_role_claim_leader_copy_after_reads_envoy_test`
    on build (1), `<name>_without_fix_role_claim_leader_copy_after_reads_envoy_test` on build (2).
    The census targets, `<name>_census_test` and `<name>_without_fix_census_test`, run every case
    with LASTSEQFAULT_SLICES naming every trial of their build. A trial that none of them holds,
    or two hold, fails it, and so does a case whose planted controls do not state together the
    harm it names for them.

    A target of build (2) runs lastseqfault-without-fix.sh: outside the two-build window by the
    head's files it asks no trial and passes; inside it, it fails where its runfiles lack an input
    of build (2), where without_fix_binaries is not the build without the fix the head's files
    decide, and where its report shows a trial on another build or source tree, or a planted
    control without the harm it states.

    Every target reads the head's files from declared runfiles, a census through the head judge's
    test among the package's TestLastSeqFault tests, and the linked nats-server's server/const.go
    from the runfiles LASTSEQFAULT_NATS_SERVER_SRCS names.

    Args:
      name: the prefix of the targets' names.
      binaries: the package's hooked_test_binaries target of build (1).
      without_fix_binaries: the package's hooked_test_binaries target of build (2), build =
        "without-fix".
      package: the package, as forced-order.sh takes it (./cmd/listener/).
      srcs: the srcs both binaries targets are built from, which each target holds.
      data: the files the trials read beside the binaries and this package's files.
      cases: each TestLastSeqFault test of the package mapped to its trials, each the path of a
        fault, placement where it has one, and variant (leader-copy/before-reads/envoy).
    """
    server_srcs = name + "_nats_server_srcs"
    go_srcs(
        name = server_srcs,
        testonly = True,
        external_importpaths = ["github.com/nats-io/nats-server/v2/server"],
        deps = ["//packages/envoy/internal/lastseqfault"],
    )
    planner_srcs = name + "_planner_srcs"
    go_srcs(
        name = planner_srcs,
        testonly = True,
        deps = ["//packages/envoy/internal/lastseqfault/window/cmd/plan"],
    )
    listing = name + "_without_fix_listing"
    native.filegroup(
        name = listing,
        testonly = True,
        srcs = [without_fix_binaries],
        output_group = "listing",
    )
    server_env = {_SERVER_SRCS_ENV: "$(rlocationpaths :%s)" % server_srcs}
    trial_data = data + srcs + [":lastseqfault.bzl", ":" + server_srcs]

    slices = []
    for case, paths in cases.items():
        for path in paths:
            slice = "%s_%s" % (
                _words(case.removeprefix("TestLastSeqFault").removeprefix("The")),
                path.replace("-", "_").replace("/", "_"),
            )
            slices.append((slice, case + "/" + path))
    census_env = {"LASTSEQFAULT_SLICES": " ".join([tests for _, tests in slices])}
    _fault_test(
        name + "_census_test",
        binaries,
        package,
        trial_data,
        "TestLastSeqFault",
        census_env | server_env,
    )
    for slice, tests in slices:
        _fault_test(
            "%s_%s_test" % (name, slice),
            binaries,
            package,
            trial_data,
            tests,
            server_env | {"LASTSEQFAULT_REQUIRE": "1"},
        )

    without_fix_data = trial_data + [
        ":" + planner_srcs,
        "hooked_binaries.bzl",
        "hooked-binaries.sh",
        "lastseqfault-without-fix.sh",
    ]
    _without_fix_test(
        name + "_without_fix_census_test",
        without_fix_binaries,
        ":" + listing,
        package,
        without_fix_data,
        "TestLastSeqFault",
        census_env | server_env,
    )
    for slice, tests in slices:
        _without_fix_test(
            "%s_without_fix_%s_test" % (name, slice),
            without_fix_binaries,
            ":" + listing,
            package,
            without_fix_data,
            tests,
            server_env | {"LASTSEQFAULT_REQUIRE": "1"},
        )

# FAULT_CASE_PACKAGES are the packages whose Go files declare a lastseqfault.Case, each run on the
# hooked build of the release go.mod links (build (1)); a test of internal/lastseqfault/window holds
# the list to the packages that declare one. SECOND_BUILD_PACKAGES are the packages whose cases
# ci also runs on build (2), the hooked build without the fix, inside the two-build window:
# the head judge fails a head inside the window where this list is missing, empty or leaves out a
# package of FAULT_CASE_PACKAGES. The judge reads both lists as text, so each stays an assignment at
# a line's start whose value is a list of strings alone.
FAULT_CASE_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]

SECOND_BUILD_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]
