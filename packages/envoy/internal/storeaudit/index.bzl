"""The store audit's one cached exact-source semantic analysis prerequisite."""

_RUN = """set -eu
go=$(readlink -f "$1")
tree=$PWD/$2
proxy=$PWD/$3
out=$PWD/$4
work=$(mktemp -d "$PWD/store-site-index.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null || true; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp"
cp -RL -- "$tree" "$work/src"
chmod -R u+w -- "$work/src"
export GOROOT="${go%/bin/go}" GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= GONOPROXY= GOPRIVATE= \\
  GOINSECURE= GOENV=off GOTOOLCHAIN=local GOFLAGS='-mod=readonly -modcacherw' CGO_ENABLED=0 \\
  HOME="$work/home" TMPDIR="$work/tmp" GOPATH="$work/path" GOMODCACHE="$work/modcache" GOCACHE="$work/cache" \\
  GOWORK="$work/src/go.work" PATH="${go%/go}:/usr/bin:/bin" GOMAXPROCS=2 GOGC=50
cd "$work/src/packages/envoy"
"$go" run -p=2 -tags= ./internal/storeaudit/indexgen "$out"
"""

def _resources(_os, _inputs):
    return {"cpu": 2, "memory": 3300}


def _semantic_index_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [sdk.go.path, ctx.file.sources.path, ctx.file._proxy.path, output.path],
        inputs = depset(
            [ctx.file.sources, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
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
        "sources": attr.label(mandatory = True, allow_single_file = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
