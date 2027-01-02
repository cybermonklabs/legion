#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317 # Bun code uses literal template syntax; cleanup is trap-invoked
set -euo pipefail
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

readonly ack_delay_min_ms=1000
readonly ack_delay_max_ms=2500
readonly ack_delay_ms="${E2E_SESSION_ACK_DELAY_MS:-0}"
if [[ ! "$ack_delay_ms" =~ ^(0|[1-9][0-9]{0,3})$ ]] ||
  { ((ack_delay_ms != 0)) &&
    ((ack_delay_ms < ack_delay_min_ms || ack_delay_ms > ack_delay_max_ms)); }; then
  printf 'ERR: E2E_SESSION_ACK_DELAY_MS is %s; it must be 0, or a decimal from %s to %s written without a leading zero. Below %s the ack can reach the server before the clean stop reads the consumer floor, so this run would assert the re-offer case against a build that is right; above %s the windows own waits run out on the injection.\n' \
    "$ack_delay_ms" "$ack_delay_min_ms" "$ack_delay_max_ms" "$ack_delay_min_ms" "$ack_delay_max_ms" >&2
  exit 2
fi

readonly consumer_names="${ENVOY_CONSUMER_NAMES:-fixed}"
if [[ "$consumer_names" != fixed && "$consumer_names" != fresh ]]; then
  printf 'ERR: ENVOY_CONSUMER_NAMES is %s; it must be fixed or fresh (unset means fixed).\n' "$consumer_names" >&2
  exit 2
fi

usage() {
  cat <<'EOF'
Usage: e2e-local.sh [--binaries DIR] [--help]
       e2e-local.sh --merge-state [e2e-merge-state.sh option...]

Boot a throwaway NATS and the local Envoy listener, submit signed public GitHub
fixtures plus three direct messages to a session that takes them from its own
NATS consumer — two of them spelling "no reply wanted" the two ways the wire
allows, the JSON literal false and the old string "none" — prove that a
registration naming a port is refused and how a send to an unknown session and
a send whose bus is gone are refused, prove the kept lane — a role message
nobody holds is kept and answered 202 and reaches the session that claims the
role next exactly once, carrying kept_at, a role message whose holder's claim
has lapsed is kept the same way and reaches that holder once it claims the role
again, and a role a live session holds still answers 200 — prove what a clean
stop comes to: a session that registers again with no resume point is offered
the stored message it already took, which only a client's own ledger drops —
prove that project wakes are stored on shared and project subjects, unknown
projects wake only the shared subject and are counted, and project wake
publishes are refused — and write raw and rendered acceptance evidence to
packages/envoy/out/e2e/. NATS is a server of this checkout's own build
(internal/testnats/cmd/natsd), so no container runtime is needed.

--merge-state runs e2e-merge-state.sh beside this script instead: the same
stack with envoy-dispatch's merge-state reader and a GitHub stand-in, proving
that a session subscribed to a pull request's topics is told once when a push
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
      printf 'ERR: --binaries needs a directory containing listener, natsd and fixturebuckets.\n' >&2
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

nocursor_session_id="ses_e2e_local_nocursor"
readonly nocursor_session_id

readonly envelopes_file="${out_dir}/envelopes.jsonl"
readonly first_session_envelopes_file="${out_dir}/first-session-envelopes.jsonl"
readonly resume_records_file="${out_dir}/resume-records.txt"
readonly session_frames_file="${out_dir}/session-frames.jsonl"
readonly session_offers_file="${out_dir}/session-offers.jsonl"
readonly session_cursor_file="${out_dir}/session-cursor.json"
readonly rendered_ts_file="${out_dir}/rendered-ts.txt"
readonly direct_response_file="${out_dir}/direct-send-response.json"
readonly no_reply_false_response_file="${out_dir}/no-reply-false-send-response.json"
readonly no_reply_none_response_file="${out_dir}/no-reply-none-send-response.json"
readonly registry_session_response_file="${out_dir}/registry-session-response.json"
readonly registry_missing_response_file="${out_dir}/registry-missing-response.json"
readonly subscribe_response_file="${out_dir}/subscribe-response.json"
readonly subscribe_relaunch_response_file="${out_dir}/subscribe-relaunch-response.json"
readonly resubscribe_response_file="${out_dir}/resubscribe-response.json"
readonly unwired_response_file="${out_dir}/unwired-subscribe-response.json"
readonly port_registration_response_file="${out_dir}/port-registration-response.json"
readonly unheld_role_response_file="${out_dir}/unheld-role-response.json"
readonly role_claim_response_file="${out_dir}/role-claim-response.json"
readonly held_role_response_file="${out_dir}/held-role-response.json"
readonly lapsed_role_claim_response_file="${out_dir}/lapsed-role-claim-response.json"
readonly lapsed_registry_response_file="${out_dir}/lapsed-registry-response.json"
readonly lapsed_role_response_file="${out_dir}/lapsed-role-response.json"
readonly lapsed_role_lookup_response_file="${out_dir}/lapsed-role-lookup-response.json"
readonly lapsed_role_reclaim_response_file="${out_dir}/lapsed-role-reclaim-response.json"
readonly keep_false_role_response_file="${out_dir}/keep-false-role-response.json"
readonly sessionless_role_response_file="${out_dir}/sessionless-role-response.json"
readonly listener_log_file="${out_dir}/listener.log"
readonly stream_listener_log_file="${out_dir}/listener-stream.log"
readonly session_log_file="${out_dir}/session.log"
readonly subscriber_log_file="${out_dir}/subscriber.log"
readonly nats_log_file="${out_dir}/nats.log"
readonly listener_binary="${out_dir}/listener"
readonly nats_binary="${out_dir}/natsd"
readonly fixturebuckets_binary="${out_dir}/fixturebuckets"
readonly nats_store_dir="${out_dir}/nats-store"
readonly lock_file="${out_dir}/run.lock"
readonly session_ready_fifo="${out_dir}/session-ready.fifo"
readonly subscriber_ready_fifo="${out_dir}/subscriber-ready.fifo"
readonly absent_session_response_file="${out_dir}/absent-session-response.json"
readonly bus_down_response_file="${out_dir}/bus-down-send-response.json"
readonly bus_down_headers_file="${out_dir}/bus-down-send-headers.txt"
readonly bus_down_result_file="${out_dir}/bus-down-send-result.txt"
readonly bus_down_client_file="${out_dir}/bus-down-client-error.json"

readonly wake_stream_file="${out_dir}/wake-stream.jsonl"
readonly wake_http_file="${out_dir}/wake-http.jsonl"
readonly wake_start_metrics_file="${out_dir}/wake-metrics-start.txt"
readonly wake_unknown_metrics_file="${out_dir}/wake-metrics-unknown.txt"

readonly nocursor_frames_file="${out_dir}/nocursor-session-frames.jsonl"
readonly nocursor_offers_file="${out_dir}/nocursor-session-offers.jsonl"
readonly nocursor_cursor_file="${out_dir}/nocursor-session-cursor.json"
readonly nocursor_subscribe_response_file="${out_dir}/nocursor-subscribe-response.json"
readonly nocursor_send_response_file="${out_dir}/nocursor-send-response.json"
readonly nocursor_registry_response_file="${out_dir}/nocursor-registry-response.json"
readonly nocursor_relaunch_response_file="${out_dir}/nocursor-relaunch-response.json"
readonly nocursor_session_log_file="${out_dir}/nocursor-session.log"
readonly nocursor_ready_fifo="${out_dir}/nocursor-session-ready.fifo"

listener_pid=""
session_pid=""
subscriber_pid=""
nats_pid=""
standin_pid=""
nocursor_session_pid=""

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  # This run checks nothing of the listener's own stop, and once the bus is down, as it is after
  # the bus-down answers, a listener asked to stop waits out its whole grace (stopHTTPGrace, 10 s)
  # for a session entry rewrite that bus will never take. So the listener is ended at once.
  if [[ -n "$listener_pid" ]] && kill -0 "$listener_pid" 2>/dev/null; then
    kill -KILL "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
  for pid in $(jobs -p) "$subscriber_pid" "$standin_pid" "$nocursor_session_pid" "$session_pid" "$listener_pid" "$nats_pid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf "$session_ready_fifo" "$subscriber_ready_fifo" "$nocursor_ready_fifo" "$nats_store_dir"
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

rm -f "$envelopes_file" "$session_frames_file" "$session_offers_file" "$session_cursor_file" "${session_cursor_file}.tmp" "$rendered_ts_file" \
  "$direct_response_file" "$subscribe_response_file" "$subscribe_relaunch_response_file" "$unwired_response_file" "$port_registration_response_file" "$unheld_role_response_file" "$role_claim_response_file" "$held_role_response_file" \
  "$no_reply_false_response_file" "$no_reply_none_response_file" \
  "$lapsed_role_claim_response_file" "$lapsed_registry_response_file" "$lapsed_role_response_file" "$lapsed_role_lookup_response_file" "$lapsed_role_reclaim_response_file" \
  "$keep_false_role_response_file" \
  "$absent_session_response_file" "$bus_down_response_file" "$bus_down_headers_file" "$bus_down_result_file" "$bus_down_client_file" \
  "$wake_stream_file" "$wake_http_file" "$wake_start_metrics_file" "$wake_unknown_metrics_file" \
  "$registry_session_response_file" "$registry_missing_response_file" \
  "$nocursor_frames_file" "$nocursor_offers_file" "$nocursor_cursor_file" "${nocursor_cursor_file}.tmp" \
  "$nocursor_subscribe_response_file" "$nocursor_send_response_file" "$nocursor_registry_response_file" \
  "$nocursor_relaunch_response_file" "$nocursor_session_log_file" "$nocursor_ready_fifo" \
  "$listener_log_file" "$stream_listener_log_file" "$session_log_file" "$subscriber_log_file" "$nats_log_file" \
  "$listener_binary" "$nats_binary" "$fixturebuckets_binary" "$session_ready_fifo" "$subscriber_ready_fifo"
rm -rf "$nats_store_dir"
: >"$envelopes_file"
: >"$resume_records_file"
: >"$session_frames_file"
: >"$session_offers_file"
: >"$nocursor_frames_file"
: >"$nocursor_offers_file"
: >"$nats_log_file"
: >"$listener_log_file"
: >"$stream_listener_log_file"
: >"$session_log_file"
: >"$subscriber_log_file"
: >"$nocursor_session_log_file"
mkfifo "$session_ready_fifo" "$subscriber_ready_fifo" "$nocursor_ready_fifo"

if [[ -n "$binaries_dir" ]]; then
  printf 'using prebuilt listener, NATS server and fixturebuckets\n'
  cp "$binaries_dir/listener" "$listener_binary"
  cp "$binaries_dir/natsd" "$nats_binary"
  cp "$binaries_dir/fixturebuckets" "$fixturebuckets_binary"
else
  printf 'building listener, NATS server and fixturebuckets\n'
  (
    cd "$envoy_dir"
    go build -o "$listener_binary" ./cmd/listener
    go build $(scripts/nats-server-stamp.sh) -o "$nats_binary" ./internal/testnats/cmd/natsd
    go build $(scripts/nats-server-stamp.sh) -o "$fixturebuckets_binary" ./internal/testnats/cmd/fixturebuckets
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

printf 'provisioning NATS with the operator-managed buckets\n'
"$fixturebuckets_binary" -url "$nats_url"

start_listener() {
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
    ENVOY_CONSUMER_NAMES="$consumer_names" \
    "$listener_binary" >"$1" 2>&1 &
  listener_pid=$!
}

make_session_bucket() {
  local sentinel
  sentinel="$(
    cd "$repo_root/scripts"
    exec env E2E_NATS_URL="$nats_url" bun -e '
      import { connect } from "@nats-io/transport-node";
      import { createSessionBucket } from "./e2e/lib/nats-stream.ts";

      const connection = await connect({ servers: process.env.E2E_NATS_URL, name: "envoy-e2e-session-bucket" });
      const state = await createSessionBucket(connection, "ENVOY_NOTIFICATIONS", 30);
      await connection.close();
      process.stdout.write(`${JSON.stringify(state)}\n`);
    '
  )" || {
    printf 'ERR: the session consumer selection bucket could not be made.\n' >&2
    cat "$1" >&2
    exit 1
  }
  printf 'session consumer selection bucket envoy_session_consumers made, sentinel %s\n' "$sentinel"
}

