"""The rule classes of the earlier Dispatch builds, which defs.bzl documents and exports, and the
provider of their pinned inputs.

They are apart from defs.bzl, whose macros load the Go, shell and tool defs, and through
//bazel/go:defs.bzl the Bun defs: bazel-diff hashes each target with its rule class's .bzl file
and every file that file loads.
"""

load("//bazel/go:module_seed.bzl", "ZIG_ENVIRONMENT")

def _is_commit(text):
    return len(text) == 40 and all([c in "0123456789abcdef" for c in text.elems()])

DispatchReleaseSourceInfo = provider(
    doc = "The pinned release inputs for an offline build.",
    fields = {"archive": "The commit's source.tar.", "commit": "The full sha.", "files": "The archive, frozen install and Go proxy files.", "install": "The commit's node_modules.tar."},
)

def _release_build_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 7200}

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

def _dispatch_release_archive_impl(ctx):
    return [DefaultInfo(files = depset([ctx.file.archive]))]

dispatch_release_archive = rule(
    implementation = _dispatch_release_archive_impl,
    attrs = {
        "archive": attr.label(allow_single_file = True, mandatory = True),
        "recipe": attr.label(),
    },
    doc = "One prepared archive, with its source preparation input visible to target selection.",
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
export CGO_ENABLED=0
gotags=()
if [ $# -gt 7 ]; then
  gotags=(--gotags "$8")
  cc=$PWD/$9
  zig=$PWD/${10}
  zig_cache=$PWD/${11}
""" + ZIG_ENVIRONMENT + """
fi
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$archive" --node-modules "$install" "${gotags[@]}" --out "$work/out" >&2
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
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path, source.install.path] +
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
