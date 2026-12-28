#!/usr/bin/env bash
set -euo pipefail
base=b626939c4e479c5441df10ef4b2fa103f77c555e
original=a6073e0c046dd61476de78362e0de831ac331987
original_tree=1749215c0a9d7a81a1251ea0aae586abc8bf2406
expected_head=${1:?candidate commit required}
expected_tree=${2:?candidate tree required}
[[ "$expected_head" != "$original" && "$expected_tree" != "$original_tree" ]]
[[ $(git rev-parse HEAD) == "$base" ]]
[[ $(git write-tree) == a0dd14923d72cb0fdc3c2ff1d70e92a83e1cd6db ]]
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${ASK_INVENTORY:-} && -z ${ASK_INVENTORY_FILE:-} && -z ${DISPATCH_E2E_STUB_RECORD:-} ]]
root=$(git rev-parse --show-toplevel)
out=/work/task67-common-repair
mkdir -p "$out"
data=$(mktemp -d)
printf '%s  %s\n' b7b3e09fc8d170d404a460d0eefd1cf80fe18b258f7886afbcb20bebcc963e5a "$RT_INPUTS/original.tgz" | sha256sum -c -
tar -xzf "$RT_INPUTS/original.tgz" -C "$data"
[[ $(wc -l < "$data/recordings.sha256") == 60 ]]
(cd "$data" && sha256sum -c recordings.sha256) > "$out/recordings-before.txt"

while IFS= read -r commit; do
  [[ $(git hash-object -t commit -w "$data/$commit.commit") == "$commit" ]]
done <<'COMMITS'
84f072873f2a45dc9b57dfbb80499bb40f1bb9bf
a99a5cd5b2143a67bf7bf8df53a7bfbf3a0d175c
2d144f08db2a73b77922f19a42f820f2f8040875
bdb83d77824178ce5af2fa79dfd6d284d6630d57
14b44515353f74129cdf5a0de2011add01e215a8
a6073e0c046dd61476de78362e0de831ac331987
COMMITS

use_stage() {
  local path=$1 head=$2 tree=$3 idx
  idx="$(mktemp -d "$data/checked-index.XXXXXX")/index"
  env GIT_INDEX_FILE="$idx" git read-tree HEAD
  env GIT_INDEX_FILE="$idx" git apply --cached --check "$path"
  env GIT_INDEX_FILE="$idx" git apply --cached "$path"
  [[ $(env GIT_INDEX_FILE="$idx" git write-tree) == "$tree" ]]
  git switch --detach "$head"
  [[ $(git rev-parse HEAD) == "$head" && $(git write-tree) == "$tree" ]]
  git diff --exit-code HEAD --
  git log -1 --format='commit=%H tree=%T parents=%P' | tee -a "$out/source.txt"
}

result=0
check() {
  local label=$1 rc=0
  shift
  "$@" 2>&1 | tee "$out/$label.log" || rc=$?
  printf 'RESULT %s exit=%s\n' "$label" "$rc" | tee -a "$out/status.txt"
  return "$rc"
}
run_browser() {
  local label=$1 rc=0
  shift
  env -u DATABASE_URL GOMAXPROCS=2 GOMEMLIMIT=2900MiB GOFLAGS=-p=1 DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin PLAYWRIGHT_JSON_OUTPUT_FILE="$out/$label.json" TEST_UNDECLARED_OUTPUTS_DIR="$out" bun x --no-install playwright test --config=e2e/playwright.config.ts --workers=1 --retries=0 --reporter=line,json --output="$out/$label" --trace=on "$@" 2>&1 | tee "$out/$label.log" || rc=$?
  printf 'RESULT %s exit=%s\n' "$label" "$rc" | tee -a "$out/status.txt"
  if [[ ! -s "$out/$label.json" ]]; then
    printf 'UNKNOWN %s did not emit browser results\n' "$label" | tee -a "$out/status.txt"
    return 32
  fi
  jq -c '{stats,errors}' "$out/$label.json"
  return "$rc"
}

