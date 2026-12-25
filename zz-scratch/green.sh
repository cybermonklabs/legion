#!/usr/bin/env bash
# Every check of the count control's change, then its two breaks, each measured in Chromium.
# Runs at the repository root in a build Job. Exit 0 only when each check passes and each break shows.
set -uo pipefail
R=$PWD
J=$R/zz-scratch
OUT=/work/out
mkdir -p "$OUT"
FILES=(
  packages/design/src/ui/Button.tsx
  packages/design/src/ui/Button.test.tsx
  packages/dispatch/web/src/features/refs/ReferencedByCountControl.tsx
  packages/dispatch/web/src/features/refs/ReferencedByCountControl.test.tsx
  packages/dispatch/web/src/features/issue-page/IssueMargin.test.tsx
  packages/dispatch/e2e/issue-page-m.e2e.ts
)
CONTROL=packages/dispatch/web/src/features/refs/ReferencedByCountControl.tsx
failed=0
/work/bin/rt-npm-cache bun install --frozen-lockfile >"$OUT/install.log" 2>&1 || { tail -20 "$OUT/install.log"; exit 3; }
(cd packages/dispatch && bun run build:contracts) >"$OUT/contracts.log" 2>&1 || { tail -20 "$OUT/contracts.log"; exit 3; }

run() { # <name> <wanted exit> <dir> <command...>
  local name=$1 want=$2 dir=$3 status=0
  shift 3
  (cd "$R/$dir" && "$@") >"$OUT/$name.log" 2>&1 || status=$?
  echo "== $name exit=$status want=$want ($dir) $*"
  [ "$status" = "$want" ] || failed=1
  grep -hE "^\(fail\)|^ *[0-9]+ (pass|fail|skip)$|^Ran |error TS|^Found |^Checked |check-biome-design:|^Version" "$OUT/$name.log" | cut -c1-240 | tail -30
  [ "$status" = "$want" ] || tail -60 "$OUT/$name.log" | cut -c1-300
}

run biome 0 . bunx biome check --max-diagnostics=none "${FILES[@]}"
bunx biome check --write "${FILES[@]}" >/dev/null 2>&1
git diff --stat -- "${FILES[@]}"
git diff -- "${FILES[@]}" | sed 's/^/FORMAT /'
run design-check-new 0 . bash "$J/lint.sh" "$R"
run design-check-e89870dc 1 . bash "$J/lint.sh" "$R" e89870dcb35183568e11cb7716a9cbf5eca01cad
run types-dispatch 0 packages/dispatch bun run typecheck
run types-design 0 packages/design bun run typecheck
run design-unit 0 packages/design bun run test
run control 0 packages/dispatch bun run test:web web/src/features/refs/ReferencedByCountControl.test.tsx
run margin 0 packages/dispatch bun run test:web web/src/features/issue-page/IssueMargin.test.tsx
run callers 0 packages/dispatch bun run test:web \
  web/src/features/issue-page/referenced-by-page.test.tsx \
  web/src/features/issue-page/margin-reads.test.tsx \
  web/src/features/issue-page/details-focus-keeper.test.tsx \
  web/src/features/issue/IssueHeader.test.tsx \
  web/src/features/issue/IssuePage.test.tsx \
  web/src/features/going/card/AnswerPanel.test.tsx
run theme 0 packages/dispatch bun run test:web web/src/theme

look() { # <label>
  local label=$1 status=0
  (cd packages/dispatch && bun --bun vite build --config web/vite.config.ts --manifest --outDir "$OUT/dist-$label" --emptyOutDir) >"$OUT/build-$label.log" 2>&1
  echo "BUILD $label exit=$?"
  if [ "$label" = new ]; then
    run budget 0 packages/dispatch bun web/scripts/bundle-budget.ts "$OUT/dist-new"
    sed 's/^/BUDGET-NEW /' "$OUT/budget.log" | cut -c1-200
    run today-chunks 0 packages/dispatch bun web/scripts/today-chunks.ts "$OUT/dist-new"
    run route-chunks 0 packages/dispatch bun web/scripts/check-route-chunks.ts "$OUT/dist-new"
  fi
  (cd packages/dispatch && WS=$R bun "$J/look.ts" "$OUT/dist-$label" "$OUT/look" "$label") >"$OUT/look-$label.log" 2>&1 || status=$?
  echo "LOOK $label exit=$status $(tail -1 "$OUT/look-$label.log" | cut -c1-200)"
  [ "$status" = 0 ] || { failed=1; tail -20 "$OUT/look-$label.log" | cut -c1-300; }
  sed "s/^/ROW-$label /" "$OUT/look/$label.jsonl"
  rm -rf "$OUT/dist-$label"
}
look new
cp "$CONTROL" "$OUT/control.tsx"
for break in "$J"/break-*.patch; do
  name=$(basename "$break" .patch)
  cp "$OUT/control.tsx" "$CONTROL"
  git apply "$break" || { echo "BREAK $name does not apply"; failed=1; continue; }
  run "$name-unit" 1 packages/dispatch bun run test:web web/src/features/refs/ReferencedByCountControl.test.tsx
  look "$name"
done
cp "$OUT/control.tsx" "$CONTROL"
echo "DONE failed=$failed"
exit "$failed"
