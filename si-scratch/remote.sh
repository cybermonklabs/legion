#!/usr/bin/env bash
# usage, from the repository root, with this directory at si-scratch/: bash si-scratch/remote.sh
# Prints each command's output and its status, and exits 1 if one is not as expected.
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
S="$PWD/si-scratch"
A="$PWD/packages/envoy/internal/cipher/api"
printf '{"Replace":{"%s":"%s"}}\n' "$A/handlers_session_path.go" "$S/handlers_before.go.txt" >"$S/before.json"
printf '{"Replace":{"%s":"%s"}}\n' "$A/zz_use_test.go" "$S/zz_use_test.go.txt" >"$S/use.json"
bad=0
step() { # <name> <expected status> <command...>
	local name="$1" want="$2"
	shift 2
	echo "=== $name: $*"
	"$@" 2>&1
	local rc=$?
	echo "=== $name rc=$rc (want $want)"
	[ "$rc" = "$want" ] || bad=1
}
step refusals 0 bash -c 'go -C packages/envoy run ./cmd/cipher-refgen --refusals ../.. | diff packages/envoy/cmd/cipher-refgen/testdata/refusals.json -'
step vet 0 go -C packages/envoy vet ./internal/cipher/api ./internal/cipher/config ./internal/cipher/natscallout ./natsgrant ./listenerwire/native ./cmd/cipher-refgen
step paths 0 go -C packages/envoy test -count=1 -v -run 'SessionsPath|SessionInThePath|NoSessionHas|StoredPath|ChangedSessions|InvalidChange|AnyPath|StoreThatCannot|RefusesNoMove|RouteDoesNotKnow|RepeatAfterARestore' ./internal/cipher/api
step red 1 go -C packages/envoy test -overlay "$S/before.json" -count=1 -run '^TestTheOperatorsRepeatAfterARestoreReachesTheStore$' ./internal/cipher/api
step use 0 go -C packages/envoy test -overlay "$S/use.json" -count=1 -v -run '^TestZZUse$' ./internal/cipher/api
step others 0 go -C packages/envoy test -count=1 ./internal/cipher/config ./natsgrant ./natslayout/... ./listenerwire/native ./cmd/cipher-refgen
step infra 0 go -C packages/envoy/infra test -count=1 -run '^TestTheRigAdmitsEveryServiceKind$' ./core
step api 0 go -C packages/envoy test -count=1 -timeout 30m ./internal/cipher/api
exit "$bad"
