"""The build cache of the go command with which the tests of the Go plug-in begin.

The plug-in builds each test binary on a changed Go runtime, so the standard library is compiled for that a second time. A test
run in Bazel begins with an empty build cache, and here each shard would compile both. The repository's go_stdlib tools hold
only the library as it is, and serve it through GOCACHEPROG, which the plug-in's tests use themselves.
"""

def _impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    programs = [ctx.attr.gotests, ctx.attr.rewrite]
    ctx.actions.run(
        executable = ctx.executable._script,
        arguments = [ctx.file._go.path, ctx.executable.gotests.path, ctx.executable.rewrite.path, out.path],
        inputs = depset([ctx.file._go], transitive = [p[DefaultInfo].default_runfiles.files for p in programs + [ctx.attr._go]]),
        tools = [p[DefaultInfo].files_to_run for p in programs],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": ""},
        mnemonic = "GoBuildCache",
        progress_message = "Compiling the standard library for the tests of the Go plug-in",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

build_cache = rule(
    implementation = _impl,
    doc = "A GOCACHE that holds the standard library as it is and on the plug-in's runtime.",
    attrs = {
        "gotests": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The plug-in."),
        "rewrite": attr.label(mandatory = True, executable = True, cfg = "target", doc = "The program that changes the runtime."),
        "_go": attr.label(default = "//bazel/tools:go", allow_single_file = True, doc = "The go command, whose runfiles are its SDK."),
        "_script": attr.label(default = ":build_cache.sh", allow_single_file = True, executable = True, cfg = "exec"),
    },
)
