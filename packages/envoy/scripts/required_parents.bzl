"""Required-parent accounting for explicitly selected Envoy proof owners."""

_PACKAGES = [
    "packages/envoy/internal/dispatch/api",
    "packages/envoy/internal/dispatch/store/storetest/issuelistseed",
    "packages/envoy/loadtest",
    "packages/envoy/scripts",
]

def _quote(value):
    return "'" + value.replace("'", "'\\''") + "'"

def _runfile(ctx, file):
    return "\"${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}\"/" + _quote(ctx.workspace_name + "/" + file.short_path)

def _go_name(name):
    return name != "TestMain" and any([name.startswith(prefix) for prefix in ["Test", "Fuzz", "Example"]]) and all([character in "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_" for character in name.elems()])

def _required_parents_check_impl(ctx):
    parents = ctx.attr.parents
    if not parents or len({parent: True for parent in parents}) != len(parents):
        fail("%s: parents must be a nonempty unique list of exact top-level Go names" % ctx.label)
    for parent in parents:
        if not _go_name(parent):
            fail("%s: %r is not an exact top-level Go test name" % (ctx.label, parent))
    declaration = ctx.actions.declare_file(ctx.label.name + ".parents.json")
    ctx.actions.write(output = declaration, content = json.encode(parents) + "\n")
    launcher = ctx.actions.declare_file(ctx.label.name + ".sh")
    ctx.actions.write(
        output = launcher,
        content = "#!/usr/bin/env bash\nexec " + _runfile(ctx, ctx.executable._check) + " --required-parents " + _runfile(ctx, declaration) + " -- \"$@\"\n",
        is_executable = True,
    )
    return [DefaultInfo(
        executable = launcher,
        files = depset([launcher]),
        runfiles = ctx.runfiles(files = [declaration, ctx.executable._check]).merge(ctx.attr._check[DefaultInfo].default_runfiles),
    )]

_required_parents_check = rule(
    implementation = _required_parents_check_impl,
    executable = True,
    attrs = {
        "parents": attr.string_list(mandatory = True),
        "_check": attr.label(
            default = "//packages/envoy/scripts:database_skips_check",
            executable = True,
            cfg = "target",
        ),
    },
)

def required_parents_check(name, parents, **kwargs):
    """Declare a postcheck requiring each exact parent and every started descendant to finish."""
    if native.package_name() not in _PACKAGES:
        fail("%s: required_parents_check is limited to the Envoy proof owner packages" % native.package_name())
    _required_parents_check(name = name, parents = parents, **kwargs)
