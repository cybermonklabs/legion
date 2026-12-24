#!/usr/bin/env bash
set -euo pipefail

usage='usage: matrix-leg.sh {run|run-sharded-quint} <models> <leg id> [ci|deep] | matrix-leg.sh validate <models> <tool rows>'
mode=${1:?$usage}
models=${2:?$usage}
shift 2

case $mode in
  run | run-sharded-quint)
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
    model=$(jq -r .model <<<"$leg")
    command=(run "$model")
    name=$(jq -r .leg <<<"$leg")
    if [[ $mode == run-sharded-quint && ${TEST_TOTAL_SHARDS:-0} != 0 ]]; then
      shards=$TEST_TOTAL_SHARDS
      shard=${TEST_SHARD_INDEX:-}
      if [[ $(jq -r .kind <<<"$leg") != quint || $name != quint || $depth != ci ||
            ! $shards =~ ^[1-9][0-9]*$ || ! $shard =~ ^(0|[1-9][0-9]*)$ ]] ||
        ((shards < 3 || shard >= shards)); then
        echo "matrix-leg.sh: invalid Quint shard ${shard:-unset} of $shards for $id at $depth" >&2
        exit 2
      fi
      : >"${TEST_SHARD_STATUS_FILE:?Bazel sets TEST_SHARD_STATUS_FILE}"
      if ((shard == 0)); then
        command+=(--stage typecheck --stage test)
      else
        command+=(--stage simulate --stage exhaustive)
        names=$(jq -er --arg model "$model" --argjson shard "$shard" --argjson shards "$shards" '
          .models[] | select(.id == $model) | [.properties[] | select(.go_test == null)] |
          if $shard == 1 then
            .[] | select(.temporal != true) | .name
          else
            [.[] | select(.temporal == true)] | to_entries[] |
            select(.key % ($shards - 2) == ($shard - 2)) | .value.name
          end' tests/models/manifest.json)
        mapfile -t properties <<<"$names"
        for property in "${properties[@]}"; do
          command+=(--property "$property")
        done
      fi
    else
      [[ -z $name ]] || command+=(--leg "$name")
    fi
    jobs=$("$models" cpus)
    if [[ -n ${MODELS_JOB_LIMIT:-} && $jobs -gt $MODELS_JOB_LIMIT ]]; then
      jobs=$MODELS_JOB_LIMIT
    fi
    out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR}
    exec env "${variables[@]}" "$models" "${command[@]}" --depth "$depth" --jobs "$jobs" --enforce-limit \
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
