#!/usr/bin/env bash
# people-nohub-left-vet.sh: vet of the module in both build modes, the tests of the settings, and each row of the two tests alone in a process of its own
set -uo pipefail
bad=0; report() { printf 'LEFT_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
for tags in none testhooks; do go -C packages/envoy vet -tags "$tags" ./... 2>&1 | grep -v '^go: downloading' | cut -c1-300 | head -40; report "VET_$tags" "${PIPESTATUS[0]}"; done
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/config ./cmd/cipher-refgen 2>&1 | tail -20 | cut -c1-400; report CONFIG "${PIPESTATUS[0]}"
one() { go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run "^$1\$/^$2\$" ./cmd/cipherd > /tmp/one.log 2>&1; rc=$?; grep -E '^ +--- |login_database_live_test\.go:[0-9]+: ' /tmp/one.log | cut -c1-400; [ "$(grep -cE "^ +--- PASS: $1/$2 " /tmp/one.log)" = 1 ] || rc=1; report "ALONE_$2" "$rc"; }
for row in new with-a-stored-path moved-to-legacy moved-to-native with-a-held-list an-older-program; do one TestACopyWithoutAHubTellsEachSessionThePathThatACopyAtTheHubTells "$row"; done
for row in new with-a-stored-path moved; do one TestDuringARestoreACopyWithoutAHubAnswersAsACopyAtTheHub "$row"; done
printf 'LEFT_VET_EXIT %d\n' "$bad"; exit "$bad"
