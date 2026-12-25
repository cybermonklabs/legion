#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-controls: the change does not apply at $(git rev-parse HEAD)"; exit 3; }
echo "remote-controls: applied $(git diff --stat | tail -1)"
for c in wake-dropped wake-ignores-presence wake-private-on-public-lane wake-projectless-names-subject wake-lane-from-raw-project wake-on-shared-lane wake-refusal-not-counted owed-wake-in-memory wake-session-as-text lag-gauge-other-label lag-gauge-padded-label lag-gauge-keeps-released-series lag-gauge-not-stored-time lag-gauge-delivered-only lag-gauge-reads-only-at-acquisition router-reads-partition-contexts takeover-drops-authority; do
	p=packages/envoy/internal/fanout/controls/$c.patch
	echo "### $c"
	if ! git apply "$p"; then echo "   -> APPLY FAILED"; continue; fi
	sed -n '1,/^$/p' "$p" | grep '^  go -C packages/envoy test ' | while IFS= read -r cmd; do
		cmd=${cmd#  }
		echo "== $cmd"
		got=$(eval "$cmd" 2>&1)
		echo "$got" | grep -E '^\s*(--- |ok|FAIL|panic)|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | head -20
		if echo "$got" | grep -q '^--- FAIL' && ! echo "$got" | grep -q 'panic: test timed out'; then
			echo "   -> FAILS as required"
		else
			echo "   -> DID NOT FAIL"
		fi
	done
	git apply -R "$p"
done
