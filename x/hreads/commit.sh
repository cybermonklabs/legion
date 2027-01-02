#!/bin/bash
# commit.sh <worktree> <message file> <path>...: commits the named paths of the worktree on its HEAD.
w=$1; message=$2; shift 2
parent=$(git -C "$w" rev-parse HEAD) || exit 1
git -C "$w" update-index --add --remove -- "$@" || exit 1
tree=$(git -C "$w" write-tree) || exit 1
new=$(printf '%s\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer\n' "$(cat "$message")" | git -C "$w" commit-tree "$tree" -p "$parent") || exit 1
git -C "$w" update-ref HEAD "$new" "$parent" && echo "$new" && git -C "$w" diff-tree -r --stat=150 --no-commit-id "$new"
