"""models_go_cache: a model's Go build cache, made by `models build-go`, as one tar.

The action copies the srcs (the files the models command reads for the model: the manifest, each
file it names, the workspace's module files) into a scratch root at their workspace paths and runs
`models build-go <model>` there with the Go SDK rules_go selects for go.work and the module tree of
@go_module_proxy as go's only module source, in the sandbox with the network denied. build-go
builds every Go program the model's run compiles (its test binaries, fuzz builds and the test
binaries of its Go faults, tools/models/internal/runner/build.go), with -trimpath, so the cache's
entries are those of a run in any directory. The fuzz corpus the fill may leave is removed, so a run
that starts from the cache fuzzes from the corpus it would have had without it. A leg's target
holds the tar and names it in MODELS_GO_CACHE, which tests/models/matrix-leg.sh unpacks into go's
GOCACHE: the leg's go test then compiles nothing this action compiled, and Bazel serves the action
from its cache while its inputs are unchanged.
"""

_SCRIPT = """\
set -euo pipefail
models=$PWD/$1
go=$PWD/$2
proxy=$PWD/$3
out=$PWD/$4
model=$5
shift 5
work=$(mktemp -d "${TMPDIR:-/tmp}/models-go-cache.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir -p "$work/root" "$work/cache" "$work/modcache" "$work/path" "$work/home" "$work/tmp"
cp --parents -t "$work/root" "$@"
cd "$work/root"
goroot=${go%/bin/go}
export PATH="$goroot/bin:/usr/bin:/bin" GOROOT="$goroot" GOPROXY="file://$proxy" GOSUMDB=off \\
  GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK= GOTOOLCHAIN=local \\
  GOFLAGS=-modcacherw GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" \\
  HOME="$work/home" TMPDIR="$work/tmp"
if ! "$models" build-go "$model" > "$work/build.log" 2>&1; then
  cat "$work/build.log" >&2
  exit 1
fi
rm -rf "$work/cache/fuzz"
tar -C "$work/cache" -cf "$out" .
"""

def _models_go_cache_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    models = ctx.attr._models[DefaultInfo].files_to_run
    args = ctx.actions.args()
    args.add(models.executable)
    args.add(sdk.go)
    args.add(ctx.file._proxy.path)
    args.add(out)
    args.add(ctx.attr.model)
    for src in ctx.files.srcs:
        if not src.is_source:
            fail("models_go_cache %s: %s is no source file; the models command reads the checkout's files" % (ctx.label, src.short_path))
        args.add(src.path)
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [models],
        outputs = [out],
        mnemonic = "ModelsGoCache",
        progress_message = "Building the Go programs of model %s for %%{label}" % ctx.attr.model,
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

models_go_cache = rule(
    implementation = _models_go_cache_impl,
    attrs = {
        "model": attr.string(mandatory = True, doc = "The model's id in tests/models/manifest.json."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file the models command reads for the model, at its workspace path: the manifest, each file it names, the module files and .github/ci-tools.yaml, by which it finds the root."),
        "_models": attr.label(default = Label("//tools/models/cmd/models"), executable = True, cfg = "exec", doc = "The models command."),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The module tree go reads its modules from, as the go tool of bazel/tools/defs.bzl does."),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A model's Go build cache, as `models build-go <model>` fills it, in one tar.",
)
