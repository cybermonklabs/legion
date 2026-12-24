#!/usr/bin/env bash
# checkpatch.sh <patch>...: checks each patch with git apply --check over the files it names as
# they stand at 73716c98, and prints how many lines it differs from the green patch in.
base=73716c980e11bc878f8bf6865997ecdc1e8b62c7
repo=/legion/workspaces/cybermonklabs/legion/infra-9373
green=/legion/scratch/tmp/tmp.zlpBg8JIHO/census-green.patch
for patch in "$@"; do
  check=$(mktemp -d)
  mapfile -t named < <(grep '^diff --git a/' "$patch" | sed 's|^diff --git a/||;s| b/.*||')
  mapfile -t present < <(git -C "$repo" ls-tree -r --name-only "$base" -- "${named[@]}")
  if ((${#present[@]})); then git -C "$repo" archive "$base" -- "${present[@]}" | tar -x -C "$check"; fi
  if (cd "$check" && git apply --check "$patch"); then applies=yes; else applies=no; fi
  echo "$(basename "$patch"): applies=$applies differs_from_green=$(diff "$green" "$patch" | grep -c '^[<>]')"
  rm -rf "$check"
done
