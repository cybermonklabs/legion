#!/usr/bin/env bash
set -euo pipefail

runner=$(cd "$(dirname "$0")/../.." && pwd)/engine-cases.sh
list=$(bash "$runner" --list)
for name in v-unplanned-takeover v-start-once v-tree-stop v-blocker-cutover \
  v-engine-admission-grant v-engine-issue-slots v-engine-capacity-notice v-engine-legacy-replacements; do
  if [[ $'\n'$list$'\n' != *$'\n'"$name"$'\n'* ]]; then
    printf 'FAIL: engine case %s is not listed\n' "$name" >&2
    exit 1
  fi
  status=0
  got=$(bash "$runner" "$name" --source /nonexistent --head 0000000000000000000000000000000000000000 2>&1) || status=$?
  if [[ $status != 3 || $got != 'UNKNOWN: '* ]]; then
    printf 'FAIL: %s gave exit %s and %s for unreadable build\n' "$name" "$status" "$got" >&2
    exit 1
  fi
  printf '%s: %s (exit %s)\n' "$name" "$got" "$status"
done

for name in eligibility rank admission-grant issue-machine blocker-cutover-launch blocker-cutover-launch-premature blocker-cutover-launch-intermediate; do
  status=0
  got=$(env -u ENGINE_CASE_HEAD bash "$runner" "dispatch/$name" 2>&1) || status=$?
  [[ $status == 3 && $got == "UNKNOWN: dispatch/$name needs ENGINE_CASE_HEAD"* ]] ||
    { printf 'FAIL: dispatch/%s gave exit %s and %s without a pinned build\n' "$name" "$status" "$got" >&2; exit 1; }
done
printf '%s\n' 'Dispatch harness: E7 rows and full cutover controls refused an unpinned build'

# shellcheck source=../e7/single-node.sh
. "$(dirname "$runner")/engine-cases/e7/single-node.sh"
if e7_atomic_stop '[{"key":"R","transaction":"5"},{"key":"C","transaction":"6"}]' R C ||
   e7_atomic_stop '[{"key":"R","transaction":"5"}]' R C ||
   e7_atomic_stop '[{"key":"R","transaction":null},{"key":"C","transaction":null}]' R C ||
   e7_atomic_stop 'null' R C; then
  printf '%s\n' 'FAIL: the atomic-stop assertion accepted split writes or an unread member' >&2
  exit 1
fi
e7_atomic_stop '[{"key":"R","transaction":"5"},{"key":"C","transaction":"5"}]' R C
printf '%s\n' 'Atomic stop: rejected split transactions, missing members and null reads or transaction IDs; accepted one transaction covering both issues'

# shellcheck source=../e7/dispatch.sh
. "$(dirname "$runner")/engine-cases/e7/dispatch.sh"
for control in '' premature intermediate; do
  got=$(e7_cutover_case "$control")
  [[ $got == "blocker-cutover${control:+-$control}" ]]
  got=$(e7_cutover_case "$control" launch)
  if [[ $got != "blocker-cutover-launch${control:+-$control}" ]]; then
    printf 'FAIL: full cutover selected a Dispatch-only row: %s\n' "$got" >&2
    exit 1
  fi
done
if e7_cutover_case unknown; then
  printf '%s\n' 'FAIL: an unknown cutover control resolved to a runnable case' >&2
  exit 1
fi
printf '%s\n' 'Cutover routing: Dispatch rows and full launch fixtures are separate for success and both faults'

key=$(e7_driver_key source-a head-a fixture-a go-a)
[[ $key =~ ^[0-9a-f]{64}$ ]]
[[ $(e7_driver_key source-a head-a fixture-a go-a) = "$key" ]]
[[ $(e7_driver_key source-b head-a fixture-a go-a) != "$key" ]]
[[ $(e7_driver_key source-a head-b fixture-a go-a) != "$key" ]]
[[ $(e7_driver_key source-a head-a fixture-b go-a) != "$key" ]]
[[ $(e7_driver_key source-a head-a fixture-a go-b) != "$key" ]]
printf '%s\n' 'Driver reuse: source, revision, fixture contents and build configuration each change the cache key'
