#!/usr/bin/env bash
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> | matrix-leg.sh validate <models runfile> <go runfile>'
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
  validate)
    [[ $# -eq 1 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    mkdir -p .github
    cp -- tests/models/quint_pin_row.yaml .github/ci-tools.yaml
    go_bin=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/$1
    if [[ ! -x $go_bin ]]; then
      printf 'matrix-leg.sh: missing Go executable %s\n' "$go_bin" >&2
      exit 2
    fi
    export PATH="${go_bin%/*}:$PATH"
    export GOENV=off GOTOOLCHAIN=local
    exec "$TEST_SRCDIR/$models" validate
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac
