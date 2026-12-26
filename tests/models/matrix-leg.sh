#!/usr/bin/env bash
set -euo pipefail

usage='usage: matrix-leg.sh run <models> <leg id> [ci|deep] | matrix-leg.sh group <models> <ci|deep> <ID...> [-- --stage STAGE --property PROPERTY ...] | matrix-leg.sh part <models> <model>/<leg> | matrix-leg.sh validate <models> <tool rows> <agentsession/part>...'
mode=${1:?$usage}
models=${2:?$usage}
shift 2

case $mode in
  group)
    [[ $# -ge 2 && $1 =~ ^(ci|deep)$ ]] || {
      echo "matrix-leg.sh: group needs a depth and one or more model IDs" >&2
      exit 2
    }
    depth=$1
    shift
    ids=()
    selectors=()
    while [[ $# -gt 0 && $1 != -- ]]; do
      [[ $1 =~ ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ ]] || {
        echo "matrix-leg.sh: group needs plain model IDs, not $1" >&2
        exit 2
      }
      ids+=("$1")
      shift
    done
    [[ ${#ids[@]} -gt 0 ]] || {
      echo "matrix-leg.sh: group needs at least one model ID" >&2
      exit 2
    }
    if [[ $# -gt 0 ]]; then
      shift
      while [[ $# -gt 0 ]]; do
        [[ $# -ge 2 && ( $1 == --stage || $1 == --property ) ]] || {
          echo "matrix-leg.sh: group accepts only --stage and --property after --" >&2
          exit 2
        }
        selectors+=("$1" "$2")
        shift 2
      done
    fi
    selection=(select --depth "$depth")
    for id in "${ids[@]}"; do
      selection+=("--model=$id")
    done
    legs=$("$models" "${selection[@]}" "${selectors[@]}")
    for id in "${ids[@]}"; do
      if ! jq -e --arg id "$id" '[.[] | select(.model == $id)] | length > 0' <<<"$legs" >/dev/null; then
        echo "matrix-leg.sh: group selection gives no checks for $id" >&2
        exit 2
      fi
    done
    variables=(MODELS_JAVA=0)
    if jq -e 'any(.[]; .java)' <<<"$legs" >/dev/null; then
      variables[0]=MODELS_JAVA=1
    fi
    if ! jq -e 'any(.[]; .postgres)' <<<"$legs" >/dev/null; then
      variables+=(LEGION_TEST_PG_DSN= DISPATCH_TEST_DATABASE_URL=)
    fi
    jobs=$("$models" cpus)
    if [[ -n ${MODELS_JOB_LIMIT:-} && $jobs -gt $MODELS_JOB_LIMIT ]]; then
      jobs=$MODELS_JOB_LIMIT
    fi
    out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
    exec env "${variables[@]}" "$models" run "${ids[@]}" --depth "$depth" --concurrent --jobs "$jobs" --enforce-limit \
      "${selectors[@]}" --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
    ;;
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
  validate)
    [[ $# -ge 2 ]] || {
      echo "matrix-leg.sh: $usage" >&2
      exit 2
    }
    mkdir -p .github
    cp "$1" .github/ci-tools.yaml
    shift
    "$models" validate
    legs=$("$models" select --depth ci --model=agentsession)
    selected=$(jq -r '.[].id' <<<"$legs" | LC_ALL=C sort)
    declared=$(printf '%s\n' "$@" | LC_ALL=C sort)
    if [[ $selected != "$declared" ]]; then
      echo 'matrix-leg.sh: selected AgentSession parts differ from declared targets:' >&2
      diff <(printf '%s\n' "$selected") <(printf '%s\n' "$declared") >&2 || true
      exit 1
    fi
    exit 0
    ;;
  *)
    echo "matrix-leg.sh: $usage" >&2
    exit 2
    ;;
esac

out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
exec env "${variables[@]}" "$models" "${command[@]}" --depth "$depth" --enforce-limit \
  --report "$out/formal-models.jsonl" --summary "$out/formal-models-summary.md"
