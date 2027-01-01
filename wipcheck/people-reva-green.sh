#!/usr/bin/env bash
# people-reva-green.sh STEP...: vet (changed packages and their importers, both modes), test (the changed packages), importers (the importers' tests but cmd/cipherd), live (the cut's live cases), faults (REVA_FAULTS), gazelle
set -uo pipefail
export GOMAXPROCS=8
M=github.com/sjawhar/envoy
own=(internal/cipher/oauthwire internal/cipher/oauth internal/cipher/sessionpath internal/cipher/sessionlist internal/cipher/natscallout internal/login/people internal/login/people/rights cmd/cipherd)
printf 'REVA_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'REVA_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
shown() { grep -vE ' INFO | WARN | ERROR |nats\.conf|^\s*$|^=== |^\s*--- (PASS|SKIP)|^PASS$'; }
importers() {
  local want; want=$(printf '%s\n' "${own[@]/#/$M/}")
  go -C packages/envoy list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
    awk -v want="$want" 'BEGIN{n=split(want,w,"\n"); for(i=1;i<=n;i++) k[w[i]]=1} {for(i=1;i<=NF;i++) if($i in k){print $1; break}}'
}
for step in "$@"; do case "$step" in
vet) mapfile -t P < <(importers); printf 'REVA_IMPORTERS %d: %s\n' "${#P[@]}" "${P[*]#"$M"/}"
  go -C packages/envoy vet "${P[@]}"; report VET_none $?
  go -C packages/envoy vet -tags testhooks "${P[@]}"; report VET_testhooks $? ;;
test) go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 20m $(printf './%s ' "${own[@]:0:7}") 2>&1 | shown | cut -c1-600; report TEST "${PIPESTATUS[0]}" ;;
race) CGO_ENABLED=1 go -C packages/envoy test -race -tags testhooks -count=1 -timeout 20m ./internal/login/people/... ./internal/cipher/closer/... 2>&1 | shown | cut -c1-600; report RACE "${PIPESTATUS[0]}" ;;
importers) mapfile -t P < <(importers | grep -vx "$M/internal/dispatch/api" | grep -vxF "$(printf '%s\n' "${own[@]/#/$M/}")"); go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 25m "${P[@]}" 2>&1 | grep -E "^(ok|FAIL|panic|---)|^ +--- FAIL|_test\.go:[0-9]+: " | grep -vE "> (POST|PUT|GET|DELETE) |< [0-9]{3}" | cut -c1-400 | tail -n 150; report IMPORTERS "${PIPESTATUS[0]}" ;;
live) go -C packages/envoy test -tags testhooks -count=1 -timeout 25m -v -run "${REVA_LIVE:?}" ./cmd/cipherd 2>&1 | grep -E '^(---|===.*FAIL|FAIL|ok|panic)|^\s+(---|[a-z_]+_test\.go:[0-9]+: )' | grep -vE '> (POST|PUT|GET|DELETE) |< [0-9]{3}' | cut -c1-500; report LIVE "${PIPESTATUS[0]}" ;;
faults) bash wipcheck/people-f4cuts-why.sh ${REVA_FAULTS:?}; report FAULTS $? ;;
gazelle) bash wipcheck/people-f4cuts-gazelle.sh; report GAZELLE $? ;;
esac; done
printf 'REVA_RUN_EXIT %d\n' "$bad"; exit "$bad"
