"""The two-build scenarios of Dispatch's server tests, and the earlier builds they run beside this tree.

dispatch_build_test: one scenario as a test of its own. A scenario runs some tests of one Go
package, compiled with a build tag (twobuild, basebuild), against earlier builds of Dispatch: the
previous release, a build dispatch-build-pins.txt pins by its commit (the first-rollout build, the
base release, the keyed-write rollback build, the rank-first build) or this tree's own. Each build
is either a Bazel output the target holds (a label: dispatch_release_build's or
dispatch_tree_build's directory), which the test reads from its runfiles, or one the test prepares
itself from git history (packages/envoy/scripts/dispatch-build-prepare.sh), which takes the
checkout and so the tag no-sandbox. Four scenarios ran on one go_test under four flag sets in CI's
dispatch-two-builds job, which one target cannot carry; each is a target of this macro, and
several share one inner test.

The public test runs packages/envoy/scripts/dispatch-build-test.sh, which names each held build by
its runfiles path and prepares each other build into a directory of the test's own under
$TEST_TMPDIR (copying a verified entry of DISPATCH_BUILD_CACHE where the leg restored one), then
runs the inner test binary through //bazel/go:wrapper.sh, the runner of every tagged or checked Go
wrapper: over the tag's tests (wrapper.sh --tagged), or over one named test, which
require-one-go-test-pass.sh then requires to have passed alone (wrapper.sh --check). The inner is
the go_test of the package compiled with the tag, which go_tagged_inner (//bazel/go:defs.bzl)
writes, tagged ci-inner and manual, so only a public test runs it. With services, the runner runs
under a rules_itest service_test that starts the servers first (bazel/go/services.bzl), in the
sandbox under block-network, composed as every shell service owner's is (service_runner_test,
//bazel/sh:defs.bzl). With tools (bazel/tools/defs.bzl's TOOLS), with-tools.sh readies them before
the runner: bun_checkout publishes the declared Bun install into the checkout for a scenario
whose tests bundle or run this tree's dispatch command there. With a deadline the whole run,
including build preparation and service startup, runs under //bazel/sh:deadline.sh and the test
is tagged deadline:<seconds>.

Everything of the target is on the public test: its tags (no-sandbox where it prepares a build,
and the class tag), its env, env_inherit, data, size, timeout and deadline. No test depends on
another having run, and no two write one directory, so the scenarios run in any order and at once.

dispatch_release_source: one commit of this repository, fetched for an offline build: a tar of the
commit's tree (git archive), a tar of its install (bun install --frozen-lockfile, every
node_modules directory, with each cyclic bin link Bun skipped added: release-install-tar.sh), and
its Go modules as a GOPROXY=file:// tree, each zip pinned by the commit's sums. It is the one
action of a release that reads the network (requires-network): the commit is a string the BUILD
file gives from @dispatch_build_pins (bazel/dispatch_pins.bzl), so its key is that commit, the
floor below, the pinned Bun and Go, and the remote cache keeps it until the pin moves. It refuses
a commit that is not a commit of main, and one the floor release (FLOOR_COMMIT, the commit of
legion-envoy-v30.11.0) is not an ancestor of: a build from its archive makes no history check of
its own (build-dispatch-build.sh --archive).

The command's plugin-exclusion description is the default install: include_pi_envoy and
include_pi_shared opt those packages in. Their false values preserve the held releases' command
bytes, including its comments, so a rule-doc edit does not fetch those releases again.

It is a build action, not a repository rule, for the reason go_module_proxy is one
(bazel/go/module_proxy.bzl): a repository is fetched in every output base that analyzes a target
holding it, and nothing of it is cached between them, while an action's output is keyed by its
inputs and served from the remote cache. Measured on one build pod: a repository rule that runs a
command ran again in a second output base with a warm disk cache, where the same command as an
action was a cache hit; this fetch is 2.7 GB and 247 s cold, 30 s warm. As a repository rule every
CI leg that reaches these tests would pay that for each of the three releases, also when every
test is a cache hit. What the fetch-phase rule protects, that each download is pinned, holds here:
the commit is its own sha, the install runs `bun install --frozen-lockfile`, and every module zip
kept is pinned by an h1: line of that commit's go.sum (bazel/tools/go-module-pinned.sh).

dispatch_release_build: the directory build-dispatch-build.sh writes for that commit, built from
the fetched source alone (--archive, --node-modules, GOPROXY=file://), with no network, so the remote
cache keeps it too: a run builds it only when the source, the script or the tools change.

dispatch_release_listener_build: the listener and COMMIT from the same source, built offline by
build-dispatch-build.sh --listener --archive. dispatch_release_plugin_pack runs that source's
pack-plugin.sh offline to write pi-envoy.tgz and COMMIT. Each kind has its own action command, so
changing one leaves the other builds cached.

dispatch_next_release_build: release N+1, which the next-release rows boot (nextRelease,
cmd/dispatch/twobuild_migrations_test.go): for each set of migrations a row edits, this tree's
envoy-dispatch built offline with those files edited and each baseline that covers one of them
left out, beside the edited files and <set>.left-out, the list of those baselines. The edits and
that list are an action's outputs, written by //packages/envoy/cmd/dispatch/nextrelease from the
store's migrations; the build copies this command's go_source_tree, puts the edits in it, leaves
those baselines out of it and runs the declared go with the workspace's modules
(@go_module_proxy), so a test gets the binaries and compiles nothing.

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

load("//bazel/sh:defs.bzl", "deadline_test", "job_url_inherit", "service_runner_test", "test_tags")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes", "with_tools_test")

_PREPARED = ["previous"]

_RUNNER = "//packages/envoy/scripts:dispatch-build-test.sh"

_CHECK = "//packages/envoy/scripts:require_one_go_test_pass"

_TAGGED_TESTS = "//tools/bazelci/cmd/tagged-tests"

_WRAPPER = "//bazel/go:wrapper.sh"

_BUN = "@bun//:bun"

def _is_label(value):
    return value.startswith("//") or value.startswith(":") or value.startswith("@")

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
        args = [],
        env_inherit = [],
        services = [],
        tags = [],
        tools = [],
        **kwargs):
    """A two-build scenario.

    Args:
      name: the scenario's public test.
      inner: the go_test the scenario runs, a go_tagged_inner of this package compiled with the
        scenario's build tag; several scenarios may share one.
      builds: each variable the tests read a build's directory from, mapped to the build: the
        label of a build output the target holds (dispatch_release_build, dispatch_tree_build),
        or previous, the newest release in main's history, which the runner prepares from git
        history (dispatch-build-prepare.sh).
      base: the label of a base release the target holds (dispatch_release_build), whose server
        the runner links as $TMPDIR/base-dispatch, with TMPDIR a directory of the test's own, where
        baseRelease reads it.
      tag: run the tests of the package's files constrained by `//go:build <tag>` alone, the names
        //tools/bazelci/cmd/tagged-tests prints at test time.
      test: run the one top-level test of this name, and fail unless it passed, alone, in the
        run's own events. Exactly one of tag and test.
      deadline: seconds the whole test, preparation included, may take (deadline_test); the
        inner's Go timeout is what is left of deadline.sh's budget, the deadline less 5 s, once
        the builds are prepared, which bazel/go/wrapper.sh gives the inner as TEST_TIMEOUT.
      data: files the tests read beyond the inner test's own data.
      declare: each variable the tests read a file of the target's from, mapped to the file: a
        label, or a pair of a label of a directory and a path in it. The runner exports each as
        its absolute path in the runfiles, except a caller-set release-1 base or listener build.
      args: the inner's arguments after the filter.
      env_inherit: variables the tests read from the leg, beyond the ones the preparation of a
        build from git history reads (LEGION_BASE_SHA, DISPATCH_BUILD_CACHE, and
        TWO_BUILDS_PREVIOUS for the previous release).
      services: the servers the target starts before the tests (bazel/go/services.bzl).
      tags: the target's tags; no-sandbox among them where the runner prepares a build.
      tools: tools that with-tools.sh readies before the runner, such as bun and bun_checkout
        when a scenario runs the checkout's Dispatch CLI and needs its node_modules.
      **kwargs: passed to sh_test (timeout, size and env among them).
    """
    if (tag == None) == (test == None):
        fail("%s: give tag (the tag's tests) or test (one named test), exactly one" % name)
    if not builds and not base:
        fail("%s: a two-build scenario runs at least one earlier build (builds, base)" % name)
    if base != None and not _is_label(base):
        fail("%s: base is the label of a base release the target holds, not %r" % (name, base))
    prepared = []
    held = [base] if base else []
    for variable, build in builds.items():
        if _is_label(build):
            held.append(build)
        elif build in _PREPARED:
            prepared.append(build)
        else:
            fail("%s: %s names the build %s, which is neither a label nor one of %s" % (name, variable, build, ", ".join(_PREPARED)))
    if prepared and "no-sandbox" not in tags:
        fail("%s: the builds it prepares read the checkout's git history, so the target takes the tag no-sandbox" % name)

    runner_args = []
    files = []
    for variable in sorted(builds.keys()):
        build = builds[variable]
        if _is_label(build):
            runner_args += ["--declare", "%s=$(rlocationpath %s)" % (variable, build)]
        else:
            runner_args += ["--build", "%s=%s" % (variable, build)]
    for variable in sorted(declare.keys()):
        file = declare[variable]
        label, path = (file, "") if type(file) == "string" else file
        runner_args += ["--declare", "%s=$(rlocationpath %s)%s" % (variable, label, "/" + path if path else "")]
        files.append(label)
    if base:
        runner_args += ["--base-build", "$(rlocationpath %s)" % base]
    runner_args += ["--tool", "$(rlocationpath %s)" % _BUN, "--wrapper", "$(rootpath %s)" % _WRAPPER]
    runner_tools = [_WRAPPER, _BUN]
    inner_args = []
    if tag:
        runner_args += ["--tagged", "$(rootpath %s)" % _TAGGED_TESTS, tag, native.package_name()]
        runner_tools.append(_TAGGED_TESTS)
    else:
        runner_args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        runner_tools.append(_CHECK)
        inner_args.append("-test.v=test2json")
    runner_args += ["$(rootpath %s)" % inner] + inner_args + list(args)

    inherited = list(env_inherit)
    if prepared:
        if "LEGION_BASE_SHA" not in inherited:
            inherited.append("LEGION_BASE_SHA")
        inherited += ["DISPATCH_BUILD_CACHE", "TWO_BUILDS_PREVIOUS"]

    checkout = ["//packages/envoy/scripts:dispatch_build_prepare", "//:bazel_pins"] if prepared else []
    for label in data + held + files + runner_tools + [inner, _RUNNER] + checkout + _inner_data(inner):
        if label not in files:
            files.append(label)
    env = dict(kwargs.pop("env", None) or {}, GO_TEST_RUN_FROM_BAZEL = "1")
    if not services:
        attributes = dict(
            name = name,
            deadline = deadline,
            args = runner_args,
            data = files,
            env = env,
            env_inherit = job_url_inherit(inherited, test_tags(tags)),
            tags = test_tags(tags),
            **kwargs
        )
        if tools:
            with_tools_test(test = _RUNNER, tools = tools, **attributes)
        else:
            deadline_test(src = _RUNNER, **attributes)
        return

    runner = _RUNNER
    if tools:
        declared = tool_attributes(tools)
        env.update(declared.env)
        env["LEGION_WRAPPED_TEST"] = "$(rlocationpath %s)" % _RUNNER
        files = merge_data(files, declared.data)
        inherited = [variable for variable in inherited if variable not in declared.env]
        runner = "//bazel/tools:with-tools.sh"

    service_runner_test(
        name = name,
        runner = runner,
        args = runner_args,
        data = files,
        env = env,
        tags = tags,
        deadline = deadline,
        services = services,
        caller = "dispatch_build_test //%s:%s" % (native.package_name(), name),
        env_inherit = inherited,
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

_SOURCE_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
pinned=$PWD/$3
downloader=$PWD/$4
remote=$5
commit=$6
out=$PWD/$7
floor=$8
install_tar=$PWD/$9
finalizer=$PWD/${10}
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-release-source.XXXXXX")
# Go's module cache and a package can hold directories without their write bit, which rm needs.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/src" "$out"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$remote" "$commit"
# The pin must be a commit of main, not one of refs/pull/*: a fetch by sha takes any commit the
# remote holds, and a pull request's head is one. main's history alone, without its trees or blobs,
# answers that in seconds (measured 8.5 s and 39 MB on 2026-12-18), and it holds the pin's parents,
# so the floor check below can walk them. It goes in a repository of its own: git 2.56 aborts a
# --filter=tree:0 --unshallow fetch into the repository that holds the pin's shallow commit ("BUG:
# should_include_obj should only be called on existing objects", as it repacks local links).
git init -q --bare "$work/history"
git -C "$work/history" fetch -q --filter=tree:0 "$remote" refs/heads/main:refs/heads/main
git -C "$work/history" merge-base --is-ancestor "$commit" refs/heads/main ||
  { echo "dispatch_release_source: $commit is no commit of main at $remote; a pin names a release of main" >&2; exit 1; }
# No pin older than the floor release, which build-dispatch-build.sh refuses only for a build from
# git history: a build from this fetch's archive makes no history check of its own.
git -C "$work/history" merge-base --is-ancestor "$floor" "$commit" ||
  { echo "dispatch_release_source: $commit is older than the floor release's commit $floor (FLOOR_COMMIT of dispatch-build-pins.txt), the oldest build a two-build test may run beside this tree" >&2; exit 1; }
# A tar of the commit, not a bare repository: Bazel drops a tree artifact's empty directories, which
# leaves a bare repo's refs/ missing, so git no longer recognizes it. build-dispatch-build.sh
# --archive extracts this tar in place of `git archive`.
git -C "$work/repo" archive --format=tar "$commit" > "$out/source.tar"
git -C "$work/repo" archive "$commit" | tar -x -C "$work/src"
# The commit's install, each node_modules directory at its path from the root, which the build
# extracts in place of `bun install` (build-dispatch-build.sh --node-modules). Without the
# workspaces no part of a release reads: the agent plugins (pi-envoy, pi-legion, pi-shared,
# claude-envoy, whose native Oh My Pi build alone is 366 MB) and the docs site. The whole install
# was 1.5 GB. The root and every workspace the build reads stay, so the root's own dependencies
# (spdx-expression-parse, prosemirror-model) resolve as before, and so does scripts/, whose
# third-party-notices the web build's vite config imports (with its zod, since #10528).
# release-install-tar.sh adds each cyclic bin link Bun skipped (bazel/bun/finalize-cyclic-bins.mjs,
# as bun_install does), then writes the tar, so every install of one commit gives one tar.
(cd "$work/src" && BUN_INSTALL_CACHE_DIR="$work/bun-cache" bun install --frozen-lockfile --ignore-scripts --filter '!./packages/pi-envoy' --filter '!./packages/pi-legion'__PI_SHARED_FILTER__ --filter '!./packages/claude-envoy' --filter '!./docs/site' >&2)
bash "$install_tar" "$bun" "$finalizer" "$work/src" "$out/node_modules.tar"
# The commit's Go modules, through this repository's one downloader (bazel/go/module-proxy.sh),
# which go_module_proxy runs over this tree: in its released mode, the workspace's choices and
# those of each module go.work uses, every kept zip pinned by an h1: line of the commit's own
# sums, read before the download, and a zip they do not pin dropped.
bash "$downloader" "$go" "$pinned" "$work/src" "$out/goproxy" dispatch_release_source released
"""

