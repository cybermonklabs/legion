#!/usr/bin/env bash
# Build the real-case control from the head with only its separate-pod instruction removed.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
[ "$#" = 1 ] || { echo 'usage: separate-pod-line-tree.sh <head-commit>' >&2; exit 2; }
work=$(realpath -m -- "${SKILL_SCENARIOS_WORK:?Set SKILL_SCENARIOS_WORK}")
commit=$(git -C "$here" rev-parse --verify "$1^{commit}")
file=packages/daemon/internal/prompts/roles/pod.md
mkdir -p "$work"
inputs=$(mktemp -d "$work/pod-line.XXXXXXXX")
git -C "$here" show "$commit:$file" >"$inputs/pod.md"
bun "$here/pod-wish-cases.ts" line "$inputs/pod.md" >"$inputs/line.txt"
printf 'drop %s line.txt\n' "$file" >"$inputs/control.txt"
bash "$here/rig.sh" label-tree ctl-pod-line "$commit" "$inputs/control.txt" "$inputs"
[ "$(<"$work/label-trees/ctl-pod-line/diff.numstat")" = "0"$'\t'"1"$'\t'"$file" ] || {
  echo 'the control must remove only the separate-pod line in the pod prompt part' >&2
  exit 1
}
