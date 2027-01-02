#!/usr/bin/env bash
set -uo pipefail
src=$1 here=$2 part=$3
cd "$src/packages/envoy"
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
D=./internal/dispatch
tests() { go test -tags testhooks -count="$1" -timeout 20m ./checks/marks $D/marks 2>&1
  go test -tags testhooks -count="$1" -timeout 20m $D/store -run 'Snooz|Pins|PinnedItems|PastTheMarks|RowWithoutAPart|UserThreads' 2>&1
  go test -tags testhooks -count="$1" -timeout 20m $D/api/tests/asks $D/api/tests/inbox $D/api/tests/requests $D/api/tests/routes $D/api/tests/conversations -run 'Snooz|AskMark|PageOfMarks|IssueState|Pinned|UserState|V2Marks|V2BulkMarks|AMentionInA' 2>&1; }
times=1; [ "$part" = 0 ] && times=5; echo "=== the tests as they are, $times times"; time tests "$times" | grep -vE '^(=== |--- PASS|PASS$)' | cut -c1-300 | tail -n 40
python3 "$here/mutants.py" list | awk -v p="$part" 'p == "x" ? /^x / : !/^x / && NR % 3 == p' | while read -r name; do
  python3 "$here/mutants.py" apply "$name" || { echo "MUTANT $name: not applied"; continue; }
  out=$(tests 1); killed=$(grep -oE '^ *--- FAIL: [^ ]+' <<<"$out" | sed 's/.*FAIL: //' | grep -v / | sort -u | tr '\n' ' ')
  if grep -q 'build failed' <<<"$out"; then echo "MUTANT $name: does not build"; grep -m3 'vet:\|\.go:' <<<"$out"; elif [ -n "$killed" ]; then echo "MUTANT $name: killed by $killed"; else echo "MUTANT $name: SURVIVED"; grep -E '^(ok|FAIL|panic)' <<<"$out" | head -n 8; fi
  python3 "$here/mutants.py" undo "$name"
done
