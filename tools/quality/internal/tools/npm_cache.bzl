_INSTALL = """\
set -euo pipefail
bun=$1
manifest=$2
lockfile=$3
out=$4
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$work/home" "$work/cache" "$work/project"
cp "$manifest" "$work/project/package.json"
cp "$lockfile" "$work/project/bun.lock"
cd "$work/project"
HOME="$work/home" XDG_CONFIG_HOME="$work/home" BUN_INSTALL_CACHE_DIR="$work/cache" \
  DO_NOT_TRACK=1 "$bun" install --frozen-lockfile --ignore-scripts
# Bun's index of the cached versions is absolute links into $work, which no reader of the archive
# has, and whose name would give each build's archive another digest.
find "$work/cache" -type l -delete
tar --sort=name --mtime=@0 --owner=0 --group=0 -C "$work/cache" -cf "$out" .
"""

def _npm_cache_impl(rctx):
    bun = rctx.path(rctx.attr.bun)
    manifest = rctx.path(rctx.attr.manifest)
    lockfile = rctx.path(rctx.attr.lockfile)
    for src in [bun, manifest, lockfile]:
        rctx.watch(src)
    result = rctx.execute(
        ["/bin/bash", "-c", _INSTALL, "npm-cache", bun, manifest, lockfile, rctx.path("cache.tar")],
        environment = {"PATH": "/usr/bin:/bin"},
        timeout = 300,
    )
    if result.return_code:
        fail("quality npm cache install: " + result.stderr)
    rctx.file("BUILD.bazel", 'exports_files(["cache.tar"])\n')

npm_cache = repository_rule(
    implementation = _npm_cache_impl,
    attrs = {
        "bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True),
        "lockfile": attr.label(default = Label("//tools:quality/npm/bun.lock"), allow_single_file = True),
        "manifest": attr.label(default = Label("//tools:quality/npm/package.json"), allow_single_file = True),
    },
)
