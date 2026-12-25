#!/usr/bin/env bash
# The new and changed cases against the control as it was (each must fail), then that control's own
# build, measured in Chromium. Runs at the repository root in a build Job.
set -uo pipefail
R=$PWD
J=$R/zz-scratch
OUT=/work/out
mkdir -p "$OUT"
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$OUT/install.log" 2>&1 || { tail -20 "$OUT/install.log"; exit 3; }
git -C "$R" fetch -q --depth=1 origin e89870dcb35183568e11cb7716a9cbf5eca01cad
git -C "$R" checkout -q e89870dcb35183568e11cb7716a9cbf5eca01cad -- packages/design/src/ui/Button.tsx \
  packages/dispatch/web/src/features/refs/ReferencedByCountControl.tsx
(cd packages/dispatch && bun run build:contracts) >"$OUT/contracts.log" 2>&1 || { tail -20 "$OUT/contracts.log"; exit 3; }

tests() { # <name> <dir> <command...>
  local name=$1 dir=$2
  shift 2
  (cd "$R/$dir" && "$@") >"$OUT/$name.log" 2>&1
  echo "RED $name exit=$? $(grep -cE '^\(fail\)' "$OUT/$name.log") failed cases"
  grep -hE "^\(fail\)|^ *[0-9]+ (pass|fail)$|^error: expect|^Expected|^Received" "$OUT/$name.log" | sort | uniq -c | cut -c1-220 | head -60
}
tests button packages/design bun test --timeout 60000 src/ui/Button.test.tsx
tests control packages/dispatch bun run test:web web/src/features/refs/ReferencedByCountControl.test.tsx
tests margin packages/dispatch bun run test:web web/src/features/issue-page/IssueMargin.test.tsx -t "Retry pressed at a count of 0"

(cd packages/dispatch && bun --bun vite build --config web/vite.config.ts --manifest --outDir "$OUT/dist-old" --emptyOutDir) >"$OUT/build-old.log" 2>&1
echo "BUILD old exit=$?"
(cd packages/dispatch && bun web/scripts/bundle-budget.ts "$OUT/dist-old") >"$OUT/budget-old.log" 2>&1
echo "BUDGET old exit=$?"
cut -c1-200 "$OUT/budget-old.log" | sed 's/^/BUDGET-OLD /'
(cd packages/dispatch && WS=$R bun "$J/look.ts" "$OUT/dist-old" "$OUT/look" old) >"$OUT/look-old.log" 2>&1
echo "LOOK old exit=$?"
tail -12 "$OUT/look-old.log" | cut -c1-300
sed 's/^/ROW-OLD /' "$OUT/look/old.jsonl"
rm -rf "$OUT/dist-old"
