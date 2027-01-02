#!/bin/bash
# usage: one.sh <commit> <name> <runner args...>: one remote run; appends its result to one.sum
cd "$(dirname "$0")"; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; c=$1 n=$2; shift 2
for try in 1 2; do "$LEGION_REMOTE_TEST" --ref $c "$@" --out rt-one-$n.log > rt-one-$n.log.client 2>&1; r=$?; case $r in 0|3|78) break;; esac; sleep 20; done
t=$(tr -d '\026' < rt-one-$n.log 2>/dev/null); echo "$(date -u +%T) $n exit $r: passed $(grep -acE '^//.*PASSED in|^//.*\(cached\) PASSED' <<<"$t") $(grep -aoE '(ENVOY|DAEMON)-OK' <<<"$t" | head -1) $(grep -aE '^//.*(FAILED|TIMEOUT)' <<<"$t" | sort -u | sed -E 's/ +/ /g;s/^/RED /' | tr '\n' ';' | cut -c1-600)" >> one.sum