def _is_commit(text):
    return len(text) == 40 and all([c in "0123456789abcdef" for c in text.elems()])

DispatchReleaseSourceInfo = provider(
    doc = "What dispatch_release_source fetched: the commit, and the directory holding it.",
    fields = {"commit": "The full sha.", "dir": "The directory: source.tar, node_modules.tar and goproxy/."},
)

def _dispatch_release_source_impl(ctx):
    for field in ["commit", "floor"]:
        if not _is_commit(getattr(ctx.attr, field)):
            fail("%s: %s must be a full sha of 40 lower-case hex, not %r" % (ctx.label, field, getattr(ctx.attr, field)))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    command = _SOURCE_COMMAND.replace("__PI_SHARED_FILTER__", "" if ctx.attr.include_pi_shared else " --filter '!./packages/pi-shared'")
    if ctx.attr.include_pi_envoy:
        command = command.replace(" --filter '!./packages/pi-envoy'", "")
    ctx.actions.run_shell(
        command = command,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._pinned.path, ctx.file._downloader.path, ctx.attr.remote, ctx.attr.commit, out.path, ctx.attr.floor, ctx.file._install_tar.path, ctx.file._cyclic_bin_finalizer.path],
        inputs = depset(
            [ctx.file._bun, ctx.file._pinned, ctx.file._downloader, ctx.file._install_tar, ctx.file._cyclic_bin_finalizer, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "DispatchReleaseSource",
        progress_message = "Fetching Dispatch at %s, its install and its Go modules, for %%{label}" % ctx.attr.commit,
    )
    return [DefaultInfo(files = depset([out])), DispatchReleaseSourceInfo(commit = ctx.attr.commit, dir = out)]

dispatch_release_source = rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The full sha of the commit to fetch."),
        "floor": attr.string(mandatory = True, doc = "The full sha of the floor release (FLOOR_COMMIT of dispatch-build-pins.txt), which must be an ancestor of commit or commit itself."),
        "include_pi_envoy": attr.bool(doc = "Include pi-envoy's dependencies for a pack of the archived plugin; false keeps the held releases' source action unchanged."),
        "include_pi_shared": attr.bool(doc = "Include pi-shared's dependencies for a proof that loads the archived daemon client."),
        "remote": attr.string(mandatory = True, doc = "The public repository the action fetches the commit from."),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_cyclic_bin_finalizer": attr.label(default = Label("//bazel/bun:finalize-cyclic-bins.mjs"), allow_single_file = True, doc = "The pass bun_install runs after a fresh install, which adds each cyclic bin link Bun skipped."),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True, doc = "This repository's Go module downloader, shared with go_module_proxy."),
        "_install_tar": attr.label(default = Label("//packages/envoy/scripts:release-install-tar.sh"), allow_single_file = True, doc = "The step that writes node_modules.tar from the commit's install."),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True, doc = "The check that every kept zip has an h1: line in the commit's sums."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "One commit fetched for an offline build: a tar of its tree, its install and its Go modules.",
)

