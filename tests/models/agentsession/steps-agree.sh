#!/usr/bin/env bash
# steps-agree.sh <protocol.qnt>: the proved step and the sampled step take the same branches.
# stepOnce must be `any { progress, fault }`, stepWeighted only progress and faultWeighted, and
# faultWeighted the branches of fault, a repeated branch only adding weight. Each of the four lists
# is one line of action names. Exits 1 naming the difference, and 2 when a list cannot be read or
# is empty, so that a list it did not read never reads as agreement.
set -euo pipefail
file=${1:?usage: steps-agree.sh <protocol.qnt>}

# branches <action>: the disjuncts of `action <action> = any { ... }`, one per line.
branches() {
  local line b
  line=$(grep -E "^[[:space:]]*action $1 = any \{.*\}[[:space:]]*$" "$file") || {
    echo "steps-agree.sh: no one-line 'action $1 = any { ... }' in $file" >&2
    return 2
  }
  line=${line#*\{}
  line=${line%\}*}
  for b in $(tr ',' ' ' <<<"$line"); do
    [[ $b =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || {
      echo "steps-agree.sh: $1 has a branch that is not an action name: $b" >&2
      return 2
    }
    echo "$b"
  done
}

# read_list <action>: its branches, or exit 2.
read_list() {
  local list
  list=$(branches "$1") || exit 2
  [ -n "$list" ] || {
    echo "steps-agree.sh: $1 lists no branch" >&2
    exit 2
  }
  printf '%s\n' "$list"
}

# same_set <label> <list a> <list b>
same_set() {
  if [ "$(sort -u <<<"$2")" != "$(sort -u <<<"$3")" ]; then
    echo "steps-agree.sh: $1 differ:" >&2
    diff <(sort -u <<<"$2") <(sort -u <<<"$3") >&2 || true
    exit 1
  fi
}

fault=$(read_list fault) || exit 2
weighted=$(read_list faultWeighted) || exit 2
once=$(read_list stepOnce) || exit 2
sampled=$(read_list stepWeighted) || exit 2
same_set "fault and faultWeighted" "$fault" "$weighted"
same_set "stepOnce and {progress, fault}" "$once" $'progress\nfault'
same_set "stepWeighted and {progress, faultWeighted}" "$sampled" $'progress\nfaultWeighted'
echo "steps-agree.sh: stepOnce and stepWeighted take the same branches"
