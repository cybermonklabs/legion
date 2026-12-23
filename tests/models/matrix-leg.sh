#!/usr/bin/env bash
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> [ci|deep] [--property <name>]... | matrix-leg.sh validate <models> <tool rows>'
mode=${1:?$usage}
models=${2:?$usage}
shift 2

case $mode in
  run)
    [[ $# -ge 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    id=$1
    shift
    depth=ci
    if [[ ${1:-} =~ ^(ci|deep)$ ]]; then
      depth=$1
      shift
    fi
    properties=()
    while [[ $# -gt 0 ]]; do
      [[ $# -ge 2 && $1 == --property && -n ${2:-} && ${2:-} != -* ]] || {
        echo "matrix-leg.sh: $usage" >&2
        exit 2
      }
      properties+=(--property "$2")
      shift 2
    done
    legs=$("$models" select --depth "$depth" "--model=${id%%/*}" "${properties[@]}")
    leg=$(jq -c --arg id "$id" '[.[] | select(.id == $id)] | if length == 1 then .[0] else empty end' <<<"$legs")
    if [[ -z $leg ]]; then
      echo "matrix-leg.sh: models select --depth $depth --model=${id%%/*} gives no single leg $id: $legs" >&2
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
    jobs=$("$models" cpus)
    if [[ -n ${MODELS_JOB_LIMIT:-} && $jobs -gt $MODELS_JOB_LIMIT ]]; then
      jobs=$MODELS_JOB_LIMIT
    fi
    out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
    exec env "${variables[@]}" "$models" "${command[@]}" --depth "$depth" "${properties[@]}" --jobs "$jobs" --enforce-limit \
      --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
    ;;
  validate)
    [[ $# -eq 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    mkdir -p .github
    cp "$1" .github/ci-tools.yaml
    exec "$models" validate
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac
