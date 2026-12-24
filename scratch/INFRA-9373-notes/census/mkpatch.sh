#!/usr/bin/env bash
# mkpatch.sh <out.patch> <path>...: the working copy's diff from 73716c98 over the copy pass's
# paths and the named paths, deduplicated, checked with git apply --check over those paths as they
# stand at 73716c98.
out=${1:?out patch}
shift
base=73716c980e11bc878f8bf6865997ecdc1e8b62c7
repo=/legion/workspaces/cybermonklabs/legion/infra-9373
mapfile -t paths < <( (cat /legion/scratch/tmp/impl/merge2/copypass-paths.txt; printf '%s\n' "$@") | sort -u )
/legion/scratch/tmp/impl/jjl -R "$repo" diff --git --from "$base" --to @ "${paths[@]}" >"$out" || exit 2
check=$(mktemp -d)
mapfile -t present < <(git -C "$repo" ls-tree -r --name-only "$base" -- "${paths[@]}")
if ((${#present[@]})); then
  git -C "$repo" archive "$base" -- "${present[@]}" | tar -x -C "$check"
fi
(cd "$check" && git apply --check "$out") && echo "applies at $base: $(grep -c '^diff --git' "$out") files"
status=$?
rm -rf "$check"
exit $status