_RELEASE_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
source=$PWD/$4
commit=$5
output=$PWD/$6
# A fixed path, the output's with .work added, never mktemp's: Bun writes each bundled module's path,
# relative to the directory it runs in (this action's), into dispatch.js as a comment, and with a
# random name two builds of one commit differed in those comments alone, so a rebuild changed the
# key of every test that holds the build. The output's path is the target's own, so no two release
# builds share it.
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work"
# Go's module cache and a package can hold directories without their write bit, which rm needs.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$go" "$work/bin/go"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" CGO_ENABLED=0 GOTOOLCHAIN=local \\
  GOPROXY="file://$source/goproxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$source/source.tar" --node-modules "$source/node_modules.tar" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _dispatch_release_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RELEASE_COMMAND,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.dir.path, source.commit, output.path],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, source.dir, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseBuild",
        progress_message = "Building Dispatch at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_build = rule(
    implementation = _dispatch_release_build_impl,
    attrs = {
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The commit's dispatch_release_source."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "build-dispatch-build.sh's directory for one commit, built offline: its server, web app, command bundle, test data and COMMIT.",
)

_LISTENER_COMMAND = """
set -euo pipefail
go=$(readlink -f "$1")
build=$PWD/$2
source=$PWD/$3
commit=$4
output=$PWD/$5
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/bin" "$work/home" "$work/tmp"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ln -s "$go" "$work/bin/go"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" CGO_ENABLED=0 GOTOOLCHAIN=local \\
  GOPROXY="file://$source/goproxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --listener --commit "$commit" --archive "$source/source.tar" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _dispatch_release_listener_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _LISTENER_COMMAND,
        arguments = [sdk.go.path, ctx.file._build_script.path, source.dir.path, source.commit, output.path],
        inputs = depset(
            [ctx.file._build_script, source.dir, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseListenerBuild",
        progress_message = "Building the listener at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_listener_build = rule(
    implementation = _dispatch_release_listener_build_impl,
    attrs = {
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The commit's dispatch_release_source."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The listener and COMMIT for one commit, built offline from its held source.",
)

_PLUGIN_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
jq=$(readlink -f "$2")
source=$PWD/$3
commit=$4
output=$PWD/$5
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/src" "$output"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$jq" "$work/bin/jq"
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1
tar -xf "$source/source.tar" -C "$work/src"
tar -xf "$source/node_modules.tar" -C "$work/src"
packed=$(cd "$work/src" && bash scripts/e2e/lib/pack-plugin.sh pi-envoy "$work/packed")
mv -- "$packed" "$output/pi-envoy.tgz"
printf '%s\\n' "$commit" > "$output/COMMIT"
"""

