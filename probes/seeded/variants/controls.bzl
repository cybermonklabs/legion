"""Scratch, never merged (INFRA-9656): variants that must link, and variants the linker must refuse."""

load("@rules_go//go:def.bzl", "GoArchive", "GoInfo")
load("//bazel/go:variant.bzl", "go_variant_rule", "link_variant", "variant_path")

def _impl(ctx):
    source = [file for file in ctx.attr.library[GoInfo].srcs if file.basename == ctx.attr.file][0]
    out = ctx.actions.declare_file(variant_path(ctx, "x", ctx.attr.file))
    ctx.actions.run_shell(
        command = 'sed "$1" "$2" >"$3"; if cmp -s "$2" "$3" && [ "$1" != p0 ]; then echo "the edit changes nothing" >&2; exit 1; fi',
        arguments = [ctx.attr.sed, source.path, out.path],
        inputs = [source],
        outputs = [out],
    )
    return [DefaultInfo(files = depset([link_variant(ctx, "x", ctx.attr.server, ctx.attr.library, srcs = {ctx.attr.file: out})]))]

edited_server = go_variant_rule(
    _impl,
    attrs = {
        "file": attr.string(mandatory = True),
        "library": attr.label(mandatory = True, providers = [GoInfo]),
        "sed": attr.string(mandatory = True),
        "server": attr.label(mandatory = True, providers = [GoArchive]),
    },
)
