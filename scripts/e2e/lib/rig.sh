# shellcheck shell=bash disable=SC2154 # the variables below are the caller's (see the header)
# The host-side rig helpers a stage proof shares: bounded waits, ports, the processes the run starts,
# and their teardown. Everything they touch is the run's own — its work directory, its processes,
# and the ports the kernel chose for it.
#
# Sourced, never run. The caller sets
#   root           the checkout
#   work           the run's scratch directory; every process that carries the run's mark, which
#                  the caller exports as LEGION_E2E_RUN=$work (run_marks, lib/process-tree.sh),
#                  belongs to the run
#   evidence       the evidence directory; each service started by start_process logs to
#                  $evidence/logs/<name>.log
#   timeout_hook   empty, or a function a timed-out until_true runs before it fails
# and defines note and fail (which exits). A production guard that finds a violation writes it to
# $evidence/pane-endpoint-violation.txt, and the next bounded wait aborts naming it.
#
# Under the stage scripts' pipefail, an early-exiting consumer — `head -N`, `grep -q`, a
# `while … break` — never sits downstream of a live producer (kubectl, gh, jj): the producer's
# SIGPIPE (141) becomes the pipeline's status the moment the consumer stops reading, and the
# assertion dies on a correct system. Ask the producer for the bounded output (`--limit 1`, `--jq`)
# or capture its whole output first and judge the variable; a `| head -1` is safe only inside a
# `fail` message, guarded by `|| true`, or on a local-file grep whose few lines fit the pipe buffer.
#
# A run has several trees live at once, in one namespace and in clones that fetch every branch, so
# every read of tree state scopes to the tree under test: a jj revset is intersected with that
# tree's own chain (`& ::<its pull request's head>`, `@|@-` of its workspace), a kubectl selector
# carries its issue, tree or role label, and a daemon-log read is keyed by its sandbox and role. A
# query over the whole repository or namespace answers for whichever tree acted last, and "the
# newest" is a sibling's as soon as two trees act within the same minute. A deliberately run-wide
# read — every pod's shape, the admission cap, a negative over the whole log — says so in its comment.

# real_bin_path DEST NAME... symlinks DEST/NAME to the real NAME binary mise resolves for the
# caller's own environment, for every NAME given, and prints DEST. The daemon and every pane it
# launches run with HOME relocated to the run's own isolated home (make_omp_home,
# lib/omp-home.sh), which hides mise's global config from the dotfiles jj shim: it searches PATH
# for mise's own shim first and, under a HOME mise has no pin for, gets handed the call straight
# back — jj is unusable inside a pane until this is worked around. A caller puts this directory on
# the daemon's own PATH behind the daemon's launcher directory, which must lead it (legion_path),
# so the daemon and every pane it spawns use it:
# `PATH="$(legion_path "$state_dir" "$(real_bin_path "$work/realbin" gh jj tmux):$PATH")"`. PATH reaches
# every pane, which inherits the daemon's own environment less the names Legion owns
# (PaneEnvironment, packages/daemon/internal/runtime/tmux/environment.go). gh still needs this
# directory too: resolveTools runs in the daemon's own process, under the same relocated HOME, and
# the dotfiles gh shim hits mise's own shim-recursion guard there the same way jj's shim loops —
# without this, the daemon itself has no real gh to resolve at all. A pane's own gh is the daemon's
# wrapper (legion gh, LEGION_GH_PATH), which resolves "the real gh" by walking its own PATH past
# the launcher directory (resolveTools, packages/daemon/internal/daemon/tools.go) — so this
# directory's gh is what LEGION_GH_PATH ends up naming, one step removed from a pane's own PATH
# lookup, not instead of it. jj has no such wrapper and keeps resolving through this directory
# directly. tmux needs it for the daemon itself: the daemon runs the tmux LEGION_TMUX_PATH names,
# else the first tmux on its own PATH past the launcher directory, and it runs it with the pane
# environment, which carries the run's own relocated HOME. Run from a directory under the
# operator's real HOME, a dotfiles or mise shim's tmux then finds that HOME's mise config as a
# parent directory's config with no trust record and exits with status 1. The daemon's boot reads
# that as a failed scrub of its private server's environment, so boot refuses.
# Where mise pins no NAME, as on a host whose mise pins none of these tools, such as a Legion issue
# pod, DEST/NAME links to the first NAME on PATH that is the program itself (first_native,
# lib/process-tree.sh). Such a host's real binaries are on PATH behind wrapper scripts of the same
# name (a pod's /opt/legion/bin/gh and jj), and a script first on the daemon's PATH past its
# launcher directory is what this directory keeps from it: boot refuses a gh that is a script
# (RefuseScriptGH, packages/daemon/internal/daemon/tools.go). mise pins no NAME where `mise which
# NAME` fails saying "NAME is not a mise bin" and `mise ls --current --missing` names no pin mise
# has not installed: mise (2026.8.12) says the same words for a pin it has not installed, which may
# be NAME's. Every other failure of `mise which NAME`, as under a config mise does not trust or
# cannot read, stops the run naming NAME and mise's own words, and so does a pin not installed,
# with no link made: a host whose mise pins NAME never takes another NAME. mise's stderr goes to
# $work/real-bin-path.err, never into a link, whose target is what mise prints on stdout. It fails,
# naming both reasons, where mise pins no NAME and no NAME on PATH is the program itself.
real_bin_path() {
  local dest=$1 name target said missing
  shift
  mkdir -p "$dest"
  for name in "$@"; do
    if ! target=$(mise which "$name" 2>"$work/real-bin-path.err"); then
      said=$(<"$work/real-bin-path.err")
      said=${said//$'\n'/; }
      [[ $said == *"mise ERROR $name is not a mise bin."* ]] ||
        fail "real_bin_path: mise which $name failed: ${said:-mise said nothing on stderr}"
      missing=$(mise ls --current --missing 2>"$work/real-bin-path.err") ||
        fail "real_bin_path: mise which $name failed ($said), and mise ls --current --missing, which names the pins mise has not installed, failed: $(<"$work/real-bin-path.err")"
      [ -z "$missing" ] ||
        fail "real_bin_path: mise which $name failed ($said), and mise pins tools it has not installed, any of which may be $name's (mise install installs them): ${missing//$'\n'/; }"
      target=$(first_native "$name") ||
        fail "real_bin_path: mise which $name failed, as mise pins no $name ($said), and $target"
    fi
    ln -sfn "$target" "$dest/$name"
  done
  printf '%s\n' "$dest"
}

# legion_path STATE_DIR [PATH] prints the PATH a daemon whose `state_dir` is STATE_DIR starts
# under: the launcher directory under it, `<state_dir>/bin`, and then PATH, the caller's own $PATH
# where it names none. A tmux daemon's boot refuses a PATH that does not lead with that directory,
# and so does `legion config check` (tmux.CheckLauncherFirst,
# packages/daemon/internal/runtime/tmux/launcherpath.go): every pane's gh, git and jj are the
# wrappers the daemon writes there, and an agent finds them on PATH. The directory need not exist
# yet — the first boot of a deployment writes it — so this makes nothing.
#
# A `runtime.tmux.pane_env` PATH is held to the same rule, so a proof that writes one writes it
# from here too. Every other entry is kept as it is, this run's real binaries among them
# (real_bin_path), which stay ahead of the machine's own.
legion_path() {
  printf '%s\n' "$1/bin:${2-$PATH}"
}

# until_true SECONDS DESCRIPTION COMMAND... — all synchronization has a bounded named wait. It
# polls COMMAND every half second until SECONDS of wall time have passed, each poll's own run
# included, and says what it waits for on entry and every 60 s while it does (polls and seconds),
# so a healthy wait and a stall read differently to anyone watching a run's output. A poll that
# never returns would hold the wait past its bound, so a caller's remote calls carry their own
# timeouts.
#
# A caller that sets until_true_deadline (a value of $SECONDS) bounds every wait by the time left
# until it instead of by SECONDS: a test row of this lib waits on a kernel event (an exit, a zombie)
# that a loaded host can take longer than a proof's seconds to deliver, and its one bound on a hang
# is the row's own. No proof sets it.
until_true() {
  # Its time of entry is `began`, not `started`: a caller's `fail` exits inside this function, so
  # the caller's EXIT trap runs where these locals hide the caller's variables of the same names,
  # and a test harness's trap that stops each pid of its `started` array read this number instead
  # and left every process the failed row had started running.
  local limit=$1 what=$2 polls=0 began=$SECONDS beat=$SECONDS
  shift 2
  if [ -n "${until_true_deadline:-}" ]; then limit=$((until_true_deadline - SECONDS)); fi
  note "waiting up to ${limit}s for $what"
  while ((SECONDS - began < limit)); do
    [ ! -s "$evidence/pane-endpoint-violation.txt" ] || fail "ABORT: $(cat "$evidence/pane-endpoint-violation.txt")"
    polls=$((polls + 1))
    if "$@" >/dev/null 2>&1; then return 0; fi
    if ((SECONDS - beat >= 60)); then
      beat=$SECONDS
      note "still waiting for $what: poll $polls, $((SECONDS - began))s of ${limit}s"
    fi
    sleep 0.5
  done
  # One poll at the bound itself, so a wait whose condition holds when the time is up, or whose
  # deadline had passed before it began, still succeeds rather than failing unread.
  polls=$((polls + 1))
  if "$@" >/dev/null 2>&1; then return 0; fi
  if [ -n "$timeout_hook" ]; then "$timeout_hook" || true; fi
  fail "timed out after ${limit}s ($polls polls) waiting for $what"
}

# lib/loopback-dsn.sh holds require_loopback_dsn and run_database_url, the two helpers a proof
# that writes a PostgreSQL server reads its caller's DSN with, and the one copy of why they ask
# libpq. It needs nothing of this rig's, and envoy-session-delivery.sh sources it without this
# file.
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"

# A service the run starts serves on a port the kernel chose, held from that choice until the
# service serves on it, so no other process can take it in between (lib/held-port.py). A port
# picked free and passed by number could be taken before the service binds it. Each helper below
# starts its process with start_process (the service's log, <NAME>_pid) and keeps its port file
# and keeper socket in $work.

# shellcheck source-path=SCRIPTDIR source=port-file.sh
. "$root/scripts/e2e/lib/port-file.sh"

# A setting a start gives a service through that start's own arguments (`env -i NAME=value`,
# `python3 held-port.py … -- env NAME=value`) is in /proc/<pid>/cmdline, which every user of the
# machine reads for as long as the process runs, and in the helper's too until it execs. A
# password, a token or a key goes through the environment instead: start_with_settings below
# starts a service with exactly the settings it names and nothing else of this shell's, and
# held-port.py's --pass names the ones it hands on. packages/envoy/scripts/lib/exec-env.sh holds
# the exec, which the brokers of packages/envoy/scripts use too.
#
# It is read at the first start that needs it, not here: a caller that sources this file from a
# tree holding only scripts/e2e (the skill-scenarios rig's own copies) still gets every other
# helper, and a root that is no checkout is still named by the caller's own check rather than by
# a sourcing failure. A start that needs it and cannot read it fails naming the file.
exec_env_read=
# read_exec_env sources exec-env.sh once, for a start that gives a program its settings through
# exec_with_env. A script that starts one of its own, outside the rig's starts, calls it first.
read_exec_env() {
  [ -z "$exec_env_read" ] || return 0
  [ -r "$root/packages/envoy/scripts/lib/exec-env.sh" ] ||
    fail "a start with settings needs $root/packages/envoy/scripts/lib/exec-env.sh, which this tree does not hold"
  # shellcheck source-path=SCRIPTDIR source=../../../packages/envoy/scripts/lib/exec-env.sh
  . "$root/packages/envoy/scripts/lib/exec-env.sh"
  exec_env_read=yes
}

# start_with_settings NAME NAME=value... -- COMMAND... starts COMMAND as the service NAME
# (start_process: its log, <NAME>_pid, its own process group) with exactly the settings given as
# its environment, exported rather than written on any command line, so no value of theirs is in
# /proc/<pid>/cmdline of COMMAND or of anything that execs it. PATH is not given for free: name it
# where COMMAND needs one.
#
# start_held and start_kept start a service on a held socket through the same exec_with_env, from a
# --setting list (see each).
start_with_settings() {
  local _name=$1
  shift
  read_exec_env
  # start_process runs exec_with_env, a shell function, in the background subshell it forks, so
  # the settings are that function's arguments, which are in no process's argv; it exports them
  # and execs COMMAND in place, so <NAME>_pid is COMMAND's own pid.
  start_process "$_name" exec_with_env "$@"
}

# setting_flags NAME=value... sets the array `setting_flags` to `--setting NAME=value` for each,
# for a caller that keeps its settings in an array of its own:
#   setting_flags "${dispatch_settings[@]}"
#   start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" -- "$work/dispatch"
# A value is never a word of its own here either: the array lives in this shell.
setting_flags() {
  local _setting
  setting_flags=()
  for _setting in "$@"; do setting_flags+=(--setting "$_setting"); done
}

# await_port_file NAME FILE VAR waits, bounded (read_port_file, lib/port-file.sh), for FILE, the
# port file held-port.py writes before it runs the service NAME, while NAME's process (<NAME>_pid)
# lives, and assigns VAR its port. The locals' names are ones no caller passes.
await_port_file() {
  local _name=$1 _file=$2 _var=$3 _pid_var _status=0
  _pid_var=${_name}_pid
  read_port_file "$_file" "${!_pid_var}" "$_var" || _status=$?
  case $_status in
    0) ;;
    1) fail "$_name exited before it held a port; see $evidence/logs/$_name.log" ;;
    *) fail "timed out after ${port_file_seconds}s waiting for $_name to hold a port" ;;
  esac
}

# start_held NAME PORT_VAR FD_ENV [--setting K=V]... [--env K=V]... -- COMMAND... starts COMMAND as
# the service NAME on a listening socket held-port.py opens on 127.0.0.1:0 and hands over as the
# descriptor FD_ENV names (DISPATCH_LISTEN_FD, ENVOY_LISTEN_FD, LEGION_LISTEN_FD), and assigns
# PORT_VAR its port, read back before COMMAND runs. {port} in an --env value or in COMMAND is that
# port. The helper executes COMMAND in place, so <NAME>_pid is the service's own pid.
#
# Each --setting K=V is COMMAND's environment and nothing else's (start_with_settings), and
# held-port.py hands K on by name (--pass), so no value is in any process's arguments and the
# names alone are. A start that names one gives COMMAND exactly those settings, each --env pair
# and FD_ENV=3, so it needs no `env -i` of its own, and a COMMAND that keeps one must name PATH
# among them. Each --env K=V is held-port.py's own argument, for a value that holds the port, and
# so is on a command line: name no secret there.
start_held() {
  _held_exec start_held "$1" "$3" --port-file "$work/$1.port" "${@:4}"
  await_port_file "$1" "$work/$1.port" "$2"
}

# _held_exec CALLER NAME FD_ENV SOURCE_FLAG SOURCE_VALUE [--setting K=V]... [--env K=V]... --
# COMMAND... starts held-port.py exec as the service NAME, its socket from SOURCE_FLAG
# SOURCE_VALUE (--port-file, a fresh one whose port it writes there, removed first; --from, a
# keeper's), handed over as FD_ENV. A missing COMMAND is refused naming CALLER. A --setting word
# that is no K=V with K a variable's name (exec_env_entry) is refused naming CALLER, NAME and its
# place among the settings, as exec_with_env numbers one, and never the word or any part of it,
# which may hold a secret.
_held_exec() {
  local _caller=$1 _name=$2 _fd_env=$3 _flag=$4 _value=$5 _options=() _settings=() passed=()
  local _run=(python3) _python
  shift 5
  while [ $# -gt 0 ] && [ "$1" != -- ]; do
    if [ "$1" = --setting ]; then
      [ $# -gt 1 ] || fail "$_caller $_name: --setting takes K=V"
      read_exec_env
      exec_env_entry "$2" ||
        fail "$_caller $_name: setting $((${#_settings[@]} + 1)) is no K=V whose K is a variable's name (not shown: a setting may hold a secret)"
      _settings+=("$2")
      passed+=(--pass "${2%%=*}")
      shift 2
      continue
    fi
    _options+=("$1")
    shift
  done
  [ $# -gt 1 ] || fail "$_caller $_name: no command after --"
  shift
  [ "$_flag" != --port-file ] || rm -f "$_value"
  # _run is what runs the helper: python3 from PATH, or with settings exec_with_env and the
  # interpreter, so held-port.py runs with exactly them and hands COMMAND the ones --pass names, and
  # nothing Python added to its own environment. That interpreter is found here, in this shell's
  # environment, before exec_with_env clears it, and run by the absolute path it reports
  # (sys.executable): the first python3 on PATH can be a version manager's shim that reads HOME,
  # and HOME among the settings is the service's (HOME=/nonexistent). first_native
  # (lib/process-tree.sh) passes such a shim over for the next python3 on PATH that is the program
  # itself, which need not be the one the shim runs.
  if [ "${#_settings[@]}" -gt 0 ]; then
    if ! _python=$(python3 -I -c 'import sys; print(sys.executable)') || [[ $_python != /* ]]; then
      fail "$_caller $_name: held-port.py runs under python3, and python3 on this shell's PATH named no interpreter by its absolute path (sys.executable): ${_python:-it printed nothing}"
    fi
    _run=(exec_with_env "${_settings[@]}" -- "$_python")
  fi
  start_process "$_name" "${_run[@]}" "$root/scripts/e2e/lib/held-port.py" exec "$_flag" "$_value" \
    --fd-env "$_fd_env" "${_options[@]}" "${passed[@]}" -- "$@"
}

# keep_port NAME PORT_VAR starts the keeper NAME, a held-port.py keep that holds one listening
# socket on 127.0.0.1 for the run, and assigns PORT_VAR its port once the keeper hands out copies of
# it. The caller's cleanup stops it (<NAME>_pid). Every start_kept on it serves that port, so a
# configuration can name the port before its service first starts, and a restart cannot lose the
# port to another process. Between two servers the port still listens and nothing answers: the
# kernel queues a connection until the next server accepts it, so every poll of a kept port carries
# a timeout (curl --max-time) and takes the timeout for down.
#
# The keeper's unix socket lives in a short directory of its own under /tmp, as rig_keeper_socket
# records by keeper name, not in $work: a unix socket path holds at most 107 bytes, and a long
# TMPDIR puts $work past it (a gVisor pod's TMPDIR is 54 bytes, so $work/<name>.sock was refused
# with "AF_UNIX path too long"). The keeper removes that directory as it stops (held-port.py
# --remove-socket-dir), so the caller's cleanup, which stops it, cleans it up as well.
declare -gA rig_keeper_socket=()
keep_port() {
  local _name=$1 _port_var=$2 _dir
  _dir=$(mktemp -d /tmp/rig-keep.XXXXXX) || fail "keep_port: no directory under /tmp for $_name's socket"
  rig_keeper_socket[$_name]=$_dir/socket
  rm -f "$work/$_name.port"
  start_process "$_name" python3 "$root/scripts/e2e/lib/held-port.py" keep --port-file "$work/$_name.port" \
    --socket "$_dir/socket" --remove-socket-dir
  await_port_file "$_name" "$work/$_name.port" "$_port_var"
}

# start_kept NAME KEEPER FD_ENV [--setting K=V]... [--env K=V]... -- COMMAND... starts COMMAND as
# the service NAME, as start_held does and with the same settings, on a copy of the socket the
# keeper KEEPER (keep_port) holds.
start_kept() {
  [ -n "${rig_keeper_socket[$2]:-}" ] || fail "start_kept $1: no keeper named $2 (keep_port $2 first)"
  _held_exec start_kept "$1" "$3" --from "${rig_keeper_socket[$2]}" "${@:4}"
}

# lib/report-port.sh holds report_port, which reads the port a process that bound port 0 itself
# reported from its log. envoy-session-delivery.sh sources it without this file.
# shellcheck source-path=SCRIPTDIR source=report-port.sh
. "$root/scripts/e2e/lib/report-port.sh"

# Dispatch's log is read through the jq definitions of
# packages/dispatch/e2e/acceptance/dispatch-lines.jq (entry_fields). The rig reads that file: a
# source of the acceptance drivers' lib.sh would put their starts in start-settings.test.ts's scan
# of every script that sources this rig. Like exec-env.sh it is read at the first read that needs
# it, not here, so a caller from a tree that holds only scripts/e2e still gets every other helper.
# A caller whose first read is a poll calls it first: await_start and until_true discard a poll's
# output, the failure that names dispatch-lines.jq too.
read_entry_fields() {
  [ -z "${entry_fields:-}" ] || return 0
  [ -r "$root/packages/dispatch/e2e/acceptance/dispatch-lines.jq" ] ||
    fail "a read of Dispatch's log needs $root/packages/dispatch/e2e/acceptance/dispatch-lines.jq, which this tree does not hold"
  entry_fields=$(<"$root/packages/dispatch/e2e/acceptance/dispatch-lines.jq")
}

# dispatch_listening_port LOG prints the port of Dispatch's listening line in LOG, its addr
# `127.0.0.1:<port>`, in either form a Dispatch server writes it: slog's text line, as this tree's
# server writes it, or one JSON object of a build that a caller's run-server.sh runs where
# DISPATCH_E2E_SERVER_BIN names one or the checkout is another. It fails while LOG holds no such
# line, so it is also the poll that waits for one; a JSON line still being written gives no fields,
# so a poll never reads half of one.
dispatch_listening_port() {
  local _port
  read_entry_fields
  _port=$(jq -Rrn "$entry_fields"'first(inputs | line_fields | select(.message == "dispatch: listening")
    | .addr | strings | capture("^127\\.0\\.0\\.1:(?<port>[0-9]+)$").port) // empty' "$1") || return 1
  [ -n "$_port" ] || return 1
  printf '%s\n' "$_port"
}

# dispatch_log_lines LOG MESSAGE [KEY=VALUE]... prints each line of Dispatch's log LOG whose
# `message` is MESSAGE and whose field KEY holds VALUE for each KEY=VALUE: a string field as its
# text, any other as its JSON (a number's digits, true). A drive that reads it runs this
# checkout's own Dispatch, so it reads through json_line_fields, the reader of this tree's own
# lines, which takes each form they are written in, and passes any other line over.
dispatch_log_lines() {
  _dispatch_log_fields "$1" "message=$2" "${@:3}"
}

# dispatch_log_level_lines LOG LEVEL [KEY=VALUE]... prints each line of LOG whose `severity` is
# LEVEL (DEBUG, INFO, WARNING or ERROR, json_line_fields reading slog's WARN as WARNING), held to
# each KEY=VALUE as dispatch_log_lines holds it.
dispatch_log_level_lines() {
  _dispatch_log_fields "$1" "severity=$2" "${@:3}"
}

_dispatch_log_fields() {
  local _log=$1
  shift
  read_entry_fields
  # shellcheck disable=SC2016 # the jq program names jq variables, not shell ones
  jq -Rr "$entry_fields"'[$ARGS.positional[] | capture("^(?<key>[^=]+)=(?<value>.*)$")] as $want
    | . as $line
    | json_line_fields as $fields
    | select(all($want[]; ($fields[.key] | if type == "string" then . else tojson end) == .value))
    | $line' "$_log" --args "$@"
}

# report_address LOG PATTERN prints the address a process that bound port 0 itself reported, as
# HOST:PORT: the word right after the first match of the extended regular expression PATTERN in
# LOG, which ends at the space before it (natsd: 'Listening for client connections on ', on a
# loopback address natsd claimed for itself, so never 127.0.0.1 on Linux). It fails while LOG
# holds no such line, so it is also the poll that waits for one.
report_address() {
  local _match
  _match=$(grep -m1 -oE -- "$2[^ ]+:[0-9]+" "$1" 2>/dev/null) || return 1
  _match=${_match%%$'\n'*}
  printf '%s\n' "${_match##* }"
}

# port_answers PORT succeeds when something accepts a connection on 127.0.0.1:PORT.
port_answers() {
  (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
}

# listening_holders PORT [HOST] prints, one per line in order, the pid of every process holding the
# one socket that listens on HOST:PORT. HOST defaults to 127.0.0.1 (held-port.py's default host,
# port_answers' address) and must be dotted 127.a.b.c with decimal octets in 0..255. It reads the
# inode from the LISTEN row (state 0A) of /proc/net/tcp whose local address is HOST:PORT, and each
# process of `${proc_root:-/proc}` with a descriptor naming socket:[<inode>] (the host's /proc,
# unless a test points proc_root at a proc root of its own, scripts/e2e/lib/proc-root.ts).
# A socket on the same port of another address is none of it: the kernel's bind of port 0 on
# 127.0.0.1 hands out a port another process already listens on at another loopback address, as a
# Go test of this box does on a random 127.x.y.z, and a count of every row with that port read two
# sockets and failed. The table writes an address as the hexadecimal of its 32 bits in the host's
# byte order: 127.0.0.1 is 0100007F on a little-endian host and 7F000001 on a big-endian one, and
# the other spelling is 1.0.0.127 there, an address a socket can hold too (IP_FREEBIND), so each
# call reads the order (od of the bytes 01 00 as one 16-bit word) and takes the one spelling.
# It fails with 1 when no socket listens on HOST:PORT, or more than one does, and with 2, saying
# why, when HOST is invalid, /proc/net/tcp cannot be read (never read as a port nothing listens
# on), od does not tell the byte order, or the proc root lists no process at all.
# The shell's glob hands the <pid>/fd entries to find on stdin (-files0-from -), never as its
# arguments: as arguments, past ARG_MAX (about 80,000 processes), find could not start, and the
# `|| true` this had turned that E2BIG into no holder at all. An fd directory this user may not read
# (another user's process) or whose process ended during the walk is none of the answer; any other
# complaint of the walk's (proc_walk_complaint) prints and fails with 2.
listening_holders() {
  local proc=${proc_root:-/proc} inodes err status=0 complaint holder order loopback listing
  local host=${2-127.0.0.1} o1 o2 o3 o4
  local -a holders=() entries=()
  IFS=. read -r o1 o2 o3 o4 <<<"$host"
  if [[ ! "$host" =~ ^127\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$ ]] ||
    ((10#$o2 > 255 || 10#$o3 > 255 || 10#$o4 > 255)); then
    echo "listening_holders: '$host' is not a loopback IPv4 address with decimal octets in 0..255" >&2
    return 2
  fi
  [ -r /proc/net/tcp ] || {
    echo "listening_holders: /proc/net/tcp cannot be read, so the socket listening on $host:$1 was not looked for" >&2
    return 2
  }
  order=$(printf '\1\0' | od -An -tx2)
  case "$order" in
    *0001*) loopback=$(printf '%02X%02X%02X%02X' "$((10#$o4))" "$((10#$o3))" "$((10#$o2))" "$((10#$o1))") ;;
    *0100*) loopback=$(printf '%02X%02X%02X%02X' "$((10#$o1))" "$((10#$o2))" "$((10#$o3))" "$((10#$o4))") ;;
    *)
      echo "listening_holders: od read the bytes 01 00 as '$order', not this host's byte order, so the socket listening on $host:$1 was not looked for" >&2
      return 2
      ;;
  esac
  inodes=$(awk -v address="$loopback:$(printf '%04X' "$1")" \
    '$4 == "0A" && $2 == address { print $10 }' /proc/net/tcp) || {
    echo "listening_holders: awk could not read /proc/net/tcp, so the socket listening on $host:$1 was not looked for" >&2
    return 2
  }
  case "$inodes" in
    '' | *[!0-9]*)
      echo "listening_holders: $(wc -w <<<"$inodes") sockets listen on $host:$1, not one" >&2
      return 1
      ;;
  esac
  entries=("$proc"/[0-9]*/fd)
  [ -e "${entries[0]}" ] || {
    echo "listening_holders: $proc lists no process's fd directory, so the holders of port $1 were not read" >&2
    return 2
  }
  err=$(mktemp "${TMPDIR:-/tmp}/listening-holders.XXXXXX") || {
    echo "listening_holders: no file to keep find's complaints in, so $proc was not read" >&2
    return 2
  }
  # shellcheck disable=SC2185 # find reads its paths from stdin (-files0-from -), not from argv
  # The holders are read through a command substitution, whose status bash gives as find's; a
  # process substitution's status read with `wait "$!"` is not (procs_naming, lib/process-tree.sh).
  # `|| exit "$?"` keeps a caller's ERR trap (`set -E`) from firing inside the substitution for the
  # unreadable entries every walk meets. It names the status, since inside an EXIT trap a bare
  # `exit` exits with the status from before the trap.
  # Read the status on the left side of `||`, which runs no ERR trap of a caller's.
  listing=$(printf '%s\0' "${entries[@]}" | LC_ALL=C find -files0-from - -maxdepth 1 -lname "socket:\\[$inodes\\]" 2>"$err" || exit "$?") || status=$?
  [ -z "$listing" ] || mapfile -t holders <<<"$listing"
  complaint=
  [ "$status" = 0 ] || complaint=$(proc_walk_complaint "$err" "$proc") || complaint=
  # GNU find exits 0 or 1 of its own accord; any other status is a find that a signal or the shell
  # ended, and the lines it wrote before are no answer, even when it printed no complaint.
  [ "$status" -le 1 ] || complaint=${complaint:-"find ended with status $status and printed nothing"}
  rm -f -- "$err"
  if [ -n "$complaint" ]; then
    printf 'listening_holders: find exited %s reading %s: %s\n' "$status" "$proc" "$complaint" >&2
    return 2
  fi
  for holder in ${holders[@]+"${holders[@]}"}; do
    holder=${holder#"$proc"/}
    printf '%s\n' "${holder%%/*}"
  done | sort -un
}

# held_only_by PORT PID... succeeds when the processes holding the socket listening on
# 127.0.0.1:PORT (listening_holders) are exactly the PIDs given, and otherwise prints each holder
# with its command and fails: a descriptor that leaked into another process (a tmux server, a pane,
# a CLI call) keeps the port listening after the service stops. A reading listening_holders could
# not make fails with its status and its reason.
held_only_by() {
  local port=$1 holders want pid
  shift
  holders=$(listening_holders "$port") || return
  want=$(printf '%s\n' "$@" | sort -un)
  [ "$holders" != "$want" ] || return 0
  echo "the socket listening on 127.0.0.1:$port is held by:" >&2
  for pid in $holders; do echo "  $pid $(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)" >&2; done
  echo "and should be held by $(tr '\n' ' ' <<<"$want")alone" >&2
  return 1
}

# await_start NAME PID SECONDS DESCRIPTION COMMAND... waits, bounded, for COMMAND to succeed while
# the service NAME started as PID lives, and fails the check naming the service's log the moment it
# exits.
await_start() {
  local name=$1 pid=$2 limit=$3 what=$4 i
  shift 4
  for ((i = 0; i < limit * 2; i++)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    kill -0 "$pid" 2>/dev/null || fail "$what: the process exited; see $evidence/logs/$name.log"
    sleep 0.5
  done
  fail "timed out after ${limit}s waiting for $what"
}

# start_process NAME COMMAND... starts COMMAND in the background, logging to the service's log, and
# sets <NAME>_pid to its pid, with its start time recorded (record_start, lib/process-tree.sh), so
# stop_pid signals it only while it is still that process. A service that has already exited when
# the start is read, or is a zombie, is recorded `gone` (started_at), so stop_pid and signal_group
# later send it nothing and say nothing; start_process still succeeds, so await_start, not a
# driver's `set -e`, names its log. Monitor mode is on for the start alone,
# so the service leads a process group of its own: stop_tree stops what it kills with SIGSTOP
# first, and a stopped member of this shell's own process group has the kernel hang up every member
# of that group — this shell, the command that started it and the `bun test` that started that — as
# soon as any of them exits and the group is orphaned. In a group of its own the service's stop
# reaches nothing but itself.
#
# The redirection from /dev/null is what monitor mode takes away: bash gives a background job
# /dev/null on stdin only while monitor mode is off, so without it a service inherits this script's
# own stdin. From a terminal that is the tty, with the service in a background process group, and
# the service's first read stops it with SIGTTIN while await_start waits out its limit.
start_process() {
  local name=$1
  shift
  set -m
  "$@" </dev/null >>"$evidence/logs/$name.log" 2>&1 &
  printf -v "${name}_pid" '%s' "$!"
  set +m
  record_start "$!" || started_at[$!]=gone
}

# provision_fixture_buckets BIN URL [LOG] runs BIN, a build of envoy's fixturebuckets command, on
# the run's own NATS server at URL, which then holds every bucket a listener copies: no listener
# creates one, so a run provisions its server after it starts and before any listener
# does. Its output goes to LOG, or its standard output nowhere without one, and a failure fails the
# run naming URL, and LOG when there is one.
provision_fixture_buckets() {
  if [ -n "${3:-}" ]; then
    "$1" -url "$2" >"$3" 2>&1 || fail "fixturebuckets could not provision $2 with the buckets a listener copies; see $3"
  else
    "$1" -url "$2" >/dev/null || fail "fixturebuckets could not provision $2 with the buckets a listener copies"
  fi
}

# shellcheck source-path=SCRIPTDIR source-path=SCRIPTDIR/lib source=process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"
