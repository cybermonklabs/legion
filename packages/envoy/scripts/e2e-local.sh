#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317 # Bun code uses literal template syntax; cleanup is trap-invoked
# e2e-local.sh — Runs the local Envoy webhook, delivery, and renderer acceptance path.
#
# Builds and starts a NATS server of its own (internal/testnats/cmd/natsd) and the
# listener, then leaves evidence in out/e2e/. With --binaries <dir> it builds none of them and
# runs the listener, natsd and fixturebuckets of that directory (the Bazel target's
# //packages/envoy/scripts:e2e_local_binaries), so go is not needed.
# Before its other sends, it reads the stored startup, role and agent wakes, the
# unknown-project counter and the refusal of a publish to a project wake subject.
# ENVOY_CI_DEBOUNCE=250ms keeps this bounded acceptance run responsive while retaining the
# production settle logic, and ENVOY_CI_AGGREGATE_CHECKS names the fixtures' build run as
# example-org/example-repo's aggregate check, which every head that settles below holds finished,
# so each settles through the aggregate-check wait, on that debounce, as a head of a deployment
# that names its repository's aggregate check does.
#
# Role messages: the run proves the listener's kept lane end to end. A publish to a role nobody
# holds is kept rather than refused and answered 202 with kept_reason unclaimed; that kept message
# then reaches the session stand-in that claims the role exactly once, as a frame of its own
# consumer carrying kept_at. A publish to a role whose holder's registration is gone is kept too,
# since no live session holds it while that claim stands: it is answered 202 with kept_reason
# holder_lapsed naming the holder and the end of the copy's hour as kept_until, and the copy
# reaches that session exactly once when it registers and claims the role again. A publish to a
# role that live session holds still answers 200 naming the holder, with no kept field.
#
# Ports: the OS chooses each one, and each URL is built from the address its own process reports
# (natsd's "Listening for client connections on" line, the listener's "envoy-listener listening"
# addr). natsd listens on a loopback address of its own, which it claims itself (127.0.0.1 off
# Linux), so no client of another stack on this machine reaches it. E2E_NATS_PORT and E2E_PORT set
# a port explicitly; it is used as given. An E2E_PORT already in use fails with "address already in
# use". An E2E_NATS_PORT another program holds on 127.0.0.1 does not stop natsd on Linux, since natsd
# serves that port on its own address; off Linux, where natsd shares 127.0.0.1, it fails the same
# way. The session opens no port of its own: it takes its
# messages from its session consumer over NATS, as every shipped plugin does. It keeps two records
# of its own. The offers file takes every frame as the transport offers it, so a frame offered
# twice is two lines there and the absence of a second offer can be read at all. The frames file
# is the session's own, deduped by the sequence half of what a real session keeps: a frame is
# written only when its stream sequence is above the highest it has written of that stream. A real
# client drops more than that - it keys its ledger by the message's own identity as well
# (`alreadyWritten` over `ledger.delivered`, packages/envoy-client/src/consumer-delivery.ts) - so
# the stand-in is the stricter witness: it still counts a second, distinct store of one event,
# which a real session would drop. Each assertion below reads the record its own words mean: a
# tally of what the session took reads the frames, and anything about a re-offer reads the offers.
#
# E2E_SESSION_ACK_DELAY_MS (0 by default) holds each session's `done` answer back by that many
# milliseconds, which moves the consumer ack floor behind what the session has already written.
# The clean stop below records that floor, and the registration that follows with no resume point
# starts there, so the frames the session took and had not acked are offered again - at-least-once
# above the floor, which is what keeps a session that comes back from losing anything. Each of the
# two runs asserts its own case, so each is a control over the other: with no delay every sequence
# is offered exactly once, and a floor that ignored the acks would show a second offer and fail;
# with the delay the no-cursor window's frame is offered again exactly once and the ledger drops
# it, and a dedupe that dropped nothing would show two frames written. Without the ledger the
# delayed run fails on the tallies the frames file pins, both lanes counting above the 2 and 3
# that are wanted (dispatch://INFRA-771, the red at b76508ae).
#
# The delay is 0 or a value from 1000 to 2500, and the run refuses anything else by name. The two
# ends are measured rather than chosen: below 1000 the ack can reach the server before the clean
# stop reads the floor, so the run asserts the re-offer case and a correct build fails it (1 ms
# does, review round 33), and above 2500 a window's own waits run out on the injection. In the
# no-delay case the ordering is not left to chance at all: the run waits until the server says the
# consumer owes no ack for what the transport offered it (wait_for_acks_settled) before each
# delete.
#
# ENVOY_CONSUMER_NAMES names how the listener names its session consumers, and this run reads a
# session's consumer by the same rule. fixed, the default and the value when it is unset, is
# s-<session id>. fresh is a new name at each creation, which the session's selection record in the
# bucket envoy_session_consumers names as its current: the listener starts once to create
# ENVOY_NOTIFICATIONS, the run makes that bucket and its sentinel from the stream as the operator's
# create-bucket does, and the listener starts again, before any session registers. The run reads
# the record's current wherever it reads a session's consumer (readCurrent,
# scripts/e2e/lib/nats-stream.ts), and refuses any other value by name, as the listener does.
set -euo pipefail
# This rig's NATS is a throwaway server with no users. nats.go refuses an nkey when the server sends
# no nonce ("nats: nkeys not supported by the server"), so no process here inherits an operator's
# NATS_NKEY_SEED or NATS_NKEY_SEED_FILE.
unset NATS_NKEY_SEED NATS_NKEY_SEED_FILE

# The delay this run was given, read once, refused here rather than inside the window it would
# break. The two ends are the header's, held in constants the check and its refusal both read, and
# the pattern takes a decimal of at most four digits written plainly: bash reads a leading zero as
# octal, so `08` is no number to it at all and `02000` is 1024 where the stand-in would sleep
# 2000 ms, and a value of more digits than the range can hold wraps in bash's 64-bit arithmetic
# while the stand-in reads it whole, so `18446744073709552616` would pass a check that read it as
# 1000 and then sleep for about 1.8e19 ms (review rounds 34 and 35).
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
Usage: e2e-local.sh [--binaries <dir>] [--help]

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

With --binaries <dir>, run the listener, natsd and fixturebuckets of <dir>,
built from this checkout (the Bazel target's e2e_local_binaries), and build
none of them, so go is not needed.
EOF
}

