# shellcheck shell=bash
# packages/envoy/scripts/lib/exec-env.sh
#
# How these scripts start a program with exactly the environment they name when that environment
# holds a secret (a database URL and its password, a bearer token): through the environment of the
# shell that execs the program, /proc/<pid>/environ, which only its own user and root read, and
# never through env's arguments, /proc/<pid>/cmdline, which every user of the machine reads (ps
# prints them) for as long as the process runs.
#
# Sourced, never run. dev-stack.sh (start_with_only), airlock-check.sh (its start_extra_broker and
# the brokers of its checks) and lib/check-stack.sh (the start_extra_broker judge-check.sh and
# proxy-chain-check.sh run) call it, and so does scripts/e2e/lib/rig.sh. Four functions:
#
#   exec_with_env NAME=value... -- COMMAND [ARG...]
#       Execs COMMAND, in place of the shell that runs it, with exactly the NAME=value entries as
#       its environment. A caller runs it in a subshell, `( exec_with_env ... -- CMD ) >log 2>&1 &`,
#       so that $! is COMMAND's pid. Every variable and function the shell exports loses its export
#       first: an unset one is gone, and a readonly one, which no unset removes, keeps its value in
#       the shell and loses only its export, so it reaches COMMAND no more. An entry that is no
#       NAME=value with NAME a name the shell can export is refused before anything else, named on
#       standard error by its place among the entries and never by its text or any part of it,
#       which may hold a secret: nothing runs, and it returns 2. An entry that names a readonly
#       variable cannot take its value, so the start is refused: the variable is named on standard
#       error, nothing runs, and it returns 2. So does an exported variable that is still exported
#       after both steps.
#   broker_env_of PID [NAME=value...]
#       Sets BROKER_ENV to process PID's environment, one NAME=value entry each (/proc/PID/environ
#       is NUL-separated, so a value holding a space or a quote stays whole), with the entries
#       after PID last, so one of them replaces the copy of its name. An entry of PID's whose name
#       no shell can export (an exported function's BASH_FUNC_name%%) is left out of the copy.
#   with_broker_env COMMAND [ARG...]
#       exec_with_env with BROKER_ENV's entries: `( with_broker_env "$BROKER_BIN" ) &` starts a
#       broker with the environment broker_env_of read.
#   exec_env_entry WORD
#       Succeeds where WORD is a NAME=value entry with NAME a name the shell can export: the test
#       exec_with_env holds each entry to, broker_env_of each entry it copies, and
#       scripts/e2e/lib/rig.sh each --setting word of start_held and start_kept.

# Under xtrace (set -x) exec_with_env, broker_env_of and with_broker_env each turn tracing off as
# they start, since bash traces every expansion of a setting and each would show a secret, and turn
# it back on only when they return: a refusal, or an exec that failed (bash's execfail). An exec
# that succeeded leaves the started program with no shell to trace. A caller's own call line is
# traced before any of them runs, with whatever settings it names there, and so is the word a
# caller gives exec_env_entry, a test of that one word.

