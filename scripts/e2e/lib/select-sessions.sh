# shellcheck shell=bash
# The --sessions grammar of envoy-session-delivery.sh and of relay-too-large-sessions.sh, which
# hands its list on to the harness as the harness's own --sessions: pi, cc and codex, each named
# once, separated by commas. Each script keeps its own default list and its own refusal function,
# which select_sessions calls, and the harness its own rule of which sets only --serve takes.
# Sourced, never run: it defines select_sessions and selected, and reads nothing of its caller's
# but the array it fills.

# select_sessions LIST REFUSE: fills the array selected_sessions with the sessions LIST names, in
# the order the harness starts them (pi, cc, codex), whatever order LIST gives. A LIST that is not
# pi, cc and codex separated by single commas, or that names a session twice, is refused with
# REFUSE, the caller's function that prints its one argument and exits. The array is
# selected_sessions, never `sessions`: envoy-session-delivery.sh's table reads fill a variable of
# that name.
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

# selected LABEL: --sessions names the session LABEL.
selected() { [[ " ${selected_sessions[*]} " == *" $1 "* ]]; }
