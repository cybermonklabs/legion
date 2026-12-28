"""Scratch, never merged (INFRA-9656): a queue of small build steps, and a gate that lets the large ones come after it."""

def _none(_os, _inputs_size):
    return {"cpu": 0, "memory": 0}

def _small(_os, _inputs_size):
    return {"cpu": 1, "memory": 250}

def _middle(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

_COMPILE = """
set -euo pipefail
go=$(readlink -f "$1")
out=$PWD/$2
work=$(mktemp -d "$PWD/small.XXXXXX")
trap 'chmod -R u+w -- "$work"; rm -rf -- "$work"' EXIT
export HOME="$work" TMPDIR="$work" GOROOT="${go%/bin/go}" GOCACHE="$work/cache" GOPATH="$work/path"
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-p=1 CGO_ENABLED=0 GOMAXPROCS=1
cd "$work"
from=$EPOCHREALTIME
"$go" build encoding/json
to=$EPOCHREALTIME
{ echo "$from $to"; times; } > "$out"
"""

def _steps_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    outputs = []
    for number in range(ctx.attr.count):
        output = ctx.actions.declare_file("%s/%d" % (ctx.label.name, number))
        ctx.actions.run_shell(
            command = _COMPILE,
            arguments = [sdk.go.path, output.path],
            inputs = depset([ctx.file.salt, sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
            outputs = [output],
            env = {"PATH": "/usr/bin:/bin"},
            execution_requirements = {"no-sandbox": "1", "no-cache": "1"},
            mnemonic = "QueuedCompile",
            progress_message = "Queued compile %d of %%{label}" % number,
            resource_set = _middle if ctx.attr.middle else _small,
        )
        outputs.append(output)
    return [DefaultInfo(files = depset(outputs))]

queued_compiles = rule(
    implementation = _steps_impl,
    attrs = {
        "count": attr.int(mandatory = True),
        "middle": attr.bool(doc = "Reserve 1,500 MB, as a ShellCheck step does, in place of Bazel's default of 250."),
        "salt": attr.label(allow_single_file = True, mandatory = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _gate_impl(ctx):
    output = ctx.actions.declare_file(ctx.label.name + ".txt")
    ctx.actions.run_shell(
        command = "sleep 8; cp -- \"$1\" \"$2\"",
        arguments = [ctx.file.salt.path, output.path],
        inputs = [ctx.file.salt],
        outputs = [output],
        execution_requirements = {"no-sandbox": "1", "no-cache": "1"},
        mnemonic = "Gate",
        progress_message = "Gate %{label}",
        resource_set = _none,
    )
    return [DefaultInfo(files = depset([output]))]

gate = rule(
    implementation = _gate_impl,
    attrs = {"salt": attr.label(allow_single_file = True, mandatory = True)},
)
