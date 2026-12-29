"""The two-build scenarios of Dispatch's server tests, and the earlier builds they run beside this tree.

dispatch_build_test: one scenario as a test of its own. A scenario runs some tests of one Go
package, compiled with a build tag (twobuild, basebuild), against earlier builds of Dispatch (the
previous release, the rollback floor or the base release, each at its commit in
dispatch-build-pins.txt) or this tree's own. Each build is a Bazel output the test reads from its
runfiles.

The public test runs packages/envoy/scripts/dispatch-build-test.sh, which exports each build's
runfiles path and runs the inner test binary through //bazel/go:wrapper.sh, the Go test runner:
over the tag's tests (wrapper.sh --tagged), or over one named test, which
require-one-go-test-pass.sh then requires to have passed alone (wrapper.sh --check). The inner is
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
the build of what they fetch, Bazel reads their outputs' digests from it and writes none of the files.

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
load("//bazel:dispatch_inputs.bzl", "DISPATCH_RELEASE_RECIPE_FILES")
load("//bazel/go:defs.bzl", "go_case_cap")
load("//bazel/go:module_seed.bzl", "ZIG_ENVIRONMENT")
load("//bazel/go:services.bzl", "go_program_inherit")
load("//bazel/sh:defs.bzl", "service_runner_test")
load("//bazel/tools:defs.bzl", "merge_data", "tool_attributes")

_RUNNER = "//packages/envoy/scripts:dispatch-build-test.sh"

_CHECK = "//packages/envoy/scripts:require_one_go_test_pass"

_TAGGED_TESTS = "//tools/tagged-tests"

_WRAPPER = "//bazel/go:wrapper.sh"

def _is_label(value):
    return value.startswith("//") or value.startswith(":") or value.startswith("@")

def dispatch_build_inner(name, of, gotags, data):
    """Compile a scenario's inner with the servers' whole build tag set.

    This stays local because editing go_tagged_inner in bazel/go/defs.bzl makes CI select nearly
    all Go targets.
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
        gotags = gotags,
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

def _is_commit(text):
    return len(text) == 40 and all([c in "0123456789abcdef" for c in text.elems()])

DispatchReleaseSourceInfo = provider(
    doc = "The pinned release inputs for an offline build.",
    fields = {
        "archive": "The published .tar.zst of source.tar, node_modules.tar and goproxy/, or the commit's source.tar with the other two beside it.",
        "commit": "The full sha.",
        "files": "The archive, and the two beside a source.tar.",
    },
)

# With archive, bun and work set, sets release to the directory of source.tar, node_modules.tar and
# goproxy/, or of member alone where that is set. Bun reads the zstd: @zstd's runtime inputs name the
# machine's own libraries, which would give each machine image its own key for every release build.
UNPACK_RELEASE = """
release=${archive%/*}
if [[ $archive == *.tar.zst ]]; then
  release=$work/release
  mkdir -p "$release"
  "$bun" -e '
    const { createReadStream } = require("node:fs");
    const { pipeline } = require("node:stream");
    const { createZstdDecompress } = require("node:zlib");
    pipeline(createReadStream(process.argv[1]), createZstdDecompress(), process.stdout, (error) => {
      if (error) throw error;
    });
  ' "$archive" | tar -xf - -C "$release" ${member:-}
fi
"""

def _release_build_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 7200}

def _release_source_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 700}

