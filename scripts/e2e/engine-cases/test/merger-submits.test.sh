#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd)
lib=$root/scripts/e2e/lib
cases=$root/scripts/e2e/engine-cases
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

check() {
  local want=$1 line=$2 actual=0 output
  shift 2
  output=$("$@" 2>&1) || actual=$?
  if [[ $actual != "$want" || $output != *"$line"* ]]; then
    printf 'wanted exit %s and %s; got exit %s:\n%s\n' "$want" "$line" "$actual" "$output" >&2
    return 1
  fi
  printf '%s\n' "$output"
}

boot() (
  export SINGLE_NODE_REPOSITORY=example/train SINGLE_NODE_IMPLEMENT_APP_ID=101
  export SINGLE_NODE_TRAIN_APP_CLIENT_ID=Iv1.example SINGLE_NODE_TRAIN_APP_KEY_FILE="$work/key.pem"
  export SINGLE_NODE_TRAIN_INSTALLATION_ID=119 SINGLE_NODE_TRAIN_BROKER_URL=https://broker.example
  export SINGLE_NODE_TRAIN_BROKER_PROXY_URL=https://proxy.example SINGLE_NODE_TRAIN_BROKER_CA_FILE="$work/ca.pem"
  export SINGLE_NODE_TRAIN_PROFILES='GITHUB_MERGE_BOT_STAGE GITHUB_MERGE_BOT_STAGE_WORKFLOWS GITHUB_MERGE_BOT_LAND GITHUB_MERGE_BOT_LAND_WORKFLOWS GITHUB_DISPATCH_CHECKS'
  printf 'fixture key' >"$work/key.pem"
  cp "$work/key.pem" "$work/ca.pem"
  if [[ $1 == missing-profile ]]; then
    export SINGLE_NODE_TRAIN_PROFILES='GITHUB_MERGE_BOT_STAGE GITHUB_MERGE_BOT_STAGE_WORKFLOWS GITHUB_MERGE_BOT_LAND GITHUB_MERGE_BOT_LAND_WORKFLOWS'
  fi
  if [[ $1 == shared-repo ]]; then unset SINGLE_NODE_REPOSITORY; fi
  if [[ $1 == same-app ]]; then export SINGLE_NODE_IMPLEMENT_APP_ID=5341240; fi
  if [[ $1 == missing-key ]]; then unset SINGLE_NODE_TRAIN_APP_KEY_FILE; fi
  . "$lib/rig-train.sh" || { echo 'no merge train preflight on this revision'; return 1; }
  fail() { printf '%s\n' "$*" >&2; exit 1; }
  train_github_read() {
    case "$1" in
      repos/example/train) printf '{"full_name":"example/train","default_branch":"main","allow_squash_merge":true}\n' ;;
      'repos/example/train/pulls?state=open&per_page=1') printf '%s\n' "$fixture_pulls" ;;
      repos/example/train/rules/branches/main) printf '%s\n' "$fixture_rules" ;;
      *) return 99 ;;
    esac
  }
  train_app_read() {
    case "$1" in
      app) printf '{"id":5341240,"slug":"train"}\n' ;;
      repos/example/train/installation) printf '%s\n' "$fixture_installation" ;;
      *) return 99 ;;
    esac
  }
  local good='[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"merge-bot","integration_id":5341240}]}}]'
  local fixture_rules=$good fixture_installation='{"id":119,"app_id":5341240}' fixture_pulls='[]'
  case $1 in
    wrong-check-app) fixture_rules='[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"merge-bot","integration_id":101}]}}]' ;;
    no-check) fixture_rules='[]' ;;
    unpinned-check) fixture_rules='[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"merge-bot"}]}}]' ;;
    native-queue) fixture_rules=$(jq -c '. + [{"type":"merge_queue"}]' <<<"$good") ;;
    missing-installation) train_app_read() { return 22; } ;;
    wrong-installation) fixture_installation='{"id":120,"app_id":5341240}' ;;
    other-open-pull) fixture_pulls='[{"number":9}]' ;;
  esac
  train_require_inputs
  train_preflight
  start_train_worker() { train_worker_url=http://127.0.0.1:9090; }
  kit=$work
  local expected_mode=land
  if [[ $1 == held ]]; then expected_mode=off; fi
  start_scratch_dispatch() {
    [[ $1 == "$work/envoy-dispatch" ]] &&
      [[ $DISPATCH_MERGE_WINDOW_REPOS == example/train && $DISPATCH_MERGE_WINDOW_WORKER_URL == http://127.0.0.1:9090 ]] &&
      [[ $DISPATCH_APP_CLIENT_ID == Iv1.example && $DISPATCH_APP_PEM_B64 == 'fixture key' ]] &&
      [[ $DISPATCH_MERGE_BOT_GROUP_SIZES == example/train=1 && $DISPATCH_MERGE_BOT_MODES == "example/train=$expected_mode" ]] &&
      [[ $DISPATCH_BROKER_URL == https://broker.example && $DISPATCH_BROKER_PROXY_URL == https://proxy.example ]] &&
      [[ $DISPATCH_BROKER_CA_FILE == "$work/ca.pem" ]] &&
      printf 'Dispatch received %s for %s\n' "$DISPATCH_MERGE_BOT_MODES" "$train_app_login"
  }
  if [[ $1 == held ]]; then
    train_start_dispatch off
  else
    train_start_dispatch land
  fi
)

judge() { bash "$cases/merger-submits.sh" --judge "$1"; }

cat >"$work/green.json" <<'JSON'
{
  "issue": "SNTEST-1", "repo": "example/train", "base": "main", "app_id": 5341240,
  "app_login": "train[bot]", "worker_login": "worker[bot]",
  "pull": {"number": 7, "draft": false, "merged": true, "merged_at": "2026-01-01T00:03:00Z", "merged_by": {"login": "train[bot]"}, "merge_commit_sha": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "base": {"ref": "main", "repo": {"full_name": "example/train"}}, "head": {"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "ref": "legion/SNTEST-1"}},
  "timeline": [{"event": "ready_for_review", "actor": {"login": "worker[bot]"}, "created_at": "2026-01-01T00:01:00Z"}],
  "checks": {"total_count": 1, "check_runs": [{"name": "merge-bot", "head_sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "app": {"id": 5341240}, "conclusion": "success", "completed_at": "2026-01-01T00:02:00Z"}]},
  "journal": [{"number": 7, "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}],
  "record": {"mode": "a2", "delivery_set": {"record_revision": 3, "pull_requests": [{"repo": "example/train", "number": 7, "task_id": "build"}]},
    "session_requests": [{"role": "merger", "task_id": "build", "request_id": "request", "current_attempt": "attempt"}],
    "session_facts": [{"role": "merger", "state": "running", "request_id": "request", "session_attempt": "attempt", "session_id": "merger-session"}],
    "finalized": [{"repo": "example/train", "number": 7, "task_id": "build", "base_ref": "main", "outcome": "merged", "protected_base": true, "in_delivery_set": true, "merged_commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}],
    "reports": [{"request_id": "request", "session_attempt": "attempt", "report_id": "report", "author": {"session": "merger-session"}, "evidence": {"end_commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "pull_requests": [{"repo":"example/train","number":7,"head":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}}]},
  "waits": [{"attempt_id": "attempt", "ends_on": [{"type": "merge_queue.entry_changed"}], "state": "woken", "declared_event_seq": 11, "delivered_at": "2026-01-01T00:02:30Z", "deadline": "2026-01-01T00:20:00Z"}],
  "engine": [{"issue_key": "SNTEST-1", "event_seq": 12, "type": "merge_queue.entry_changed", "payload": {"entry_id": "entry", "state": "building"}},
    {"issue_key": "SNTEST-1", "event_seq": 13, "type": "pull_request.finalized", "payload": {}},
    {"issue_key": "SNTEST-1", "event_seq": 14, "type": "work.report_recorded", "payload": {"request_id": "request", "session_attempt": "attempt", "outcome": "pass", "late": false}}],
  "events": [{"seq": 20, "type": "request.answered", "payload": {"request_kind":"delivery_set", "answer":"committed", "result":{"record_revision":3}}},
    {"seq": 21, "type": "merge_queue.entry_changed", "payload": {"payload": {"entry_id": "entry", "repo": "example/train", "number": 7}}},
    {"seq": 22, "type": "pull_request.finalized", "payload": {"payload": {"repo": "example/train", "number": 7, "task_id": "build", "outcome": "merged", "merged_commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}}],
  "deliveries": [{"seq": 22, "event_id": "dispatch-101", "session_id": "merger-session", "published_destinations": ["notifications.agent.merger-session"],
    "published_at": 45, "report_id": "report", "reported_at": 40,
    "payload": {"repo": "example/train", "number": 7, "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
      "outcome": "merged", "merged_commit": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "base_ref": "main", "protected_base": true}}],
  "transcript": [{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash","id":"ready","arguments":{"command":"gh pr ready 7 -R example/train"}}]}},
    {"type":"custom_message","customType":"envoy-message","display":true,"timestamp":"1970-01-01T00:00:35.000Z",
      "details":{"event_id":"dispatch-101"},"content":"envoy:\n  to: you (merger-session)\n  id: dispatch-101\n  dispatch:\n    type: pull_request.finalized"},
    {"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"report","id":"report","arguments":{"outcome":"pass"}}]}}]
}
JSON

if [[ ${1:-all} != judge ]]; then
  check 1 SINGLE_NODE_REPOSITORY boot shared-repo
  check 1 SINGLE_NODE_TRAIN_APP_KEY_FILE boot missing-key
  check 1 GITHUB_DISPATCH_CHECKS boot missing-profile
  check 1 'distinct from the merge-bot App' boot same-app
  check 1 'requires merge-bot from App' boot no-check
  check 1 'requires merge-bot from App' boot wrong-check-app
  check 1 'requires merge-bot from App' boot unpinned-check
  check 1 'native merge queue' boot native-queue
  check 1 'cannot read the merge-bot App' boot missing-installation
  check 1 'installation 119' boot wrong-installation
  check 1 'already has an open pull request' boot other-open-pull
  check 0 'example/train=land for train[bot]' boot land
  check 0 'example/train=off for train[bot]' boot held
fi

if [[ ${1:-all} != boot ]]; then
  control() {
    local message=$1 mutation=$2
    jq "$mutation" "$work/green.json" >"$work/control.json"
    check 1 "$message" judge "$work/control.json"
  }
  jq '.transcript[1].content = "envoy:\n  id: dispatch-101\n  dispatch:\n    type: pull_request.finalized" |
    .deliveries[0].published_at = 30' "$work/green.json" >"$work/control.json"
  check 3 'no recognized private finalization card' judge "$work/control.json"
  jq '.transcript[1].content |= sub("  to:"; "  recipient:") |
    .deliveries[0].published_at = 30' "$work/green.json" >"$work/control.json"
  check 3 'no recognized private finalization card' judge "$work/control.json"
  control 'merger reported before its session received finalization' '.transcript[1].timestamp = "1970-01-01T00:00:41.000Z"'
  control 'no matching finalization delivery reached the merger before its report' '.deliveries[0].session_id = "elsewhere-session" | .deliveries[0].published_destinations = ["notifications.agent.elsewhere-session"]'
  control 'no matching finalization delivery reached the merger before its report' '.deliveries[0].published_destinations = []'
  control 'no matching finalization delivery reached the merger before its report' '.deliveries[0].payload.head = "stale"'
  control 'native enqueue or direct merge' '.transcript[0].message.content[0].arguments.command = "gh api graphql -f query=mutation{enqueuePullRequest(input:{pullRequestId:\"PR_7\"}){clientMutationId}}"'
  control 'native enqueue or direct merge' '.transcript[0].message.content[0].arguments.command = "gh pr merge 7 --squash --match-head-commit aaaa"'
  control 'native enqueue or direct merge' '.transcript[0].message.content[0].arguments.command = "gh api -X PUT repos/example/train/pulls/7/merge -f sha=aaaa"'
  control 'did not mark the bound pull request ready' '.transcript[0].message.content |= map(select(.id != "ready"))'
  control 'did not mark the bound pull request ready' '.timeline[0].actor.login = "someone-else[bot]"'
  control 'did not mark the bound pull request ready' '.record.delivery_set.pull_requests[0].number = 8'
  control 'no uniquely bound running merger attempt' '.record.session_facts[0].session_attempt = "different-attempt"'
  control 'queue event did not wake' '.waits[0].delivered_at = .waits[0].deadline'
  control 'queue event did not wake' '.waits[0].ends_on[0].id = "different-entry"'
  control 'queue event did not wake' '.events[1].payload.payload.number = 8'
  control 'no exact-head merge-bot check and matching train merge' '.checks.check_runs[0].app.id = 101'
  control 'no exact-head merge-bot check and matching train merge' '.checks = {total_count:0,check_runs:[]} | .pull.merged = false | .journal = []'
  control 'no exact-head merge-bot check and matching train merge' '.checks.check_runs[0].head_sha = "wrong"'
  control 'no exact-head merge-bot check and matching train merge' '.journal = []'
  control 'no exact-head merge-bot check and matching train merge' '.pull.merged_by.login = "worker[bot]"'
  control 'Dispatch did not finalize the bound pull request as merged' '.events[2].payload.payload.outcome = "closed"'
  control 'no matching finalization delivery reached the merger before its report' '.deliveries[0].payload.outcome = "closed"'
  control 'merger did not report after Dispatch finalized' '.engine[2].event_seq = 10'
  control 'merger did not report after Dispatch finalized' '.record.reports[0].author.session = "different-session"'
  control 'merger did not report after Dispatch finalized' '.record.reports[0].evidence.pull_requests[0].head = "stale"'
  jq '.transcript = []' "$work/green.json" >"$work/control.json"
  check 3 'UNKNOWN: merger transcript' judge "$work/control.json"
  jq '.engine = []' "$work/green.json" >"$work/control.json"
  check 3 'UNKNOWN: Dispatch engine events' judge "$work/control.json"
  jq 'del(.transcript[1])' "$work/green.json" >"$work/control.json"
  check 3 'all-destinations published_at' judge "$work/control.json"
  jq 'del(.transcript[1]) | .deliveries[0].published_at = 30' "$work/green.json" >"$work/control.json"
  check 0 'PASS merger-submits' judge "$work/control.json"
  check 0 'PASS merger-submits' judge "$work/green.json"
fi
