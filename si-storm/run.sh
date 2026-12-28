#!/usr/bin/env bash
# From the repository root, with this directory at si-storm/: builds main's auth service, the one whose login has a database of its own, and the list's, and times the sign-ins.
set -uo pipefail
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
R=$PWD; S=$R/si-storm; B=$(mktemp -d); E=$R/packages/envoy
. "$S/refs"
echo "nproc $(nproc); nofile $(ulimit -Hn)"
tree() { git cat-file -e "$2^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$2" || exit 3; git worktree add -q --detach "$B/$1-tree" "$2" || exit 3; }
tree main "$STORM_MAIN"; tree layer "$STORM_LAYER"
build() { go -C "$1/packages/envoy" build -tags cipher_test_time_unit "${@:3}" -o "$B/$2" ./cmd/cipherd || exit 4; echo "built $2"; }
build "$B/main-tree" main; build "$B/layer-tree" layer
build "$R" list -ldflags "-X main.nativeGrantBuild=native.fixture.SESSION.>"
printf '{"Replace":{"%s":"%s","%s":"%s"}}\n' "$E/cmd/cipherd/zz_storm_test.go" "$S/zz_storm_test.go.txt" "$E/internal/testnats/zz_direct.go" "$S/zz_direct.go.txt" > "$B/overlay.json"
go -C "$E" test -c -overlay "$B/overlay.json" -o "$B/storm.test" ./cmd/cipherd || exit 6
ulimit -n "$(ulimit -Hn)"
sides=""; for n in ${STORM_ONLY:-main layer list}; do sides="$sides $n=$B/$n"; done
one() { (cd "$E/cmd/cipherd" && STORM_SIDES="$sides" "$B/storm.test" -test.run '^TestZZStorm$' -test.timeout 120m -test.v 2>&1) | grep -E '^STORM|^---|^FAIL|^PASS|panic|_test\.go:[0-9]+: |^ {4,}[A-Za-z]|goroutine 1 |"level":"ERROR"|level=ERROR|fatal' | cut -c1-1000; return "${PIPESTATUS[0]}"; }
STORM_SESSIONS=300 STORM_ROUNDS=1 one || exit 7
one
