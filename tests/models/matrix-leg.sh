#!/usr/bin/env bash
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> [ci|deep] | matrix-leg.sh listed <models> <leg id>... [ci|deep]'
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
    exec env "${variables[@]}" "$models" "${command[@]}" --depth "$depth" --jobs "$jobs" --enforce-limit \
      --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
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
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac
