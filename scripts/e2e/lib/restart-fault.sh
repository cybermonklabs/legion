#!/usr/bin/env bash
# The AGENT_RESTART_FAULT of the rig's case restart: see docs/lib/restart-fault.md.
set -euo pipefail

: "${work:?the directory of the run}" "${dispatch_base:?the address of the Dispatch of the run}"
: "${state:?the state directory of the run}" "${project:?the project of the run}"
dispatch_actor=''
# shellcheck source-path=SCRIPTDIR source=workflow.sh
. "$(dirname "$0")/workflow.sh"

[ $# = 3 ] && [ "$2" = daemon-restart ] || {
  echo "usage: restart-fault.sh work|read daemon-restart ISSUE" >&2
  exit 2
}
issue=$3

# conversation prints {"session", "file"} of the implementer of the issue. The first call asks the daemon, which
# runs then; each later one reads what the first one kept, so a read while the daemon is down asks nobody.
conversation() {
  local known=$work/case/conversation-$issue.json found session
  local -a files
  if [ ! -s "$known" ]; then
    found=$(claims_list | jq -ce --arg issue "$issue" '
      [.claims[] | select(.issue == $issue and .role == "implementer" and (.session // "") != "")]
      | if length == 1 then .[0] | {session, file: (.sessionFile // "")}
        else error("\(length) implementer claims of the issue name a conversation, want one") end')
    if [ "$(jq -r .file <<<"$found")" = "" ]; then
      session=$(jq -r .session <<<"$found")
      files=("$state"/claude/*/projects/*/"$session".jsonl)
      [ "${#files[@]}" = 1 ] && [ -e "${files[0]}" ] || {
        echo "not one file under $state/claude holds the conversation $session" >&2
        return 1
      }
      found=$(jq -c --arg file "${files[0]}" '.file = $file' <<<"$found")
    fi
    mkdir -p "$(dirname "$known")"
    printf '%s\n' "$found" >"$known.new"
    mv -- "$known.new" "$known"
  fi
  cat -- "$known"
}

case $1 in
  work) dispatch_get_v2 "issues/$issue/workflow" ;;
  read)
    found=$(conversation)
    file=$(jq -r .file <<<"$found")
    [ -r "$file" ] || {
      echo "the conversation $file of the implementer of $issue cannot be read" >&2
      exit 1
    }
    # Each text of a person that the conversation holds: the user entries, without the results of tool calls.
    jq -R -s -c --arg session "$(jq -r .session <<<"$found")" '
      [splits("\n") | fromjson? | objects | select(.type == "user") | .message.content // ""
        | if type == "string" then . else [.[]? | select(.type == "text") | .text] | join(" ") end
        | select(. != "")]
      | {session: $session, heard: .}' "$file"
    ;;
  *)
    echo "usage: restart-fault.sh work|read daemon-restart ISSUE" >&2
    exit 2
    ;;
esac
