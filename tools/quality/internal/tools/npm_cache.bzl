"""Materialize the frozen quality-tool dependencies before the sandboxed tests."""

_INSTALL = """\
set -euo pipefail
bun=$PWD/$1
manifest=$PWD/$2
lockfile=$PWD/$3
out=$PWD/$4
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
mkdir -p "$work/home" "$work/cache" "$work/project"
cp "$manifest" "$work/project/package.json"
cp "$lockfile" "$work/project/bun.lock"
cd "$work/project"
HOME="$work/home" XDG_CONFIG_HOME="$work/home" BUN_INSTALL_CACHE_DIR="$work/cache" \
  DO_NOT_TRACK=1 "$bun" install --frozen-lockfile --ignore-scripts
tar --sort=name --mtime=@0 --owner=0 --group=0 -C "$work/cache" -cf "$out" .
"""

def _npm_cache_impl(ctx):
    out = ctx.actions.declare_file(ctx.label.name + ".tar")
    ctx.actions.run_shell(
        arguments = [ctx.file._bun.path, ctx.file._manifest.path, ctx.file._lockfile.path, out.path],
        command = _INSTALL,
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        inputs = [ctx.file._manifest, ctx.file._lockfile],
        mnemonic = "QualityNpmCache",
        outputs = [out],
        tools = [ctx.file._bun],
    )
    return [DefaultInfo(files = depset([out]))]

npm_cache = rule(
    implementation = _npm_cache_impl,
    attrs = {
        "_bun": attr.label(default = "@bun//:bun", allow_single_file = True, cfg = "exec"),
        "_lockfile": attr.label(default = "//tools:quality/npm/bun.lock", allow_single_file = True),
        "_manifest": attr.label(default = "//tools:quality/npm/package.json", allow_single_file = True),
    },
)