if [[ "$consumer_names" == fresh ]]; then
  printf 'starting a first listener to create ENVOY_NOTIFICATIONS\n'
  start_listener "$stream_listener_log_file"
  printf 'making the session consumer selection bucket\n'
  make_session_bucket "$stream_listener_log_file"
  kill "$listener_pid" 2>/dev/null || true
  wait "$listener_pid" 2>/dev/null || true
  listener_pid=""
fi

printf 'starting listener\n'
start_listener "$listener_log_file"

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

printf 'checking stored project and shared wakes\n'
(
  cd "$repo_root/scripts"
  E2E_NATS_URL="$nats_url" E2E_LISTENER_URL="$listener_url" \
    E2E_WAKE_STREAM_FILE="$wake_stream_file" E2E_WAKE_HTTP_FILE="$wake_http_file" \
    E2E_WAKE_START_METRICS_FILE="$wake_start_metrics_file" \
    E2E_WAKE_UNKNOWN_METRICS_FILE="$wake_unknown_metrics_file" bun -e '
    import assert from "node:assert/strict";
    import { appendFileSync, writeFileSync } from "node:fs";
    import { isDeepStrictEqual } from "node:util";
    import { connect } from "@nats-io/transport-node";

    const baseURL = process.env.E2E_LISTENER_URL;
    const streamFile = process.env.E2E_WAKE_STREAM_FILE;
    const httpFile = process.env.E2E_WAKE_HTTP_FILE;
    const shared = "notifications.legion.wake";
    const project = "notifications.legion.acme.wake";
    const role = "legion-acme-acme-1-reviewer";
    const knownProjectSession = "ses_e2e_wake_acme";
    const unknownProjectSession = "ses_e2e_wake_unknown";
    const connection = await connect({
      servers: process.env.E2E_NATS_URL,
      name: "envoy-e2e-stored-wakes",
      timeout: 2000,
    });
    let step;

    const requestJSON = async (method, path, body) => {
      const response = await fetch(`${baseURL}${path}`, {
        method,
        headers: { "Content-Type": "application/json" },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: AbortSignal.timeout(5000),
      });
      const text = await response.text();
      appendFileSync(httpFile, `${JSON.stringify({ step, method, path, status: response.status, body: text })}\n`);
      return { status: response.status, body: JSON.parse(text) };
    };
    const api = async (subject, body, deadline) => {
      const remaining = deadline - Date.now();
      assert(remaining > 0, `stored wakes step ${step}: stream read exceeded its 15 s bound`);
      const reply = await connection.request(subject, JSON.stringify(body), {
        timeout: Math.min(2000, remaining),
      });
      const answer = JSON.parse(reply.string());
      assert(!answer.error, `stored wakes step ${step}: ${subject} refused: ${JSON.stringify(answer.error)}`);
      return answer;
    };
    const readStored = async (deadline = Date.now() + 15000) => {
      const info = await api("$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", {
        subjects_filter: "notifications.legion.>",
      }, deadline);
      const counts = info.state.subjects ?? {};
      const messages = {};
      for (const subject of Object.keys(counts)) {
        const stored = await api("$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", {
          last_by_subj: subject,
        }, deadline);
        const envelope = JSON.parse(Buffer.from(stored.message.data, "base64").toString("utf8"));
        assert.equal(stored.message.subject, subject, `stored wakes step ${step}: wrong stored subject`);
        assert.equal(envelope.topic, subject, `stored wakes step ${step}: envelope topic differs from stored subject`);
        messages[subject] = { ...stored, envelope };
      }
      const snapshot = { step, info, counts, messages };
      appendFileSync(streamFile, `${JSON.stringify(snapshot)}\n`);
      return snapshot;
    };
    const waitForStored = async (matches) => {
      const deadline = Date.now() + 15000;
      let last;
      while (Date.now() < deadline) {
        last = await readStored(deadline);
        if (matches(last)) return last;
        await Bun.sleep(Math.min(100, Math.max(0, deadline - Date.now())));
      }
      throw new Error(`stored wakes step ${step}: expected wake not stored within 15 s; last read: ${JSON.stringify(last)}`);
    };
    const hasReport = (snapshot, subject, expected) => {
      const envelope = snapshot.messages[subject]?.envelope;
      if (!envelope || envelope.source !== "envoy" || !envelope.event_id) return false;
      const report = JSON.parse(envelope.payload);
      return Object.entries(expected).every(([key, value]) => report[key] === value);
    };
    const sameCounts = (snapshot, expected) => isDeepStrictEqual(snapshot.counts, expected);
    const assertPair = (snapshot) => {
      assert.deepStrictEqual(
        { ...snapshot.messages[shared].envelope, topic: project },
        snapshot.messages[project].envelope,
        `stored wakes step ${step}: the shared and project envelopes differ beyond topic`,
      );
    };
    const readCounter = async (file) => {
      const response = await fetch(`${baseURL}/metrics`, { signal: AbortSignal.timeout(5000) });
      const text = await response.text();
      writeFileSync(file, text);
      assert.equal(response.status, 200, `stored wakes step ${step}: /metrics HTTP status`);
      const samples = text.split("\n").filter((line) =>
        line.startsWith("envoy_listener_wakes_without_project_total{") &&
        line.includes(`kind="agent_message"`) && line.includes(`cause="no_entry"`));
      assert.equal(samples.length, 1, `stored wakes step ${step}: expected one agent_message/no_entry counter series`);
      const value = Number(samples[0].trim().split(/\s+/).at(-1));
      assert(Number.isInteger(value) && value >= 0, `stored wakes step ${step}: invalid counter sample ${samples[0]}`);
      return value;
    };

    try {
      step = 1;
      console.log("case: stored wakes step 1 — retained listener_ready and starting counter");
      await waitForStored((snapshot) =>
        sameCounts(snapshot, { [shared]: 1 }) &&
        hasReport(snapshot, shared, { kind: "listener_ready" }));
      const initialCounter = await readCounter(process.env.E2E_WAKE_START_METRICS_FILE);
      assert.equal(initialCounter, 0, "stored wakes step 1: agent_message/no_entry must start at zero");
      console.log("PASS: stored wakes step 1 — listener_ready is shared-only; agent_message/no_entry starts at 0");

      step = 2;
      console.log("case: stored wakes step 2 — unheld role with keep false");
      const unheld = await requestJSON("POST", "/v1/messages/publish", {
        topic: `notifications.role.${role}`,
        source_session: "e2e-wake-sender",
        message: "Stored role wake acceptance.",
        keep: false,
      });
      assert.equal(unheld.status, 404, "stored wakes step 2: unheld role HTTP status");
      assert.equal(unheld.body.reason, "unclaimed", "stored wakes step 2: role must be unheld");
      const roleWake = await waitForStored((snapshot) =>
        sameCounts(snapshot, { [shared]: 2, [project]: 1 }) &&
        hasReport(snapshot, shared, { kind: "role_message", role }) &&
        hasReport(snapshot, project, { kind: "role_message", role }));
      assertPair(roleWake);
      console.log("PASS: stored wakes step 2 — role wake stored on shared and acme subjects, equal except topic");

      step = 3;
      console.log("case: stored wakes step 3 — registry project with no answering daemon or session record");
      // This writes only the Legion entry: no project answering record, session registration or
      // known-session record has been written to this fresh server for either target.
      const entry = await requestJSON("PUT", `/v1/legion/agents/sessions/${knownProjectSession}`, {
        session_id: knownProjectSession,
        legion_project: "acme",
        issue: "ACME-1",
        role: "reviewer",
        role_token: role,
        title: "Stored agent wake acceptance",
        harness: "omp",
        started_at: new Date().toISOString(),
      });
      assert.equal(entry.status, 200, "stored wakes step 3: registry PUT HTTP status");
      const registered = await requestJSON("GET", `/v1/legion/agents/sessions/${knownProjectSession}`);
      assert.equal(registered.status, 200, "stored wakes step 3: registry GET HTTP status");
      assert.equal(registered.body.legion_project, "acme", "stored wakes step 3: registry project");
      assert.equal(registered.body.answering, false, "stored wakes step 3: project must not answer");
      assert.equal(registered.body.live, false, "stored wakes step 3: session must not be registered");
      const send = await requestJSON("POST", "/v1/messages/send", {
        source: "agent", source_session: "e2e-wake-sender",
        target_session: knownProjectSession, message: "Stored agent wake acceptance.",
      });
      assert.equal(send.status, 404, "stored wakes step 3: unregistered session send HTTP status");
      const agentWake = await waitForStored((snapshot) =>
        sameCounts(snapshot, { [shared]: 3, [project]: 2 }) &&
        hasReport(snapshot, shared, { kind: "agent_message", session: knownProjectSession }) &&
        hasReport(snapshot, project, { kind: "agent_message", session: knownProjectSession }));
      assertPair(agentWake);
      console.log("PASS: stored wakes step 3 — agent wake uses its registry project; copies equal except topic");

      step = 4;
      console.log("case: stored wakes step 4 — never-seen session with no registry entry");
      const unknown = await requestJSON("POST", "/v1/messages/send", {
        source: "agent", source_session: "e2e-wake-sender",
        target_session: unknownProjectSession, message: "Stored unknown-project wake acceptance.",
      });
      assert.equal(unknown.status, 404, "stored wakes step 4: never-seen session send HTTP status");
      const unknownWake = await waitForStored((snapshot) =>
        sameCounts(snapshot, { [shared]: 4, [project]: 2 }) &&
        hasReport(snapshot, shared, { kind: "agent_message", session: unknownProjectSession }));
      assert.deepStrictEqual(unknownWake.messages[project], agentWake.messages[project],
        "stored wakes step 4: unknown project changed the stored project wake");
      const finalCounter = await readCounter(process.env.E2E_WAKE_UNKNOWN_METRICS_FILE);
      assert.equal(finalCounter, initialCounter + 1, "stored wakes step 4: agent_message/no_entry must rise by one");
      console.log("PASS: stored wakes step 4 — unknown-project wake is shared-only; agent_message/no_entry rose from 0 to 1");

      step = 5;
      console.log("case: stored wakes step 5 — publish route refuses the project wake subject");
      const refused = await requestJSON("POST", "/v1/messages/publish", {
        topic: project, source_session: "e2e-wake-sender", message: "Refused project wake acceptance.",
      });
      // Read even a wrongly accepted publish, so the control keeps its stored-message evidence.
      const afterRefusal = await readStored();
      assert.equal(refused.status, 400, "stored wakes step 5: project wake publish HTTP status");
      assert(typeof refused.body.error === "string" && refused.body.error.includes(project),
        "stored wakes step 5: refusal must name the project wake subject");
      assert.deepStrictEqual(afterRefusal.counts, unknownWake.counts,
        "stored wakes step 5: a refused publish changed the stored subject counts");
      assert.deepStrictEqual(afterRefusal.messages, unknownWake.messages,
        "stored wakes step 5: a refused publish changed a stored wake");
      console.log("PASS: stored wakes step 5 — HTTP 400 names the project subject; no new wake stored");
    } finally {
      await connection.close();
    }
  '
)

