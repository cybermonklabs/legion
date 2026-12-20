"""The Dispatch builds the two-build tests read, as Bazel outputs the remote cache keeps.

dispatch_build: one commit of this repository, built by build-dispatch-build.sh into the directory
that script writes (envoy-dispatch, web/, dispatch.js, the corpus and fixtures, COMMIT), or, with
web_only, its web app alone (web/ and COMMIT). The action fetches that one commit from the public
repository into a bare repository of its own and runs the script with --repo on it. A commit is a
digest of its whole tree, so the commit, the script, the pinned Bun and the Go SDK rules_go selects
for go.work are the action's inputs, and the remote cache keeps the build: a run fetches and builds
it only when the cache has none. The action reads GitHub, npm and proxy.golang.org
(requires-network); what it fetches is the commit, and the modules and packages that commit's
go.sum and bun.lock pin. Its PATH is /usr/bin:/bin. The identity of the host's tools and their
libraries on that PATH (runtime-inputs runner) reaches the rule as
--define=legion_dispatch_build_tools, which only a rule that reads ctx.var sees; the rule puts it in
the action's environment as LEGION_DISPATCH_BUILD_TOOLS, so this action's key holds it and no other
action's does. Without the identity, the action runs without caching. It runs Bun as bun,
bunx and node, as bazel/bun/build.sh runs one, and the SDK's go, with GOTOOLCHAIN=auto as the
script asks, so a commit that needs a newer Go than the SDK fetches it, held to Go's checksum database.

dispatch_build_refused: a build whose commit the repository could not resolve: building it fails
with the reason, so a test that reads it fails naming the reason, and nothing else does.

dispatch_tree_build: this tree's own build, laid out as build-dispatch-build.sh lays out a commit's,
from this tree's Bazel outputs: the server go_binary, stamped with `commit`, the web app (a
bun_build), the `dispatch` command's bundle and the corpus and fixtures, with COMMIT holding
`commit`. Its parts are the targets every other test of this tree reads, so the cache keeps each.

dispatch_builds_repository: the repository whose targets are the earlier builds the two-build
tests read, each a dispatch_build of the commit `dispatch-build-prepare.sh resolve <build>` prints
in this checkout, with every refusal that command makes: previous (the newest legion-envoy-v*
release in the history of the merge base of HEAD and origin/main, or the commit
TWO_BUILDS_PREVIOUS names), first_rollout, base, retry_rollback and rank_first (the pins of
dispatch-build-pins.txt). It reads TWO_BUILDS_PREVIOUS from Bazel's client environment and the
checkout's history and release tags (CI's legs fetch both first, .github/scripts/fetch-main-history.sh),
so Bazel resolves the commits again when the variable, the pins, either script, HEAD, origin/main
or the release tags change. A commit that resolves the same keeps every key, so a test of an
earlier build reruns only when that build's commit moves.
"""

_REMOTE = "https://github.com/cybermonklabs/legion.git"

_BUILD_COMMAND = """
set -euo pipefail
bun=$(readlink -f "$1")
build=$PWD/$2
remote=$3
commit=$4
output=$PWD/$5
mode=$6
go=${7:+$(readlink -f "$7")}
work=$(mktemp -d "$PWD/dispatch-build.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
flags=()
if [ "$mode" = web-only ]; then
  flags+=(--web-only)
else
  ln -s "$go" "$work/bin/go"
  export GOROOT="${go%/bin/go}"
fi
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$remote" "$commit"
PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" BUN_INSTALL_CACHE_DIR="$work/bun-cache" \\
  GOPATH="$work/go" GOMODCACHE="$work/go/pkg/mod" GOCACHE="$work/go-cache" GOFLAGS=-modcacherw GOENV=off \\
  DO_NOT_TRACK=1 NO_COLOR=1 "$build" --commit "$commit" ${flags[@]+"${flags[@]}"} --repo "$work/repo" --out "$work/out" >&2
mkdir -p "$output"
if [ "$mode" = web-only ]; then
  cp -R "$work/out/web" "$work/out/COMMIT" "$output/"
else
  cp -R "$work/out/." "$output/"
fi
"""

