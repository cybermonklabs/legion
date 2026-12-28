#!/usr/bin/env bash
# From the repository root, with this directory at si-storm/: builds main's and the head's auth service and times the sign-ins.
set -uo pipefail
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
R=$PWD; S=$R/si-storm; B=$(mktemp -d); E=$R/packages/envoy
echo "nproc $(nproc); nofile $(ulimit -Hn)"
git cat-file -e "$STORM_BASE^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$STORM_BASE" || exit 3
git worktree add -q --detach "$B/base" "$STORM_BASE" || exit 3
git -C "$B/base" log --oneline -1
build() { go -C "$1/packages/envoy" build -tags cipher_test_time_unit -o "$B/$2" ./cmd/cipherd || exit 4; echo "built $2"; }
build "$B/base" main; build "$R" head
P=$E/cmd/cipherd/session_paths_boot.go; Q=$E/internal/cipher/sessionpath/store.go
cp "$P" "$B/boot.go"; cp "$Q" "$B/store.go"
grep -q '^const sessionPathPoolSize = 8$' "$P" || exit 5
sed -i 's/^const sessionPathPoolSize = 8$/const sessionPathPoolSize = 1/' "$P"; build "$R" pool1
grep -c '^	for {$' "$Q"
for ms in ${STORM_SLOW:-}; do
	cp "$B/store.go" "$Q"
	awk -v ms="$ms" '/^func \(s Store\) Admit\(/{f=1} {print} f && /^\tfor \{$/{print "\t\tif _, err := s.Pool.Exec(ctx, `select pg_sleep(" ms/1000 ")`); err != nil {\n\t\t\treturn Admission{}, &Refused{Code: RefusedTryAgain}, err\n\t\t}"; f=0}' "$Q" > "$B/slow.go" && cp "$B/slow.go" "$Q"
	build "$R" "slow$ms"
done
cp "$B/boot.go" "$P"; cp "$B/store.go" "$Q"
printf '{"Replace":{"%s":"%s","%s":"%s"}}\n' "$E/cmd/cipherd/zz_storm_test.go" "$S/zz_storm_test.go.txt" "$E/internal/testnats/zz_direct.go" "$S/zz_direct.go.txt" > "$B/overlay.json"
go -C "$E" test -c -overlay "$B/overlay.json" -o "$B/storm.test" ./cmd/cipherd || exit 6
ulimit -n "$(ulimit -Hn)"
sides=""; for n in ${STORM_NAMES:-main head pool1}; do sides="$sides $n=$B/$n"; done
(cd "$E/cmd/cipherd" && STORM_SIDES="$sides" "$B/storm.test" -test.run '^TestZZStorm$' -test.timeout 120m -test.v 2>&1) | grep -E '^STORM|^---|^FAIL|^PASS|panic|_test\.go:[0-9]+: |^ {4,}[A-Za-z]|goroutine 1 ' | cut -c1-400
exit "${PIPESTATUS[0]}"
