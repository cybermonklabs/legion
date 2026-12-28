"""pmdoc's test binary at the head and at the change base, built by cached actions for
gen/differential.sh, which compares pmdoc's reading at the two (//:differential of this package).

The script's own build of a revision (build() in differential.sh) runs the host go, `go test -c` of
the pmdoc package with GOWORK=off, in a checkout. Here each side is that build made by an action:
the rules_go SDK's go, offline, from declared files alone (differential-build.sh), so the test runs
no go and reads no checkout, and Bazel keeps each binary until its own inputs change.

pmdoc_differential_head builds the head: srcs, the go_srcs of pmdoc's test (its sources and those of
every package of the Envoy module it imports) and the module's go.mod and go.sum, with the
repository-loading proxy of that go.mod and go.sum. The build fails if a source package lies
outside the paths declared by pmdoc_base in MODULE.bazel. The next change base must hold every
package the test imports.

pmdoc_differential_base builds the base, as differential.sh builds one: the files pmdoc_base holds
(bazel/change_base.bzl, archive = True: the packages pmdoc's test imports, and go.mod and go.sum,
at LEGION_BASE_SHA, as files.tar), with the head's reading (differential_test.go) in place of the
base's and no judgment (differential_gate_test.go). It reads the base's Go module proxy, which
aliases the head's proxy when both pin files match byte for byte.
Its output is a directory: `state`, pmdoc_base's state (base, none or unset), and under base
`pmdoc.test`. Under none or unset the repositories hold no files, so nothing is built and the proxy
is not read. The key of each holds the bytes it builds from and no commit id, so a base whose files
are the same reuses the build.
"""

_MODULE = "packages/envoy/"

def _pmdoc_comparison_proxy_impl(rctx):
    state = rctx.path(rctx.attr.base_state)
    proxy = "@pmdoc_base_proxy//:proxy"
    if rctx.read(state).strip() == "base":
        base_module = state.dirname.get_child("files").get_child(_MODULE.rstrip("/"))
        if all([rctx.read(base_module.get_child(pin.name)) == rctx.read(pin) for pin in rctx.attr.head_pins]):
            proxy = "@pmdoc_head_proxy//:proxy"

    # Only the chosen repository should be loaded, since loading it acquires the proxy archive.
    rctx.file("BUILD.bazel", """\
alias(
    name = "proxy",
    actual = {proxy},
    visibility = ["//visibility:public"],
)
""".format(proxy = repr(str(Label(proxy)))), executable = False)
    return rctx.repo_metadata(reproducible = True)

pmdoc_comparison_proxy = repository_rule(
    implementation = _pmdoc_comparison_proxy_impl,
    attrs = {
        "base_state": attr.label(mandatory = True, allow_single_file = True),
        "head_pins": attr.label_list(mandatory = True, allow_empty = False, allow_files = True),
    },
)

def _repository_path(file):
    """file's path from the root of its own repository."""
    root = file.owner.workspace_root
    return file.path[len(root) + 1:] if root else file.short_path

def _base_parts(base):
    """The state file of a change_base's :base target, and its other files by their paths.

    The paths are those from the repository's root: paths, files.tar, files/<p>."""
    state = base[DefaultInfo].files.to_list()
    if len(state) != 1:
        fail("%s is no change_base :base: it holds %d files, not its one state file" % (base.label, len(state)))
    files = {_repository_path(file): file for file in base[DefaultInfo].default_runfiles.files.to_list()}
    if "paths" not in files:
        fail("%s is no change_base :base: its runfiles hold no paths file" % base.label)
    return state[0], files

def _sdk_inputs(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    return sdk.go, depset([sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])

def _build_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1100}

def _run(ctx, output, arguments, inputs, mnemonic):
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = arguments,
        inputs = inputs,
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = mnemonic,
        progress_message = "Building pmdoc's test binary for %{label}",
        resource_set = _build_resources,
    )

_BUILD_SCRIPT = attr.label(
    default = Label("//packages/envoy/internal/dispatch/pmdoc/gen:differential-build.sh"),
    executable = True,
    cfg = "exec",
    allow_single_file = True,
)

def _pmdoc_differential_head_impl(ctx):
    lines = []
    for file in ctx.files.srcs:
        if not file.short_path.startswith(_MODULE):
            fail("%s: %s is no file of the envoy module, %s" % (ctx.label, file.short_path, _MODULE))
        lines.append("%s\t%s\n" % (file.path, file.short_path[len(_MODULE):]))
    _, base = _base_parts(ctx.attr.base)
    go, sdk = _sdk_inputs(ctx)

    manifest = ctx.actions.declare_file(ctx.label.name + ".manifest")
    ctx.actions.write(manifest, "".join(lines))
    output = ctx.actions.declare_file(ctx.label.name)
    _run(
        ctx,
        output,
        ["head", go.path, ctx.file.proxy.path, manifest.path, output.path, base["paths"].path],
        depset([manifest, ctx.file.proxy, base["paths"]] + ctx.files.srcs, transitive = [sdk]),
        "PmdocDifferentialHead",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles([output]))]

pmdoc_differential_head = rule(
    implementation = _pmdoc_differential_head_impl,
    attrs = {
        "base": attr.label(mandatory = True, doc = "The change_base :base the next base is read from, whose paths each package of srcs must lie below."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "The verified proxy for the head's go.mod and go.sum."),
        "srcs": attr.label_list(mandatory = True, allow_files = True, doc = "The envoy module's go.mod and go.sum and the go_srcs of pmdoc's test."),
        "_build": _BUILD_SCRIPT,
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "pmdoc's test binary built from the head's declared files, offline (differential-build.sh).",
)

def _pmdoc_differential_base_impl(ctx):
    state, files = _base_parts(ctx.attr.base)
    archive = files.get("files.tar")
    go, sdk = _sdk_inputs(ctx)
    output = ctx.actions.declare_directory(ctx.label.name)
    arguments = ["base", go.path, "-", "-", output.path, state.path, ctx.file.reading.path]
    inputs = [state, ctx.file.reading]
    if archive:
        arguments[2] = ctx.file.proxy.path
        arguments[3] = archive.path
        inputs += [ctx.file.proxy, archive]
    _run(ctx, output, arguments, depset(inputs, transitive = [sdk]), "PmdocDifferentialBase")
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles([output]))]

pmdoc_differential_base = rule(
    implementation = _pmdoc_differential_base_impl,
    attrs = {
        "base": attr.label(mandatory = True, doc = "The change_base :base, with archive = True, of the base's packages, go.mod and go.sum."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "The proxy of the base's go.mod and go.sum."),
        "reading": attr.label(mandatory = True, allow_single_file = True, doc = "The head's differential_test.go, which the base builds in place of its own."),
        "_build": _BUILD_SCRIPT,
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The change base's state and, where it has a base, pmdoc's test binary built from the base's files, offline (differential-build.sh).",
)
