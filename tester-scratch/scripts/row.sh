#!/usr/bin/env bash
# row.sh <label> <package> <pattern> [go test args...]; runs in $SRC/packages/envoy (default: tester scratch copy)
set -uo pipefail
T=/legion/scratch/tmp/infra9586-tester
SRC=${SRC:-$T/src}
label=$1 pkg=$2 pat=$3; shift 3
cd "$SRC/packages/envoy"
export GOWORK=off DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
export TESTNATS_SERVER_2_10_29=/legion/scratch/tmp/wstream.i4d3/nats-server-v2.10.29-linux-amd64/nats-server
echo "cd $PWD && go test $* -count=1 -json -run '$pat' $pkg" >"$T/runs/$label.command"
start=$(date +%s)
go test "$@" -count=1 -json -run "$pat" "$pkg" >"$T/runs/$label.json" 2>"$T/runs/$label.stderr"
code=$?
bash scripts/database-skips.sh --report "$T/runs/$label.json" -run="$pat" --package "github.com/sjawhar/envoy/$(p=${pkg#./}; echo ${p%/})" >"$T/runs/$label.skips" 2>&1
counts=$(jq -r 'select(.Test != null and (.Test|contains("/")|not) and (.Action=="pass" or .Action=="fail" or .Action=="skip")) | .Action' "$T/runs/$label.json" | sort | uniq -c | tr '\n' ' ')
fails=$(jq -r 'select(.Test != null and .Action=="fail") | .Test' "$T/runs/$label.json" | sort -u | tr '\n' ' ')
echo "$label exit=$code secs=$(( $(date +%s)-start )) $(tail -n1 "$T/runs/$label.skips") | $counts| fails: $fails" | tee "$T/runs/$label.summary"
