# shellcheck shell=bash

# Absolute and resolved, unlike the other libraries' directories: it becomes a PATH entry and the
# exported guard, which a child that changes directory must still find.
docker_call_dir=$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")") || return
docker_call_program=$docker_call_dir/docker-call.py
# Keep one guard on PATH when a rig starts another rig. Only the bounded
# Python runner skips this directory when it looks up the real Docker client.
if [[ -z ${LEGION_E2E_DOCKER_GUARD:-} || :${PATH:-}: != *":$LEGION_E2E_DOCKER_GUARD:"* ]]; then
  LEGION_E2E_DOCKER_GUARD=$docker_call_dir/docker-path
fi
if [[ ! -x $LEGION_E2E_DOCKER_GUARD/docker || ! -x $LEGION_E2E_DOCKER_GUARD/docker-compose ]]; then
  printf 'bounded call: Docker refusal programs are missing from %s\n' "$LEGION_E2E_DOCKER_GUARD" >&2
  return 1
fi
export LEGION_E2E_DOCKER_GUARD
case ${PATH:-} in
  "$LEGION_E2E_DOCKER_GUARD"|"$LEGION_E2E_DOCKER_GUARD":*) ;;
  *) export PATH="$LEGION_E2E_DOCKER_GUARD${PATH:+:$PATH}" ;;
esac
unset docker_call_dir

# Do not confuse the refusal program with an installed Docker client.
docker_client_on_path() {
  local client
  while IFS= read -r client; do
    if [[ -z ${LEGION_E2E_DOCKER_GUARD:-} || ! $client -ef $LEGION_E2E_DOCKER_GUARD/docker ]]; then
      return 0
    fi
  done < <(type -aP docker)
  return 1
}

docker_version_reported() {
  [[ $1 == *[![:space:]]* ]]
}

docker_call_require_python() {
  command -v python3 >/dev/null && [ -r "$docker_call_program" ] && return 0
  printf 'bounded call: python3 and %s are required\n' "$docker_call_program" >&2
  return 127
}

docker_call_signal() {
  # Bash may run the handler before the runner has started or while wait is returning.
  signals=$((signals + 1))
  if [ -z "$received" ]; then
    received=$1
    if [ -n "$control" ]; then printf '%s\n' "$received" >"$control/signal"; fi
  fi
}

docker_call_register() {
  local fd registered=0
  exec {fd}<"$rig_docker_registration_file" || return 1
  # Append to the opened inode, not a pathname the wait can seal by renaming it.
  # If the poll is still open after the append, its reader cannot miss this registration.
  if printf '%s\n' "$1" >>"/dev/fd/$fd" && [ "$rig_docker_registration_file" -ef "/dev/fd/$fd" ]; then
    registered=1
  fi
  exec {fd}<&-
  ((registered))
}

