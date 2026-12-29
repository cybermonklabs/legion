#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
. "$root/scripts/e2e/lib/subreaper.sh"
. "$root/scripts/e2e/lib/live-rig.sh"

output=${TMPDIR:?}/native-first-turn
if [ -e "$output" ]; then
  printf 'evidence directory already exists: %s\n' "$output" >&2
  exit 2
fi
name=TestTwoNativeWorkersStartInTheirSelectedWorkspacesLive
(
  LEGION_E2E_REPO_ROOT="$root" \
    LEGION_TEST_PG_DSN="${DATABASE_URL:?}" \
    DISPATCH_TEST_DATABASE_URL="$DATABASE_URL" \
    BROKER_TEST_DATABASE_URL="$DATABASE_URL" \
    LEGION_OMP_PATH="${LEGION_TEST_OMP:?}" \
    LEGION_E2E_NATS_BIN="${RECOVERY81_NATIVE_FIRST_TURN_NATS_BIN:?}" \
    LIVE_RIG_TEST_TIMEOUT=12m \
    live_rig_proof 'native task first turn' native-first-turn "^${name}$" "$output" pass standin
)

proof=$output
for ordinal in 1 2; do
  jq -e 'any(.tasks[]; .id == "implementer" and .role == "implementer" and .ready and (.attempt // "") == "")' \
    "$proof/worker-$ordinal-dispatch-before-boot.json"
  jq -e --slurpfile after "$proof/worker-$ordinal-dispatch-first-launch.json" '
  . as $turn |
  .worker_turns == 1 and .model_requests == 1 and .spawn_count == 1 and
  .launch == 1 and .process_generation > 0 and .pid > 0 and
  (.session | length > 0) and (.binding | length > 0) and .turn_delivery == .binding and
  $after[0].issue == .issue and
  any($after[0].attempts[]; .current and .id == $turn.attempt and .task_key == $turn.task_key and
    (.launches | length) == 1 and
    any(.launches[]; .number == $turn.launch and .session == $turn.session and (.retired | not)))
  ' "$proof/worker-$ordinal-native-first-turn.json"
done
jq -e 'length == 2 and all(.[]; .registered and .startup_token_supplied) and
  ([.[].attempt] | unique | length == 2) and ([.[].binding] | unique | length == 2) and
  ([.[].session] | unique | length == 2) and ([.[].pid] | unique | length == 2) and
  ([.[].workspace] | unique | length == 2)' "$proof/two-bound-starts.json"
grep -Fq -- "--- PASS: $name (" "$output/proof.log"
printf '%s\n' two-native-workspace-starts >>"${LEGION_E2E_CASE_RECEIPTS:?}"
