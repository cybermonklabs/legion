#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"

tree=PANE-1

value=''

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

holds_no() {
  local read=0
  env_has "$1" "$2" || read=$?
  case $read in
    1) observed "the $3 holds no $2" ;;
    0) fail "the $3 holds $2, which is the daemon's own and reaches no pane" ;;
    *) fail "the environment of the $3 (pid $1) could not be read, so this proof read nothing of it" ;;
  esac
}

socket_of() {
  local address=${1%%,*}
  printf '%s\n' "${address##*/}"
}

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
  read_value "$pid" ENVOY_NATIVE_NATS_URL "$whose"
  [ "$value" = "nats://192.0.2.9:4222,nats://192.0.2.10:4222" ] || fail "the $whose holds ENVOY_NATIVE_NATS_URL $value, not the list of native_nats_urls"
  observed "the $whose holds ENVOY_NATIVE_NATS_URL $value, the list of native_nats_urls"
}

pane_rig_setup pane-environment-tmux pane-environment-tmux "${PANE_ENVIRONMENT_TMUX_EVIDENCE_DIR:-}"
pane_rig_settings=("native_nats_urls:" "  - nats://192.0.2.9:4222" "  - nats://192.0.2.10:4222")
pane_rig_prerequisites
pane_rig_build
pane_rig_services
pane_rig_daemon ""

begin the-daemons-own-environment
read_value "$daemon_pid" TMUX "daemon"
[ "$(socket_of "$value")" = "$outer_socket" ] ||
  fail "the daemon holds TMUX $value, and the outer tmux server this run started it in is $outer_socket"
observed "the daemon holds TMUX $value, the outer tmux server it was started in"
read_value "$daemon_pid" PATH "daemon"
[ "$value" = "$daemon_path" ] || fail "the daemon holds PATH $value, and this run started it with $daemon_path"
observed "the daemon's own PATH is $value, which leads with $state_dir/bin"
for pane_environment_daemon_name in LEGION_POSTGRES_DSN PGPASSWORD ERRANDS_TOKEN ERRANDS_HOME XDG_CONFIG_HOME ENVOY_NATIVE_NATS_URL; do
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
pane_rig_close "$token"
until_true 60 "the pane of the claim $token to be gone" pane_rig_exited "$pane_pid" "$pane_start"
observed "the close of the tree whose root is $token ended the pane's process $pane_pid"
pass

run_end
