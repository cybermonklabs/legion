# shellcheck shell=sh
set -u

stream=ENVOY_NOTIFICATIONS
work=$(mktemp -d "${WORK_DIR:-/tmp}/purge.XXXXXX")
trap 'rm -rf "$work"' EXIT

n() {
  if [ -n "${NATS_INBOX_PREFIX:-}" ]; then
    nats "$@" --inbox-prefix "$NATS_INBOX_PREFIX"
  else
    nats "$@"
  fi
}

emit() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$(base64 -w 0 <"$work/out")" "$(base64 -w 0 <"$work/err")"
}

request() {
  n req --raw "$3" "$4" >"$work/out" 2>"$work/err"
  emit "$1" "$2" "$?"
}

refuse() {
  printf '%s' "$1" >"$work/out"
  : >"$work/err"
  emit refuse - 1
  printf 'end\t-\t0\t\t\n'
  exit 0
}

printf '%s\n' "${FORMS_JQ:-}" >"$work/legacy-subjects-gate-forms.jq"

subjects() {
  : >"$work/old"
  whole=0
  for family in \
    'notifications.dispatch.issue.>' \
    'notifications.agent.>' \
    'notifications.envoy.exceptions.notifications.agent.>' \
    'notifications.envoy.kept.>'; do
    request "$1" "$family" "\$JS.API.STREAM.INFO.$stream" "{\"subjects_filter\":\"$family\"}"
    jq -e 'type == "object" and .type == "io.nats.jetstream.api.v1.stream_info_response" and (.error | not)
      and ((.state.subjects // {}) | type) == "object" and ((.state.subjects // {}) | length) == (.total // -1)' \
      "$work/out" >/dev/null 2>&1 || whole=1
    jq -r -L "$work" 'include "legacy-subjects-gate-forms"; .state.subjects // {} | keys[] | select(old_form)' \
      "$work/out" >>"$work/old" 2>/dev/null || whole=1
  done
  return "$whole"
}

request stream_info - "\$JS.API.STREAM.INFO.$stream" ""
id=$(jq -r 'if type == "object" then .config.metadata.envoy_stream_id // "" else "" end' "$work/out" 2>/dev/null)
[ -n "${STREAM_ID:-}" ] && [ "$id" = "$STREAM_ID" ] ||
  refuse "the stream's envoy_stream_id is ${id:-none}, not ${STREAM_ID:-none}, the one the reading read"

subjects before || refuse "the stream's subjects were not read whole, so no old-form subject is known"
sort -u "$work/old" >"$work/old-subjects"

while IFS= read -r subject; do
  n req --raw "\$JS.API.STREAM.MSG.GET.$stream" "$(jq -cn --arg s "$subject" '{last_by_subj: $s}')" >"$work/msg" 2>"$work/err"
  status=$?
  jq -c 'if type == "object" then {type, error, message: (if (.message | type) == "object" then {subject: .message.subject, seq: .message.seq, time: .message.time} else null end)} else error("no object") end' \
    "$work/msg" >"$work/out" 2>/dev/null || : >"$work/out"
  emit old_last "$subject" "$status"
  seq=$(jq -r '.message.seq // empty' "$work/out" 2>/dev/null)
  case "$seq" in
    '' | *[!0-9]*)
      jq -e '.error.err_code == 10037 or .error.code == 404' "$work/out" >/dev/null 2>&1 ||
        refuse "the last message of $subject was not read, so whether it came after the reading is not known"
      ;;
    *)
      case "${LAST_OLD_SEQ:-}" in
        '' | *[!0-9]*) refuse "$subject holds a message at stream sequence $seq, and the reading found no old-form message: one was published after it" ;;
      esac
      [ "$seq" -le "$LAST_OLD_SEQ" ] ||
        refuse "$subject holds a message at stream sequence $seq, after $LAST_OLD_SEQ, the newest old-form message the reading found: one was published after it"
      ;;
  esac
done <"$work/old-subjects"

case "${LAST_OLD_SEQ:-}" in
  '' | *[!0-9]*) : >"$work/old-subjects" ;;
  *) keep_from=$((LAST_OLD_SEQ + 1)) ;;
esac
while IFS= read -r subject; do
  request purge "$subject" "\$JS.API.STREAM.PURGE.$stream" "$(jq -cn --arg s "$subject" --argjson keep "$keep_from" '{filter: $s, seq: $keep}')"
done <"$work/old-subjects"

subjects after || :
printf 'end\t-\t0\t\t\n'
