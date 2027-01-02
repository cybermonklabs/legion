#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2034
# How agent-stop.sh and agent-tree-stop.sh find the agents of an issue and what they started, where they run.
#
# list_processes is a shell script for `sh -c`. It prints each process of the issue that its first argument names and
# that has a line of its environment which its second argument, a pattern, matches; and which of the processes given as
# further arguments still run. Each has its number and start time first.
# An agent and what it starts have the issue and a role in their environment. The launcher of a pod has no role there.
# Each listing first finds a process of its own, so that "none" never means "saw nothing". Every user can read the
# state of a process, so one that was listed once counts until it has ended, also when its environment can no longer be
# read. Its number with its start time names it, because the number alone can go to another process.
#
# writer_of NAME reads such a listing and prints the file of the writer that the issue text calls NAME.

writer_of() {
  awk -v name="$1" '{
    for (i = 1; i < NF; i++)
      if ($i == name && substr($(i + 1), 1, 1) == "/") { print $(i + 1); exit }
  }'
}

list_processes='AGENT_STOP_LISTS=1 sh -c "grep -qsz ^AGENT_STOP_LISTS= /proc/[0-9]*/environ" || exit 3
  issue=$1 whose=$2
  shift 2
  {
    grep -slzx -e "LEGION_ISSUE=$issue" /proc/[0-9]*/environ | xargs -r grep -slz "^LEGION_ROLE=" | xargs -r grep -slz -e "$whose"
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