docker_call() {
  local seconds=$1 deadline_message=$2 control input pid status=0 before sig saved received='' signals=0 record
  local call identity handler
  local -A dispositions
  shift 2
  docker_call_unreported
  call=${1##*/}
  if [ "$call" = docker ] && [ "$#" -gt 1 ]; then call=$call/$2; fi
  docker_call_sequence=$((${docker_call_sequence:-0} + 1))
  identity=adapter.$BASHPID.$docker_call_sequence
  if [[ -n ${rig_docker_poll_id:-}${rig_docker_registration_file:-}${rig_docker_poll_result_file:-}${rig_docker_registration_error_fd:-} ]]; then
    local registration_fd=${rig_docker_registration_error_fd:-}
    if [[ ! $registration_fd =~ ^[0-9]+$ || ! -p /dev/fd/$registration_fd ]]; then
      return "$docker_call_status"
    fi
    identity=${rig_docker_poll_id:-}.$BASHPID.$docker_call_sequence
    if [[ -z ${rig_docker_poll_id:-} || -z ${rig_docker_registration_file:-} || ! -f ${rig_docker_poll_result_file:-} ]] ||
      ! docker_call_register "$identity"; then
      if ! read -t 0 -u "$registration_fd"; then
        printf '\n' >&"$registration_fd"
      fi
      return "$docker_call_status"
    fi
  fi
  if ! docker_call_require_python; then
    docker_call_how=launch docker_call_status=127
    docker_call_publish "$identity" "$seconds" "$call"
    return "$docker_call_status"
  fi
  if ! control=$(mktemp -d "${TMPDIR:-/tmp}/legion-call.XXXXXXXX"); then
    docker_call_how=launch docker_call_status=125
    docker_call_publish "$identity" "$seconds" "$call"
    return "$docker_call_status"
  fi
  if ! { exec {input}<&0; } 2>/dev/null && ! exec {input}</dev/null; then
    rmdir -- "$control"
    docker_call_how=launch docker_call_status=125
    docker_call_publish "$identity" "$seconds" "$call"
    return "$docker_call_status"
  fi
  # The caller's handlers, read back from control files: a command substitution forks once for each.
  if ! { trap -p HUP >"$control/trap.HUP" && trap -p INT >"$control/trap.INT" && trap -p TERM >"$control/trap.TERM"; }; then
    rm -f -d -- "$control/trap.HUP" "$control/trap.INT" "$control/trap.TERM" "$control"
    exec {input}<&-
    docker_call_how=launch docker_call_status=125
    docker_call_publish "$identity" "$seconds" "$call"
    return "$docker_call_status"
  fi
  for sig in HUP INT TERM; do
    saved=
    IFS= read -r -d '' saved <"$control/trap.$sig" || :
    saved=${saved%$'\n'}
    dispositions[$sig]=$saved
    case $saved in
      "trap -- '' SIG$sig") printf '%s\n' "$sig" >>"$control/ignored" ;;
      *) trap "docker_call_signal $sig" "$sig" ;;
    esac
  done
  # -S: the runner needs only the standard library, so each call skips site and a caller's sitecustomize.
  python3 -S "$docker_call_program" "$seconds" "$control" "$deadline_message" "$@" <&"$input" {input}<&- &
  pid=$!
  exec {input}<&-
  # An interrupted wait returns before the runner has stopped the client. The redirection hides
  # only Bash's report if the runner itself was killed, not diagnostics from the runner.
  while :; do
    before=$signals
    status=0
    { wait "$pid" || status=$?; } 2>/dev/null
    [ "$before" != "$signals" ] || break
  done
  docker_call_status=$status
  if docker_call_read_wire "$control/result" record &&
    docker_call_decode "${record%$'\n'}" "${control##*/}" "$status"; then
    :
  else
    if (( status >= 128 )); then
      printf 'bounded call: runner exited without reporting child cleanup\n' >&2 || true
    fi
    if (( status == 0 )); then docker_call_status=125; fi
  fi
  if [ -n "$received" ]; then
    docker_call_how=interrupt rig_docker_complete=no
    case $received in HUP) docker_call_status=129 ;; INT) docker_call_status=130 ;; TERM) docker_call_status=143 ;; esac
  fi
  docker_call_publish "$identity" "$seconds" "$call"
  # The restored handler may exit the caller. Defer it until the control files are gone.
  local cleanup=$control
  control=
  rm -f -d -- "$cleanup/result" "$cleanup/result.tmp" "$cleanup/signal" "$cleanup/ignored" \
    "$cleanup/trap.HUP" "$cleanup/trap.INT" "$cleanup/trap.TERM" "$cleanup"
  for sig in HUP INT TERM; do
    saved=${dispositions[$sig]}
    if [ -n "$saved" ]; then
      # `trap -p` prints trap -- 'HANDLER' SIGNAME, quoting each ' of HANDLER as '\''; undo that
      # rather than evaluate the line.
      handler=${saved#"trap -- '"}
      handler=${handler%"' SIG$sig"}
      trap -- "${handler//"'\''"/"'"}" "$sig"
    else
      trap -- - "$sig"
    fi
  done
  if [ -n "$received" ]; then
    # A returning caller trap can run another call and replace the shell's result.
    local saved_status=$docker_call_status saved_how=$docker_call_how saved_output=$docker_call_output
    local saved_complete=$rig_docker_complete saved_reason=$rig_docker_reason
    local saved_id=${docker_call_id-} had_id=${docker_call_id+x}
    kill -s "$received" "$BASHPID"
    docker_call_status=$saved_status docker_call_how=$saved_how docker_call_output=$saved_output
    rig_docker_complete=$saved_complete rig_docker_reason=$saved_reason
    if [ -n "$had_id" ]; then docker_call_id=$saved_id; else unset -v docker_call_id; fi
  fi
  return "$docker_call_status"
}

