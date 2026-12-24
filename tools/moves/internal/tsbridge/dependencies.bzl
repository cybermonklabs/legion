def _carry_typescript_impl(ctx):
    ctx.file("install/package.json", ctx.read(ctx.attr.manifest), executable = False)
    ctx.file("install/bun.lock", ctx.read(ctx.attr.lock), executable = False)
    bun = ctx.path(ctx.attr.bun)
    home = str(ctx.path(".home"))
    result = ctx.execute(
        [bun, "install", "--frozen-lockfile", "--ignore-scripts", "--linker=hoisted"],
        working_directory = "install",
        environment = {
            "BUN_INSTALL_CACHE_DIR": str(ctx.path("downloads")),
            "DO_NOT_TRACK": "1",
            "HOME": home,
            "XDG_CONFIG_HOME": home,
        },
    )
    if result.return_code != 0:
        fail("carry_typescript: frozen install failed:\n" + result.stdout + result.stderr)
    if not ctx.path("install/node_modules/typescript/lib/typescript.js").exists or not ctx.path("downloads").exists:
        fail("carry_typescript: the frozen install did not write TypeScript and its download cache")

    # The production installer keys this directory by the first eight SHA-256 bytes of the lock.
    result = ctx.execute([bun, "-e", 'console.log(new Bun.CryptoHasher("sha256").update(await Bun.file("install/bun.lock").bytes()).digest("hex").slice(0, 16))'])
    if result.return_code != 0:
        fail("carry_typescript: cannot hash the lock:\n" + result.stderr)
    ctx.file("install/key", result.stdout, executable = False)

    # The versioned entries can move into runfiles; Bun's unversioned aliases point into this repository.
    result = ctx.execute(["find", "downloads", "-type", "l", "-delete"])
    if result.return_code != 0:
        fail("carry_typescript: cannot remove absolute cache aliases:\n" + result.stderr)
    ctx.delete(".home")
    ctx.file("downloads/root", "", executable = False)
    ctx.file("BUILD.bazel", """\
package(default_visibility = ["//visibility:public"])
exports_files(["install/key", "downloads/root"])
filegroup(name = "install", srcs = glob(["install/node_modules/typescript/**"]))
filegroup(name = "downloads", srcs = glob(["downloads/**"]))
""")

carry_typescript = repository_rule(
    implementation = _carry_typescript_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True),
        "lock": attr.label(allow_single_file = True, mandatory = True),
        "manifest": attr.label(allow_single_file = True, mandatory = True),
    },
)
