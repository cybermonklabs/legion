#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317 # Bun code uses literal template syntax; cleanup is trap-invoked
set -euo pipefail
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

usage() {
  cat <<'EOF'
Usage: e2e-local.sh [--binaries DIR] [--help]
       e2e-local.sh --merge-state [e2e-merge-state.sh option...]

Boot a throwaway NATS and the local Envoy listener beside one session that no
agent runs, which has a list and a presence on that NATS
(internal/testnats/cmd/fixturesessions). Submit signed public GitHub fixtures
and three direct messages to that session, two of them spelling "no reply
wanted" the two ways the wire allows, the JSON literal false and the old string
"none". Read what the listener published, and prove the topics, the payloads,
the settlements of checks and what the client's renderer shows of each. Prove
too how the listener refuses a send to an unknown session, a publish to a
project's wake subject and a send whose bus is gone. Write raw and rendered
acceptance evidence to packages/envoy/out/e2e/. NATS is a server of this
checkout's own build (internal/testnats/cmd/natsd), so no container runtime is
needed.

--merge-state runs e2e-merge-state.sh beside this script instead: the same
stack with envoy-dispatch's merge-state reader and a GitHub stand-in, proving
that a session that follows a pull request's topics is told once when a push
makes its head conflict with its base. It needs LEGION_TEST_PG_DSN.
EOF
}

binaries_dir=""
case "${1:-}" in
  "") ;;
  --merge-state)
    exec bash "$(dirname "${BASH_SOURCE[0]}")/e2e-merge-state.sh" "${@:2}"
    ;;
  --binaries)
    if [[ $# != 2 || ! -d "$2" ]]; then
      printf 'ERR: --binaries needs a directory containing listener, natsd, fixturebuckets and fixturesessions.\n' >&2
      exit 2
    fi
    binaries_dir="$(cd "$2" && pwd)"
    ;;
  --help|-h)
    usage
    exit 0
    ;;
  *)
    printf 'ERR: unknown option: %s\n' "$1" >&2
    usage >&2
    exit 2
    ;;
esac

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
envoy_dir="$(cd "${script_dir}/.." && pwd)"
readonly envoy_dir
repo_root="$(cd "${envoy_dir}/../.." && pwd)"
readonly repo_root
fixture_dir="${script_dir}/fixtures/github"
readonly fixture_dir
out_dir="${envoy_dir}/out/e2e"
readonly out_dir

webhook_secret="e2e-local"
readonly webhook_secret
session_id="ses_e2e_local"
readonly session_id
absent_session_id="ses_e2e_local_absent"
readonly absent_session_id

readonly envelopes_file="${out_dir}/envelopes.jsonl"
readonly rendered_ts_file="${out_dir}/rendered-ts.txt"
readonly direct_response_file="${out_dir}/direct-send-response.json"
readonly no_reply_false_response_file="${out_dir}/no-reply-false-send-response.json"
readonly no_reply_none_response_file="${out_dir}/no-reply-none-send-response.json"
readonly registry_session_response_file="${out_dir}/registry-session-response.json"
readonly registry_missing_response_file="${out_dir}/registry-missing-response.json"
readonly wake_publish_response_file="${out_dir}/wake-publish-response.json"
readonly listener_log_file="${out_dir}/listener.log"
readonly session_log_file="${out_dir}/session.log"
readonly subscriber_log_file="${out_dir}/subscriber.log"
readonly nats_log_file="${out_dir}/nats.log"
readonly listener_binary="${out_dir}/listener"
readonly nats_binary="${out_dir}/natsd"
readonly fixturebuckets_binary="${out_dir}/fixturebuckets"
readonly fixturesessions_binary="${out_dir}/fixturesessions"
readonly nats_store_dir="${out_dir}/nats-store"
readonly lock_file="${out_dir}/run.lock"
readonly session_ready_fifo="${out_dir}/session-ready.fifo"
readonly subscriber_ready_fifo="${out_dir}/subscriber-ready.fifo"
readonly absent_session_response_file="${out_dir}/absent-session-response.json"
readonly bus_down_response_file="${out_dir}/bus-down-send-response.json"
readonly bus_down_headers_file="${out_dir}/bus-down-send-headers.txt"
readonly bus_down_result_file="${out_dir}/bus-down-send-result.txt"
readonly bus_down_client_file="${out_dir}/bus-down-client-error.json"

listener_pid=""
session_pid=""
subscriber_pid=""
nats_pid=""

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  # This run checks nothing of the listener's own stop, so the listener is ended at once.
  if [[ -n "$listener_pid" ]] && kill -0 "$listener_pid" 2>/dev/null; then
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
  for pid in $(jobs -p) "$subscriber_pid" "$session_pid" "$listener_pid" "$nats_pid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf "$session_ready_fifo" "$subscriber_ready_fifo" "$nats_store_dir"
  exit "$rc"
}

commands=(bun curl flock jq openssl)
if [[ -z "$binaries_dir" ]]; then
  commands+=(go)
fi
for command in "${commands[@]}"; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done