def _dispatch_release_plugin_pack_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _PLUGIN_COMMAND,
        arguments = [ctx.file._bun.path, ctx.file._jq.path, source.dir.path, source.commit, output.path],
        inputs = [ctx.file._bun, ctx.file._jq, source.dir],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleasePluginPack",
        progress_message = "Packing pi-envoy at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_plugin_pack = rule(
    implementation = _dispatch_release_plugin_pack_impl,
    attrs = {
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The commit's dispatch_release_source, including pi-envoy and pi-shared."),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
    },
    doc = "pi-envoy.tgz and COMMIT for one commit, packed offline by its pack-plugin.sh.",
)

_NEXT_RELEASE_COMMAND = """
set -euo pipefail
go=$(readlink -f "$1")
tree=$PWD/$2
edits=$PWD/$3
proxy=$PWD/$4
out=$PWD/$5
stamp=$6
migrations=$7
shift 7
work=$out.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/home" "$out"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0 \\
  HOME="$work/home" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache"
for set in "$@"; do
  # A copy in real files: the tree's files are links here, and go:embed refuses a link.
  rm -rf -- "$work/src"
  cp -RL -- "$tree" "$work/src"
  chmod -R u+w -- "$work/src"
  mkdir -p "$out/$set"
  for edited in "$edits/$set"/*; do
    name=${edited##*/}
    [ -f "$work/src/$migrations/$name" ] || { echo "dispatch_next_release_build: this tree has no migration $migrations/$name" >&2; exit 1; }
    cp -- "$edited" "$work/src/$migrations/$name"
    cp -- "$edited" "$out/$set/$name"
  done
  while IFS= read -r name; do
    [ -f "$work/src/$migrations/$name" ] || { echo "dispatch_next_release_build: this tree has no baseline $migrations/$name" >&2; exit 1; }
    rm -- "$work/src/$migrations/$name"
  done <"$edits/$set.left-out"
  cp -- "$edits/$set.left-out" "$out/$set.left-out"
  (cd "$work/src/packages/envoy" &&
    "$go" build -tags testhooks -trimpath -buildvcs=false -ldflags "-X main.buildCommit=$stamp" -o "$out/$set/envoy-dispatch" ./cmd/dispatch)
done
"""

