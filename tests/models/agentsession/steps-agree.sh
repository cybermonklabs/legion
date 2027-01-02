#!/usr/bin/env bash
set -euo pipefail
file=${1:?usage: steps-agree.sh <protocol.qnt>}

branches() {
  local line b source=${2:-$file}
  local -a items
  line=$(grep -E "^[[:space:]]*action $1 = any \{.*\}[[:space:]]*$" "$source") || {
    echo "steps-agree.sh: no one-line 'action $1 = any { ... }' in $source" >&2
    return 2
  }
  line=${line#*\{}
  line=${line%\}*}
  IFS=, read -ra items <<<"$line"
  if (( ${#items[@]} > 0 )) && [[ -z ${items[-1]//[[:space:]]/} ]]; then
    unset 'items[-1]'
  fi
  for b in "${items[@]}"; do
    b=${b//[[:space:]]/}
    [[ $b =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || {
      echo "steps-agree.sh: $1 has a branch that is not an action name: '$b'" >&2
      return 2
    }
    echo "$b"
  done
}

read_list() {
  local list
  list=$(branches "$@") || exit 2
  [ -n "$list" ] || {
    echo "steps-agree.sh: $1 lists no branch" >&2
    exit 2
  }
  printf '%s\n' "$list"
}

same_set() {
  if [ "$(sort -u <<<"$2")" != "$(sort -u <<<"$3")" ]; then
    echo "steps-agree.sh: $1 differ:" >&2
    diff <(sort -u <<<"$2") <(sort -u <<<"$3") >&2 || true
    exit 1
  fi
}

progress_weights() {
  awk '
    found && !/^    / { exit }
    found { print }
    /^  action progressWeighted =$/ { found = 1 }
  ' "$1" | sed 's/P:://g'
}

check_progress_weights() {
  local -a choice
  local slots='^    nondet slot = 0\.to\(([1-9][0-9]*)\)\.oneOf\(\)$'
  local stop='^    if \(slot == 0 or \(stopPending and slot < ([1-9][0-9]*)\)\) stopProgress$'
  local recovery='^    else if \(slot < ([1-9][0-9]*) and unfinishedStarted\.exists\(c => records\.get\(c\) == "starting"\)\) driverStep$'
  local last
  mapfile -t choice <<<"$1"
  [[ ${#choice[@]} == 4 && ${choice[0]} =~ $slots ]] || return 1
  last=${BASH_REMATCH[1]}
  [[ ${choice[1]} =~ $stop && ${BASH_REMATCH[1]} -le $last ]] || return 1
  [[ ${choice[2]} =~ $recovery && ${BASH_REMATCH[1]} -le $last ]] || return 1
  [[ ${choice[3]} == '    else sessionProgress' ]]
}

# Print the definition of action $1 in file $2 on one line, at any indentation. It runs while a
# bracket it opened is still open, and over non-blank lines indented deeper than its first line.
# P::X becomes X unless X is one of the names in $3, which the log model defines itself, so a call
# that bypasses a log wrapper still differs. Text in string literals is kept, and a comma before
# a closing bracket is dropped.
action_text() {
  awk -v name="$1" -v keep=" ${3:-} " '
    function depth_of(s,   i, c, d, q) {
      d = 0
      q = 0
      for (i = 1; i <= length(s); i++) {
        c = substr(s, i, 1)
        if (c == "\"") q = !q
        else if (!q && (c == "{" || c == "(" || c == "[")) d++
        else if (!q && (c == "}" || c == ")" || c == "]")) d--
      }
      return d
    }
    function norm(s,   out, n, parts, i, seg, id, t) {
      n = split(s, parts, "\"")
      out = ""
      for (i = 1; i <= n; i++) {
        seg = parts[i]
        if (i % 2 == 0) {
          out = out "\"" seg "\""
          continue
        }
        gsub(/[ \t]+/, " ", seg)
        t = ""
        while (match(seg, /P::[A-Za-z_][A-Za-z0-9_]*/)) {
          id = substr(seg, RSTART + 3, RLENGTH - 3)
          t = t substr(seg, 1, RSTART - 1) (index(keep, " " id " ") ? "P::" id : id)
          seg = substr(seg, RSTART + RLENGTH)
        }
        t = t seg
        gsub(/ *, *\}/, " }", t)
        gsub(/ *\}/, " }", t)
        gsub(/ *, *\)/, ")", t)
        gsub(/ *\)/, ")", t)
        gsub(/ *\(/, "(", t)
        gsub(/\( */, "(", t)
        gsub(/ *, *\]/, "]", t)
        gsub(/ *\]/, "]", t)
        gsub(/\[ */, "[", t)
        out = out t
      }
      gsub(/^ +| +$/, "", out)
      return out
    }
    function indent_of(s) { match(s, /^[ \t]*/); return RLENGTH }
    function quotes_open(s,   n) { n = gsub(/"/, "\"", s); return n % 2 }
    found && (($0 ~ /^[ \t]*$/ && depth > 0) || indent_of($0) > ind || (depth > 0 && indent_of($0) == ind && $0 ~ /^[ \t]*[\}\)\]]/)) {
      if (quotes_open($0)) bad = 1
      text = text " " $0
      depth += depth_of($0)
      next
    }
    found { exit }
    $0 ~ "^[ \t]*action[ \t]+" name "([ \t]*:[ \t]*bool)?[ \t]*=" { found = 1; ind = indent_of($0); line = $0; sub(/^[^=]*=/, "", line); text = line; depth = depth_of(line); if (quotes_open(line)) bad = 1 }
    END { if (bad) exit 2; if (found) print norm(text) }
  ' "$2"
}

# Print the top-level branches of a one-line "any { a, b, ... }", one per line. A mismatched or
# unbalanced bracket, an unterminated string or an empty element at any depth exits 2.
any_branches() {
  awk '
    {
      s = $0
      if (s !~ /^any \{ .* \}$/) exit 2
      s = substr(s, 7, length(s) - 8)
      st = ""
      q = 0
      prev = ","
      cur = ""
      n = 0
      for (i = 1; i <= length(s); i++) {
        ch = substr(s, i, 1)
        if (ch == "\"") q = !q
        else if (!q && index("{([", ch)) st = st ch
        else if (!q && index("})]", ch)) {
          if (st == "" || substr(st, length(st)) != substr("{([", index("})]", ch), 1)) exit 2
          st = substr(st, 1, length(st) - 1)
        } else if (!q && ch == "," && index(",{([", prev)) exit 2
        if (!q && ch != " ") prev = ch
        if (ch == "," && st == "" && !q) {
          b[++n] = cur
          cur = ""
        } else cur = cur ch
      }
      if (st != "" || q) exit 2
      b[++n] = cur
      for (i = 1; i <= n; i++) {
        gsub(/^ +| +$/, "", b[i])
        if (b[i] == "") exit 2
        print b[i]
      }
    }
  '
}

# The lines of the module in file $1 that defines "action fault", the first such module.
fault_module() {
  awk '
    /^[ \t]*module[ \t]+[A-Za-z_][A-Za-z0-9_]*[ \t]*\{/ { n++ }
    { line[NR] = $0; mod[NR] = n }
    !set && /^[ \t]*action[ \t]+fault[ \t]*(:[ \t]*bool[ \t]*)?=/ { set = 1; want = n }
    END { if (!set) exit 2; for (i = 1; i <= NR; i++) if (mod[i] == want) print line[i] }
  ' "$1"
}

# The log model's branch for protocol fault action $1, given the log module's text $2: the
# action's name when the log module wraps it under the same name, else the protocol action's
# body, which the log model inlines. An action defined in neither place stands for itself, so a
# missing branch reports a mismatch.
fault_branch() {
  local text
  if grep -Eq "^[[:space:]]*action[[:space:]]+$1([^A-Za-z0-9_]|\$)" <<<"$2"; then
    printf '%s\n' "$1"
    return
  fi
  text=$(action_text "$1" "$file") || {
    echo "steps-agree.sh: $1 in $file has a string that does not end on its line" >&2
    return 2
  }
  printf '%s\n' "${text:-$1}"
}

fault=$(read_list fault) || exit 2
weighted=$(read_list faultWeighted) || exit 2
once=$(read_list stepOnce) || exit 2
sampled=$(read_list stepWeighted) || exit 2
same_set "fault and faultWeighted" "$fault" "$weighted"
same_set "stepOnce and {progress, fault}" "$once" $'progress\nfault'
same_set "stepWeighted and {progressWeighted, faultWeighted}" "$sampled" $'progressWeighted\nfaultWeighted'
weights=$(progress_weights "$file")
if ! check_progress_weights "$weights"; then
  echo 'steps-agree.sh: progressWeighted must always offer both progress groups' >&2
  exit 1
fi
session_progress=$(read_list sessionProgress) || exit 2
stop_progress=$(read_list stopProgress) || exit 2
progress=$(read_list progress) || exit 2
same_set "sampled progress and progress" "$session_progress"$'\n'"$stop_progress" "$progress"
if ! grep -Fxq driverStep <<<"$session_progress"; then
  echo 'steps-agree.sh: the extra driver choice must belong to sessionProgress' >&2
  exit 1
fi

if (( $# >= 4 )); then
  for group in sessionProgress stopProgress; do
    protocol=$(read_list "$group") || exit 2
    oracle=$(read_list "$group" "$4") || exit 2
    if [[ $protocol != "$oracle" ]]; then
      printf 'steps-agree.sh: protocol and log model weight %s differently\n' "$group" >&2
      exit 1
    fi
  done
  if [[ $weights != "$(progress_weights "$4")" ]]; then
    echo 'steps-agree.sh: protocol and log model weight progressWeighted differently' >&2
    exit 1
  fi
  oracle=$(read_list step "$4") || exit 2
  if [[ $sampled != "$(sed 's/^fault$/faultWeighted/' <<<"$oracle")" ]]; then
    echo 'steps-agree.sh: protocol and log model weight their steps differently' >&2
    exit 1
  fi
  log_module=$(fault_module "$4") || {
    echo "steps-agree.sh: $4 has no 'action fault'" >&2
    exit 2
  }
  log_names=$(awk '/^[ \t]*(pure[ \t]+)?(action|def|val|var|const|run|temporal)[ \t]+[A-Za-z_]/ { sub(/^[ \t]*(pure[ \t]+)?(action|def|val|var|const|run|temporal)[ \t]+/, ""); sub(/[^A-Za-z0-9_].*/, ""); printf "%s ", $0 }' <<<"$log_module")
  text=$(action_text fault /dev/stdin "$log_names" <<<"$log_module") || {
    echo "steps-agree.sh: $4's 'action fault' has a string that does not end on its line" >&2
    exit 2
  }
  oracle=$(any_branches <<<"$text") || {
    echo "steps-agree.sh: cannot read $4's 'action fault = any { ... }': missing, unbalanced or with an empty branch" >&2
    exit 2
  }
  [ -n "$oracle" ] || {
    echo "steps-agree.sh: $4 lists no fault branch" >&2
    exit 2
  }
  expected=$(for b in $weighted; do fault_branch "$b" "$log_module" || exit 2; done) || exit 2
  if [[ $(sort <<<"$oracle") != "$(sort <<<"$expected")" ]]; then
    echo 'steps-agree.sh: protocol and log model weight their faults differently:' >&2
    diff <(sort <<<"$expected") <(sort <<<"$oracle") >&2 || true
    exit 1
  fi
fi
echo "steps-agree.sh: stepOnce and stepWeighted take the same branches"

if (( $# != 1 )); then
  malformed_proof() {
    printf 'steps-agree.sh: %s\n' "$1" >&2
    exit 2
  }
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
