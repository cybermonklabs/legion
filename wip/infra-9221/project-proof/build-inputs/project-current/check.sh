#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} && -z ${DISPATCH_E2E_WEB_DIST:-} ]]
out=/work/compact-results
stage=$(mktemp -d "${TMPDIR:?}/compact.XXXXXXXX")
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
cp "$stage/identity" "$out/identity"
cat "$out/identity"
test "$(git rev-parse HEAD)" = "$(<"$stage/base")"
for blob in "$stage"/blobs/*; do test "$(git hash-object -w "$blob")" = "${blob##*/}"; done
git update-index --refresh
git diff --exit-code --stat HEAD --
root=$PWD
activate() {
 local mode=$1 idx="$stage/$1.index" current tree
 current=$(git write-tree)
 env GIT_INDEX_FILE="$idx" git read-tree HEAD
 env GIT_INDEX_FILE="$idx" git update-index -z --index-info < "$stage/$mode.info"
 tree=$(env GIT_INDEX_FILE="$idx" git write-tree)
 test "$tree" = "$(<"$stage/$mode.tree")"
 git read-tree -m -u "$current" "$tree"
 test "$(git write-tree)" = "$tree"
 git diff --exit-code --stat
 printf 'W19_TREE %s %s\n' "$mode" "$tree" | tee -a "$out/verdict"
}
rc=0
phase() {
 local name=$1 code=0
 shift
 "$@" 2>&1 | tee "$out/$name.log" || code=$?
 printf 'W19_PHASE %s %s\n' "$name" "$code" | tee -a "$out/verdict"
 if ((code)); then rc=$code; fi
}
browser() {
 local name=$1 code=0
 shift
 env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$name.json" TEST_UNDECLARED_OUTPUTS_DIR="$out" bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output="$out/$name-results" "$@" 2>&1 | tee "$out/$name.log" || code=$?
 printf 'W19_BROWSER %s %s\n' "$name" "$code" | tee -a "$out/verdict"
 jq -c '.stats' "$out/$name.json" | tee -a "$out/verdict"
 if ((code)) || ! jq -e '.stats | .expected > 0 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/$name.json"; then rc=1; fi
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
  env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/matrix-$mode.json" TEST_UNDECLARED_OUTPUTS_DIR="$out" \
    bun x --no-install playwright test -c "$config" --project=iphone --project=firefox --project=webkit \
    --workers=1 --retries=0 --reporter=line,json --output="$out/matrix-$mode-results" --trace on \
    e2e/architecture.e2e.ts -g "$cases" 2>&1 | tee "$out/matrix-$mode.log" || result=$?
  printf 'W19_MATRIX_EXIT %s %s\n' "$mode" "$result" | tee -a "$out/verdict"
  jq -ce '.stats' "$out/matrix-$mode.json" | tee -a "$out/verdict"
  jq -e '
    [..|objects|select((.projectName? | type) == "string" and (.results? | type) == "array")]
    | length == 9 and (group_by(.projectName) | map([.[0].projectName, length])) == [["firefox",3],["iphone",3],["webkit",3]]
  ' "$out/matrix-$mode.json"
  if [[ $mode == eager ]]; then
    test "$result" = 1
    jq -e '.stats | .unexpected == 9 and .expected == 0 and .skipped == 0 and .flaky == 0' "$out/matrix-$mode.json"
    jq -e '[..|objects|select(.status? == "failed" and (.error.message? | type=="string"))|.error.message] | length==9 and all(contains("requests for the table chunk") and contains("/assets/DataTable-"))' "$out/matrix-$mode.json"
  else
    test "$result" = 0
    jq -e '.stats | .expected == 9 and .unexpected == 0 and .skipped == 0 and .flaky == 0' "$out/matrix-$mode.json"
  fi
)


