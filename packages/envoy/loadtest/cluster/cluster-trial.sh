#!/usr/bin/env bash
# cluster-trial.sh ARGS: cluster.sh for the campaign c0a03, whose copy and run Jobs run cluster.sh trial
# and make no instance. Its campaign gives this file as -cluster-sh.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
before=()
for a in "$@"; do
  [ "$a" != -- ] || break
  before+=("$a")
done
after=("${@:${#before[@]}+2}")
case ${1:-}:${after[0]:-} in
  run-job:prepare | run-job:shape | run-job:derive) ;;
  *) exec "$here/cluster.sh" "$@" ;;
esac

# The real form must be shut out by the cluster itself, or a fault of this file could make an instance.
real=()
for a in "${before[@]}"; do [ "$a" = --create ] || real+=("$a"); done
manifest=$("$here/cluster.sh" "${real[@]}" -- "${after[@]}")
if refusal=$(kubectl create --dry-run=server -f - <<<"$manifest" 2>&1); then
  echo "cluster-trial: the cluster admits a real ${after[0]} of this campaign, so no Job is made" >&2
  exit 1
fi
[[ $refusal == *"ValidatingAdmissionPolicy 'dispatch-scratch-campaign"* ]] || {
  printf 'cluster-trial: not the rule of the campaigns refused the real %s, so no Job is made: %s\n' "${after[0]}" "$refusal" >&2
  exit 1
}
exec "$here/cluster.sh" "${before[@]}" -- trial "${after[@]}"