docker_call_unreported() {
  docker_call_how=unknown docker_call_output=lost:stdout,stderr docker_call_status=125
  rig_docker_complete=no rig_docker_reason=unknown
}

docker_call_read_wire() {
  local wire
  [ -r "$1" ] || return 1
  # Bash discards NULs. Mark forbidden bytes before capture and check the reader's status.
  # The final dot keeps command substitution from stripping the record's trailing newline.
  # Keep the input opener alive while tr reads; procfs files can depend on its address space.
  wire=$(
    { LC_ALL=C tr -c 'a-zA-Z0-9.,:/_+ \n-' '!' && printf '.'; } <"$1"
  ) || return 1
  wire=${wire%.}
  [[ $wire != *'!'* && ( -z $wire || $wire == *$'\n' ) ]] || return 1
  printf -v "$2" '%s' "$wire"
}

docker_call_decode() {
  local record=$1 expected_id=$2 expected_status=$3 id how output status complete joined
  local -a fields
  # v1 ID HOW OUTPUT STATUS COMPLETE. No capture group: the source scan reads BASH_REMATCH's values
  # by index across every file. Each format rule is one check below.
  IFS=' ' read -r -a fields <<<"$record" || return 1
  # One line, one space between fields and none outside: the fields joined by one space give back
  # the record.
  printf -v joined '%s ' "${fields[@]}"
  [[ ${joined% } == "$record" ]] || return 1
  ((${#fields[@]} == 6)) || return 1
  [[ ${fields[0]} == v1 ]] || return 1
  id=${fields[1]} how=${fields[2]} output=${fields[3]} status=${fields[4]} complete=${fields[5]}
  [[ $id =~ ^[a-zA-Z0-9.-]{1,64}$ ]] || return 1
  case $how in exit | signal | deadline | interrupt | launch | unknown) ;; *) return 1 ;; esac
  case $output in complete | lost:stdout | lost:stderr | lost:stdout,stderr) ;; *) return 1 ;; esac
  [[ $status == 0 || $status =~ ^[1-9][0-9]{0,2}$ ]] || return 1
  case $complete in yes | no) ;; *) return 1 ;; esac
  [[ -z $expected_id || $id == "$expected_id" ]] || return 1
  [[ -z $expected_status || $status == "$expected_status" ]] || return 1
  ((status <= 255)) || return 1
  [[ $output == complete || $status != 0 ]] || return 1
  case $how in
    signal) ((status >= 129 && status <= 192)) || return 1 ;;
    deadline) [[ $status == 137 ]] || return 1 ;;
    interrupt) [[ $status == 129 || $status == 130 || $status == 143 ]] || return 1 ;;
    launch) [[ $output == lost:stdout,stderr && ( $status == 125 || $status == 126 || $status == 127 ) ]] || return 1 ;;
    unknown) [[ $output == lost:stdout,stderr ]] || return 1 ;;
  esac
  if [[ $how == exit && $output == complete ]]; then
    [[ $complete == yes ]] || return 1
  else
    [[ $complete == no ]] || return 1
  fi
  docker_call_id=$id docker_call_how=$how docker_call_output=$output docker_call_status=$status
  rig_docker_complete=$complete
}

