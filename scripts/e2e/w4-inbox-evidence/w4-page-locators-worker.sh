#!/usr/bin/env bash
set -euo pipefail
out=/work/results
inputs=${RT_INPUTS:-/work/in}
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 7723b7bb9940fb53160baed42a8158879c122b7c
git apply --cached --whitespace=nowarn "$inputs/source.patch"
git apply --whitespace=nowarn "$inputs/source.patch"
git write-tree | tee "$out/tree.txt"
test "$(git write-tree)" = "${W4_EXPECTED_TREE:?}"
git diff --exit-code
/work/bin/rt-npm-cache bun install --frozen-lockfile
cd packages/dispatch
bun run build:contracts
cases='^(Blocked on you counts the reader.s own questions|picking another person lists their questions|the Assignee panel counts a person only|Inbox puts every ask waiting on the viewer|a snooze whose moment has passed|while an Assignee pick.s read is out|the people are read on the assignee control.s first open|an address without .assignee= lists the reader.s own questions|the assignee control.s trigger counts a selection of several)'
status=0
bun run test:web web/src/features/inbox/Inbox.test.tsx -t "$cases" 2>&1 | tee "$out/unit.log" || status=$?
printf 'list-locators\t%s\n' "$status" | tee "$out/stages.tsv"
((status == 0)) || exit "$status"
test "$(awk '/^\(pass\)/ {n++} END {print n+0}' "$out/unit.log")" = 9
