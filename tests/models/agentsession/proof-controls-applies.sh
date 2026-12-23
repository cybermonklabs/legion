#!/usr/bin/env bash
# Check the CI proof mutations before starting any solver. A mutation must also leave every
# registered fault patch applicable, since models run validates their context before proving.
set -euo pipefail
repo=$PWD
model=tests/models/agentsession
control_dir=$model/proof-controls
entry=$(jq -ce '.models[] | select(.id == "agentsession")' tests/models/manifest.json)
preserve=$(jq -er '[.depths.ci.legs[] | select(.part == "inductive" and .obligation == "preserve") | .name] | select(length > 0)[]' <<<"$entry")
registered=$(jq -er '[.faults[].patch] | select(length > 0)[]' <<<"$entry")
mapfile -t preservation <<<"$preserve"
mapfile -t faults <<<"$registered"
shopt -s nullglob
patches=("$control_dir"/*.patch)
(( ${#patches[@]} == ${#preservation[@]} + 1 )) || {
  echo 'proof-controls: expected one patch per preservation part and one implication control' >&2
  exit 1
}
for name in "${preservation[@]}"; do
  if [[ ! -f $control_dir/$name.patch ]]; then
    printf 'proof-controls: missing preservation mutation %s\n' "$name" >&2
    exit 1
  fi
done
for patch in "${patches[@]}"; do
  name=${patch##*/}
  name=${name%.patch}
  if ! jq -e --arg name "$name" '.depths.ci.legs | any(.name == $name and .part == "inductive" and (.obligation == "preserve" or .obligation == "implies"))' <<<"$entry" >/dev/null; then
    printf 'proof-controls: %s names no preservation or implication part\n' "$name" >&2
    exit 1
  fi
done
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/proof-controls.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
export GIT_CEILING_DIRECTORIES=${scratch%/*}
mkdir -p -- "$scratch/$model"
for patch in "${patches[@]}"; do
  name=${patch##*/}
  cp -- "$model"/*.qnt "$scratch/$model/"
  if ! git -C "$scratch" apply -- "$repo/$patch"; then
    printf 'proof-controls: %s does not apply\n' "$name" >&2
    exit 1
  fi
  for fault in "${faults[@]}"; do
    if ! git -C "$scratch" apply --check -- "$repo/$fault"; then
      printf 'proof-controls: %s invalidates registered fault %s\n' "$name" "$fault" >&2
      exit 1
    fi
  done
  printf 'proof-controls: %s applies and preserves all %s registered fault patches\n' "$name" "${#faults[@]}"
done