# exec_env_entry WORD: see the header.
exec_env_entry() { [[ $1 == *=* && ${1%%=*} =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; }

# exec_with_env NAME=value... -- COMMAND [ARG...]: see the header.
exec_with_env() {
  local exec_with_env_xtrace="" exec_with_env_status=0
  [[ $- != *x* ]] || { exec_with_env_xtrace=1 && { set +x; } 2>/dev/null; }
  exec_with_env_into "$@" || exec_with_env_status=$?
  [ -z "$exec_with_env_xtrace" ] || set -x
  return "$exec_with_env_status"
}

# exec_with_env_into is exec_with_env without the guard.
exec_with_env_into() {
  local -a exec_with_env_settings=() exec_with_env_names=()
  local exec_with_env_name exec_with_env_flags exec_with_env_entry exec_with_env_at
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    exec_with_env_settings+=("$1")
    shift
  done
  if [ "$#" -lt 2 ]; then
    printf '%s: exec_with_env: no -- COMMAND after the settings\n' "${0##*/}" >&2
    return 2
  fi
  shift
  for exec_with_env_at in "${!exec_with_env_settings[@]}"; do
    if ! exec_env_entry "${exec_with_env_settings[exec_with_env_at]}"; then
      printf '%s: refused to start %s: setting %s is no NAME=value with NAME a variable'\''s name (not shown: a setting may hold a secret)\n' \
        "${0##*/}" "$1" "$((exec_with_env_at + 1))" >&2
      return 2
    fi
  done
  mapfile -t exec_with_env_names < <(compgen -e)
  for exec_with_env_name in "${exec_with_env_names[@]}"; do
    unset "$exec_with_env_name" 2>/dev/null || true
  done
  # What is still exported is readonly, or a global an unset of a caller's local uncovered.
  mapfile -t exec_with_env_names < <(compgen -e)
  # shellcheck disable=SC2163 # each is a variable's name, whose export export -n takes off
  for exec_with_env_name in "${exec_with_env_names[@]}"; do
    export -n "$exec_with_env_name"
  done
  # shellcheck disable=SC2163 # each is an exported function's name, whose export export -n -f takes off
  while read -r _ exec_with_env_flags exec_with_env_name; do
    if [[ "$exec_with_env_flags" == *x* ]]; then export -n -f "$exec_with_env_name"; fi
  done < <(declare -F)
  mapfile -t exec_with_env_names < <(compgen -e)
  if [ "${#exec_with_env_names[@]}" -gt 0 ]; then
    printf '%s: refused to start %s: %s stayed exported, so it would reach it\n' \
      "${0##*/}" "$1" "${exec_with_env_names[*]}" >&2
    return 2
  fi
  for exec_with_env_entry in "${exec_with_env_settings[@]}"; do
    exec_with_env_name="${exec_with_env_entry%%=*}"
    # A readonly name is refused before export tries it: an assignment to a readonly variable ends
    # a shell under set -e, as each caller runs, even inside an if, so a failed export would end
    # the start with status 1 and no word of why. declare -p's flags carry an r for one.
    exec_with_env_flags="$(declare -p "$exec_with_env_name" 2>/dev/null)" || exec_with_env_flags=""
    exec_with_env_flags="${exec_with_env_flags#declare -}"
    if [[ "${exec_with_env_flags%% *}" == *r* ]]; then
      printf '%s: refused to start %s: %s is readonly in this shell, so it cannot take the value the start gives it\n' \
        "${0##*/}" "$1" "$exec_with_env_name" >&2
      return 2
    fi
    # shellcheck disable=SC2163 # each entry is NAME=value, which export sets as it exports
    export "$exec_with_env_entry"
  done
  exec "$@"
}

# broker_env_of PID [NAME=value...]: see the header. SHELLOPTS and BASHOPTS are left out of the
# copy: they are bash's own readonly variables, which a stack broker started from a shell that
# exported them carries, and which exec_with_env could not give a value, so it would refuse the
# start; a broker reads neither, and env -i, which once started these brokers, passed them as
# plain entries. So is an entry whose name no shell can export, an exported function's
# BASH_FUNC_name%% among them, which exec_with_env refuses and no broker reads.
broker_env_of() {
  local broker_env_of_xtrace="" broker_env_of_entry pid="$1"
  [[ $- != *x* ]] || { broker_env_of_xtrace=1 && { set +x; } 2>/dev/null; }
  shift
  BROKER_ENV=()
  while IFS= read -r -d '' broker_env_of_entry; do
    case "$broker_env_of_entry" in
      SHELLOPTS=* | BASHOPTS=*) ;;
      *)
        if exec_env_entry "$broker_env_of_entry"; then
          BROKER_ENV+=("$broker_env_of_entry")
        fi
        ;;
    esac
  done <"/proc/$pid/environ"
  BROKER_ENV+=("$@")
  [ -z "$broker_env_of_xtrace" ] || set -x
}

# with_broker_env COMMAND [ARG...]: see the header.
with_broker_env() {
  local with_broker_env_xtrace="" with_broker_env_status=0
  [[ $- != *x* ]] || { with_broker_env_xtrace=1 && { set +x; } 2>/dev/null; }
  exec_with_env "${BROKER_ENV[@]}" -- "$@" || with_broker_env_status=$?
  [ -z "$with_broker_env_xtrace" ] || set -x
  return "$with_broker_env_status"
}
