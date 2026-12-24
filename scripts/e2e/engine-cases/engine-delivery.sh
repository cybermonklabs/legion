#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
if [[ ${1:-} == --judge ]]; then
  [[ $# == 2 ]] || { echo 'usage: engine-delivery.sh --judge OBSERVATIONS.json' >&2; exit 2; }
  if ! answer=$(jq -ec -f "$root/scripts/e2e/engine-cases/engine-delivery.jq" -- "$2"); then
    printf 'UNKNOWN: cannot read or judge engine-delivery observations in %s\n' "$2"
    exit 3
  fi
  jq -r .verdict <<<"$answer"
  exit "$(jq -r .code <<<"$answer")"
fi
control=
if [[ ${1:-} == --control ]]; then
  control=${2:-}
  case "$control" in unbound|self|legacy|open) shift 2 ;; *) exit 2 ;; esac
fi
if [[ $# != 2 || $1 != --source || ! -d $2/packages/daemon ]]; then
  printf '%s\n' 'usage: engine-delivery.sh [--control unbound|self|legacy|open] --source CHECKOUT' >&2
  exit 2
fi
source_root=$(cd "$2" && pwd -P)
fail() { printf 'FAIL engine-delivery setup: %s\n' "$*" >&2; exit 1; }
. "$root/scripts/e2e/lib/rig-train.sh"
train_require_inputs
[[ -r $source_root/scripts/e2e/lib/architect-a2-e3.sh ]] || {
  printf 'UNKNOWN: --source lacks the two-task architect-a2 fixture\n' >&2
  exit 3
}
proof=${SINGLE_NODE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/engine-delivery.XXXXXXXX")}
mkdir -p "$proof"
proof=$(cd "$proof" && pwd -P)

run_control() {
  local arm=$1 dir=$proof/$1 overlay status=0 verdict file
  mkdir "$dir"
  overlay=$(bun "$root/scripts/e2e/lib/engine-delivery-controls.ts" "$arm" "$source_root" "$dir")
  env GOFLAGS="${GOFLAGS:+$GOFLAGS }-overlay=$overlay" ENGINE_DELIVERY_CONTROL="$arm" SINGLE_NODE_EVIDENCE_DIR="$dir" \
    bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario engine-delivery --source "$source_root" || status=$?
  file=$dir/engine-delivery/judge.txt
  if [[ $status == 0 && -r $file ]] && IFS= read -r verdict <"$file" && [[ $verdict == "FAIL control $arm:"* ]]; then
    printf 'Observed expected control failure: %s\n' "$verdict"
  else
    printf 'Control %s did not show its planted failure (exit %s); evidence: %s\n' "$arm" "$status" "$dir" >&2
    return 1
  fi
}

if [[ -n $control ]]; then
  run_control "$control"
  exit
fi
for arm in unbound self legacy open; do run_control "$arm"; done
mkdir "$proof/unchanged"
exec env ENGINE_DELIVERY_CONTROL= SINGLE_NODE_EVIDENCE_DIR="$proof/unchanged" \
  bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario engine-delivery --source "$source_root"
