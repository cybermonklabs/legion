# shellcheck shell=sh
# packages/envoy/scripts/lib/listener-retirement-scan.sh
#
# The NATS reads of listener-retirement-reader.sh, run by a one-off Job of its own that the reader
# creates in the cluster as the legacy-cutover user (lib/legacy-subjects-gate-discovery.sh,
# cutover_job_spec): the reader hands this file to the Job's container as its `sh -c` script, so it
# runs in the nats-box image (busybox sh, the nats CLI and jq), and asks only what that user's grant
# publishes: $JS.API.CONSUMER.LIST, $JS.API.STREAM.INFO and $JS.API.STREAM.MSG.GET of
# ENVOY_NOTIFICATIONS.
#
# It reads, at NATS_URL as the nkey user of CENSUS_NKEY, with CENSUS_INBOX_PREFIX as its inbox
# prefix and CENSUS_NAME as its connection name:
#   - consumers: every consumer of the stream, page by page, each page from the last consumer of
#     the page before; of each only its name, its stream, its filters, its creation and the
#     server's time of the answer (ts);
#   - takeover_info: the stream's info for the subjects under notifications.envoy.takeover.>, with
#     the server's time of the answer (ts), which is the scan's time;
#   - takeover: each retained take-over or hand-over record, from the stream's first sequence on,
#     by next_by_subj, at most SCAN_MAX (2000) of them: its subject, stream sequence and the
#     server's time it was stored at, never its content.
#
# Each read is one line of five tab-separated fields, as lib/legacy-subjects-gate-nats.sh prints
# its reads: the read, its argument, the nats CLI's exit status, and its standard output and
# standard error, each in base64 on one line. The last line is `end`, so a log cut short is told
# from one that is whole.
set -u

stream=ENVOY_NOTIFICATIONS
takeover='notifications.envoy.takeover.>'
work=$(mktemp -d "${WORK_DIR:-/tmp}/scan.XXXXXX")
trap 'rm -rf "$work"' EXIT

n() {
  nats "$@" --nkey "${CENSUS_NKEY:-}" --connection-name "${CENSUS_NAME:-}" --inbox-prefix "${CENSUS_INBOX_PREFIX:-}"
}

emit() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$(base64 -w 0 <"$work/out")" "$(base64 -w 0 <"$work/err")"
}

offset=0
pages=0
while [ "$pages" -lt 64 ]; do
  pages=$((pages + 1))
  n req --raw "\$JS.API.CONSUMER.LIST.$stream" "{\"offset\":$offset}" >"$work/answer" 2>"$work/err"
  status=$?
  jq -c 'if type == "object" then {type, error, total, offset, limit, ts,
      consumers: [.consumers[]? | {name, stream_name, created, ts,
        config: {filter_subject: .config.filter_subject, filter_subjects: .config.filter_subjects}}]}
    else error("no object") end' "$work/answer" >"$work/out" 2>/dev/null || : >"$work/out"
  emit consumers "$offset" "$status"
  next=$(jq -r 'if (.total | type) == "number" and (.offset | type) == "number" and (.consumers | length) > 0
      and .offset + (.consumers | length) < .total
    then .offset + (.consumers | length) - 1 else "done" end' "$work/out" 2>/dev/null)
  case "$next" in
    '' | *[!0-9]*) break ;;
  esac
  offset=$next
done

n req --raw "\$JS.API.STREAM.INFO.$stream" "{\"subjects_filter\":\"$takeover\"}" >"$work/answer" 2>"$work/err"
status=$?
jq -c 'if type == "object" then {type, error, ts,
    state: {first_seq: .state.first_seq, last_seq: .state.last_seq, first_ts: .state.first_ts, num_subjects: .state.num_subjects,
      subjects: .state.subjects}}
  else error("no object") end' "$work/answer" >"$work/out" 2>/dev/null || : >"$work/out"
emit takeover_info - "$status"

seq=$(jq -r '.state.first_seq // empty' "$work/out" 2>/dev/null)
read_max=${SCAN_MAX:-2000}
read=0
case "$seq" in '' | *[!0-9]*) seq="" ;; esac
while [ -n "$seq" ] && [ "$read" -lt "$read_max" ]; do
  read=$((read + 1))
  n req --raw "\$JS.API.STREAM.MSG.GET.$stream" "{\"seq\":$seq,\"next_by_subj\":\"$takeover\"}" >"$work/answer" 2>"$work/err"
  status=$?
  jq -c 'if type == "object" then {type, error,
      message: (if (.message | type) == "object" then {subject: .message.subject, seq: .message.seq, time: .message.time} else null end)}
    else error("no object") end' "$work/answer" >"$work/out" 2>/dev/null || : >"$work/out"
  emit takeover "$seq" "$status"
  next=$(jq -r 'if (.message.seq | type) == "number" then .message.seq + 1 else "done" end' "$work/out" 2>/dev/null)
  case "$next" in
    '' | *[!0-9]*) seq="" ;;
    *) seq=$next ;;
  esac
done
printf '%s' "$read" >"$work/out"
: >"$work/err"
emit takeover_read "$read_max" "$([ -z "$seq" ] && echo 0 || echo 1)"

printf 'end\t-\t0\t\t\n'
