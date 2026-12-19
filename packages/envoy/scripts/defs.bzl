"""The two-build scenarios of Dispatch's server tests, each a test of its own.

A scenario runs some tests of one Go package, compiled with a build tag (twobuild, basebuild),
against earlier builds of Dispatch: the previous release, a build dispatch-build-pins.txt pins by
its commit, or this tree's own build. Four scenarios ran on one go_test under four flag sets in
CI's dispatch-two-builds job, which one target cannot carry; each is a target of one of these
macros, and several share one inner test. The inner is the go_test of the package compiled with
the tag, which go_tagged_inner (//bazel/go:defs.bzl) writes, tagged ci-inner and manual, so only a
public test runs it. The public test runs it through //bazel/go:wrapper.sh, the runner of every
tagged or checked Go wrapper: over the tag's tests (wrapper.sh --tagged), or over one named test,
which require-one-go-test-pass.sh then requires to have passed alone (wrapper.sh --check). With a
deadline the whole run runs under //bazel/sh:deadline.sh, and the test is tagged deadline:<seconds>.
Everything of the target is on the public test: its tags, env, env_inherit, data, size, timeout and
deadline. No test depends on another having run, and no two write one directory, so the scenarios
run in any order and at once.

dispatch_declared_build_test: a scenario whose builds are all Bazel outputs: the earlier builds of
packages/envoy/scripts/builds.bzl (@dispatch_earlier_builds, dispatch_build of a resolved or pinned
commit) and this tree's own build (dispatch_tree_build), each named to the tests by a variable of
its env, and the binaries cmdtest is handed (ENVOY_TEST_BINARIES). It starts its own Postgres
(services) and runs the declared bun, go and source tree (bazel/tools/defs.bzl), in the sandbox,
reaching no network, so its result is cached like any other test's: it runs again only when a
file it reads changes, the commit of an earlier build among them.

dispatch_build_test: a scenario that prepares its earlier builds itself, in the test
(packages/envoy/scripts/dispatch-build-prepare.sh): packages/envoy/scripts/dispatch-build-test.sh
prepares each build into a directory of the test's own under $TEST_TMPDIR (copying a verified entry
of DISPATCH_BUILD_CACHE where the leg restored one), then runs wrapper.sh. Its builds read the
checkout's git history and the network, so it is tagged no-sandbox and external, and runs on every
run that reaches it.
"""

load("//bazel/sh:defs.bzl", "deadline_test", "job_url_inherit", "test_tags")
load("//bazel/tools:defs.bzl", "with_tools_test")

_BUILDS = ["previous", "first-rollout", "base", "retry-rollback", "rank-first", "same"]

_RUNNER = "//packages/envoy/scripts:dispatch-build-test.sh"

_CHECK = "//packages/envoy/scripts:require_one_go_test_pass"

_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

_WRAPPER = "//bazel/go:wrapper.sh"

