#!/bin/bash
# The installer writes log, record and key_file into the generated command before this body.
export -n log record key_file
set -o pipefail
umask 077
case "${1-}" in
"") preflight= ;;
--preflight) preflight=1 ;;
*)
  echo "anthropic-key key command: unknown argument $1 (Oh My Pi passes none; the installer passes --preflight)" >&2
  exit 2
  ;;
esac
# The call's clock starts with its own process: the profile names it `!exec <path>`, so the /bin/sh
# Oh My Pi starts execs this file, and its process start is that of Oh My Pi's call. Its PPID, the
# pid the log names, is the Oh My Pi process that ran the call (install-model-gateway.sh's own key
# command measured this the same way on 18.2.9: a child of the agent's own omp, not the agent's
# pid).
TZ=UTC printf '%(%FT%TZ)T invoked by pid %s\n' -1 "$PPID" >>"$log"
# PWD names the directory Oh My Pi ran the call in, physically.
cd -P . || exit
# The caller as the record's agent field names it (lib/model-gateway-unserved.sh's header).
agent=${LEGION_ROLE:-}${LEGION_ROLE:+${LEGION_GENERATION:+/$LEGION_GENERATION}}
agent=${agent:--}
# record OUTCOME DETAIL appends an agent's call to the record, and to the caller's
# MODEL_GATEWAY_CALLS_FILE when its environment names one. No field is empty: read splits on runs
# of tabs. The installer's preflight is no agent, so it is not recorded, the same rule
# install-model-gateway.sh's hawk-token key command follows.
record() {
  [ -z "$preflight" ] || return 0
  local at line detail=${2//[$'\t\n']/ }
  TZ=UTC printf -v at '%(%FT%TZ)T' -1
  printf -v line '%s\t%s\t%s\t%s\t%s\t%s' "$at" "$PPID" "${PWD//[$'\t\n']/ }" "${agent//[$'\t\n']/ }" "$1" "${detail:--}"
  printf '%s\n' "$line" >>"$record"
  [ -z "${MODEL_GATEWAY_CALLS_FILE:-}" ] || printf '%s\n' "$line" >>"$MODEL_GATEWAY_CALLS_FILE"
}
if key=$(<"$key_file"); then
  detail="empty"
else
  detail="could not read"
fi
if [ -z "${key:-}" ]; then
  record failed "$detail $key_file"
  TZ=UTC printf '%(%FT%TZ)T no key for pid %s: %s %s\n' -1 "$PPID" "$detail" "$key_file" >>"$log"
  echo "anthropic-key key command: no key (failed): $detail $key_file" >&2
  exit 1
fi
record served "read from $key_file"
printf '%s\n' "$key"