def _dispatch_next_release_build_impl(ctx):
    if not _is_commit(ctx.attr.stamp):
        fail("%s: stamp must be 40 lower-case hex, not %r" % (ctx.label, ctx.attr.stamp))
    if not ctx.attr.sets:
        fail("%s: name at least one set of migrations to edit" % ctx.label)
    stores = {file.dirname: True for file in ctx.files.migrations}
    if len(stores) != 1 or not ctx.files.migrations[0].dirname.endswith("/migrations"):
        fail("%s: migrations must be the files of one migrations directory, not of %s" % (ctx.label, sorted(stores.keys())))
    migrations = ctx.files.migrations[0].dirname
    edits = ctx.actions.declare_directory(ctx.label.name + "_edits")
    ctx.actions.run(
        executable = ctx.executable._generator,
        arguments = ["--store", migrations.removesuffix("/migrations"), "--out", edits.path] + ctx.attr.sets,
        inputs = ctx.files.migrations,
        outputs = [edits],
        mnemonic = "DispatchNextReleaseEdits",
        progress_message = "Writing release N+1's edited migrations for %{label}",
    )
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _NEXT_RELEASE_COMMAND,
        arguments = [sdk.go.path, ctx.file.sources.path, edits.path, ctx.file._proxy.path, out.path, ctx.attr.stamp, ctx.files.migrations[0].short_path.rpartition("/")[0]] + ctx.attr.sets,
        inputs = depset(
            [ctx.file.sources, edits, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchNextReleaseBuild",
        progress_message = "Building release N+1 of this tree for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

dispatch_next_release_build = rule(
    implementation = _dispatch_next_release_build_impl,
    attrs = {
        "sources": attr.label(mandatory = True, allow_single_file = True, doc = "This command's go_source_tree (bazel/go/srcs.bzl): its Go sources and the workspace's module files."),
        "migrations": attr.label_list(mandatory = True, allow_files = [".sql"], doc = "The store's migrations, which the edits are written from."),
        "sets": attr.string_list(mandatory = True, doc = "Each set of migrations a release N+1 edits, file names joined with commas."),
        "stamp": attr.string(mandatory = True, doc = "The commit each N+1 server is stamped with, this tree's (main.buildCommit)."),
        "_generator": attr.label(default = "//packages/envoy/cmd/dispatch/nextrelease", executable = True, cfg = "exec"),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True, doc = "The workspace's Go modules (bazel/go/module_proxy.bzl)."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "For each set, release N+1: this tree's envoy-dispatch built offline with the set's migrations edited and each baseline that covers one left out, beside the edited files and the list of those baselines.",
)

_TREE_COMMAND = """
set -euo pipefail
output=$1 stamp=$2 server=$3 web=$4 cli=$5 blocks=$6
shift 6
mkdir -p "$output/web" "$output/pmdoc/testdata/corpus" "$output/pmdoc/schema" "$output/text/testdata"
cp -- "$server" "$output/envoy-dispatch"
chmod 0755 "$output/envoy-dispatch"
cp -R -- "$web/." "$output/web/"
cp -- "$cli/dispatch.js" "$output/dispatch.js"
cp -- "$blocks" "$output/pmdoc/schema/blocks.json"
into=
for file in "$@"; do
  case $file in
  --corpus) into=pmdoc/testdata/corpus ;;
  --text) into=text/testdata ;;
  *) cp -- "$file" "$output/$into/" ;;
  esac
done
printf '%s\\n' "$stamp" > "$output/COMMIT"
"""

def _dispatch_tree_build_impl(ctx):
    if not _is_commit(ctx.attr.stamp):
        fail("%s: stamp must be 40 lower-case hex, not %r" % (ctx.label, ctx.attr.stamp))
    output = ctx.actions.declare_directory(ctx.label.name)
    arguments = ctx.actions.args()
    arguments.add_all([output.path, ctx.attr.stamp, ctx.executable.server, ctx.file.web.path, ctx.file.cli.path, ctx.file.blocks])
    arguments.add("--corpus")
    arguments.add_all(ctx.files.corpus)
    arguments.add("--text")
    arguments.add_all(ctx.files.text)
    ctx.actions.run_shell(
        command = _TREE_COMMAND,
        arguments = [arguments],
        inputs = [ctx.executable.server, ctx.file.web, ctx.file.cli, ctx.file.blocks] + ctx.files.corpus + ctx.files.text,
        outputs = [output],
        mnemonic = "DispatchTreeBuild",
        progress_message = "Laying out this tree's Dispatch build %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_tree_build = rule(
    implementation = _dispatch_tree_build_impl,
    attrs = {
        "stamp": attr.string(mandatory = True, doc = "The commit the build's COMMIT names, the one its server is stamped with."),
        "server": attr.label(mandatory = True, executable = True, cfg = "target", doc = "This tree's envoy-dispatch, stamped with stamp."),
        "web": attr.label(mandatory = True, allow_single_file = True, doc = "This tree's web app, a directory."),
        "cli": attr.label(mandatory = True, allow_single_file = True, doc = "A directory holding this tree's dispatch.js."),
        "blocks": attr.label(mandatory = True, allow_single_file = True, doc = "pmdoc's schema/blocks.json."),
        "corpus": attr.label_list(mandatory = True, allow_files = True, doc = "pmdoc's testdata/corpus files."),
        "text": attr.label_list(mandatory = True, allow_files = True, doc = "text's testdata files."),
    },
    doc = "This tree's build in build-dispatch-build.sh's layout, from Bazel outputs and source files.",
)
