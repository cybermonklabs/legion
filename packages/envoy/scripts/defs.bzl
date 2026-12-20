"""dispatch_build_test: one two-build scenario of Dispatch's server tests as a test of its own.

A scenario runs some tests of one Go package, compiled with a build tag (twobuild, basebuild),
against earlier builds of Dispatch that it prepares itself: the previous release, a build
dispatch-build-pins.txt pins by its commit, or this tree's own build
(packages/envoy/scripts/dispatch-build-prepare.sh).
Four scenarios ran on one go_test under four flag sets in CI's dispatch-two-builds job, which one
target cannot carry; each is a target of this macro, and several share one inner test.

The public test runs packages/envoy/scripts/dispatch-build-test.sh, which prepares each build into
a directory of the test's own under $TEST_TMPDIR (copying a verified entry of DISPATCH_BUILD_CACHE
where the leg restored one), then runs the inner test binary through //bazel/go:wrapper.sh, the
runner of every tagged or checked Go wrapper: over the tag's tests (wrapper.sh --tagged), or over
one named test, which require-one-go-test-pass.sh then requires to have passed alone
(wrapper.sh --check). The inner is the go_test of the package compiled with the tag, which
go_tagged_inner (//bazel/go:defs.bzl) writes, tagged ci-inner and manual, so only a public test
runs it. With a deadline the whole run, the builds' preparation included, runs under
//bazel/sh:deadline.sh (deadline_test), and the test is tagged deadline:<seconds>. With tools
(bazel/tools/defs.bzl's TOOLS), the runner runs under with-tools.sh (with_tools_test), which
readies them first: bun_checkout publishes the declared Bun install into the checkout, under its
lock, for a scenario whose tests bundle or run this tree's dispatch command there.

Everything of the target is on the public test: its tags (no-sandbox, since the builds read the
checkout's git history, and the class tag), its env, env_inherit, data, size, timeout and
deadline. No test depends on another having run, and no two write one directory, so the scenarios
run in any order and at once.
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
        tools = [],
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
      env_inherit: variables the tests read from the leg, beyond the ones the preparation reads
        (LEGION_BASE_SHA, DISPATCH_BUILD_CACHE, and TWO_BUILDS_PREVIOUS for the previous release).
      tags: the target's tags; no-sandbox among them.
      tools: tools of bazel/tools/defs.bzl's TOOLS that with-tools.sh readies before the runner:
        bun and bun_checkout for a scenario whose tests bundle or run this tree's dispatch
        command, which reads the checkout's node_modules. None by default.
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
    helpers = [_WRAPPER]
    inner_args = []
    if tag:
        args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name()]
        helpers.append(_TAGGED_TESTS)
    else:
        # Verbose, so the check reads the test's own pass from the inner's output.
        args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        helpers.append(_CHECK)
        inner_args.append("-test.v=test2json")
    args += ["$(rootpath %s)" % inner] + inner_args

    inherited = list(env_inherit)
    if "LEGION_BASE_SHA" not in inherited:
        inherited.append("LEGION_BASE_SHA")
    if [build for build in builds.values() if build != "same"] or base:
        inherited.append("DISPATCH_BUILD_CACHE")
    if "previous" in builds.values():
        inherited.append("TWO_BUILDS_PREVIOUS")

    # The public test holds every file its inner holds, as bazel/test-inventory.sh holds a wrapper
    # to each attribute its inner sets, and passes on GO_TEST_RUN_FROM_BAZEL=1, the variable
    # rules_go's go_test gives its test so that it changes to its package's directory.
    files = []
    for label in data + helpers + [inner, _RUNNER, "//packages/envoy/scripts:dispatch_build_prepare", "//:bazel_pins"] + _inner_data(inner):
        if label not in files:
            files.append(label)
    attributes = dict(
        name = name,
        deadline = deadline,
        args = args,
        data = files,
        env = dict(kwargs.pop("env", None) or {}, GO_TEST_RUN_FROM_BAZEL = "1"),
        env_inherit = job_url_inherit(inherited, test_tags(tags)),
        tags = test_tags(tags),
        **kwargs
    )
    if tools:
        with_tools_test(test = _RUNNER, tools = tools, **attributes)
    else:
        deadline_test(src = _RUNNER, **attributes)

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
