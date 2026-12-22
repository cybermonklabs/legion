#!/usr/bin/env bash
# tests/models/matrix-leg.sh
#
# The formal models' legs at the depth ci as Bazel tests: each leg `models select --depth ci`
# gives is a test target of its own (formal_model_<model> in the model's package, such as
# //packages/envoy/internal/cipher/proxyrules:formal_model_airlock), which runs this script in its
# run mode, and //tests/models:formal_models_listed runs its listed mode, so a leg that select
# gives and no target runs fails a test.
#
# Usage, from the root of the checkout:
#   tests/models/matrix-leg.sh run <models> <leg id>
#     The leg of that id that `models select --depth ci --model=<model>` gives, run as
#     `models run <model> [--leg <leg>] --depth ci --enforce-limit --report <events> --summary
#     <summary>`, with MODELS_JAVA 1 where the leg needs Java and 0 elsewhere, MODELS_TOOLS_DIR a
#     directory of this test's own, and LEGION_TEST_PG_DSN and DISPATCH_TEST_DATABASE_URL empty
#     unless the leg takes Postgres. The events and the summary go to the test's undeclared
#     outputs.
#   tests/models/matrix-leg.sh listed <models> <leg-list file>
#     Fails unless the ids selected by models match those the Bazel test suites run.
#   <models>  the models command (//tools/models/cmd/models).
#   <leg id>  a leg's id in the matrix: its model's id, or <model>/<leg> for a leg of a depth's legs.
#
# Exits with the models command's status, 1 when the listed ids differ, or 2 when it cannot run
# (a usage error, or no single leg of the given id).
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> | matrix-leg.sh listed <models> <leg-list file>'
mode=${1:?$usage}
models=${2:?$usage}
shift 2

case $mode in
  run)
    [[ $# -eq 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    id=$1
    legs=$("$models" select --depth ci "--model=${id%%/*}")
    leg=$(jq -c --arg id "$id" '[.[] | select(.id == $id)] | if length == 1 then .[0] else empty end' <<<"$legs")
    if [[ -z $leg ]]; then
      echo "matrix-leg.sh: models select --depth ci --model=${id%%/*} gives no single leg $id: $legs" >&2
      exit 2
    fi
    variables=(MODELS_JAVA=0 "MODELS_TOOLS_DIR=$TEST_TMPDIR/model-tools")
    if [[ $(jq -r .java <<<"$leg") == true ]]; then
      variables[0]=MODELS_JAVA=1
    fi
    if [[ $(jq -r .postgres <<<"$leg") != true ]]; then
      variables+=(LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL=)
    fi
    command=(run "$(jq -r .model <<<"$leg")")
    name=$(jq -r .leg <<<"$leg")
    [[ -z $name ]] || command+=(--leg "$name")
    out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
    exec env "${variables[@]}" "$models" "${command[@]}" --depth ci --enforce-limit \
      --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
    ;;
  listed)
    [[ $# -eq 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    selected=$("$models" select --depth ci | jq -r '.[].id' | sort)
    given=$(LC_ALL=C sort -- "$1")
    if [[ $selected != "$given" ]]; then
      echo "matrix-leg.sh: models select --depth ci gives the legs on the left, and the targets run the legs on the right; give each leg a target:" >&2
      diff <(printf '%s\n' "$selected") <(printf '%s\n' "$given") >&2 || true
      exit 1
    fi
    echo "matrix-leg.sh: every leg models select --depth ci gives has a target: $(tr '\n' ' ' <<<"$given")"
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac
