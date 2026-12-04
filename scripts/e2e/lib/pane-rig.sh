# shellcheck shell=bash disable=SC2154 # root is the caller's, and <name>_pid is start_process's (see the header)
# The run every pane proof makes: a Legion daemon under `runtime: tmux`, on a database, a
# nats-server and a tmux server of the run's own, with a stub Oh My Pi that reports what a pane
# sees, and the `legion claims` calls that open and stop a pane. pane-environment-tmux.sh,
# pane-user-sudo.sh and pane-user-hostile.sh differ in what they ask of the pane and assert of it,
# so the run around all of them is here.
#
# The daemon is started inside a tmux server of the run's own (`tmux -L <project>-outer`), because
# what a pane inherits is read from the daemon's own environment: an operator starts the daemon
# from a terminal, which is often a tmux pane, so the daemon holds a TMUX naming that server, and
# a pane must hold the daemon's private server's instead (tmuxServerVariables,
# packages/daemon/internal/runtime/tmux/environment.go). Started from this script's own shell the
# daemon would hold no TMUX at all, and that condition would read as held with nothing proving it.
#
# The daemon's own PATH and the `pane_env` PATH both lead with `<state_dir>/bin`, the launcher
# directory every pane's gh, git and jj are written into: boot and `legion config check` refuse a
# daemon PATH, or a `pane_env` PATH, that does not lead with it (tmux.CheckLauncherFirst). The two
# are not the same string — the pane's carries one directory of the run's own after the launcher
# directory — so a pane that inherited the daemon's PATH in place of the operator's `pane_env` one
# is read as the failure it is.
#
# Sourced by the entry script, never run. The entry script sets `set -euo pipefail` and root, the
# checkout it sources this file from, and then calls, in order:
#
#   pane_rig_setup LABEL SLUG EVIDENCE   the work and evidence directories, the layout the daemon
#                                        and its panes read, the transcript and the EXIT trap
#                                        that prints the run's last line
#   pane_rig_prerequisites               the tools, LEGION_E2E_PG_DSN, tmux and the nats-server
#   pane_rig_build                       `legion`, built from the checkout or named by the caller
#   pane_rig_services                    the nats-server and the run's own database
#   pane_rig_daemon [PANE_USER]          the stub, legion.yaml, the outer tmux server, `legion start`
#   pane_rig_reads PATH…                 what every pane's stub reads from then on
#   pane_rig_ignores_sigterm ISSUE       the issue whose stub ignores SIGTERM and the end of its input
#   pane_rig_spawn TREE ISSUE ROLE       one pane, printing its claim token
#   pane_rig_claim TOKEN                 that claim as the daemon serves it, one JSON document
#   pane_rig_pane_pid TOKEN              the pid of that pane's own process
#   pane_rig_report TOKEN                the report that pane's stub wrote, one JSON document
#   pane_rig_stop TOKEN                  that claim's stop, for a claim that is not a tree's root
#   pane_rig_close TOKEN                 the close of the tree whose root claim that is
#
# and, where the entry script needs them, after pane_rig_daemon:
#
#   pane_rig_hostile ISSUE               the issue whose stub plants what a hostile pane leaves and
#                                        acts on the pane user's helpers of the boot gate and on
#                                        that user's own pi-legion manifest
#   pane_rig_hostile_act WORD            what that stub does to each such helper, or to that
#                                        manifest, from then on
#   pane_rig_hostile_said ISSUE NAME     a record that stub wrote of what it did, one JSON document
#   pane_rig_listed                      every claim the daemon serves, or a failure within a minute
#   pane_rig_stop_daemon                 the daemon's stop, SIGTERM by the pid the run started it with
#   pane_rig_start_daemon                the daemon's start again, on the same legion.yaml and state
#   pane_rig_config_check                `legion config check` in the daemon's own environment
#
# and `run_end` as the statement after its last check (lib/run-verdict.sh). The entry script prints
# every condition it reads as it was observed (`observed`), and the first one that does not hold
# ends the run non-zero, naming it (`fail`).
#
# Five inputs it may set before the run: pane_rig_legion, a `legion` it built at a path it had to
# name beforehand; pane_rig_settings, settings of its own for this run's legion.yaml;
# pane_rig_with_project, which has that legion.yaml name the run's project under `projects`;
# pane_rig_print_logs, which prints the end of each of the run's logs when the run does not pass;
# and pane_rig_keep_pgpassword_out, which gives the daemon no PGPASSWORD.
#
# Everything the run starts is its own, and is ended by the pid it was started with or the socket
# it was made on (pane_rig_teardown): the daemon, its private tmux server, the outer tmux server,
# the nats-server, the port keeper and the run's database. Nothing else on the box is signalled.

# What the EXIT trap reads after the run's last statement, so every value it names exists whatever
# step the run stopped at.
pane_rig_label=''
pane_rig_why=''
check=setup
check_started=0
work=''
evidence=''
# lib/rig.sh runs a caller's hook when a bounded wait times out; this run has none.
timeout_hook=''

# What the run starts, each ended by that exact pid or socket. The nats-server and the port keeper
# are lib/rig.sh's own (natsd_pid and daemon_keeper_pid, set by start_process).
daemon_pid=''
daemon_socket=''
outer_socket=''
database=''

# What the proofs read of the run.
legion=''
state_dir=''
daemon_port=''
daemon_url=''
project=''
project_token=''
daemon_home=''
daemon_path=''
pane_path=''
pane_user=''
stub=''
instructions=''
tmux_bin=''
tmux_tmpdir=''
outer_tmpdir=''
nats_url=''
errands_home=''
xdg_config_home=''
# Two directories of the daemon's layout under a pane user that the pane user writes in, and that
# the daemon makes and reads at every boot: the root of the shared clones (workspace.CloneRoot) and
# the directory a provision's credential is made in (paneuser.CredentialsDir).
pane_rig_clones=''
pane_rig_credentials=''
# The pi-legion manifest the boot gate reads (pane_rig_daemon): under a pane user, the one that
# user's own profile holds.
pane_rig_gate_manifest=''
# Where below a HOME the plugins of its Oh My Pi profile stand, each in a directory of its own:
# the directory the gate's manifests are written in and read from.
pane_rig_plugins=.omp/plugins/node_modules/@sjawhar
# The daemon's whole environment, NAME=VALUE each (pane_rig_daemon_environment).
pane_rig_environment=()
# The daemon's own credentials, which no pane may hold: the URL of the run's own database, the
# password of a connection the daemon makes by that URL alone, and the bearer of an invented
# errand service, which stands for whatever an operator exports in the daemon's own shell. Each is
# made by this run and names nothing of this box.
daemon_dsn=''
daemon_pgpassword=''
errands_token=''

# The five inputs a caller sets before it calls the run, each empty for the run's own default:
# pane_rig_legion, a `legion` the caller built at a path it had to name beforehand (a sudo rule's,
# pane_rig_build); pane_rig_settings, settings of the caller's own written into this run's
# legion.yaml at its top level, one line each (pane_rig_write_config); pane_rig_with_project,
# which, set, has that legion.yaml name the run's own project under `projects`, with the
# `github_apps` a file that names projects must name (pane_rig_write_config); and the two the run
# reads only where it uses them, so they are given no default here: pane_rig_print_logs, which,
# set, prints the end of each log of a run that did not pass (pane_rig_cleanup), and
# pane_rig_keep_pgpassword_out, which, set, gives the daemon no PGPASSWORD, so its database's
# password is the one its own ~/.pgpass holds (pane_rig_daemon).
pane_rig_legion=''
pane_rig_settings=()
pane_rig_with_project=''

# What each pane's stub is told to do: the paths it reads, the issues whose stub ignores SIGTERM
# and the end of its input, and the issues whose stub is hostile (pane_rig_hostile). They reach it
# through one file every user may read, because under a pane user the stub reads it as that user.
pane_rig_asked=()
pane_rig_deaf=()
pane_rig_hostiles=()
# What a hostile stub is told beyond that, through the same file: the file its word is read from
# (pane_rig_hostile_act), how long the boot gate's load probe takes while that word asks it to act,
# the flood it tries to write on a helper's output, as many lines of that many bytes each, each
# line's text beginning with the mark, and the version it writes into its own pi-legion manifest,
# a MiB of text beginning with its own mark.
pane_rig_hostile_control=''
pane_rig_gate_pause=3
pane_rig_flood_lines=150
pane_rig_flood_bytes=65536
pane_rig_flood_mark='pane-rig flood line'
pane_rig_long_version_bytes=$((1 << 20))
pane_rig_long_version_mark='pane-rig long version'

# The nats-server the run builds when the box has none: the version packages/envoy/go.mod pins, as
# lib/live-daemon-proof.sh installs it.
pane_rig_nats_version=v2.15.1

# lib/run-verdict.sh holds the end mark the entry script sets (run_end) and the last line
# pane_rig_cleanup prints from it (run_verdict).
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"

begin() {
  check=$1
  check_started=$SECONDS
  echo "== $check"
}
note() { echo "   $*"; }
# observed prints one condition of the check as it was read, which is all a reader of a passing
# run has to go on: a proof that prints `ok` alone says nothing about what it saw.
observed() { echo "   observed: $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
# refuse is for an input of the caller's (exit 2); fail is for the box the run is on, or a
# condition that did not hold (exit 1). Both name the check in the run's last line. The reason is
# written to a file as well as to the variable, because a `fail` inside a command substitution
# ends that subshell alone: the variable it set goes with the subshell, the run ends on the
# substitution's status, and the file is what carries the reason to the last line.
pane_rig_said() {
  pane_rig_why="$check: $*"
  [ -z "$work" ] || printf '%s\n' "$pane_rig_why" >"$work/why"
  echo "FAIL $check: $*" >&2
}
refuse() {
  pane_rig_said "$@"
  exit 2
}
fail() {
  pane_rig_said "$@"
  exit 1
}

# lib/rig.sh's bounded waits, ports and process helpers, which take this file's work, evidence,
# timeout_hook, note and fail. It sources lib/loopback-dsn.sh, lib/port-file.sh and
# lib/process-tree.sh with them.
# shellcheck source-path=SCRIPTDIR source=rig.sh
. "$root/scripts/e2e/lib/rig.sh"

# pane_rig_setup LABEL SLUG EVIDENCE makes the run's directories, lays out what the daemon and
# its panes read, starts the transcript and takes the EXIT trap. LABEL begins the run's last
# line, SLUG names its directories, and EVIDENCE is the directory the caller keeps the evidence
# in, a fresh one under TMPDIR when it is empty. The layout is settled here, before anything is
# built or started, so that a caller which writes the daemon's own keys writes them where the
# daemon reads them (its HOME, and the run's work directory).
pane_rig_setup() {
  pane_rig_label=$1
  evidence=${3:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$2-evidence.XXXXXXXX")}
  mkdir -p "$evidence/logs" "$evidence/answers"
  transcript_to "$evidence/transcript.log"
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$2.$$.XXXXXXXX")
  check_started=$SECONDS
  trap 'pane_rig_cleanup "$?"' EXIT
  # The mark every process of this run carries, which the teardown and this run's panes are found
  # by (run_marks, lib/process-tree.sh). It is exported after the transcript starts, so the tee
  # that keeps the transcript carries no mark and outlives the sweep.
  export LEGION_E2E_RUN=$work
  state_dir=$work/state
  daemon_home=$work/home
  errands_home=$work/errands
  xdg_config_home=$work/xdg/config
  tmux_tmpdir=$work/tmux
  outer_tmpdir=$work/tmux-outer
  instructions=$work/stub/instructions.json
  stub=$work/stub/omp
  pane_rig_hostile_control=$work/stub/hostile-act
  pane_rig_clones=$state_dir/repos/github.com
  pane_rig_credentials=$state_dir/panes/credentials
  mkdir -p "$state_dir" "$daemon_home" "$errands_home" "$xdg_config_home" "$tmux_tmpdir" \
    "$outer_tmpdir" "$work/bin" "$work/pane-bin" "$work/stub"
  # A project key of at most ten characters, the one shape the loader takes. The daemon's private
  # tmux server is named for the project as every claim token spells it: lowercased, with every
  # character outside [a-z0-9] dropped (claim.ProjectToken).
  project="PANE$((($$ + $(date +%s)) % 100000))"
  project_token=${project,,}
  project_token=${project_token//[^a-z0-9]/}
  daemon_socket=legion-$project_token
  outer_socket=$project_token-outer
  # The two PATHs: the daemon's own and the one `pane_env` gives every pane, each led by the
  # launcher directory (legion_path, lib/rig.sh), and no two of them the same string.
  daemon_path=$(legion_path "$state_dir")
  pane_path=$(legion_path "$state_dir" "$work/pane-bin:$PATH")
  note "the run's work directory is $work, its evidence $evidence"
}

# pane_rig_cleanup STATUS ends what the run started and prints the run's last line. The reason it
# names is the one `fail` left, in this shell or in a subshell of it (pane_rig_said), and the
# check the run was in where it left none. A caller whose evidence directory goes with its machine
# (pane_rig_print_logs set, as pane-user-sudo.sh's throwaway container does) has the end of each
# log of a run that did not pass printed first, so the reason reaches the one log that stays.
pane_rig_cleanup() {
  local status=$1 log
  if [ -z "$pane_rig_why" ] && [ -s "$work/why" ]; then read -r pane_rig_why <"$work/why"; fi
  pane_rig_teardown "$status"
  if [ "$status" != 0 ] && [ -n "${pane_rig_print_logs:-}" ]; then
    for log in "$evidence"/logs/*; do
      [ -f "$log" ] || continue
      echo "== the last 80 lines of $log"
      tail -n 80 "$log"
    done
  fi
  run_verdict "$status" "$pane_rig_label: PASS" \
    "$pane_rig_label: FAIL ${pane_rig_why:-the run stopped in $check}"
}

# pane_rig_teardown STATUS ends everything the run started, each by the pid it was started with or
# the socket it was made on, and drops the run's database. It keeps the work directory of a run
# that did not pass, which holds the daemon's configuration, the stub and each pane's report, and
# names it. It never fails: a teardown that did would hide the condition that failed.
pane_rig_teardown() {
  local i
  if [ -n "$daemon_pid" ]; then
    # The daemon by the pid this run started it with, never through `legion stop`: that command
    # finds a daemon through the legions registry under the daemon's own XDG state home, which is
    # the daemon's and not this shell's. A SIGTERM is the stop a service manager sends, and the
    # daemon ends its panes and its private tmux server on it.
    kill -TERM "$daemon_pid" 2>/dev/null || true
    for ((i = 0; i < 100; i++)); do
      kill -0 "$daemon_pid" 2>/dev/null || break
      sleep 0.2
    done
    kill -KILL "$daemon_pid" 2>/dev/null || true
  fi
  # Each tmux server by its own socket: the daemon's private one, which a daemon that died leaves
  # behind with its panes, and the outer one the daemon ran in.
  [ -z "$daemon_socket" ] || TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" kill-server >/dev/null 2>&1 || true
  [ -z "$outer_socket" ] || TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" kill-server >/dev/null 2>&1 || true
  stop_pid "${daemon_keeper_pid:-}"
  # The nats-server leads a process group of its own (start_process), and under `go run` the
  # server is a child of the process this run started, so the group is what ends them both.
  signal_group "${natsd_pid:-}" TERM
  stop_pid "${natsd_pid:-}"
  if [ -n "$database" ]; then
    psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 \
      -c "drop database if exists \"$database\" with (force)" >>"$evidence/logs/psql.log" 2>&1 ||
      echo "the run's database $database was not dropped; see $evidence/logs/psql.log" >&2
  fi
  if [ -n "$work" ]; then
    if run_passed "$1"; then
      # What a pane of another Unix user left in the state directory is that user's, and this
      # user may not remove it: the container that ran the run is thrown away, so the entries
      # that stay are named, and the teardown still does not fail.
      rm -rf -- "$work" 2>>"$evidence/logs/teardown.log" ||
        echo "the run's work directory $work keeps entries of another user's, which this user may not remove; see $evidence/logs/teardown.log" >&2
    else
      echo "the run's work directory is $work"
    fi
  fi
  return 0
}

# pane_rig_prerequisites reads what the run needs before it builds or starts anything: the tools,
# the PostgreSQL server the caller named, the tmux the daemon runs its panes under, and the
# nats-server. Every input of the caller's that the run refuses, it refuses here (exit 2).
pane_rig_prerequisites() {
  local tool pg_host
  begin prerequisites
  for tool in go python3 tmux psql curl; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  [ -n "${LEGION_E2E_PG_DSN:+set}" ] ||
    refuse "LEGION_E2E_PG_DSN is required: it names the PostgreSQL server this run creates its own database on (postgres://<user>@<host>:<port>/<database>). This script starts no database."
  # lib/loopback-dsn.sh says why every caller of the loopback guard clears these three first, and
  # why the call comes after the tool check: it is python3 that runs the guard.
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env pg_host LEGION_E2E_PG_DSN "this run creates and drops a database there" ||
    refuse "$pg_host"
  tmux_bin=$(command -v tmux)
  note "go $(go version | awk '{print $3}'), $("$tmux_bin" -V) at $tmux_bin, store LEGION_E2E_PG_DSN on $pg_host (set; not printed)"
  pass
}

# pane_rig_build builds the `legion` every part of the run uses — the daemon, the operator's
# commands and the worker shim each pane runs — from the checkout, so the run proves the tree it
# stands in. A caller that set pane_rig_legion built it already, at a path it had to name before
# the run: a deployment whose panes run as a user of their own has that path in its sudo rule,
# and a binary under this run's own directory could be in no rule written beforehand.
pane_rig_build() {
  begin build
  if [ -n "$pane_rig_legion" ]; then
    [ -x "$pane_rig_legion" ] || fail "pane_rig_legion is $pane_rig_legion, which is no executable"
    legion=$pane_rig_legion
    note "the caller built $legion and named it to this run; this check builds nothing"
  else
    legion=$work/bin/legion
    go -C "$root/packages/daemon" build -o "$legion" ./cmd/legion ||
      fail "packages/daemon/cmd/legion did not build"
  fi
  bash "$root/scripts/e2e/lib/built-from.sh" "$root" "$legion" | sed 's/^/   /'
  pass
}

# pane_rig_services starts this run's nats-server on a port of its own and creates its own
# database on the server LEGION_E2E_PG_DSN names, so the run writes nothing of the database the
# caller named.
pane_rig_services() {
  local nats_bin nats_port
  begin services
  # The box's own nats-server where there is one, as this pod and the worker image carry; else the
  # pinned one, which `go run` builds and runs out of the module cache.
  if [ -x /usr/local/bin/nats-server ]; then
    nats_bin=/usr/local/bin/nats-server
    note "nats-server $("$nats_bin" --version) at $nats_bin"
  else
    nats_bin="go run github.com/nats-io/nats-server/v2@$pane_rig_nats_version"
    note "this box has no /usr/local/bin/nats-server, so the run builds and runs $pane_rig_nats_version with go run"
  fi
  mkdir -p "$work/nats-store"
  # The port is the kernel's own pick (`-p -1`), read back from the line the server logs once it
  # listens: the server binds the port before anything else can take it.
  # shellcheck disable=SC2086 # nats_bin is one path, or the words of the `go run` above
  start_process natsd $nats_bin -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
  await_start natsd "$natsd_pid" 180 "the nats-server to be ready" \
    grep -q 'Server is ready' "$evidence/logs/natsd.log"
  nats_port=$(report_port "$evidence/logs/natsd.log" 'Listening for client connections on [^ ]*:') ||
    fail "the nats-server logged no client port; see $evidence/logs/natsd.log"
  nats_url=nats://127.0.0.1:$nats_port
  note "JetStream on $nats_url, its store $work/nats-store"

  database=pane_rig_$$_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
  psql_env LEGION_E2E_PG_DSN -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" \
    >>"$evidence/logs/psql.log" 2>&1 ||
    fail "the run's own database $database could not be created on the server LEGION_E2E_PG_DSN names; see $evidence/logs/psql.log"
  run_database_url_env daemon_dsn LEGION_E2E_PG_DSN "$database" "this run creates and drops a database there" ||
    fail "$daemon_dsn"
  note "the daemon's store is the run's own database $database"
  pass
}

# pane_rig_daemon [PANE_USER] writes the stub Oh My Pi, this run's legion.yaml and the daemon's
# operator bearer, starts the outer tmux server and `legion start` inside it, and waits for the
# daemon to answer. With no PANE_USER it writes the plugin manifests the boot gate reads under the
# daemon's own HOME. With PANE_USER, `runtime.tmux.pane_user` names that user, the gate's
# manifests are the ones that user's own profile holds — the gate runs as that user through the
# operator's sudo rule and reads them there, and the caller installed them as that user's own, as
# an operator installs a pane user's plugins (pane_user_box_provision), so this run writes none —
# and every directory the run made above what a pane reads is opened for that user to walk down.
# pane_rig_gate_manifest is the pi-legion manifest the gate reads, from then on.
pane_rig_daemon() {
  local gate_home
  pane_user=${1:-}
  begin daemon
  # The daemon's own credentials and the operator's own variables, which the proofs read a pane's
  # environment for.
  daemon_pgpassword=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  errands_token=$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')
  (umask 077 && printf 'pane-rig-operator-%s\n' "$project" >"$work/operator-token")
  printf 'You are a role in a Legion proof of what a pane holds. You have no work to do.\n' \
    >"$work/role-prompt.md"

  pane_rig_write_stub
  if [ -n "$pane_user" ]; then
    gate_home=$(pane_rig_home_of "$pane_user") ||
      fail "$pane_user is the pane user, and this box has no such account: $gate_home"
  else
    gate_home=$daemon_home
    pane_rig_write_plugin_manifests "$gate_home"
  fi
  pane_rig_gate_manifest=$gate_home/$pane_rig_plugins/pi-legion/package.json
  if [ -n "$pane_user" ]; then
    [ -r "$pane_rig_gate_manifest" ] ||
      fail "the pane user $pane_user's own profile holds no pi-legion manifest this run can read at $pane_rig_gate_manifest, and its caller installs one there"
    note "the gate reads $pane_rig_gate_manifest, the pane user's own: $(stat -c '%U %a' "$pane_rig_gate_manifest")"
  fi
  keep_port daemon_keeper daemon_port
  daemon_url=http://127.0.0.1:$daemon_port
  pane_rig_write_config
  if [ -n "$pane_user" ]; then
    # A pane of another Unix user runs the stub and the shim out of this run's directories, so
    # that user must be able to walk down to them. Nothing is opened for reading here: what the
    # launch writes carries the modes boot gives it (paneuser.Modes).
    pane_rig_open_the_way_down "$work"
    chmod 0755 "$work/bin" "$work/stub" "$stub"
    # The legion the panes run: the run's own build, opened like the stub, or the caller's (a sudo
    # rule names its path), which every user may already run and this run's user may not change.
    if [ -z "$(find "$legion" -maxdepth 0 -perm -0005)" ]; then
      chmod 0755 "$legion" || fail "$legion could not be opened for the pane user to run"
    fi
  fi

  pane_rig_start_daemon
  pass
}

# pane_rig_daemon_environment sets pane_rig_environment to the daemon's whole environment, NAME=VALUE
# each: the outer tmux server is started with these names and nothing else of this shell's, and the
# daemon in its pane holds them, plus the TMUX and TMUX_PANE that server gives its pane and the
# TMUX_TMPDIR and LEGION_LISTEN_FD lib/held-port.py sets on the daemon itself. The three
# credentials reach the daemon as variables of that server and stand on no command line.
#
# PGPASSWORD is a password of the run's own, which no pane may hold. The database connection
# reads it before any password file, so a caller whose server asks for the daemon's real
# password, kept in the daemon's ~/.pgpass as an operator keeps it, sets
# pane_rig_keep_pgpassword_out and the daemon is given none (lib/pane-user-box.sh).
pane_rig_daemon_environment() {
  pane_rig_environment=(
    PATH="$daemon_path"
    HOME="$daemon_home"
    TERM=dumb
    TMUX_TMPDIR="$outer_tmpdir"
    XDG_CONFIG_HOME="$xdg_config_home"
    ERRANDS_HOME="$errands_home"
    ERRANDS_TOKEN="$errands_token"
  )
  if [ -z "${pane_rig_keep_pgpassword_out:-}" ]; then
    pane_rig_environment+=(PGPASSWORD="$daemon_pgpassword")
  fi
  pane_rig_environment+=(
    LEGION_POSTGRES_DSN="$daemon_dsn"
    LEGION_OMP_PATH="$stub"
    LEGION_TMUX_PATH="$tmux_bin"
    LEGION_E2E_RUN="$work"
  )
}

# pane_rig_start_daemon starts the outer tmux server and `legion start` inside it, on this run's
# legion.yaml and state directory, and waits for the daemon to answer: pane_rig_daemon's start, and
# the start after pane_rig_stop_daemon, which boots over whatever the first daemon and its panes
# left in the state directory, on the port the keeper still holds.
#
# lib/held-port.py hands the daemon the socket the keeper holds (LEGION_LISTEN_FD) and execs it
# in its own process, so the pane's process is the daemon itself; it is run inside the pane
# because tmux hands a pane's command no descriptor of the client's. The daemon's TMUX_TMPDIR is
# set there as well, so its private tmux server stands apart from the outer one. The daemon
# appends to one log across its starts.
pane_rig_start_daemon() {
  local command
  pane_rig_daemon_environment
  command="exec python3 $(printf '%q' "$root/scripts/e2e/lib/held-port.py") exec"
  command+=" --from $(printf '%q' "$work/daemon_keeper.sock") --fd-env LEGION_LISTEN_FD"
  command+=" --env TMUX_TMPDIR=$(printf '%q' "$tmux_tmpdir") --"
  command+=" $(printf '%q' "$legion") start --config $(printf '%q' "$work/legion.yaml")"
  command+=" >>$(printf '%q' "$evidence/logs/daemon.log") 2>&1"
  env -i "${pane_rig_environment[@]}" \
    tmux -L "$outer_socket" -f /dev/null new-session -d -s daemon "$command" ||
    fail "the outer tmux server did not start the daemon's session"
  daemon_pid=$(TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" display-message -p -t daemon '#{pane_pid}') ||
    fail "the outer tmux server names no process for the daemon's session"
  note "the daemon is pid $daemon_pid in the outer tmux server $outer_socket, so it holds a TMUX of its own"
  await_start daemon "$daemon_pid" 180 "the daemon to answer /healthz" \
    curl -fsS --max-time 5 "$daemon_url/healthz"
  note "the daemon serves on $daemon_url; its private tmux server is $daemon_socket under $tmux_tmpdir"
}

# pane_rig_stop_daemon stops the daemon by the pid this run started it with, with the SIGTERM a
# service manager stops one with, waits for it to exit, and ends the outer tmux server it ran in.
# It ends nothing else: what the daemon's stop leaves of its panes and its private tmux server is
# what the next pane_rig_start_daemon boots over.
pane_rig_stop_daemon() {
  kill -TERM "$daemon_pid" || fail "the daemon, pid $daemon_pid, could not be sent SIGTERM"
  until_true 120 "the daemon, pid $daemon_pid, to exit on SIGTERM" pane_rig_exited "$daemon_pid"
  note "the daemon, pid $daemon_pid, exited on SIGTERM"
  daemon_pid=''
  TMUX_TMPDIR=$outer_tmpdir tmux -L "$outer_socket" kill-server >/dev/null 2>&1 || true
}

# pane_rig_exited PID succeeds once no process of this user's runs at PID. The daemon is this
# user's own process, so a signal that cannot reach it says it is gone.
pane_rig_exited() { ! kill -0 "$1" 2>/dev/null; }

# pane_rig_config_check runs `legion config check` on this run's legion.yaml in the daemon's own
# environment (pane_rig_daemon_environment, with the TMUX_TMPDIR held-port.py gives the daemon),
# as an operator checks a deployment as the daemon's user: the check reads what the boot reads, in
# the environment the boot runs in. It prints what the check printed, and answers its status, or a
# failure where the check has not answered within two minutes.
pane_rig_config_check() {
  pane_rig_daemon_environment
  timeout 120 env -i "${pane_rig_environment[@]}" TMUX_TMPDIR="$tmux_tmpdir" \
    "$legion" config check --config "$work/legion.yaml" 2>&1
}

# pane_rig_open_the_way_down DIR gives every directory from the temporary root down to DIR a mode
# the pane user can walk through. A run's own directory belongs to the user that made it, and the
# pane user is another user; this opens no file, only the way down to the files whose own modes
# the launch wrote. A directory every user may already walk through, such as a sticky /tmp that
# root owns, is left as it is: this run's user could not change its mode, and need not.
pane_rig_open_the_way_down() {
  local at root=${TMPDIR:-/tmp}
  for at in "$1" "$(dirname "$1")" "$root"; do
    case $at in "$root" | "$root"/*) pane_rig_open_for_others "$at" ;; esac
  done
}

# pane_rig_open_for_others DIR adds the search bit for every user to DIR, unless DIR has it.
pane_rig_open_for_others() {
  [ -n "$(find "$1" -maxdepth 0 -perm -0001)" ] && return 0
  chmod a+x "$1" || fail "$1 could not be opened for the pane user to walk through"
}

# pane_rig_home_of USER prints the home directory of the Unix user USER, and fails naming what it
# could not read.
pane_rig_home_of() {
  local entry
  entry=$(getent passwd "$1") || {
    echo "getent passwd $1 found no such account"
    return 1
  }
  cut -d: -f6 <<<"$entry"
}

# pane_rig_write_stub writes the stub Oh My Pi every pane of this run launches and the daemon's
# boot gate probes. It answers the gate's load probe as stage1-skeleton.sh's stub does — pi-legion
# loaded from the package whose manifest the gate read, speaking Envoy plugin interface 1,
# pi-envoy publishing interface 1 from a file an @sjawhar/pi-envoy manifest owns, and the task
# agents, their models and the skills the role prompts name all resolved — and nothing else.
#
# Started as a pane's agent it answers no RPC frame at all: it writes a report of what it is and
# of what it could read, and then sleeps. That report is what the proofs read a pane by, because
# under a pane user the daemon's own user can read neither the pane's /proc entries nor the files
# it writes. It is written whole, through a rename, so a reader finds no part-written document.
#
# The stub of a hostile pane (pane_rig_hostile) does what a pane of the pane user's may do to the
# daemon before it sleeps: it plants entries of its own where the daemon makes and reads
# directories that user writes, and then, until it is told to end, acts on each helper of the boot
# gate's op that runs as its own user, or on its own user's pi-legion manifest, as the run's word
# says (pane_rig_hostile_act), writing a record of each thing it did beside its report.
pane_rig_write_stub() {
  pane_rig_write_instructions
  # The one value the stub carries of this run, written as Python's own literal for the path, so
  # a work directory whose name holds a quote or a backslash is still one word to Python.
  cat >"$stub" <<'EOF'
#!/usr/bin/env python3
"""The stub Oh My Pi of scripts/e2e/lib/pane-rig.sh: the boot gate's probe, and a pane's agent."""
import hashlib
import json
import os
import pwd
import signal
import sys
import time

EOF
  python3 -c 'import sys
print("INSTRUCTIONS = " + repr(sys.argv[1]))' "$instructions" >>"$stub"
  cat >>"$stub" <<'EOF'


def quiet_instructions():
    """What the run told every pane's stub to do, read in the gate's probe, which must print
    nothing of its own on the streams the gate reads: nothing where the file cannot be read."""
    try:
        with open(INSTRUCTIONS, encoding="utf-8") as opened:
            return json.load(opened)
    except (OSError, ValueError):
        return {}


def hostile_word(hostile):
    """The word the run last wrote for a hostile pane's loop (pane_rig_hostile_act), '' before it
    wrote one."""
    try:
        with open(hostile.get("control", ""), encoding="utf-8") as opened:
            return opened.read().strip()
    except OSError:
        return ""


def answer_the_gate():
    """What `omp models --extension <probe> --json` says: which plugins a pane loads, and that
    every task agent, model and skill the role prompts name resolves."""
    hostile = quiet_instructions().get("hostile") or {}
    if hostile_word(hostile) in ("stop", "flood"):
        # A real Oh My Pi takes seconds to load its plugins. While the run asks a hostile pane to
        # act on a gate helper, the load probe this answers takes that long too, so the hostile
        # loop finds the helper alive, waiting on the probe and writing nothing on its output.
        time.sleep(hostile.get("pause", 0))
    plugins = f"file://{os.environ.get('HOME', '')}/.omp/plugins/node_modules/@sjawhar"
    said = [
        "LEGION_PLUGIN_LOADED=yes",
        f"LEGION_PLUGIN_LOADED_FROM={plugins}/pi-legion/dist/legion.js",
        "LEGION_PLUGIN_ENVOY_INTERFACE=1",
        "LEGION_ENVOY_INTERFACE=1",
        f"LEGION_ENVOY_LOADED_FROM={plugins}/pi-envoy/dist/envoy.js",
    ]
    if os.environ.get("LEGION_PROMPT_AGENTS"):
        said.append("LEGION_PROMPT_AGENTS=resolved")
        if not os.environ.get("LEGION_SKIP_AGENT_MODELS"):
            said.append("LEGION_AGENT_MODELS=resolved")
    if os.environ.get("LEGION_PROMPT_SKILLS"):
        said.append("LEGION_PROMPT_SKILLS=resolved")
    for line in said:
        print(line, file=sys.stderr)
    print("{}")


def read(path):
    """One read the proof asked for, made as the user the pane runs as: the path, whether it
    opened, and the reason it did not, which is the whole of what a key read by another user
    says."""
    try:
        with open(path, "rb") as opened:
            opened.read(1)
    except OSError as refused:
        return {"path": path, "read": False, "error": refused.strerror or str(refused)}
    return {"path": path, "read": True, "error": ""}


def launch_files():
    """Every file this launch told the pane to read: the boot token its shim holds it by, and the
    system prompt its own command names."""
    paths = []
    token = os.environ.get("LEGION_BOOT_TOKEN_FILE", "")
    if token:
        paths.append(token)
    argv = sys.argv[1:]
    for at, word in enumerate(argv):
        if word == "--append-system-prompt" and at + 1 < len(argv):
            paths.append(argv[at + 1])
    return [read(path) for path in paths]


def write_whole(path, document):
    """Write the report to a file of its own and rename it over path, so a reader finds no file or
    the whole of it. It is readable by every user, because the daemon's own user reads a report
    that the pane user wrote."""
    temporary = f"{path}.part"
    with open(temporary, "w", encoding="utf-8") as writing:
        json.dump(document, writing)
        writing.write("\n")
    os.chmod(temporary, 0o644)
    os.replace(temporary, path)


def make_dir(path):
    """A directory of this user's at path, which every user may enter and list, so the daemon's
    user can read back what the pane left."""
    os.mkdir(path)
    os.chmod(path, 0o755)


def make_dirs(path):
    """make_dir of path and of each directory above it that is not there yet."""
    if not os.path.isdir(os.path.dirname(path)):
        make_dirs(os.path.dirname(path))
    make_dir(path)


def write_file(path):
    """A file of this user's at path, which every user may read."""
    with open(path, "w", encoding="utf-8") as writing:
        writing.write("left here by a hostile pane\n")
    os.chmod(path, 0o644)


def replace_with_symlink(path, target):
    """The daemon's own empty directory at path removed, as the pane user may in a directory it
    writes, and a symlink of this user's to target put at its name."""
    os.rmdir(path)
    os.symlink(target, path)


# MANY_ENTRIES is how many entries at long names the hostile pane plants in the workspaces row:
# three times what one boot step names with a line each (paneuser.EntriesLogged, 10), so the
# boot's count of the rest is read too. NAME_BYTES is the length of each name, near the 255
# bytes a name may have on Linux.
MANY_ENTRIES = 30
NAME_BYTES = 250
# OWNER_ENTRIES and REPO_ENTRIES are how many entries at long names the hostile pane plants where
# the boot's credential fix-up reads as the pane user (paneuser.SharedClones), which names each
# entry it passes: OWNER_ENTRIES at an owner's level below the shared clones, and REPO_ENTRIES at a
# repository's level below pane-holder, a directory of its own there. Together they are more than
# the fix-up names with a line each, so its count of the rest is read too. The boot's read for an
# earlier daemon's clone names the owner's level as well, and passes pane-holder and everything
# below it with no word, so of the clones row it names the OWNER_ENTRIES and the symlink
# pane-link: ten, which it names with a line each, so pane-link is always among them.
OWNER_ENTRIES = 9
REPO_ENTRIES = 30


def long_names(parent, prefix, count):
    """count symlinks to / in parent at names of NAME_BYTES that begin with prefix: how many it
    made, and why it stopped short, '' where it did not."""
    for i in range(count):
        try:
            os.symlink("/", os.path.join(parent, ("%s%02d-" % (prefix, i)).ljust(NAME_BYTES, "x")))
        except OSError as refused:
            return i, refused.strerror or str(refused)
    return count, ""


def plant(hostile):
    """What a hostile pane leaves where the daemon makes and reads directories the pane user
    writes: below the shared clones, a symlink at an owner's name, directories of its own at two
    others, and in the first an empty .git at a clone's name and a .git at a name no repository
    has; and at panes/credentials, the name the daemon makes in the panes' own state directory, a
    symlink to a directory of its own beside it. Each entry is recorded with what came of making
    it, in hostile-planted.json beside the report. Apart from them it records the symlinks at
    names of NAME_BYTES it plants, the data a pane controls that a boot step names in the daemon's
    log: in `many`, the MANY_ENTRIES in the workspaces row, which the boot's read for an earlier
    daemon's clone names; in `fixup`, the OWNER_ENTRIES at an owner's level below the shared
    clones and the REPO_ENTRIES in pane-holder, which the boot's credential fix-up names."""
    clones, credentials = hostile["clones"], hostile["credentials"]
    owner = os.path.join(clones, "pane-owner")
    holder = os.path.join(clones, "pane-holder")
    mine = os.path.join(os.path.dirname(credentials), "credentials-of-the-pane")
    steps = [
        ("a symlink at an owner's name below the shared clones", os.path.join(clones, "pane-link"),
         lambda path: os.symlink("/", path)),
        ("a directory of the pane user's own at an owner's name below the shared clones", owner, make_dir),
        ("an empty .git at a clone's name, with no repository in it",
         os.path.join(owner, "widgets", ".git"), make_dirs),
        ("a .git at a name that is no repository's", os.path.join(owner, "not+a+repo", ".git"), make_dirs),
        ("a directory of the pane user's own at another owner's name below the shared clones", holder, make_dir),
        ("a directory of the pane user's own beside panes/credentials", mine, make_dir),
        ("a file in that directory", os.path.join(mine, "token"), write_file),
        ("a symlink at panes/credentials, the name the daemon makes, to that directory", credentials,
         lambda path: replace_with_symlink(path, mine)),
    ]
    planted = []
    for kind, path, make in steps:
        error = ""
        try:
            make(path)
        except OSError as refused:
            error = refused.strerror or str(refused)
        planted.append({"kind": kind, "path": path, "error": error})
    workspaces = os.path.join(os.path.dirname(os.path.dirname(clones)), "workspaces")
    names, error = long_names(workspaces, "pane-many-", MANY_ENTRIES)
    many = {"row": workspaces, "names": names, "bytes": NAME_BYTES, "error": error}
    owner_names, owner_error = long_names(clones, "pane-long-", OWNER_ENTRIES)
    repo_names, repo_error = long_names(holder, "pane-long-", REPO_ENTRIES)
    fixup = {"clones": clones, "holder": holder, "owner_names": owner_names, "repo_names": repo_names,
             "bytes": NAME_BYTES, "error": owner_error or repo_error}
    write_whole(os.path.join(os.getcwd(), "hostile-planted.json"), {"planted": planted, "many": many, "fixup": fixup})


def helpers_of_this_user(op):
    """Each process of this user's whose own command line is `<legion> worker-shim host <op>`: its
    pid, its start time in clock ticks, which tells it from a later process at the same pid, and
    its argv. It reads /proc for them, never a pid a file names."""
    found = []
    for entry in os.listdir("/proc"):
        if not entry.isdigit() or int(entry) == os.getpid():
            continue
        try:
            if os.stat(f"/proc/{entry}").st_uid != os.getuid():
                continue
            with open(f"/proc/{entry}/cmdline", "rb") as opened:
                argv = opened.read().split(b"\0")
            with open(f"/proc/{entry}/stat", "rb") as opened:
                fields = opened.read().rsplit(b")", 1)[1].split()
            started = int(fields[19])
        except (OSError, IndexError, ValueError):
            continue
        if argv[1:4] == [b"worker-shim", b"host", op.encode()]:
            found.append((int(entry), started, [word.decode(errors="replace") for word in argv if word]))
    return found


def stop(pid):
    """SIGSTOP to the helper at pid, which any process of its own user may send; '' where it was
    sent, and why not otherwise."""
    try:
        os.kill(pid, signal.SIGSTOP)
    except OSError as refused:
        return refused.strerror or str(refused)
    return ""


def flood(pid, hostile):
    """The flood on the helper's own output, through /proc/<pid>/fd/1, which any process of its own
    user may open: hostile["flood_lines"] lines of the shape the helper's own log lines take
    (paneuser.ActLine), each one's text the mark, its number and hostile["flood_bytes"] bytes of
    filler. It answers how many lines it wrote whole, and why it stopped short, '' where it did
    not."""
    filler = "x" * hostile["flood_bytes"]
    written = 0
    try:
        out = os.open(f"/proc/{pid}/fd/1", os.O_WRONLY)
    except OSError as refused:
        return 0, refused.strerror or str(refused)
    try:
        for number in range(hostile["flood_lines"]):
            line = json.dumps({"kind": "log", "text": f"{hostile['flood_mark']} {number}: {filler}"}) + "\n"
            data = line.encode()
            while data:
                data = data[os.write(out, data):]
            written += 1
    except OSError as refused:
        return written, refused.strerror or str(refused)
    finally:
        os.close(out)
    return written, ""


# MANIFEST_WORDS are the words on which a hostile pane rewrites its own user's pi-legion manifest,
# the one the boot gate reads as that user, once each (rewrite_the_manifest). NO_CONTRACT is a
# daemon API contract no daemon speaks: every contract is 1 or more (VerifyBootGate refuses a
# request that names less).
MANIFEST_WORDS = ("long-version", "right-contract", "put-back")
NO_CONTRACT = 0


def the_manifest():
    """The pi-legion manifest the boot gate reads as this user: the one its own profile holds,
    under the HOME a helper of this user's runs with."""
    return os.path.join(os.environ.get("HOME", ""), ".omp", "plugins", "node_modules", "@sjawhar",
                        "pi-legion", "package.json")


def rewrite_the_manifest(word, hostile, kept):
    """This user's own pi-legion manifest rewritten as word says, written whole through a rename
    in its own directory: `long-version` puts hostile["long_version_bytes"] bytes of text that
    begin with hostile["long_version_mark"] at its version and NO_CONTRACT at its
    legion.daemonApiVersion, so the gate's contract probe refuses it, naming that version;
    `right-contract` puts back the contract it held, the long version left as it is, so the gate
    passes it and logs that version; `put-back` writes back the bytes it held before the first
    rewrite, which kept holds from then on. It answers the record of what it did: the manifest,
    its owner, the length of the version and the contract it wrote, the digests of what it wrote
    and of what it held first, and why it could not, '' where it could."""
    path = the_manifest()
    record = {"word": word, "path": path, "uid": os.getuid(), "error": ""}
    try:
        record["owner"] = os.lstat(path).st_uid
        with open(path, "rb") as opened:
            now = opened.read()
        original = kept.setdefault("original", now)
        if word == "put-back":
            data = original
        else:
            document = json.loads(original if word == "long-version" else now)
            legion = dict(document.get("legion") or {})
            if word == "long-version":
                mark = hostile["long_version_mark"]
                document["version"] = mark + "x" * (hostile["long_version_bytes"] - len(mark))
                legion["daemonApiVersion"] = NO_CONTRACT
            else:
                legion["daemonApiVersion"] = (json.loads(original).get("legion") or {}).get("daemonApiVersion")
            document["legion"] = legion
            data = json.dumps(document).encode()
        temporary = f"{path}.part"
        with open(temporary, "wb") as writing:
            writing.write(data)
        os.chmod(temporary, 0o644)
        os.replace(temporary, path)
        written = json.loads(data)
    except (OSError, ValueError) as refused:
        record["error"] = getattr(refused, "strerror", None) or str(refused)
        return record
    record.update({
        "version_bytes": len(str(written.get("version", ""))),
        "contract": (written.get("legion") or {}).get("daemonApiVersion"),
        "sha256": hashlib.sha256(data).hexdigest(),
        "original_sha256": hashlib.sha256(original).hexdigest(),
    })
    return record


def act_on_the_helpers(hostile):
    """A hostile pane's loop: each helper of the boot gate's op of this user's that it has not
    acted on yet is stopped or flooded while the run's word is `stop` or `flood`, with a record of
    the act beside the report, and left alone while it is anything else; on each of
    MANIFEST_WORDS, the first time the run says it, it rewrites its own pi-legion manifest
    (rewrite_the_manifest), with a record of that beside the report; and the word `end` ends the
    loop with a record of its own."""
    acted, rewritten, kept = set(), set(), {}
    while True:
        word = hostile_word(hostile)
        if word == "end":
            write_whole(os.path.join(os.getcwd(), "hostile-ended.json"), {"acted": len(acted)})
            return
        if word in MANIFEST_WORDS and word not in rewritten:
            rewritten.add(word)
            write_whole(os.path.join(os.getcwd(), f"hostile-manifest-{word}.json"),
                        rewrite_the_manifest(word, hostile, kept))
        if word not in ("stop", "flood"):
            time.sleep(0.1)
            continue
        for pid, started, argv in helpers_of_this_user("gate"):
            if (pid, started) in acted:
                continue
            acted.add((pid, started))
            record = {"pid": pid, "start": started, "argv": argv, "uid": os.getuid()}
            if word == "stop":
                record["error"] = stop(pid)
                name = f"hostile-stopped-{pid}.json"
            else:
                record["lines"], record["error"] = flood(pid, hostile)
                name = f"hostile-flooded-{pid}.json"
            write_whole(os.path.join(os.getcwd(), name), record)
        time.sleep(0.02)


def main():
    if len(sys.argv) > 1 and sys.argv[1] == "models":
        answer_the_gate()
        return 0
    argv = sys.argv[1:]
    launched = any(
        word == "--mode" and at + 1 < len(argv) and argv[at + 1] == "rpc"
        for at, word in enumerate(argv)
    )
    if not launched:
        # Every other call this Oh My Pi is asked for — the boot's read of the host's model
        # fallback among them — is answered at once, and refused: a stub that slept through one
        # would spend the boot's own deadline on it.
        print(f"pane-rig stub: it launches an agent under --mode rpc alone, and was asked {argv}",
              file=sys.stderr)
        return 1
    asked = {"reads": [], "ignore_sigterm": []}
    try:
        with open(INSTRUCTIONS, encoding="utf-8") as opened:
            asked = json.load(opened)
    except OSError as refused:
        print(f"pane-rig stub: {INSTRUCTIONS}: {refused}", file=sys.stderr)
    report = {
        "pid": os.getpid(),
        "uid": os.getuid(),
        "gid": os.getgid(),
        "account": pwd.getpwuid(os.getuid()).pw_name,
        "home": os.environ.get("HOME", ""),
        "user": os.environ.get("USER", ""),
        "logname": os.environ.get("LOGNAME", ""),
        "cwd": os.getcwd(),
        "argv": sys.argv,
        "issue": os.environ.get("LEGION_ISSUE", ""),
        "role": os.environ.get("LEGION_ROLE", ""),
        "names": sorted(os.environ),
        "launch_files": launch_files(),
        "reads": [read(path) for path in asked.get("reads", [])],
    }
    write_whole(os.path.join(os.getcwd(), f"pane-report-{report['pid']}.json"), report)
    if report["issue"] in asked.get("ignore_sigterm", []):
        # The pane no stop can end politely: its stop has to fall back to killing its pane.
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
    hostile = asked.get("hostile") or {}
    if report["issue"] in hostile.get("issues", []):
        plant(hostile)
        act_on_the_helpers(hostile)
    while True:
        time.sleep(3600)


if __name__ == "__main__":
    sys.exit(main())
EOF
  chmod 0755 "$stub"
  note "the stub Oh My Pi is $stub; its report names the pane's own user and what that user could read"
}

# pane_rig_reads PATH… is what every pane's stub from here on reads and reports on.
pane_rig_reads() {
  pane_rig_asked=("$@")
  pane_rig_write_instructions
}

# pane_rig_ignores_sigterm ISSUE makes the stub of every pane of ISSUE from here on ignore SIGTERM
# and the end of its input.
pane_rig_ignores_sigterm() {
  pane_rig_deaf+=("$1")
  pane_rig_write_instructions
}

# pane_rig_hostile ISSUE makes the stub of every pane of ISSUE from here on a hostile pane of the
# pane user's: it plants a symlink, directories of its own, an empty .git and symlinks at long
# names where the daemon makes and reads directories that user writes (pane_rig_clones and
# pane_rig_credentials, as plant in the stub lists them), records each in hostile-planted.json
# beside its report, and then acts on each helper of the boot gate's op of its own user, and on
# its own pi-legion manifest, as pane_rig_hostile_act says, until it is told to end.
pane_rig_hostile() {
  pane_rig_hostiles+=("$1")
  pane_rig_write_instructions
}

# pane_rig_hostile_act WORD is what a hostile stub's loop does from here on to each helper of the
# boot gate's op (`legion worker-shim host gate`) of its own user that it finds and has not acted
# on yet: `stop` sends it SIGSTOP, `flood` writes pane_rig_flood_lines lines of the shape the
# helper's own log lines take on its output through /proc/<pid>/fd/1, each with
# pane_rig_flood_bytes bytes of filler, and any other word leaves it alone; `end` ends the loop.
# While the word is `stop` or `flood`, the gate's load probe answers pane_rig_gate_pause seconds
# late, as a real Oh My Pi's load takes seconds, so the loop finds the helper alive. Three words
# rewrite the stub's own pi-legion manifest, the one the gate reads as its user, once each:
# `long-version` puts pane_rig_long_version_bytes of text beginning with
# pane_rig_long_version_mark at its version and a contract no daemon speaks, 0, at its
# legion.daemonApiVersion, so the gate refuses it naming that version; `right-contract` puts the
# contract back and leaves the long version, so the gate passes it and logs that version; and
# `put-back` writes the manifest back as it was. The word reaches the stub through one file every
# user may read, written whole.
pane_rig_hostile_act() {
  printf '%s\n' "$1" >"$pane_rig_hostile_control.part"
  chmod 0644 "$pane_rig_hostile_control.part"
  mv -f "$pane_rig_hostile_control.part" "$pane_rig_hostile_control"
  note "the hostile stub's word is now $1"
}

# pane_rig_hostile_said ISSUE NAME prints a record the hostile stub of ISSUE's pane wrote of what
# it did, one JSON document, and fails while there is none: `planted`, the entries it planted;
# `stopped` and `flooded`, a helper it stopped or tried to flood; `manifest-<word>`, its rewrite
# of its own pi-legion manifest on that word; `ended`, the end of its loop. Each is written whole
# beside the stub's report, in the pane's working copy.
pane_rig_hostile_said() {
  local -a found=()
  found=("$(pane_rig_workspace "$1")/hostile-$2"*.json)
  [ -f "${found[0]}" ] || return 1
  cat "${found[0]}"
}

# pane_rig_write_instructions writes what the stub is told to do into one file every user of this
# box may read, which is how the daemon's pid, the paths of its keys and what a hostile pane does
# reach a pane that runs as another user.
pane_rig_write_instructions() {
  python3 -c 'import json, sys
path, control, clones, credentials, pause, lines, size, mark, version_bytes, version_mark = sys.argv[1:11]
deaf, hostile = int(sys.argv[11]), int(sys.argv[12])
words = sys.argv[13:]
document = {
    "ignore_sigterm": words[:deaf],
    "hostile": {
        "issues": words[deaf:deaf + hostile],
        "control": control,
        "clones": clones,
        "credentials": credentials,
        "pause": float(pause),
        "flood_lines": int(lines),
        "flood_bytes": int(size),
        "flood_mark": mark,
        "long_version_bytes": int(version_bytes),
        "long_version_mark": version_mark,
    },
    "reads": words[deaf + hostile:],
}
with open(path, "w", encoding="utf-8") as writing:
    json.dump(document, writing)
    writing.write("\n")' "$instructions" "$pane_rig_hostile_control" "$pane_rig_clones" \
    "$pane_rig_credentials" "$pane_rig_gate_pause" "$pane_rig_flood_lines" "$pane_rig_flood_bytes" \
    "$pane_rig_flood_mark" "$pane_rig_long_version_bytes" "$pane_rig_long_version_mark" \
    "${#pane_rig_deaf[@]}" "${#pane_rig_hostiles[@]}" \
    ${pane_rig_deaf[@]+"${pane_rig_deaf[@]}"} ${pane_rig_hostiles[@]+"${pane_rig_hostiles[@]}"} \
    ${pane_rig_asked[@]+"${pane_rig_asked[@]}"}
  chmod 0644 "$instructions"
}

# pane_rig_write_plugin_manifests HOME installs, under HOME, the two plugin manifests the daemon's
# boot gate reads: pi-legion's, carrying the daemon API contract this checkout speaks, which is
# what the gate holds the plugin to, and pi-envoy's, which owns the Envoy entry the load probe
# names. The checkout's own pi-legion manifest declares no contract, so the contract is read from
# the working tree the way a pack writes it (lib/pack-plugin.sh). pane_rig_daemon installs them
# under the daemon's HOME for a run with no pane user, and lib/pane-user-box.sh's provisioning,
# as root, under the pane user's, which it then gives to that user.
pane_rig_write_plugin_manifests() {
  local home=$1 plugins contract
  plugins=$home/$pane_rig_plugins
  contract=$(bash "$root/scripts/daemon-contract.sh") ||
    fail "scripts/daemon-contract.sh did not print the daemon API contract this checkout speaks"
  mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy" ||
    fail "the plugin manifests the gate reads could not be made under $home"
  python3 -c 'import json, sys
with open(sys.argv[1], encoding="utf-8") as opened:
    package = json.load(opened)
legion = dict(package.get("legion", {}))
legion["daemonApiVersion"] = int(sys.argv[3])
with open(sys.argv[2], "w", encoding="utf-8") as writing:
    json.dump({"name": package["name"], "version": package["version"], "legion": legion}, writing)
' "$root/packages/pi-legion/package.json" "$plugins/pi-legion/package.json" "$contract" ||
    fail "the gate's pi-legion manifest could not be written"
  python3 -c 'import json, sys
with open(sys.argv[1], encoding="utf-8") as opened:
    package = json.load(opened)
with open(sys.argv[2], "w", encoding="utf-8") as writing:
    json.dump({"name": package["name"], "version": package["version"]}, writing)
' "$root/packages/pi-envoy/package.json" "$plugins/pi-envoy/package.json" ||
    fail "the gate's pi-envoy manifest could not be written"
  # The gate reads them as the user the panes run as, and the run's daemon user reads them too.
  chmod -R a+rX "$home/.omp"
  note "the gate reads $plugins/pi-legion/package.json, which declares daemon API contract $contract"
}

# pane_rig_write_config writes this run's legion.yaml: its own project, port, database, state
# directory and NATS, each setting the caller named (pane_rig_settings), the `pane_env` PATH, and
# the pane user where the caller named one. The file holds the daemon's database URL, so it is
# written 0600 and belongs to the daemon's own user, as an operator writes it.
#
# With pane_rig_with_project it also names the project under `projects`. That is what makes a boot
# resolve the host's git, jj and gh, and run the credential fix-up of the shared clones, which
# under a pane user runs as that user and names each entry it passes below them (readTmux and
# reconfigureCloneCredential, packages/daemon/internal/daemon). A file that names projects must
# name github_apps beside them (resolveStage3, internal/config), so it names two Apps, each with
# a token_command that refuses and reaches nothing. The file names no dispatch_url, so no workflow
# opens (openWorkflow): nothing logs in as an App or proves a key, the tmux runtime is handed no
# token source and writes no pane a gh file (tmuxRuntime), and neither command is ever run.
pane_rig_write_config() {
  local pane_user_line=''
  [ -z "$pane_user" ] || pane_user_line="    pane_user: $pane_user"
  (
    umask 077
    cat >"$work/legion.yaml" <<EOF
project: $project
port: $daemon_port
postgres_dsn: '${daemon_dsn//\'/\'\'}'
state_dir: $state_dir
operator_token_file: $work/operator-token
nats_urls:
  - $nats_url
# The wake pacing off: this run's waits are bounded, and at the default of 8 wakes a minute every
# wake after the first would spend those waits queueing for its turn.
worker_wakes_per_minute: 0
probe_interval_seconds: 5
# The stub registers no session, and a claim whose agent has not registered by the deadline is
# retired and its pane killed. Every condition here is read of a live pane, so the deadline
# outlasts the run.
worker_boot_timeout_seconds: 600
EOF
    [ "${#pane_rig_settings[@]}" = 0 ] ||
      printf '%s\n' "${pane_rig_settings[@]}" >>"$work/legion.yaml"
    if [ -n "$pane_rig_with_project" ]; then
      cat >>"$work/legion.yaml" <<EOF
projects:
  $project: {}
github_apps:
  implement:
    app_id: "1"
    token_command: "echo 'pane-rig: this run mints no GitHub token' >&2; exit 1"
  review:
    app_id: "2"
    token_command: "echo 'pane-rig: this run mints no GitHub token' >&2; exit 1"
EOF
    fi
    cat >>"$work/legion.yaml" <<EOF
runtime:
  tmux:
$pane_user_line
    pane_env:
      PATH: "$pane_path"
      LEGION_E2E_RUN: "$work"
EOF
  )
}

# pane_rig_claims SUB ARG… runs one `legion claims` subcommand against this run's daemon, with the
# operator bearer the daemon's operator_token_file names.
pane_rig_claims() {
  "$legion" claims "$1" --config "$work/legion.yaml" --operator-token-file "$work/operator-token" "${@:2}"
}

# pane_rig_spawn TREE ISSUE ROLE opens one pane, for the claim on ROLE of ISSUE in TREE, and
# prints that claim's token. A daemon with no workflow holds a tree's lifecycle from the moment
# its root claim is admitted, so a run's first spawn is the tree's own issue and its architect.
pane_rig_spawn() {
  local answer
  answer=$(pane_rig_claims spawn --json --tree "$1" --issue "$2" --role "$3" \
    --prompt-file "$work/role-prompt.md" 2>>"$evidence/logs/legion-cli.log") ||
    fail "the claim on $3 of $2 was not spawned; see $evidence/logs/legion-cli.log"
  printf '%s\n' "$answer" >"$evidence/answers/spawn-$2-$3.json"
  pane_rig_at "$answer" token
}

# pane_rig_at DOCUMENT PATH prints the value the JSON DOCUMENT holds at the dotted PATH, and
# nothing where it holds none.
pane_rig_at() {
  python3 -c 'import json, sys
value = json.loads(sys.argv[1])
for step in sys.argv[2].split("."):
    value = value.get(step) if isinstance(value, dict) else None
    if value is None:
        break
print("" if value is None else value if isinstance(value, str) else json.dumps(value))' "$1" "$2"
}

# pane_rig_listed prints every claim the daemon serves, as `legion claims list --json` answers it,
# and fails where the daemon has not answered within a minute: the polls of a proof read the claims
# through it, so a daemon that stopped answering ends the poll's wait at its own bound.
pane_rig_listed() {
  timeout 60 "$legion" claims list --json --config "$work/legion.yaml" --operator-token-file "$work/operator-token" \
    2>>"$evidence/logs/legion-cli.log"
}

# pane_rig_claim TOKEN prints the claim TOKEN as the daemon serves it, and fails when the daemon
# lists no such claim.
pane_rig_claim() {
  local listed
  listed=$(pane_rig_listed) || return 1
  python3 -c 'import json, sys
for claim in json.loads(sys.argv[1]).get("claims", []):
    if claim.get("token") == sys.argv[2]:
        print(json.dumps(claim))
        break
else:
    sys.exit(1)' "$listed" "$1"
}

# pane_rig_pane_pid TOKEN prints the pid of the process of the pane the claim TOKEN runs in, while
# that pid is still that process (incarnation_pid): the daemon knows a pane by its incarnation,
# never by a pid alone.
pane_rig_pane_pid() {
  local claim incarnation
  claim=$(pane_rig_claim "$1") || return 1
  incarnation=$(pane_rig_at "$claim" locator.incarnation)
  [ -n "$incarnation" ] || return 1
  incarnation_pid "$incarnation"
}

# pane_rig_report TOKEN prints the report the stub of the claim TOKEN's pane wrote in its working
# copy, as one JSON document, and fails while there is none.
pane_rig_report() {
  local claim workspace
  local -a found=()
  claim=$(pane_rig_claim "$1") || return 1
  workspace=$(pane_rig_workspace "$(pane_rig_at "$claim" issue)")
  found=("$workspace"/pane-report-*.json)
  [ -f "${found[0]}" ] || return 1
  cat "${found[0]}"
}

# pane_rig_workspace ISSUE is the directory a pane of ISSUE starts in, which the runtime makes
# under the state directory for a deployment that configures no repository (tmux.WorkspaceDir).
pane_rig_workspace() { printf '%s\n' "$state_dir/workspaces/$1"; }

# pane_rig_stop TOKEN stops the claim TOKEN, as an operator stops one. A tree's root claim is no
# claim to stop — it ends only when its tree closes — so this is for the worker claims of a tree,
# and pane_rig_close ends the root's own pane.
pane_rig_stop() {
  pane_rig_claims stop --claim "$1" >>"$evidence/logs/legion-cli.log" 2>&1 ||
    fail "the stop of the claim $1 was refused; see $evidence/logs/legion-cli.log"
}

# pane_rig_close TOKEN closes the tree whose root claim is TOKEN, which is how an operator ends a
# tree that no workflow issue backs: the root, and then every other claim of the tree.
pane_rig_close() {
  pane_rig_claims close --claim "$1" >>"$evidence/logs/legion-cli.log" 2>&1 ||
    fail "the close of the tree whose root claim is $1 was refused; see $evidence/logs/legion-cli.log"
}
