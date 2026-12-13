#!/usr/bin/env bash
set -euo pipefail
head=""
while [ $# -gt 0 ]; do
  case $1 in
    --head) head=$2; shift 2 ;;
    *) echo "display-policies.test.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$head" ] || { echo "display-policies.test.sh: --head <dir> is required" >&2; exit 2; }
tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
out=$(mktemp -d "${TMPDIR:-/tmp}/display-policies.XXXXXX")
shards=1 engine=auto worktrees=()
source "$tool/lib.sh"
trap 'rm -rf "$out"' EXIT
build_dump head "$head" cgo
bun -e '
  import { readFileSync } from "node:fs";
  const root = process.argv[1], tool = process.argv[2];
  const placement = JSON.parse(readFileSync(`${root}/packages/envoy/internal/dispatch/pmdoc/testdata/display-reading-placement.json`, "utf8"));
  for (const row of placement.rows) console.log(JSON.stringify({ id: row.name, source: "fixture:display-placement", md: row.markdown }));
  for (const file of ["block-cuts.jsonl", "doc-callers.jsonl"]) process.stdout.write(readFileSync(`${tool}/fixtures/${file}`, "utf8"));
  console.log(JSON.stringify({ id: "display:soft-break-html", source: "fixture:display", md: "First.\nSecond <!-- hidden --> <em>word</em>.\n" }));
  console.log(JSON.stringify({ id: "display:refused-directive", source: "fixture:display", md: ":::unknown\nWord.\n:::\n" }));
' "$head" "$tool" > "$out/inputs.jsonl"
go_dump "$out/head.test" "$out/inputs.jsonl" "$out/server.jsonl"
status=0
bun "$tool/display-policies-check.ts" "$head" "$out/inputs.jsonl" "$out/server.jsonl" || status=1
for control in without-misplaced strict-version; do
  result=0
  bun "$tool/display-policies-check.ts" "$head" "$out/inputs.jsonl" "$out/server.jsonl" "$control" \
    > "$out/$control.log" 2>&1 || result=$?
  if [ "$result" != 1 ]; then
    echo "FAIL display policy control $control: exit $result" >&2
    cat "$out/$control.log" >&2
    status=1
    continue
  fi
  if [ "$control" = without-misplaced ]; then
    for mode in latest version body; do
      if grep -q $'^difference\tdisplay_'"$mode"$'\texisting-placement-test:quote\t' "$out/$control.log"; then
        echo "ok display_$mode: removing displayMisplaced changes the quoted reading"
      else
        echo "FAIL display_$mode: removing displayMisplaced changed no quoted reading" >&2
        cat "$out/$control.log" >&2
        status=1
      fi
    done
  elif grep -q $'^difference\tdisplay_version\t' "$out/$control.log"; then
    echo "ok display_version: strict typed blocks change the reading"
  else
    echo 'FAIL display_version: strict typed blocks changed no reading' >&2
    cat "$out/$control.log" >&2
    status=1
  fi
done
exit "$status"