binaries=""
case "${1:-}" in
  "") ;;
  --help|-h)
    usage
    exit 0
    ;;
  --binaries)
    if (($# != 2)) || [[ -z "$2" ]]; then
      printf 'ERR: --binaries needs the directory that holds the listener, natsd and fixturebuckets, and nothing after it\n' >&2
      usage >&2
      exit 2
    fi
    # Absolute, since the binaries are run by path from more than one working directory.
    binaries=$(cd -- "$2" 2>/dev/null && pwd) || {
      printf 'ERR: --binaries names no directory: %s\n' "$2" >&2
      exit 2
    }
    ;;
  *)
    printf 'ERR: unknown option: %s\n' "$1" >&2
    usage >&2
    exit 2
    ;;
esac
readonly binaries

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
# The destination of the refused send: an id nothing registers in this run, so the store cannot
# hold it however late the assertion runs.
absent_session_id="ses_e2e_local_absent"
readonly absent_session_id

# The no-cursor window's own session (the window below the assertions): an id of its own, so its
# registration, its clean stop and the message it is offered twice are no part of any count this
# run pins for ses_e2e_local.
nocursor_session_id="ses_e2e_local_nocursor"
readonly nocursor_session_id

readonly envelopes_file="${out_dir}/envelopes.jsonl"
# The listener's own record of where a deleted session consumer stopped, one line per record as
# `<subject> <json>`: no envelope, so the capture keeps it apart from the envelopes, and the run
# reads it to show the deregistration below recorded the session's floor.
readonly resume_records_file="${out_dir}/resume-records.txt"
readonly session_frames_file="${out_dir}/session-frames.jsonl"
# What the transport offered the session, one line per frame as it arrives, before the ledger
# decides whether the session writes it: the stream's identity and the frame's sequence. Why the
# run keeps this beside the frames file, and which assertion reads which, is this file's header.
readonly session_offers_file="${out_dir}/session-offers.jsonl"
# The session's resume ledger: the stream the frames came from and the sequence of the last frame
# the stand-in answered done, rewritten after each one. A shipped plugin persists exactly this and
# sends it with every registration (packages/envoy-client/src/consumer-delivery.ts, the resume of
# ConsumerDeliverySnapshotSchema), so the relaunch below sends it too.
readonly session_cursor_file="${out_dir}/session-cursor.json"
readonly rendered_ts_file="${out_dir}/rendered-ts.txt"
readonly direct_response_file="${out_dir}/direct-send-response.json"
# The two sends that carry an expects_reply. Each is answered in its sender's own dialect, so the
# two answers are kept apart rather than read from one file.
readonly no_reply_false_response_file="${out_dir}/no-reply-false-send-response.json"
readonly no_reply_none_response_file="${out_dir}/no-reply-none-send-response.json"
readonly registry_session_response_file="${out_dir}/registry-session-response.json"
readonly registry_missing_response_file="${out_dir}/registry-missing-response.json"
readonly subscribe_response_file="${out_dir}/subscribe-response.json"
readonly subscribe_relaunch_response_file="${out_dir}/subscribe-relaunch-response.json"
# The answer to the registration the session makes again after its deregistration: its
# delivery.consumer_start is where the listener created its consumer, which the floor the delete
# recorded is read against.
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
# The log of the fresh naming mode's first listener start, the one that creates the stream the
# selection bucket's sentinel reads (below), kept apart from the listener the run asserts on.
readonly stream_listener_log_file="${out_dir}/listener-stream.log"
readonly session_log_file="${out_dir}/session.log"
readonly subscriber_log_file="${out_dir}/subscriber.log"
readonly nats_log_file="${out_dir}/nats.log"
# The listener, natsd and fixturebuckets this run starts: those of --binaries, or this run's own
# build into out/e2e, which replaces an earlier run's.
readonly bin_dir="${binaries:-$out_dir}"
readonly listener_binary="${bin_dir}/listener"
readonly nats_binary="${bin_dir}/natsd"
readonly fixturebuckets_binary="${bin_dir}/fixturebuckets"
readonly nats_store_dir="${out_dir}/nats-store"
readonly lock_file="${out_dir}/run.lock"
readonly session_ready_fifo="${out_dir}/session-ready.fifo"
readonly subscriber_ready_fifo="${out_dir}/subscriber-ready.fifo"
readonly absent_session_response_file="${out_dir}/absent-session-response.json"
readonly bus_down_response_file="${out_dir}/bus-down-send-response.json"
readonly bus_down_headers_file="${out_dir}/bus-down-send-headers.txt"
readonly bus_down_result_file="${out_dir}/bus-down-send-result.txt"
readonly bus_down_client_file="${out_dir}/bus-down-client-error.json"

# Stored-wake evidence is separate from the core capture, which starts after this section so its
# first envelope remains the direct message the renderer assertions below read.
readonly wake_stream_file="${out_dir}/wake-stream.jsonl"
readonly wake_http_file="${out_dir}/wake-http.jsonl"
readonly wake_start_metrics_file="${out_dir}/wake-metrics-start.txt"
readonly wake_unknown_metrics_file="${out_dir}/wake-metrics-unknown.txt"

# The no-cursor window's own evidence: the frames its session takes, the resume point its stand-in
# keeps and the window never sends, and the answers to its registration, its send, its clean stop
# and the relaunch that carries no resume.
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
# The stand-in start_session_standin started last, which its caller copies into a name of its own
# once that stand-in is ready; cleanup kills both, since a TERM between the two leaves only this.
standin_pid=""
nocursor_session_pid=""

# cleanup stops what this run started and exits with rc, the status the trap that ran it passes:
# the script's own for EXIT, and the conventional 128 plus the signal's number for INT and TERM, so
# a run that was interrupted never reports success: inside a signal's trap, $? is the status of the
# last command that finished, usually 0, not the signal's.
#
# It ends every job of this shell, not only the pids it records: each server is started with
# `… &` and its pid recorded on the next command, and a trap runs between commands, so a signal
# delivered in that gap leaves a child unrecorded. An unrecorded child holds the inherited lock
# descriptor (below) for as long as it lives, which left out/e2e locked after a run stopped with
# TERM. A pid that appears in both lists is killed once; the second kill -0 finds it gone.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  for pid in $(jobs -p) "$subscriber_pid" "$standin_pid" "$nocursor_session_pid" "$session_pid" "$listener_pid" "$nats_pid"; do
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  rm -rf "$session_ready_fifo" "$subscriber_ready_fifo" "$nocursor_ready_fifo" "$nats_store_dir"
  exit "$rc"
}

required=(bun curl flock jq openssl)
[[ -n "$binaries" ]] || required+=(go)
for command in "${required[@]}"; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done
if [[ -n "$binaries" ]]; then
  for binary in "$listener_binary" "$nats_binary" "$fixturebuckets_binary"; do
    if [[ ! -f "$binary" || ! -x "$binary" ]]; then
      printf 'ERR: --binaries %s holds no executable %s\n' "$binaries" "${binary##*/}" >&2
      exit 2
    fi
  done
fi

# out/e2e belongs to one run at a time. Everything below removes what is in it — the evidence, the
# logs, the binaries and the JetStream store — so this run claims it first, and a second run of this
# script in the same checkout is refused before it touches anything a running first run is using.
# The lock is held by this shell, and the servers it starts, for as long as they live, and needs no
# cleanup of its own; a directory left by a run that is gone holds no lock and is cleaned as usual.
# After a SIGKILL of this script, which runs no cleanup, the natsd and listener it started inherit
# the lock's descriptor and outlive it, so a later run is refused until they are gone.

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
  "$session_ready_fifo" "$subscriber_ready_fifo"
rm -rf "$nats_store_dir"
: >"$envelopes_file"
: >"$resume_records_file"
: >"$session_frames_file"
: >"$session_offers_file"
: >"$nocursor_frames_file"
: >"$nocursor_offers_file"
# Every log file is created before the process that writes it, so a wait that reads one cannot
# race the redirect that creates it: wait_for_listener's jq and wait_for_nats's grep would
# otherwise read a file that is not there yet — jq exits non-zero on it, which under set -e ends
# the whole run at "waiting for the listener address". The waits themselves are untouched: each
# still fails the moment its own process is gone, and still fails on its own deadline.
: >"$nats_log_file"
: >"$listener_log_file"
: >"$stream_listener_log_file"
: >"$session_log_file"
: >"$subscriber_log_file"
: >"$nocursor_session_log_file"
mkfifo "$session_ready_fifo" "$subscriber_ready_fifo" "$nocursor_ready_fifo"

if [[ -n "$binaries" ]]; then
  printf 'running the listener, NATS server and fixturebuckets of %s\n' "$binaries"
else
  printf 'building listener, NATS server and fixturebuckets\n'
  rm -f "$listener_binary" "$nats_binary" "$fixturebuckets_binary"
  (
    cd "$envoy_dir"
    go build -o "$listener_binary" ./cmd/listener
    go build -o "$nats_binary" ./internal/testnats/cmd/natsd
    go build -o "$fixturebuckets_binary" ./internal/testnats/cmd/fixturebuckets
  )
fi

printf 'starting NATS\n'
"$nats_binary" -p "${E2E_NATS_PORT:--1}" -store_dir "$nats_store_dir" >"$nats_log_file" 2>&1 &
nats_pid=$!

# stop_nats ends this run's NATS, and is the one way it is ended: the bus-down step below calls it,
# and the cleanup trap kills the same pid, which is a no-op once this has run. The in-process
# server (internal/testnats/cmd/natsd) is this script's own child, so a signal is the whole of it.
stop_nats() {
  if [[ -n "$nats_pid" ]] && kill -0 "$nats_pid" 2>/dev/null; then
    kill "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  nats_pid=""
}

# wait_for_nats returns once the server this script started is answering, and sets nats_url to
# nats://<address>:<port>, the address and port that server reports; it fails otherwise. natsd
# listens on a loopback address of its own (127.0.0.1 off Linux), which it names on the line that
# names its port, so no client of another stack that claims its address the same way
# (internal/testport's Claim) reaches it. It must never pass on another server: something already
# holding an E2E_NATS_PORT — a run left behind, or another program — greets a connection exactly as
# ours would. On Linux such a stack holds 127.0.0.1 or an address of its own, never the one ours
# claimed, while a program that claims nothing can bind any address; off Linux ours exits with
# "address already in use". So the address is read from our own server's log once it says it is
# ready, and the wait ends the moment our own process is gone.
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
      # A NATS server greets every connection it accepts with its INFO line; curl's telnet
      # scheme reads that greeting, then waits out its own --max-time, so only the text proves
      # the port answers.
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

