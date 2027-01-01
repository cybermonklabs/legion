#!/usr/bin/env bash
# The `dispatch` of a rig's person, for agent-stop.sh and agent-restart.sh: see docs/lib/person-dispatch.md.
set -euo pipefail

: "${work:?the directory of the run}" "${dispatch_base:?the address of the Dispatch of the run}"
dispatch_actor=''
# shellcheck source-path=SCRIPTDIR source=workflow.sh
. "$(dirname "$0")/workflow.sh"

usage() {
  echo "usage: dispatch issue-update --issue KEY --status STATUS | send-to-agent --session ID --delivery WAY --body TEXT" >&2
  exit 2
}

command=${1:-}
[ $# -gt 0 ] || usage
shift
issue='' status='' session='' delivery='' body=''
while [ $# -gt 0 ]; do
  [ $# -ge 2 ] || usage
  case $1 in
    --issue | --status | --session | --delivery | --body) printf -v "${1#--}" '%s' "$2" ;;
    *) usage ;;
  esac
  shift 2
done

case $command in
  issue-update)
    [ -n "$issue" ] && [ -n "$status" ] || usage
    for attempt in 1 2 3 4 5; do
      seq=$(dispatch_get "issues/$issue" | jq -er '.last_seq | numbers')
      change=$(jq -cn --arg status "$status" --argjson seq "$seq" '{status: $status, expected_sequence: $seq}')
      if said=$(dispatch_human PATCH "issues/$issue" "$change" 2>&1); then exit 0; fi
      echo "Dispatch refused to move $issue to $status at sequence $seq (attempt $attempt of 5): ${said:0:300}" >&2
      sleep 0.5
    done
    exit 1
    ;;
  send-to-agent)
    [ -n "$session" ] && [ -n "$delivery" ] && [ -n "$body" ] || usage
    dispatch_human POST "/api/v1/agents/$session/messages" "$(jq -cn --arg body "$body" --arg delivery "$delivery" '{body: $body, delivery: $delivery}')"
    ;;
  *) usage ;;
esac
