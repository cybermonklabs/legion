#!/usr/bin/env bash
# people-link-run.sh 'ENVOY PACKAGES' 'INFRA PACKAGES' [FAULT...]: vet of LINK_VET (or the packages) in both modes, their tests, the step goldens by their own flag, and the named faults
set -uo pipefail
export GOMAXPROCS=8
envoy=$1 infra=$2; shift 2
printf 'LINK_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'LINK_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
shown() { grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- (PASS|SKIP)|^PASS$'; }
[ -z "$envoy" ] || { go -C packages/envoy vet ${LINK_VET:-$envoy}; report VET_ENVOY_none $?; go -C packages/envoy vet -tags testhooks ${LINK_VET:-$envoy}; report VET_ENVOY_testhooks $?; }
[ -z "$infra" ] || { go -C packages/envoy/infra vet ${LINK_VET:-$infra}; report VET_INFRA_none $?; go -C packages/envoy/infra vet -tags testhooks ${LINK_VET:-$infra}; report VET_INFRA_testhooks $?; go -C packages/envoy/infra vet -tags testhooks,natslive ./gcp; report VET_INFRA_natslive $?; }
[ -z "$envoy" ] || { go -C packages/envoy test -ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=${LINK_NATS_COMMIT:-} -tags testhooks -count=1 -p 3 -timeout 30m $envoy 2>&1 | shown; report TEST_ENVOY "${PIPESTATUS[0]}"; }
[ -z "$infra" ] || { go -C packages/envoy/infra test -tags testhooks -count=1 -p 3 -timeout 30m $infra 2>&1 | shown; report TEST_INFRA "${PIPESTATUS[0]}"
  go -C packages/envoy/infra test -tags testhooks -count=1 -run '^TestEachStepRendersItsGolden$' ./core -args -update-step-goldens; report GOLDENS $?
  echo LINK_GOLDEN_DIFF_BEGIN; git diff -- packages/envoy/infra/core/testdata packages/envoy/infra/gcp/testdata; echo LINK_GOLDEN_DIFF_END; }
[ $# = 0 ] || { bash wipcheck/why.sh "$@"; report FAULTS $?; }
printf 'LINK_RUN_EXIT %d\n' "$bad"; exit "$bad"