# No listener creates a bucket it copies: this run's own server is given them before
# the listener starts on it.
printf 'provisioning NATS with the buckets a listener copies\n'
"$fixturebuckets_binary" -url "$nats_url"

# start_listener LOG starts the listener, its log in LOG, and sets listener_pid to it. The verdict
# App is 2. The CI scenarios below explicitly use App 1 and keep the original run-attempt ordering;
# the webhook captures themselves remain unchanged.
start_listener() {
  PORT="${E2E_PORT:-0}" \
    ENVOY_MACHINE_ID=e2e-local \
    NATS_URLS="$nats_url" \
    ENVOY_WEBHOOKS=github \
    ENVOY_GITHUB_WEBHOOK_SECRET="$webhook_secret" \
    ENVOY_VERDICT_APP_ID=2 \
    ENVOY_CI_DEBOUNCE=250ms \
    ENVOY_CI_AGGREGATE_CHECKS=example-org/example-repo=build \
    ENVOY_CONSUMER_NAMES="$consumer_names" \
    "$listener_binary" >"$1" 2>&1 &
  listener_pid=$!
}

# make_session_bucket makes, in the fresh naming mode, the selection bucket the listener refuses
# every session-consumer call without, as the operator's create-bucket makes it
# (createSessionBucket, scripts/e2e/lib/nats-stream.ts): it waits for ENVOY_NOTIFICATIONS to exist,
# reads where the stream starts, and only then makes the bucket and its sentinel. On a failure it
# prints LOG, the log of the listener that was to create the stream.
make_session_bucket() {
  local sentinel
  sentinel="$(
    cd "$repo_root/scripts"
    exec env E2E_NATS_URL="$nats_url" bun -e '
      import { connect } from "nats";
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

# The fresh naming mode: the stream exists before the bucket, as it does wherever an operator runs
# create-bucket, so the listener starts once to create ENVOY_NOTIFICATIONS, the bucket is made from
# that stream, and the listener is stopped and started again: the order a deployment meets, a
# fresh-mode listener started once the operator has made the bucket. The second start is the one
# the run serves on and asserts. No session registers before it.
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

# wait_for_listener returns once the listener this script started logs the address it is bound to,
# and sets listener_url from it; it fails the moment that process is gone, as it is when E2E_PORT
# is already in use.
wait_for_listener() {
  local deadline=$((SECONDS + 30))
  local addr
  while ((SECONDS < deadline)); do
    addr="$(jq -Rnr '[inputs | fromjson? | select(.msg == "envoy-listener listening") | .addr][0] // empty' "$listener_log_file")"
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

# Stored wakes, before any other send can change the starting subjects or counter. Like
# wait_for_acks_settled, this helper opens its own NATS connection and asks JetStream directly.
# The core capture below misses listener_ready and sees duplicate publishes the stream drops,
# so neither it nor listener log counts can prove these five steps.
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
    import { connect, StringCodec } from "nats";

    const baseURL = process.env.E2E_LISTENER_URL;
    const streamFile = process.env.E2E_WAKE_STREAM_FILE;
    const httpFile = process.env.E2E_WAKE_HTTP_FILE;
    const shared = "notifications.legion.wake";
    const project = "notifications.legion.acme.wake";
    const role = "legion-acme-acme-1-reviewer";
    const knownProjectSession = "ses_e2e_wake_acme";
    const unknownProjectSession = "ses_e2e_wake_unknown";
    const codec = StringCodec();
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
      const reply = await connection.request(subject, codec.encode(JSON.stringify(body)), {
        timeout: Math.min(2000, remaining),
      });
      const answer = JSON.parse(codec.decode(reply.data));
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

# The session: a NATS consumer stand-in, which is what every shipped plugin is. The listener opens
# no connection to a session at all, so the session takes each stored message of its agent subject
# and its followed topics as a relay frame of its own durable consumer, on the deliver subject
# (bus.DeliverSubjectPrefix; packages/envoy-client/src/consumer-delivery.ts and
# packages/envoy/loadtest/relay.go are the two clients this follows). Each frame is answered
# `received` at once, its data — the stored envelope — is appended to the frames file, and it is
# answered `done`, which is what acks the message and moves the resume point. That point — the
# frame's stream id and its stream sequence — is written to the cursor file, as a plugin writes it
# to its persisted snapshot, so a registration this script sends after the session's consumer is
# gone resumes where this one stopped.
#
# The stand-in holds that NATS connection, and nothing else: no session answers a receipt for a
# role forward any more, so neither it nor the capture subscriber below replies to one.
#
# start_session_standin starts one stand-in for standin_session_id, waits until it holds that
# subscription, and sets standin_pid to the process it started. The run starts two of them: its
# own session, and the no-cursor window's below, each with an offers file, a frames file and a
# cursor file of its own, so neither session's offers or frames are ever counted as the other's.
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
      import { connect, StringCodec } from "nats";

      const url = process.env.E2E_NATS_URL;
      const output = process.env.E2E_SESSION_FRAMES_FILE;
      const offers = process.env.E2E_SESSION_OFFERS_FILE;
      const cursorFile = process.env.E2E_SESSION_CURSOR_FILE;
      const sessionID = process.env.E2E_SESSION_ID;
      if ([url, output, offers, cursorFile, sessionID].some((value) => value === undefined)) {
        throw new Error("session stand-in configuration is invalid");
      }
      const codec = StringCodec();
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
          if (message.reply) message.respond(codec.encode("done"));
          continue;
        }
        if (!message.reply) throw new Error("a relay frame carries no reply subject");
        for (const header of headers) {
          if (!message.headers?.get(header)) throw new Error(`a relay frame carries no ${header} header`);
        }
        message.respond(codec.encode("received"));
        const point = {
          stream_id: message.headers.get("Envoy-Stream-Id"),
          seq: Number(message.headers.get("Envoy-Stream-Seq")),
        };
        appendFileSync(offers, `${JSON.stringify(point)}\n`);
        const highest = written.get(point.stream_id);
        if (highest === undefined || point.seq > highest) {
          appendFileSync(output, `${codec.decode(message.data)}\n`);
          written.set(point.stream_id, point.seq);
        }
        // E2E_SESSION_ACK_DELAY_MS holds the answer that moves the consumer ack floor, so a run
        // can put the floor behind what the session has written and drive the repeat above on
        // purpose; 0, the default, answers at once as a session does.
        if (ackDelayMs > 0) await Bun.sleep(ackDelayMs);
        message.respond(codec.encode("done"));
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
    import { connect, StringCodec } from "nats";

    const url = process.env.E2E_NATS_URL;
    const output = process.env.E2E_ENVELOPES_FILE;
    const resumeOutput = process.env.E2E_RESUME_RECORDS_FILE;
    if ([url, output, resumeOutput].some((value) => value === undefined)) throw new Error("capture configuration is invalid");
    const resumePrefix = "notifications.envoy.resume.";
    const codec = StringCodec();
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
        if (subject.startsWith(resumePrefix)) appendFileSync(resumeOutput, `${subject} ${codec.decode(message.data)}\n`);
        continue;
      }
      appendFileSync(output, `${codec.decode(message.data)}\n`);
    }
  ' >"$subscriber_ready_fifo" 2>"$subscriber_log_file"
) &
subscriber_pid=$!

if ! IFS= read -r -t 5 subscriber_ready <"$subscriber_ready_fifo" || [[ "$subscriber_ready" != "ready" ]]; then
  printf 'ERR: NATS capture subscriber did not become ready.\n' >&2
  cat "$subscriber_log_file" >&2
  exit 3
fi

# Every registration below asks for the session's own consumer, as a plugin does: a registration
# that asks for none is refused 409 not_requested, and nothing at all is written for it
# (dispatch://INFRA-771). None of them names a port, since one above 0 is refused below. The epoch
# is the random string a plugin mints for one NATS connection, and one run of this script is one
# such connection, so both registrations send the same one: the second is the first session's
# heartbeat, not another connection's.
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

