#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
agent-stop.sh: a person stops an issue, and its agents and their background work end (INFRA-8609)

  bash scripts/e2e/agent-stop.sh --issue <key> --turn <file> --job <file> [--limit <seconds>] [--quiet <seconds>]

It runs against a deployment on this machine, with tmux, that works on the issue already. Two agents of the issue
share a working copy. One of them runs this in a turn, the other has left it as a background job in a
session of its own (setsid):

  while :; do date +%s.%N >>FILE; sleep 1; done

--turn and --job name the two files, as absolute paths. The person's own dispatch login moves the issue
to Backlog. After --limit seconds (10, the limit of INFRA-3570 R45) neither file may get a line, and no
process of the issue may be left. For --quiet seconds (600) no agent may start on it.
The guide is scripts/e2e/docs/agent-stop.md.

Exit 0 is PASS, 1 is FAIL, and 2 is UNKNOWN: the script could not see what it judges.
EOF
}

unknown() {
  echo "UNKNOWN: $*" >&2
  exit 2
}

issue='' turn='' job='' limit=10 quiet=600
while [ $# -gt 0 ]; do
  case $1 in
    --issue | --turn | --job | --limit | --quiet)
      [ $# -ge 2 ] || {
        usage >&2
        exit 2
      }
      printf -v "${1#--}" '%s' "$2"
      shift 2
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done

[ -n "$issue" ] && [ -n "$turn" ] && [ -n "$job" ] || {
  usage >&2
  exit 2
}

evidence=''
followers=()
finish() {
  local status=$?
  trap '' INT TERM HUP
  [ ${#followers[@]} -eq 0 ] || kill "${followers[@]}" 2>/dev/null || true
  [ -z "$evidence" ] || echo "evidence: $evidence" >&2
  exit "$status"
}
trap finish EXIT

# there runs a shell command where the agents run. It takes the place of its subshell, so that the end of
# a follower ends what it runs.
there() {
  exec sh -c "$1" sh "${@:2}"
}

# An agent and what it starts have the issue and a role in their environment. Each listing first finds a process of its own, so that "none" never means "saw nothing".
# Every user can read the state of a process, so one that was listed once counts until it has ended, also
# when its environment can no longer be read. Its number with its start time names it, because the
# number alone can go to another process.
# shellcheck disable=SC2016
list_processes='AGENT_STOP_LISTS=1 sh -c "grep -qsz ^AGENT_STOP_LISTS= /proc/[0-9]*/environ" || exit 3
  issue=$1
  shift
  {
    grep -slzx -e "LEGION_ISSUE=$issue" /proc/[0-9]*/environ | xargs -r grep -slz "^LEGION_ROLE="
    for each; do echo "/proc/${each%:*}/environ $each"; done
  } | sort -u -k 1,1 |
  while read -r file known; do
    each=${file%/environ}
    state=$(cat "$each/stat" 2>/dev/null) || continue
    set -- ${state##*) }
    case $1 in [XZ]) continue ;; esac
    id=${each#/proc/}:${20}
    [ "${known:-$id}" != "$id" ] || printf "%s\n" "$id $(tr "\0\n" "  " <"$each/cmdline")"
  done'

# processes prints the processes of the issue, and which of the given ones still run, each with its
# number and start time first.
processes() {
  local listed
  listed=$(there "$list_processes" "$issue" "$@" 2>>"$evidence/errors") ||
    unknown "the processes of $issue could not be listed; see $evidence/errors"
  [ -z "$listed" ] || printf '%s\n' "$listed"
}

follow() {
  # shellcheck disable=SC2016
  there 'exec tail -n 1 -F "$1"' "$2" >"$evidence/$1" 2>>"$evidence/errors" &
  followers+=($!)
}
lines() { wc -l <"$evidence/$1"; }

stop_issue() { dispatch issue-update --issue "$issue" --status backlog; }

evidence=$(mktemp -d "${TMPDIR:-/tmp}/agent-stop.XXXXXXXX")

follow turn "$turn"
follow job "$job"
sleep 2
before_turn=$(lines turn) before_job=$(lines job)
sleep 3
[ "$(lines turn)" -gt "$before_turn" ] || unknown "$turn gets no lines, so the end of the agent in its turn would show nothing"
[ "$(lines job)" -gt "$before_job" ] || unknown "$job gets no lines, so the end of the background job would show nothing"
processes >"$evidence/processes-before"
mapfile -t seen < <(cut -d ' ' -f 1 "$evidence/processes-before")
for file in "$turn" "$job"; do
  grep -qF -- "$file" "$evidence/processes-before" || unknown "the process that writes $file is not among the processes of $issue that the script sees"
done
echo "before the stop: $(wc -l <"$evidence/processes-before") processes of $issue, and both files grow"

stopped=$(there 'date +%s.%N' 2>>"$evidence/errors") || unknown "the clock where the agents run could not be read; see $evidence/errors"
began=$(date +%s.%N)
stop_issue || unknown "Dispatch did not move $issue to Backlog, so nothing ordered the stop"
echo "the person moved $issue to Backlog at $stopped"

ended=''
while [ -z "$ended" ]; do
  left=$(processes "${seen[@]}")
  now=$(date +%s.%N)
  if [ -z "$left" ]; then
    ended=$now
  elif awk -v a="$began" -v b="$now" -v l="$((limit + 60))" 'BEGIN { exit !(b - a > l) }'; then
    printf '%s\n' "$left" >"$evidence/processes-left"
    break
  fi
  mapfile -t seen < <(cut -d ' ' -f 1 <<<"$left")
  sleep 0.5
done
sleep 2
for each in "${followers[@]}"; do
  kill -0 "$each" 2>/dev/null || unknown "the script no longer follows both files; see $evidence/errors"
done

failed=''
for name in turn job; do
  last=$(tail -n 1 "$evidence/$name")
  after=$(awk -v a="$last" -v b="$stopped" 'BEGIN { printf "%.1f", a - b }')
  echo "$name: the last line came $after seconds after the stop"
  awk -v a="$after" -v l="$limit" 'BEGIN { exit !(a > l) }' && failed="$failed; $name wrote $after seconds after the stop"
done
if [ -z "$ended" ]; then
  failed="$failed; $(wc -l <"$evidence/processes-left") processes of $issue are left"
else
  after=$(awk -v a="$ended" -v b="$began" 'BEGIN { printf "%.1f", a - b }')
  echo "no process of $issue was left $after seconds after the stop"
  awk -v a="$after" -v l="$limit" 'BEGIN { exit !(a > l) }' && failed="$failed; a process of $issue was left until $after seconds after the stop"
  until=$((SECONDS + quiet))
  while [ "$SECONDS" -lt "$until" ]; do
    started=$(processes)
    if [ -n "$started" ]; then
      printf '%s\n' "$started" >"$evidence/processes-after"
      failed="$failed; an agent started on the stopped issue"
      break
    fi
    sleep 5
  done
fi

[ -z "$failed" ] || {
  echo "FAIL: ${failed#; }" >&2
  exit 1
}
echo "PASS: $issue stopped, and nothing of it was left or started for $quiet seconds"
