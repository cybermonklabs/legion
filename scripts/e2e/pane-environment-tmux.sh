#!/usr/bin/env bash
# The live proof of what a pane of the tmux runtime inherits: the operator's own environment,
# changed only where Legion needs it.
#
# The run is lib/pane-rig.sh's: `legion start` under `runtime: tmux`, on a database, a nats-server
# and a tmux server of the run's own, with a stub Oh My Pi that answers the boot gate and, in a
# pane, writes a report of what it is and then sleeps. The daemon is started inside that outer
# tmux server, so it holds a TMUX of its own as an operator's daemon does, and its environment
# holds what this proof reads a pane for:
#
#   LEGION_POSTGRES_DSN   the URL of the run's own database, which no pane may hold
#   PGPASSWORD            a password of the run's own, which no pane may hold
#   ERRANDS_TOKEN         the bearer of an invented errand service: a credential-shaped name an
#                         operator exported in the daemon's shell, which no pane may hold
#   ERRANDS_HOME          that same service's home: an operator's own variable, which every pane
#                         holds unchanged
#   XDG_CONFIG_HOME       the operator's own configuration root, which every pane holds unchanged:
#                         the runtime moves no XDG directory under the state directory
#
# The daemon's PATH and the `pane_env` PATH both lead with `<state_dir>/bin`, as boot requires of
# both, and they are not the same string, so a pane that took the daemon's PATH is read as the
# failure it is.
#
# The proof opens one pane with `legion claims spawn` and reads two environments from /proc: the
# pane's own process, which is the shell tmux started and which execs the worker shim, and the
# stub Oh My Pi the shim launched under it. Each condition is printed as it was observed, and the
# first one that does not hold ends the run non-zero, naming it.
#
# Run it from a checkout on a Linux host with go, python3, jq, tmux, psql, curl and git, and jj in
# a jj checkout, whose revision lib/built-from.sh reads with jj (the run's legion.yaml names no
# project, so the daemon's boot resolves no git, jj or gh of the host's), as
#   LEGION_E2E_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database> \
#     bash scripts/e2e/pane-environment-tmux.sh
# LEGION_E2E_PG_DSN is required and names a loopback PostgreSQL server the run creates its own
# database on, which CI's service and a pod's own server both satisfy; the run starts no database
# and no container. PANE_ENVIRONMENT_TMUX_EVIDENCE_DIR (a fresh directory under TMPDIR by default,
# kept and printed) keeps the transcript, the daemon's log, the nats-server's and each answer the
# daemon served. The last line is `pane-environment-tmux: PASS` or `pane-environment-tmux: FAIL in
# <check>`, after a `FAIL <check>: <what>` line where the run named what failed.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"

if [ -n "${TEST_SRCDIR:-}" ]; then
  pane_rig_legion=$TEST_SRCDIR/${LEGION_E2E_LEGION_BINARY:?}
  export LEGION_E2E_NATS_BIN=$TEST_SRCDIR/${LEGION_E2E_NATS_BIN:?}
  export LEGION_E2E_PG_DSN=${LEGION_TEST_PG_DSN:?}
fi

# The tree this proof opens its one pane for. The run's database is its own, so the key is fixed.
tree=PANE-1

# value is where read_value leaves what it read: a function that read it into the caller through a
# command substitution would run in a subshell, where its `fail` would end that subshell alone and
# leave the run going.
value=''

# read_value PID NAME WHOSE reads the one value the environment of PID gives NAME into `value`,
# and ends the run when that environment cannot be read (the process has gone) or holds no NAME.
read_value() {
  local read=0 values
  values=$(env_of "$1" "$2") || read=$?
  case $read in
    0) ;;
    1) fail "the $3 holds no $2" ;;
    *) fail "the environment of the $3 (pid $1) could not be read, so this proof read nothing of it" ;;
  esac
  [ -n "$values" ] || fail "the $3 holds $2 with an empty value"
  value=${values%%$'\n'*}
}

# holds_no PID NAME WHOSE ends the run unless the environment of PID holds no NAME at all. A
# missing environment is no answer, and is named as what it is.
holds_no() {
  local read=0
  env_has "$1" "$2" || read=$?
  case $read in
    1) observed "the $3 holds no $2" ;;
    0) fail "the $3 holds $2, which is the daemon's own and reaches no pane" ;;
    *) fail "the environment of the $3 (pid $1) could not be read, so this proof read nothing of it" ;;
  esac
}

# socket_of TMUX is the tmux server a TMUX value names: the socket's path, which is its first
# field, named by the file it is.
socket_of() {
  local address=${1%%,*}
  printf '%s\n' "${address##*/}"
}

