#!/usr/bin/env bash
set -euo pipefail

if (($# != 2)) || [[ $1 != capture && $1 != replay ]] || [[ $2 != /* ]]; then
  echo "usage: bash packages/envoy/internal/fanout/markcheck/remote-longstop11-admission.sh capture /absolute/capture-directory" >&2
  echo "   or: LONGSTOP11_REPLAY_OUTPUT_DIR=/absolute/new-output bash packages/envoy/internal/fanout/markcheck/remote-longstop11-admission.sh replay /absolute/pinned-input" >&2
  echo "the old combined capture/replay invocation is not supported; replay requires separate pinned input and output directories" >&2
  exit 2
fi
if [[ ${LONGSTOP11_EXECUTION_APPROVED:-} != yes ]]; then
  echo "LongStop11 capture/replay requires a separate runtime approval at the reviewed source commit" >&2
  exit 2
fi
root=$(git rev-parse --show-toplevel)
commit=$(git -C "$root" rev-parse HEAD)
if [[ ${LONGSTOP11_SOURCE_COMMIT:-} != "$commit" ]]; then
  echo "LONGSTOP11_SOURCE_COMMIT must name this exact reviewed checkout HEAD" >&2
  exit 2
fi
if [[ -n $(git -C "$root" status --porcelain) ]]; then
  echo "LongStop11 runner requires a clean reviewed checkout" >&2
  exit 2
fi
mode=$1
export LONGSTOP11_ARTIFACT_DIR=$2
if [[ $mode == capture ]]; then
  mkdir -p -- "$LONGSTOP11_ARTIFACT_DIR"
  if [[ -e $LONGSTOP11_ARTIFACT_DIR/capture.json || -e $LONGSTOP11_ARTIFACT_DIR/fanout.snapshot.json || -e $LONGSTOP11_ARTIFACT_DIR/admission.json ]]; then
    echo "artifact directory already contains a LongStop11 capture or replay" >&2
    exit 2
  fi
else
  if [[ ${LONGSTOP11_REPLAY_OUTPUT_DIR:-} != /* ]]; then
    echo "replay requires LONGSTOP11_REPLAY_OUTPUT_DIR to name a new absolute directory outside the pinned input" >&2
    exit 2
  fi
  input=$(realpath -e -- "$LONGSTOP11_ARTIFACT_DIR")
  output_parent=$(realpath -e -- "$(dirname -- "$LONGSTOP11_REPLAY_OUTPUT_DIR")")
  output=$output_parent/$(basename -- "$LONGSTOP11_REPLAY_OUTPUT_DIR")
  if [[ $output == "$input" || $output == "$input/"* || -e $output || -L $output ]]; then
    echo "replay output must be new and outside the pinned input; the old same-directory replay invocation is not supported" >&2
    exit 2
  fi
fi
cd "$root/packages/envoy"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

if [[ $mode == capture ]]; then
  go test -tags natslive,markcheck_scaled -p 1 -c -o "$work/capture.test" ./internal/fanout/markcheck
  (
    cd internal/fanout/markcheck
    "$work/capture.test" -test.parallel=1 -test.count=1 -test.v -test.timeout=15m -test.run='^TestMarksLongStop11CandidateCapture$'
  )
else
  go test -tags natslive -p 1 -c -o "$work/replay.test" ./internal/fanout/store
  "$work/replay.test" -test.parallel=1 -test.count=1 -test.v -test.timeout=15m -test.run='^TestLongStop11CapturedAdmissionReplay$'
fi
