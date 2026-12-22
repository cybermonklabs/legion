#!/usr/bin/env bash
# The tester's -race pilot at the control commit: one run of each arm that ARMS selects
# (job.sh), then W1's no-subscribe cell at -race -count=20. RT_STORE names the store command,
# RT_ARTIFACTS the output directory and RT_TREES the worktree directory, as job.sh reads them.
set -u
src=$PWD
art=${RT_ARTIFACTS:?set RT_ARTIFACTS to the output directory}
RUNS=1 bash "$src/tester8446-controls/job.sh"
series=$?

name=TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
log=$art/logs/w1-race-count20.log
start=$SECONDS
{
	printf 'GOFLAGS=%s\n' "${GOFLAGS-<unset>}"
	cmd=(env -u GOFLAGS CGO_ENABLED=1 go test -race -count=20 -timeout 60m -v -run "^$name\$" ./internal/bus/)
	printf 'in packages/envoy: %s\n' "${cmd[*]@Q}"
	(cd "$src/packages/envoy" && "${cmd[@]}")
} >"$log" 2>&1
code=$?
pass=$(grep -c -- "^--- PASS: $name " "$log")
races=$(grep -c '^WARNING: DATA RACE$' "$log")
printf 'w1 race count=20\texit=%s\tseconds=%s\tpass=%s (want 20); races=%s\n' "$code" "$((SECONDS - start))" "$pass" "$races" | tee -a "$art/summary.tsv"
stored=0
"$RT_STORE" put "$log" go/logs/w1-race-count20.log || stored=1
"$RT_STORE" put "$art/summary.tsv" go/summary.tsv || stored=1
[ "$series" = 0 ] && [ "$code" = 0 ] && [ "$pass" = 20 ] && [ "$races" = 0 ] && [ "$stored" = 0 ]
