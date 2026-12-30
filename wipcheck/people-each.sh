#!/usr/bin/env bash
# people-each.sh red | vet | tests RUN | faults NAME...: the kind of a session's person is asked only where the list of access is applied
set -uo pipefail
export GOMAXPROCS=8
quiet() { grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- (SKIP|PASS)|_test.go:[0-9]+: > ' | cut -c1-500; }
T=TestOnlyTheAppliedListMakesTheBrokerAskForThePersonsKind
mode=$1; shift
case $mode in
red)
  f=packages/envoy/cmd/cipherd/session_paths_boot.go; kept=$(mktemp); cp "$f" "$kept"
  python3 -I - packages/envoy/cmd/cipherd/session_paths_boot.go <<'P'
import sys
p = sys.argv[1]
s = open(p).read()
a = "	if client == nil {\n		return\n	}\n"
assert s.count(a) == 1
open(p, "w").write(s.replace(a, "	if client == nil || cfg.NATS.AccessKeys == nil {\n		return\n	}\n"))
P
  go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -run "$T" ./cmd/cipherd/ 2>&1 | quiet; printf 'EACH_OLD_ORDER_EXIT %d, want 1\n' "${PIPESTATUS[0]}"
  cp "$kept" "$f"; rm "$kept"
  ;;
vet)
  P=(./cmd/cipherd/ ./cmd/cipher-refgen/ ./cmd/dispatch/ ./cmd/envoy-probe/ ./cmd/intake-receiver/ ./cmd/listener/ ./cmd/natsprobe/ ./envoybus/ ./internal/auditreader/audithub/ ./internal/bus/ ./internal/cipher/api/ ./internal/cipher/natscallout/ ./internal/cipher/oauth/ ./internal/cipher/projectaccess/... ./internal/cipher/sessionpath/ ./internal/holdrecord/holdrecordtest/ ./internal/login/people/ ./internal/oidc/... ./internal/smoke/ ./internal/testnats/cmd/calloutd/ ./natscensus/ ./natscred/ ./testnatscallout/)
  for tags in '' testhooks; do
    go -C packages/envoy vet -tags "$tags" "${P[@]/.\/internal\/smoke\//./internal/cipher/config/}"; printf 'EACH_VET [%s] envoy EXIT %d\n' "$tags" $?
    go -C packages/envoy/infra vet -tags "$tags" ./gcp/; printf 'EACH_VET [%s] infra EXIT %d\n' "$tags" $?
    go -C packages/envoy/infra vet -tags "natslive${tags:+,$tags}" ./gcp/ ./topology/realhub/; printf 'EACH_VET [natslive %s] infra EXIT %d\n' "$tags" $?
    go -C packages/envoy/infra vet -tags "censusautomation${tags:+,$tags}" ./census/integration/; printf 'EACH_VET [censusautomation %s] infra EXIT %d\n' "$tags" $?
    go -C packages/envoy vet -tags "natslive${tags:+,$tags}" ./natscensus/ ./natscred/ ./internal/bus/ ./cmd/cipherd/ ./cmd/listener/; printf 'EACH_VET [natslive %s] envoy EXIT %d\n' "$tags" $?
    go -C packages/daemon vet -tags "$tags" ./internal/daemon/ ./internal/intake/ ./internal/natsauth/; printf 'EACH_VET [%s] daemon EXIT %d\n' "$tags" $?
  done
  go -C packages/envoy vet -tags "${SMOKE_TAG:-smoke}" ./internal/smoke/; printf 'EACH_VET smoke EXIT %d\n' $?
  ;;
tests)
  go -C packages/envoy test -tags testhooks -count=1 -timeout 25m ./internal/cipher/natscallout/ ./internal/cipher/oauth/ ./internal/cipher/sessionpath/ ./internal/cipher/sessionlist/ ./internal/cipher/projectaccess/... ./internal/cipher/hold/ ./internal/login/people/... ./natscred/ ./testnatscallout/ 2>&1 | quiet; printf 'EACH_PACKAGES_EXIT %d\n' "${PIPESTATUS[0]}"
  go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run "$1" ./cmd/cipherd/ 2>&1 | grep -E '^(---|ok|FAIL|panic)|_test.go:[0-9]+: [^>]' | grep -v 'the sign-in for\|the sign-in of' | cut -c1-300; printf 'EACH_CIPHERD_EXIT %d\n' "${PIPESTATUS[0]}"
  ;;
faults)
  bash wipcheck/why.sh "$@"; printf 'EACH_FAULTS_EXIT %d\n' $?
  ;;
esac
