"""The two-build scenarios of Dispatch's server tests, and the earlier builds they run beside this tree.

dispatch_build_test: one scenario as a test of its own. A scenario runs some tests of one Go
package, compiled with a build tag (twobuild, basebuild), against earlier builds of Dispatch: the
previous release, a build dispatch-build-pins.txt pins by its commit (the first-rollout build, the
base release, the keyed-write rollback build, the rank-first build) or this tree's own. Each build
is a Bazel output the test reads from its runfiles.

The public test runs packages/envoy/scripts/dispatch-build-test.sh, which exports each build's
runfiles path and runs the inner test binary through //bazel/go:wrapper.sh, the Go test runner:
over the tag's tests (wrapper.sh --tagged), or over one named test or some of its cases, which
require-one-go-test-pass.sh then requires to have passed with no skip (wrapper.sh --check). The inner is
the go_test of the package compiled with the tag, which go_tagged_inner (//bazel/go:defs.bzl)
writes, tagged ci-inner and manual, so only a public test runs it. With services, the runner runs
under a rules_itest service_test that starts the servers first (bazel/go/services.bzl), in the
sandbox under block-network, composed as every shell service owner's is (service_runner_test,
//bazel/sh:defs.bzl). with-tools.sh readies any declared runtime tools before the runner.
The deadline bounds service startup and the test run.

No test depends on another having run, and no two write one directory.

dispatch_release_build: builds the pinned source archive and frozen Bun install from
bazel/dispatch_release_sources.bzl. The build uses only those files and the repository's
verified Go proxy (GOPROXY=file://); it does not fetch or install anything from the network.

dispatch_release_broker: the secrets broker of the same pinned source, for a row that runs this
tree's Dispatch against the broker of an earlier release. build-dispatch-build.sh builds no broker,
and a target of its own keeps the web app's build out of what that row waits for.

comment_host_build: build-comment-host.sh's host of the pinned source of an earlier commit: this
tree's comment-host.ts bundled with the session code that commit's plugins share.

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

load("//bazel/go:defs.bzl", "anchored", "go_case_cap")
load("//bazel/go:services.bzl", "go_program_inherit")
load("//bazel/sh:defs.bzl", "service_runner_test")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes")

_RUNNER = "//packages/envoy/scripts:dispatch-build-test.sh"

_CHECK = "//packages/envoy/scripts:require_one_go_test_pass"

_TAGGED_TESTS = "//tools/tagged-tests"

_WRAPPER = "//bazel/go:wrapper.sh"

def _is_label(value):
    return value.startswith("//") or value.startswith(":") or value.startswith("@")

def dispatch_build_test(
        name,
        inner,
        builds = {},
        base = None,
        tag = None,
        test = None,
        cases = [],
        but_cases = [],
        case_level = 1,
        leave_out = [],
        deadline = None,
        data = [],
        declare = {},
        case_caps = None,
        args = [],
        services = [],
        tags = [],
        tools = [],
        **kwargs):
    """A two-build scenario.

    Args:
      name: the scenario's public test.
      inner: the go_test the scenario runs, a go_tagged_inner of this package compiled with the
        scenario's build tag; several scenarios may share one.
      builds: each variable the tests read a build's directory from, mapped to its Bazel label.
      base: the label of a base release the target holds (dispatch_release_build), whose server
        the runner links as $TMPDIR/base-dispatch, with TMPDIR a directory of the test's own, where
        baseRelease reads it.
      tag: run the tests of the package's files constrained by `//go:build <tag>` alone, the names
        //tools/tagged-tests prints at test time.
      test: run the one top-level test of this name, and fail unless it passed, alone, in the
        run's own events, with no subtest skipped. Exactly one of tag and test.
      cases: with test, the names of the subtests to run, each of which must have passed. Without
        it every case runs.
      but_cases: with test, the names of the subtests that other targets run, so that a case no
        target names still runs in this one. At most one of cases and but_cases.
      case_level: how many subtests below the test cases and but_cases name, 1 for its own.
      leave_out: with tag, the tests of the tag that have targets of their own.
      deadline: seconds for service startup and the test run.
      data: files the tests read beyond the inner test's own data.
      case_caps: the Go case cap fragment for this scenario, if any.
      declare: each variable the tests read a file of the target's from, mapped to the file: a
        label, or a pair of a label of a directory and a path in it. The runner exports each as
        its absolute path in the runfiles.
      args: the inner's arguments after the filter.
      services: the servers the target starts before the tests (bazel/go/services.bzl).
      tags: the target's tags.
      tools: runtime tools that with-tools.sh readies before the runner.
      **kwargs: passed to sh_test (timeout, size and env among them).
    """
    if (tag == None) == (test == None):
        fail("%s: give tag (the tag's tests) or test (one named test), exactly one" % name)
    if tag and not builds and not base:
        fail("%s: a tag's tests skip without the builds they read, and such a run passes: give builds or base" % name)
    if tag and (cases or but_cases):
        fail("%s: cases and but_cases name subtests of the one test that test names" % name)
    if test and leave_out:
        fail("%s: leave_out names tests of a tag, and this target runs %s alone" % (name, test))
    if cases and but_cases:
        fail("%s: give cases or but_cases, not both" % name)
    for case in cases + but_cases:
        if not case or not case.isalnum():
            fail("%s: %r is no case name: letters and digits alone, since the runner matches it whole" % (name, case))
    if base != None and not _is_label(base):
        fail("%s: base is the label of a base release the target holds, not %r" % (name, base))
    held = [base] if base else []
    for variable, build in builds.items():
        if not _is_label(build):
            fail("%s: %s must name a declared build label, not %r" % (name, variable, build))
        held.append(build)
    if not services:
        fail("%s: declare the PostgreSQL service the scenario runs against" % name)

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
        runner_tools.append(_TAGGED_TESTS)
        if leave_out:
            runner_args += ["--leave-out", ",".join(leave_out)]
    else:
        runner_args += ["--check", "$(rootpath %s)" % _CHECK, "--test", test]
        runner_tools.append(_CHECK)
        if cases or but_cases:
            runner_args += ["--cases" if cases else "--but-cases", "/.*" * (case_level - 1) + "/" + anchored(cases or but_cases)]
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

def _is_commit(text):
    return len(text) == 40 and all([c in "0123456789abcdef" for c in text.elems()])

DispatchReleaseSourceInfo = provider(
    doc = "The pinned release inputs for an offline build.",
    fields = {"archive": "The commit's source.tar.", "commit": "The full sha.", "files": "The archive, frozen install and Go proxy files.", "install": "The commit's node_modules.tar."},
)

def _dispatch_release_inputs_impl(ctx):
    files = depset([ctx.file.archive, ctx.file.install] + ctx.files.proxy)
    return [
        DefaultInfo(files = files),
        DispatchReleaseSourceInfo(archive = ctx.file.archive, commit = ctx.attr.commit, files = files, install = ctx.file.install),
    ]

dispatch_release_inputs = rule(
    implementation = _dispatch_release_inputs_impl,
    attrs = {
        "archive": attr.label(allow_single_file = True, mandatory = True),
        "commit": attr.string(mandatory = True),
        "install": attr.label(allow_single_file = True, mandatory = True),
        "proxy": attr.label_list(allow_files = True, mandatory = True),
    },
    doc = "The files fetched by a Dispatch release source repository.",
)

_RELEASE_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
archive=$PWD/$4
commit=$5
output=$PWD/$6
install=$PWD/$7
proxy=${archive%/*}/goproxy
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
  GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$archive" --node-modules "$install" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _dispatch_release_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if ctx.attr.commit and source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RELEASE_COMMAND,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path, source.install.path],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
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
        "commit": attr.string(doc = "Expected commit for the rolling pins, also visible on this target in the unconfigured graph."),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "build-dispatch-build.sh's directory for one commit, built offline: its server, web app, command bundle, test data and COMMIT.",
)

_RELEASE_BROKER_COMMAND = """
set -euo pipefail
go=$(readlink -f "$1")
archive=$PWD/$2
commit=$3
output=$PWD/$4
proxy=${archive%/*}/goproxy
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/home" "$work/tmp" "$work/src" "$output"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local GOFLAGS=-modcacherw CGO_ENABLED=0 \\
  HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache"
tar -xf "$archive" -C "$work/src"
(cd "$work/src/packages/envoy" &&
  "$go" build -trimpath -buildvcs=false -ldflags "-X main.buildCommit=$commit" -o "$output/envoy-broker" ./cmd/cipherd)
printf '%s\\n' "$commit" > "$output/COMMIT"
"""

def _source_at(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    return source

def _dispatch_release_broker_impl(ctx):
    source = _source_at(ctx)
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RELEASE_BROKER_COMMAND,
        arguments = [sdk.go.path, source.archive.path, source.commit, output.path],
        inputs = depset(
            [sdk.go, sdk.root_file, sdk.package_list],
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseBroker",
        progress_message = "Building the secrets broker at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_broker = rule(
    implementation = _dispatch_release_broker_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The commit that source must pin."),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A directory of one commit's envoy-broker, built offline and stamped with that commit, and COMMIT.",
)

_COMMENT_HOST_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
build=$PWD/$2
archive=$PWD/$3
commit=$4
output=$PWD/$5
install=$PWD/$6
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$output"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$archive" --node-modules "$install" --out "$work/out" >&2
cp -R "$work/out/." "$output/"
"""

def _comment_host_build_impl(ctx):
    source = _source_at(ctx)
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _COMMENT_HOST_COMMAND,
        arguments = [ctx.file._bun.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path, source.install.path],
        inputs = [ctx.file._bun, ctx.file._build_script, ctx.file._entry, source.archive, source.install],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "CommentHostBuild",
        progress_message = "Building the comment host at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

comment_host_build = rule(
    implementation = _comment_host_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The commit that source must pin."),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned repository's :release target, its install with packages/claude-envoy's dependencies."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-comment-host.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_entry": attr.label(default = "//packages/claude-envoy:scripts/comment-host.ts", allow_single_file = True),
    },
    doc = "build-comment-host.sh's directory for one commit, built offline: comment-host.js and COMMIT.",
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
