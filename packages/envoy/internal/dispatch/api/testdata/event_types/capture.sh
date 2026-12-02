#!/usr/bin/env bash
# packages/envoy/internal/dispatch/api/testdata/event_types/capture.sh
#
# Captures, from a Dispatch deployment's event log (GET /api/v1/events/log), one event of each
# type that neither asof/testdata/payloads nor textversions/testdata/payloads holds an event of,
# redacted as those are (testdata/event-log-capture.sh's redact), into <type>.json beside this
# script. The events test of the API (events_bytes_test.go) writes each into its fixture, beside
# the payloads those two packages captured, so its fixture holds an event of every type of
# contracts.DispatchEventTypes.
#
# Run it from anywhere with DISPATCH_URL and DISPATCH_TOKEN_FILE set, as event-log-capture.sh
# says. It pages the log from FROM (the newest events less 200,000 where unset), 200 events a page,
# leaving out with exclude_types the types those payloads already hold, until it has an event of
# each type below or the log ends; a type the window holds none of is written nowhere, and the
# test builds that type's payload as its writer builds it. Captured on 2026-12-02 from event
# 1,615,000 on.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=../../../testdata/event-log-capture.sh
source "$here/../../../testdata/event-log-capture.sh"

readonly wanted=(
  access_group.changed architecture.sync_failed architecture.synced artifact.approved
  artifact.changes_requested artifact.created artifact.human_edited artifact.removed
  artifact.renamed block.invalid block.repaired child.added child.removed child.status
  comment.answered comment.deleted decision.kept deploy.recorded handoff.recorded
  issue.deployed issue.pull_request_attribution_changed issue.role_holders_changed
  message.accepted message.deleted message.edited priority.updated project.access_changed
  result.recorded result.retracted role.undelivered settings.architecture_source.updated
  settings.repo_project.updated settings.spec_source.updated subscription.remove_requested
  subscription.removed suggestion.accepted suggestion.rejected thread.follower_added
  thread.follower_removed user_agent_state.updated user_state.updated user_thread_state.updated
)
readonly held=(
  artifact.version ask.anchor_refreshed ask.answered ask.asked_of ask.edited ask.follower_added
  ask.follower_removed ask.handed_back ask.opened ask.resolved comment.anchor_refreshed
  comment.created comment.delivery comment.edited comment.reopened comment.resolved
  issue.claimed issue.closed issue.created issue.released issue.updated message.answered
  message.created message.delivery project.created project.updated
  settings.project_default_assignee.updated
)
exclude=$(IFS=,; echo "${held[*]}")

after=${FROM:-}
if [[ -z $after ]]; then
  lo=0 hi=100000000
  while ((hi - lo > 1000)); do
    mid=$(((lo + hi) / 2))
    fetch "$mid" 1 "$work/probe.json"
    if jq -e 'length == 0' "$work/probe.json" >/dev/null; then hi=$mid; else lo=$mid; fi
  done
  after=$((lo > 200000 ? lo - 200000 : 0))
fi

missing=$(printf '%s\n' "${wanted[@]}")
while [[ -n $missing ]]; do
  page=$work/page.json
  for attempt in 1 2 3 4 5; do
    if printf 'Authorization: Bearer %s\n' "$(<"$token_file")" |
      curl -sS --fail --max-time 120 -H @- -o "$page" \
        "$url/api/v1/events/log?after=$after&limit=200&exclude_types=$exclude" &&
      jq -e 'type == "array"' "$page" >/dev/null 2>&1; then
      break
    fi
    ((attempt < 5)) || { echo "capture.sh: the page after event $after failed five times" >&2; exit 1; }
    sleep $((attempt * 2))
  done
  jq -e 'length > 0' "$page" >/dev/null || break
  for type in $missing; do
    if jq -e --arg type "$type" 'any(.[]; .type == $type)' "$page" >/dev/null; then
      jq --arg type "$type" "[.[] | select(.type == \$type)][0] | $redact" "$page" >"$here/$type.json"
      missing=$(grep -vxF "$type" <<<"$missing" || true)
      echo "capture.sh: $type: event $(jq -r .id "$here/$type.json")" >&2
    fi
  done
  after=$(jq -r 'map(.id) | max' "$page")
done
for type in $missing; do
  echo "capture.sh: no $type event after the window's start: the test builds its payload" >&2
done