mkdir -p "$out_dir"
exec {lock_fd}>"$lock_file"
flock -n "$lock_fd" || {
  printf 'ERR: another run of e2e-local.sh is using %s; this run removed nothing.\n' "$out_dir" >&2
  exit 3
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

rm -f "$envelopes_file" "$rendered_ts_file" \
  "$direct_response_file" "$no_reply_false_response_file" "$no_reply_none_response_file" \
  "$absent_session_response_file" "$bus_down_response_file" "$bus_down_headers_file" "$bus_down_result_file" "$bus_down_client_file" \
  "$registry_session_response_file" "$registry_missing_response_file" "$wake_publish_response_file" \
  "$listener_log_file" "$session_log_file" "$subscriber_log_file" "$nats_log_file" \
  "$listener_binary" "$nats_binary" "$fixturebuckets_binary" "$fixturesessions_binary" "$session_ready_fifo" "$subscriber_ready_fifo"
rm -rf "$nats_store_dir"
: >"$envelopes_file"
: >"$nats_log_file"
: >"$listener_log_file"
: >"$session_log_file"
: >"$subscriber_log_file"
mkfifo "$session_ready_fifo" "$subscriber_ready_fifo"

if [[ -n "$binaries_dir" ]]; then
  printf 'using prebuilt listener, NATS server, fixturebuckets and fixturesessions\n'
  cp "$binaries_dir/listener" "$listener_binary"
  cp "$binaries_dir/natsd" "$nats_binary"
  cp "$binaries_dir/fixturebuckets" "$fixturebuckets_binary"
  cp "$binaries_dir/fixturesessions" "$fixturesessions_binary"
else
  printf 'building listener, NATS server, fixturebuckets and fixturesessions\n'
  (
    cd "$envoy_dir"
    go build -o "$listener_binary" ./cmd/listener
    go build $(scripts/nats-server-stamp.sh) -o "$nats_binary" ./internal/testnats/cmd/natsd
    go build $(scripts/nats-server-stamp.sh) -o "$fixturebuckets_binary" ./internal/testnats/cmd/fixturebuckets
    go build -o "$fixturesessions_binary" ./internal/testnats/cmd/fixturesessions
  )
fi

printf 'starting NATS\n'
"$nats_binary" -p "${E2E_NATS_PORT:--1}" -store_dir "$nats_store_dir" >"$nats_log_file" 2>&1 &
nats_pid=$!

stop_nats() {
  if [[ -n "$nats_pid" ]] && kill -0 "$nats_pid" 2>/dev/null; then
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  nats_pid=""
}

wait_for_nats() {
  local deadline=$((SECONDS + 30))
  local banner address
  while ((SECONDS < deadline)); do
    if ! kill -0 "$nats_pid" 2>/dev/null; then
      printf 'ERR: the NATS server this script started ended before it was ready.\n' >&2
      cat "$nats_log_file" >&2
      return 1
    fi
    if grep -q 'Server is ready' "$nats_log_file"; then
      address="$(sed -n 's/.*Listening for client connections on \([^ ]*:[0-9][0-9]*\)$/\1/p' "$nats_log_file" | head -n1)"
      if [[ ! "$address" =~ ^[^:]+:[0-9]+$ ]]; then
        printf 'ERR: the NATS server this script started is ready but named no client address.\n' >&2
        cat "$nats_log_file" >&2
        return 1
      fi
      banner="$(curl -s --max-time 1 "telnet://${address}" </dev/null 2>/dev/null || true)"
      if [[ "$banner" == 'INFO '* ]]; then
        nats_url="nats://${address}"
        return 0
      fi
    fi
    sleep 0.25
  done
  printf 'ERR: the NATS server this script started did not accept connections within 30 seconds.\n' >&2
  cat "$nats_log_file" >&2
  return 1
}

printf 'waiting for NATS\n'
wait_for_nats
readonly nats_url
printf 'NATS: %s\n' "$nats_url"

printf 'provisioning NATS with the operator-managed buckets and the stores of the sessions\n'
"$fixturebuckets_binary" -url "$nats_url" -native-stores -role-stores -private-projects-synced

printf 'starting listener\n'
# The bus-down answers are asked for twice side by side by one sender, so a sender limit taken
# from the caller's environment could answer one of them 429; this listener runs with none.
env -u ENVOY_SENDER_MESSAGES_PER_MINUTE -u ENVOY_SENDER_MESSAGE_BURST \
  PORT="${E2E_PORT:-0}" \
  ENVOY_MACHINE_ID=e2e-local \
  NATS_URLS="$nats_url" \
  ENVOY_WEBHOOKS=github \
  ENVOY_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
  ENVOY_VERDICT_APP_ID=2 \
  ENVOY_CI_DEBOUNCE=250ms \
  "$listener_binary" >"$listener_log_file" 2>&1 &
listener_pid=$!

wait_for_listener() {
  local deadline=$((SECONDS + 30))
  local addr
  while ((SECONDS < deadline)); do
    addr="$(jq -Rnr '[inputs | fromjson? | objects | select(.msg == "envoy-listener listening") | .addr][0] // empty' "$listener_log_file")"
    if [[ -n "$addr" ]]; then
      listener_url="http://${addr}"
      return 0
    fi
    if ! kill -0 "$listener_pid" 2>/dev/null; then
      printf 'ERR: the listener this script started ended before it was listening.\n' >&2
      cat "$listener_log_file" >&2
      return 1
    fi
    sleep 0.25
  done
  printf 'ERR: the listener did not report its address within 30 seconds.\n' >&2
  cat "$listener_log_file" >&2
  return 1
}

printf 'waiting for the listener address\n'
wait_for_listener
readonly listener_url
printf 'listener: %s\n' "$listener_url"

wait_for_health() {
  local deadline=$((SECONDS + 30))
  local body
  while ((SECONDS < deadline)); do
    if body="$(curl -fsS "${listener_url}/healthz" 2>/dev/null)" && [[ "$body" == *'"status":"healthy"'* ]]; then
      return 0
    fi
    sleep 0.25
  done
  printf 'ERR: listener did not become healthy within 30 seconds.\n' >&2
  cat "$listener_log_file" >&2
  return 1
}

printf 'waiting for listener health\n'
wait_for_health

printf 'putting one session on NATS\n'
"$fixturesessions_binary" -url "$nats_url" -hear \
  -session "${session_id}=notifications.github.example-org.example-repo.>" \
  >"$session_ready_fifo" 2>"$session_log_file" &
session_pid=$!
if ! IFS= read -r -t 30 session_ready <"$session_ready_fifo" || [[ "$session_ready" != "fixturesessions: 1 sessions stand" ]]; then
  printf 'ERR: the session %s does not stand on NATS.\n' "$session_id" >&2
  cat "$session_log_file" >&2
  exit 3
fi

(
  cd "$repo_root/scripts"
  exec env E2E_NATS_URL="$nats_url" E2E_ENVELOPES_FILE="$envelopes_file" bun -e '
    import { appendFileSync } from "node:fs";
    import { connect } from "@nats-io/transport-node";

    const url = process.env.E2E_NATS_URL;
    const output = process.env.E2E_ENVELOPES_FILE;
    if ([url, output].some((value) => value === undefined)) throw new Error("capture configuration is invalid");
    const connection = await connect({ servers: url, name: "envoy-e2e-capture" });
    const subscription = connection.subscribe("notifications.>");
    process.stdout.write("ready\n");
    for await (const message of subscription) {
      // Under notifications.envoy. lie the records of the services and the lists of the sessions, which
      // are no envelopes.
      if (!message.subject.startsWith("notifications.envoy.")) appendFileSync(output, `${message.string()}\n`);
    }
  ' >"$subscriber_ready_fifo" 2>"$subscriber_log_file"
) &
subscriber_pid=$!

if ! IFS= read -r -t 5 subscriber_ready <"$subscriber_ready_fifo" || [[ "$subscriber_ready" != "ready" ]]; then
  printf 'ERR: NATS capture subscriber did not become ready.\n' >&2
  cat "$subscriber_log_file" >&2
  exit 3
fi

post_github() {
  local event=$1
  local fixture=$2
  local delivery
  delivery="e2e-${event}-$(basename "$fixture" .json)"
  local signature
  local status

  signature="sha256=$(openssl dgst -sha256 -hmac "$webhook_secret" <"$fixture" | cut -d ' ' -f 2)"
  status="$(curl -sS -o "${out_dir}/response-${delivery}.txt" -w '%{http_code}' \
    -X POST "${listener_url}/webhook/github" \
    -H 'Content-Type: application/json' \
    -H "X-GitHub-Event: ${event}" \
    -H "X-GitHub-Delivery: ${delivery}" \
    -H "X-Hub-Signature-256: ${signature}" \
    --data-binary "@${fixture}")"
  if [[ "$status" != 200 ]]; then
    printf 'ERR: %s fixture was rejected with HTTP %s.\n' "$(basename "$fixture")" "$status" >&2
    cat "${out_dir}/response-${delivery}.txt" >&2
    return 1
  fi
}

wait_for_topic_count() {
  local topic=$1
  local expected=$2
  local deadline=$((SECONDS + 20))
  local count
  while ((SECONDS < deadline)); do
    count="$(jq -rs --arg topic "$topic" '[.[] | select(.topic == $topic)] | length' "$envelopes_file")"
    if ((count >= expected)); then
      return 0
    fi
    sleep 0.25
  done
  printf 'ERR: expected %s captures on %s within 20 seconds.\n' "$expected" "$topic" >&2
  return 1
}

direct_message=$'Direct acceptance summary.\n\nDirect second paragraph.\n\nDirect third paragraph.'
direct_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg message "$direct_message" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message}')"
printf 'posting direct message\n'
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$direct_body" >"$direct_response_file"
jq -e --arg recipient "$session_id" --arg message "$direct_message" \
  '.recipient == $recipient and .topic == ("notifications.agent." + $recipient) and .payload_summary == "Direct acceptance summary." and .payload == $message' \
  "$direct_response_file" >/dev/null || {
  printf 'ERR: direct send response did not retain the three-paragraph message contract.\n' >&2
  exit 1
}

