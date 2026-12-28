#!/usr/bin/env bash
set -euo pipefail
stage=$1
out=/work/w9-fixture
mkdir -p "$out"/{reads,missing}
rc=0
substrate=4c2813e03b932b852fa8c0be23c2fde8da45b747
main=f528cc30b7c0022e80515b6bab5451790f3188d2
main_tree=8edfa3961714a32df18336e25ca66906edcdee9f
source_head=26990c32f07710167241b116133c78ea458cf47c
parent=8d2b0f0a48998e920ab05b8324b577980c0d7931
source_tree=26d26231e18544aed8ac67c6833e91aa68643080
test "$(git rev-parse HEAD)" = "$substrate"
test "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD 'HEAD^{tree}')" = "$(printf '%s\n' "$main" "$main_tree")"
withmain() { env GIT_ALTERNATE_OBJECT_DIRECTORIES="$RT_SECOND_ROOT/.git/objects" "$@"; }
test "$(git hash-object -w -t commit "$stage/proof.commit")" = "$source_head"
test "$(git hash-object -w -t commit "$stage/parent.commit")" = "$parent"
test "$(git cat-file -p "$source_head" | sed -n '1,2p')" = "$(printf 'tree %s\nparent %s\n' "$source_tree" "$parent")"
git update-index --refresh
git diff --exit-code --stat HEAD --
withmain git read-tree -m -u "$substrate" "$main"
test "$(withmain git write-tree)" = "$main_tree"
withmain git apply --check --index "$stage/work.patch"
withmain git apply --index "$stage/work.patch"
test "$(withmain git write-tree)" = "$source_tree"
withmain git diff --quiet "$source_head" --
printf 'W9_BOUND %s tree=%s parent=%s baseline=%s baseline_tree=%s\n' "$source_head" "$source_tree" "$parent" "$main" "$main_tree" | tee "$out/identity"
cp "$stage"/{checks.sh,old-tab.multiprocess.e2e.ts,tooltip-faults.py} "$out/"

candidate=$PWD
for root in "$RT_SECOND_ROOT" "$candidate"; do
  (cd "$root" && /work/bin/rt-npm-cache bun install --frozen-lockfile && cd packages/dispatch && bun run build:contracts && env DISPATCH_BUILD=bazel bun --bun run build:web -- --manifest)
done
main_dist=$RT_SECOND_ROOT/packages/dispatch/web/dist
candidate_dist=$candidate/packages/dispatch/web/dist
cd packages/dispatch
# Retain ordinary assets during the scoped two-server roll, withholding the two optional assets.
roll_dist=$stage/survivor
cp -a "$main_dist" "$roll_dist"
shopt -s nullglob
for stem in AccountActions TooltipPopup; do
  matches=("$candidate_dist/assets/$stem-"*.js)
  test "${#matches[@]}" -eq 1
  test ! -f "$roll_dist/assets/${matches[0]##*/}"
  printf '%s\n' "${matches[0]##*/}" >> "$out/withheld-assets"
done
for file in "$candidate_dist/assets/"*; do
  [[ ${file##*/} == AccountActions-*.js || ${file##*/} == TooltipPopup-*.js ]] && continue
  if [[ -f "$roll_dist/assets/${file##*/}" ]]; then
    cmp "$file" "$roll_dist/assets/${file##*/}"
  else
    cp "$file" "$roll_dist/assets/"
  fi
done

casefile=e2e/nav-column.e2e.ts
stubfile=e2e/nav-column.stub.e2e.ts
tooltipfile=e2e/foundation-tooltip.e2e.ts
pw=(bun x --no-install playwright test --config e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json)
real=(--project=chromium --project=iphone "$casefile")
stub=(--project=stub --project=stub-phone "$stubfile")

drive() {
  local label=$1 status=0
  shift
  printf 'NAV_COMMAND %s ' "$label" | tee -a "$out/commands"
  printf '%q ' "$@" | tee -a "$out/commands"
  printf '\n' | tee -a "$out/commands"
  env DATABASE_URL="${LEGION_TEST_PG_DSN:?}" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$label.json" "$@" > "$out/$label.log" 2>&1 || status=$?
  printf 'NAV_COMMAND_EXIT %s %s\n' "$label" "$status"
  return "$status"
}
observe() {
  local label=$1 count=$2 status=0
  shift 2
  drive "$label" "$@" || status=$?
  if ! jq -e --argjson n "$count" '.stats | .expected == $n and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/$label.json"; then status=1; fi
  echo "NAV_RESULT $label expected=$count exit=$status" | tee -a "$out/verdict"
  if ((status)); then rc=1; fi
}
reject() {
  local label=$1 title=$2 assertion=$3 status=0
  shift 3
  drive "$label" "$@" || status=$?
  # Only the selected case's assertion can qualify a red run. Global setup and other test failures cannot.
  if [[ $status == 1 ]] && jq -e --arg title "$title" --arg assertion "$assertion" '
    (.stats | .expected == 0 and .unexpected == 1 and .skipped == 0 and .flaky == 0) and
    ([.. | objects | select(.title? and .tests?) | . as $spec | .tests[].results[] |
      select(.status == "failed") | select($spec.title | contains($title)) |
      .errors[]?.message | select(contains($assertion))] | length > 0)' "$out/$label.json"; then
    echo "NAV_FAULT $label rejected: $assertion" | tee -a "$out/verdict"
  else
    echo "NAV_FAULT $label unverified, exit=$status" | tee -a "$out/verdict"
    rc=1
  fi
}

observe baseline 3 env DISPATCH_E2E_WEB_DIST="$main_dist" NAV_CAPTURE_BASE="$out/reads" "${pw[@]}" "${real[@]}" --output="$out/baseline" -g 'the column makes the reads'
for key in chromium-1440 chromium-1024 iphone-390; do
  jq -e 'type == "array" and length > 0 and index("/api/v1/projects") != null and index("/api/v1/issues?pinned=true") != null' "$out/reads/$key.json"
done

for file in "$stubfile" "$casefile"; do
  cp "$file" "$stage/${file##*/}.original"
  cat >> "$file" <<'TS'

 test.beforeEach(async ({page}) => {
   await page.addInitScript(fault => {
     if (fault === 'fold') {
       const original = Storage.prototype.setItem;
       Storage.prototype.setItem = function(key,value) {
         if (!key.includes('sidebar.fold.projects')) original.call(this,key,value);
       };
     } else if (fault === 'read') {
       addEventListener('DOMContentLoaded',()=>void fetch('/api/v1/inbox'));
     } else if (fault === 'attention') {
       new MutationObserver(() => {
         const mark = document.querySelector('nav a[href="/projects/CORE"] [data-slot="count"]');
         if (mark) mark.setAttribute('data-slot','attention-mark');
       }).observe(document,{subtree:true,childList:true});
     }
   }, process.env.NAV_FAULT);
 });
TS
done
for fault in attention fold read; do
  case $fault in
    attention) run=(--project=stub "$stubfile"); title='drawer at 1440'; assertion='attention-mark';;
    fold) run=(--project=chromium "$casefile"); title='a folded section'; assertion='Show projects';;
    read) run=(--project=chromium "$casefile"); title='the column makes the reads'; assertion='additional request beyond main';;
  esac
  selector=$title
  if [[ $fault != attention ]]; then selector="navigation at 1440.*$title"; fi
  reject "$fault" "$title" "$assertion" env NAV_FAULT="$fault" NAV_COMPARE_BASE="$out/reads" "${pw[@]}" "${run[@]}" -g "$selector" --output="$out/fault-$fault"
