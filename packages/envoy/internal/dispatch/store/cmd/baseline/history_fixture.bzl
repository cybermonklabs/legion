"""Load pinned proof inputs, then build each historical driver without network access."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

def _baseline_history_repository_impl(rctx):
    arch = rctx.os.arch
    if rctx.os.name != "linux" or arch not in ("amd64", "x86_64", "aarch64", "arm64"):
        fail("baseline history loading needs Linux on x86_64 or aarch64, got %s %s" % (rctx.os.name, arch))
    git = rctx.path(rctx.attr._git_arm64 if arch in ("aarch64", "arm64") else rctx.attr._git_amd64)
    sdk = rctx.path(rctx.attr._sdk_root).dirname
    rctx.watch(rctx.path(rctx.attr._git_lock))
    pins = json.decode(rctx.read(rctx.attr.pins))
    environment = {key: None for key in rctx.os.environ if key.startswith("GIT_")}
    environment.update({"BASH_ENV": None, "LC_ALL": "C", "PATH": "/usr/bin:/bin", "TAR_OPTIONS": None})
    result = rctx.execute([
        "bash",
        rctx.path(rctx.attr._fetch),
        git,
        sdk.get_child("bin", "go"),
        rctx.path(rctx.attr._downloader),
        rctx.path(rctx.attr._pinned),
        rctx.path("."),
        pins["main"],
        str(pins["depth"]),
    ] + ["%s=%s" % (pin["commit"], pin["sha256"]) for pin in [pins["release"]] + pins["sources"]], environment = environment, quiet = False)
    if result.return_code:
        fail("baseline history loading: %s%s" % (result.stdout, result.stderr))
    rctx.file("BUILD.bazel", """\
load("@@//packages/envoy/internal/dispatch/store/cmd/baseline:history_fixture.bzl", "baseline_history")

baseline_history(
    name = "fixture",
    proxy = glob(["goproxy/**"], allow_empty = False),
    release = %r,
    repo = "repo.tar",
    sources = %r,
    visibility = ["//visibility:public"],
)
""" % (pins["release"]["commit"], [pin["commit"] for pin in pins["sources"]]), executable = False)
    return rctx.repo_metadata(reproducible = True)

baseline_history_repository = repository_rule(
    implementation = _baseline_history_repository_impl,
    attrs = {
        "pins": attr.label(mandatory = True, allow_single_file = [".json"]),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_fetch": attr.label(default = Label(":history-fixture.sh"), allow_single_file = True),
        "_git_amd64": attr.label(default = Label("@alpine_tools_linux_amd64//:bin/git"), allow_single_file = True),
        "_git_arm64": attr.label(default = Label("@alpine_tools_linux_arm64//:bin/git"), allow_single_file = True),
        "_git_lock": attr.label(default = Label("//bazel/tools:alpine-tools.lock.json"), allow_single_file = True),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
        "_sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True),
    },
)

_BUILD = """\
set -euo pipefail
git=$PWD/$1 tar=$PWD/$2 go=$PWD/$3 goroot=$PWD/$4 archive=$PWD/$5 out=$PWD/$6
source_main=$PWD/$7 release_main=$PWD/$8 release=$9
shift 9
work=$(mktemp -d)
trap 'chmod -R u+w -- "$work" && rm -rf -- "$work"' EXIT
mkdir -p "$out" "$work/home"
"$tar" -xf "$archive" -C "$work"
cp -- "$archive" "$out/repo.tar"

export HOME="$work/home" GOROOT="$goroot" GOCACHE="$work/cache" GOMODCACHE="$work/mod" \\
  GOPATH="$work/path" GOENV=off GOFLAGS=-modcacherw GOWORK=off GOTOOLCHAIN=local \\
  GOSUMDB=off GOPROXY="file://${archive%/*}/goproxy"
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"
driver=cmd/baselinedriver
build() (
  local kind=$1 commit=$2 main=$3 tree="$work/$1-$2"
  mkdir -p "$tree"
  local trees=(packages/envoy)
  if "$git" -C "$work/repo" grep -q -F -e "=> ../../dispatch/internal" "$commit" -- packages/envoy/go.mod; then trees+=(dispatch/internal); fi
  "$git" -C "$work/repo" --attr-source="$commit" -c tar.umask=0002 archive --worktree-attributes --format=tar "$commit" -- "${trees[@]}" |
    "$tar" -xf - -C "$tree"
  cd "$tree/packages/envoy"
  mkdir -p "$driver"
  cp -- "$main" "$driver/main.go"
  "$go" build -trimpath -tags "commit_$commit" -o "$out/$kind-driver-$commit" "./$driver"
)
build release "$release" "$release_main"
for source in "$@"; do
  build source "$source" "$source_main"
done
"""

def _baseline_history_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    fixture = ctx.actions.declare_directory(ctx.label.name)
    git = ctx.attr._git[DefaultInfo]
    ctx.actions.run_shell(
        command = _BUILD,
        arguments = [
            ctx.file._git.path,
            ctx.file._tar.path,
            sdk.go.path,
            sdk.root_file.dirname,
            ctx.file.repo.path,
            fixture.path,
            ctx.file._source_driver.path,
            ctx.file._release_driver.path,
            ctx.attr.release,
        ] + ctx.attr.sources,
        inputs = depset(
            ctx.files.proxy + [ctx.file.repo, ctx.file._git, ctx.file._tar, ctx.file._source_driver, ctx.file._release_driver, sdk.root_file, sdk.package_list],
            transitive = [git.default_runfiles.files, ctx.attr._tar[DefaultInfo].default_runfiles.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go],
        outputs = [fixture],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "BaselineHistory",
        progress_message = "Building the historical baseline proof drivers for %{label}",
    )
    return [DefaultInfo(files = depset([fixture]), runfiles = ctx.runfiles([fixture]))]

baseline_history = rule(
    implementation = _baseline_history_impl,
    attrs = {
        "proxy": attr.label_list(allow_files = True, mandatory = True),
        "release": attr.string(mandatory = True),
        "repo": attr.label(allow_single_file = [".tar"], mandatory = True),
        "sources": attr.string_list(mandatory = True, allow_empty = False),
        "_git": attr.label(default = Label("//bazel/tools:git"), allow_single_file = True, cfg = "exec"),
        "_release_driver": attr.label(default = Label(":release-driver.go.txt"), allow_single_file = True),
        "_source_driver": attr.label(default = Label(":source-driver.go.txt"), allow_single_file = True),
        "_tar": attr.label(default = Label("@tar//:tar"), allow_single_file = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
