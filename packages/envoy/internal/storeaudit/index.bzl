"""The store audit's one cached exact-source semantic analysis prerequisite."""

_RUN = """set -eu
go=$(readlink -f "$1")
emitter=$(readlink -f "$2")
tree=$PWD/$3
proxy=$PWD/$4
out=$PWD/$5
work=$(mktemp -d "$PWD/store-site-index.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null || true; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp"
cp -RL -- "$tree" "$work/src"
chmod -R u+w -- "$work/src"
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOTOOLCHAIN=local GOFLAGS='-mod=readonly -modcacherw' CGO_ENABLED=0 \\
  HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache" \\
  GOWORK="$work/src/go.work" PATH="${go%/go}:/usr/bin:/bin" GOMAXPROCS=2 GOGC=50
"$emitter" --root "$work/src/packages/envoy" --register internal/storesites/sites.json --out "$out"
"""

def _resources(_os, _inputs):
    return {"cpu": 2, "memory": 3300}


def _semantic_index_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [sdk.go.path, ctx.executable.emitter.path, ctx.file.sources.path, ctx.file._proxy.path, output.path],
        inputs = depset(
            [ctx.file.sources, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable.emitter],
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _resources,
        mnemonic = "StoreSiteIndex",
        progress_message = "Deriving exact-source store attribution for %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]


semantic_index = rule(
    implementation = _semantic_index_impl,
    attrs = {
        "emitter": attr.label(mandatory = True, executable = True, cfg = "exec"),
        "sources": attr.label(mandatory = True, allow_single_file = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
