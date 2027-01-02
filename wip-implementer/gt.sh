#!/bin/bash
# usage: gt.sh <clone> <module dir> <log> <go test args...>
export TMPDIR=/legion/scratch/tmp CGO_ENABLED=${CGO:-0}
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
clone=$1 mod=$2 log=$3; shift 3
cd "$TMPDIR/impl-10403/$clone/$mod" || exit 1
start=$(date +%s)
flock $TMPDIR/impl-10403/build.lock go test -vet=off "$@" > "$TMPDIR/impl-10403/$log" 2>&1
echo "exit $? after $(( $(date +%s) - start )) s"
grep -nE '^\s*--- |^(ok|FAIL|#|panic)|_test\.go:[0-9]+:|cannot|undefined|SKIP' "$TMPDIR/impl-10403/$log" | cut -c1-500 | head -${LINES_MAX:-60}