# The run's negative control. This listener opens no connection to a session, so a registration
# naming a port is refused by name rather than stored: were it accepted, a session could still ask
# to be pushed to and then wait forever, and every consumer assertion below would prove nothing
# about what such a session receives.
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

# The same session's heartbeat, naming one more topic: a repository the stream holds no event of.
# The answer is read for that repository's wiring warning, which is what this step exists for. It
# carries everything the registration above did -- its directory, title, driving flag and consumer
# request -- because each registration's own body is the whole of the
# session entry it writes (sessionEntryFromSubscribe), and the assertions below read that entry.
# The relay subject the answer names is the one the stand-in above already holds, and every
# assertion below reads the frames it took there, this run's capture of the bus, or the listener's
# log.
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

# Each deterministic scenario starts with an authoritative recorded body. The overrides below
# choose only the repository, routing edge and run attempts the assertions exercise; no generated
# scenario is described as a captured delivery.
github_scenario() {
  local scenario=$1
  local capture filter
  local base='def repository: {name:"example-repo",full_name:"example-org/example-repo",owner:{login:"example-org"}};
    .repository = repository | .sender = {login:"octocat",type:"User"} | '
  case "$scenario" in
  issue-comment-created|issue-comment-edited|issue-comment-pr-created)
    capture=issue_comment-created
    filter='.issue.number=7 | .issue.title="Acceptance issue" |
      .issue.html_url="https://example.invalid/example-org/example-repo/issues/7" |
      del(.issue.pull_request) | .comment.user.login="octocat" |
      .comment.body="Please verify the local acceptance driver." |
      .comment.html_url="https://example.invalid/example-org/example-repo/issues/7#issuecomment-1"'
    if [[ "$scenario" == issue-comment-edited ]]; then
      capture=issue_comment-edited
      filter+=' | .comment.body="Please verify the completed local acceptance driver."'
    elif [[ "$scenario" == issue-comment-pr-created ]]; then
      filter+=' | .issue.number=42 | .issue.title="Add local acceptance driver" |
        .issue.html_url="https://example.invalid/example-org/example-repo/pull/42" |
        .issue.pull_request={url:"https://example.invalid/example-org/example-repo/pulls/42"} |
        .comment.body="Please review the pull request." |
        .comment.html_url="https://example.invalid/example-org/example-repo/pull/42#issuecomment-42"'
    fi
    ;;
  pull-request-opened|pull-request-synchronize|pull-request-closed-merged)
    capture=pull_request-opened
    filter='.number=42 | .pull_request |= (.number=42 | .title="Add local acceptance driver" |
      .body="Exercise the listener with public fixture data." |
      .html_url="https://example.invalid/example-org/example-repo/pull/42" |
      .user.login="octocat" | .head={sha:("1"*40),ref:"acceptance-driver",repo:{full_name:"example-org/example-repo"}} |
      .base={ref:"main"} | .state="open" | .draft=false | .merged=false |
      .updated_at="2026-09-07T03:00:00Z" | .merge_commit_sha="" | .merged_at=null | .merged_by=null | del(.stack))'
    if [[ "$scenario" == pull-request-synchronize ]]; then
      capture=pull_request-synchronize
      filter+=' | .before=("1"*40) | .after=("2"*40) |
        .pull_request.head.sha=("2"*40) | .pull_request.body="Exercise the listener with a new head." |
        .pull_request.updated_at="2026-09-07T03:05:00Z"'
    elif [[ "$scenario" == pull-request-closed-merged ]]; then
      capture=pull_request-closed
      filter+=' | .pull_request.head.sha=("2"*40) | .pull_request.state="closed" |
        .pull_request.body="Exercise the listener with a merged close." | .pull_request.merged=true |
        .pull_request.merge_commit_sha=("3"*40) | .pull_request.merged_by={login:"octocat"} |
        .pull_request.updated_at="2026-09-07T03:10:00Z"'
    fi
    ;;
  check-suite-first|check-suite-second)
    capture=check_suite-completed
    filter='.check_suite |= (.id=1001 | .status="completed" | .conclusion="success" |
      .head_sha=("1"*40) | .app={id:1} | .pull_requests=[{number:42}] | del(.updated_at))'
    if [[ "$scenario" == check-suite-second ]]; then
      filter+=' | .check_suite.id=1002 | .check_suite.head_sha=("2"*40)'
    fi
    ;;
  check-run-first|check-run-second|check-run-cancelled|check-run-superseding)
    capture=check_run-completed
    filter='.check_run |= (.id=2001 | .check_suite={id:1001} | .name="build" |
      .status="completed" | .conclusion="success" | .head_sha=("1"*40) | .app={id:1} |
      .pull_requests=[{number:42}] | .started_at="2026-09-07T03:10:00Z" |
      .completed_at="2026-09-07T03:12:00Z" |
      .html_url="https://example.invalid/example-org/example-repo/runs/2001")'
    case "$scenario" in
    check-run-second)
      filter+=' | .check_run |= (.id=2002 | .check_suite.id=1002 | .head_sha=("2"*40) |
        .started_at="2026-09-07T03:15:00Z" | .completed_at="2026-09-07T03:17:00Z" |
        .html_url="https://example.invalid/example-org/example-repo/runs/2002")' ;;
    check-run-cancelled)
      filter+=' | .check_run |= (.id=2005 | .check_suite.id=1002 | .head_sha=("2"*40) |
        .name="integration" | .conclusion="cancelled" | .started_at="2026-09-07T03:14:00Z" |
        .completed_at="2026-09-07T03:16:00Z" | .html_url="https://example.invalid/example-org/example-repo/runs/2005")' ;;
    check-run-superseding)
      filter+=' | .check_run |= (.id=2004 | .check_suite.id=1002 | .head_sha=("2"*40) |
        .conclusion="failure" | .started_at="2026-09-07T03:14:30Z" |
        .completed_at="2026-09-07T03:15:00Z" | .html_url="https://example.invalid/example-org/example-repo/runs/2004")' ;;
    esac
    ;;
  workflow-run-with-pr|workflow-run-without-pr)
    capture=workflow_run-completed
    filter='.workflow_run |= (.id=3002 | .name="CI" | .path=".github/workflows/ci.yml" |
      .head_branch="main" | .head_sha=("4"*40) | .status="completed" | .conclusion="success" |
      .run_attempt=1 | .pull_requests=[] |
      .html_url="https://example.invalid/example-org/example-repo/actions/runs/3002" |
      del(.event,.head_repository,.run_started_at,.updated_at))'
    if [[ "$scenario" == workflow-run-with-pr ]]; then
      filter+=' | .workflow_run |= (.id=3001 | .head_branch="acceptance-driver" |
        .head_sha=("2"*40) | .pull_requests=[{number:42}] |
        .html_url="https://example.invalid/example-org/example-repo/actions/runs/3001")'
    fi
    ;;
  e2e-workflow-run-default-branch-schedule|e2e-workflow-run-default-branch-push|e2e-workflow-run-other-branch-dispatch)
    capture=workflow_run-completed
    filter='.repository.default_branch="main" |
      .workflow_run |= (.id=46014564776 | .name="E2E proofs" | .path=".github/workflows/e2e.yaml" |
      .event="schedule" | .head_branch="main" | .head_sha="e3cb409d2ae4c463022653a8612b80a9a029100e" |
      .status="completed" | .conclusion="failure" | .run_attempt=1 | .pull_requests=[] |
      .run_started_at="2026-11-27T14:17:20Z" | .updated_at="2026-11-27T14:40:41Z" |
      .html_url="https://github.com/example-org/example-repo/actions/runs/46014564776" |
      .head_repository={full_name:"example-org/example-repo"})'
    if [[ "$scenario" == e2e-workflow-run-default-branch-push ]]; then
      filter+=' | .workflow_run |= (.id=46040978654 | .name="Release Envoy Listener" |
        .path=".github/workflows/release-envoy-listener.yaml" | .event="push" |
        .head_sha="b45ed05c4f8599f408bb67f225778922c4c64e33" | .conclusion="cancelled" |
        .run_started_at="2026-11-27T17:19:57Z" | .updated_at="2026-11-27T17:28:57Z" |
        .html_url="https://github.com/example-org/example-repo/actions/runs/46040978654")'
    elif [[ "$scenario" == e2e-workflow-run-other-branch-dispatch ]]; then
      filter+=' | .workflow_run |= (.id=45906624721 | .name="Dispatch browser nightly" |
        .path=".github/workflows/dispatch-browser-nightly.yaml" | .event="workflow_dispatch" |
        .head_branch="acme-1-browser-shards" | .head_sha="d03572cc3f9e5e8a4c5236bf89307f129904bb74" |
        .conclusion="cancelled" | .run_started_at="2026-11-26T22:43:53Z" | .updated_at="2026-11-26T22:44:21Z" |
        .html_url="https://github.com/example-org/example-repo/actions/runs/45906624721")'
    fi
    ;;
  check-run-actions-job-without-pr|check-run-actions-job-merge-queue)
    capture=check_run-completed
    filter='.repository.default_branch="main" | .sender={login:"github-actions[bot]",type:"Bot"} |
      .check_run |= (.id=3101 | .name="deploy / production" | .head_sha=("4"*40) |
      .status="completed" | .conclusion="success" | .started_at="2026-09-07T03:20:00Z" |
      .completed_at="2026-09-07T03:24:00Z" | .check_suite={id:1003,head_branch:"main",head_sha:("4"*40)} |
      .app={id:15368,slug:"github-actions"} | .pull_requests=[] |
      .html_url="https://github.com/example-org/example-repo/actions/runs/3002/job/3101" | .details_url=.html_url)'
    if [[ "$scenario" == check-run-actions-job-merge-queue ]]; then
      filter+=' | .check_run |= (.id=3102 | .head_sha=("6"*40) | .started_at="2026-09-07T03:25:00Z" |
        .completed_at="2026-09-07T03:27:00Z" |
        .check_suite={id:1004,head_branch:("gh-readonly-queue/main/pr-42-"+("6"*40)),head_sha:("6"*40)} |
        .html_url="https://github.com/example-org/example-repo/actions/runs/3003/job/3102" | .details_url=.html_url)'
    fi
    ;;
  push)
    capture=push
    filter='.ref="refs/heads/main" | .deleted=false | .before=("4"*40) | .after=("5"*40) |
      .compare="https://example.invalid/example-org/example-repo/compare/4444444...5555555" |
      .head_commit={message:"Exercise the local acceptance driver"} | .pusher={name:"octocat"} |
      .commits=[{id:("5"*40),added:["docs/acceptance.md"],removed:[],modified:["README.md"]}]'
    ;;
  *)
    printf 'ERR: no recorded-body scenario %s.\n' "$scenario" >&2
    return 1
    ;;
  esac
  jq "${base}${filter}" "${fixture_dir}/recorded/${capture}.json"
}