start_session_standin() {
  local standin_session_id=$1
  local frames_file=$2
  local cursor_file=$3
  local ready_fifo=$4
  local log_file=$5
  local offers_file=$6
  local ready
  (
    cd "$repo_root/scripts"
    exec env E2E_NATS_URL="$nats_url" E2E_SESSION_FRAMES_FILE="$frames_file" \
      E2E_SESSION_CURSOR_FILE="$cursor_file" E2E_SESSION_OFFERS_FILE="$offers_file" \
      E2E_SESSION_ID="$standin_session_id" bun -e '
      import { appendFileSync, renameSync, writeFileSync } from "node:fs";
      import { connect } from "@nats-io/transport-node";

      const url = process.env.E2E_NATS_URL;
      const output = process.env.E2E_SESSION_FRAMES_FILE;
      const offers = process.env.E2E_SESSION_OFFERS_FILE;
      const cursorFile = process.env.E2E_SESSION_CURSOR_FILE;
      const sessionID = process.env.E2E_SESSION_ID;
      if ([url, output, offers, cursorFile, sessionID].some((value) => value === undefined)) {
        throw new Error("session stand-in configuration is invalid");
      }
      const encoder = new TextEncoder();
      const connection = await connect({ servers: url, name: `envoy-e2e-session-${sessionID}` });
      const frames = connection.subscribe(`notifications.envoy.deliver.${sessionID}`);
      // Every relay frame carries these; Envoy-Gap is left out because it marks only the first
      // frame after a retention gap, which a run that creates its own stream never has.
      const headers = ["Envoy-Subject", "Envoy-Stream-Seq", "Envoy-Stream-Id", "Envoy-Delivered", "Envoy-Stored-At"];
      // What this writes where, the rule alone; why the run keeps two records, and which
      // assertion reads which, is the header of this script.
      //
      // Every frame goes to the offers file as it arrives. A frame whose stream sequence is above
      // the highest this session has written of that stream also goes to the frames file, which
      // is the sequence half of the ledger a real session keeps. A real client drops more: it
      // keys its ledger by the message identity too (alreadyWritten over ledger.delivered, event
      // id and dedupe key, packages/envoy-client/src/consumer-delivery.ts), so this stand-in is
      // the stricter witness - two distinct stores of one event carry two sequences and still
      // count twice, which is the duplicate these tallies exist to catch.
      const written = new Map();
      const ackDelayMs = Number(process.env.E2E_SESSION_ACK_DELAY_MS ?? "0");
      await connection.flush();
      process.stdout.write("ready\n");
      for await (const message of frames) {
        // The send route probes a target whose entry records consumer delivery on this subject
        // with the one header Envoy-Probe: 1 and no body (bus.ConnectionProbeHeader, and
        // RelayHeader.probe in packages/envoy-client/src/relay-frame.ts). It is no frame,
        // so it is answered done, as a plugin answers it before it decodes anything, and is
        // written to no file.
        if (message.headers?.get("Envoy-Probe") === "1") {
          if (message.reply) message.respond(encoder.encode("done"));
          continue;
        }
        if (!message.reply) throw new Error("a relay frame carries no reply subject");
        for (const header of headers) {
          if (!message.headers?.get(header)) throw new Error(`a relay frame carries no ${header} header`);
        }
        message.respond(encoder.encode("received"));
        const point = {
          stream_id: message.headers.get("Envoy-Stream-Id"),
          seq: Number(message.headers.get("Envoy-Stream-Seq")),
        };
        appendFileSync(offers, `${JSON.stringify(point)}\n`);
        const highest = written.get(point.stream_id);
        if (highest === undefined || point.seq > highest) {
          appendFileSync(output, `${message.string()}\n`);
          written.set(point.stream_id, point.seq);
        }
        // E2E_SESSION_ACK_DELAY_MS holds the answer that moves the consumer ack floor, so a run
        // can put the floor behind what the session has written and drive the repeat above on
        // purpose; 0, the default, answers at once as a session does.
        if (ackDelayMs > 0) await Bun.sleep(ackDelayMs);
        message.respond(encoder.encode("done"));
        // The resume point the ack just moved, held as the plugin holds it: the stream the frame
        // names and the sequence it carries, never below the highest the ledger holds. It is written
        // whole and renamed over the cursor file, so the script reading it between frames never
        // reads half a point.
        const resume = { stream_id: point.stream_id, seq: written.get(point.stream_id) ?? point.seq };
        writeFileSync(`${cursorFile}.tmp`, `${JSON.stringify(resume)}\n`);
        renameSync(`${cursorFile}.tmp`, cursorFile);
      }
    ' >"$ready_fifo" 2>"$log_file"
  ) &
  standin_pid=$!
  if ! IFS= read -r -t 10 ready <"$ready_fifo" || [[ "$ready" != "ready" ]]; then
    printf 'ERR: the session consumer stand-in for %s did not become ready.\n' "$standin_session_id" >&2
    cat "$log_file" >&2
    exit 3
  fi
}

