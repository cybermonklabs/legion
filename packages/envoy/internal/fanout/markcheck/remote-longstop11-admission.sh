#!/usr/bin/env bash
set -euo pipefail

if (($# != 1)) || [[ $1 != /* ]]; then
  echo "usage: bash packages/envoy/internal/fanout/markcheck/remote-longstop11-admission.sh /absolute/artifact-directory" >&2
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
export LONGSTOP11_ARTIFACT_DIR=$1
mkdir -p -- "$LONGSTOP11_ARTIFACT_DIR"
if [[ -e $LONGSTOP11_ARTIFACT_DIR/capture.json || -e $LONGSTOP11_ARTIFACT_DIR/fanout.snapshot.json || -e $LONGSTOP11_ARTIFACT_DIR/admission.json ]]; then
  echo "artifact directory already contains a LongStop11 capture or replay" >&2
  exit 2
fi
cd "$root/packages/envoy"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

go test -tags natslive,markcheck_scaled -p 1 -c -o "$work/capture.test" ./internal/fanout/markcheck
go test -tags natslive -p 1 -c -o "$work/replay.test" ./internal/fanout/store
(
  cd internal/fanout/markcheck
  "$work/capture.test" -test.parallel=1 -test.count=1 -test.v -test.timeout=15m -test.run='^TestMarksLongStop11CandidateCapture$'
)
"$work/replay.test" -test.parallel=1 -test.count=1 -test.v -test.timeout=15m -test.run='^TestLongStop11CapturedAdmissionReplay$'