activate eager
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
cd packages/dispatch
bun run build:contracts
bun run build:web:test
projectCases='Project (Architecture|Documents|Issues Board) fetches the table only after opening Issues List'
code=0
env DATABASE_URL="$LEGION_TEST_PG_DSN" PLAYWRIGHT_JSON_OUTPUT_FILE="$out/eager.json" TEST_UNDECLARED_OUTPUTS_DIR="$out" bun x --no-install playwright test -c e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output="$out/eager-results" --project=chromium e2e/architecture.e2e.ts -g "$projectCases" 2>&1 | tee "$out/eager.log" || code=$?
neg=0
jq -ce '.stats' "$out/eager.json"
jq -e '.stats|.unexpected==3 and .expected==0 and .skipped==0 and .flaky==0' "$out/eager.json" && jq -e '[..|objects|select(.status? == "failed" and (.error.message? | type=="string"))|.error.message] | length==3 and all(contains("requests for the table chunk") and contains("/assets/DataTable-"))' "$out/eager.json" && test "$code" = 1 || neg=1
printf 'W19_EAGER_DETECTED %s\n' "$neg" | tee -a "$out/verdict"
if ((neg)); then rc=1;fi
run_matrix eager
cd "$root"
activate candidate
phase style bun x --no-install biome check packages/dispatch/e2e/architecture.e2e.ts packages/dispatch/e2e/traffic.ts
cd packages/dispatch
phase declarations bun x --no-install tsc -b web/tsconfig.test.json --noCheck
phase browser_types bun x --no-install tsc -p e2e/tsconfig.json --noEmit
bun run build:web:test
run_matrix candidate
browser project --project=chromium e2e/architecture.e2e.ts -g "$projectCases" --trace on
browser removal --project=chromium e2e/pipeline.e2e.ts
jq -e '.stats|.expected==3' "$out/project.json" || rc=1
jq -e '.stats|.expected==2' "$out/removal.json" || rc=1
phase project_page bun run test:web web/src/features/project/ProjectPage.test.tsx
browser project_filter --project=chromium e2e/project.e2e.ts -g 'project table filters narrow issues; documents stay scoped to the project'
jq -e '.stats|.expected==1' "$out/project_filter.json" || rc=1
bun run build:web -- --manifest
python3 - "$out" <<'PY'
import json,pathlib,subprocess,sys
out=pathlib.Path(sys.argv[1]); cap=pathlib.Path('web/route-budgets.json'); data=pathlib.Path('web/src/route-data.ts'); caps=cap.read_bytes(); routes=data.read_bytes(); capmap=json.loads(caps)
assert capmap['project']==192801 and len(capmap)==23
before=b'export const ROUTES = ['
after=b'] as const satisfies readonly RouteEntry[];'
module=b'features/project/ProjectPage.tsx'
assert routes.count(before)==routes.count(after)==routes.count(module)==1
checks=[('over',cap,json.dumps(dict(capmap,project=0)).encode(),'route project is over its budget'),('missing',cap,json.dumps({k:v for k,v in capmap.items() if k!='project'}).encode(),'route project has no budget'),('extra',cap,json.dumps(dict(capmap,unknownproject=1)).encode(),'budget for unknownproject'),('unmapped',data,routes.replace(module,b'features/project/UnknownProjectPage.tsx'),'route project: no chunk'),('empty',data,routes[:routes.index(before)+len(before)]+routes[routes.index(after):],'UNKNOWN: the route table holds no route')]
failed=[]
for name,file,mut,expected in checks:
 try:
  file.write_bytes(mut)
  p=subprocess.run(['bun','run','check:bundle-budget'],stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True)
  (out/('budget-'+name+'.log')).write_text(p.stdout)
  why=[s for s in p.stdout.splitlines() if expected in s];print('W19_BUDGET_CONTROL',name,p.returncode,why,flush=True)
  if p.returncode==0 or not why: failed.append(name)
 finally:
  file.write_bytes(caps if file==cap else routes)
assert caps==cap.read_bytes() and routes==data.read_bytes() and not failed, failed
PY
git diff --exit-code -- web/route-budgets.json web/src/route-data.ts
phase budget bun run check:bundle-budget
jq -er 'keys[]' web/route-budgets.json | sort > "$out/all-routes"
awk '/^route=/{print substr($1,7)}' "$out/budget.log" | sort > "$out/counted"
diff -u "$out/all-routes" "$out/counted" || rc=1
[[ $(git write-tree) == "$(<"$stage/candidate.tree")" ]]
git diff --exit-code --stat
cat "$out/verdict"
exit "$rc"
