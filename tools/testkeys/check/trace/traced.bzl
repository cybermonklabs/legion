"""traced_binary: one Go binary built against the Go SDK that goroot-trace.patch patches.

MODULE.bazel declares that SDK beside the one go.work selects: a second `go_sdk.from_file` of the
same workspace file, named TRACED_SDK, with goroot-trace.patch over its source. It is registered
after the plain SDK, so it is the toolchain of no other target; this rule's transition selects it
by name for its binary and everything under it, the standard library among it, which is where the
patch's trace calls are. Everything else in the build keeps the plain SDK.
"""

_SDK_NAME = "@rules_go//go/toolchain:sdk_name"

TRACED_SDK = "go_sdk_testkeys_trace"

def _traced_sdk_impl(_settings, _attr):
    return {_SDK_NAME: TRACED_SDK}

_traced_sdk = transition(
    implementation = _traced_sdk_impl,
    inputs = [],
    outputs = [_SDK_NAME],
)

def _traced_binary_impl(ctx):
    binary = ctx.attr.binary[DefaultInfo].files_to_run.executable
    if binary == None:
        fail("%s: %s builds no executable" % (ctx.label, ctx.attr.binary.label))

    # The link gives this binary a path of its own under the runfiles root, where the wrapped
    # target's own path holds no configuration and would be the plain binary's path.
    traced = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.symlink(output = traced, target_file = binary, is_executable = True)
    return [DefaultInfo(files = depset([traced]), runfiles = ctx.runfiles(files = [traced]))]

traced_binary = rule(
    implementation = _traced_binary_impl,
    attrs = {
        "binary": attr.label(
            mandatory = True,
            doc = "The go_binary to build against the patched SDK.",
        ),
        "_allowlist_function_transition": attr.label(
            default = "@bazel_tools//tools/allowlists/function_transition_allowlist",
        ),
    },
    cfg = _traced_sdk,
    doc = "The go_binary `binary` and its standard library, built against the Go SDK that " +
          "goroot-trace.patch patches. Its runfiles hold that binary alone.",
)
