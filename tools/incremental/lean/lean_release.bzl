"""lean_release: a Lean toolchain that tests take as an input, made of archives that are each held to their SHA-256.

The archives are laid over each other in their order, as a release of Lake is laid over the Lean that it belongs to. Each
comes from its `urls`, or first from the directory that LEAN_RELEASE_MIRROR names (`--repo_env=LEAN_RELEASE_MIRROR=URL`,
for example `file:///path/to/dir`), under its file name. Bazel holds each to the same SHA-256 from every source. Where all
files of an archive lie in one directory, the files in it are laid over the others.

A repository with no source for one of its archives still loads: its targets fail when something builds them, and say
what is missing. So a query of all targets, which loads every repository that a target names, does not need the archives.

The repository has `toolchain`, every file of the toolchain but its Lean sources (`src`), and `lean`, the file `bin/lean`.
"""

_MIRROR = "LEAN_RELEASE_MIRROR"

_BUILD = """\
filegroup(
    name = "toolchain",
    srcs = glob(["**"], exclude = ["BUILD.bazel", "REPO.bazel", "src/**"]),
    visibility = ["//visibility:public"],
)

alias(
    name = "lean",
    actual = "bin/lean",
    visibility = ["//visibility:public"],
)
"""

_MISSING = """\
genrule(
    name = "lean",
    outs = ["missing"],
    cmd = {cmd},
    visibility = ["//visibility:public"],
)

alias(
    name = "toolchain",
    actual = ":lean",
    visibility = ["//visibility:public"],
)
"""

def _lean_release_impl(rctx):
    mirror = (rctx.getenv(_MIRROR) or "").rstrip("/")
    missing = []
    for at, name in enumerate(rctx.attr.archives):
        urls = ([mirror + "/" + name] if mirror else []) + rctx.attr.urls.get(name, [])
        if not urls:
            missing.append(name)
            continue
        part = "part%d" % at
        rctx.download_and_extract(
            url = urls,
            sha256 = rctx.attr.sha256[name],
            output = part,
            type = "tar.zst",
        )
        top = rctx.path(part).readdir()
        files = top[0] if len(top) == 1 and top[0].is_dir else rctx.path(part)
        laid = rctx.execute(["cp", "-a", str(files) + "/.", "."])
        if laid.return_code:
            fail("%s: could not lay %s over the others: %s" % (rctx.name, name, laid.stderr))
        rctx.delete(part)
    if missing:
        message = "%s: no source for %s; give --repo_env=%s=URL of a directory that holds it" % (rctx.name, ", ".join(missing), _MIRROR)
        rctx.file("BUILD.bazel", _MISSING.format(cmd = repr("echo '%s' >&2; exit 1" % message)))
        return
    rctx.file("BUILD.bazel", _BUILD)

lean_release = repository_rule(
    implementation = _lean_release_impl,
    doc = "A Lean toolchain from archives that are laid over each other, each held to its SHA-256.",
    attrs = {
        "archives": attr.string_list(mandatory = True, doc = "The file names of the archives, in the order in which they are laid over each other."),
        "sha256": attr.string_dict(mandatory = True, doc = "The SHA-256 of each archive, by its file name."),
        "urls": attr.string_list_dict(doc = "Where each archive lies, by its file name. An archive with none comes from the mirror alone."),
    },
)
