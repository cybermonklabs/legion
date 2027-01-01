"""The two-build scenarios of Dispatch's server tests, and the earlier builds they run beside this tree.

dispatch_build_test: one scenario as a test of its own. A scenario runs some tests of one Go
package, compiled with a build tag (twobuild, basebuild), against earlier builds of Dispatch (the
previous release, the rollback floor or the base release, each at its commit in
dispatch-build-pins.txt) or this tree's own. Each build is a Bazel output the test reads from its
runfiles.

The public test runs packages/envoy/scripts/dispatch-build-test.sh, which exports each build's
runfiles path and runs the inner test binary through //bazel/go:wrapper.sh, the Go test runner:
over the tag's tests (wrapper.sh --tagged), or over one named test, which
require-each-go-test-pass.sh then requires to have passed alone (wrapper.sh --check). The inner is
the go_test of the package compiled with the tag, which dispatch_build_inner writes, tagged
ci-inner, so only a public test runs it. With services, the runner runs under a rules_itest
service_test that starts the servers first (bazel/go/services.bzl), in the sandbox under
block-network, composed as every shell service owner's is (service_runner_test,
//bazel/sh:defs.bzl). with-tools.sh readies any declared runtime tools before the runner.
The deadline bounds service startup and the test run.

No test depends on another having run, and no two write one directory.

dispatch_release_build: builds the pinned source archive and frozen Bun install from
bazel/dispatch_release_sources.bzl. The build uses only those files and the repository's
verified Go proxy (GOPROXY=file://); it does not fetch or install anything from the network.

dispatch_release_listener_build: the listener and COMMIT from the same pinned source, built offline
by build-dispatch-build.sh --listener --archive. Each kind has its own action command, so changing one
leaves the other build cached.

dispatch_release_fetch: downloads the three as one published archive and checks its SHA-256. Its
output stays packed, and an action that reads it unpacks it in its own work directory
(UNPACK_RELEASE).

dispatch_release_source: makes the three from the commit, the Bun registry and the Go proxy
(release-source.sh), for a commit with no published archive.

Those two are actions of their own, and the only ones with the network. Where the remote cache holds
the result of one of them, Bazel takes its outputs' digests from that result and does not run it.
With minimal downloads, as CI builds, Bazel then writes those files only for an action that runs on
this machine and reads them; where the cache holds the result of each action that reads them too, it
writes none of them.

dispatch_tree_build: this tree's own build, laid out as build-dispatch-build.sh lays out an earlier
one, from Bazel outputs of this tree (the server, the web app, the `dispatch` command bundle) and its
source files (pmdoc's corpus and block manifest, text's reference-form fixtures), its server and
COMMIT stamped with a commit the BUILD file gives: the earlier build of a scenario that pairs this
tree with itself. One part differs from build-dispatch-build.sh's layout: the web app is the one
the browser targets serve (//packages/dispatch:web_dist), whose entry chunk carries the stamp
`bazel`, not that commit. No two-build row reads a web app's stamp (they read only whether its
scripts name schema_creatable, pageSendsCreatable), and a second web build stamped otherwise would
build the same app twice on every change to it.
"""

load("@rules_go//go:def.bzl", "go_test_binary")
load("//bazel/go:defs.bzl", "go_case_cap")
load("//bazel/go:services.bzl", "go_program_inherit")
load("//bazel/sh:defs.bzl", "service_runner_test")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes")
load(
    ":release_builds.bzl",
    _dispatch_release_build = "dispatch_release_build",
    _dispatch_release_fetch = "dispatch_release_fetch",
    _dispatch_release_listener_build = "dispatch_release_listener_build",
    _dispatch_release_member = "dispatch_release_member",
    _dispatch_release_source = "dispatch_release_source",
    _dispatch_tree_build = "dispatch_tree_build",
)

_RUNNER = "//packages/envoy/scripts:dispatch-build-test.sh"

_CHECK = "//packages/envoy/scripts:require_each_go_test_pass"

_TAGGED_TESTS = "//tools/tagged-tests"

_WRAPPER = "//bazel/go:wrapper.sh"

def _is_label(value):
    return value.startswith("//") or value.startswith(":") or value.startswith("@")

def dispatch_build_inner(name, of, gotags, local_test_tags, data):
    """Compile a scenario's inner with the server fixtures' dependency tags.

    The inner is built with `gotags` and `local_test_tags` together, and the test inventory reads
    both there to find the scenario's cases. Those in `local_test_tags` select sources in the test
    package and its generated test list.
    They reach dependencies only when the build configuration also enables them.
    """
    build = native.existing_rule(of + "_inner")
    if not build:
        fail("%s: no inner test rule %s_inner is written before it in this package" % (name, of))
    go_test_binary(
        name = name,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        data = merge_data(data, [":all_files"]),
        x_defs = dict(build.get("x_defs", {})),
        gc_goopts = build.get("gc_goopts", []),
        gotags = gotags + local_test_tags,
        local_test_tags = local_test_tags,
        target_compatible_with = build.get("target_compatible_with", []),
        tags = ["ci-inner"],
        testonly = True,
        visibility = None,
    )

