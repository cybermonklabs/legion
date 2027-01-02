#!/bin/bash
# usage: built.sh <HH:MM> <envoy run> <daemon run>: returns when both have compiled, when one shows a compile error, or at the time
cd "$(dirname "$0")"; x() { tr -d '\026' < rt-one-$1.log 2>/dev/null | grep -aE '^(ENVOY|DAEMON)-(BUILT|OK)$|^[a-z./_0-9+{}-]+\.go:[0-9]+:[0-9]+: |^LEGION_REMOTE_TEST_EXIT=[1-9]' | sort -u; }
while [ "$(date -u +%H:%M)" \< "$1" ]; do a=$(x $2); b=$(x $3); grep -qE '\.go:|EXIT=' <<<"$a$b" && break; [ -n "$a" ] && [ -n "$b" ] && break; sleep 4; done; echo "$2: $a"; echo "$3: $b"; date -u +%T
