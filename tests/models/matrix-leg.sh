#!/usr/bin/env bash
# tests/models/matrix-leg.sh
#
# Run the manifest's CI or deep model legs. The listed mode checks the complete set of leg IDs
# at the selected depth against the IDs named by the Bazel test declarations.
#
# Usage, from the root of the checkout:
#   tests/models/matrix-leg.sh run <models> <leg id> [ci|deep]
#     Runs that leg at the selected depth (ci by default) with --enforce-limit and writes
#     the events and summary to the test's undeclared outputs.
#     MODELS_JAVA is 1 only when the leg needs Java. Postgres connection variables are cleared
#     for legs that do not use Postgres.
#   tests/models/matrix-leg.sh part <models> <model>/<leg>
#     Runs a Quint CI part without PostgreSQL or a separate catalog selection. The model runner
#     validates the leg and requests Java only when its checks need it.
#   tests/models/matrix-leg.sh listed <models> <leg id>... [ci|deep]
#     Fails unless the selected depth's leg IDs match.
#   <models>  the models command (//tools/models/cmd/models).
#   <leg id>  a leg's id in the matrix: its model's id, or <model>/<leg> for a leg of a depth's legs.
#
# Exits with the models command's status, 1 when the listed ids differ, or 2 when it cannot run
# (a usage error, or no single leg of the given id).
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> [ci|deep] | matrix-leg.sh part <models> <model>/<leg> | matrix-leg.sh listed <models> <leg id>... [ci|deep]'
mode=${1:?$usage}
models=${2:?$usage}
shift 2

case $mode in
  run)
    [[ $# -ge 1 && $# -le 2 && ${2:-ci} =~ ^(ci|deep)$ ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    id=$1
    depth=${2:-ci}
    legs=$("$models" select --depth "$depth" "--model=${id%%/*}")
    leg=$(jq -c --arg id "$id" '[.[] | select(.id == $id)] | if length == 1 then .[0] else empty end' <<<"$legs")
    if [[ -z $leg ]]; then
      echo "matrix-leg.sh: models select --depth $depth --model=${id%%/*} gives no single leg $id: $legs" >&2
      exit 2
    fi
    variables=(MODELS_JAVA=0)
    if [[ $(jq -r .java <<<"$leg") == true ]]; then
      variables[0]=MODELS_JAVA=1
    fi
    if [[ $(jq -r .postgres <<<"$leg") != true ]]; then
      variables+=(LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL=)
    fi
    command=(run "$(jq -r .model <<<"$leg")")
    name=$(jq -r .leg <<<"$leg")
    [[ -z $name ]] || command+=(--leg "$name")
    # The runner's default sees all CPUs on the node, not the test's cgroup quota.
    jobs=$("$models" cpus)
    if [[ -n ${MODELS_JOB_LIMIT:-} && $jobs -gt $MODELS_JOB_LIMIT ]]; then
      jobs=$MODELS_JOB_LIMIT
    fi
    command+=(--jobs "$jobs")
    ;;
  part)
    [[ $# -eq 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    id=$1
    if [[ $id != ?*/?* ]]; then
      echo "matrix-leg.sh: part needs a model/leg ID" >&2
      exit 2
    fi
    depth=ci
    variables=(MODELS_JAVA=1 LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL=)
    command=(run "${id%%/*}" --leg "${id#*/}")
    ;;
  listed)
    depth=ci
    if [[ $# -ge 2 && ${!#} =~ ^(ci|deep)$ ]]; then
      depth=${!#}
      set -- "${@:1:$#-1}"
    fi
    legs=$("$models" select --depth "$depth")
    selected=$(jq -r '.[].id' <<<"$legs" | sort)
    given=$(printf '%s\n' "$@" | sort)
    if [[ $selected != "$given" ]]; then
      echo "matrix-leg.sh: depth $depth selects the legs on the left; targets name the legs on the right:" >&2
      diff <(printf '%s\n' "$selected") <(printf '%s\n' "$given") >&2 || true
      exit 1
    fi
    echo "matrix-leg.sh: depth $depth has targets for $(tr '\n' ' ' <<<"$given")"
    exit 0
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac

# Only the checkout routes without a declared Quint tool can use the installer.
if [[ -z ${QUINT_ROW:-} ]]; then
  variables+=("MODELS_TOOLS_DIR=${MODELS_TOOLS_DIR:-$TEST_TMPDIR/model-tools}")
fi
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
exec env "${variables[@]}" "$models" "${command[@]}" --depth "$depth" --enforce-limit \
  --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
