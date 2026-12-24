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

# The manifest chooses the preservation selectors. Each is a disjunction of unmodified named
# actions in the same protocol instance; sorted lists retain duplicates, so overcoverage fails.
if (( $# != 1 )); then
  malformed_proof() {
    printf 'steps-agree.sh: %s\n' "$1" >&2
    exit 2
  }
  # The two driver selectors preserve the original nondeterministic scopes. Read its
  # one-line calls and its nested choice of a call, without accepting unexamined guards.
  driver_branches() {
    local name=$1 source=$2 prefix=$3 block i line
    local -a rows
    local ordinary="^      ${prefix}([A-Za-z_][A-Za-z0-9_]*)\\(d\\),?$"
    local calls="      any { ${prefix}sendRun(d, c), ${prefix}sendKill(d, c), ${prefix}settleLostRun(d, c) }"
    block=$(awk -v name="$name" '$0 == "  action " name " =" { found=1; next } found { print } found && /^    }$/ { exit }' <<<"$source")
    mapfile -t rows <<<"$block"
    [[ ${#rows[@]} -ge 4 && ${rows[0]} == '    nondet d = DRIVERS.oneOf()' && ${rows[1]} == '    any {' && ${rows[-1]} == '    }' ]] ||
      malformed_proof "$name must choose d from DRIVERS and list driver actions"
    for ((i = 2; i < ${#rows[@]} - 1; i++)); do
      line=${rows[i]}
      if [[ $line =~ $ordinary ]]; then
        printf '%s\n' "${BASH_REMATCH[1]}"
      elif [[ $line == '      nondet c = CALLS.oneOf()' && ( ${rows[i+1]} == "$calls" || ${rows[i+1]} == "$calls," ) ]]; then
        printf '%s\n' sendRun sendKill settleLostRun
        i=$((i + 1))
      else
        malformed_proof "$name has an unrecognized driver branch: '$line'"
      fi
    done
  }
  model=${2:?expected inductive model file}
  manifest=${3:?expected model manifest}
  entry=$(jq -ce '.models[] | select(.id == "agentsession") | .depths.ci' "$manifest")
  module=$(jq -er '.inductive.module' <<<"$entry")
  inv=$(jq -er '.inductive.invariant' <<<"$entry")
  proof=$(awk -v module="$module" '$0 == "module " module " {" { inside=1 } inside { print } inside && /^}$/ { exit }' "$model")
  grep -Fxq '  action step = P::stepOnce' <<<"$proof" || malformed_proof "$module must define step as P::stepOnce"
  grep -Fxq "  action proofAssume = $inv" <<<"$proof" || malformed_proof "$module must define proofAssume as $inv"
  selectors=$(jq -er '[.legs[] | select(.part == "inductive" and .obligation == "preserve") | .step] | select(length > 0)[]' <<<"$entry") ||
    malformed_proof 'expected at least one preservation selector in the manifest'
  covered=()
  driver_covered=()
  driver_groups=0
  while IFS= read -r name; do
    [[ $name =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || malformed_proof "expected a selector action name, got '$name'"
    if grep -Fxq "  action $name =" <<<"$proof"; then
      group=$(driver_branches "$name" "$proof" 'P::')
      mapfile -t part_driver_branches <<<"$group"
      driver_covered+=("${part_driver_branches[@]}")
      driver_groups=$((driver_groups + 1))
      continue
    fi
    line=$(grep -E "^  action $name = any \{.*\}$" <<<"$proof") || {
      echo "steps-agree.sh: missing preservation selector $name in $module" >&2
      exit 2
    }
    line=${line#*\{}
    line=${line%\}}
    read -r -a branches_for_part <<<"${line//,/ }"
    [[ ${#branches_for_part[@]} -gt 0 ]] || malformed_proof "$name must list at least one protocol action"
    for action in "${branches_for_part[@]}"; do
      [[ $action =~ ^P::[A-Za-z_][A-Za-z0-9_]*$ ]] || malformed_proof "$name must list protocol actions as P::action, got '$action'"
      covered+=("${action#P::}")
    done
  done <<<"$selectors"
  (( driver_groups == 2 )) || malformed_proof 'expected two preservation selectors for driverStep'
  driver=$(driver_branches driverStep "$(cat "$file")" '')
  diff -u <(sort <<<"$driver") <(printf '%s\n' "${driver_covered[@]}" | sort) || {
    echo 'steps-agree.sh: driver selectors must cover every driverStep branch exactly once' >&2
    exit 1
  }
  covered+=(driverStep)
  progress=$(read_list progress) || exit 2
  diff -u <(printf '%s\n' "$progress" "$fault" | sort) <(printf '%s\n' "${covered[@]}" | sort) || {
    echo "steps-agree.sh: preservation selectors must cover every stepOnce branch exactly once" >&2
    exit 1
  }
  echo "steps-agree.sh: preservation selectors cover every stepOnce branch exactly once"
fi
