#!/usr/bin/env bash
# slash-callers.sh - c-html-unquoted-slash's caller comparison (README.md, "The unquoted-slash
# callers"): the inputs of slash-inputs.ts (the shared rollout trees at the head and the reader rows) through every server caller
# (run.sh's stage 2: pmdoc at the base beside pmdoc at the head) and every browser caller
# (callers/web/browser-callers.ts, run in each revision's own page), each row's answers side by
# side (slash-rows.ts). It never reads a stored text. --inputs runs inputs of your own ({id, source,
# md} or {id, source, tree} lines, such as the line-ending classes' examples) through the same
# callers in place of the slash inputs.
#
#   bash slash-callers.sh --base <rev> [--head <rev|dir>] [--inputs <file.jsonl>] [--out <dir>]
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(git -C "$tool" rev-parse --show-toplevel)
base="" head="" inputs="" out=""
while [ $# -gt 0 ]; do
  case $1 in
    --base) base=$2; shift 2 ;;
    --head) head=$2; shift 2 ;;
    --inputs) inputs=$2; shift 2 ;;
    --out) out=$2; shift 2 ;;
    *) echo "slash-callers.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done
[ -n "$base" ] || { echo "slash-callers.sh: --base <revision> is required" >&2; exit 2; }
out=${out:-$(mktemp -d "${TMPDIR:-/tmp}/slash-callers.XXXXXX")}
mkdir -p "$out/sets"
shards=1
engine=auto
worktrees=()
source "$tool/lib.sh"
copied=()
cleanup() {
  local tree file
  for file in "${copied[@]}"; do rm -f "$file"; done
  for tree in "${worktrees[@]}"; do git -C "$repo" worktree remove --force "$tree" 2> /dev/null || true; done
}
trap cleanup EXIT

if [ -z "$head" ]; then
  head_tree=$repo
elif [ -d "$head" ]; then
  head_tree=$(cd "$head" && pwd)
else
  checkout head "$head"
  head_tree=$out/head-worktree
fi
checkout browser-base "$base"

own=()
if [ -n "$inputs" ]; then
  cp "$inputs" "$out/inputs.jsonl"
  own=(--own-inputs)
else
  bun "$tool/collect-inputs.ts" --root "$head_tree" --out "$out/sets" --sets inventories
  jq -c 'select(.source | startswith("probe:html-slash"))' "$out/sets/inventories.jsonl" > "$out/inputs.jsonl"
fi
echo "slash-callers.sh: $(wc -l < "$out/inputs.jsonl") inputs" >&2

bash "$tool/run.sh" --base "$base" --head "$head_tree" --stage 2 --inputs "$out/inputs.jsonl" \
  --out "$out/server" > "$out/server-report.txt"

# Each revision's page runs the caller file as one of its own tests, with the page tests' DOM.
browser_dump() { # <tree> <out>
  local test=$1/packages/dispatch/web/src/zz-engine-parity-browser-callers.test.ts
  cp "$tool/callers/web/browser-callers.ts" "$test"
  copied+=("$test")
  (cd "$1/packages/dispatch" && bun run build:contracts > "$2.contracts.log" 2>&1 &&
    ENGINE_PARITY_INPUT=$out/inputs.jsonl ENGINE_PARITY_OUTPUT=$2 \
    bun test --timeout 600000 --preload ./web/src/__tests__/register-dom.ts \
      --preload ./web/src/__tests__/setup.ts ./web/src/zz-engine-parity-browser-callers.test.ts) \
    > "$2.log" 2>&1 || { echo "slash-callers.sh: the browser callers failed ($2.log)" >&2; tail -n 30 "$2.log" "$2.contracts.log" >&2; exit 1; }
  rm -f "$test"
}
browser_dump "$out/browser-base-worktree" "$out/browser-base.jsonl"
browser_dump "$head_tree" "$out/browser-head.jsonl"

bun "$tool/slash-rows.ts" --root "$head_tree" --inputs "$out/inputs.jsonl" \
  --server-base "$out/server/base.jsonl" --server-head "$out/server/candidate.jsonl" \
  --browser-base "$out/browser-base.jsonl" --browser-head "$out/browser-head.jsonl" \
  --out "$out/rows.jsonl" "${own[@]}"
