#!/usr/bin/env bash
set -euo pipefail
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
previous=28b01cec38ed7394f5bc1f1547f8cb2f21942fe0
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-toolbar.XXXXXXXX")
out=/work/heading-toolbar-results
spec=web/src/features/inbox/Inbox.test.tsx
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --

prepare() {
  local arm=$1 patch=$2 index="$stage/$1.index"
  env GIT_INDEX_FILE="$index" git read-tree "$base"
  env GIT_INDEX_FILE="$index" git apply --cached "$stage/$patch"
  env GIT_INDEX_FILE="$index" git write-tree
}
prior_tree=$(prepare prior heading-toolbar-prior.patch)
next_tree=$(prepare candidate heading-toolbar.patch)
[[ $prior_tree == "$previous" && $next_tree == "$(<"$stage/heading-toolbar.tree")" && $prior_tree != "$next_tree" ]]
printf 'W19_TOOLBAR_TREES baseline=%s prior=%s candidate=%s\n' "$base" "$prior_tree" "$next_tree" | tee "$out/verdict"
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts)

check_case() (
  local arm=$1 name=$2 expected=$3 status=0
  cd packages/dispatch
  bun run test:web "$spec" -t "^$expected$" 2>&1 | tee "$out/$arm-$name.log" || status=$?
  local count
  count=$(awk -v name="$expected" 'index($0,"(pass) "name" [")==1 || index($0,"(fail) "name" [")==1 {if (!seen[$0]++) n++} END {print n+0}' "$out/$arm-$name.log")
  if [[ $count != 1 ]]; then
    printf 'W19_TOOLBAR_CASE %s %s UNKNOWN count=%s status=%s\n' "$arm" "$name" "$count" "$status" | tee -a "$out/verdict"
    exit 2
  fi
  printf 'W19_TOOLBAR_CASE %s %s %s\n' "$arm" "$name" "$status" | tee -a "$out/verdict"
  exit "$status"
)

mark='Inbox shows an alert when Mark all read is stopped'
enter="at the column's width with no column on the page, Enter is the focused control's"
bindings='with the reading column, no two bindings of a key act at once, from the row or inside the card'
phase=0
check_case baseline mark "$mark" || phase=1
check_case baseline enter "$enter" || phase=1
check_case baseline bindings "$bindings" || phase=1

git read-tree -m -u "$base" "$prior_tree"
prior_mark=0
check_case prior mark "$mark" || prior_mark=$?
[[ $prior_mark == 1 ]] || phase=1
check_case prior enter "$enter" || true
check_case prior bindings "$bindings" || true
menu=packages/dispatch/web/src/features/inbox/CardReferenceMenu.tsx
style_rc=0
bun x --no-install biome check "$menu" 2>&1 | tee "$out/prior-style.log" || style_rc=$?
if [[ $style_rc != 1 ]] || ! grep -q 'lint/a11y/useSemanticElements' "$out/prior-style.log"; then
  printf '%s\n' 'W19_TOOLBAR_STYLE_CONTROL UNKNOWN' | tee -a "$out/verdict"
  phase=1
fi

git read-tree -m -u "$prior_tree" "$next_tree"
[[ $(git write-tree) == "$next_tree" ]]
mapfile -t lint_paths < <(git diff --cached --name-only -- '*.ts' '*.tsx')
(( ${#lint_paths[@]} > 0 ))
bun x --no-install biome check "${lint_paths[@]}" 2>&1 | tee "$out/style.log" || phase=1
check_case candidate mark "$mark" || phase=1
check_case candidate enter "$enter" || phase=1
check_case candidate bindings "$bindings" || phase=1
if [[ $phase == 0 ]]; then
  (cd packages/dispatch && bun run test:web web/src/features/inbox --seed=1040300639) 2>&1 | tee "$out/units.log" || phase=1
else
  printf '%s\n' 'W19_TOOLBAR_FULL_UNITS NOT RUN: focused check failed' | tee -a "$out/verdict"
fi
if ! git diff --exit-code --stat; then phase=1; fi
[[ $(git write-tree) == "$next_tree" ]]
cat "$out/verdict"
exit "$phase"
