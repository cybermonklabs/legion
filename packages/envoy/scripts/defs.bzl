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

A scenario with a tag and a shard_count above 1 may set DISPATCH_TWOBUILD_DEDICATED_TESTS in env:
dedicated shard groups, the groups apart by commas and the tests of one group joined by "+", as
"TestA+TestB,TestC". Shard i of the first groups runs group i and nothing else; the other shards
share the remaining tests as rules_go shards them, less every dedicated name and the names of the
inner's own -test.skip in args, which the runner merges into one skip. Such a run accepts at most
one skip in args, as the two arguments `-test.skip` and `^(TestA|TestB)$` (anchored writes the
second), or `--test.skip` and the same pattern, and it takes shard_count above the number of
groups: each group takes one shard, and the rest share the pool, which needs one at least. An
empty DISPATCH_TWOBUILD_DEDICATED_TESTS fails at load. Put each top-level test that does not begin
with t.Parallel in a group: rules_go moves a pool test to another shard whenever a test is added
before it, and a pool shard runs its sequential tests one after another, so two of them can push it
past its deadline on one commit and not the next. The runner asks //tools/tagged-tests which of
the tag's tests those are (--sequential): the tests whose first statement is not `t.Parallel()` on
the test's own t (a call after another statement, which can return first, or in a branch, a loop
or a function literal does not count). In each shard of a scenario with a tag and a shard_count
above 1, with groups or without, it runs no test while one of them is in neither a group nor the
skip. A pool shard of parallel tests takes about as long as its longest test. A parallel test that
needs a shard apart from the pool can join a light group: it starts once the group's sequential
tests end, and runs alone when it is the group's only parallel test.

Such a scenario is medium, and the pull request's CI runs small tests, so the macro also writes
`<name less _test>_groups_test`, a small test of the runner's checks alone (--guard): the same
tagged-tests, the package's _test.go files, the groups and shard_count. It fails where a test
that does not begin with t.Parallel is in no group, with a list or without one, and where a group
names a test that tagged-tests does not list for the tag, so such a change fails the pull
request, not the next run of the scenario on main.

No test depends on another having run, and no two write one directory.

dispatch_release_build: builds the pinned source archive and frozen Bun install from
bazel/dispatch_release_sources.bzl. The build uses only those files and the repository's
verified Go proxy (GOPROXY=file://); it does not fetch or install anything from the network.

dispatch_release_listener_build: the listener and COMMIT from the same pinned source, built offline
by build-dispatch-build.sh --listener --archive. Each kind has its own action command, so changing one
leaves the other build cached.

dispatch_release_fetch: downloads the three as one published archive and checks its SHA-256
(release-fetch.sh). It asks its URLs in turn and keeps the first bytes with that SHA-256: where
--repo_env=LEGION_DOWNLOAD_MIRROR_PREFIX names a mirror (bazel/dispatch_release_sources.bzl), the
mirror's copy, which curl asks up to three times, and then the origin, which it asks up to six
times. Its output stays packed, and an action that reads it unpacks it in its own work directory
(UNPACK_RELEASE).

dispatch_release_source: makes the three from the commit, the Bun registry and the Go proxy
(release-source.sh), for a commit with no published archive. Where --repo_env=LEGION_NPM_MIRROR
names an npm registry, the first of its three Bun installs reads that registry, and the later ones
the registry that Bun's configuration names (npm's by default), as bun.lock's entries name none.

dispatch_release_image: the released envoy image of a published legion-envoy release, by its commit,
in extract-envoy-image.sh's layout (release-image.sh): its broker, its listener, its Dispatch server
and web app, COMMIT, PLATFORM, DIGEST (the digest of the linux/amd64 image manifest it was extracted
from) and INDEX_DIGEST (the digest of the image index that the commit tag names).

