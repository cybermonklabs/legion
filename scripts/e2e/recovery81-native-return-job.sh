#!/usr/bin/env bash
set -euo pipefail

root=$(git rev-parse --show-toplevel)
. "$root/scripts/e2e/lib/subreaper.sh"
. "$root/scripts/e2e/lib/live-rig.sh"

variant=${1:?expected boundary, control, or treatment}
case $variant in
  boundary) name=TestNativeReportReceiptReturnBoundaryLive; result=pass ;;
  control) name=TestNativeReturnedReportThroughEnvoyLive; result=fail ;;
  treatment) name=TestNativeReturnedReportThroughEnvoyLive; result=pass ;;
  *) printf 'invalid native report variant %s\n' "$variant" >&2; exit 2 ;;
esac
output=${TMPDIR:?}/native-first-turn
if [ -e "$output" ]; then
  printf 'evidence directory already exists at %s\n' "$output" >&2
  exit 2
fi
(
  LEGION_E2E_REPO_ROOT="$root" \
    LEGION_TEST_PG_DSN="${DATABASE_URL:?}" \
    DISPATCH_TEST_DATABASE_URL="$DATABASE_URL" \
    BROKER_TEST_DATABASE_URL="$DATABASE_URL" \
    LEGION_OMP_PATH="${LEGION_TEST_OMP:?}" \
    LEGION_E2E_NATS_BIN="${RECOVERY81_NATIVE_FIRST_TURN_NATS_BIN:?}" \
    LIVE_RIG_TEST_TIMEOUT=12m \
    live_rig_proof 'native report receipt through Envoy' returned-report-direct "^${name}$" "$output" "$result" standin
)

case $variant in
  boundary)
    jq -e '.refused_as_conflict and (.receipt | length > 0)' "$output/native-return-disposition.json"
    jq -e 'length > 0 and all(.[]; .kind == "report_read")' "$output/report-read-rows.json"
    jq -e '(.given_legacy_binding | not) and (.matching_open_positional_run | not)' "$output/return-producer-boundary.json"
    grep -Fq -- "--- PASS: $name (" "$output/proof.log"
    ;;
  control | treatment)
    jq -e --arg variant "$variant" '
      .receipt as $receipt | .session as $session | .run as $run | .event_id as $event |
      ($receipt | length > 0) and ($session | length > 0) and ($event | length > 0) and
      (.report_read_rows | length > 0) and
      (.dispatch_replay | .id == $receipt and .session == $session and .run == $run and .status == "returned") and
      ([.attempts[].listener_response.event_id] == [$event, $event]) and
      ([.attempts[].listener_response.recipient] == [$session, $session]) and
      ([.attempts[].daemon_status] == [503, 200]) and
      (.attempts[0].listener_response | (has("duplicate") | not) or .duplicate == false) and
      (.attempts[1].listener_response.duplicate == true) and
      (.correction | .id != $receipt and .session == $session and .run == $run) and
      .marked_after_retry and
      (if $variant == "control" then
        .marked_before_retry and (.message_outbox_insertions | length == 1) and
        (.message_outbox_insertions[0] | .kind == "report_return" and
          .payload.receipt == $receipt and .payload.session == $session and .payload.run == $run)
      else
        (.marked_before_retry | not) and (.message_outbox_insertions == [])
      end)
    ' "$output/native-report-return.json"
    if [ "$variant" = control ]; then
      grep -Fq -- "--- FAIL: $name (" "$output/proof.log"
      grep -Fq 'inserted 1 matching report-return outbox rows' "$output/proof.log"
    else
      grep -Fq -- "--- PASS: $name (" "$output/proof.log"
    fi
    ;;
esac
printf '%s\n' "native-report-return-$variant" >>"${LEGION_E2E_CASE_RECEIPTS:?}"