post_github() {
  local event=$1
  local scenario=$2
  local fixture="${out_dir}/scenario-${scenario}.json"
  github_scenario "$scenario" >"$fixture"
  local delivery="e2e-${event}-${scenario}"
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

# wait_for_consumer_frame_count returns once a session has taken at least expected frames of its
# consumer: one line of its frames file per frame it took. The stand-in writes that line when the
# frame arrives and answers done after it, so this wait says the frames reached the session and
# says nothing about their acks; wait_for_acks_settled below is what reads those.
# The file is the run's own session's unless one is named, as the no-cursor window below names its
# own. The budget is 20 seconds and, under E2E_SESSION_ACK_DELAY_MS, one delay per frame on top: a
# run that holds each answer back to drive the repeat above the recorded floor (the stand-in)
# takes that long to reach the same count, and a budget that did not carry it would fail the run
# on its own injection.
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

# wait_for_acks_settled returns once the server says a session consumer has nothing left to ack
# and its ack floor covers the last frame the transport offered the session. That is what the
# no-delay case of this run needs before it deletes a consumer, for the reason this file's header
# gives; under E2E_SESSION_ACK_DELAY_MS it returns at once, since there the delete is meant to
# land before the ack. Every caller calls it the same way and reads nothing back: it prints the
# line that says what the session acked, and ends the run by name when the acks never settle, so
# no caller carries a branch of its own.
#
# What proves settlement is the consumer's own num_ack_pending standing at 0: while a frame it
# delivered is unacked that count is 1 or more, whatever this wait was told to expect, so the
# refusal below holds even against a target set too low. The target is the second check, and it
# is the highest sequence of the session's offers file, which the stand-in writes as each frame
# arrives and so before the frames wait that precedes this call returns; the cursor file is not
# read here, since the stand-in writes that one after it answers done, which is the very event
# this waits for. An offers file this cannot read a sequence from ends the run by name, since the
# target would otherwise be a number this wait invented (review round 34).
#
# The observable is the consumer own state, read with a JetStream CONSUMER.INFO request over the
# NATS connection this helper opens ($JS.API.CONSUMER.INFO.<stream>.<consumer>), which is the
# request a monitoring endpoint answers from as well. It is read this way rather than from a
# monitor port because it needs no second listening socket, no flag of natsd and no parse of a log
# line for a port: the rig already speaks this protocol, and the answer is the consumer record
# itself. A request that fails to answer is asked again - a timeout, a server that answers
# nothing, a connection that drops - so a slow or lost answer under load costs a retry rather than
# the run; an answer the server did send and this cannot use ends the wait at once instead, a
# JetStream error such as "consumer not found" and a reply that is no JSON alike, since asking
# again would meet the same answer. The deadline is read after the connection is made and a
# request already under way runs its own 2 s out, with a 100 ms pause behind it, so a wait that
# runs out ends about 17 seconds after it starts, by name rather than by hanging.
#
# The consumer is the session's fixed name, s-<session id>, or in the fresh naming mode the current
# its selection record names (readCurrent), read once before the first request: nothing between
# the frames this waits on and this wait registers the session again. A record that names no
# current ends the wait at once, as an answer that cannot change.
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
      import { connect, StringCodec } from "nats";
      import { readCurrent } from "./e2e/lib/nats-stream.ts";

      const url = process.env.E2E_NATS_URL;
      const sessionID = process.env.E2E_SESSION_ID;
      // The target this reads is the one the shell refused anything but a plain sequence for,
      // naming the file it came from, so there is no second rule for it here.
      const target = Number(process.env.E2E_TARGET_SEQ);
      const codec = StringCodec();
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
          reply = await connection.request(subject, codec.encode(""), { timeout: 2000 });
        } catch (error) {
          // A request that did not answer is asked again inside this same bound; an answer the
          // server did send and this cannot use ends the wait below, at once.
          last = `the consumer info request failed: ${String(error)}`;
          await Bun.sleep(100);
          continue;
        }
        const answer = JSON.parse(codec.decode(reply.data));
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

# The two spellings of "no reply wanted", sent one after the other to the session already
# registered above. The envelope's expects_reply is the JSON literal false; a plugin build older
# than that change writes the string "none" for the same thing and cannot parse the literal back.
# Nothing else in this repository proves the three claims that split apart against a real
# listener, a real bus and the renderer a session reads: the listener answers each sender in the
# dialect it spoke, it puts one vocabulary on the bus whichever arrived, and a session is shown
# one spelling.
printf 'posting the two spellings of a message that wants no reply\n'
no_reply_false_message="No-reply direct message written false."
no_reply_false_body="$(jq -nc \
  --arg session_id "$session_id" \
  --arg message "$no_reply_false_message" \
  '{source:"agent",source_session:"octocat",target_session:$session_id,message:$message,expects_reply:false}')"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$no_reply_false_body" >"$no_reply_false_response_file"
# jq's == tells the literal false from the string "false", so this fails on an answer that quotes
# it as surely as on one that writes the old word back to a sender that never used it.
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
# The older sender gets its own word back. Its envelope schema holds the three-word enum and
# refuses the literal, so an answer written false is one it cannot parse: its send would be
# reported unconfirmed and sent again, and its publish would throw.
jq -e --arg message "$no_reply_none_message" \
  '.payload_summary == $message and .expects_reply == "none"' \
  "$no_reply_none_response_file" >/dev/null || {
  printf 'ERR: a send writing the old expects_reply "none" was not answered that same word.\n' >&2
  cat "$no_reply_none_response_file" >&2
  exit 1
}

# A send to a session id nothing registered. The store holds no key for it, so the listener refuses
# the send by name instead of publishing into a topic no one reads: the sender is told which
# session is gone, and can route around that pane. `curl -fsS` cannot assert a refusal (it prints
# no body and exits non-zero), so this takes the status from -w as the unheld-role publish above does.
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