printf 'posting the two spellings of a message that wants no reply\n'
no_reply_false_message="No-reply direct message written false."
no_reply_false_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg message "$no_reply_false_message" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message,expects_reply:false}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$no_reply_false_body" >"$no_reply_false_response_file"
jq -e --arg message "$no_reply_false_message" \
  '.payload_summary == $message and .expects_reply == false' \
  "$no_reply_false_response_file" >/dev/null || {
  printf 'ERR: a send writing expects_reply false was not answered the JSON literal false.\n' >&2
  cat "$no_reply_false_response_file" >&2
  exit 1
}

no_reply_none_message="No-reply direct message written none."
no_reply_none_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg message "$no_reply_none_message" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message,expects_reply:"none"}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$no_reply_none_body" >"$no_reply_none_response_file"
jq -e --arg message "$no_reply_none_message" \
  '.payload_summary == $message and .expects_reply == "none"' \
  "$no_reply_none_response_file" >/dev/null || {
  printf 'ERR: a send writing the old expects_reply "none" was not answered that same word.\n' >&2
  cat "$no_reply_none_response_file" >&2
  exit 1
}

printf 'posting a direct message to an unregistered session\n'
absent_summary="Absent session acceptance summary."
absent_body="$(jq -nc \
  --arg session_id "$absent_session_id" \
  --arg message "$absent_summary" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message}')"
absent_status="$(curl -sS -o "$absent_session_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$absent_body")"
if [[ "$absent_status" != 404 ]] || ! jq -e --arg session_id "$absent_session_id" \
  '.error | startswith("no live session " + $session_id)' "$absent_session_response_file" >/dev/null; then
  printf 'ERR: a send to the unregistered session %s answered HTTP %s, not a 404 naming it.\n' \
    "$absent_session_id" "$absent_status" >&2
  cat "$absent_session_response_file" >&2
  exit 1
