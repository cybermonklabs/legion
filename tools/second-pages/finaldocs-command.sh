set -uo pipefail
[[ -n ${DISPATCH_TEST_DATABASE_URL:-} ]] || { echo 'no database'; exit 1; }
export BROKER_TEST_DATABASE_URL=$DISPATCH_TEST_DATABASE_URL GOFLAGS=-p=3
root=$(git rev-parse --show-toplevel) || exit 1
cd "$root" || exit 1
summary=() status=0
stage() {
	local name=$1 rc; shift
	printf '\n===== %s\n' "$name"
	"$@"; rc=$?
	summary+=("STAGE $name EXIT $rc")
	((rc == 0)) || status=1
	return "$rc"
}
finish() { printf '\n===== summary\n'; printf '%s\n' "${summary[@]}"; echo "MERGED CHECK STATUS $status"; exit "$status"; }
[[ $(git rev-parse HEAD) == d1af24ebc0985e62dac8a783d649dcf0880b13f0 ]] || { echo "HEAD is $(git rev-parse HEAD)"; exit 1; }
cd "$root/packages/envoy" || exit 1
work=$(mktemp -d "${TMPDIR:-/tmp}/merged.XXXXXX") || exit 1
export GOWORK=off GOTOOLCHAIN=go1.27.5
formatted() { local names; names=$(gofmt -l internal/dispatch/docs internal/dispatch/pmdoc internal/dispatch/store cmd/dispatch internal/contracts) || return 1; [[ -z $names ]] || { echo "$names"; return 1; }; }
stage gofmt formatted
stage fork go list -m -f '{{.Replace.Path}} {{.Replace.Version}}' github.com/reearth/ygo
stage build go build -gcflags=-e ./... || finish
stage build-testhooks go build -tags testhooks -gcflags=-e ./internal/dispatch/... ./cmd/dispatch/... || finish
stage tests-with-hooks go test -vet=off -tags testhooks -count=1 -run '^$' -gcflags=-e ./internal/dispatch/... ./cmd/dispatch || finish
suite() {
	local name=$1 rc log="$work/$1.txt"; shift
	go test -tags testhooks -count=1 -timeout 20m -v "$@" >"$log" 2>&1; rc=$?
	grep -a -E '^ *--- (FAIL|SKIP)|^(ok|FAIL|panic|fatal error)' "$log"; echo "passed: $(grep -a -cE '^ *--- PASS' "$log")"
	((rc == 0)) && return 0
	awk '/^ *--- FAIL: / && NR == FNR { f[$3] = 1 } NR == FNR { next } /^ *(===|---) / { t = $3; next } (t in f) && /_test\.go:[0-9]+: / && !/storetest: / && n[t]++ < 25 { print t " | " $0 }' "$log" "$log" | cut -c1-700
	grep -a -nE -m1 -A60 '^(panic|fatal error): ' "$log" | cut -c1-300
	return "$rc"
}
stage tests-without-hooks go test -vet=off -count=1 -run '^$' -gcflags=-e ./internal/dispatch/docs ./internal/dispatch/pmdoc ./cmd/dispatch
stage vet go vet ./internal/dispatch/docs ./internal/dispatch/pmdoc ./cmd/dispatch
stage vet-testhooks go vet -tags testhooks ./internal/dispatch/docs ./internal/dispatch/pmdoc ./cmd/dispatch ./internal/dispatch/api/tests/documents ./internal/dispatch/store
stage older-database suite older-database -run '^TestWindowMembershipRepairEndsAfterTheOlderTriggersStop$' ./internal/dispatch/docs
stage memory suite memory -run '^TestARefusedPageUpdateLeavesNoMemoryInTheOpenDocument$' ./internal/dispatch/docs
stage docs suite docs -timeout 50m -skip '^TestARefusedPageUpdateLeavesNoMemoryInTheOpenDocument$' ./internal/dispatch/docs/...
finish
