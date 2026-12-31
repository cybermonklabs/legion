load("//bazel/bun:repositories.bzl", "copy_bun_install_inputs")

def _run(ctx, args, env):
    result = ctx.execute(args, environment = env, timeout = 180)
    if result.return_code != 0:
        fail("prepared Quint: %s\n%s%s" % (args[1], result.stdout, result.stderr))

def _quint_prepared_impl(ctx):
    copy_bun_install_inputs(ctx, ctx.attr.package_json)
    ctx.watch(ctx.attr.bun)
    bun = ctx.path(ctx.attr.bun)
    cache = ctx.getenv("BUN_INSTALL_CACHE_DIR")
    env = {
        "BUN_INSTALL_CACHE_DIR": cache or str(ctx.path(".bun-cache")),
        "DO_NOT_TRACK": "1",
        "HOME": str(ctx.path(".home")),
    }
    _run(ctx, [bun, "install", "--frozen-lockfile", "--ignore-scripts", "--backend=copyfile"], env)
    ctx.patch(ctx.attr.patch, strip = 1)
    ctx.file("prepared-quint.cjs", ctx.read(ctx.attr.adapter))
    _run(ctx, [bun, "build", "prepared-quint.cjs", "--target=bun", "--outdir", "bundle", "--asset-naming", "[name].[ext]"], env)
    _run(ctx, ["chmod", "+x", "bundle/prepared-quint.js"], env)
    if not cache:
        ctx.delete(".bun-cache")
    ctx.delete(".home")
    ctx.file("BUILD.bazel", """exports_files(["bundle/prepared-quint.js", "bundle/reflection.proto"], visibility = ["//visibility:public"])
""")

quint_prepared = repository_rule(
    implementation = _quint_prepared_impl,
    attrs = {
        "adapter": attr.label(allow_single_file = True, mandatory = True),
        "bun": attr.label(allow_single_file = True, mandatory = True),
        "package_json": attr.label(allow_single_file = True, mandatory = True),
        "patch": attr.label(allow_single_file = True, mandatory = True),
    },
    environ = ["BUN_INSTALL_CACHE_DIR"],
)
