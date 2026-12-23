#!/usr/bin/env bash
set -uo pipefail
ref=${1:?usage: reuse-command.sh <reviewed pushed 40-hex commit> [--dry-run]}
runner=${LEGION_REMOTE_TEST:?set LEGION_REMOTE_TEST to the approved legion-remote-test.sh path}
output=${REUSE_RUN_OUT:?set REUSE_RUN_OUT to an absolute local log path}
[[ $ref =~ ^[0-9a-f]{40}$ ]] || { echo 'expected a full reviewed pushed commit' >&2; exit 64; }
[[ $# == 1 || ( $# == 2 && $2 == --dry-run ) ]] || exit 64
exec "$runner" --ref "$ref" --cpus 4 --mem 8Gi --work-disk 32Gi --deadline 5400 --expect-secs 1200 \
  --one-shot --keep-job --title infra-7290-attrib-reuse-not-a-reading --artifacts /work/reuse-out --out "$output" \
  ${2:+"$2"} --script packages/envoy/loadtest/cshaped/reuse-remote.sh /work/reuse-out \
  "${REUSE_INPUT_BUCKET:?}" "${REUSE_INPUT_OBJECT:?}" "${REUSE_INPUT_GENERATION:?}" "${REUSE_INPUT_SHA256:?}"