fi

direct_event_id="$(jq -er '.event_id | strings | select(length > 0)' "$direct_response_file")"

count_listener_records() {
  local selector=$1
  jq -R 'fromjson? // empty | select(type == "object")' "$listener_log_file" \
    | jq -s --arg session_id "$session_id" --arg absent_session_id "$absent_session_id" \
      --arg direct_event_id "$direct_event_id" '
      def caller_metadata:
        .credential == "none" and .principal == ""
        and ((.request_id // "") | test("^[0-9a-f]{32}$"))
        and ((.peer // "") | test("^127\\.0\\.0\\.1:[1-9][0-9]*$"))
        and ((has("message") or has("payload") or has("payload_summary") or has("payload_ref")) | not);
      [.[] | select('"${selector}"')]
      | if all(.[]; caller_metadata) then length
        else error("listener caller record is missing metadata or contains a message field")
        end'
}

wait_for_listener_record() {
  local description=$1
  local selector=$2
  local deadline=$((SECONDS + 10))
  local count=0
  while ((SECONDS < deadline)); do
    count="$(count_listener_records "$selector")"
    if ((count != 0)); then
      break
    fi
    sleep 0.25
  done
  if ((count != 1)); then
    printf 'ERR: expected exactly one %s record in the listener log; found %s.\n' "$description" "$count" >&2
    return 1
  fi
}

printf 'asserting the listener request records\n'
wait_for_listener_record 'accepted send' \
  '.msg == "listener send" and .level == "INFO" and .outcome == "accepted" and .status == 200
   and .target_session == $session_id and .source == "agent" and .source_session == "octocat"
   and .route == "/v1/messages/send" and .event_id == $direct_event_id'
wait_for_listener_record 'refused send' \
  '.msg == "listener send" and .level == "WARN" and .outcome == "no_live_session" and .status == 404
   and .target_session == $absent_session_id and .source == "agent" and .source_session == "octocat"
   and .route == "/v1/messages/send" and (.event_id | length) > 0'

registry_status="$(curl -sS -o "$registry_session_response_file" -w '%{http_code}' \
  "${listener_url}/v1/registry/${session_id}?view=registration")"
if [[ "$registry_status" != 200 ]] || ! jq -e --arg session_id "$session_id" \
  '.session_id == $session_id and .state == "live" and (.client_instance_id | length > 0)' \
  "$registry_session_response_file" >/dev/null; then
  printf 'ERR: the registry read of the running session did not answer its own registration.\n' >&2
  cat "$registry_session_response_file" >&2
  exit 1
fi

missing_session_id="ses_e2e_local_never_registered"
missing_status="$(curl -sS -o "$registry_missing_response_file" -w '%{http_code}' \
  "${listener_url}/v1/registry/${missing_session_id}")"
if [[ "$missing_status" != 404 ]] || ! jq -e --arg session_id "$missing_session_id" \
  '. == {error: ("no live session " + $session_id + "; this listener does not know when it last registered"), state: "gone"}' "$registry_missing_response_file" >/dev/null; then
  printf 'ERR: an unregistered session id was not refused 404 with "no live session <id>", state gone and the listener saying it cannot name the last registration.\n' >&2
  exit 1
fi

printf 'publishing to the wake subject of a project\n'
wake_subject="notifications.legion.acme.wake"
wake_publish_status="$(curl -sS -o "$wake_publish_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"${wake_subject}\",\"source_session\":\"octocat\",\"message\":\"Refused project wake.\"}")"
if [[ "$wake_publish_status" != 400 ]] || ! jq -e --arg subject "$wake_subject" \
  '.error | contains($subject)' "$wake_publish_response_file" >/dev/null; then
  printf 'ERR: a publish to %s answered HTTP %s, not a 400 naming it.\n' "$wake_subject" "$wake_publish_status" >&2
  cat "$wake_publish_response_file" >&2
  exit 1
fi

post_github issue_comment "${fixture_dir}/issue-comment-created.json"
post_github issue_comment "${fixture_dir}/issue-comment-edited.json"
post_github issue_comment "${fixture_dir}/issue-comment-pr-created.json"
post_github pull_request "${fixture_dir}/pull-request-opened.json"
post_github check_suite "${fixture_dir}/check-suite-first.json"
post_github check_run "${fixture_dir}/check-run-first.json"
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 1

post_github pull_request "${fixture_dir}/pull-request-synchronize.json"
post_github check_suite "${fixture_dir}/check-suite-second.json"
post_github check_run "${fixture_dir}/check-run-second.json"
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 2

post_github check_run "${fixture_dir}/check-run-cancelled.json"
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 3

post_github check_run "${fixture_dir}/check-run-superseding.json"
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 4

post_github pull_request "${fixture_dir}/pull-request-closed-merged.json"
post_github workflow_run "${fixture_dir}/workflow-run-with-pr.json"
post_github workflow_run "${fixture_dir}/workflow-run-without-pr.json"
post_github workflow_run "${fixture_dir}/e2e-workflow-run-default-branch-schedule.json"
post_github workflow_run "${fixture_dir}/e2e-workflow-run-default-branch-push.json"
post_github workflow_run "${fixture_dir}/e2e-workflow-run-other-branch-dispatch.json"
post_github check_run "${fixture_dir}/check-run-actions-job-without-pr.json"
post_github check_run "${fixture_dir}/check-run-actions-job-merge-queue.json"
post_github push "${fixture_dir}/push.json"
post_github pull_request "${fixture_dir}/e2e-same-name-pull-request-opened.json"
post_github check_run "${fixture_dir}/e2e-same-name-experiment-check-queued.json"
post_github check_run "${fixture_dir}/e2e-same-name-grade-check-queued.json"
post_github workflow_run "${fixture_dir}/e2e-same-name-experiment-workflow-completed.json"
post_github workflow_run "${fixture_dir}/e2e-same-name-grade-workflow-completed.json"
post_github check_run "${fixture_dir}/e2e-same-name-experiment-check-failed.json"
post_github check_run "${fixture_dir}/e2e-same-name-grade-check-passed.json"
post_github check_suite "${fixture_dir}/e2e-same-name-experiment-suite-completed.json"
post_github check_suite "${fixture_dir}/e2e-same-name-grade-suite-completed.json"
wait_for_topic_count "notifications.github.example-org.example-repo.pr.43.checks" 1

count_github_envelopes() {
  jq -s '[.[] | select(.topic | startswith("notifications.github.example-org.example-repo."))] | length' "$envelopes_file"
}

github_deadline=$((SECONDS + 20))
while (($(count_github_envelopes) < 20 && SECONDS < github_deadline)); do
  sleep 0.25
done

printf 'envelopes by topic:\n'
jq -r '.topic' "$envelopes_file" | sort | uniq -c
jq -es --arg session_id "$session_id" --arg message "$direct_message" \
  --arg no_reply_false "$no_reply_false_message" --arg no_reply_none "$no_reply_none_message" '
  (map(select(.topic == "notifications.agent." + $session_id)) | length == 3 and .[0].payload == $message)
  and ([.[] | select(.payload_summary == $no_reply_false or .payload_summary == $no_reply_none)]
       | length == 2 and all(.expects_reply == false))
  and (map(select(.topic | startswith("notifications.github.example-org.example-repo."))) | length) == 20
  and (map(select(.topic | startswith("notifications.legion."))) | length) == 0
' "$envelopes_file" >/dev/null || {
  printf 'ERR: the listener did not publish the 20 GitHub envelopes and the three direct messages carrying one expects_reply vocabulary, or it published something for the refused wake.\n' >&2
  exit 1
}

jq -es --arg prefix "notifications.github.example-org.example-repo." '
  def published($delivery): map(select(.dedupe_key == "github.e2e-workflow_run-" + $delivery));
  (published("e2e-workflow-run-default-branch-schedule")
    | map(.topic) == [$prefix + "default_branch.workflow.e2e_yaml.completed.schedule", $prefix + "workflow.e2e_yaml.completed"]
      and (map(.event_id) | unique | length) == 1)
  and (published("e2e-workflow-run-default-branch-push")
    | map(.topic) == [$prefix + "default_branch.workflow.release-envoy-listener_yaml.completed.push", $prefix + "workflow.release-envoy-listener_yaml.completed"]
      and (map(.event_id) | unique | length) == 1)
  and (published("e2e-workflow-run-other-branch-dispatch")
    | map(.topic) == [$prefix + "workflow.dispatch-browser-nightly_yaml.completed"])
' "$envelopes_file" >/dev/null || {
  printf 'ERR: the listener did not publish each default-branch run as its copy and then its workflow envelope under one event id, and the other-branch run once on its workflow topic; the workflow runs it published:\n' >&2
  jq -c 'select(.dedupe_key | startswith("github.e2e-workflow_run-e2e-")) | {topic, dedupe_key, event_id}' "$envelopes_file" >&2
  exit 1
}

(
  cd "$repo_root/packages/envoy-client"
  E2E_ENVELOPES_FILE="$envelopes_file" E2E_RENDERED_TS_FILE="$rendered_ts_file" \
    E2E_SESSION_ID="$session_id" bun -e '
      import assert from "node:assert/strict";
      import { readFileSync, writeFileSync } from "node:fs";
      import { renderInbound } from "@legion/envoy-client/delivery";
      import { decode } from "@toon-format/toon";

      const envelopesFile = process.env.E2E_ENVELOPES_FILE;
      const renderedTSFile = process.env.E2E_RENDERED_TS_FILE;
      const sessionID = process.env.E2E_SESSION_ID;
      if ([envelopesFile, renderedTSFile, sessionID].some((value) => value === undefined)) {
        throw new Error("renderer configuration is invalid");
      }
      const envelopes = readFileSync(envelopesFile, "utf8").trim().split("\n").filter(Boolean);
      const sameNameTopic = "notifications.github.example-org.example-repo.pr.43.checks";
      const published = envelopes.filter((raw) => JSON.parse(raw).topic === sameNameTopic);
      assert.equal(published.length, 1, "same-named checks must publish one complete settlement");
      const event = JSON.parse(published[0]);
      const data = JSON.parse(event.payload);
      assert.equal(data.sha, "3333333333333333333333333333333333333333");
      assert.deepEqual(data.check_run_details, [
        {
          name: "test", id: 101, status: "completed", conclusion: "failure", group: "failed",
          disposition: "current", app_id: 15368, check_suite_id: "501",
          workflow: "experiment-tests", workflow_path: ".github/workflows/experiment-tests.yaml",
          workflow_event: "pull_request", workflow_run_id: "701",
          url: "https://example.invalid/example-org/example-repo/runs/101",
        },
        {
          name: "test", id: 102, status: "completed", conclusion: "success", group: "passed",
          disposition: "current", app_id: 15368, check_suite_id: "502",
          workflow: "grade-tests", workflow_path: ".github/workflows/grade-tests.yaml",
          workflow_event: "pull_request", workflow_run_id: "702",
          url: "https://example.invalid/example-org/example-repo/runs/102",
        },
      ], "published details must retain both same-named workflow results");
      assert.deepEqual(data.run_counts, {
        passed: 1, failed: 1, cancelled: 0, skipped: 0, running: 0, queued: 0, unresolved: 0,
      });
      assert.deepEqual(data.failing_checks, [
        { name: "test", url: "https://example.invalid/example-org/example-repo/runs/101" },
      ], "failing_checks must link the failed run, not the higher-ID success");
      assert.equal(Number(/(\d+) passed\b/.exec(event.payload_summary)?.[1]), 1);
      assert.equal(Number(/(\d+) failed\b/.exec(event.payload_summary)?.[1]), 1);
      assert.deepEqual(data.check_runs, [
        { name: "test", id: 102, conclusion: "success", app_id: 15368 },
      ], "legacy check_runs must keep one sorted entry per name");
      assert.deepEqual(data.passed, { count: 1, checks: ["test"] });
      assert.deepEqual(data.failed, { count: 0, checks: [] });

      const sessionCard = renderInbound(published[0], sessionID);
      assert.equal(sessionCard.skip, false);
      assert.equal(sessionCard.payloadShownAsText, undefined);
      const shown = decode(sessionCard.content).envoy.message;
      assert.deepEqual(shown.check_run_details, data.check_run_details,
        "generic TOON rendering must retain both run identities and outcomes");
      assert.deepEqual(shown.run_counts, data.run_counts);
      assert.deepEqual(shown.failing_checks, data.failing_checks);
      console.log("PASS: same-named checks retain failed 101/experiment-tests/701 and passed 102/grade-tests/702 through signed webhooks, publication and TOON rendering");
      const rendered = envelopes.map((raw) => renderInbound(raw, sessionID).content);
      writeFileSync(renderedTSFile, `${rendered.join("\n\n")}\n`);
    '
)

E2E_ENVELOPES_FILE="$envelopes_file" E2E_RENDERED_TS_FILE="$rendered_ts_file" \
  E2E_SESSION_ID="$session_id" bun -e '
    import { readFileSync } from "node:fs";

    const envelopesFile = process.env.E2E_ENVELOPES_FILE;
    const renderedTSFile = process.env.E2E_RENDERED_TS_FILE;
    const sessionID = process.env.E2E_SESSION_ID;
    if ([envelopesFile, renderedTSFile, sessionID].some((value) => value === undefined)) {
      throw new Error("assertion configuration is invalid");
    }
    const envelopes = readFileSync(envelopesFile, "utf8").trim().split("\n").filter(Boolean).map((raw) => JSON.parse(raw));
    const topic = (suffix) => `notifications.github.example-org.example-repo.${suffix}`;
    const require = (condition, message) => {
      if (!condition) throw new Error(message);
    };
    const withTopic = (name) => envelopes.filter((item) => item.topic === name);
    const payload = (item) => JSON.parse(item.payload);

    console.log("topic → summary");
    for (const item of envelopes) console.log(`${item.topic} → ${item.payload_summary}`);

    const directSummary = "Direct acceptance summary.";
    const directBody = `${directSummary}\n\nDirect second paragraph.\n\nDirect third paragraph.`;
    const directTopic = `notifications.agent.${sessionID}`;
    // Three sends reached this session subject: the three-paragraph message, and the two below
    // that want no reply. The one read here is the first of them, whose card the renderer
    // assertions at the end of this block are about.
    const directAll = withTopic(directTopic);
    require(directAll.length === 3, `direct envelope count = ${directAll.length}, want 3`);
    const direct = directAll.filter((item) => item.payload_summary === directSummary);
    require(direct.length === 1, `three-paragraph direct envelope count = ${direct.length}, want 1`);
    require(direct[0].source === "agent" && direct[0].source_session === "octocat", "direct envelope loses sender identity");
    require(direct[0].payload === directBody, "direct envelope loses the three-paragraph body");

    // One vocabulary on the bus. The sender that wrote the literal false and the sender that
    // wrote the old string "none" are both carried as the literal: the leniency is the listener
    // taking the old word in, never passing it on to whoever reads the envelope.
    const noReply = [
      "No-reply direct message written false.",
      "No-reply direct message written none.",
    ].map((summary) => {
      const found = directAll.filter((item) => item.payload_summary === summary);
      require(found.length === 1, `no-reply envelope count for ${summary} = ${found.length}, want 1`);
      return found[0];
    });
    for (const item of noReply) {
      require(item.expects_reply === false, `envelope ${item.payload_summary} carries expects_reply ${JSON.stringify(item.expects_reply)}, want the literal false`);
    }

    const lifecycle = withTopic(topic("pr.42"));
    require(lifecycle.length === 3, `pr lifecycle count = ${lifecycle.length}, want 3`);
    const actions = lifecycle.map(payload).map((item) => item.action);
    require(actions.join(",") === "opened,synchronize,closed", `pr lifecycle actions = ${actions.join(",")}`);
    const closed = payload(lifecycle[2]);
    require(closed.merged === "true" && closed.head_sha === "2222222222222222222222222222222222222222", "closed lifecycle payload loses merged head facts");

    const comments = withTopic(topic("issue.7.comment"));
    require(comments.length === 2, `issue comment count = ${comments.length}, want 2`);
    for (const item of comments) {
      const data = payload(item);
      require(item.payload_summary.startsWith("comment ") && data.kind === "comment" && data.repo === "example-org/example-repo" && data.number === "7", "issue comment lacks prose or structured payload");
    }

    const prComments = withTopic(topic("pr.42.comment"));
    require(prComments.length === 1, `pr comment count = ${prComments.length}, want 1`);
    const prComment = payload(prComments[0]);
    require(prComments[0].payload_summary === "comment on example-org/example-repo#42 by octocat: Please review the pull request." && prComment.kind === "comment" && prComment.parent_kind === "pr" && prComment.repo === "example-org/example-repo" && prComment.number === "42", "pr comment lacks prose or structured payload");

    const checks = withTopic(topic("pr.42.checks"));
    require(checks.length === 4, `checks count = ${checks.length}, want 4`);
    const checksBySHA = new Map();
    const attemptSet = (data) => new Map(data.check_runs.map((run) => [run.name, run.id]));
    for (const item of checks) {
      const data = payload(item);
      require(data.kind === "checks", "checks envelope has wrong payload kind");
      require(Array.isArray(data.check_runs) && data.check_runs.length > 0, "checks payload lacks a non-empty check_runs attempt set");
      require(data.check_runs.every((run) => typeof run.name === "string" && run.name.length > 0 && Number.isInteger(run.id) && run.id > 0), "check_runs entries need a name and a positive integer id");
      require(data.check_runs.every((run, index) => index === 0 || data.check_runs[index - 1].name < run.name), "check_runs must be sorted by name with one entry per name");
      require(data.latest_check_run_id === undefined && data.latest_completed_at === undefined, "checks payload still carries a scalar ordering field");
      require(Number.isInteger(data.generation) && data.generation >= 0, "checks payload lacks a non-negative integer generation");
      require(typeof data.snapshot === "string" && data.snapshot.length > 0, "checks payload lacks a snapshot");
      const forSHA = checksBySHA.get(data.sha) ?? [];
      forSHA.push(data);
      checksBySHA.set(data.sha, forSHA);
    }
    require(new Set(checks.map((item) => payload(item).snapshot)).size === checks.length, "checks settlements must carry distinct snapshots");
    const firstSHA = "1111111111111111111111111111111111111111";
    const secondSHA = "2222222222222222222222222222222222222222";
    require(checksBySHA.get(firstSHA)?.length === 1, "first head must settle exactly once");
    require(checksBySHA.get(secondSHA)?.length === 3, "second head must settle once then re-settle twice");
    // Consumers order settlements of one commit by the attempt set: per-name ids
    // never decrease, and at an equal set the generation must not decrease.
    const compareSets = (previous, next) => {
      let advanced = false;
      for (const [name, id] of next) {
        const before = previous.get(name);
        if (before === undefined || id > before) advanced = true;
        else if (id < before) return "regressed";
      }
      return advanced ? "advanced" : "equal";
    };
    for (const [sha, values] of checksBySHA) {
      require(values.length === 1 || values.slice(1).every((value) => value.superseded_settlement === "true"), `duplicate checks for ${sha} lack superseded_settlement`);
      for (let index = 1; index < values.length; index += 1) {
        const order = compareSets(attemptSet(values[index - 1]), attemptSet(values[index]));
        require(order !== "regressed", `checks attempt set for ${sha} regressed at settlement ${index}`);
        require(order === "advanced" || values[index].generation > values[index - 1].generation, `checks generation for ${sha} did not advance at an equal attempt set`);
      }
    }
    // The superseding build attempt: exact sets before and after. The set
    // advances (build 2002 -> 2004) while integration 2005 keeps the highest
    // id and the latest completion on the head falls (03:17 -> 03:16); the verdict
    // turns red on the new attempt.
    const secondHead = checksBySHA.get(secondSHA);
    const pairs = (data) => data.check_runs.map((run) => `${run.name}=${run.id}`).join(",");
    require(pairs(secondHead[1]) === "build=2002,integration=2005", `settlement before supersession = ${pairs(secondHead[1])}`);
    require(pairs(secondHead[2]) === "build=2004,integration=2005", `settlement after supersession = ${pairs(secondHead[2])}`);
    require(compareSets(attemptSet(secondHead[1]), attemptSet(secondHead[2])) === "advanced", "superseding attempt did not advance the attempt set");
    require(secondHead[2].failed.checks.join(",") === "build", `superseding settlement failed = ${JSON.stringify(secondHead[2].failed)}`);
    require(secondHead[1].cancelled.checks.join(",") === "integration" && secondHead[2].cancelled.checks.join(",") === "integration", "integration must stay cancelled across the supersession");
    require(checksBySHA.get(secondSHA)?.filter((value) => value.superseded_settlement === "true").length === 2, "second head re-settlement flags are missing");

    const workflow = withTopic(topic("workflow.ci_yml.completed"));
    require(workflow.length === 1 && payload(workflow[0]).run_id === "3002", "only the PR-less workflow run may publish");
    // A finished Actions job of that PR-less run on main, the default branch, publishes on the job
    // topic of the run; the same job of a merge queue commit (run 3003) publishes nothing, and the
    // four check runs above list pull request 42 and publish only through its checks settlement.
    const jobs = envelopes.filter((item) => item.topic.startsWith(topic("job.")));
    require(jobs.length === 1 && jobs[0].topic === topic("job.3002.completed"), `job topics = ${jobs.map((item) => item.topic).join(",")}`);
    const job = payload(jobs[0]);
    require(job.kind === "job" && job.repo === "example-org/example-repo" && job.run_id === "3002" && job.job_id === "3101" && job.name === "deploy / production" && job.conclusion === "success" && job.completed_at === "2026-09-07T03:24:00Z", `job payload = ${jobs[0].payload}`);
    require(jobs[0].payload_summary === "job deploy / production run 3002 completed/success", `job summary = ${jobs[0].payload_summary}`);
    require(withTopic(topic("push.branch.main")).length === 1, "main push topic is missing");

    const obsolete = ["pr.42.check", "pr.42.ci", "pr.42.merged", "pr.42.closed"];
    for (const suffix of obsolete) require(withTopic(topic(suffix)).length === 0, `obsolete topic was published: ${suffix}`);

    const renderedText = readFileSync(renderedTSFile, "utf8");
    // One card per envelope, in the order the bus carried them. No card holds a blank line, so
    // the blank line before the next card opens is the only boundary there is to split on.
    const cards = renderedText.trimEnd().split(/\n{2,}(?=envoy:\n)/);
    const tsFirst = cards[0];
    // The direct summary is the message head, so the renderer drops the separate summary line and
    // prints the full message once: the summary text appears only where the message opens.
    const fullMessage = `message: ${JSON.stringify(directBody)}`;
    require(tsFirst.split(fullMessage).length === 2, "the renderer did not render the full direct message exactly once");
    require(tsFirst.split(directSummary).length === 2, "the renderer repeats the direct summary outside the message it opens");

    // What the session reads is one spelling, whichever word its sender wrote. The whole evidence
    // file is read for the old one too: a card that still printed it would be a session shown the
    // same meaning written two ways.
    for (const item of noReply) {
      const card = cards.filter((text) => text.includes(item.payload_summary));
      require(card.length === 1, `rendered cards naming ${item.payload_summary} = ${card.length}, want 1`);
      require(card[0].split("\n").includes("  expects_reply: false"), `the card for ${item.payload_summary} carries no expects_reply: false line:\n${card[0]}`);
      // And it carries no ready-made way to send something. A card that says the sender wants
      // nothing back while printing a filled-in envoy_send under that line invites the reader to
      // do what the line says is not wanted, which is the post this issue counts.
      require(!card[0].includes("reply_with:"), `the card for ${item.payload_summary} wants no reply and still prints a reply_with:\n${card[0]}`);
      require(!card[0].includes("reply_role:"), `the card for ${item.payload_summary} wants no reply and still prints a reply_role:\n${card[0]}`);
    }
    require(!renderedText.includes("expects_reply: none"), "a rendered card still spells wanting no reply as none");

    console.log("PASS: topic set, structured payloads, checks settlement, and what renderInbound shows a session match the local acceptance contract");
  '

printf 'stopping NATS for the bus-down answers\n'
stop_nats

printf 'posting a direct message with the bus down, and sending through the real client beside it\n'
# Each send waits for a bus that does not answer, and neither reads what the other does, so the two
# run side by side.
curl --max-time 5 -sS -o "$bus_down_response_file" -D "$bus_down_headers_file" \
  -w '%{http_code}\n%{time_total}\n' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$direct_body" >"$bus_down_result_file" &
bus_down_curl_pid=$!

(
  cd "$repo_root/packages/envoy-client"
  E2E_LISTENER_URL="$listener_url" E2E_SESSION_ID="$session_id" \
    E2E_BUS_DOWN_CLIENT_FILE="$bus_down_client_file" bun -e '
      import { writeFileSync } from "node:fs";
      import { createEnvoyClient, EnvoyApiError } from "@legion/envoy-client/transport";

      const baseUrl = process.env.E2E_LISTENER_URL;
      const sessionID = process.env.E2E_SESSION_ID;
      const output = process.env.E2E_BUS_DOWN_CLIENT_FILE;
      if ([baseUrl, sessionID, output].some((value) => value === undefined)) {
        throw new Error("bus-down client configuration is invalid");
      }
      const client = createEnvoyClient({ baseUrl, fetch });
      let thrown;
      try {
        await client.send({
          sourceSessionID: "octocat",
          targetSessionID: sessionID,
          message: "Direct send while the message bus is down.",
        });
      } catch (error) {
        thrown = error;
      }
      if (!(thrown instanceof EnvoyApiError) || !thrown.notSent) {
        const what = thrown === undefined ? "nothing: the send was accepted" : String(thrown);
        throw new Error(`the client threw ${what}, want an EnvoyApiError that says the message was not sent`);
      }
      const prefix = "envoy: the message was not sent, and may be sent again later";
      if (thrown.details.status !== 503 || !thrown.message.startsWith(prefix)) {
        throw new Error(`the client threw ${thrown.details.status}: ${thrown.message}, want 503 opening with ${JSON.stringify(prefix)}`);
      }
      const record = { name: thrown.name, status: thrown.details.status, message: thrown.message };
      writeFileSync(output, `${JSON.stringify(record, null, 2)}\n`);
      console.log(`client refusal: ${record.name} ${record.status} ${record.message}`);
    '
)
wait "$bus_down_curl_pid"
{ IFS= read -r bus_down_status; IFS= read -r bus_down_seconds; } <"$bus_down_result_file"
if [[ "$bus_down_status" != 503 ]]; then
  printf 'ERR: a send with the bus down answered HTTP %s, not 503.\n' "$bus_down_status" >&2
  cat "$bus_down_response_file" >&2
  exit 1
fi
jq -e '.code == "not_sent" and (.error | startswith("envoy: the message was not sent, and may be sent again later"))' \
  "$bus_down_response_file" >/dev/null || {
  printf 'ERR: the bus-down body does not say that nothing was stored.\n' >&2
  cat "$bus_down_response_file" >&2
  exit 1
}
grep -qiE '^retry-after:[[:space:]]*1[[:space:]]*$' "$bus_down_headers_file" || {
  printf 'ERR: the bus-down answer carries no Retry-After: 1 header.\n' >&2
  cat "$bus_down_headers_file" >&2
  exit 1
}
if ((${bus_down_seconds%%[.,]*} >= 5)); then
  printf 'ERR: the bus-down answer took %s seconds, past the sending client deadline.\n' "$bus_down_seconds" >&2
  exit 1
fi
printf 'bus-down send: HTTP %s in %s seconds\n' "$bus_down_status" "$bus_down_seconds"

printf "PASS: an absent destination, a project's wake subject and a bus that did not answer are each refused by name\n"
