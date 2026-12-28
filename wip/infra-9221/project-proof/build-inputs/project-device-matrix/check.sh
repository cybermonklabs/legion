#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} && -z ${DISPATCH_E2E_WEB_DIST:-} ]]
root=$PWD
out=/work/compact-results
stage=$(mktemp -d "${TMPDIR:?}/compact-d57.XXXXXXXX")
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
cp "$stage/identity" "$out/identity"
cat "$out/identity"
test "$(git rev-parse HEAD)" = "$(<"$stage/base")"
for blob in "$stage"/blobs/*; do test "$(git hash-object -w "$blob")" = "${blob##*/}"; done
git update-index --refresh
git diff --exit-code --stat HEAD --

activate() {
  local mode=$1 index="$stage/$1.index" current tree
  current=$(git write-tree)
  env GIT_INDEX_FILE="$index" git read-tree HEAD
  env GIT_INDEX_FILE="$index" git update-index -z --index-info < "$stage/$mode.info"
  tree=$(env GIT_INDEX_FILE="$index" git write-tree)
  test "$tree" = "$(<"$stage/$mode.tree")"
  git read-tree -m -u "$current" "$tree"
  test "$(git write-tree)" = "$tree"
  git diff --exit-code --stat
  printf 'W19_TREE %s %s\n' "$mode" "$tree" | tee -a "$out/verdict"
}

cases='Project (Architecture|Documents|Issues Board) fetches the table only after opening Issues List'
run_matrix() (
  local mode=$1 result=0
  cd "$root/packages/dispatch"
  local config=e2e/w19-d57.playwright.config.ts
  test ! -e "$config"
  trap 'rm -- e2e/w19-d57.playwright.config.ts' EXIT
  cat > "$config" <<'CONFIG'
import { defineConfig } from "@playwright/test";
import dispatchConfig from "./playwright.config";

const names = ["iphone", "firefox", "webkit"];
const projects = names.map((name) => {
  const project = dispatchConfig.projects?.find((candidate) => candidate.name === name);
  if (!project) throw new Error(`Missing existing Dispatch project ${name}`);
  return { ...project, grep: undefined };
});
export default defineConfig({ ...dispatchConfig, projects });
CONFIG
  cp "$config" "$out/matrix-config.ts"
  env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$mode.json" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    bun x --no-install playwright test -c "$config" --project=iphone --project=firefox --project=webkit \
    --workers=1 --retries=0 --reporter=line,json --output="$out/$mode-results" --trace on \
    e2e/architecture.e2e.ts -g "$cases" 2>&1 | tee "$out/$mode.log" || result=$?
  printf 'W19_MATRIX_EXIT %s %s\n' "$mode" "$result" | tee -a "$out/verdict"
  jq -ce '.stats' "$out/$mode.json" | tee -a "$out/verdict"
  jq -e '
    [..|objects|select((.projectName? | type) == "string" and (.results? | type) == "array")]
    | length == 9 and (group_by(.projectName) | map([.[0].projectName, length])) == [["firefox",3],["iphone",3],["webkit",3]]
  ' "$out/$mode.json"
  if [[ $mode == eager ]]; then
    test "$result" = 1
    jq -e '.stats | .unexpected == 9 and .expected == 0 and .skipped == 0 and .flaky == 0' "$out/$mode.json"
    jq -e '[..|objects|select(.status? == "failed" and (.error.message? | type=="string"))|.error.message] | length==9 and all(contains("requests for the table chunk") and contains("/assets/DataTable-"))' "$out/$mode.json"
  else
    test "$result" = 0
    jq -e '.stats | .expected == 9 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/$mode.json"
  fi
)

activate eager
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
(cd packages/dispatch && bun run build:contracts && bun run build:web:test)
run_matrix eager
activate candidate
(cd packages/dispatch && bun run build:web:test)
run_matrix candidate
[[ $(git write-tree) == "$(<"$stage/candidate.tree")" ]]
git diff --exit-code --stat
cat "$out/verdict"
