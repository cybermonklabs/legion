#!/usr/bin/env bash
# Runs the proofs of packages/envoy/infra/gcp and packages/envoy/infra/provider, the two packages
# that import pulumi-gcp's compute and so build on a hosted runner alone, at the checkout's head:
#   1. both packages' whole tests, TestProductionRender against the committed
#      testdata/production-render.golden among them;
#   2. go vet of gcp under the natslive tag, so the natslive files compile;
#   3. TestClusteredNatsHubChart under natslive, which renders the chart through helm and needs no
#      container runtime;
#   4. every nats-*.patch of infra/gcp/testdata/mutants through packages/envoy/scripts/airlock-
#      mutants.sh, which must find each named test failing on its patched copy.
# Each step's log goes to NATS_GCP_LAYOUT_EVIDENCE_DIR/<step>.log, and its exit status, seconds and
# command to steps.tsv there. Every step runs whatever an earlier one gave, and the script exits 1
# when any step failed.
set -uo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${NATS_GCP_LAYOUT_EVIDENCE_DIR:?set NATS_GCP_LAYOUT_EVIDENCE_DIR to the evidence directory}
mkdir -p "$evidence"
export GOMAXPROCS=2 GOFLAGS=-p=2 GOWORK=off
failed=0

# step <name> <command>...: runs the command from the repository root, its output into
# <name>.log, and records its status and seconds.
step() {
  local name=$1 started status
  shift
  started=$(date +%s)
  (cd "$root" && "$@") >"$evidence/$name.log" 2>&1
  status=$?
  printf '%s\t%s\t%ss\t%s\n' "$name" "$status" "$(($(date +%s) - started))" "$*" | tee -a "$evidence/steps.tsv"
  [ "$status" = 0 ] || failed=1
}

go version | tee "$evidence/go-version.txt"
step gcp-provider-tests go -C packages/envoy/infra test -timeout 30m ./gcp ./provider
step gcp-natslive-vet go -C packages/envoy/infra vet -tags natslive ./gcp
step gcp-natslive-chart go -C packages/envoy/infra test -tags natslive -timeout 30m ./gcp -run '^TestClusteredNatsHubChart$'

mutants=()
for patch in "$root"/packages/envoy/infra/gcp/testdata/mutants/nats-*.patch; do
  [ -e "$patch" ] || continue
  name=${patch##*/}
  mutants+=("${name%.patch}")
done
if [ "${#mutants[@]}" -eq 0 ]; then
  echo "no nats-*.patch in packages/envoy/infra/gcp/testdata/mutants" | tee "$evidence/gcp-mutants.log"
  failed=1
else
  printf '%s\n' "${mutants[@]}" >"$evidence/gcp-mutants.list"
  # airlock-mutants.sh keeps its trees under $TMPDIR and runs under set -u.
  export TMPDIR="${RUNNER_TEMP:-/tmp}"
  step gcp-mutants bash packages/envoy/scripts/airlock-mutants.sh "${mutants[@]}"
fi
exit "$failed"
