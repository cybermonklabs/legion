#!/usr/bin/env bash
set -euo pipefail
head="" boundaries=0
while [ $# -gt 0 ]; do
  case $1 in
    --head) head=$2; shift 2 ;;
    --boundaries) boundaries=1; shift ;;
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
  if (process.argv[3] === "1") {
    const reading = ":::reading{#r1}\nA reading.\n:::\n";
    const rows = [
      { id: "display-boundary:nothing-drawn", md: `${reading}\n<!-- hidden -->\n\nAfter.\n` },
      { id: "display-boundary:formatted-neighbours", md: `Before **kept**.\n\n${reading}\n<!-- hidden -->\n\nAfter *kept*.\n` },
      { id: "display-boundary:authored-empty-paragraph", md: `${reading}\n<span data-proof="authored"></span>\n\nAfter.\n` },
      ...[100, 101].map((depth) => ({
        id: `display-boundary:inline-${depth}`,
        md: `${"**".repeat(depth)}x${"**".repeat(depth)}`,
        displayRefusal: depth === 101,
      })),
    ];
    for (const row of rows) console.log(JSON.stringify({ ...row, source: "fixture:display-boundaries", observe: true }));
  } else {
    const placement = JSON.parse(readFileSync(`${root}/packages/envoy/internal/dispatch/pmdoc/testdata/display-reading-placement.json`, "utf8"));
    for (const row of placement.rows) console.log(JSON.stringify({ id: row.name, source: "fixture:display-placement", md: row.markdown }));
    for (const file of ["block-cuts.jsonl", "doc-callers.jsonl"]) process.stdout.write(readFileSync(`${tool}/fixtures/${file}`, "utf8"));
    console.log(JSON.stringify({ id: "display:soft-break-html", source: "fixture:display", md: "First.\nSecond <!-- hidden --> <em>word</em>.\n" }));
    console.log(JSON.stringify({ id: "display:refused-directive", source: "fixture:display", md: ":::unknown\nWord.\n:::\n" }));
  }
' "$head" "$tool" "$boundaries" > "$out/inputs.jsonl"
go_dump "$out/head.test" "$out/inputs.jsonl" "$out/server.jsonl"
build=$(git -C "$head" rev-parse HEAD)
printf 'server-build\t%s\t' "$build"
sha256sum "$out/head.test"
status=0
for kind in host headless; do
  bun "$tool/display-policies-check.ts" "$head" "$out/inputs.jsonl" "$out/server.jsonl" "$kind" "$build" || status=1
  [ "$boundaries" != 1 ] || continue
  for control in without-misplaced strict-version; do
    result=0
    log=$out/$kind-$control.log
    bun "$tool/display-policies-check.ts" "$head" "$out/inputs.jsonl" "$out/server.jsonl" "$kind" "$build" "$control" \
      > "$log" 2>&1 || result=$?
    if [ "$result" != 1 ]; then
      echo "FAIL $kind $build display policy control $control: exit $result" >&2
      cat "$log" >&2
      status=1
      continue
    fi
    if [ "$control" = without-misplaced ]; then
      for mode in latest version body; do
        if grep -q $'^difference\t'"$kind"$'\t'"$build"$'\tdisplay_'"$mode"$'\texisting-placement-test:quote\t' "$log"; then
          echo "ok $kind $build display_$mode: removing displayMisplaced changes the quoted reading"
        else
          echo "FAIL $kind $build display_$mode: removing displayMisplaced changed no quoted reading" >&2
          cat "$log" >&2
          status=1
        fi
      done
    elif grep -q $'^difference\t'"$kind"$'\t'"$build"$'\tdisplay_version\t' "$log"; then
      echo "ok $kind $build display_version: strict typed blocks change the reading"
    else
      echo "FAIL $kind $build display_version: strict typed blocks changed no reading" >&2
      cat "$log" >&2
      status=1
    fi
  done
done
exit "$status"