def dispatch_build_test(
        name,
        inner,
        builds = {},
        base = False,
        tag = None,
        test = None,
        deadline = None,
        data = [],
        env_inherit = [],
        tags = [],
        **kwargs):
    """A two-build scenario.

    Args:
      name: the scenario's public test.
      inner: the go_test the scenario runs, a go_tagged_inner of this package compiled with the
        scenario's build tag; several scenarios may share one.
      builds: each variable the tests read a build's directory from, mapped to the build
        (previous, first-rollout, base, retry-rollback, rank-first or same) prepared into it.
      base: prepare the base release and link its server as $TMPDIR/base-dispatch, with TMPDIR a
        directory of the test's own, where baseRelease reads it.
      tag: run the tests of the package's files constrained by `//go:build <tag>` alone, the names
        //tools/bazelci/cmd/tagged-tests prints at test time.
      test: run the one top-level test of this name, and fail unless it passed, alone, in the
        run's own events. Exactly one of tag and test.
      deadline: seconds the whole test, preparation included, may take (deadline_test); the
        inner's Go timeout is what is left of it once the builds are prepared, which
        bazel/go/wrapper.sh gives the inner as TEST_TIMEOUT.
      data: files the tests read beyond the inner test's own data.
      env_inherit: variables the tests read from the leg, beyond the two the preparation reads
        (DISPATCH_BUILD_CACHE, and TWO_BUILDS_PREVIOUS for the previous release).
      tags: the target's tags; no-sandbox among them.
      **kwargs: passed to sh_test (timeout, size among them).
    """
    if (tag == None) == (test == None):
        fail("%s: give tag (the tag's tests) or test (one named test), exactly one" % name)
    if "no-sandbox" not in tags:
        fail("%s: the builds read the checkout's git history, so the target takes the tag no-sandbox" % name)
    if not builds and not base:
        fail("%s: a two-build scenario prepares at least one build (builds, base)" % name)
    for variable, build in builds.items():
        if build not in _BUILDS:
            fail("%s: %s names the build %s; a build is one of %s" % (name, variable, build, ", ".join(_BUILDS)))

    args = []
    for variable in sorted(builds.keys()):
        args += ["--build", "%s=%s" % (variable, builds[variable])]
    if base:
        args.append("--base")
    args += ["--wrapper", "$(rootpath %s)" % _WRAPPER]
    tools = [_WRAPPER]
    inner_args = []
    if tag:
        args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name()]
        tools.append(_TAGGED_TESTS)
    else:
        # Verbose, so the check reads the test's own pass from the inner's output.
        args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        tools.append(_CHECK)
        inner_args.append("-test.v=test2json")
    args += ["$(rootpath %s)" % inner] + inner_args

    inherited = list(env_inherit)
    if [build for build in builds.values() if build != "same"] or base:
        inherited.append("DISPATCH_BUILD_CACHE")
    if "previous" in builds.values():
        inherited.append("TWO_BUILDS_PREVIOUS")

    # The public test holds every file its inner holds, as bazel/test-inventory.sh holds a wrapper
    # to each attribute its inner sets, and passes on GO_TEST_RUN_FROM_BAZEL=1, the variable
    # rules_go's go_test gives its test so that it changes to its package's directory.
    files = []
    for label in data + tools + [inner, _RUNNER, "//packages/envoy/scripts:dispatch_build_prepare", "//:bazel_pins"] + _inner_data(inner):
        if label not in files:
            files.append(label)
    deadline_test(
        name = name,
        src = _RUNNER,
        deadline = deadline,
        args = args,
        data = files,
        env = dict(kwargs.pop("env", None) or {}, GO_TEST_RUN_FROM_BAZEL = "1"),
        env_inherit = job_url_inherit(inherited, test_tags(tags)),
        tags = test_tags(tags),
        **kwargs
    )

# The tools a declared-build scenario runs: bun for each build's dispatch.js, and the declared go in
# the tree of its declared files for the one build of this tree no declared binary stands for, the
# next release a migration row builds with -overlay (cmdtest's declaredGo).
_DECLARED_TOOLS = ["bun", "go", "source_tree"]

def dispatch_declared_build_test(name, inner, builds, tag, binaries, deadline, data = [], tags = [], **kwargs):
    """A two-build scenario whose builds are Bazel outputs.

    Args:
      name: the scenario's public test.
      inner: the go_test the scenario runs, a go_tagged_inner of this package compiled with the
        tag; several scenarios may share one.
      builds: each variable the tests read a build's directory from, mapped to the label of that
        build (a dispatch_build or dispatch_tree_build).
      tag: run the tests of the package's files constrained by `//go:build <tag>` alone, the names
        //tools/bazelci/cmd/tagged-tests prints at test time.
      binaries: ENVOY_TEST_BINARIES, the binaries cmdtest hands the tests for each command and flags
        (internal/cmdtest), each binary's label named by $(rlocationpath) and held in data.
      deadline: seconds the whole test, Postgres's start included, may take.
      data: files the tests read beyond the inner test's own data, the binaries among them.
      tags: the target's tags; none takes it out of the sandbox or onto the network.
      **kwargs: passed to with_tools_test (timeout, size among them).
    """
    for exit in ["external", "local", "no-sandbox", "requires-network"]:
        if exit in tags:
            fail("%s: a declared-build scenario reads only its inputs, so it takes no %s tag" % (name, exit))
    env = {
        "ENVOY_TEST_BINARIES": json.encode(binaries),
        "GO_TEST_RUN_FROM_BAZEL": "1",
    }
    files = []
    for variable in sorted(builds.keys()):
        env[variable] = "$(rlocationpath %s)" % builds[variable]
    for label in data + builds.values() + [_TAGGED_TESTS, inner, "//:bazel_pins"] + _inner_data(inner):
        if label not in files:
            files.append(label)
    with_tools_test(
        name = name,
        test = _WRAPPER,
        tools = _DECLARED_TOOLS,
        args = ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name(), "$(rootpath %s)" % inner],
        data = files,
        env = env,
        deadline = deadline,
        services = ["postgres"],
        tags = tags,
        **kwargs
    )

def _inner_data(inner):
    """The data of the inner test inner, a label of this package written before the scenario,
    each label spelled as this package spells its own (":name") where it is one of them."""
    if not inner.startswith(":"):
        return []
    rule = native.existing_rule(inner[1:])
    if not rule:
        fail("%s: the inner test is written after the scenario, or not in this package" % inner)
    own = "//%s:" % native.package_name()
    return [":" + label[len(own):] if label.startswith(own) else label for label in (rule.get("data") or [])]