start_session_standin "$session_id" "$session_frames_file" "$session_cursor_file" \
  "$session_ready_fifo" "$session_log_file" "$session_offers_file"
session_pid=$standin_pid

(
  cd "$repo_root/scripts"
  exec env E2E_NATS_URL="$nats_url" E2E_ENVELOPES_FILE="$envelopes_file" E2E_RESUME_RECORDS_FILE="$resume_records_file" bun -e '
    import { appendFileSync } from "node:fs";
    import { connect } from "@nats-io/transport-node";

    const url = process.env.E2E_NATS_URL;
    const output = process.env.E2E_ENVELOPES_FILE;
    const resumeOutput = process.env.E2E_RESUME_RECORDS_FILE;
    if ([url, output, resumeOutput].some((value) => value === undefined)) throw new Error("capture configuration is invalid");
    const resumePrefix = "notifications.envoy.resume.";
    const connection = await connect({ servers: url, name: "envoy-e2e-capture" });
    const subscription = connection.subscribe("notifications.>");
    process.stdout.write("ready\n");
    for await (const message of subscription) {
      // Only what carries an envelope is captured here. The listener publishes records of its
      // own under notifications.envoy. as well: the cursor beside a kept role lane, which says
      // how far that lane has been drained, and the resume floor of a session whose consumer it
      // has deleted, which says where the next consumer of that session starts. Neither is an
      // envelope and neither reaches a session, so a reader of this file that took one for an
      // envelope would read a message with no topic at all. The two things under that prefix
      // that are envelopes are a kept role copy and a delivery exception, so this capture takes
      // those and passes over everything else there, a lane added later included. A relay frame
      // (notifications.envoy.deliver.<session id>) is a copy of a stored envelope and would be
      // counted twice; the frames are evidence of their own.
      const subject = message.subject;
      const ownLane = subject.startsWith("notifications.envoy.") &&
        !subject.startsWith("notifications.envoy.kept.role.") &&
        !subject.startsWith("notifications.envoy.exceptions.");
      if (ownLane) {
        if (subject.startsWith(resumePrefix)) appendFileSync(resumeOutput, `${subject} ${message.string()}\n`);
        continue;
      }
      appendFileSync(output, `${message.string()}\n`);
    }
  ' >"$subscriber_ready_fifo" 2>"$subscriber_log_file"
) &
subscriber_pid=$!

if ! IFS= read -r -t 5 subscriber_ready <"$subscriber_ready_fifo" || [[ "$subscriber_ready" != "ready" ]]; then
  printf 'ERR: NATS capture subscriber did not become ready.\n' >&2
  cat "$subscriber_log_file" >&2
  exit 3
fi

delivery_request="$(jq -nc --arg epoch "e2e-local-$$" '{consumer:true,epoch:$epoch}')"
readonly delivery_request

subscribe_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg dir "/tmp/envoy-e2e-local" \
  --arg title "Envoy local acceptance" \
  --arg topic "notifications.github.example-org.example-repo.>" \
  --argjson delivery "$delivery_request" \
  '{session_id:$session_id,dir:$dir,title:$title,topics:[$topic],driving:true,self_subscribed:true,delivery:$delivery}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$subscribe_body" >"$subscribe_response_file"
jq -e '.delivery.mode == "consumer"' "$subscribe_response_file" >/dev/null || {
  printf 'ERR: the registration was not answered a consumer delivery, so the session has nothing to receive on.\n' >&2
  cat "$subscribe_response_file" >&2
  exit 1
}

printf 'posting a registration that names a port\n'
port_registration_body="$(jq -nc --arg session_id "ses_e2e_local_ported" \
  '{session_id:$session_id,topics:[],port:1}')"
port_registration_status="$(curl -sS -o "$port_registration_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$port_registration_body")"
if [[ "$port_registration_status" != 400 ]] || ! jq -e '.expected == ["port"]' "$port_registration_response_file" >/dev/null; then
  printf 'ERR: a registration naming port 1 was answered HTTP %s, want 400 naming port: this listener still takes a port it will never deliver to.\n' "$port_registration_status" >&2
  cat "$port_registration_response_file" >&2
  exit 1
fi
printf 'port registration: HTTP %s %s (expected %s)\n' "$port_registration_status" \
  "$(jq -r '.error' "$port_registration_response_file")" "$(jq -rc '.expected' "$port_registration_response_file")"

unwired_subscribe_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg dir "/tmp/envoy-e2e-local" \
  --arg title "Envoy local acceptance" \
  --arg topic "notifications.github.never-seen.e2e-repository.>" \
  --argjson delivery "$delivery_request" \
  '{session_id:$session_id,dir:$dir,title:$title,topics:[$topic],driving:true,self_subscribed:true,delivery:$delivery}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$unwired_subscribe_body" >"$unwired_response_file"
