#!/usr/bin/env bash
# people-ends-check.sh 'CHANGED PACKAGES' 'TESTED PACKAGES' [FAULT...]: vet of the changed packages and of each that imports one, in both build modes, the tests, and the named faults
set -uo pipefail
export GOMAXPROCS=8
changed=$1 tested=$2; shift 2
printf 'ENDS_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'ENDS_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
M=github.com/sjawhar/envoy
mapfile -t vetted < <(go -C packages/envoy list -tags testhooks -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
  awk -v m="$M" -v c="$changed" 'BEGIN { n = split(c, k, " "); for (i = 1; i <= n; i++) { sub(/^\./, m, k[i]); want[k[i]] = 1 } }
    { for (i = 1; i <= NF; i++) if ($i in want) { print $1; next } }')
printf 'ENDS_VETTED %d: %s\n' "${#vetted[@]}" "${vetted[*]#"$M"/}"
[ "${#vetted[@]}" -gt 0 ] || { report VETTED 1; exit 1; }
mapfile -t plain < <(go -C packages/envoy list -e -f "{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}" "${vetted[@]}"); go -C packages/envoy vet "${plain[@]}"; report VET_none $?
go -C packages/envoy vet -tags testhooks "${vetted[@]}"; report VET_testhooks $?
go -C packages/envoy test -tags testhooks -count=1 -p 4 -timeout 20m $tested 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$'; report TEST "${PIPESTATUS[0]}"
[ -z "${ENDS_NAMED:-}" ] || { go -C packages/envoy test -tags testhooks -count=1 -v -run "$ENDS_NAMED" ${ENDS_NAMED_IN:-$tested} 2>&1 | grep -E '^\s*--- |^ok|^FAIL|_test.go:[0-9]+:|^panic' | cut -c1-900; report NAMED "${PIPESTATUS[0]}"; }
[ $# = 0 ] || { bash wipcheck/why.sh "$@"; report FAULTS $?; }
printf 'ENDS_RUN_EXIT %d\n' "$bad"; exit "$bad"