# the_pane_environment WHOSE PID reads every condition of the check from one process's own
# environment, and prints each as it was observed.
the_pane_environment() {
  local whose=$1 pid=$2
  read_value "$pid" ERRANDS_HOME "$whose"
  [ "$value" = "$errands_home" ] ||
    fail "the $whose holds ERRANDS_HOME $value, and the daemon's own is $errands_home: an operator's variable reaches a pane unchanged"
  observed "the $whose holds the daemon's own ERRANDS_HOME $value"

  read_value "$pid" XDG_CONFIG_HOME "$whose"
  [ "$value" = "$xdg_config_home" ] ||
    fail "the $whose holds XDG_CONFIG_HOME $value, and should hold the daemon's own $xdg_config_home: the runtime sets no XDG directory, so a pane inherits the daemon's"
  observed "the $whose holds the daemon's own XDG_CONFIG_HOME $value, and no directory under $state_dir"

  read_value "$pid" PATH "$whose"
  [ "$value" = "$pane_path" ] ||
    fail "the $whose holds PATH $value, and the pane_env PATH is $pane_path"
  [ "$value" != "$daemon_path" ] ||
    fail "the $whose holds the daemon's own PATH, not the pane_env PATH $pane_path"
  observed "the $whose holds the pane_env PATH $value, which leads with $state_dir/bin and is not the daemon's own"

  read_value "$pid" TMUX "$whose"
  [ "$(socket_of "$value")" = "$daemon_socket" ] ||
    fail "the $whose holds TMUX $value, which names the server $(socket_of "$value") and not the daemon's private server $daemon_socket"
  [ "$(socket_of "$value")" != "$outer_socket" ] ||
    fail "the $whose holds TMUX $value, which names the outer tmux server the daemon itself runs in"
  observed "the $whose holds TMUX $value, which names the daemon's private server $daemon_socket and not the outer server $outer_socket"

  holds_no "$pid" LEGION_POSTGRES_DSN "$whose"
  holds_no "$pid" PGPASSWORD "$whose"
  holds_no "$pid" ERRANDS_TOKEN "$whose"
}

pane_rig_setup pane-environment-tmux pane-environment-tmux "${PANE_ENVIRONMENT_TMUX_EVIDENCE_DIR:-}"
pane_rig_prerequisites
pane_rig_build
pane_rig_services
# The empty name is "no pane user": this proof reads what a pane inherits, and every pane of it
# runs as the daemon's own Unix user.
pane_rig_daemon ""

begin the-daemons-own-environment
read_value "$daemon_pid" TMUX "daemon"
[ "$(socket_of "$value")" = "$outer_socket" ] ||
  fail "the daemon holds TMUX $value, and the outer tmux server this run started it in is $outer_socket"
observed "the daemon holds TMUX $value, the outer tmux server it was started in"
read_value "$daemon_pid" PATH "daemon"
[ "$value" = "$daemon_path" ] || fail "the daemon holds PATH $value, and this run started it with $daemon_path"
observed "the daemon's own PATH is $value, which leads with $state_dir/bin"
for pane_environment_daemon_name in LEGION_POSTGRES_DSN PGPASSWORD ERRANDS_TOKEN ERRANDS_HOME XDG_CONFIG_HOME; do
  env_has "$daemon_pid" "$pane_environment_daemon_name" ||
    fail "the daemon holds no $pane_environment_daemon_name, so this proof would read a pane for nothing"
done
observed "the daemon holds LEGION_POSTGRES_DSN, PGPASSWORD, ERRANDS_TOKEN, ERRANDS_HOME and XDG_CONFIG_HOME"
pass

begin one-real-pane
token=$(pane_rig_spawn "$tree" "$tree" architect)
note "the claim $token was spawned"
until_true 120 "the daemon to record the pane the claim $token runs in" pane_rig_pane_pid "$token"
pane_pid=$(pane_rig_pane_pid "$token") ||
  fail "the pane of the claim $token is no longer the process the daemon recorded"
note "the pane of $token is pid $pane_pid, window $(pane_rig_at "$(pane_rig_claim "$token")" locator.tmux.pane)"
pane_start=$(proc_start "$pane_pid")
[ -n "$pane_start" ] || fail "the pane of the claim $token ended before its start could be read"
until_true 120 "the pane's stub Oh My Pi to write its report" pane_rig_report "$token"
report=$(pane_rig_report "$token") || fail "the pane's stub wrote no report"
printf '%s\n' "$report" >"$evidence/answers/pane-report.json"
stub_pid=$(pane_rig_at "$report" pid)
[ -n "$stub_pid" ] || fail "the pane's report names no process"
until_true 30 "the stub's own environment to be laid out" environ_laid_out "$stub_pid"
note "the pane's stub Oh My Pi is pid $stub_pid, running as $(pane_rig_at "$report" account) in $(pane_rig_at "$report" cwd)"
pass

begin the-panes-own-process
the_pane_environment "pane's own process" "$pane_pid"
pass

begin the-stub-oh-my-pi
the_pane_environment "pane's stub Oh My Pi" "$stub_pid"
pass

begin the-pane-is-ended
# The one pane is the tree's root, which ends when its tree closes: a root claim is no claim to
# stop, and this tree is backed by no workflow issue, so the operator's close is what ends it.
pane_rig_close "$token"
until_true 60 "the pane of the claim $token to be gone" pane_rig_exited "$pane_pid" "$pane_start"
observed "the close of the tree whose root is $token ended the pane's process $pane_pid"
pass

run_end
