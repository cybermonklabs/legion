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
            ctx.attr.source,
            ctx.attr.source_sha256,
            ctx.attr.release,
            ctx.attr.release_sha256,
        ],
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
        "release": attr.string(mandatory = True),
        "release_sha256": attr.string(mandatory = True),
        "source": attr.string(mandatory = True),
        "source_sha256": attr.string(mandatory = True),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh"), allow_single_file = True),
        "_git": attr.label(default = Label("//bazel/tools:git"), allow_single_file = True, cfg = "exec"),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh"), allow_single_file = True),
        "_script": attr.label(default = Label(":history-fixture.sh"), allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)