# Why this step reads the listener's own log, which nothing in this script read before: a refused
# send publishes nothing at all, so no envelope, no stream entry and no "listener received" line
# will ever name it, and this record is the only server-side trace it leaves. The issue exists
# because that trace did not: a send never attempted, one lost on the way and one refused by name
# all left the same silence in the log.
count_listener_records() {
  local selector=$1
  # The records are JSON lines, but the log also carries the Go standard logger's plain lines
  # ("2026/10/25 03:19:15 github sender login=..."), and jq's fromjson reads the leading 2026 of
  # one of those as a number rather than refusing it. Keeping only the objects drops both shapes
  # of non-record line instead of failing the whole read over them.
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

# Each record is written after its response is sent, so the assertion can reach the log a moment
# before the line lands: wait for the first match rather than racing it, and fail on anything but
# exactly one, a second line being as wrong as none.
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

# The one question a caller holding a session id asks before it addresses that session: is this
# session live? The per-session registry read answers with the row GET /v1/sessions would carry,
# and an id that never registered is refused with the exact reason Dispatch classifies on.
# dispatch://INFRA-392 gives that refusal the state it was decided on beside the kept "no live
# session <id>" prefix (listenerwire.NoLiveSessionRefusal), and a last_seen only when the
# listener still remembers a registration: an id nothing ever registered is "gone" with none, so
# the whole body is the error and that state.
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

# The kept lane. A role message no live session holds is not lost and the sender is not left to
# queue it: the listener keeps the message and hands it to the next session that holds the role
# live within the hour. Both windows a give-up reaches are proved here, each on a role of its own:
# (i) nobody holds the role, where the session stand-in then claims the role and must be handed
# the kept message exactly once, carrying kept_at, the time the listener took it in; and (ii) a
# holder whose registration is gone, its claim lapsed and still standing, where the same session
# registers and claims the role again and must be handed the message kept while it was gone
# exactly once, the same way.

# count_session_frames reports how many frames of its own consumer the session took that carry
# event_id. The drain forwards a kept copy to the holder's agent subject, which the stream stores
# and the session's consumer delivers, so this counts the session's own deliveries of one message,
# which is what exactly once is about: the bus holds two copies of a kept message — the one on the
# kept lane and the forward the drain made of it — and only the second reaches the session.
count_session_frames() {
  local event_id=$1
  jq -rs --arg event_id "$event_id" \
    '[.[] | select(.event_id == $event_id)] | length' \
    "$session_frames_file"
}

# count_kept_forwards reports how many captured frames are the drain's forward of event_id: the
# copy handed to the role's new holder carries kept_at, the time the stream stored the kept copy,
# under the role arbiter's forward dedupe key, while the copy on the kept lane itself carries no
# kept_at and keeps the key the publish gave it.
count_kept_forwards() {
  local event_id=$1
  jq -rs --arg event_id "$event_id" \
    '[.[] | select(.event_id == $event_id and .kept_at != null and ((.dedupe_key // "") | startswith("envoy.role.forward.")))] | length' \
    "$envelopes_file"
}

# wait_for_kept_delivery proves one window of the kept lane: the message the kept answer named
# reaches the session that has just claimed the role, exactly once and carrying kept_at. The
# capture of the forward and the session's own frame are written by two processes of their own, so
# this waits for both to arrive rather than racing either, and then fails on any count but one — a
# control notice delivered twice is as wrong as one never delivered.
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

# wait_for_unregistered returns once the listener reports a session's registration gone, into
# response_file; both default to the run's own session and the lapsed window's evidence file, and
# the no-cursor window below names its own.
# The registry read and the publish route's first resolution of a role's holder read a session the
# same way (liveSessionEntry, through a cache the delete evicts), so this is the point from which
# a claim that names that session is a lapsed one rather than a live holder, and the point from
# which a clean stop has taken the session's consumer with its record.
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

# Window (i): nobody holds the role. The publish is answered 202 with the envelope the listener
# kept, kept true and kept_reason unclaimed, on the role topic it was sent to — not the 404 every
# sender needed a fallback of its own for. It names a sender session, which is where the listener
# sends the dead letter of a kept copy no session takes within its hour.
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

# A publish that names no sender session is not kept: a kept copy no session took within its hour
# would expire with no notice to anyone, so the listener refuses it at once with the 404 a keep
# false publish gets, its error saying why, and records it under its own outcome. The body is an
# exact object, so a field that appears or goes is seen here.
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

# The control for the kept window above, on the same route and the same unheld state: a sender
# that keeps its own queue asks for keep false and gets exactly today's refusal, and the listener
# stores nothing for the role. The Legion daemon's notice publisher sends this
# (packages/daemon/internal/notify/notify.go).
printf 'publishing to a role nobody holds, asking for nothing to be kept\n'
keep_false_role="e2e-unkept"
keep_false_status="$(curl -sS -o "$keep_false_role_response_file" -w '%{http_code}' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/publish" \
  -d "{\"topic\":\"notifications.role.${keep_false_role}\",\"message\":\"Unkept role delivery.\",\"keep\":false}")"
# The body carries claim_revision as well since sjawhar/legion#2610's conditional role claim:
# every 404 role answer reports the revision a lookup would, 0 for a role with no claim record
# at all. The assertion stays an exact object, so a field that appears or goes is seen here.
if [[ "$keep_false_status" != 404 ]] || ! jq -e --arg role "$keep_false_role" \
  '. == {error: ("no holder for role " + $role), reason: "unclaimed", claim_revision: 0}' \
  "$keep_false_role_response_file" >/dev/null; then
  printf 'ERR: a publish with keep false to a role nobody holds answered HTTP %s, not the 404 naming the role unclaimed.\n' \
    "$keep_false_status" >&2
  cat "$keep_false_role_response_file" >&2
  exit 1
fi
# Nothing was kept, so claiming the role hands the claimant nothing. The claim below is the same
# call the kept window is drained by; the assertion that nothing arrived is made after the
# consumer's own frame count has settled (wait_for_consumer_frame_count), so the drain this claim
# started has had its chance and no fixed sleep is needed here.
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${keep_false_role}\"}" >/dev/null

# A role a live session holds answers as it always did, beside the kept answers of the two windows,
# so no one of the three can be read for another: 200 naming the holder, and no kept field at all.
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

