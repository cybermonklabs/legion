#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-controls: the change does not apply"; exit 3; }
names='hold-kept-without-cause rederive-per-session unavailable-not-rederived rederive-error-ends-hold held-rebuild-markers-into-held-session held-rebuild-markers-dropped hold-leaves-queued-writes ack-before-hold-batch commit-at-rebuild-start commit-settles-restore decision-held-as-final omitted-source-decided'
for c in $names; do
	p=packages/envoy/internal/fanout/controls/$c.patch
	echo "##### $c"
	git apply --whitespace=nowarn "$p" || { echo "CONTROL-APPLY-FAILED $c"; continue; }
	grep -E '^  go -C packages/envoy test ' "$p" >/tmp/cmds.txt
	while read -r cmd; do
		echo "=== $cmd"
		start=$(date +%s)
		eval "$cmd" </dev/null >/tmp/out.txt 2>&1
		grep -E '^(--- FAIL|--- PASS|ok |FAIL|panic:)' /tmp/out.txt | head -20
		grep -E '_test\.go:[0-9]+:' /tmp/out.txt | head -3 | cut -c1-300
		echo "(took $(($(date +%s) - start))s)"
	done </tmp/cmds.txt
	git apply -R --whitespace=nowarn "$p" || { echo "CONTROL-REVERT-FAILED $c"; exit 4; }
done
echo "remote-controls: done"
