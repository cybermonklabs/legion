#!/usr/bin/env bash
# Captures packages/envoy/infra/gcp/testdata/production-render.golden at the checkout's head, then
# runs nats-gcp-layout-proof.sh's steps with that golden in place:
#   1. TestProductionRender with PRODUCTION_RENDER_OUT set writes the head's document to
#      NATS_GCP_LAYOUT_CAPTURE_EVIDENCE_DIR/production-render.golden;
#   2. that file is copied over the checkout's golden, and the diff against the committed golden is
#      saved as production-render.diff, for a reader to inspect before copying the golden into the
#      branch;
#   3. nats-gcp-layout-proof.sh runs, its evidence under proof/.
# It exits 1 when the capture or any proof step failed.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${NATS_GCP_LAYOUT_CAPTURE_EVIDENCE_DIR:?set NATS_GCP_LAYOUT_CAPTURE_EVIDENCE_DIR to the evidence directory}
mkdir -p "$evidence"
export GOMAXPROCS=2 GOFLAGS=-p=2 GOWORK=off
golden=packages/envoy/infra/gcp/testdata/production-render.golden
failed=0

started=$(date +%s)
(cd "$root" && PRODUCTION_RENDER_OUT="$evidence/production-render.golden" go -C packages/envoy/infra test ./gcp -run '^TestProductionRender$') \
  >"$evidence/capture.log" 2>&1
status=$?
printf 'capture\t%s\t%ss\n' "$status" "$(($(date +%s) - started))" | tee "$evidence/steps.tsv"
if [ "$status" = 0 ] && [ -s "$evidence/production-render.golden" ]; then
  cp "$evidence/production-render.golden" "$root/$golden"
  (cd "$root" && git diff --no-color -- "$golden") >"$evidence/production-render.diff"
  printf 'production-render.diff: %s line(s)\n' "$(wc -l <"$evidence/production-render.diff")" | tee -a "$evidence/steps.tsv"
else
  echo "the capture wrote no document" | tee -a "$evidence/steps.tsv"
  failed=1
fi

NATS_GCP_LAYOUT_EVIDENCE_DIR="$evidence/proof" bash "$root/scripts/e2e/nats-gcp-layout-proof.sh" || failed=1
exit "$failed"