jq -e --arg session_id "$session_id" \
  '.delivery.mode == "consumer" and .delivery.subject == ("notifications.envoy.deliver." + $session_id)' \
  "$unwired_response_file" >/dev/null || {
  printf 'ERR: the registration was not answered the session consumer it asked for.\n' >&2
  exit 1
}
jq -e \
  '.warnings | length == 1 and .[0] == "no GitHub event for never-seen/e2e-repository in the stream'\''s retention window; is the App installed there?"' \
  "$unwired_response_file" >/dev/null || {
  printf 'ERR: never-seen repository did not produce exactly one wiring warning.\n' >&2
  exit 1
}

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

wait_for_consumer_frame_count() {
  local expected=$1
  local frames_file=${2:-$session_frames_file}
  local budget=$((20 + (expected * ack_delay_ms) / 1000))
  local deadline=$((SECONDS + budget))
  local count
  while ((SECONDS < deadline)); do
    count="$(wc -l <"$frames_file")"
    if ((count >= expected)); then
      return 0
    fi
    sleep 0.25
  done
  printf 'ERR: expected %s consumer frames in %s within %s seconds.\n' "$expected" "$frames_file" "$budget" >&2
  return 1
}

wait_for_acks_settled() {
  local settle_session_id=$1
  local offers_file=$2
  local before=$3
  local target settled
  ((ack_delay_ms == 0)) || return 0
  target="$(jq -s 'map(.seq) | max // empty' "$offers_file" 2>/dev/null)" || target=""
  if [[ ! "$target" =~ ^[1-9][0-9]*$ ]]; then
    printf 'ERR: %s names no frame sequence this wait could read for %s, so the ack it waits for is unknown.\n' \
      "$offers_file" "$settle_session_id" >&2
    exit 1
  fi
  settled="$(
    cd "$repo_root/scripts"
    exec env E2E_NATS_URL="$nats_url" E2E_SESSION_ID="$settle_session_id" E2E_TARGET_SEQ="$target" \
      E2E_CONSUMER_NAMES="$consumer_names" bun -e '
      import { connect } from "@nats-io/transport-node";
      import { readCurrent } from "./e2e/lib/nats-stream.ts";

      const url = process.env.E2E_NATS_URL;
      const sessionID = process.env.E2E_SESSION_ID;
      // The target this reads is the one the shell refused anything but a plain sequence for,
      // naming the file it came from, so there is no second rule for it here.
      const target = Number(process.env.E2E_TARGET_SEQ);
      const encoder = new TextEncoder();
      const connection = await connect({ servers: url, name: `envoy-e2e-acks-${sessionID}` });
      let subject = `$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.s-${sessionID}`;
      if (process.env.E2E_CONSUMER_NAMES === "fresh") {
        const current = await readCurrent(connection, sessionID);
        if (current === "") throw new Error(`the selection record of ${sessionID} names no current consumer`);
        subject = `$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.${current}`;
      }
      const deadline = Date.now() + 15000;
      let last = "no answer";
      while (Date.now() < deadline) {
        let reply;
        try {
          reply = await connection.request(subject, encoder.encode(""), { timeout: 2000 });
        } catch (error) {
          // A request that did not answer is asked again inside this same bound; an answer the
          // server did send and this cannot use ends the wait below, at once.
          last = `the consumer info request failed: ${String(error)}`;
          await Bun.sleep(100);
          continue;
        }
        const answer = JSON.parse(reply.string());
        if (answer.error) throw new Error(`the server refused the consumer info of ${sessionID}: ${JSON.stringify(answer.error)}`);
        const pending = answer.num_ack_pending ?? 0;
        const floor = answer.ack_floor?.stream_seq ?? 0;
        last = `num_ack_pending ${pending}, ack floor ${floor}, wanted 0 and at least ${target}`;
        if (pending === 0 && floor >= target) {
          process.stdout.write(`${floor}\n`);
          await connection.close();
          process.exit(0);
        }
        await Bun.sleep(100);
      }
      await connection.close();
      throw new Error(`the consumer of ${sessionID} did not settle its acks within 15 s: ${last}`);
    '
  )" || {
    printf 'ERR: the acks of %s had not settled before %s.\n' "$settle_session_id" "$before" >&2
    exit 1
  }
  printf '%s acked through sequence %s before %s\n' "$settle_session_id" "$settled" "$before"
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
  "${listener_url}/v1/registry/${session_id}")"
if [[ "$registry_status" != 200 ]] || ! jq -e --arg session_id "$session_id" \
  '.session_id == $session_id and (.title | length > 0) and (.capabilities | type == "array")' \
  "$registry_session_response_file" >/dev/null; then
  printf 'ERR: the registry read of the live session did not answer its own session row.\n' >&2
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


count_session_frames() {
  local event_id=$1
  jq -rs --arg event_id "$event_id" \
    '[.[] | select(.event_id == $event_id)] | length' \
    "$session_frames_file"
}

count_kept_forwards() {
  local event_id=$1
  jq -rs --arg event_id "$event_id" \
    '[.[] | select(.event_id == $event_id and .kept_at != null and ((.dedupe_key // "") | startswith("envoy.role.forward.")))] | length' \
    "$envelopes_file"
}

wait_for_kept_delivery() {
  local window=$1
  local event_id=$2
  local deadline=$((SECONDS + 20))
  local frames=0
  local forwards=0
  while ((SECONDS < deadline)); do
    frames="$(count_session_frames "$event_id")"
    forwards="$(count_kept_forwards "$event_id")"
    if ((frames != 0 && forwards != 0)); then
      break
    fi
    sleep 0.25
  done
  if ((frames != 1)); then
    printf 'ERR: the %s kept message %s reached the session %s times within 20 seconds, not exactly once.\n' \
      "$window" "$event_id" "$frames" >&2
    return 1
  fi
  if ((forwards != 1)); then
    printf 'ERR: the %s kept message %s was forwarded carrying kept_at %s times within 20 seconds, not exactly once.\n' \
      "$window" "$event_id" "$forwards" >&2
    return 1
  fi
  printf '%s: kept message %s reached the session exactly once, carrying kept_at\n' "$window" "$event_id"
}

wait_for_unregistered() {
  local unregistered_session_id=${1:-$session_id}
  local response_file=${2:-$lapsed_registry_response_file}
  local deadline=$((SECONDS + 20))
  local status=""
  while ((SECONDS < deadline)); do
    status="$(curl -sS -o "$response_file" -w '%{http_code}' \
      "${listener_url}/v1/registry/${unregistered_session_id}")"
    if [[ "$status" == 404 ]]; then
      return 0
    fi
    sleep 0.25
  done
  printf 'ERR: the listener still answered HTTP %s for the deleted registration of %s after 20 seconds.\n' \
    "$status" "$unregistered_session_id" >&2
  cat "$response_file" >&2
  return 1
}

printf 'publishing to a role nobody holds\n'
role="e2e-reviewer"
unheld_status="$(curl -sS -o "$unheld_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${role}\",\"source_session\":\"e2e-sender\",\"message\":\"Role delivery.\"}")"
if [[ "$unheld_status" != 202 ]] || ! jq -e --arg role "$role" \
  '.kept == true and .kept_reason == "unclaimed" and .topic == ("notifications.role." + $role) and (.event_id | length) > 0' \
  "$unheld_role_response_file" >/dev/null; then
  printf 'ERR: a publish to a role nobody holds answered HTTP %s, not a 202 keeping it with kept_reason unclaimed on the role topic.\n' \
    "$unheld_status" >&2
  cat "$unheld_role_response_file" >&2
  exit 1
fi
unheld_event_id="$(jq -r '.event_id' "$unheld_role_response_file")"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${role}\"}" >"$role_claim_response_file"
jq -e --arg session_id "$session_id" '.session_id == $session_id' "$role_claim_response_file" >/dev/null || {
  printf 'ERR: the session did not claim the role.\n' >&2
  exit 1
}
wait_for_kept_delivery 'unclaimed-role window' "$unheld_event_id"

