# shellcheck shell=bash

select_sessions() {
  local list=$1 refuse_with=$2 label named=" "
  local -a listed
  [[ "$list" =~ ^(pi|cc|codex)(,(pi|cc|codex))*$ ]] ||
    "$refuse_with" "--sessions takes pi, cc and codex separated by commas, not '$list'"
  IFS=, read -r -a listed <<<"$list"
  for label in "${listed[@]}"; do
    [[ "$named" != *" $label "* ]] ||
      "$refuse_with" "--sessions names $label more than once in '$list': name each session once"
    named+="$label "
  done
  selected_sessions=()
  for label in pi cc codex; do
    if [[ "$named" == *" $label "* ]]; then selected_sessions+=("$label"); fi
  done
}

selected() { [[ " ${selected_sessions[*]} " == *" $1 "* ]]; }