done
for file in "$stubfile" "$casefile"; do cp "$stage/${file##*/}.original" "$file"; done
withmain git diff --quiet "$source_head" --
jq '.+["/api/v1/inbox"]' "$out/reads/chromium-1440.json" > "$out/missing/chromium-1440.json"
reject missing 'the column makes the reads' 'missing request from main' env NAV_COMPARE_BASE="$out/missing" "${pw[@]}" --project=chromium "$casefile" -g 'navigation at 1440.*the column makes the reads' --output="$out/fault-missing"

cp "$tooltipfile" "$stage/tooltip.original"
for fault in role description caller issue-popup issue-date; do
  cp "$stage/tooltip.original" "$tooltipfile"
  python3 "$stage/tooltip-faults.py" "$fault" "$tooltipfile"
  case $fault in
    role) title='navigation tooltips'; assertion='search: missing tooltip role on hover';;
    description) title='navigation tooltips'; assertion='search: missing description link';;
    caller) title='navigation tooltips'; assertion='missing tooltip caller';;
    issue-popup) title='issue claim'; assertion='issue claim opened a tooltip';;
    issue-date) title='issue claim'; assertion='issue claim is missing its full date and time';;
  esac
  reject "tooltip-$fault" "$title" "$assertion" "${pw[@]}" --project=chromium "$tooltipfile" -g "^.*$title" --output="$out/fault-tooltip-$fault"
done
cp "$stage/tooltip.original" "$tooltipfile"
withmain git diff --quiet "$source_head" --

observe stub 3 "${pw[@]}" "${stub[@]}" --output="$out/stub"
observe real 26 env NAV_COMPARE_BASE="$out/reads" "${pw[@]}" "${real[@]}" -g 'empty sections|a folded section|a section whose|the account menu opens|the column makes|a suspended popup|a shared browser|an empty Pinned recovery|the drawer pairs' --output="$out/real"
observe tooltip 2 "${pw[@]}" --project=chromium "$tooltipfile" --output="$out/tooltip"
cp "$stage/old-tab.multiprocess.e2e.ts" e2e/old-tab.multiprocess.e2e.ts
observe old-tab 5 env DISPATCH_E2E_PROCESSES=2 DISPATCH_E2E_WEB_DIST="$candidate_dist" DISPATCH_E2E_WEB_DIST_B="$roll_dist" "${pw[@]}" --project=chromium e2e/old-tab.multiprocess.e2e.ts --output="$out/old-tab"
observe held-account 1 "${pw[@]}" --project=chromium "$casefile" -g 'a late account menu leaves' --output="$out/held-account"
observe sign-out 1 "${pw[@]}" --project=chromium e2e/held-focus.e2e.ts -g 'Sign out keeps keyboard focus while signing out' --output="$out/sign-out"

withmain git diff --quiet "$source_head" --
find "$out/real" "$out/baseline" -name 'seeded-*.png' -print | sort | tee "$out/pictures.list"
if [[ $(wc -l < "$out/pictures.list") != 12 ]]; then rc=1; fi
find "$out/stub" -name 'navigation-*.png' -print | sort | tee "$out/stub-pictures.list"
if [[ $(wc -l < "$out/stub-pictures.list") != 8 ]]; then rc=1; fi
printf 'navigation-acceptance=%s\n' "$rc" | tee -a "$out/verdict"
exit "$rc"
