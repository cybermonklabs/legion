#!/usr/bin/env bash
set -euo pipefail

here=$(dirname -- "${BASH_SOURCE[0]}")
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$here/process-tree.sh"

parent=$$
function [ {
  if [[ $1 == '!' && $2 == -e && $3 == "/proc/$parent/task/$parent/children" ]]; then
    return 0
  fi
  builtin [ "$@"
}

pgrep() {
  [[ $# == 2 && $1 == -P && $2 == "$parent" ]] || return 2
  [[ -z $pgrep_rows ]] || printf '%s\n' "$pgrep_rows"
  return "$pgrep_status"
}

expect() {
  local expected=$1 actual
  shift
  actual=$("$@") || { printf '%s failed: %s\n' "$*" "$actual" >&2; exit 1; }
  [[ $actual == "$expected" ]] || {
    printf '%s returned %q, want %q\n' "$*" "$actual" "$expected" >&2
    exit 1
  }
}

pgrep_status=0
pgrep_rows=$'303\n101\n303\n202\n101'
expect $'303\n101\n202' proc_children "$parent"
pgrep_rows=$(printf '%s\n%s' "$$" "$$")
expect "$$" child_of "$parent"
expect "$$" child_running "$parent" "$(readlink "/proc/$$/exe")"

pgrep_rows= pgrep_status=1
expect '' proc_children "$parent"

pgrep_status=3
status=0
error=$(proc_children "$parent" 2>&1) || status=$?
if [[ $status != 2 || $error != *'exited 3'* ]]; then
  printf 'proc_children returned %s and %q, want status 2 and a pgrep exit 3 diagnostic\n' "$status" "$error" >&2
  exit 1
fi
printf '%s\n' 'proc_children fallback and both callers passed'
