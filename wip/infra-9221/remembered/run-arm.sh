#!/usr/bin/env bash
set -euo pipefail

if (( $# < 3 || $# > 4 )); then
  printf 'usage: bash %s before-feature|before-clear|final /absolute/checkout /absolute/output [--widths]\n' "$0" >&2
  exit 64
fi
phase=$1
root=$2
out=$3
widths=${4:-}
inputs=${RT_INPUTS:-$(dirname -- "${BASH_SOURCE[0]}")}
: "${LEGION_TEST_PG_DSN:?Use the isolated signed-in browser job database}"
case "$phase" in before-feature|before-clear|final) ;; *) exit 64 ;; esac
[[ -z $widths || ( $phase == final && $widths == --widths ) ]]
[[ $root == /* && $out == /* && $inputs == /* ]]
[[ $(git -C "$root" rev-parse --show-toplevel) == "$root" ]]
[[ -z $(git -C "$root" status --porcelain) ]]
mkdir -- "$out"
(
  cd -- "$inputs"
  sha256sum --check SHA256SUMS
) > "$out/inputs.log"

base=78b162469040930f79dc7d6fcebd8939c037e81e
base_tree=3ff040eb79a6b857bc0ae52958ab392f78c98867
runner_parent=fb444f57a8bf0f2f2112f0d6154838fb609f605e
spec_blob=f53ddb89aac8746b1675b21cdb01a2cdad20df9a
spec=e2e/inbox-remembered-view.e2e.ts
full_spec=packages/dispatch/$spec
head=$(git -C "$root" rev-parse HEAD)
case "$head" in
  "$base") ;;
  "$runner_parent") git -C "$root" apply --index "$inputs/protected-base.patch" ;;
  *) printf 'Unexpected checkout HEAD %s\n' "$head" >&2; exit 65 ;;
esac
[[ $(git -C "$root" write-tree) == "$base_tree" ]]
git -C "$root" diff --exit-code
printf '%s\n' "$head" "$base" "$base_tree" > "$out/base.txt"

expected_tree=$(awk -v phase="$phase" '$1 == phase {print $2}' "$inputs/trees.txt")
[[ $expected_tree =~ ^[0-9a-f]{40}$ ]]
git -C "$root" apply --index "$inputs/$phase.patch"
git -C "$root" diff --exit-code
[[ $(git -C "$root" write-tree) == "$expected_tree" ]]
[[ $(git -C "$root" hash-object "$root/$full_spec") == "$spec_blob" ]]
[[ ! -e $root/packages/dispatch/e2e/inbox-layout-widths.e2e.ts ]]
printf '%s\n' "$expected_tree" > "$out/$phase.tree"
printf '%s\n' "$spec_blob" > "$out/$phase.spec-blob"

(
  cd -- "$root"
  if [[ -x /work/bin/rt-npm-cache ]]; then
    /work/bin/rt-npm-cache bun install --frozen-lockfile
  else
    bun install --frozen-lockfile
  fi
) 2>&1 | tee "$out/install.log"

cd -- "$root/packages/dispatch"
bun run build:contracts 2>&1 | tee "$out/contracts.log"
bun run build:web:test 2>&1 | tee "$out/web.log"
[[ $(git -C "$root" write-tree) == "$expected_tree" ]]
git -C "$root" diff --exit-code

browser() {
  local name=$1 code=0
  shift
  DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts \
      --project=chromium --workers=1 --retries=0 --reporter=line,json \
      --output "$out/$name" "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf '%s\n' "$code" > "$out/$name.exit"
  python3 "$inputs/check-report.py" "$name" "$out"
}

keep='k-keep: the Inbox keeps every field, sort, grouping, view, Mark all read and clear it had, and Clear filters keeps Blocked on you$'
status=0
case "$phase" in
  before-feature)
    browser before-feature "$spec" --grep 'the Inbox restores its chosen view on reload and navigation until Clear filters$' || status=1
    browser baseline-k-keep e2e/table-controls.e2e.ts --grep "$keep" || status=1
    ;;
  before-clear)
    browser before-clear "$spec" --grep 'the remembered Inbox view stays with its login in the same browser$' || status=1
    ;;
  final)
    NODE_OPTIONS=--max-old-space-size=6144 bun x --no-install tsc -b web/tsconfig.app.json e2e/tsconfig.json --pretty false 2>&1 | tee "$out/types.log" || status=1
    browser remembered "$spec" --trace=on || status=1
    browser navigation e2e/inbox.e2e.ts e2e/inbox-reading-pane.e2e.ts e2e/table-controls.e2e.ts \
      --grep "$keep|k-keep: the Inbox drawer keeps every field|k-needs-you: Blocked on you carries what the banner carried|clearing the filter lists every question|below 1280 px a question the server withdraws under the focus" || status=1
    bun run test:web web/src/features/inbox/Inbox.test.tsx \
      --test-name-pattern 'New message.*(returns focus|hands the focus back)' 2>&1 | tee "$out/compose.log" || status=1
    if [[ $widths == --widths ]]; then
      sidecar=e2e/task65-recovery-widths.e2e.ts
      [[ ! -e $sidecar ]]
      cp -- "$inputs/task65-recovery-widths.e2e.ts" "$sidecar"
      browser widths "$sidecar" --trace=on || status=1
    fi
    ;;
esac
[[ $(git -C "$root" write-tree) == "$expected_tree" ]]
[[ $(git -C "$root" hash-object "$root/$full_spec") == "$spec_blob" ]]
git -C "$root" diff --exit-code
exit "$status"