def _dispatch_build_impl(ctx):
    if len(ctx.attr.commit) != 40:
        fail("%s: commit must be a full 40-character sha, not %r" % (ctx.label, ctx.attr.commit))
    output = ctx.actions.declare_directory(ctx.label.name)
    arguments = [
        ctx.file._bun.path,
        ctx.file._build_script.path,
        ctx.attr.remote,
        ctx.attr.commit,
        output.path,
        "web-only" if ctx.attr.web_only else "full",
    ]
    inputs = [ctx.file._bun, ctx.file._build_script]
    transitive = []
    if not ctx.attr.web_only:
        sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
        arguments.append(sdk.go.path)
        inputs += [sdk.go, sdk.root_file, sdk.package_list]
        transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]
    identity = ctx.var.get("legion_dispatch_build_tools", "")
    ctx.actions.run_shell(
        command = _BUILD_COMMAND,
        arguments = arguments,
        inputs = depset(inputs, transitive = transitive),
        outputs = [output],
        env = {
            "LEGION_DISPATCH_BUILD_TOOLS": identity,
            "PATH": "/usr/bin:/bin",
        },
        execution_requirements = dispatch_build_requirements(identity),
        mnemonic = "DispatchBuild",
        progress_message = "Building %s %s for %%{label}" % ("the web app of" if ctx.attr.web_only else "Dispatch at", ctx.attr.commit),
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

def dispatch_build_requirements(identity):
    """The execution requirements of a dispatch_build action whose host-tool identity is identity:
    it reads the network, and with no identity it is never cached. A developer or a CI job without a
    remote cache has no identity; running the build is safe, but reusing it across a change to its
    undeclared host tools is not."""
    requirements = {"requires-network": "1"}
    if not identity:
        requirements["no-cache"] = "1"
    return requirements

dispatch_build = rule(
    implementation = _dispatch_build_impl,
    attrs = {
        "commit": attr.string(mandatory = True, doc = "The full sha of the commit to build."),
        "remote": attr.string(default = _REMOTE, doc = "The public repository the action fetches the commit from."),
        "web_only": attr.bool(doc = "Build the web app alone: web/ and COMMIT (build-dispatch-build.sh --web-only)."),
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "One commit's Dispatch build, the directory build-dispatch-build.sh writes, or its web app alone.",
)

def _dispatch_build_refused_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = 'printf "%s\\n" "$1" >&2; exit 1',
        arguments = [ctx.attr.reason],
        outputs = [output],
        mnemonic = "DispatchBuildRefused",
        progress_message = "Refusing the build of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_build_refused = rule(
    implementation = _dispatch_build_refused_impl,
    attrs = {"reason": attr.string(mandatory = True, doc = "Why the build's commit did not resolve.")},
    doc = "A build whose commit did not resolve: building it fails, printing the reason.",
)

_TREE_COMMAND = """
set -euo pipefail
output=$1
server=$2
web=$3
cli=$4
commit=$5
prefix=$6
shift 6
mkdir -p "$output/web"
cp "$server" "$output/envoy-dispatch"
cp -RL "$web/." "$output/web/"
cp "$cli/dispatch.js" "$output/dispatch.js"
for file in "$@"; do
  relative=${file#"$prefix"}
  [ "$relative" != "$file" ] || { echo "dispatch_tree_build: $file is not under $prefix" >&2; exit 1; }
  mkdir -p "$output/$(dirname "$relative")"
  cp "$file" "$output/$relative"
done
printf '%s\\n' "$commit" > "$output/COMMIT"
"""

# Where build-dispatch-build.sh copies the corpus and fixtures from: each lands at its path below
# this directory (pmdoc/testdata/corpus/, pmdoc/schema/blocks.json, text/testdata/).
_DISPATCH_DIR = "packages/envoy/internal/dispatch/"

def _dispatch_tree_build_impl(ctx):
    if len(ctx.attr.commit) != 40:
        fail("%s: commit must be 40 hex digits, not %r" % (ctx.label, ctx.attr.commit))
    output = ctx.actions.declare_directory(ctx.label.name)
    files = ctx.files.dispatch_files
    for file in files:
        if not file.is_source or not file.path.startswith(_DISPATCH_DIR):
            fail("%s: %s is no source file under %s" % (ctx.label, file.short_path, _DISPATCH_DIR))
    args = ctx.actions.args()
    args.add(output.path)
    args.add(ctx.executable.server)
    args.add(ctx.file.web.path)
    args.add(ctx.file.cli.path)
    args.add(ctx.attr.commit)
    args.add(_DISPATCH_DIR)
    args.add_all(files)
    ctx.actions.run_shell(
        command = _TREE_COMMAND,
        arguments = [args],
        inputs = [ctx.executable.server, ctx.file.web, ctx.file.cli] + files,
        outputs = [output],
        mnemonic = "DispatchTreeBuild",
        progress_message = "Laying out this tree's Dispatch build for %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_tree_build = rule(
    implementation = _dispatch_tree_build_impl,
    attrs = {
        "cli": attr.label(mandatory = True, allow_single_file = True, doc = "A directory holding dispatch.js, the `dispatch` command's bundle."),
        "commit": attr.string(mandatory = True, doc = "The 40 hex digits the server is stamped with, which COMMIT holds."),
        "dispatch_files": attr.label_list(allow_files = True, mandatory = True, doc = "The corpus and fixtures, each a source file below packages/envoy/internal/dispatch/, laid out at its path below it."),
        "server": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The envoy-dispatch go_binary, stamped with commit."),
        "web": attr.label(mandatory = True, allow_single_file = True, doc = "The web app's directory (web/dist)."),
    },
    doc = "This tree's Dispatch build, laid out as build-dispatch-build.sh lays out a commit's.",
)

# Each build the repository resolves, by the name its target takes.
_EARLIER_BUILDS = {
    "base": "base",
    "first-rollout": "first_rollout",
    "previous": "previous",
    "rank-first": "rank_first",
    "retry-rollback": "retry_rollback",
}

def _watch_git(rctx, workspace):
    """Watches what `git merge-base HEAD origin/main` and the release tags read, so a local output
    base resolves the builds again after a commit, a checkout, a fetch or a new tag."""
    result = rctx.execute(["git", "-C", workspace, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir"], timeout = 60)
    if result.return_code != 0:
        return
    git_dir, common = result.stdout.strip().split("\n")
    rctx.watch(git_dir + "/HEAD")
    head = rctx.execute(["git", "-C", workspace, "symbolic-ref", "-q", "HEAD"], timeout = 60)
    if head.return_code == 0:
        rctx.watch(common + "/" + head.stdout.strip())
    rctx.watch(common + "/packed-refs")
    rctx.watch(common + "/refs/remotes/origin/main")

    # A fetched tag is a new file below refs/tags (a nested name, such as release/x, a directory),
    # which watch of the directory does not see: watch_tree does.
    tags = rctx.path(common + "/refs/tags")
    if tags.exists:
        rctx.watch_tree(tags)
    else:
        rctx.watch(tags)

def _dispatch_builds_repository_impl(rctx):
    prepare = rctx.path(rctx.attr._prepare)
    rctx.watch(prepare)
    rctx.watch(rctx.path(rctx.attr._build_script))
    rctx.watch(rctx.path(rctx.attr._pins))
    workspace = str(rctx.path(rctx.attr._workspace).dirname)
    previous = rctx.getenv("TWO_BUILDS_PREVIOUS", "")
    _watch_git(rctx, workspace)
    lines = ['load("@@//packages/envoy/scripts:builds.bzl", "dispatch_build", "dispatch_build_refused")', ""]
    for build, name in sorted(_EARLIER_BUILDS.items()):
        result = rctx.execute(
            ["bash", str(prepare), "resolve", build],
            working_directory = workspace,
            environment = {"TWO_BUILDS_PREVIOUS": previous},
            timeout = 300,
        )
        commit = result.stdout.strip()
        if result.return_code == 0 and len(commit) == 40:
            lines.append('dispatch_build(name = "%s", commit = "%s", testonly = True, visibility = ["//visibility:public"])' % (name, commit))
        else:
            reason = "dispatch-build-prepare.sh resolve %s refused, so no %s build exists (exit %d): %s" % (build, build, result.return_code, (result.stderr + result.stdout).strip())
            lines.append('dispatch_build_refused(name = %s, reason = %s, testonly = True, visibility = ["//visibility:public"])' % (repr(name), repr(reason)))
    rctx.file("BUILD.bazel", "\n".join(lines) + "\n", executable = False)

dispatch_builds_repository = repository_rule(
    implementation = _dispatch_builds_repository_impl,
    attrs = {
        "_build_script": attr.label(default = "//packages/envoy/scripts:build-dispatch-build.sh", allow_single_file = True),
        "_pins": attr.label(default = "//packages/envoy/scripts:dispatch-build-pins.txt", allow_single_file = True),
        "_prepare": attr.label(default = "//packages/envoy/scripts:dispatch-build-prepare.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The earlier Dispatch builds of the two-build tests, each a dispatch_build of the commit dispatch-build-prepare.sh resolves.",
)
