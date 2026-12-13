#!/usr/bin/env bash
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
base="" head="" out=""
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    *) echo "doc-callers.test.sh: unknown argument" >&2; exit 2 ;;
  esac
done
: "${base:?--base is required}" "${ENGINE_PARITY_CALLER_DATABASE_URL:?a disposable test server is required}"
out=${out:-$(mktemp -d "${TMPDIR:-/tmp}/parity-controlled.XXXXXX")}
head=${head:-$(git -C "$tool" rev-parse --show-toplevel)}
bash "$tool/run.sh" --base "$base" --head "$head" --stage 2 --counts-only --shards 1 \
  --inputs "$tool/fixtures/doc-callers.jsonl" --out "$out"
for build in base head; do
  echo "controlled fixture answers: $build"
  cat "$out/$build-docs.jsonl"
done
bun -e '
  import { readFileSync } from "node:fs";
  for (const build of ["base", "head"]) {
    const rows = readFileSync(`${process.argv[1]}/${build}-docs.jsonl`, "utf8").trim().split("\n").map(JSON.parse);
    if (rows.length !== 6) throw new Error("controlled fixture rows missing");
    for (const row of rows) for (const field of ["rebuild_tree", "rebuild_markdown", "approval_carry"]) {
      if (!row[field] || row[field].refusal) throw new Error(`${build} ${row.id} ${field} did not reach its final answer`);
    }
  }
' "$out"
printf '{"private-input":\n' > "$out/invalid.jsonl"
if env -u DISPATCH_TEST_DATABASE_URL_FROM DISPATCH_TEST_DATABASE_URL="$ENGINE_PARITY_CALLER_DATABASE_URL" \
  ENGINE_PARITY_INPUT="$out/invalid.jsonl" ENGINE_PARITY_OUT="$out/invalid-out.jsonl" \
  "$out/base-ops.test" -test.run '^TestEngineParityControlledDocs$' -test.count=1 \
  > "$out/invalid.log" 2>&1; then
  echo "controlled callers accepted malformed input" >&2
  exit 1
fi
grep -q 'input line 1 is no JSON object' "$out/invalid.log"
echo 'controlled callers: malformed input refused'
bash "$tool/controlled-requests.test.sh" "$out"
echo 'controlled callers: fixture run passed'
