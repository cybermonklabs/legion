# shellcheck shell=bash
# Per-case helpers of scripts/e2e/upgrade-row.sh, apart so lib/upgrade-row-case.test.ts can run
# them. Sourced after lib/rig.sh, which brings proc_start (lib/process-tree.sh).

# pane_claude_of PROCESSES ISSUE prints the start record, from the monitor's PROCESSES, of ISSUE's
# pane's Claude Code, or null: the newest Claude Code of ISSUE whose argv names its session, whose
# parent is a `legion claude-bridge` of the record, and whose pid is still the process the record
# started. A daemon's pane runs that bridge and the bridge runs Claude Code, which starts children of
# its own that name the same session, some of them still running when the record is read.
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

# mark_settled CEV appends the time, in ms since the epoch, to CEV/settled.txt: a quiet the case
# reached, by which each Send posted before it had its time to reach the model.
mark_settled() { date +%s%3N >>"$1/settled.txt"; }

# mark_abort CEV writes CEV/aborted.json, the step the case stopped at (the first line on stdin) and
# why (the rest), so the judge (lib/upgrade-row-case.ts) reads each Send no quiet settled before the
# stop as UNSTAGED. Stdin, not arguments, as a failure's words can carry anything a step held.
mark_abort() {
  jq -Rsc --argjson at "$(date +%s%3N)" \
    '(index("\n") // length) as $cut | {check: .[:$cut], reason: .[$cut + 1:], at: $at}' >"$1/aborted.json"
}
