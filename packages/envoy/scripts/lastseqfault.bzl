"""lastseqfault_tests: the targets that run the LoadLastSeq fault trials (internal/lastseqfault's
Run) of the packages FAULT_CASE_PACKAGES names on build (1), the hooked build of the module version
Envoy links, and of those SECOND_BUILD_PACKAGES names on build (2), the hooked build without the
fix: each target one trial, and for each build the census target that checks the targets hold each
trial of each case once.

The two lists are the one declaration of what CI runs. lastseqfault_tests makes the targets from
them, and the head judge fails a head inside the two-build window whose SECOND_BUILD_PACKAGES leaves
out a package of FAULT_CASE_PACKAGES. The judge builds nothing, so it reads them as text
(window.ReadPlacement): each stays an assignment at a line's start whose value is a list of strings
alone. A test of internal/lastseqfault/window/faultcases holds FAULT_CASE_PACKAGES to the packages
whose Go files declare a lastseqfault.Case.
"""

load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/tools:defs.bzl", "with_tools_test")
load(":hooked_binaries.bzl", "hooked_test_binaries")

FAULT_CASE_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]

SECOND_BUILD_PACKAGES = [
    "./cmd/listener/",
    "./internal/lastseqfault/",
]

_SERVER_SRCS_ENV = "LASTSEQFAULT_NATS_SERVER_SRCS"
_SECOND_BUILD = "//packages/envoy/internal/lastseqfault/window/cmd/secondbuild"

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
        data = [
            ":go-test-report.sh",
            binaries,
        ] + data,
        env = env,
        tags = ["block-network"],
        test = ":forced-order.sh",
        tools = ["jq"],
    )

def _without_fix_test(name, binaries, listing, package, data, tests, trials, env):
    with_tools_test(
        name = name,
        size = "small",
        args = [
            "-build",
            "$(rootpath %s)" % binaries,
            "-listing",
            "$(rootpath %s)" % listing,
            "-wrapper",
            "$(rootpath :lastseqfault-without-fix.sh)",
            "-package",
            package,
            "-tests",
            tests,
        ] + trials,
        # Outside the two-build window, or for the census, the wrapper runs no trial and writes no
        # report: the whole command is then the case. A trial's own Go report stays where written.
        command_case = True,
        data = [
            ":go-test-report.sh",
            binaries,
            listing,
        ] + data,
        env = env,
        tags = ["block-network"],
        test = _SECOND_BUILD,
        tools = ["jq"],
    )

def _package_tests(name, package, srcs, data, cases, second_build, seed):
    binaries = ":" + name + "_binaries"
    hooked_test_binaries(
        name = name + "_binaries",
        testonly = True,
        srcs = srcs,
        module = "packages/envoy",
        packages = [package],
        seed = seed,
    )
    server_srcs = name + "_nats_server_srcs"
    go_srcs(
        name = server_srcs,
        testonly = True,
        external_importpaths = ["github.com/nats-io/nats-server/v2/server"],
        deps = ["//packages/envoy/internal/lastseqfault"],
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
    if not second_build:
        return

    without_fix_binaries = ":" + name + "_without_fix_binaries"
    hooked_test_binaries(
        name = name + "_without_fix_binaries",
        testonly = True,
        srcs = srcs,
        build = "without-fix",
        module = "packages/envoy",
        packages = [package],
        seed = seed,
    )
    listing = name + "_without_fix_listing"
    native.filegroup(
        name = listing,
        testonly = True,
        srcs = [without_fix_binaries],
        output_group = "listing",
    )
    planner_srcs = name + "_planner_srcs"
    go_srcs(
        name = planner_srcs,
        testonly = True,
        deps = ["//packages/envoy/internal/lastseqfault/window/cmd/plan"],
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
        [],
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
            [tests],
            server_env | {"LASTSEQFAULT_REQUIRE": "1"},
        )

def lastseqfault_tests(name, packages, seed):
    """One target per trial of each listed package on each of its builds, and each build's census.

    A trial target of build (1) runs `forced-order.sh -tests <case>/<trial>`. It is named for the
    package's prefix, the case, without its TestLastSeqFaultThe, and the trial:
    `lastseqfault_role_claim_leader_copy_after_reads_envoy_test`, and
    `lastseqfault_without_fix_role_claim_leader_copy_after_reads_envoy_test` on build (2). The census
    targets, `<prefix>_census_test` and `<prefix>_without_fix_census_test`, run every case with
    LASTSEQFAULT_SLICES naming every trial of their build. A trial that none of them holds, or two
    hold, fails it, and so does a case whose planted controls do not state together the harm it
    names for them.

    A target of build (2) is internal/lastseqfault/window/cmd/secondbuild. It refuses root, and
    checks its inputs and its build directory against the head's files, inside the two-build window
    and outside it. Outside the window it then asks no trial and passes. Inside it, it runs
    lastseqfault-without-fix.sh as its child and judges what that run left, so a wrapper that
    returns before its trial or its census, or hides a failed one, fails.

    Every target reads the head's files from declared runfiles, a census through the head judge's
    test among the package's TestLastSeqFault tests, and the linked nats-server's server/const.go
    from the runfiles LASTSEQFAULT_NATS_SERVER_SRCS names.

    The load fails where a list names a package that packages gives no cases for, and where packages
    gives cases for a package FAULT_CASE_PACKAGES does not name. This macro alone exports this file
    to the tests that read the lists, so a build file that no longer calls it leaves those tests no
    declaration to read, and they fail to build.

    Args:
      name: the start of every target's name.
      packages: each package, as forced-order.sh takes it (./cmd/listener/), mapped to a dict:
        suffix, which follows name in the names of the package's targets; srcs, what both of its
        hooked_test_binaries are built from, which each target holds; data, the files the trials
        read beside the binaries and this package's files; and cases, each TestLastSeqFault test of
        the package mapped to its trials, each the path of a fault, placement where it has one, and
        variant (leader-copy/before-reads/envoy).
      seed: the go_module_seed of the hooked_test_binaries of every package, on both builds.
    """
    for package in FAULT_CASE_PACKAGES:
        if package not in packages or not packages[package]["cases"]:
            fail("lastseqfault_tests: FAULT_CASE_PACKAGES names %s, and packages gives no cases for it" % package)
    for package in packages:
        if package not in FAULT_CASE_PACKAGES:
            fail("lastseqfault_tests: packages gives cases for %s, which FAULT_CASE_PACKAGES does not name" % package)
    for package in SECOND_BUILD_PACKAGES:
        if package not in FAULT_CASE_PACKAGES:
            fail("lastseqfault_tests: SECOND_BUILD_PACKAGES names %s, which FAULT_CASE_PACKAGES does not name" % package)
    native.exports_files(
        ["lastseqfault.bzl"],
        visibility = ["//packages/envoy/internal/lastseqfault:__subpackages__"],
    )
    for package in FAULT_CASE_PACKAGES:
        config = dict(packages[package])
        suffix = config.pop("suffix")
        _package_tests(name + suffix, package, second_build = package in SECOND_BUILD_PACKAGES, seed = seed, **config)
