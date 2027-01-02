#!/usr/bin/env bash
# fulltree.sh <tree or commit>: the quick tree holds every file of it, and my own files from mine/ on top
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion; cd $TMPDIR/el
D="MODULE.bazel bazel biome.json bun.lock docs go.work go.work.sum package.json patches plugins scripts packages"
git -C $G ls-tree -r --name-only "$1" -- $D | sort > ft.want
(cd tree && find $D -type f -not -path '*/node_modules/*' -not -path "packages/proof-editor/src-*" 2>/dev/null) | sort > ft.have
comm -13 ft.want ft.have > ft.extra; echo "extra files: $(wc -l < ft.extra)"; (cd tree && xargs -r -d '\n' rm -f < ../ft.extra)
git -C $G archive "$1" -- $D | tar -x -C tree
cp -r mine/. tree/; echo "files: $(wc -l < ft.want)"
