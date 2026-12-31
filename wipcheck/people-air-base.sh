#!/usr/bin/env bash
# people-air-base.sh BASE PACKAGE: the failing tests of one package here and at BASE, side by side
set -uo pipefail
export GOMAXPROCS=8
base=$1 package=$2
printf 'AIR_BASE_HEAD %s\n' "$(git rev-parse HEAD)"
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$base" || exit 9
git worktree add -q --detach /tmp/air-base "$base" || exit 9
run() { go -C "$1/packages/envoy" test -tags testhooks -count=1 -timeout 25m "$package" >"$2" 2>&1; printf 'AIR_%s_EXIT %d\n' "$3" $?; grep -oE '^--- FAIL: Test[A-Za-z0-9_]+' "$2" | sort -u >"$2.names"; printf 'AIR_%s_FAILING %d\n' "$3" "$(wc -l <"$2.names")"; }
run . /tmp/here.log HERE
run /tmp/air-base /tmp/there.log BASE
printf 'AIR_ONLY_HERE: %s\n' "$(comm -23 /tmp/here.log.names /tmp/there.log.names | tr '\n' ' ')"
printf 'AIR_ONLY_BASE: %s\n' "$(comm -13 /tmp/here.log.names /tmp/there.log.names | tr '\n' ' ')"
printf 'AIR_NAMES_SO_PEERPIDFD %d\n' "$(grep -c SO_PEERPIDFD /tmp/here.log)"
comm -23 /tmp/here.log.names /tmp/there.log.names | grep -q . && exit 1; exit 0