printf 'publishing to a role nobody holds, naming no sender session\n'
sessionless_role="e2e-sessionless"
sessionless_status="$(curl -sS -o "$sessionless_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${sessionless_role}\",\"message\":\"Sessionless role delivery.\"}")"
if [[ "$sessionless_status" != 404 ]] || ! jq -e --arg role "$sessionless_role" \
  '. == {error: ("no holder for role " + $role + "; nothing was kept, because the publish names no source_session: a kept copy that no session took within its hour would expire with no notice to its sender"), reason: "unclaimed", claim_revision: 0}' \
  "$sessionless_role_response_file" >/dev/null; then
  printf 'ERR: a publish naming no sender session to a role nobody holds answered HTTP %s, not the 404 that says nothing was kept and why.\n' \
    "$sessionless_status" >&2
  cat "$sessionless_role_response_file" >&2
  exit 1
fi
wait_for_listener_record 'sessionless role publish' \
  '.msg == "listener publish" and .level == "WARN" and .outcome == "role_no_source_session" and .status == 404
   and .topic == ("notifications.role.e2e-sessionless") and .source_session == ""
   and .route == "/v1/messages/publish" and (.event_id | length) > 0'

printf 'publishing to a role nobody holds, asking for nothing to be kept\n'
keep_false_role="e2e-unkept"
keep_false_status="$(curl -sS -o "$keep_false_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${keep_false_role}\",\"message\":\"Unkept role delivery.\",\"keep\":false}")"
if [[ "$keep_false_status" != 404 ]] || ! jq -e --arg role "$keep_false_role" \
  '. == {error: ("no holder for role " + $role), reason: "unclaimed", claim_revision: 0}' \
  "$keep_false_role_response_file" >/dev/null; then
  printf 'ERR: a publish with keep false to a role nobody holds answered HTTP %s, not the 404 naming the role unclaimed.\n' \
    "$keep_false_status" >&2
  cat "$keep_false_role_response_file" >&2
  exit 1
fi
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${keep_false_role}\"}" >/dev/null

held_status="$(curl -sS -o "$held_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${role}\",\"message\":\"Role delivery.\"}")"
if [[ "$held_status" != 200 ]] || ! jq -e --arg session_id "$session_id" \
  '.holder == $session_id and (has("kept") | not) and (has("kept_reason") | not)' \
  "$held_role_response_file" >/dev/null; then
  printf 'ERR: a publish to the role the session holds answered HTTP %s, not a 200 naming the holder with no kept field.\n' \
    "$held_status" >&2
  cat "$held_role_response_file" >&2
  exit 1
fi

printf 'publishing to a role whose holder has gone\n'
lapsed_role="e2e-escalation"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${lapsed_role}\"}" >"$lapsed_role_claim_response_file"
jq -e --arg session_id "$session_id" '.session_id == $session_id' "$lapsed_role_claim_response_file" >/dev/null || {
  printf 'ERR: the session did not claim the role whose claim is about to lapse.\n' >&2
  exit 1
}
wait_for_consumer_frame_count 5
wait_for_acks_settled "$session_id" "$session_offers_file" "its deregistration"
curl -fsS -X DELETE "${listener_url}/v1/sessions/${session_id}" >/dev/null
wait_for_unregistered
lapsed_status="$(curl -sS -o "$lapsed_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${lapsed_role}\",\"source_session\":\"e2e-sender\",\"message\":\"Lapsed-claim role delivery.\"}")"
if [[ "$lapsed_status" != 202 ]] || ! jq -e --arg session_id "$session_id" --arg role "$lapsed_role" \
  '.kept == true and .kept_reason == "holder_lapsed" and .holder == $session_id and .holder_state == "gone"
    and (.kept_until | type) == "number" and .kept_until > 0
    and .topic == ("notifications.role." + $role) and (.event_id | length) > 0' \
  "$lapsed_role_response_file" >/dev/null; then
  printf 'ERR: a publish to the role whose holder is gone answered HTTP %s, not a 202 keeping it with kept_reason holder_lapsed naming %s as gone, with a kept_until, on the role topic.\n' \
    "$lapsed_status" "$session_id" >&2
  cat "$lapsed_role_response_file" >&2
  exit 1
fi
lapsed_event_id="$(jq -r '.event_id' "$lapsed_role_response_file")"
lapsed_lookup_status="$(curl -sS -o "$lapsed_role_lookup_response_file" -w '%{http_code}' \
  "${listener_url}/v1/roles/${lapsed_role}")"
if [[ "$lapsed_lookup_status" != 404 ]] || ! jq -e --arg session_id "$session_id" \
  '.reason == "holder_lapsed" and .holder == $session_id and .claim_released == false' \
  "$lapsed_role_lookup_response_file" >/dev/null; then
  printf 'ERR: the lookup of the role whose holder is gone answered HTTP %s, not a 404 holder_lapsed naming %s with its claim retained.\n' \
    "$lapsed_lookup_status" "$session_id" >&2
  cat "$lapsed_role_lookup_response_file" >&2
  exit 1
fi
printf 'lapsed-claim window: the publish was kept for the role, 202 holder_lapsed naming %s, and the claim stands\n' "$session_id"

[[ -s "$session_cursor_file" ]] || {
  printf 'ERR: the session took frames but left no resume point in %s, so its relaunch has no cursor to send.\n' \
    "$session_cursor_file" >&2
  exit 1
}
relaunch_subscribe_body="$(jq -c --slurpfile resume "$session_cursor_file" \
  '.delivery.resume = $resume[0]' <<<"$subscribe_body")"
readonly relaunch_subscribe_body
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$subscribe_body" >"$resubscribe_response_file"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$relaunch_subscribe_body" >"$subscribe_relaunch_response_file"
jq -e --slurpfile resume "$session_cursor_file" \
  '.delivery.mode == "consumer" and .delivery.stream_id == $resume[0].stream_id' \
  "$subscribe_relaunch_response_file" >/dev/null || {
  printf 'ERR: the relaunched registration was not answered a consumer on the stream its resume point names.\n' >&2
  cat "$session_cursor_file" "$subscribe_relaunch_response_file" >&2
  exit 1
}
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${lapsed_role}\"}" >"$lapsed_role_reclaim_response_file"
jq -e --arg session_id "$session_id" '.session_id == $session_id' "$lapsed_role_reclaim_response_file" >/dev/null || {
  printf 'ERR: the re-registered session did not claim the lapsed role again.\n' >&2
  exit 1
}
wait_for_kept_delivery 'lapsed-claim window' "$lapsed_event_id"

resume_record="$(grep -F "notifications.envoy.resume.${session_id} " "$resume_records_file" | tail -n 1)" || true
if [[ -z "$resume_record" ]]; then
  printf 'ERR: the deregistration deleted the session consumer without recording its resume floor; the records seen were:\n' >&2
  cat "$resume_records_file" >&2
  exit 1
