#!/usr/bin/env bash
set -euo pipefail

usage="usage: scripts/e2e/step-records-read.sh <ISSUE>, the key of one issue, such as INFRA-123"
if [ "$#" -ne 1 ] || ! [[ $1 =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]]; then
  echo "$usage" >&2
  exit 2
fi
issue=$1
project=${issue%-*}
case ${BASH_SOURCE[0]} in */*) here=${BASH_SOURCE[0]%/*} ;; *) here=. ;; esac
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-read.sh
. "$here/lib/dispatch-read.sh"
read_require_dispatch
read_dispatch steps --issue "$issue"
steps_out=$read_out
read_dispatch_quiet plans --project "$project" --since 1970-01-01T00:00:00Z

planned=$(awk -v project="$project" -v issue="$issue" '
  function unknown(why) { print why; status = 2; exit status }
  NR == 1 {
    if ($0 !~ ("^" project ": [0-9]+ finished issues$")) unknown("the first line of the plans answer is no header of " project ": " $0)
    listed = $2 + 0
    if (listed == 0) unknown("dispatch plans lists no finished issue of " project ", so " issue " is not done")
    next
  }
  NF == 0 { next }
  {
    if ($1 !~ ("^" project "-[0-9]+$") || $2 != "closed" ||
        ($4 != "plan" && ($4 != "run" || $5 !~ /^[0-9]+$/ || $6 != "plan"))) unknown("the line is no finished issue: " $0)
    finished++
    if ($1 != issue) next
    found++
    line = $0
    if ($4 == "run") { task_plan = 1; next }
    if (line !~ / time (-|[0-9]+h[0-9]+m) failed steps [0-9]+ on set model (-|[0-9]+) off (-|[0-9]+) unknown (-|[0-9]+)( fixes [0-9]+)?( variant [a-z0-9-]+\/[a-z0-9-]+)?$/) unknown("the line of " issue " is no finished issue: " line)
    if (!match(line, / plan (none|(default|owner) \([0-9]+ tasks: [^)]*\)) ratings /)) unknown("the line of " issue " is no finished issue: " line)
    # The plan is the match less ` plan ` (6 characters) before it and ` ratings ` (9) after it.
    plan = substr($0, RSTART + 6, RLENGTH - 15)
  }
  END {
    if (status) exit status
    if (finished != listed) unknown("the plans header says " listed " finished issues and " finished " lines of issues follow it")
    if (found == 0) unknown("dispatch plans lists " listed " finished issues of " project " and no line of " issue ", so it is no issue that is done")
    if (found > 1) unknown("dispatch plans lists " issue " " found " times")
    if (task_plan) unknown(issue " uses a task plan")
    if (plan == "none") unknown("Dispatch holds no plan of " issue ", so the steps it ran are unknown")
    match(plan, /\([0-9]+ tasks: /)
    tasks = substr(plan, RSTART + 1, RLENGTH - 9) + 0
    steps = substr(plan, RSTART + RLENGTH, length(plan) - RSTART - RLENGTH)
    if (tasks != 1) unknown("the plan of " issue " has " tasks " tasks, and dispatch plans names the steps of the first alone")
    if (steps == "-") unknown("the plan of " issue " names no step")
    print line
    print steps
  }
' <<<"$read_out") || read_unknown "$planned"
printf '%s\n' "${planned%%$'\n'*}"

awk -v issue="$issue" -v steps="${planned#*$'\n'}" '
  function unknown(why) { print "UNKNOWN: " why; status = 2; exit status }
  BEGIN {
    # One model that answered: its name, its calls (at least 1) and their share in whole percent.
    answer = "[!-~]+=[1-9][0-9]*\\((100|[1-9]?[0-9])%\\)"
    answers = "^(running|unknown|none|" answer "(," answer ")*)$"
    # The optional profile and pull request precede commits and the check a fix fixes.
    commit = "(-|[0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f][0-9a-f])"
    pull = "[A-Za-z0-9][-A-Za-z0-9_]*/[-A-Za-z0-9._]+#[1-9][0-9]*"
    hex = "[0-9a-fA-F]"
    json = "\"([^\"\\\\[:cntrl:]]|\\\\([\"\\\\/bfnrt]|u" hex hex hex hex "))*\""
    plain = "[^[:space:]\"\\\\[:cntrl:]]+"
    tail = "^( profile [!-~]+)?( pr " pull ")?( at " commit "\\.\\." commit ")?( fix of (" plain "|" json "))?$"
  }
  NR == 1 {
    if ($0 !~ ("^" issue ": [0-9]+ steps in [0-9]+ tasks$")) unknown("the first line of the answer is no header of " issue ": " $0)
    listed = $2 + 0
    if (listed == 0) unknown("dispatch steps lists no record of " issue)
    next
  }
  NF == 0 { next }
  NR == 2 && /^Experiment [a-z0-9-]+: variant [a-z0-9-]+\.$/ { next }
  $1 == "task" && $3 == "needs" { next }
  {
    if (NF < 16 || $6 != "attempt" || $13 != "set" || $15 != "answered") unknown("the line is no run: " $0)
    if ($14 !~ /^[!-~]+$/ || length($14) > 128 || $16 !~ answers) unknown("the line is no run: " $0)
    # The line is the 16 words, one space apart, then its tail, which a JSON string may split
    # into more words.
    core = $1
    for (w = 2; w <= 16; w++) core = core " " $w
    if (index($0, core) != 1 || substr($0, length(core) + 1) !~ tail) unknown("the line is no run: " $0)
    rest = substr($0, length(core) + 1)
    if (substr(rest, 1, 9) == " profile ") {
      split(substr(rest, 10), profile_words, " ")
      if (length(profile_words[1]) > 128) unknown("the line is no run: " $0)
    }
    runs++
    place = ($3 == "step") ? "step " $2 : "the " $3
    seen[place] = 1
    if ($3 == "step" && !((place, $4) in ran)) {
      ran[place, $4] = 1
      roles[place] = roles[place] (roles[place] == "" ? "" : " ") $4
    }
    # A run that has ended prints its end, a moment, in column 11; steps.ts prints `running` there
    # (and in column 12) for one that has not, and any other text there is no end either.
    if ($11 !~ /^[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T[0-9][0-9]:[0-9][0-9]/) faults[++count] = "the record never ended: " $0
    if ($8 == "-" && $3 != "merge") faults[++count] = "the record names no agent: " $0
    if ($8 == "-" && $3 == "merge") notes[++noted] = "the merge has no agent: no merger ran it: " $0
    if ($3 == "step" && $9 == "-") faults[++count] = "the step names no model: " $0
  }
  END {
    if (status) exit status
    if (runs != listed) unknown("the header says " listed " records and " runs " lines of runs follow it")
    # Each step of the plan is a role or role:key; its records name the role.
    last = split(steps, planned, " ")
    for (i = 1; i <= last; i++) {
      role = planned[i]
      sub(/:.*/, "", role)
      if (!(("step " i) in seen)) faults[++count] = issue ": no record of step " i " (" planned[i] ")"
      else if (!(("step " i, role) in ran)) faults[++count] = issue ": no record of step " i " (" planned[i] "): its records name " roles["step " i]
    }
    split("the retro,the merge", places, ",")
    for (i = 1; i <= 2; i++) if (!(places[i] in seen)) faults[++count] = issue ": no record of " places[i]
    for (i = 1; i <= noted; i++) print notes[i]
    for (i = 1; i <= count; i++) print "FAIL: " faults[i]
    if (count) exit 1
    print "PASS: " issue ": " runs " records; steps 1 to " last " of its plan (" steps "), the retro and the merge each have one, each record ended, each step and retro with an agent, each step with a model"
  }
' <<<"$steps_out"