# Window (ii): a claim that lapsed. The session claims a role of its own, and then its
# registration is removed through the listener, rather than waiting out the window a claim takes
# to go stale. A registration and a role claim are separate records, and removing the first
# leaves the second naming a session nothing can reach: the role has a holder on paper and none
# to deliver to. That claim stands - no resolution of this build releases one, and the role-claim
# reaper is the one caller that ever does (dispatch://INFRA-392) - and the message is kept for the
# next session that holds the role live, as it is for a role nobody holds: the publish is answered
# 202 with kept_reason holder_lapsed, naming the holder and its state as the 404 the sender gets
# with keep false would, and the end of the copy's hour as kept_until.
printf 'publishing to a role whose holder has gone\n'
lapsed_role="e2e-escalation"
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/roles/set" \
  -d "{\"session_id\":\"${session_id}\",\"role\":\"${lapsed_role}\"}" >"$lapsed_role_claim_response_file"
jq -e --arg session_id "$session_id" '.session_id == $session_id' "$lapsed_role_claim_response_file" >/dev/null || {
  printf 'ERR: the session did not claim the role whose claim is about to lapse.\n' >&2
  exit 1
}
# Five frames were stored for this session before the window opens - the three direct messages and
# both reviewer-role forwards - and the cursor the relaunch below resumes from names the last of
# them, so the delete waits until every one has reached the session. The delete takes the session's
# consumer away with its record, so a frame still in flight to that consumer would otherwise move
# the cursor after the registration had read it.
#
# With no ack delay the delete must also follow those frames' acks, since the floor it records is
# the consumer ack floor; under the delay it must land before them. The wait below decides which
# of the two this run is and orders the delete itself (wait_for_acks_settled, above).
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
# The keep took nothing from the claim: the role's lookup still names the session as its lapsed
# holder, with its claim retained.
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

# The session registers again, with the registration it first made and its own resume point, and
# claims the role again: its own claim never left it, so the claim answers as the same session's.
# The first of those registrations makes the session live again, so it starts a handover of the kept
# lane of each role whose claim record it read for the session, this role's among them
# (runKeptRoleDrain), and the claim, which lands, starts one of its own (runTakenRoleDrain);
# whichever handover walks the lane first once the session is live again (one of those two, or the
# sweep's) hands the session the message kept while it was gone.
#
# The resume point is the cursor the stand-in keeps (session_cursor_file): the stream the frames
# it took came from, and the sequence of the last one it answered done. A real session sends the
# same two fields from its plugin's ledger on every registration. They matter here because the
# delete above removed the session's consumer with its record: this registration creates a new
# one, which the listener starts at seq + 1 when resume names the stream it still relays
# (sessionDelivery.consumerFor). Without the resume - or with one naming another stream, which is
# no position at all - the new consumer starts at the floor the delete recorded on the session's
# resume lane (bus.SessionResumeSubject), and at the first message the stream holds on the
# session's agent subject only when no record stands. Either way a relaunched session reads none
# of the three direct messages or the two role forwards a second time, and neither does this one.
[[ -s "$session_cursor_file" ]] || {
  printf 'ERR: the session took frames but left no resume point in %s, so its relaunch has no cursor to send.\n' \
    "$session_cursor_file" >&2
  exit 1
}
relaunch_subscribe_body="$(jq -c --slurpfile resume "$session_cursor_file" \
  '.delivery.resume = $resume[0]' <<<"$subscribe_body")"
readonly relaunch_subscribe_body
# First with no resume point of its own, which is what a session whose plugin kept no ledger
# sends: the consumer it is given starts at the floor the delete recorded, read below.
curl -fsS -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/interests/subscribe" -d "$subscribe_body" >"$resubscribe_response_file"
# Then with the cursor, as a relaunched session sends it. The answer names the stream the
# listener relays: a resume naming another one is given no position, so a mismatch here is the
# replay the counts below would otherwise report as a routing fault.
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

# The deregistration above deleted the session's consumer, and before deleting it the listener
# recorded where that consumer stopped on a lane of its own (notifications.envoy.resume.<session
# id>, bus.SessionResumeSubject): one record, carrying a floor and the stream's identity, and no
# envelope, which is why the capture keeps it out of the envelopes. The registration just made
# carries no resume point of its own, so the consumer it created starts at that floor plus one -
# which is what keeps a session that comes back from losing what the stream still holds for it.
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

post_github issue_comment issue-comment-created
post_github issue_comment issue-comment-edited
post_github issue_comment issue-comment-pr-created
post_github pull_request pull-request-opened
post_github check_suite check-suite-first
post_github check_run check-run-first
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 1

post_github pull_request pull-request-synchronize
post_github check_suite check-suite-second
post_github check_run check-run-second
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 2

post_github check_run check-run-cancelled
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 3

# The pass-6 trace. Before: build 2002 completed 03:17 (the head's latest
# completion) and integration 2005 cancelled 03:16 (the head's highest run id).
# A newer build attempt 2004 completed at 03:15 — created after 2002 yet
# finished earlier — supersedes 2002: the attempt set advances while both the
# head's highest run id (2005) and its latest completion (03:17 -> 03:16) do
# not rise. A consumer ordering by the set accepts it; one ordering by scalar
# maxima would drop it forever.
post_github check_run check-run-superseding
wait_for_topic_count "notifications.github.example-org.example-repo.pr.42.checks" 4

post_github pull_request pull-request-closed-merged
post_github workflow_run workflow-run-with-pr
post_github workflow_run workflow-run-without-pr
# Three scenarios: schedule and push on the default branch, and workflow_dispatch on another.
post_github workflow_run e2e-workflow-run-default-branch-schedule
post_github workflow_run e2e-workflow-run-default-branch-push
post_github workflow_run e2e-workflow-run-other-branch-dispatch
post_github check_run check-run-actions-job-without-pr
post_github check_run check-run-actions-job-merge-queue
post_github push push
# Twenty-four frames: the five before window (ii) (three direct messages, two reviewer-role
# forwards), the escalation role's kept copy its claim was handed after the relaunch, and the
# eighteen GitHub frames the tally below names - one for each of sixteen deliveries, and one more
# for each of the two default-branch runs, whose default-branch copy is a message of its own.
wait_for_consumer_frame_count 24

# The keep-false control, read now the consumer's frame count has settled: its claim went in
# before the lapsed window, so a drain of the unkept role would have run by now. The session was
# handed nothing for it, and the bus holds no copy of it either.
if grep -q 'Unkept role delivery.' "$session_frames_file"; then
  printf 'ERR: a message published with keep false reached the role claimant; nothing should have been kept.\n' >&2
  exit 1
fi
if jq -e 'select(.payload_summary == "Unkept role delivery.")' "$envelopes_file" >/dev/null 2>&1; then
  printf 'ERR: a message published with keep false is on the bus; the listener stored nothing for it.\n' >&2
  exit 1
fi
printf 'keep-false control: the unheld role answered 404, nothing was stored and its claimant was handed nothing\n'

# What the session itself took, which is the whole point of a consumer: every message the stream
# stored of a GitHub delivery, the three direct messages and the three role forwards reached it as
# frames of its own consumer, each exactly once, with no connection opened to it from anywhere. A
# default-branch run's copy is a stored message of its own (below). Two of the role forwards are the
# reviewer role's - the copy kept while nobody held it and the publish its live holder took - and
# one is the escalation role's: the copy kept while its holder's claim stood with the holder gone,
# handed to that session when it claimed the role again. The unkept role has no frame, since its
# own publish asked for nothing to be kept.
printf 'consumer frames by topic:\n'
jq -r '.topic' "$session_frames_file" | sort | uniq -c
# The two no-reply sends are checked on the bus here rather than at the session's card: whichever
# spelling a sender wrote, the envelope the stream carries holds the one vocabulary, the literal
# false. An answer written "none" is the listener's alone and never leaves it.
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
  and (map(select(.topic | startswith("notifications.github.example-org.example-repo."))) | length) == 18
' "$session_frames_file" >/dev/null || {
  printf 'ERR: the session did not take its GitHub deliveries, its three direct messages carrying one expects_reply vocabulary, its two reviewer-role forwards and the one copy kept for the lapsed role from its consumer, with nothing for the unkept one.\n' >&2
  exit 1
}

# A run of the default branch, of the repository's own head, is stored twice: its default-branch
# copy, on a topic that names the run's event, and then its workflow envelope, under one event id
# and one dedupe key. The session's consumer relays each message the stream stores, so the session
# took both, the copy first; a real client writes the second as one it holds already, since its
# ledger keys by event id and dedupe key (alreadyWritten in
# packages/envoy-client/src/consumer-delivery.ts), which this stand-in does not. A run on another
# branch is stored, and taken, once, on its workflow topic.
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

# What the transport offered this session, read on the offers file as this file's header says.
# The session's consumer was deleted and created again twice in this run - the deregistration
# above, then the registration carrying no resume and the one carrying its cursor - so every
# repeat the recorded floor and that cursor are meant to prevent would show here.
#
# Which case this run is, and why the two counts differ under the delay alone, is this file's
# header.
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