fi
resume_floor="$(printf '%s' "${resume_record#* }" | jq -r 'if (.floor | type) == "number" and (.stream_id | length) > 0 then .floor else empty end')"
if [[ -z "$resume_floor" ]]; then
  printf 'ERR: the resume record of %s is not a floor and a stream id: %s\n' "$session_id" "$resume_record" >&2
  exit 1
fi
consumer_start="$(jq -r '.delivery.consumer_start // empty' "$resubscribe_response_file")"
if [[ "$consumer_start" != "$((resume_floor + 1))" ]]; then
  printf 'ERR: the consumer created for %s starts at %s, not %s, the sequence after the floor its delete recorded (%s)\n' \
    "$session_id" "${consumer_start:-none}" "$((resume_floor + 1))" "$resume_record" >&2
  cat "$resubscribe_response_file" >&2
  exit 1
fi
printf 'resume record: the delete recorded floor %s for %s, and its new consumer starts at %s\n' \
  "$resume_floor" "$session_id" "$consumer_start"

printf 'opening the no-cursor window on %s\n' "$nocursor_session_id"
start_session_standin "$nocursor_session_id" "$nocursor_frames_file" "$nocursor_cursor_file" \
  "$nocursor_ready_fifo" "$nocursor_session_log_file" "$nocursor_offers_file"
nocursor_session_pid=$standin_pid

nocursor_delivery_request="$(jq -nc --arg epoch "e2e-local-nocursor-$$" '{consumer:true,epoch:$epoch}')"
readonly nocursor_delivery_request
nocursor_subscribe_body="$(jq -nc \
  --arg session_id "$nocursor_session_id" \
  --arg dir "/tmp/envoy-e2e-local-nocursor" \
  --arg title "Envoy local acceptance, no ledger" \
  --argjson delivery "$nocursor_delivery_request" \
  '{session_id:$session_id,dir:$dir,title:$title,topics:[],driving:true,self_subscribed:true,delivery:$delivery}')"
readonly nocursor_subscribe_body
jq -e '.delivery | has("resume") | not' <<<"$nocursor_subscribe_body" >/dev/null || {
  printf 'ERR: the no-cursor registration carries a resume point, and this window exists to send none.\n' >&2
  exit 1
}
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$nocursor_subscribe_body" >"$nocursor_subscribe_response_file"
jq -e --arg session_id "$nocursor_session_id" \
  '.delivery.mode == "consumer" and .delivery.subject == ("notifications.envoy.deliver." + $session_id)' \
  "$nocursor_subscribe_response_file" >/dev/null || {
  printf 'ERR: the no-cursor registration of %s was not answered the session consumer it asked for.\n' "$nocursor_session_id" >&2
  cat "$nocursor_subscribe_response_file" >&2
  exit 1
}

nocursor_message="No-cursor window summary."
readonly nocursor_message
nocursor_send_body="$(jq -nc \
  --arg session_id "$nocursor_session_id" \
  --arg message "$nocursor_message" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$nocursor_send_body" >"$nocursor_send_response_file"
wait_for_consumer_frame_count 1 "$nocursor_frames_file"
printf 'no-cursor window: %s took the message as one frame of its own consumer\n' "$nocursor_session_id"

wait_for_acks_settled "$nocursor_session_id" "$nocursor_offers_file" "the clean stop of the no-cursor window"
curl -fsS -X DELETE "${listener_url}/v1/sessions/${nocursor_session_id}" >/dev/null
wait_for_unregistered "$nocursor_session_id" "$nocursor_registry_response_file"
printf 'no-cursor window: the clean stop removed the registration of %s\n' "$nocursor_session_id"

curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$nocursor_subscribe_body" >"$nocursor_relaunch_response_file"
jq -e '.delivery.mode == "consumer"' "$nocursor_relaunch_response_file" >/dev/null || {
  printf 'ERR: the no-cursor relaunch of %s was not answered a consumer delivery.\n' "$nocursor_session_id" >&2
  cat "$nocursor_relaunch_response_file" >&2
  exit 1
}
nocursor_record="$(grep -F "notifications.envoy.resume.${nocursor_session_id} " "$resume_records_file" | tail -n 1)" || true
if [[ -z "$nocursor_record" ]]; then
  printf 'ERR: the clean stop of %s deleted its consumer without recording a resume floor; the records seen were:\n' "$nocursor_session_id" >&2
  cat "$resume_records_file" >&2
  exit 1
fi
nocursor_floor="$(printf '%s' "${nocursor_record#* }" | jq -r 'if (.floor | type) == "number" and (.stream_id | length) > 0 then .floor else empty end')"
nocursor_start="$(jq -r '.delivery.consumer_start // empty' "$nocursor_relaunch_response_file")"
if [[ -z "$nocursor_floor" || "$nocursor_start" != "$((nocursor_floor + 1))" ]]; then
  printf 'ERR: the consumer created for %s after its clean stop starts at %s, not %s, the sequence after the floor its delete recorded (%s)\n' \
    "$nocursor_session_id" "${nocursor_start:-none}" "$((${nocursor_floor:-0} + 1))" "$nocursor_record" >&2
  cat "$nocursor_relaunch_response_file" >&2
  exit 1
fi
# From here the relaunched no-cursor session is watched for 5 s for a frame it must not take. The
# GitHub deliveries and the checks of the first session's frames run inside that window, since no
# message of theirs is the no-cursor session's; the window's own sleep runs beside them and is
# waited for before its frames are read.
sleep 5 &
nocursor_window_sleep_pid=$!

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
wait_for_consumer_frame_count 26

if grep -q 'Unkept role delivery.' "$session_frames_file"; then
  printf 'ERR: a message published with keep false reached the role claimant; nothing should have been kept.\n' >&2
  exit 1
fi
if jq -e 'select(.payload_summary == "Unkept role delivery.")' "$envelopes_file" >/dev/null 2>&1; then
  printf 'ERR: a message published with keep false is on the bus; the listener stored nothing for it.\n' >&2
  exit 1
fi
printf 'keep-false control: the unheld role answered 404, nothing was stored and its claimant was handed nothing\n'

printf 'consumer frames by topic:\n'
jq -r '.topic' "$session_frames_file" | sort | uniq -c
jq -es --arg session_id "$session_id" --arg role_topic "notifications.role.${role}" \
  --arg lapsed_role_topic "notifications.role.${lapsed_role}" \
  --arg unkept_role_topic "notifications.role.${keep_false_role}" --arg message "$direct_message" \
  --arg no_reply_false "$no_reply_false_message" --arg no_reply_none "$no_reply_none_message" '
  (map(select(.topic == "notifications.agent." + $session_id)) | length == 3 and .[0].payload == $message)
  and ([.[] | select(.payload_summary == $no_reply_false or .payload_summary == $no_reply_none)]
       | length == 2 and all(.expects_reply == false))
  and (map(select(.topic == $role_topic)) | length) == 2
  and (map(select(.topic == $lapsed_role_topic)) | length) == 1
  and (map(select(.topic == $unkept_role_topic)) | length) == 0
  and (map(select(.topic | startswith("notifications.github.example-org.example-repo."))) | length) == 20
' "$session_frames_file" >/dev/null || {
  printf 'ERR: the session did not take its GitHub deliveries, its three direct messages carrying one expects_reply vocabulary, its two reviewer-role forwards and the one copy kept for the lapsed role from its consumer, with nothing for the unkept one.\n' >&2
  exit 1
}

jq -es --arg prefix "notifications.github.example-org.example-repo." '
  def taken($delivery): map(select(.dedupe_key == "github.e2e-workflow_run-" + $delivery));
  (taken("e2e-workflow-run-default-branch-schedule")
    | map(.topic) == [$prefix + "default_branch.workflow.e2e_yaml.completed.schedule", $prefix + "workflow.e2e_yaml.completed"]
      and (map(.event_id) | unique | length) == 1)
  and (taken("e2e-workflow-run-default-branch-push")
    | map(.topic) == [$prefix + "default_branch.workflow.release-envoy-listener_yaml.completed.push", $prefix + "workflow.release-envoy-listener_yaml.completed"]
      and (map(.event_id) | unique | length) == 1)
  and (taken("e2e-workflow-run-other-branch-dispatch")
    | map(.topic) == [$prefix + "workflow.dispatch-browser-nightly_yaml.completed"])
' "$session_frames_file" >/dev/null || {
  printf 'ERR: the session did not take each default-branch run as its copy and then its workflow envelope under one event id, and the other-branch run once on its workflow topic; the workflow runs it took:\n' >&2
  jq -c 'select(.dedupe_key | startswith("github.e2e-workflow_run-e2e-")) | {topic, dedupe_key, event_id}' "$session_frames_file" >&2
  exit 1
}

session_offer_repeats="$(jq -s 'group_by([.stream_id, .seq]) | map(select(length > 1)) | length' \
  "$session_offers_file")"
if ((ack_delay_ms == 0)) && [[ "$session_offer_repeats" != "0" ]]; then
  printf 'ERR: the transport offered %s of the sequences it delivered to %s more than once in a run whose session acked every frame at once; the recorded floor and the cursor the relaunch sent are what rule that out.\n' \
    "$session_offer_repeats" "$session_id" >&2
  jq -s 'group_by([.stream_id, .seq]) | map(select(length > 1)) | .[]' "$session_offers_file" >&2
  exit 1
fi
session_offer_lines="$(wc -l <"$session_offers_file")"
session_offer_distinct="$(jq -s 'group_by([.stream_id, .seq]) | length' "$session_offers_file")"
session_frame_lines="$(wc -l <"$session_frames_file")"
if [[ "$session_offer_distinct" != "$session_frame_lines" ]]; then
  printf 'ERR: %s was offered %s frames carrying %s distinct sequences, and wrote %s: a session writes each message it is offered once, and nothing it was not offered.\n' \
    "$session_id" "$session_offer_lines" "$session_offer_distinct" "$session_frame_lines" >&2
  exit 1
