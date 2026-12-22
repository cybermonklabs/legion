"""The operating-limit declarations that must be linked into Dispatch."""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("@rules_go//go:def.bzl", "GoArchive")

_OperatingLimitPaths = provider(
    fields = {"paths": "Repository-relative paths of operating_limits.go files."},
)


def _paths_impl(ctx):
    return [_OperatingLimitPaths(paths = depset(
        direct = ctx.attr.paths,
        transitive = [dep[_OperatingLimitPaths].paths for dep in ctx.attr.subpackages],
    ))]


_paths = rule(
    implementation = _paths_impl,
    attrs = {
        "paths": attr.string_list(),
        "subpackages": attr.label_list(providers = [_OperatingLimitPaths]),
    },
)


def operating_limit_paths():
    """Collect path strings, not source files, from this package and its descendants."""
    package = native.package_name()
    _paths(
        name = "operating_limit_paths",
        paths = [package + "/" + file for file in native.glob(
            ["**/operating_limits.go"],
            exclude = ["operating_limits.go"] if package == "packages/envoy" else [],
            allow_empty = True,
        )],
        subpackages = ["//" + package + "/" + sub + ":operating_limit_paths" for sub in native.subpackages(include = ["**"], allow_empty = True)],
        visibility = ["//packages/envoy:__subpackages__"],
    )


def _operating_limits_test_impl(ctx):
    paths = sorted(ctx.attr.declarations[_OperatingLimitPaths].paths.to_list())
    linked = {pkg.importpath: True for pkg in ctx.attr.dispatch[GoArchive].transitive.to_list()}
    messages = []
    for path in paths:
        directory = path.removeprefix("packages/envoy/").removesuffix("/operating_limits.go")
        package = "github.com/sjawhar/envoy/" + directory
        if package not in linked:
            messages.append("operating limits: envoy-dispatch does not link " + package)
    if not paths:
        messages.append("operating limits: no operating_limits.go files found")
    if not linked:
        messages.append("operating limits: no Dispatch imports found")

    executable = ctx.actions.declare_file(ctx.label.name + ".sh")
    script = "#!/bin/sh\n"
    if messages:
        script += "printf '%s\\n' %s >&2\nexit 1\n" % ("%s", " ".join([shell.quote(message) for message in messages]))
    else:
        script += "echo 'operating limits: Dispatch links all %d declaration packages'\n" % len(paths)
    ctx.actions.write(executable, script, is_executable = True)
    return [DefaultInfo(executable = executable)]


operating_limits_test = rule(
    implementation = _operating_limits_test_impl,
    attrs = {
        "declarations": attr.label(mandatory = True, providers = [_OperatingLimitPaths]),
        "dispatch": attr.label(mandatory = True, providers = [GoArchive]),
    },
    test = True,
)