def dispatch_build_test(
        name,
        inner,
        builds = {},
        base = None,
        tag = None,
        test = None,
        skip = [],
        deadline = None,
        data = [],
        declare = {},
        case_caps = None,
        args = [],
        services = None,
        tags = [],
        tools = [],
        **kwargs):
    """A two-build scenario.

    Args:
      name: the scenario's public test.
      inner: the go_test binary the scenario runs, compiled with the scenario's build tags;
        several scenarios may share one.
      builds: each variable the tests read a build's directory from, mapped to its Bazel label.
      base: the label of a base release the target holds (dispatch_release_build), whose server
        the runner links as $TMPDIR/base-dispatch, with TMPDIR a directory of the test's own, where
        baseRelease reads it.
      tag: run the tests of the package's files constrained by `//go:build <tag>` alone or by
        `//go:build <tag> && testhooks`, the names //tools/tagged-tests prints at test time.
      test: run the one top-level test of this name, and fail unless it passed, alone, in the
        run's own events. Exactly one of tag and test.
      skip: tests of the tag the scenario leaves out, also on a shard of the remaining tests when
        DISPATCH_TWOBUILD_DEDICATED_TESTS splits the target; only with tag, and none of them dedicated.
      deadline: seconds for service startup and the test run.
      data: files the tests read beyond the inner test's own data.
      case_caps: the Go case cap fragment for this scenario, if any.
      declare: each variable the tests read a file of the target's from, mapped to the file: a
        label, or a pair of a label of a directory and a path in it. The runner exports each as
        its absolute path in the runfiles, except a caller-set release-1 base or listener build.
      args: the inner's arguments after the filter.
      services: the servers the target starts before the tests (bazel/go/services.bzl); [] for a
        scenario that runs against no server, such as one that runs a listener build alone.
      tags: the target's tags.
      tools: runtime tools that with-tools.sh readies before the runner.
      **kwargs: passed to sh_test (timeout, size and env among them).
    """
    if (tag == None) == (test == None):
        fail("%s: give tag (the tag's tests) or test (one named test), exactly one" % name)
    if skip and not tag:
        fail("%s: skip leaves tests of the tag out, so it goes with tag, not test" % name)
    if not builds and not base:
        fail("%s: a two-build scenario runs at least one earlier build (builds, base)" % name)
    if base != None and not _is_label(base):
        fail("%s: base is the label of a base release the target holds, not %r" % (name, base))
    held = [base] if base else []
    for variable, build in builds.items():
        if not _is_label(build):
            fail("%s: %s must name a declared build label, not %r" % (name, variable, build))
        held.append(build)
    if services == None:
        fail("%s: declare the PostgreSQL service the scenario runs against, or [] where it runs against none" % name)

    runner_args = []
    files = []
    for variable in sorted(builds.keys()):
        build = builds[variable]
        runner_args += ["--declare", "%s=$(rlocationpath %s)" % (variable, build)]
    for variable in sorted(declare.keys()):
        file = declare[variable]
        label, path = (file, "") if type(file) == "string" else file
        runner_args += ["--declare", "%s=$(rlocationpath %s)%s" % (variable, label, "/" + path if path else "")]
        files.append(label)
    if base:
        runner_args += ["--base-build", "$(rlocationpath %s)" % base]
    runner_args += ["--wrapper", "$(rootpath %s)" % _WRAPPER]
    runner_tools = [_WRAPPER]
    inner_args = []
    if tag:
        runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name()]
        for skipped in skip:
            runner_args += ["--skip", skipped]
        runner_tools.append(_TAGGED_TESTS)
        files += native.glob(["*_test.go"], exclude = [".*_test.go"], allow_empty = True)
    else:
        runner_args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        runner_tools.append(_CHECK)
    runner_args += ["$(rootpath %s)" % inner] + list(args)

    for label in data + held + files + runner_tools + [inner, _RUNNER] + _inner_data(inner):
        if label not in files:
            files.append(label)
    env = dict(kwargs.pop("env", None) or {}, GO_TEST_RUN_FROM_BAZEL = "1")
    if "env_inherit" in kwargs:
        kwargs["env_inherit"] = go_program_inherit(name, kwargs["env_inherit"] or [])
    runner = _RUNNER
    if tools:
        declared = tool_attributes(tools)
        env.update(declared.env)
        env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % _RUNNER
        files = merge_data(files, declared.data)
        if "env_inherit" in kwargs:
            kwargs["env_inherit"] = [variable for variable in kwargs["env_inherit"] or [] if variable not in declared.env]
        runner = "//bazel/tools:with-tools.sh"
    capped = go_case_cap(name, env, files, case_caps)
    tags = list(tags) + ["go-case-cap"]

    service_runner_test(
        name = name,
        runner = runner,
        args = runner_args,
        data = capped.data,
        env = capped.env,
        tags = tags,
        deadline = deadline,
        services = services,
        caller = "dispatch_build_test //%s:%s" % (native.package_name(), name),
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

dispatch_release_source = _dispatch_release_source

dispatch_release_fetch = _dispatch_release_fetch

dispatch_release_member = _dispatch_release_member

dispatch_release_build = _dispatch_release_build

dispatch_release_listener_build = _dispatch_release_listener_build

dispatch_tree_build = _dispatch_tree_build
