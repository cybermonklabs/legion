#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} && -z ${DISPATCH_E2E_WEB_DIST:-} ]]
root=$PWD
out=/work/heading-proof-results
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-next.XXXXXXXX")
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
spec=packages/dispatch/e2e/inbox-threads.e2e.ts
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
test "$(git rev-parse HEAD)" = "$base"
git update-index --refresh
git diff --exit-code HEAD --

prepare() {
  local name=$1
  shift
  local index="$stage/$name.index"
  env GIT_INDEX_FILE="$index" git read-tree "$base"
  if [[ $name == control ]]; then
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-next.patch"
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-proof-test.patch"
  else
    env GIT_INDEX_FILE="$index" git apply --cached "$stage/heading-proof.patch"
  fi
  env GIT_INDEX_FILE="$index" git write-tree
}
control=$(prepare control)
candidate=$(prepare candidate)
[[ $control != "$candidate" && $candidate == "$(<"$stage/heading-proof.tree")" ]]
git read-tree -m -u "$base" "$control"
[[ $(git write-tree) == "$control" ]]
printf 'W19_HEADING_CONTROL_TREE %s\n' "$control" | tee "$out/verdict"

/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)

browser() (
  local name=$1 profile=$2 code=0
  shift 2
  cd "$root/packages/dispatch"
  env DATABASE_URL="$LEGION_TEST_PG_DSN" TEST_UNDECLARED_OUTPUTS_DIR="$out" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 \
    --reporter=line,json --output="$out/$name-results" --project="$profile" e2e/inbox-threads.e2e.ts --trace on "$@" 2>&1 | tee "$out/$name.log" || code=$?
  printf 'W19_HEADING %s %s\n' "$name" "$code" | tee -a "$out/verdict"
  jq -ce '.stats' "$out/$name.json" | tee -a "$out/verdict"
  return "$code"
)

phase=0
control_rc=0
browser control chromium -g 'an issue thread.s expanded Inbox header can change its issue priority' || control_rc=$?
if [[ $control_rc != 1 ]] ||
  ! jq -e '.stats | .unexpected == 1 and .expected == 0 and .skipped == 0 and .flaky == 0' "$out/control.json" ||
  ! jq -e '[..|objects|select(.status? == "failed" and (.error.message? | type=="string"))|.error.message] | length==1 and all(contains("visible issue heading at 1024 px") and contains("element(s) not found"))' "$out/control.json"; then
  printf '%s\n' 'W19_HEADING_CONTROL UNKNOWN: control did not isolate the heading hidden at 1024 px' | tee -a "$out/verdict"
  phase=1
fi

git read-tree -m -u "$control" "$candidate"
[[ $(git write-tree) == "$candidate" ]]
mapfile -t lint_paths < <(git diff --cached --name-only -- '*.ts' '*.tsx')
(( ${#lint_paths[@]} > 0 ))
bun x --no-install biome check --write "${lint_paths[@]}" 2>&1 | tee "$out/style.log" || phase=1
git add -- "${lint_paths[@]}"
final_tree=$(git write-tree)
git diff --cached --check
git diff --cached --binary "$base" > "$out/final.patch"
printf 'W19_HEADING_FINAL_TREE %s\n' "$final_tree" | tee -a "$out/verdict"
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)

case_name='an issue thread.s expanded Inbox header can change its issue priority'
browser chromium chromium -g "$case_name" || phase=1
browser iphone iphone -g "$case_name" || phase=1
for row in chromium:1 iphone:1; do
  arm=${row%:*}
  count=${row#*:}
  jq -e --argjson count "$count" '.stats | .expected == $count and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/$arm.json" || phase=1
done
if ! git diff --exit-code --stat; then phase=1; fi
[[ $(git write-tree) == "$final_tree" ]]
cat "$out/verdict"
exit "$phase"