Those three are actions of their own, and the only ones with the network. Where the remote cache holds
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
load("//bazel/go:defs.bzl", "anchored", "go_case_cap")
load("//bazel/go:services.bzl", "go_program_inherit")
load("//bazel/go:test_pipeline.bzl", "part_of")
load("//bazel/sh:defs.bzl", "harness_test", "service_runner_test")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes")
load(
    ":release_builds.bzl",
    _dispatch_release_build = "dispatch_release_build",
    _dispatch_release_fetch = "dispatch_release_fetch",
    _dispatch_release_image = "dispatch_release_image",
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
        tags = ["ci-inner"] + part_of(of),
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
        deadline = None,
        data = [],
        declare = {},
        case_caps = None,
        args = [],
        services = None,
        tags = [],
        tools = [],
        apart = {},
        skip = [],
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
        run's own events. Exactly one of tag and test. The check reads those events with jq, so
        the target declares jq among its tools.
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
      apart: for a scenario with a tag, each target of its own that runs one of the tag's tests
        under this scenario, by the target's name: a dict of the test, the variables of builds
        and declare it reads (reads), and the target's case_caps and tags, and its own size and
        deadline where it needs less than this scenario (a size drops this scenario's timeout, so
        the size's default applies). The target holds only those variables, and takes every other
        argument from this scenario, less args, shard_count and the variable
        DISPATCH_TWOBUILD_DEDICATED_TESTS in env. The macro puts
        `-test.skip ^(A|B)$` of the tests apart at the head of this scenario's args, so that only
        their targets run them, and fails where args hold a skip of their own, in any spelling Go
        reads (`-test.skip`, `--test.skip`, either with `=`), or `--`.
      skip: for a scenario with a tag, the tag's tests that this scenario runs nowhere, neither in
        its shards nor apart, as a test whose inputs only another scenario gives. The macro adds
        them to the `-test.skip` it writes at the head of args, as it adds the tests apart.
      **kwargs: passed to sh_test (timeout, size and env among them). A scenario with a tag and a
        shard_count above 1 gets its small `<name less _test>_groups_test` too; a scenario whose env
        sets DISPATCH_TWOBUILD_DEDICATED_TESTS gives both, and a nonempty value.
    """
    if (apart or skip) and tag == None:
        fail("%s: only a scenario with a tag runs a test apart or skips one" % name)
    for target, given in apart.items():
        unknown = [key for key in given if key not in ["case_caps", "deadline", "reads", "size", "tags", "test"]]
        if unknown or "test" not in given or "reads" not in given:
            fail("%s: apart gives %s a dict of its test, reads, case_caps, tags, size and deadline, not %r" % (name, target, given))
        unread = [variable for variable in given["reads"] if variable not in builds and variable not in declare]
        if unread:
            fail("%s: %s reads %s, which this scenario's builds and declare do not give" % (name, target, ", ".join(unread)))
    skipped = [given["test"] for given in apart.values()] + list(skip)
    twice = [test_name for test_name in skip if skipped.count(test_name) > 1]
    if twice:
        fail("%s: skip names %s twice, or also runs it apart" % (name, ", ".join(twice)))
    refused = [arg for arg in args if arg in ["-test.skip", "--test.skip", "--"] or arg.startswith("-test.skip=") or arg.startswith("--test.skip=")]
    if skipped and refused:
        fail("%s: it runs tests apart or skips tests, so the macro writes its -test.skip at the head of args: take %s out of args" % (name, ", ".join(refused)))
    own_args = (["-test.skip", anchored(skipped)] if skipped else []) + list(args)
    _scenario(
        name = name,
        inner = inner,
        builds = builds,
        base = base,
        tag = tag,
        test = test,
        deadline = deadline,
        data = data,
        declare = declare,
        case_caps = case_caps,
        args = own_args,
        services = services,
        tags = tags,
        tools = tools,
        **kwargs
    )
    env = kwargs.get("env") or {}
    shard_count = kwargs.get("shard_count") or 0
    if "DISPATCH_TWOBUILD_DEDICATED_TESTS" in env and not env["DISPATCH_TWOBUILD_DEDICATED_TESTS"]:
        fail("%s: DISPATCH_TWOBUILD_DEDICATED_TESTS is empty, so it groups no test: give its groups" % name)
    groups = env.get("DISPATCH_TWOBUILD_DEDICATED_TESTS")
    if groups and (tag == None or shard_count < 2):
        fail("%s: DISPATCH_TWOBUILD_DEDICATED_TESTS groups a tag's tests over shards, so the scenario gives tag and a shard_count above 1" % name)
    if tag != None and shard_count > 1:
        harness_test(
            name = name.removesuffix("_test") + "_groups_test",
            size = "small",
            src = _RUNNER,
            args = ["--guard", str(shard_count), "--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name(), "--"] + own_args,
            data = [_TAGGED_TESTS] + native.glob(["*_test.go"], exclude = [".*_test.go"], allow_empty = True),
            env = {"DISPATCH_TWOBUILD_DEDICATED_TESTS": groups} if groups else {},
            tags = ["block-network"],
        )
    for target, given in apart.items():
        own = {key: value for key, value in kwargs.items() if key not in ["env", "shard_count"]}
        if "size" in given:
            own = {key: value for key, value in own.items() if key != "timeout"} | {"size": given["size"]}
        _scenario(
            name = target,
            inner = inner,
            builds = {variable: build for variable, build in builds.items() if variable in given["reads"]},
            base = base,
            test = given["test"],
            deadline = given.get("deadline", deadline),
            data = data,
            declare = {variable: file for variable, file in declare.items() if variable in given["reads"]},
            case_caps = given.get("case_caps"),
            services = services,
            tags = given.get("tags", []),
            tools = tools,
            env = {key: value for key, value in (kwargs.get("env") or {}).items() if key != "DISPATCH_TWOBUILD_DEDICATED_TESTS"},
            **own
        )

def _scenario(
        name,
        inner,
        builds = {},
        base = None,
        tag = None,
        test = None,
        deadline = None,
        data = [],
        declare = {},
        case_caps = None,
        args = [],
        services = None,
        tags = [],
        tools = [],
        **kwargs):
    """One scenario target, as dispatch_build_test documents its arguments."""
    if (tag == None) == (test == None):
        fail("%s: give tag (the tag's tests) or test (one named test), exactly one" % name)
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
    if tag:
        runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name()]
        runner_tools.append(_TAGGED_TESTS)
        files += native.glob(["*_test.go"], exclude = [".*_test.go"], allow_empty = True)
    else:
        runner_args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        runner_tools.append(_CHECK)
        if "jq" not in tools:
            tools = list(tools) + ["jq"]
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
    tags = list(tags) + ["go-case-cap"] + part_of(inner.removeprefix(":"))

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

dispatch_release_image = _dispatch_release_image

dispatch_release_listener_build = _dispatch_release_listener_build

dispatch_tree_build = _dispatch_tree_build
