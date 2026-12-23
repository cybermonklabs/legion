"""Fetch the baseline proof's pinned Git history and prepare its offline Go module proxy."""

def _baseline_history_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    fixture = ctx.actions.declare_directory(ctx.label.name)
    git = ctx.attr._git[DefaultInfo]
    ctx.actions.run_shell(
        command = "exec /bin/bash \"$@\"",
        arguments = [
            ctx.file._script.path,
            ctx.file._git.path,
            sdk.go.path,
            ctx.file._downloader.path,
            ctx.file._pinned.path,
            fixture.path,
            ctx.attr.main,
            str(ctx.attr.depth),
        ] + ["%s=%s" % (commit, sha256) for commit, sha256 in ctx.attr.pins.items()],
        inputs = depset(
            [ctx.file._script, ctx.file._git, ctx.file._downloader, ctx.file._pinned, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [git.default_runfiles.files, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [fixture],
        env = {"PATH": "/usr/bin:/bin"},
        # This action fetches pinned bytes. The proof test gets only its output, not network access.
        execution_requirements = {"requires-network": "1"},
        mnemonic = "BaselineHistory",
        progress_message = "Fetching the pinned Git history and Go modules for %{label}",
    )
    return [DefaultInfo(files = depset([fixture]), runfiles = ctx.runfiles([fixture]))]

baseline_history = rule(
    implementation = _baseline_history_impl,
    attrs = {
        "depth": attr.int(mandatory = True),
        "main": attr.string(mandatory = True),
        # Each commit the proof builds or reads, with the SHA-256 of its packages/envoy archive.
        "pins": attr.string_dict(mandatory = True, allow_empty = False),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_git": attr.label(default = Label("//bazel/tools:git"), allow_single_file = True, cfg = "exec"),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
        "_script": attr.label(default = Label(":history-fixture.sh"), allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