(
  cd "$repo_root/packages/envoy-client"
  E2E_ENVELOPES_FILE="$envelopes_file" E2E_RENDERED_TS_FILE="$rendered_ts_file" \
    E2E_SESSION_ID="$session_id" bun -e '
      import { readFileSync, writeFileSync } from "node:fs";
      import { renderInbound } from "@legion/envoy-client/delivery";

      const envelopesFile = process.env.E2E_ENVELOPES_FILE;
      const renderedTSFile = process.env.E2E_RENDERED_TS_FILE;
      const sessionID = process.env.E2E_SESSION_ID;
      if ([envelopesFile, renderedTSFile, sessionID].some((value) => value === undefined)) {
        throw new Error("renderer configuration is invalid");
      }
      const envelopes = readFileSync(envelopesFile, "utf8").trim().split("\n").filter(Boolean);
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

# The no-cursor window, beside the relaunch above and after every assertion above has been made:
# what a clean stop plus a registration carrying no resume point comes to. It runs on a session of
# its own, which follows no topic of its own, so nothing it registers, is sent or takes is part
# of a count this run pins for ses_e2e_local.
#
# A clean stop deletes the session's consumer with the record it belongs to (sessionDelivery
# .deleteConsumer, on the DELETE /v1/sessions route), and that one call records the consumer's ack
# floor on the session's own resume lane before the delete takes it and answers the floor it wrote
# (bus.SessionConsumers.Delete, recordResumeFloorAt, bus.SessionResumeSubject). So the
# registration that follows, which sends no resume of its own, is given a new consumer starting at
# the sequence after that floor: the session is handed nothing it had acked, and everything it had
# not.
#
# The assertions below read the recorded floor, require the new consumer's start to be floor+1,
# require the floor itself to stand where this run's own acks put it, and read what the transport
# offered. Which case each run asserts, and why, is this file's header.
#
# What the session had NOT taken is not lost by that start: the floor is the old consumer's ack
# floor, so everything stored above it is still delivered when the session comes back. The live
# delivery proof drives that half (scripts/e2e/envoy-session-delivery.sh, window g,
# dispatch://INFRA-2365): a cleanly stopped session takes, once, on its return, everything the
# stream held for it while it was down.
#
# A session whose client keeps a ledger sends a cursor instead - ConsumerDeliverySnapshotSchema in
# packages/envoy-client/src/consumer-delivery.ts, whose resumePoint() produces the cursor the
# relaunch above sends. The stand-in here writes that same point to a cursor file of its own and
# this window sends none of it, so its two registrations differ from a relaunch that continues in
# the one field a ledger fills: delivery.resume.
printf 'opening the no-cursor window on %s\n' "$nocursor_session_id"
start_session_standin "$nocursor_session_id" "$nocursor_frames_file" "$nocursor_cursor_file" \
  "$nocursor_ready_fifo" "$nocursor_session_log_file" "$nocursor_offers_file"
nocursor_session_pid=$standin_pid

# The window's own epoch: a plugin mints one per NATS connection, and the stand-in above holds a
# connection of its own. The body is built once and sent twice, so the registration after the
# clean stop differs from the one before it in nothing at all.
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

# The clean stop, which is how most sessions end: the registration goes, and the session's
# consumer, whose ack floor the listener records on the session's resume lane before it deletes
# it (bus.SessionResumeSubject), goes with it.
#
# The settle wait is what orders the stop against the ack this window reads, rather than the stop
# happening to win a race it never waited out (review round 33).
wait_for_acks_settled "$nocursor_session_id" "$nocursor_offers_file" "the clean stop of the no-cursor window"
curl -fsS -X DELETE "${listener_url}/v1/sessions/${nocursor_session_id}" >/dev/null
wait_for_unregistered "$nocursor_session_id" "$nocursor_registry_response_file"
printf 'no-cursor window: the clean stop removed the registration of %s\n' "$nocursor_session_id"

# The relaunch sends that same body again, which carries no delivery.resume: this session kept no
# ledger to take one from. The consumer it is given starts at the sequence after the floor the
# delete recorded, so the message the session had taken AND ACKED is not offered a second time -
# which is what the recorded floor buys a session whose client keeps no ledger of its own. A
# message it had not acked is offered again on purpose, which is what this run drives under
# E2E_SESSION_ACK_DELAY_MS.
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
# 5 seconds of the window's own: a frame offered again would arrive well inside it, since the
# first took milliseconds, and this window's assertions are the ones that read an absence. Under
# E2E_SESSION_ACK_DELAY_MS it also covers the delay itself, so the session's own cursor below is
# the one its ack wrote.
sleep 5
if [[ "$(wc -l <"$nocursor_frames_file")" != "1" ]]; then
  printf 'ERR: %s wrote %s frames after a registration carrying no resume, not the one this window pins: it took a message twice. A session writes a frame once, whatever the transport offers it.\n' \
    "$nocursor_session_id" "$(wc -l <"$nocursor_frames_file")" >&2
  cat "$nocursor_frames_file" >&2
  exit 1
fi
# The absence itself, read on the offers file, which is the record that can hold it; this file's
# header says why, and that the case is chosen by the run's own input rather than by the floor the
# run reads. Here that is: with no ack delay the run waited for the ack before the clean stop, so
# the floor stands at the frame the session acked and the frame is offered once - a floor that
# ignored acks would stand below it and this run would see a second offer. Under
# E2E_SESSION_ACK_DELAY_MS the stop lands before the ack, so the floor stands one below and the
# frame is offered again, exactly once, which is what keeps a session that comes back from losing
# what it had not acked (dispatch://INFRA-2365); the ledger drops that repeat, which is why the
# frames file still holds one line.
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

# Last of all, because it ends this rig's NATS and every step above needs the bus. A send the bus
# cannot serve has to be refused by name inside the sender's own attempt, rather than left to the
# sender's timeout: a timeout says nothing about whether the message was taken.
printf 'stopping NATS for the bus-down answers\n'
stop_nats

# --max-time 5 is the sending client's own per-attempt deadline (LISTENER_CALL_TIMEOUT_MS in
# packages/contracts/src/envoy-session.ts): an answer that arrives after it is, to that caller, no
# answer at all. The listener's own budget (sendRequestBudget, 3.5 s) is what keeps it inside.
printf 'posting a direct message with the bus down\n'
curl --max-time 5 -sS -o "$bus_down_response_file" -D "$bus_down_headers_file" \
  -w '%{http_code}\n%{time_total}\n' \
  -X POST -H 'Content-Type: application/json' \
  "${listener_url}/v1/messages/send" -d "$direct_body" >"$bus_down_result_file"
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
# Retry-After is what separates a bus that did not answer from bytes or a subject NATS refuses
# however often they are sent: only the first is worth sending down this same route again.
grep -qiE '^retry-after:[[:space:]]*1[[:space:]]*$' "$bus_down_headers_file" || {
  printf 'ERR: the bus-down answer carries no Retry-After: 1 header.\n' >&2
  cat "$bus_down_headers_file" >&2
  exit 1
}
# Whole seconds only: curl prints time_total with a fraction (behind whichever separator the
# locale asks for), and all that is asserted is that the answer beat the client deadline.
if ((${bus_down_seconds%%[.,]*} >= 5)); then
  printf 'ERR: the bus-down answer took %s seconds, past the sending client deadline.\n' "$bus_down_seconds" >&2
  exit 1
fi
printf 'bus-down send: HTTP %s in %s seconds\n' "$bus_down_status" "$bus_down_seconds"

# The same refusal through the client a session actually sends with. It retries a >= 500 answer
# once, after a uniform random wait of 125–250 ms (packages/envoy-client/src/transport.ts), so two
# refusals and one wait are expected here; what has to hold is that the send ends in a named refusal
# rather than in a timeout, which is why this asserts what was thrown and never how long it took.
# A 5xx may follow a stored copy, so the client reports the send as not confirmed delivered, naming
# the key a resend reuses, with the listener's 503 as its last answer.
printf 'sending through the real client with the bus down\n'
(
  cd "$repo_root/packages/envoy-client"
  E2E_LISTENER_URL="$listener_url" E2E_SESSION_ID="$session_id" \
    E2E_BUS_DOWN_CLIENT_FILE="$bus_down_client_file" bun -e '
      import { writeFileSync } from "node:fs";
      import {
        createEnvoyClient,
        EnvoyApiError,
        EnvoySendUnconfirmedError,
      } from "@legion/envoy-client/transport";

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
      if (!(thrown instanceof EnvoySendUnconfirmedError) || !(thrown.last instanceof EnvoyApiError)) {
        const what = thrown === undefined ? "nothing: the send was accepted" : String(thrown);
        throw new Error(`the client threw ${what}, want an EnvoySendUnconfirmedError after an EnvoyApiError`);
      }
      const last = thrown.last;
      const prefix = "envoy: the message bus did not answer";
      if (last.details.status !== 503 || !last.message.startsWith(prefix)) {
        throw new Error(`the client threw ${last.details.status}: ${last.message}, want 503 opening with ${JSON.stringify(prefix)}`);
      }
      if (!thrown.resendSafe || !thrown.message.includes(`idempotency_key ${thrown.idempotencyKey} within`)) {
        throw new Error(`the client error names no resend key: ${thrown.message}`);
      }
      const record = { name: thrown.name, status: last.details.status, message: thrown.message };
      writeFileSync(output, `${JSON.stringify(record, null, 2)}\n`);
      console.log(`client refusal: ${record.name} ${record.status} ${record.message}`);
    '
)

printf 'PASS: an absent destination, the listener request records and a bus that did not answer are each refused by name\n'
