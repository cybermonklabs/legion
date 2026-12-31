"""cargo_binary and cargo_test: a crate of this package, built or tested by cargo itself with the pinned Rust.

Cargo.toml and Cargo.lock stay the only description of the crates. rust_toolchain downloads the Rust release and each crate
that the lock files name, all held to their checksums, and cargo then runs without the network.
"""

_TRIPLE = "x86_64-unknown-linux-gnu"

def _crates(text):
    """The registry crates of a Cargo.lock, as {"<name>-<version>": (name, checksum)}."""
    crates = {}
    for block in text.split("[[package]]")[1:]:
        fields = {}
        for line in block.splitlines():
            key, is_field, value = line.partition(" = ")
            if is_field and value.startswith("\""):
                fields[key] = value.strip("\"")
        if "source" not in fields:
            continue
        if fields["source"] != "registry+https://github.com/rust-lang/crates.io-index":
            fail("rust_toolchain: %s comes from %s, and this rule reads crates.io alone" % (fields["name"], fields["source"]))
        crates["%s-%s" % (fields["name"], fields["version"])] = (fields["name"], fields["checksum"])
    return crates

def _rust_toolchain_impl(rctx):
    for component, inner in [("rustc", "rustc"), ("cargo", "cargo"), ("rust-std", "rust-std-" + _TRIPLE)]:
        archive = "%s-%s-%s" % (component, rctx.attr.version, _TRIPLE)
        rctx.download_and_extract(
            url = "https://static.rust-lang.org/dist/%s.tar.xz" % archive,
            output = "rust",
            sha256 = rctx.attr.sha256[component],
            stripPrefix = "%s/%s" % (archive, inner),
        )
    crates = {}
    for lock in rctx.attr.locks:
        crates.update(_crates(rctx.read(lock)))
    for crate, (name, checksum) in crates.items():
        rctx.download_and_extract(
            url = "https://static.crates.io/crates/%s/%s.crate" % (name, crate),
            output = "crates/" + crate,
            sha256 = checksum,
            stripPrefix = crate,
            type = "tar.gz",
        )

        # cargo reads a directory of unpacked crates where each says the checksum that Cargo.lock has for it.
        rctx.file("crates/%s/.cargo-checksum.json" % crate, json.encode({"files": {}, "package": checksum}), executable = False)
    rctx.file("crates/names.txt", "\n".join(sorted(crates)) + "\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

exports_files([
    "crates/names.txt",
    "rust/bin/cargo",
])

filegroup(
    name = "crates",
    srcs = glob(["crates/**"]),
)

filegroup(
    name = "rust",
    srcs = glob(["rust/bin/**", "rust/lib/**"]),
)
""")

rust_toolchain = repository_rule(
    implementation = _rust_toolchain_impl,
    doc = "One Rust release for x86-64 Linux, and the crates of crates.io that the lock files name.",
    attrs = {
        "locks": attr.label_list(allow_files = ["Cargo.lock"], mandatory = True, doc = "The Cargo.lock files whose crates it downloads."),
        "sha256": attr.string_dict(mandatory = True, doc = "The checksum of each component's .tar.xz: rustc, cargo and rust-std."),
        "version": attr.string(mandatory = True, doc = "The Rust release, as rust-version in Cargo.toml asks for."),
    },
)

_ATTRS = {
    "crate": attr.string(mandatory = True, doc = "The directory of the crate in this package."),
    "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file that cargo, the crate and its tests read."),
    "_cargo": attr.label(default = "@incremental_rust//:rust/bin/cargo", allow_single_file = True),
    "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, doc = "The linker."),
    "_crates": attr.label(default = "@incremental_rust//:crates"),
    "_names": attr.label(default = "@incremental_rust//:crates/names.txt", allow_single_file = True, doc = "A file beside the crates, which says where they are."),
    "_rust": attr.label(default = "@incremental_rust//:rust"),
    "_script": attr.label(default = ":cargo.sh", allow_single_file = True, cfg = "exec", executable = True),
    "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True),
    "_zig_lib": attr.label(default = "//bazel/tools:zig_lib"),
}

def _call(ctx, path):
    """The arguments of cargo.sh, and the files that it reads. path gives a file's path where the script runs."""
    words = [
        "--package",
        ctx.label.package,
        "--crate",
        ctx.attr.crate,
        "--cargo",
        path(ctx.file._cargo),
        "--crates",
        path(ctx.file._names),
        "--zig",
        path(ctx.file._zig),
        "--cc",
        path(ctx.file._cc),
    ]
    files = depset(
        ctx.files.srcs + [ctx.file._cargo, ctx.file._cc, ctx.file._zig],
        transitive = [t[DefaultInfo].files for t in [ctx.attr._crates, ctx.attr._rust, ctx.attr._zig_lib]],
    )
    return words, [path(f) for f in ctx.files.srcs], files

def _cargo_binary_impl(ctx):
    out = ctx.actions.declare_file(ctx.attr.crate + "/" + ctx.attr.binary)
    words, read, files = _call(ctx, lambda f: f.path)
    ctx.actions.run(
        executable = ctx.executable._script,
        arguments = words + ["--binary", ctx.attr.binary, "--out", out.path, "--"] + read,
        inputs = files,
        outputs = [out],
        mnemonic = "CargoBuild",
        progress_message = "cargo build in %s/%s" % (ctx.label.package, ctx.attr.crate),
        execution_requirements = {"block-network": ""},
        use_default_shell_env = True,
    )
    return [DefaultInfo(executable = out, files = depset([out]))]

cargo_binary = rule(
    implementation = _cargo_binary_impl,
    doc = "One program of a crate, as `cargo build --release` makes it.",
    executable = True,
    attrs = _ATTRS | {"binary": attr.string(mandatory = True, doc = "The name of the [[bin]] in Cargo.toml.")},
)

def _cargo_test_impl(ctx):
    run = ctx.actions.declare_file(ctx.label.name + ".sh")
    words, read, files = _call(ctx, lambda f: f.short_path)
    ctx.actions.write(run, "#!/usr/bin/env bash\nexec %s\n" % " ".join(["'%s'" % word for word in [ctx.file._script.short_path] + words + ["--"] + read]), is_executable = True)
    return [DefaultInfo(executable = run, runfiles = ctx.runfiles([ctx.file._script], transitive_files = files))]

cargo_test = rule(
    implementation = _cargo_test_impl,
    doc = "`cargo test` in a crate: its unit tests, its integration tests with the programs they start, and its examples in comments.",
    test = True,
    attrs = _ATTRS,
)