use_stage "$data/first.patch" 14b44515353f74129cdf5a0de2011add01e215a8 1cad3de56d2ae990eb175376c7e9dc1de0517fbb
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun packages/contracts/scripts/gen-api.ts
cd "$root/packages/dispatch"
bun run build:contracts
if check read-control bun run test:web web/src/features/inbox/Inbox.done.test.tsx -t 'a saved answer reads the full ask only'; then
  echo 'The frozen saved-answer fault did not reproduce.' >&2
  exit 31
fi
grep -Fx 'Expected number of calls: 0' "$out/read-control.log"
grep -Fx 'Received number of calls: 1' "$out/read-control.log"
grep -Ex ' +1 fail' "$out/read-control.log"
grep -E '^Ran 1 test across 1 file\.' "$out/read-control.log"
cd "$root"
use_stage "$data/next.patch" "$original" "$original_tree"
[[ $(git hash-object -t commit -w "$RT_INPUTS/candidate.commit") == "$expected_head" ]]
[[ $(git show -s --format=%P "$expected_head") == "$original" ]]
use_stage "$RT_INPUTS/candidate.patch" "$expected_head" "$expected_tree"
git diff --name-status "$original" "$expected_head" >"$out/paths.txt"
[[ -s "$out/paths.txt" ]]
cd "$root/packages/dispatch"
check types bun x --no-install tsgo -b tsconfig.json || result=1
check saved bun run test:web web/src/features/inbox/Inbox.done.test.tsx || result=1
grep -Ex ' +66 pass' "$out/saved.log" || result=1
check keys bun run test:web web/src/features/inbox/Inbox.test.tsx -t '0 selects Other after|a cold Inbox hydrates every ask thread|an unchanged old Inbox cache does not refetch' || result=1
grep -Ex ' +4 pass' "$out/keys.log" || result=1
check card bun run test:web web/src/features/inbox/AskFrameHead.test.tsx web/src/features/inbox/AskCard.test.tsx web/src/features/inbox/AskThread.test.tsx web/src/features/inbox/ask-card-seed.test.tsx || result=1
grep -Ex ' +98 pass' "$out/card.log" || result=1
server=1
if (cd ../envoy && env GOMEMLIMIT=2900MiB GOMAXPROCS=2 flock ./.dispatch-e2e.lock go build -p 1 -tags testhooks -o ./dispatch-e2e ./cmd/dispatch); then
  server=0
else
  result=1
fi
printf 'RESULT server exit=%s\n' "$server" | tee -a "$out/status.txt"
if check web bun run build:web:test; then
  if [[ $server == 0 && -x ../envoy/dispatch-e2e ]]; then
    run_browser requests --project=chromium e2e/ask-body-today.e2e.ts -g 'the selected answer, embedded ask and review margin share their detail reads' || result=1
    run_browser hosts --project=chromium e2e/issue-layout.e2e.ts -g 'one component draws an ask, and one an agent decision, on every surface' || result=1
    jq -es 'length==2 and all(.[]; (.errors|length)==0 and (.stats | .expected==1 and .unexpected==0 and .skipped==0 and .flaky==0))' "$out/requests.json" "$out/hosts.json" || result=1
  else
    printf 'UNKNOWN no request or host cases executed because the server build failed\n' | tee -a "$out/status.txt"
    result=1
  fi
  DISPATCH_E2E_STUB_RECORDINGS="$data/recorded" run_browser replay --project=stub --project=stub-phone e2e/ask-card-head.stub.e2e.ts || result=1
  jq -e '(.errors|length)==0 and (.stats | .expected==30 and .unexpected==0 and .skipped==0 and .flaky==0)' "$out/replay.json" || result=1
else
  printf 'UNKNOWN no browser cases executed because the web build failed\n' | tee -a "$out/status.txt"
  result=1
fi
(cd "$data" && sha256sum -c recordings.sha256) > "$out/recordings-after.txt"
cmp "$out/recordings-before.txt" "$out/recordings-after.txt"
[[ $(git rev-parse HEAD) == "$expected_head" && $(git write-tree) == "$expected_tree" ]]
cat "$out/status.txt"
exit "$result"
