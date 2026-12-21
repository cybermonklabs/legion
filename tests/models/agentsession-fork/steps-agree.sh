#!/usr/bin/env bash
# The sampled step may repeat a branch, but it may not add or remove a transition.
set -euo pipefail
file=${1:?usage: steps-agree.sh <protocol.qnt>}

read_list() {
  local line word
  local -a words
  line=$(grep -E "^[[:space:]]*action $1 = any \{.*\}[[:space:]]*$" "$file") || {
    echo "steps-agree.sh: no one-line 'action $1 = any { ... }' in $file" >&2
    return 2
  }
  line=${line#*\{}
  line=${line%\}*}
  read -ra words <<< "${line//,/ }"
  if ((${#words[@]} == 0)); then
    echo "steps-agree.sh: $1 lists no branch" >&2
    return 2
  fi
  for word in "${words[@]}"; do
    [[ $word =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || {
      echo "steps-agree.sh: $1 has a branch that is not an action name: $word" >&2
      return 2
    }
    printf '%s\n' "$word"
  done
}

same_set() {
  if [ "$(sort -u <<<"$2")" != "$(sort -u <<<"$3")" ]; then
    echo "steps-agree.sh: $1 differ:" >&2
    diff <(sort -u <<<"$2") <(sort -u <<<"$3") >&2 || true
    exit 1
  fi
}

read_unique() {
  local branches
  branches=$(read_list "$1") || return 2
  if [ "$(sort <<<"$branches")" != "$(sort -u <<<"$branches")" ]; then
    echo "steps-agree.sh: $1 repeats a branch" >&2
    return 1
  fi
  printf '%s\n' "$branches"
}

read_unique progress >/dev/null || exit "$?"
fault=$(read_unique fault) || exit "$?"
weighted=$(read_list faultWeighted) || exit 2
once=$(read_unique stepOnce) || exit "$?"
sampled=$(read_list stepWeighted) || exit 2
same_set 'fault and faultWeighted' "$fault" "$weighted"
same_set 'stepOnce and {progress, fault}' "$once" $'progress\nfault'
same_set 'stepWeighted and {progress, faultWeighted}' "$sampled" $'progress\nfaultWeighted'
echo 'steps-agree.sh: stepOnce and stepWeighted take the same branches'