docker_call_publish() {
  local identity=$1 seconds=$2 call=$3 bound_name=${docker_call_bound_name:--} status=$docker_call_status
  local file=${rig_docker_poll_result_file:-}
  local token='^[a-zA-Z0-9_/.-]{1,64}$'
  rig_docker_reason="$docker_call_how, output $docker_call_output"
  [ -n "$file" ] || return 0
  [[ $seconds =~ ^[0-9.eE+-]{1,24}$ ]] || seconds=-
  [[ $call =~ $token ]] || call=command
  [[ $bound_name =~ $token ]] || bound_name=-
  if ! printf 'v1 %s %s %s %s %s %s %s %s\n' "$identity" "$docker_call_how" "$docker_call_output" \
    "$docker_call_status" "$rig_docker_complete" "$seconds" "$call" "$bound_name" >>"$file"; then
    docker_call_unreported
    if ((status != 0)); then docker_call_status=$status; fi
  fi
}

docker_call_poll_failure() {
  local file=$1 registration=$2 scope=$3 journal starts line id record bound call bound_name joined
  local -a fields
  local docker_call_id docker_call_how docker_call_output docker_call_status rig_docker_complete
  local identity_grammar='^[a-zA-Z0-9.-]{1,64}$'
  local -A pending=()
  if read -t 0 -u "$rig_docker_registration_error_fd"; then
    until_true_stop="could not register a Docker call"
    return 0
  fi
  if ! docker_call_read_wire "$registration" starts || ! docker_call_read_wire "$file" journal; then
    until_true_stop="could not read the Docker call registrations or results"
    return 0
  fi
  if [ -n "$starts" ]; then
    while IFS= read -r id; do
      if [[ ! $id =~ $identity_grammar || $id != "$scope".* || ${pending[$id]+present} ]]; then
        until_true_stop="invalid Docker call registration"
        return 0
      fi
      pending[$id]=1
    done <<<"${starts%$'\n'}"
  fi
  if [ -n "$journal" ]; then
    while IFS= read -r line; do
      # A decoded record's six fields, then BOUND CALL BOUND_NAME. Each format rule is one check: the
      # fields joined by one space give back the line, there are nine, and each has its alphabet.
      IFS=' ' read -r -a fields <<<"$line"
      printf -v joined '%s ' "${fields[@]}"
      if [[ ${joined% } != "$line" ]] || ((${#fields[@]} != 9)) || [[ ${fields[0]} != v1 ||
        ! ${fields[1]} =~ ^[a-zA-Z0-9.-]{1,64}$ || ! ${fields[2]} =~ ^[a-z]+$ ||
        ! ${fields[3]} =~ ^[a-z:,]+$ || ! ${fields[4]} =~ ^[0-9]{1,3}$ ||
        (${fields[5]} != yes && ${fields[5]} != no) || ! ${fields[6]} =~ ^[0-9.eE+-]{1,24}$ ||
        ! ${fields[7]} =~ ^[a-zA-Z0-9_/.-]{1,64}$ || ! ${fields[8]} =~ ^[a-zA-Z0-9_/.-]{1,64}$ ]]; then
        until_true_stop="could not read the Docker call result"
        return 0
      fi
      record="${fields[0]} ${fields[1]} ${fields[2]} ${fields[3]} ${fields[4]} ${fields[5]}"
      bound=${fields[6]} call=${fields[7]} bound_name=${fields[8]}
      if ! docker_call_decode "$record" '' '' || [[ ! ${pending[$docker_call_id]+present} ]]; then
        until_true_stop="invalid or unmatched Docker call result"
        return 0
      fi
      unset "pending[$docker_call_id]"
      if [ "$rig_docker_complete" != yes ]; then
        until_true_stop="${call//\// }: $docker_call_how (output $docker_call_output, status $docker_call_status, bound $bound s)"
        if [ "$bound_name" != - ]; then until_true_stop+=" ($bound_name)"; fi
        return 0
      fi
    done <<<"${journal%$'\n'}"
  fi
  if [[ ${pending[*]-} ]]; then
    until_true_stop="a registered Docker call has no result"
    return 0
  fi
  return 1
}
