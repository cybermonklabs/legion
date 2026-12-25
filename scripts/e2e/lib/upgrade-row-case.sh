# shellcheck shell=bash

pane_claude_of() {
  local claude
  while IFS= read -r claude; do
    if [ "$(proc_start "$(jq -r .pid <<<"$claude")")" = "$(jq -r .start <<<"$claude")" ]; then
      printf '%s\n' "$claude"
      return 0
    fi
  done < <(jq -R -s -c --arg i "$2" '
    [split("\n")[] | fromjson? | select(.kind == "start")] as $r
    | [range(0; $r | length)
        | select($r[.].program == "claude" and $r[.].issue == $i and $r[.].session != null)
        | . as $at
        | select(([$r[:$at][] | select(.pid == $r[$at].ppid)] | last) as $parent
            | $parent.program == "legion" and ($parent.subcommand // "" | startswith("claude-bridge")))
        | $r[$at]]
    | reverse[]' "$1")
  echo null
}

mark_settled() { date +%s%3N >>"$1/settled.txt"; }

mark_abort() {
  jq -Rsc --argjson at "$(date +%s%3N)" \
    '(index("\n") // length) as $cut | {check: .[:$cut], reason: .[$cut + 1:], at: $at}' >"$1/aborted.json"
}
