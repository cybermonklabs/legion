"""models_go_binaries: the Go test binaries a model's checks run, written by `models build-go`.

The action copies the srcs (the files the models command reads for the model: the manifest, each
file it names, the workspace's module files) into a scratch root at their workspace paths and runs
`models build-go --out <dir> <model>` there with the Go SDK rules_go selects for go.work and the
module tree of @go_module_proxy as go's only module source, in the sandbox with the network denied.
build-go writes, with go test -c and -trimpath, each Go test entry's test binary, its fuzz build
and the test binary of each of the model's Go faults, built in the fault's patched tree
(tools/models/internal/runner/build.go, GoBinary names the layout). The output is that directory. A
leg's target holds it and names it in MODELS_GO_BINARIES, and `models run` then runs those binaries
in place of go test, so the leg compiles and links no Go program.
"""

_SCRIPT = """\
set -euo pipefail
models=$PWD/$1
go=$PWD/$2
proxy=$PWD/$3
out=$PWD/$4
model=$5
shift 5
work=$(mktemp -d "${TMPDIR:-/tmp}/models-go-binaries.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$work/root" "$work/cache" "$work/modcache" "$work/path" "$work/home" "$work/tmp"
cp --parents -t "$work/root" "$@"
cd "$work/root"
goroot=${go%/bin/go}
export PATH="$goroot/bin:/usr/bin:/bin" GOROOT="$goroot" GOPROXY="file://$proxy" GOSUMDB=off \\
  GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local \\
  GOFLAGS=-modcacherw GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" \\
  HOME="$work/home" TMPDIR="$work/tmp"
if ! "$models" build-go --out "$out" "$model" > "$work/build.log" 2>&1; then
  cat "$work/build.log" >&2
  exit 1
fi
"""

def _models_go_binaries_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_directory(ctx.label.name)
    models = ctx.attr._models[DefaultInfo].files_to_run
    args = ctx.actions.args()
    args.add(models.executable)
    args.add(sdk.go)
    args.add(ctx.file._proxy.path)
    args.add(out.path)
    args.add(ctx.attr.model)
    for src in ctx.files.srcs:
        if not src.is_source:
            fail("models_go_binaries %s: %s is no source file; the models command reads the checkout's files" % (ctx.label, src.short_path))
        args.add(src.path)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [models],
        outputs = [out],
        mnemonic = "ModelsGoBinaries",
        progress_message = "Building the Go test binaries of model %s for %%{label}" % ctx.attr.model,
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

models_go_binaries = rule(
    implementation = _models_go_binaries_impl,
    attrs = {
        "model": attr.string(mandatory = True, doc = "The model's id in tests/models/manifest.json."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file the models command reads for the model, at its workspace path: the manifest, each file it names, the module files and .github/ci-tools.yaml, by which it finds the root."),
        "_models": attr.label(default = Label("//tools/models/cmd/models"), executable = True, cfg = "exec", doc = "The models command."),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The module tree go reads its modules from, as the go tool of bazel/tools/defs.bzl does."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The Go test binaries of a model's checks, as `models build-go --out <dir> <model>` writes them, in one directory.",
)
