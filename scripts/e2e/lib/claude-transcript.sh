# shellcheck shell=bash disable=SC2154,SC2034 # the variables below are the caller's (listed below)

stall_reminder_needle="This reminder repeats at the end of every turn"
claude_entries() {
  transcript_since "$1" | jq -R -r '
    fromjson? | objects
    | if .type == "assistant" then "assistant"
      elif .type == "user" then
        "user " + ((.message.content // "")
          | if type == "string" then . else [.[]? | select(.type == "text") | .text] | join(" ") end
          | gsub("\\s+"; " "))
      else empty end'
}
reminded_or_completed() { stop_hook_reminded "$1" || handoff_recorded; }
stop_hook_reminded() {
  local entries
  entries=$(claude_entries "$1") || return 1
  awk -v needle="$stall_reminder_needle" \
    'index($0, "Stop hook feedback") && index($0, needle) { found = 1 } END { exit !found }' <<<"$entries"
}
reminded_turn_continued() {
  local entries
  entries=$(claude_entries "$1") || return 1
  awk -v needle="$stall_reminder_needle" '
    index($0, "Stop hook feedback") && index($0, needle) { reminded = 1; next }
    reminded && $0 == "assistant" { continued = 1 }
    END { exit !continued }' <<<"$entries"
}
report_stall_entries() {
  note "the implementer's transcript since the stall instruction: $(claude_entries "$stall_offset" | cut -c1-200 | tr '\n' '|')"
}
legion_handoff_in() {
  transcript_since 0 | jq -R -s -e '
    [split("\n")[] | fromjson? | objects | select(.message.content | type == "array") | .message.content[]] as $blocks
    | [$blocks[] | select(.type == "tool_use" and (.name | endswith("__legion")) and (.input | tostring | contains("handoff_complete"))) | .id] as $calls
    | any($blocks[]; .type == "tool_result" and (.tool_use_id as $id | $calls | index($id)) and (.is_error != true))' >/dev/null
}
resumed_reply_names() {
  local text
  text=$(transcript_since "$1" | jq -R -r 'fromjson? | objects | select(.type == "assistant") | .message.content[]? | select(.type == "text") | .text')
  grep -Fq -- "$2" <<<"$text"
}
implementer_handoff() { role_handoff "$issue" implementer implementing testing; }
handoff_recorded() { [ -n "$(implementer_handoff)" ]; }
assert_implementer_handoff() {
  local files open_prs
  wait_for_phase "$issue" testing "$1"
  commit=$(role_handoff "$issue" implementer testing)
  assert_round_handoff "$issue" 0
  assert_handoff_record "$issue" implementer implementing 0
  files=$(smoke_commit_files "$commit") || exit 1
  ! grep -q '^\.legion/' <<<"$files" || fail "the implementer's commit $commit changes files under .legion/, where no handoff goes now: $(tr '\n' ' ' <<<"$files")"
  open_prs=$(gh pr list -R "$repo" --state open --head "legion/$issue" --json number --jq length) ||
    fail "could not list the open pull requests on $repo branch legion/$issue"
  [ "$open_prs" = 1 ] || fail "$repo has $open_prs open pull requests on legion/$issue at the implementer's completion, want exactly 1"
  legion_handoff_in || fail "the transcript $transcript holds no successful legion handoff_complete call"
}