fi
printf 'consumer offers: the transport offered %s frames to %s, %s of them a second time, and the session wrote %s\n' \
  "$session_offer_lines" "$session_id" "$session_offer_repeats" "$session_frame_lines"

# The first session's render and its checks read the run's envelopes without the one message that
# the no-cursor window sent.
readonly nocursor_topic="notifications.agent.${nocursor_session_id}"
jq -Rr --arg topic "$nocursor_topic" 'select((fromjson | .topic) != $topic)' "$envelopes_file" >"$first_session_envelopes_file"
nocursor_envelopes="$(jq -s --arg topic "$nocursor_topic" '[.[] | select(.topic == $topic)] | length' "$envelopes_file")"
if [[ "$nocursor_envelopes" != "1" ]]; then
  printf 'ERR: the run holds %s envelopes on %s, want the one message that the no-cursor window sent.\n' "$nocursor_envelopes" "$nocursor_topic" >&2
  exit 1
fi

(
  cd "$repo_root/packages/envoy-client"
  E2E_ENVELOPES_FILE="$first_session_envelopes_file" E2E_RENDERED_TS_FILE="$rendered_ts_file" \
    E2E_SESSION_FRAMES_FILE="$session_frames_file" E2E_SESSION_ID="$session_id" bun -e '
      import assert from "node:assert/strict";
      import { readFileSync, writeFileSync } from "node:fs";
      import { renderInbound } from "@legion/envoy-client/delivery";
      import { createPullRequestMemory } from "@legion/envoy-client/pull-request-view";
      import { decode } from "@toon-format/toon";

      const envelopesFile = process.env.E2E_ENVELOPES_FILE;
      const renderedTSFile = process.env.E2E_RENDERED_TS_FILE;
      const sessionFramesFile = process.env.E2E_SESSION_FRAMES_FILE;
      const sessionID = process.env.E2E_SESSION_ID;
      if ([envelopesFile, renderedTSFile, sessionFramesFile, sessionID].some((value) => value === undefined)) {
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

      const frames = readFileSync(sessionFramesFile, "utf8").trim().split("\n").filter(Boolean);
      const consumed = frames.filter((raw) => JSON.parse(raw).topic === sameNameTopic);
      assert.equal(consumed.length, 1, "the session must consume the same-name settlement once");
      assert.equal(consumed[0], published[0], "the session must consume the exact published envelope");
      const sessionCard = renderInbound(consumed[0], sessionID, sameNameTopic, undefined, {
        pullRequests: createPullRequestMemory(),
      });
      assert.equal(sessionCard.skip, false);
      assert.equal(sessionCard.payloadShownAsText, undefined);
      const short = decode(sessionCard.content).envoy.message;
      assert.equal(short.result, "failed", "a session that does not name the checks topic reads the short card");
      assert.equal(short.sha, data.sha);
      assert.deepEqual(short.counts, data.run_counts);
      assert.deepEqual(short.failing_checks, data.failing_checks);
      assert.equal(short.check_run_details, undefined, "the short card holds no run list");
      assert.equal(short.check_runs, undefined, "the short card holds no run list");
      const namedCard = renderInbound(consumed[0], sessionID, sameNameTopic, undefined, {
        follows: [sameNameTopic],
        pullRequests: createPullRequestMemory(),
      });
      assert.equal(namedCard.skip, false);
      assert.equal(namedCard.payloadShownAsText, undefined);
      const shown = decode(namedCard.content).envoy.message;
      assert.deepEqual(shown.check_run_details, data.check_run_details,
        "a session that names the checks topic reads both run identities and outcomes");
      assert.deepEqual(shown.run_counts, data.run_counts);
      assert.deepEqual(shown.failing_checks, data.failing_checks);
      console.log("PASS: same-named checks retain failed 101/experiment-tests/701 and passed 102/grade-tests/702 through signed webhooks, publication, the session consumer and TOON rendering, in the short card and in the full card of a session that names the checks topic");
      const rendered = envelopes
        .map((raw) => renderInbound(raw, sessionID))
        .filter((card) => !card.skip)
        .map((card) => card.content);
      writeFileSync(renderedTSFile, `${rendered.join("\n\n")}\n`);
    '
)

E2E_ENVELOPES_FILE="$first_session_envelopes_file" E2E_RENDERED_TS_FILE="$rendered_ts_file" \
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

wait "$nocursor_window_sleep_pid"
if [[ "$(wc -l <"$nocursor_frames_file")" != "1" ]]; then
  printf 'ERR: %s wrote %s frames after a registration carrying no resume, not the one this window pins: it took a message twice. A session writes a frame once, whatever the transport offers it.\n' \
    "$nocursor_session_id" "$(wc -l <"$nocursor_frames_file")" >&2
  cat "$nocursor_frames_file" >&2
  exit 1
fi
nocursor_taken_stream="$(jq -r '.stream_id' "$nocursor_cursor_file")"
nocursor_taken_seq="$(jq -r '.seq' "$nocursor_cursor_file")"
nocursor_offers="$(jq -s --arg stream "$nocursor_taken_stream" --argjson seq "$nocursor_taken_seq" \
  'map(select(.stream_id == $stream and .seq == $seq)) | length' "$nocursor_offers_file")"
if ((ack_delay_ms > 0)); then
  nocursor_want_offers=2
  nocursor_want_floor=$((nocursor_taken_seq - 1))
  nocursor_offer_rule="the clean stop landed before the ack this run delays, so the floor stands one below the frame and the frame is offered again once"
else
  nocursor_want_offers=1
  nocursor_want_floor=$nocursor_taken_seq
  nocursor_offer_rule="the session acked its one frame before the clean stop, so the floor stands at that frame and nothing is offered again"
fi
if [[ "$nocursor_floor" != "$nocursor_want_floor" ]]; then
  printf 'ERR: the clean stop of %s recorded floor %s for a session whose own cursor says it took sequence %s of %s; %s, so the floor wanted is %s. A floor that does not follow the acks is the fault this reads.\n' \
    "$nocursor_session_id" "$nocursor_floor" "$nocursor_taken_seq" "$nocursor_taken_stream" \
    "$nocursor_offer_rule" "$nocursor_want_floor" >&2
  cat "$nocursor_cursor_file" "$nocursor_offers_file" >&2
  exit 1
fi
if [[ "$nocursor_offers" != "$nocursor_want_offers" ]]; then
  printf 'ERR: the transport offered sequence %s of %s to %s %s times, want %s: %s.\n' \
    "$nocursor_taken_seq" "$nocursor_taken_stream" "$nocursor_session_id" "$nocursor_offers" \
    "$nocursor_want_offers" "$nocursor_offer_rule" >&2
  cat "$nocursor_offers_file" >&2
  exit 1
fi
jq -es --arg session_id "$nocursor_session_id" --arg message "$nocursor_message" '
  length == 1
  and (map(select(.topic == ("notifications.agent." + $session_id) and .payload_summary == $message)) | length) == 1
' "$nocursor_frames_file" >/dev/null || {
  printf 'ERR: the no-cursor window took frames that are not the one delivery of its message to %s.\n' "$nocursor_session_id" >&2
  cat "$nocursor_frames_file" >&2
  exit 1
}
printf 'no-cursor window frames by topic:\n'
jq -r '.topic' "$nocursor_frames_file" | sort | uniq -c
printf 'no-cursor window: the clean stop of %s recorded floor %s, its registration carrying no resume was given a consumer starting at %s, and the transport offered event %s (sequence %s) %s times - %s\n' \
  "$nocursor_session_id" "$nocursor_floor" "$nocursor_start" "$(jq -rs '.[0].event_id' "$nocursor_frames_file")" \
  "$nocursor_taken_seq" "$nocursor_offers" "$nocursor_offer_rule"

printf 'stopping NATS for the bus-down answers\n'
stop_nats

printf 'posting a direct message with the bus down, and sending through the real client beside it\n'
# Each send waits out the listener's send budget (3.5 s an attempt) on a bus that does not answer,
# and neither reads what the other does, so the two run side by side.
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
jq -e '.error | startswith("envoy: the message bus did not answer")' "$bus_down_response_file" >/dev/null || {
  printf 'ERR: the bus-down body does not name the bus as the reason.\n' >&2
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

printf 'PASS: an absent destination, the listener request records and a bus that did not answer are each refused by name\n'
