# shellcheck shell=bash


exec_env_entry() { [[ $1 == *=* && ${1%%=*} =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; }

exec_with_env() {
  local exec_with_env_xtrace="" exec_with_env_status=0
  [[ $- != *x* ]] || { exec_with_env_xtrace=1 && { set +x; } 2>/dev/null; }
  exec_with_env_into "$@" || exec_with_env_status=$?
  [ -z "$exec_with_env_xtrace" ] || set -x
  return "$exec_with_env_status"
}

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

with_broker_env() {
  local with_broker_env_xtrace="" with_broker_env_status=0
  [[ $- != *x* ]] || { with_broker_env_xtrace=1 && { set +x; } 2>/dev/null; }
  exec_with_env "${BROKER_ENV[@]}" -- "$@" || with_broker_env_status=$?
  [ -z "$with_broker_env_xtrace" ] || set -x
  return "$with_broker_env_status"
}
