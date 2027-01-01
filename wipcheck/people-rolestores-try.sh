#!/usr/bin/env bash
# people-rolestores-try.sh: vet in both modes of natsgrant and natscallout, and the tests of the nine stores' delete
set -uo pipefail
printf 'ROLES_TRY_HEAD %s\n' "$(git rev-parse HEAD)"
E=packages/envoy; stamp=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1; bad=0
report() { printf 'ROLES_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
go -C $E vet ./natsgrant/ ./internal/cipher/natscallout/ 2>&1 | cut -c1-400; report VET "${PIPESTATUS[0]}"
go -C $E vet -tags testhooks ./natsgrant/ ./internal/cipher/natscallout/ 2>&1 | cut -c1-400; report VET_TESTHOOKS "${PIPESTATUS[0]}"
go -C $E test -tags testhooks -ldflags="$stamp" -count=1 -timeout 5m ./natsgrant/ -run '^(TestOnlyTheOperatorDeletesTheRoleServicesStores|TestTheMovedStoreRowsAreHeldOnly|TestOperatorIsExactly)$' 2>&1 | cut -c1-600 | head -n 90; report GRANT "${PIPESTATUS[0]}"
go -C $E test -tags testhooks -ldflags="$stamp" -count=1 -timeout 5m ./internal/cipher/natscallout/ -run '^TestTheOperatorDeletesTheRoleServicesStores$' -v 2>&1 | grep -v '^\[' | cut -c1-600 | head -n 90; report SERVER "${PIPESTATUS[0]}"
printf 'ROLES_TRY_EXIT %d\n' "$bad"; exit "$bad"
