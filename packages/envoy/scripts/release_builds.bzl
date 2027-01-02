"""The rule classes of the earlier Dispatch builds, which defs.bzl documents and exports, and the
provider of their pinned inputs.

They are apart from defs.bzl, whose macros load the Go, shell and tool defs, and through
//bazel/go:defs.bzl the Bun defs: bazel-diff hashes each target with its rule class's .bzl file
and every file that file loads.
"""

load("//bazel:dispatch_inputs.bzl", "DISPATCH_RELEASE_RECIPE_FILES")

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
            ctx.attr.npm_mirror,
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
        "npm_mirror": attr.string(doc = "An npm registry's base URL for the first Bun install, or empty for the registry that Bun's configuration names (npm's by default)."),
        "remote": attr.string(mandatory = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
    } | {
        "_" + name: attr.label(default = file, allow_single_file = True)
        for name, file in DISPATCH_RELEASE_RECIPE_FILES.items()
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A Dispatch commit's source.tar, node_modules.tar and goproxy/, fetched from their origins, the first Bun install from npm_mirror where it is set.",
)

def _dispatch_release_fetch_impl(ctx):
    archive = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [ctx.file._script.path, archive.path, ctx.attr.sha256] + ctx.attr.urls,
        inputs = [ctx.file._script],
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
        "urls": attr.string_list(mandatory = True, allow_empty = False, doc = "The archive's URLs in the order to ask them: a mirror's before the origin."),
        "_script": attr.label(default = "//packages/envoy/scripts:release-fetch.sh", allow_single_file = True),
    },
    doc = "A published archive of a Dispatch release's inputs, from the first of its URLs that serves the bytes of its SHA-256.",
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
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/gopath" GOCACHE="$work/gocache" \\
  GOMODCACHE="$work/modcache" GOFLAGS="-trimpath -modcacherw" GOTOOLCHAIN=local \\
  GOPROXY="file://$release/goproxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --commit "$commit" --archive "$release/source.tar" --node-modules "$release/node_modules.tar" --out "$work/out" >&2
mkdir -p "$output"
"""

def _dispatch_release_build_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if ctx.attr.commit and source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    copy = (
        """cp -- "$work/out/envoy-dispatch" "$work/out/COMMIT" "$output/"
sha256sum <"$work/out/envoy-dispatch" | cut -d ' ' -f 1 >"$output/SHA256"
""" if ctx.attr.versions_only else 'cp -R "$work/out/." "$output/"\n'
    )
    ctx.actions.run_shell(
        command = _RELEASE_COMMAND + copy,
        arguments = [ctx.file._bun.path, sdk.go.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path],
        inputs = depset(
            [ctx.file._bun, ctx.file._build_script, sdk.go, sdk.root_file, sdk.package_list],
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
        "commit": attr.string(doc = "Expected commit for the rolling pins, also visible on this target in the unconfigured graph."),
        "recipe": attr.label(),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "versions_only": attr.bool(doc = "Expose the executable, COMMIT and SHA256 for an envoy-dispatch versions control."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "build-dispatch-build.sh's offline build for one commit, with only the executable and COMMIT exposed in versions_only mode.",
)

_RELEASE_WEB_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
gofmt=$(readlink -f "$2")
build=$PWD/$3
archive=$PWD/$4
commit=$5
output=$PWD/$6
work=$output.work
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
ln -s "$gofmt" "$work/bin/gofmt"
""" + UNPACK_RELEASE + """
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1 \\
  "$build" --web-only --commit "$commit" --archive "$release/source.tar" --node-modules "$release/node_modules.tar" --out "$work/out" >&2
tar -xOf "$release/source.tar" packages/envoy/internal/dispatch/pmdoc/schema/blocks.json >"$work/out/blocks.json"
mkdir -p "$output"
mv -- "$work/out/web" "$work/out/COMMIT" "$work/out/blocks.json" "$output/"
"""

def _dispatch_release_web_impl(ctx):
    source = ctx.attr.source[DispatchReleaseSourceInfo]
    if source.commit != ctx.attr.commit:
        fail("%s: source pins %s, want %s" % (ctx.label, source.commit, ctx.attr.commit))
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = _RELEASE_WEB_COMMAND,
        arguments = [ctx.file._bun.path, ctx.file._gofmt.path, ctx.file._build_script.path, source.archive.path, source.commit, output.path],
        inputs = depset([ctx.file._bun, ctx.file._gofmt, ctx.file._build_script], transitive = [source.files]),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "DispatchReleaseWeb",
        resource_set = _release_build_resources,
        progress_message = "Building the Dispatch web app at %s for %%{label}" % source.commit,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_release_web = rule(
    implementation = _dispatch_release_web_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "Expected commit, also visible on this target in the unconfigured graph."),
        "recipe": attr.label(),
        "source": attr.label(mandatory = True, providers = [DispatchReleaseSourceInfo], doc = "The pinned release repository's :release target."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_gofmt": attr.label(default = "//bazel/tools:gofmt", allow_single_file = True, cfg = "exec"),
    },
    doc = "The pinned Dispatch web app, its source blocks.json and COMMIT, built offline.",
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
