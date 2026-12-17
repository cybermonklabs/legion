#!/usr/bin/env bash
# Run TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent in separate invocations of main's and
# the fixed test binary, alternating, each building its own corpus template, and print each run's
# table of walk counts and its result.
set -u
main=$1
fix=$2
rounds=${3:-4}
out=$(mktemp -d)
echo "logs in $out"
cd /home/sami/src/legion-cut-control-ratio/packages/envoy/internal/dispatch/api || exit 1
for round in $(seq "$rounds"); do
	for side in main fix; do
		binary=$main
		[ "$side" = fix ] && binary=$fix
		log=$out/$side-$round.log
		DISPATCH_TEST_DATABASE_URL='postgres://postgres:dispatch@127.0.0.1:43061/postgres?sslmode=disable&application_name=zzcutratio' \
			systemd-run --user --scope -q -p MemoryMax=16G "$binary" -test.run '^TestASearchAtACutReadsNoMoreBlocksPerArmThanThePresent$' -test.count=1 -test.v -test.timeout 60m >"$log" 2>&1
		echo "== $side round $round exit $?"
		grep -E '^\s+(issue|document|comment|ask|message)\s+[0-9]+' "$log"
		grep -E '^--- (PASS|FAIL)|over [0-9]+' "$log"
	done
done