def _dispatch_release_source_impl(ctx):
    for field in ["commit", "floor"]:
        value = getattr(ctx.attr, field)
        if not _is_commit(value):
            fail("%s: %s must be a full sha of 40 lower-case hex, not %r" % (ctx.label, field, value))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    archive = ctx.actions.declare_file(ctx.label.name + "/source.tar")
    install = ctx.actions.declare_file(ctx.label.name + "/node_modules.tar")
    proxy = ctx.actions.declare_directory(ctx.label.name + "/goproxy")
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [
            ctx.file._script.path,
            "1200",
            "480",
            ctx.file._bun.path,
            sdk.go.path,
            ctx.file._git.path,
            ctx.file._pinned.path,
            ctx.file._downloader.path,
            ctx.file._install_tar.path,
            ctx.file._finalizer.path,
            ctx.file._optional_check.path,
            ctx.attr.remote,
            ctx.attr.commit,
            ctx.attr.floor,
            str(ctx.attr.include_pi_shared),
            archive.dirname,
        ],
        inputs = depset(
            [ctx.file._bun, ctx.file._git, sdk.go, sdk.root_file, sdk.package_list] +
            [getattr(ctx.file, "_" + name) for name in DISPATCH_RELEASE_RECIPE_FILES],
            transitive = [ctx.attr._git[DefaultInfo].default_runfiles.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [archive, install, proxy],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "DispatchReleaseSource",
        resource_set = _release_source_resources,
        progress_message = "Fetching Dispatch at %s from source for %%{label}" % ctx.attr.commit,
    )
    files = depset([archive, install, proxy])
    return [
        DefaultInfo(files = files),
        DispatchReleaseSourceInfo(archive = archive, commit = ctx.attr.commit, files = files),
    ]

dispatch_release_source = rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "floor": attr.string(mandatory = True),
        "include_pi_shared": attr.bool(),
        "remote": attr.string(mandatory = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    } | {
        "_" + name: attr.label(default = file, allow_single_file = True)
        for name, file in DISPATCH_RELEASE_RECIPE_FILES.items()
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A Dispatch commit's source.tar, node_modules.tar and goproxy/, fetched from their origins.",
)

_FETCH_COMMAND = """
set -euo pipefail
curl -fsSL --retry 5 --retry-all-errors --connect-timeout 30 --speed-limit 1024 --speed-time 60 -o "$1" "$2"
sha256sum --check --quiet - <<<"$3  $1"
"""

def _dispatch_release_fetch_impl(ctx):
    archive = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    ctx.actions.run_shell(
        command = _FETCH_COMMAND,
        arguments = [archive.path, ctx.attr.url, ctx.attr.sha256],
        outputs = [archive],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "DispatchReleaseFetch",
        progress_message = "Fetching Dispatch at %s for %%{label}" % ctx.attr.commit,
    )
    files = depset([archive])
    return [
        DefaultInfo(files = files),
        DispatchReleaseSourceInfo(archive = archive, commit = ctx.attr.commit, files = files),
    ]

dispatch_release_fetch = rule(
    implementation = _dispatch_release_fetch_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
    doc = "A published archive of a Dispatch release's inputs, held to its SHA-256.",
)

_MEMBER_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
archive=$2
output=$3
member=${output##*/}
work=$output.work
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work"
""" + UNPACK_RELEASE + """
mv -- "$release/$member" "$output"
"""

def _dispatch_release_member_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if not source.archive.path.endswith(".tar.zst"):
        path = source.archive.dirname + "/" + ctx.attr.member
        return [DefaultInfo(files = depset([file for file in source.files.to_list() if file.path == path]))]
    output = ctx.actions.declare_file(ctx.label.name + "/" + ctx.attr.member)
    ctx.actions.run_shell(
        command = _MEMBER_COMMAND,
        arguments = [ctx.file._bun.path, source.archive.path, output.path],
        inputs = [ctx.file._bun, source.archive],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseMember",
        progress_message = "Unpacking %s for %%{label}" % ctx.attr.member,
    )
    return [DefaultInfo(files = depset([output]))]

dispatch_release_member = rule(
    implementation = _dispatch_release_member_impl,
    attrs = {
        "member": attr.string(mandatory = True, values = ["source.tar", "node_modules.tar"]),
        "recipe": attr.label(),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo]),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    doc = "One tar of a release's inputs, with its source preparation input visible to target selection.",
)

_RELEASE_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
archive=$PWD/$4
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
""" + UNPACK_RELEASE + """
export CGO_ENABLED=0
gotags=()
if [ $# -gt 6 ]; then
  gotags=(--gotags "$7")
  cc=$PWD/$8
  zig=$PWD/$9
  zig_cache=$PWD/${10}
""" + ZIG_ENVIRONMENT + """
fi
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" GOTOOLCHAIN=local \\
  GOPROXY="file://$release/goproxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$release/source.tar" --node-modules "$release/node_modules.tar" "${gotags[@]}" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _dispatch_release_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if ctx.attr.commit and source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    zig = [ctx.file._cc, ctx.file._zig, ctx.file._zig_cache] if ctx.attr.cgo_gotags else []
    ctx.actions.run_shell(
        command = _RELEASE_COMMAND,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path] +
                    ([",".join(ctx.attr.cgo_gotags)] + [file.path for file in zig] if zig else []),
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list] + zig + (ctx.files._zig_lib if zig else []),
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseBuild",
        resource_set = _release_build_resources,
        progress_message = "Building Dispatch at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_build = rule(
    implementation = _dispatch_release_build_impl,
    attrs = {
        "cgo_gotags": attr.string_list(doc = "Go build tags beside testhooks whose code needs cgo; the server is then compiled with cgo, through zig-cc.sh. Without one it is compiled without cgo."),
        "commit": attr.string(doc = "Expected commit for the rolling pins, also visible on this target in the unconfigured graph."),
        "recipe": attr.label(),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_cache": attr.label(default = "//bazel/tools:go_cgo_stdlib_zig_cache", allow_single_file = True),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "build-dispatch-build.sh's directory for one commit, built offline: its server, web app, command bundle, test data and COMMIT.",
)

_LISTENER_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
build=$PWD/$3
archive=$PWD/$4
commit=$5
output=$PWD/$6
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/bin" "$work/home" "$work/tmp"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ln -s "$go" "$work/bin/go"
""" + UNPACK_RELEASE + """
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" CGO_ENABLED=0 GOTOOLCHAIN=local \\
  GOPROXY="file://$release/goproxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --listener --commit "$commit" --archive "$release/source.tar" --out "$work/out" >&2
mkdir -p "$output"
cp -R "$work/out/." "$output/"
"""

def _dispatch_release_listener_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if ctx.attr.commit and source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _LISTENER_COMMAND,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [source.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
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
        "commit": attr.string(doc = "Expected commit for the rolling pins, also visible on this target in the unconfigured graph."),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The listener and COMMIT for one commit, built offline from its held source.",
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
