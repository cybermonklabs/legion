#!/usr/bin/env bash
# The pod proof of the three session states (dispatch://INFRA-392): a session is live,
# unresponsive or gone by its registration record's age alone, and an unresponsive session is not
# dead — it keeps its role claim and its issue claim, messages are stored for it, no replacement is
# started for it, and nothing but the gone horizon takes any of that away.
#
# It is not a CI job. It drives real agent sessions of both plugin hosts — Oh My Pi on this
# checkout's @sjawhar/pi-envoy and Claude Code on this checkout's packages/claude-envoy — against
# an Envoy listener and a NATS server built from this checkout, so it needs a model route, which a
# Legion pod has and a hosted runner does not. Its row in .github/e2e-scripts.json is therefore
# under `elsewhere`.
#
#   LEGION_E2E_MODEL_BASE_URL=… LEGION_E2E_MODEL_KEY_FILE=… LEGION_E2E_MODEL_ID=anthropic/… \
#     LEGION_E2E_CLAUDE_MODEL=… ENVOY_SESSION_STATES_PG_DSN=… \
#     bash scripts/e2e/envoy-session-states.sh
#
# Nothing that names a deployment is defaulted: the model endpoint, its key file, the model ids and
# the PostgreSQL are the operator's to name, and an unset one is refused by name before the run
# starts anything. This repository is public, so no endpoint, host, tailnet, account or private
# repository name is written here.
#
# ---- inputs ---------------------------------------------------------------------------------------
# - LEGION_E2E_MODEL_BASE_URL (required for every check that needs a model turn; an http:// or
#   https:// URL with no credentials in it) is the Anthropic-compatible endpoint this pod's own
#   model route answers on. Both runtimes call it, so no Anthropic key is needed.
# - LEGION_E2E_MODEL_KEY_FILE (same) names a file holding that endpoint's key. It is copied once
#   (0600) into the run's work directory and preflighted (lib/model-endpoint.sh) before anything
#   starts: the endpoint must accept it, and must refuse a call with no key.
# - LEGION_E2E_MODEL_ID (same) is the `anthropic/<id>` Oh My Pi runs; it reaches the endpoint
#   through its Anthropic provider.
# - LEGION_E2E_CLAUDE_MODEL (same) is the model id Claude Code runs (ANTHROPIC_MODEL).
# - ENVOY_SESSION_STATES_PG_DSN (required for every check that reads an issue claim) is a loopback
#   PostgreSQL with pgvector the run creates its own database in and drops on exit. This script
#   starts no database; docs/solutions/testing/ holds a recipe that starts one in a pod with no
#   root ("The real Dispatch stack runs inside a Legion pod with no Postgres, no docker and no
#   root").
# - LEGION_E2E_OMP_PATH (default the `omp` on PATH, else the worker image's /opt/omp/bin/omp) is
#   the Oh My Pi the proof's sessions run.
# - LEGION_E2E_CLAUDE_CODE_PIN (default the worker image's /opt/legion/claude-code) is the
#   directory holding the package.json and package-lock.json that pin @anthropic-ai/claude-code.
#   The image carries the pin and no Claude Code, so the run installs that exact release under
#   $TMPDIR with `npm ci` and holds its --version to the pin, as a pod's own launch does
#   (claudeCodeBlock, packages/daemon/internal/runtime/sandbox/plugins.go).
# - ENVOY_SESSION_STATES_CHECKS, or --checks <names>, is the comma-separated list of named checks
#   to run; unset, every check runs. --list prints every name with what it needs. A selection is an
#   operator's explicit choice and the summary line says which selection ran: no check ever skips
#   itself, what a selected check needs is required of the inputs, and a model route that cannot
#   reach a runtime fails the run by name before any check starts.
# - ENVOY_SESSION_STATES_EVIDENCE_DIR (default a fresh directory under $TMPDIR, kept and printed)
#   holds the run's transcript, every service's log, every agent's log and each check's answers.
#
# Everything the run installs — the Go binaries, Claude Code and the two plugin builds — goes
# under $TMPDIR, never /tmp and never the home directory: a pod's own disk is small, and filling
# it evicts the pod with every role in it.
#
# ---- the windows, and why they are these numbers ------------------------------------------------
# The two running listeners judge every record with
#   ENVOY_SESSION_LIVE_WINDOW=30s     a stall reads unresponsive six heartbeats after the last one
#   ENVOY_SESSION_GONE_HORIZON=10m    longer than check 2's bus outage, so it does not read gone
#                                     while it is only stalled
#   ENVOY_SESSION_REAP_INTERVAL=20s   each listener reads the bucket's age on this pass, inside the
#                                     one topology read check 8 allows, and a record past the
#                                     horizon is deleted promptly
#   ENVOY_ROLE_CLAIM_REAP_INTERVAL=20s  the role claim reaper has a period of its own, five
#                                     minutes by deployment default, and checks 4 and 6 wait out a
#                                     pass of it; at that default each wait would cost five minutes
# and every plugin heartbeats at ENVOY_HEARTBEAT_MS=5000, so a live session refreshes six times
# inside the live window: the shipping margin — three refreshes inside five minutes
# (SESSION_HEARTBEAT_MS and SESSION_LIVE_WINDOW_MS, packages/contracts/src/envoy-session.ts) —
# kept at this scale. Check 6 runs a listener of its own at a 90s gone horizon, because the one
# thing that check measures is the latency from a SIGKILL to `gone`, and ten minutes of waiting
# would measure the same boundary no better.
#
# The session bucket's maximum age is 2h for the whole run but check 8: the run's provisioning step
# (fixturebuckets, the table's apply) makes the bucket at the table's 2h, and the setup checks that
# both listeners read that age. At the 5 minutes of a bucket an older listener created, JetStream
# would remove a stalled session's key at five minutes — before the gone horizon can be reached —
# so no stalled session could ever read `unresponsive` and nothing above could be proved at all.
# No listener writes the age: the provisioning step owns it (`envoy-infra topology apply
# --session-max-age` in a deployment), and each listener reads the deployed age and the inputs'
# digest on every topology read. Check 8 is the proof of that route: a second apply raises the age
# to 3h, and both running listeners report the raised age and the new digest within one read; a
# third apply asks for 5m, and is refused, since the apply never lowers an age (JetStream would
# delete every record older than a lower one at once), and both listeners still report 3h.
#
# Check 9 holds a quiet window of 11 minutes (quiet_window), longer than the interest row's
# five-minute refresh age (store.InterestRefreshAge) and the known record's ten-minute one
# (session.KnownSessionRefreshAge), so a heartbeat path that rewrote either record at its age would
# move that record's revision inside the window. At ENVOY_HEARTBEAT_MS=5000 a session heartbeats
# about 132 times in it, and the check asks for 100 unchanged registrations of each session: the
# margin is for a host's own timer, never for a heartbeat that took the full path, which the full
# count shows by itself. The registration counter has no session label, so each session's own
# count is read off the writes of its entry that a watcher of $KV.envoy_sessions.<session id> sees
# inside the window, and an unchanged registration is one compare-and-swap of that entry. While the
# full count and both records' revisions stand still, the writes of the two sessions together may
# pass the counter's unchanged rise by no more than the heartbeats that straddle its two reads, and
# each session's writes, less the writes other than unchanged registrations that this total and the
# counter's rise leave room for, must reach the 100. It runs at whatever maximum age the session
# bucket carries when it starts, 5m once check 8 has run, because each heartbeat writes the
# session's entry far inside either age.
#
# ---- the named checks ---------------------------------------------------------------------------
# Each prints `PASS <name>` or `FAIL <name>: <reason>`, every selected check runs whatever the one
# before it did, and the last line says how many ran and how many passed. The eight requirements of
# this issue's proof map onto ten names, because requirement 3 holds separate things whose needs
# differ and a reader has to be told which of them held; an eleventh name, 9, proves that every
# heartbeat of a real session whose registration did not change takes the listener's unchanged
# registration path, which writes the session's entry and neither of its records:
#   1  stalled-session-reads-unresponsive     (3) -> 3a send-to-stalled-session-is-stored
#   2  bus-outage-keeps-claims                       3b stored-deliveries-arrive-once
#   4  role-claim-survives-lookups                   3c role-route-reaches-its-holder
#   5  issue-claim-refuses-the-stalled-holder
#   6  gone-only-past-the-horizon
#   7  every-plugin-shows-the-state
#   8  max-age-change-reaches-both-listeners
#   9  unchanged-heartbeats
#
# ---- what the run starts, and what stops it ------------------------------------------------------
# A NATS server (internal/testnats/cmd/natsd), two Envoy listeners on ports held from the kernel's
# choice until each serves on it (lib/held-port.py through lib/rig.sh), a Dispatch server, up to
# two agent processes and two short-lived listeners of the run's own. Every one of them is
# stopped on any exit, by the pid it was started as; the run's database is dropped and its work
# directory removed. The run is re-runnable: it takes a work directory of its own each time and
# inherits no DISPATCH_*, ENVOY_*, NATS_*, OMP*, PI_*, ANTHROPIC_*, CLAUDE_*, PGHOSTADDR,
# PGSERVICE or PGSERVICEFILE variable of the caller's. natsd listens on a loopback address it
# claims for this script's process (-claim-for $$; 127.0.0.1 off Linux), read from its log, and
# check 2's restart (restart_natsd) is given that address and port back with -a and -p. Nothing
# removes that claim's file: once this script has exited the address is free, and the next claim
# on this machine sweeps the file (internal/testport's Claim).
set -Eeuo pipefail
# The run's shell is a child subreaper, so every process the run starts stays below it
# (lib/subreaper.sh).
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

# This script's own three ENVOY_SESSION_STATES_* inputs are read first: the sweep below drops every
# ENVOY_* variable of the caller's, so that nothing the run starts inherits a Legion pane's real
# listener, bus or Dispatch, and it would otherwise drop these with them.
pg_dsn=${ENVOY_SESSION_STATES_PG_DSN:-}
wanted=${ENVOY_SESSION_STATES_CHECKS:-}
evidence=${ENVOY_SESSION_STATES_EVIDENCE_DIR:-}
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with the rest: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
for variable in $(compgen -e); do
  case $variable in
    DISPATCH_* | ENVOY_* | NATS_* | OMP* | PI_* | ANTHROPIC_* | CLAUDE_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$variable" ;;
  esac
done

root=$(cd "$(dirname "$0")/../.." && pwd)
check=setup
timeout_hook=
ran=0
passed=0
selection=all
reason=
answer=/dev/null
api_status=
# measured_kill_latency is check 6's one number: the seconds from the SIGKILL to the first read of
# `gone`. It is printed where it is measured and again in the summary, because a latency is the
# kind of fact a reader quotes.
measured_kill_latency=

# ---- the check table ----------------------------------------------------------------------------
# Each row is `<name>[ <need>…]`: what the check needs beyond the listener and NATS the run always
# builds. `omp` and `claude` are agent runtimes it starts; `model` is a check that has an agent
# take a model turn, and is the one need that makes the model route required; `dispatch` is a
# check that reads or writes an issue claim.
checks=(
  "stalled-session-reads-unresponsive omp"
  "bus-outage-keeps-claims dispatch"
  "send-to-stalled-session-is-stored"
  "stored-deliveries-arrive-once omp dispatch model"
  "role-route-reaches-its-holder omp dispatch model"
  "role-claim-survives-lookups"
  "issue-claim-refuses-the-stalled-holder dispatch"
  "gone-only-past-the-horizon omp claude model"
  "every-plugin-shows-the-state omp claude model"
  "max-age-change-reaches-both-listeners"
  "unchanged-heartbeats omp claude"
)

usage() {
  cat <<'EOF'
envoy-session-states.sh — the pod proof of live, unresponsive and gone (dispatch://INFRA-392)

  bash scripts/e2e/envoy-session-states.sh [--checks <name,name,…>] [--list]

--checks, or ENVOY_SESSION_STATES_CHECKS, runs only the named checks; unset, every check runs.
--list prints each check's name and what it needs beyond the listener and NATS.
EOF
}

list_checks() {
  local row name rest
  for row in "${checks[@]}"; do
    name=${row%% *}
    rest=${row#* }
    [ "$rest" != "$row" ] || rest="nothing more"
    printf '%-42s %s\n' "$name" "$rest"
  done
}

# wanted, pg_dsn and evidence were read above, before the sweep.
while [ $# -gt 0 ]; do
  case $1 in
    --checks)
      [ $# -ge 2 ] || {
        echo "--checks needs a comma-separated list of check names" >&2
        exit 2
      }
      wanted=$2
      shift 2
      ;;
    --checks=*)
      wanted=${1#--checks=}
      shift
      ;;
    --list)
      list_checks
      exit 0
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      usage >&2
      exit 2
      ;;
  esac
done

[ -n "$evidence" ] || evidence=$(mktemp -d "${TMPDIR:-/tmp}/envoy-session-states-evidence.XXXXXXXX")
mkdir -p "$evidence/logs" "$evidence/answers"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"

work=$(mktemp -d "${TMPDIR:-/tmp}/envoy-session-states.$$.XXXXXXXX")
# Every program the run execs from here on carries its mark (run_marks, lib/process-tree.sh); each
# start that gives its program exactly the settings it names (the listeners, Dispatch, the CLI and
# Claude Code through --setting and exec_with_env, the Oh My Pi agent through `env -i`) names the
# mark itself, and a fork of this shell that execs nothing carries none and is stopped by its pid
# (run_marks' comment there). The transcript's tee, started above, carries none.
export LEGION_E2E_RUN=$work

note() { echo "   $*"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
begin() { echo "== $1"; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/host-tools.sh
. "$root/scripts/e2e/lib/host-tools.sh"

# ---- the selection ------------------------------------------------------------------------------
selected=()
needs=
if [ -z "$wanted" ]; then
  for row in "${checks[@]}"; do selected+=("${row%% *}"); done
else
  selection=$wanted
  IFS=, read -r -a asked <<<"$wanted"
  for name in "${asked[@]}"; do
    [ -n "$name" ] || continue
    found=
    for row in "${checks[@]}"; do [ "${row%% *}" != "$name" ] || found=1; done
    [ -n "$found" ] || fail "'$name' is no check of this proof; --list prints every name"
    selected+=("$name")
  done
  [ ${#selected[@]} -gt 0 ] || fail "--checks named no check"
fi
for name in "${selected[@]}"; do
  for row in "${checks[@]}"; do
    [ "${row%% *}" = "$name" ] || continue
    [ "${row#* }" = "$row" ] || needs="$needs ${row#* }"
  done
done
needs_omp=
needs_claude=
needs_dispatch=
needs_model=
case " $needs " in *" omp "*) needs_omp=1 ;; esac
case " $needs " in *" claude "*) needs_claude=1 ;; esac
case " $needs " in *" dispatch "*) needs_dispatch=1 ;; esac
case " $needs " in *" model "*) needs_model=1 ;; esac
# Dispatch is reached by the `dispatch` command the pi-envoy pack ships, and every agent needs that
# pack too, so one need pulls the other's build.
[ -z "$needs_dispatch" ] || needs_omp=${needs_omp:-build-only}

# ---- the run's state ----------------------------------------------------------------------------
natsd_pid=
listener_a_pid=
listener_b_pid=
listener_a_keeper_pid=
listener_b_keeper_pid=
dispatch_keeper_pid=
shortlistener_pid=
dispatch_pid=
exceptions_pid=
role_forwards_pid=
entry_writes_pid=
omp_pid=
omp_fd=
claude_pid=
claude_fd=
database=
nats_host=
nats_port=
nats_url=
port_a=
port_b=
short_port=
dispatch_port=
dispatch_url=
omp_session=
claude_session=
claude_bin=
claude_version=
# pg_dsn is read at the top, before the sweep.
# The windows every reader of this run judges a record's age against; the header says why each is
# this number.
live_window=30s
gone_horizon=10m
reap_interval=20s
role_reap_interval=20s
heartbeat_ms=5000
max_age=2h
max_age_shown=2h0m0s
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# older_bucket_max_age is the 5m maximum age of a bucket an older listener created. The live
# bucket keeps that age until ENVOY_SESSION_MAX_AGE raises it. A listener of this build creates a
# bucket at 2h.
older_bucket_max_age=5m
older_bucket_max_age_shown=5m0s
# Check 9's quiet window in seconds, the unchanged registrations it asks of each session over it,
# and how far a session's last_seen may stand behind the window's end read: three heartbeats. The
# header says why the window is this long.
quiet_window=660
unchanged_per_session=100
fresh_bound_ms=15000
# What the last read of listener A's /metrics carried of envoy_listener_registrations_total
# (registrations), what check 9's wait for its sessions to settle last saw (registrations_settled),
# and the last heartbeat and state the last registry_last_seen read answered.
reg_full=
reg_unchanged=
settled_full=
settled_unchanged=
settled_at=
seen_last=
seen_state=
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# older_bucket_max_age is the 5m maximum age of a bucket an older listener created. The live
# bucket keeps that age until ENVOY_SESSION_MAX_AGE raises it. A listener of this build creates a
# bucket at 2h.
older_bucket_max_age=5m
older_bucket_max_age_shown=5m0s
=======
# raised_max_age is check 8's raise, applied over the run's 2h; lowered_max_age is the age it then
# asks for and is refused, the 5m of a bucket an older listener created.
raised_max_age=3h
raised_max_age_shown=3h0m0s
lowered_max_age=5m
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

# own_session PIDFILE COMMAND… runs COMMAND in a session of its own and writes its pid and its start
# time to PIDFILE (record_pid_sh, lib/process-tree.sh, before it execs COMMAND, so both are
# COMMAND's own). Every agent this proof stalls needs one. A stopped process in the run's own
# process group makes the kernel send that whole group a SIGHUP and a SIGCONT the moment the group
# counts as orphaned — which under a supervisor it already does — so a plain `kill -STOP` would kill
# this script and un-stall the very session it meant to stall. The pid comes back through a file
# because `setsid --fork` returns at once and `$!` is the pid of a process that has already gone.
own_session() {
  local pidfile=$1
  shift
  setsid --fork sh -c "$record_pid_sh" record-pid "$pidfile" "$@"
}

# agent_pid PIDFILE VAR waits for the pid and start the new session wrote, assigns the pid to VAR and
# records its start (started_at), which stop_agent's signals are held to.
agent_pid() {
  local waited=0 pid start
  while [ ! -s "$1" ]; do
    waited=$((waited + 1))
    [ "$waited" -lt 60 ] || return 1
    sleep 0.5
  done
  read -r pid start <"$1" || return 1
  [ -n "$start" ] || return 1
  started_at[$pid]=$start
  printf -v "$2" '%s' "$pid"
}

# stop_agent PID ends one agent process the run started, and only while it still carries the run's
# mark (names_dir and run_marks, lib/process-tree.sh), so a pid the kernel gave to another process
# since is never signalled: a shell that works under this run's work directory names it in its PWD
# and on its command line, and carries no mark. It is continued first: a check stops an agent with
# SIGSTOP, and a stopped process keeps a TERM pending. The agent leads a session of its own
# (own_session), so the TERM to its group (signal_group) reaches what it started. A member that
# outlives that TERM cannot be reached through its group once stop_pid has ended the leader, so
# what the agent started is read while the agent is held stopped (proc_descendants, each with its
# start), and each that still runs after stop_pid and still carries the run's mark is ended by that
# start (kill_held): Claude Code's mid-run stop (claude_stop) is followed by a `--resume` of the
# same session id, beside which nothing of the old one may run on. Cleanup's sweep
# (stop_marked_processes) ends what a stop could not read.
stop_agent() {
  local started=
  [ -n "${1:-}" ] || return 0
  names_dir "$work" "${run_marks[@]}" "$1" || return 0
  signalable "$1" || return 0
  kill -CONT "$1" 2>/dev/null || true
  if freeze_if "$1" "${started_at[$1]:-}" STOP; then
    started=$(proc_descendants "$1" "${started_at[$1]}") || started=
    kill -CONT "$1" 2>/dev/null || true
  fi
  signal_group "$1" TERM
  stop_pid "$1"
  [ -z "$started" ] || kill_held "$work" "${run_marks[@]}" <<<"$started" || true
}

cleanup() {
  local status=$1
  trap - EXIT INT TERM
  set +e
  stop_agent "$omp_pid"
  stop_agent "$claude_pid"
  stop_pid "$exceptions_pid"
  stop_pid "$role_forwards_pid"
  stop_pid "$entry_writes_pid"
  stop_pid "$dispatch_pid"
  stop_pid "$shortlistener_pid"
  stop_pid "$listener_a_pid"
  stop_pid "$listener_b_pid"
  stop_pid "$listener_a_keeper_pid"
  stop_pid "$listener_b_keeper_pid"
  stop_pid "$dispatch_keeper_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$natsd_pid"
  # What outlived its stop, a member of an agent's group that outlived the TERM among them: every
  # process the run marked (both agents carry LEGION_E2E_RUN).
  # The sweep's 2 (a walk that could not read the machine, or a process of the run it could not
  # check, left running) is no clean teardown: it costs the run its status, 1 where it had passed,
  # and the FAIL line below then names the sweep.
  stop_marked_processes "$work" || {
    echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
    [ "$status" -ne 0 ] || { status=1 check=process-sweep; }
  }
  if [ -n "$database" ]; then
    psql "$pg_dsn" -X -q -v ON_ERROR_STOP=1 -c "drop database if exists \"$database\"" >/dev/null 2>&1 ||
      echo "could not drop database $database; drop it by hand" >&2
  fi
  rm -rf "$work"
  [ -z "$measured_kill_latency" ] ||
    echo "   measured SIGKILL-to-gone latency: ${measured_kill_latency}s"
  # The last line is lib/run-verdict.sh's: PASS only for a run that reached run_end, the script's
  # last statement, with every check it ran passed. A failed check fails the run though it reached
  # its end, since run_check goes on to the next check.
  [ "$ran" -eq "$passed" ] || [ "$status" -ne 0 ] || status=1
  run_verdict "$status" \
    "envoy session states e2e: $ran checks ran, $passed passed — PASS ($selection, ${SECONDS}s, evidence: $evidence)" \
    "envoy session states e2e: $ran checks ran, $passed passed — FAIL at $check ($selection, ${SECONDS}s, evidence: $evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

# ---- running a check ----------------------------------------------------------------------------
# A check is a function that returns 0, or sets `reason` and returns 1. run_check reports it and
# goes on to the next, so one failure never hides the checks after it, and the summary counts both.
run_check() {
  local name=$1
  check=$name
  begin "$name"
  reason=
  ran=$((ran + 1))
  if "check_${name//-/_}"; then
    passed=$((passed + 1))
    echo "PASS $name"
  else
    echo "FAIL $name: ${reason:-no reason recorded}" >&2
  fi
}

# refuse MESSAGE records why the running check failed and fails it. A check reads
# `<assertion> || refuse "<what was wrong>"`, so every failure leaves one sentence a reader can act
# on rather than a bare non-zero.
refuse() {
  reason=$1
  return 1
}

# wait_until SECONDS DESCRIPTION COMMAND… polls COMMAND twice a second until it succeeds, and
# fails the check when it has not by SECONDS. It is lib/rig.sh's until_true for a check: a bounded
# named wait that fails its own check instead of ending the run, so the checks after it still run.
wait_until() {
  local limit=$1 what=$2 waited=0
  shift 2
  while [ "$waited" -lt "$((limit * 2))" ]; do
    if "$@" >/dev/null 2>&1; then return 0; fi
    waited=$((waited + 1))
    sleep 0.5
  done
  refuse "timed out after ${limit}s waiting for $what"
}

# log_count FILE PATTERN is how many lines of FILE match PATTERN: 0 for a file holding none, and 0
# for one that is not there yet. `grep -c` prints the count and still exits 1 when it is 0, so a
# `… || printf 0` fallback prints that 0 and another after it and leaves a number no arithmetic
# can read.
log_count() {
  local count
  count=$(grep -c -- "$2" "$1" 2>/dev/null) || count=0
  printf '%s\n' "$count"
}

# log_count_at_least FILE PATTERN N: FILE holds at least N lines matching PATTERN. The wait for a
# server that has been restarted, and the wait for one more settled agent turn, are the same
# question asked of a log.
log_count_at_least() { [ "$(log_count "$1" "$2")" -ge "$3" ]; }

# ---- the listener's HTTP surface ------------------------------------------------------------------
# Every call names the listener it asks, because half this proof is that two listeners answer the
# same question the same way. api sets api_status and writes the body to $answer rather than
# printing either: a caller that read the status out of a command substitution would lose the body
# with the subshell, and a refusal here has to be as readable as an answer.
api() { # api PORT METHOD PATH [BODY]
  local port=$1 method=$2 path=$3 body=${4:-} slug
  slug=$(printf '%s' "$path" | tr -c '[:alnum:]' '_' | cut -c1-48)
  answer=$evidence/answers/$check.$port$slug.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H "@$work/envoy-auth-header")
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "http://127.0.0.1:$port$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ]
}

# registered SESSION TOPICS… writes one session's registration straight onto the wire: the
# same POST /v1/interests/subscribe a plugin's heartbeat makes, for the sessions a check needs to
# age by the second rather than by a process's own clock. The listener refuses a registration that
# names a port (sjawhar/legion#2674), and a session receives what its own consumer holds and
# nothing else, so the registration below names no port.
# It asks for the session consumer, as every plugin's registration does (dispatch://INFRA-771):
# a registration that asks for no consumer is refused 409 not_requested and writes nothing
# (`consumerFor`), unless it comes from @sjawhar/pi-envoy 14.1.0 or later, which the listener gives
# a consumer whether or not it asks (`readsUnaskedRelay`, R21 of dispatch://INFRA-3589). This rig's
# registration names no plugin, so without the ask it would be refused, and the session would
# exist for no check to read. It says `self_subscribed` as every plugin's registration does, and
# that field decides no delivery: it records what a session says of itself, which a check
# reads back, and nothing follows from it, which is why no caller chooses it.
registered() {
  local session=$1 body
  shift
  body=$(jq -cn --arg s "$session" --arg d "$work/registered" --arg t "rig $session" --args \
    '{session_id:$s,dir:$d,title:$t,self_subscribed:true,driving:true,topics:$ARGS.positional,
      delivery:{consumer:true}}' "$@")
  api "$port_a" POST /v1/interests/subscribe "$body" ||
    refuse "registering $session answered $api_status: $(head -c 200 "$answer")"
}

# session_state PORT SESSION [INCLUDE] sets `state` to what a listener says of a session: the row's
# own `state` for an answered read, `gone` for the 404 that names no live session. Any other answer
# leaves `state` empty and fails, so a caller never reads a 503 as a verdict. It sets globals
# rather than printing them because the body it leaves in $answer is half the answer, and a command
# substitution would take that body down with its subshell.
session_state() {
  local path=/v1/registry/$2
  [ -z "${3:-}" ] || path="$path?include=$3"
  state=
  api "$1" GET "$path" || true
  case $api_status in
    200) state=$(jq -r '.state' "$answer") ;;
    404) state=$(jq -r '.state // "gone"' "$answer") ;;
    *) return 1 ;;
  esac
}

# state_is PORT SESSION INCLUDE WANT is session_state as a predicate, for wait_until.
state_is() { session_state "$1" "$2" "$3" && [ "$state" = "$4" ]; }

# listed PORT SESSION [INCLUDE] succeeds when GET /v1/sessions names the session exactly once.
listed() {
  local path=/v1/sessions
  [ -z "${3:-}" ] || path="$path?include=$3"
  api "$1" GET "$path" || return 1
  jq -e --arg s "$2" 'map(select(.session_id == $s)) | length == 1' "$answer" >/dev/null
}

# last_seen PORT SESSION prints the session's last registration in epoch milliseconds.
last_seen() {
  api "$1" GET "/v1/registry/$2?include=unresponsive" || return 1
  jq -er '.last_seen' "$answer"
}

# registry_last_seen PORT SESSION sets seen_last and seen_state to the last heartbeat and the state
# that GET /v1/registry/<id>?include=unresponsive,stopped answers for the session. A session whose
# entry is not gone answers its entry's own, live or unresponsive; one with no entry answers its
# known record's, state stopped, whose last_seen the session reaper sets to the last heartbeat of
# the entry it deleted (sessionEntryHandler, cmd/listener/api.go). It fails, both left empty, for
# an answer that carries no last_seen, as the 404 for a session the listener holds no record of
# does. It sets globals, as session_state does, so the answer it leaves in $answer stays readable.
registry_last_seen() {
  seen_last=
  seen_state=
  api "$1" GET "/v1/registry/$2?include=unresponsive,stopped" || return 1
  seen_last=$(jq -er '.last_seen | numbers' "$answer") || {
    seen_last=
    return 1
  }
  seen_state=$(jq -r '.state // empty' "$answer")
}

# registrations PORT reads envoy_listener_registrations_total off that listener's /metrics, through
# api like every other read (the listener serves /metrics to any caller, so the token api sends
# changes nothing), and sets reg_full and reg_unchanged to its {path="full"} and
# {path="unchanged"} series. A counter's series appears at its first count (internal/metrics), so a
# series the listener has not counted yet leaves its variable empty, which no caller reads as 0.
registrations() {
  reg_full=
  reg_unchanged=
  api "$1" GET /metrics || return 1
  reg_full=$(sed -n 's/^envoy_listener_registrations_total{path="full"} \([0-9][0-9]*\)$/\1/p' "$answer")
  reg_unchanged=$(sed -n 's/^envoy_listener_registrations_total{path="unchanged"} \([0-9][0-9]*\)$/\1/p' "$answer")
}

# healthz_max_age_is PORT WANT: that listener's /healthz says the session bucket carries WANT.
healthz_max_age_is() {
  api "$1" GET /healthz || return 1
  [ "$(jq -r '.session_max_age // empty' "$answer")" = "$2" ]
}

# healthz_inputs PORT prints the inputs' digest that listener's /healthz says the deployed
# topology carries (topology.inputs).
healthz_inputs() {
  api "$1" GET /healthz || return 1
  jq -er '.topology.inputs // empty' "$answer"
}

# healthz_reads_apply PORT AGE OLD: that listener's /healthz says the session bucket carries AGE and
# the topology carries an inputs' digest other than OLD.
healthz_reads_apply() {
  local inputs
  healthz_max_age_is "$1" "$2" || return 1
  inputs=$(healthz_inputs "$1") || return 1
  [ -n "$inputs" ] && [ "$inputs" != "$3" ]
}

# role_reason_is PORT ROLE WANT: the role lookup's `reason` is WANT (`lapsed` while its holder has
# stopped answering, `unclaimed` once nothing holds it).
role_reason_is() {
  api "$1" GET "/v1/roles/$2" || true
  [ "$(jq -r '.reason // "held"' "$answer")" = "$3" ]
}

# topics_hold PORT SESSION TOPIC: the session's registry row carries that topic.
topics_hold() {
  api "$1" GET "/v1/registry/$2" || return 1
  jq -e --arg t "$3" '.topics | index($t)' "$answer" >/dev/null
}

# ---- NATS, straight ------------------------------------------------------------------------------
# Three reads this proof cannot make over HTTP: a publish onto a role's topic that never asks the
# listener at all, the role claim as the `envoy_roles` bucket really holds it, and the revision of a
# session's interest row and known record. Each runs the NATS client this repository already
# depends on, from the checkout, so none needs a `nats` CLI.
nats_publish() {
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_TOPIC=$1 ESS_BODY=$2 bun -e '
    import { connect } from "nats";
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    nc.publish(process.env.ESS_TOPIC, new TextEncoder().encode(process.env.ESS_BODY ?? ""));
    await nc.flush();
    await nc.close();
  ')
}

# role_record ROLE prints the role's claim record as envoy_roles holds it, and nothing when the
# bucket holds no key for it.
role_record() {
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_ROLE=$1 bun -e '
    import { connect } from "nats";
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    const kv = await nc.jetstream().views.kv("envoy_roles", { bindOnly: true });
    const entry = await kv.get(process.env.ESS_ROLE);
    if (entry !== null) process.stdout.write(new TextDecoder().decode(entry.value));
    await nc.close();
  ')
}

# kv_revision BUCKET KEY prints the revision of KEY's last write in BUCKET, read for that key alone,
# and nothing when the bucket holds no value for it: no key, or a delete as its last write. Both
# records it is asked of are kept under the session's own id. A store that keeps a record in chunks
# (internal/kvchunk) keeps the record's manifest under that key and writes it last on every write of
# the record, so the head key's revision moves with every write, chunked or whole.
kv_revision() {
  (cd "$root" && ESS_NATS_URL=$nats_url ESS_BUCKET=$1 ESS_KEY=$2 bun -e '
    import { connect } from "nats";
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    const kv = await nc.jetstream().views.kv(process.env.ESS_BUCKET, { bindOnly: true });
    const entry = await kv.get(process.env.ESS_KEY);
    if (entry !== null && entry.operation === "PUT") process.stdout.write(String(entry.revision));
    await nc.close();
  ') 2>>"$evidence/logs/kv-revision.log"
}

# watch_exceptions starts the run's one subscriber of notifications.envoy.exceptions.>, whose file
# must stay empty: a message stored for a stalled session is not an exception, and the lane that
# used to report one is the lane this change quiets.
watch_exceptions() {
  : >"$work/exceptions.jsonl"
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_OUT=$work/exceptions.jsonl exec bun -e '
    import { appendFileSync } from "node:fs";
    import { connect } from "nats";
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    for await (const message of nc.subscribe("notifications.envoy.exceptions.>")) {
      appendFileSync(process.env.ESS_OUT, `${message.subject}\n`);
    }
  ') >>"$evidence/logs/exceptions.log" 2>&1 &
  exceptions_pid=$!
  record_start "$exceptions_pid" || true
}

# ---- prerequisites --------------------------------------------------------------------------------
begin prerequisites
model_base_url=${LEGION_E2E_MODEL_BASE_URL:-}
model_key_file=${LEGION_E2E_MODEL_KEY_FILE:-}
model_id=${LEGION_E2E_MODEL_ID:-}
claude_model=${LEGION_E2E_CLAUDE_MODEL:-}
omp_bin=${LEGION_E2E_OMP_PATH:-}
claude_pin=${LEGION_E2E_CLAUDE_CODE_PIN:-/opt/legion/claude-code}

note "selection: $selection (${#selected[@]} checks)"
for tool in bun curl go jq npm od openssl python3 tar; do
  command -v "$tool" >/dev/null || fail "$tool is required and is not on PATH"
done

if [ -n "$needs_model" ]; then
  [ -n "$model_base_url" ] ||
    fail "LEGION_E2E_MODEL_BASE_URL is required: the Anthropic-compatible endpoint this pod's model route answers on, which both agent runtimes call. Without it no agent can take a turn, and the selected checks include one that needs one"
  if why=$(model_base_url_refusal "$model_base_url") && [ -n "$why" ]; then
    fail "LEGION_E2E_MODEL_BASE_URL $why: name the model endpoint's base URL"
  fi
  [ -n "$model_key_file" ] ||
    fail "LEGION_E2E_MODEL_KEY_FILE is required: a file holding the key the model endpoint accepts"
  [ -r "$model_key_file" ] ||
    fail "LEGION_E2E_MODEL_KEY_FILE names $model_key_file, which cannot be read"
  [ -n "$model_id" ] ||
    fail "LEGION_E2E_MODEL_ID is required: the anthropic/<id> Oh My Pi runs"
  [[ $model_id =~ ^anthropic/[^[:space:]]+$ ]] ||
    fail "LEGION_E2E_MODEL_ID is '$model_id'; it must be anthropic/<id>, the provider Oh My Pi reaches the endpoint through"
  [ -n "$claude_model" ] ||
    fail "LEGION_E2E_CLAUDE_MODEL is required: the model id Claude Code runs against that endpoint"
fi
if [ -n "$needs_dispatch" ]; then
  [ -n "$pg_dsn" ] ||
    fail "ENVOY_SESSION_STATES_PG_DSN is required: a loopback PostgreSQL with pgvector the run creates its own database in. The selected checks include one that reads an issue claim"
  case $pg_dsn in
    postgres://* | postgresql://*) ;;
    *) fail "ENVOY_SESSION_STATES_PG_DSN must be a postgres:// or postgresql:// URL" ;;
  esac
  require_loopback_dsn db_host ENVOY_SESSION_STATES_PG_DSN "$pg_dsn" "the run creates and drops a database there" || fail "$db_host"
  command -v psql >/dev/null || fail "psql is required for the checks that read an issue claim"
fi
if [ -n "$needs_omp" ]; then
  [ -n "$omp_bin" ] || omp_bin=$(command -v omp || true)
  [ -n "$omp_bin" ] || { [ ! -x /opt/omp/bin/omp ] || omp_bin=/opt/omp/bin/omp; }
  [ -n "$omp_bin" ] ||
    fail "LEGION_E2E_OMP_PATH is required: no omp is on PATH and the worker image's /opt/omp/bin/omp is absent"
  [ -x "$omp_bin" ] || fail "LEGION_E2E_OMP_PATH names $omp_bin, which is not an executable file"
fi
if [ -n "$needs_claude" ]; then
  { [ -r "$claude_pin/package.json" ] && [ -r "$claude_pin/package-lock.json" ]; } ||
    fail "LEGION_E2E_CLAUDE_CODE_PIN names $claude_pin, which holds no package.json and package-lock.json pinning @anthropic-ai/claude-code; the worker image carries that pin and no Claude Code"
  claude_version=$(jq -er '.dependencies["@anthropic-ai/claude-code"]' "$claude_pin/package.json") ||
    fail "$claude_pin/package.json pins no @anthropic-ai/claude-code"
fi

mkdir -p "$work/bin" "$work/registered" "$work/home/.omp" "$work/agent" "$work/tmp" "$work/omp-cwd"
# The agent sessions and the dispatch command run under a HOME of their own and start bun by name:
# Claude Code's hooks, and the command's launcher. So bun goes first on PATH by its own path
# (lib/host-tools.sh).
host_bin=$(host_tools "$work/host-bin" bun) || fail "bun has no path of its own; host_tool said why above"
PATH=$host_bin:$PATH
(
  umask 077
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/envoy-token"
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/dispatch-token"
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
)

if [ -n "$needs_model" ]; then
  (umask 077 && tr -d '[:space:]' <"$model_key_file" >"$work/model-key")
  [ -s "$work/model-key" ] || fail "LEGION_E2E_MODEL_KEY_FILE ($model_key_file) holds no key"
  model_key_preflight "$model_base_url" "$work/model-key" "$work/model-header" \
    "LEGION_E2E_MODEL_KEY_FILE ($model_key_file)"
  note "the model endpoint accepts the key; Oh My Pi runs $model_id, Claude Code $claude_model"
fi
note "work $work; evidence $evidence"
echo "ok prerequisites"

# ---- builds ----------------------------------------------------------------------------------------
begin build
go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "./cmd/listener did not build"
go -C "$root/packages/envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd ||
  fail "./internal/testnats/cmd/natsd did not build"
go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "./internal/testnats/cmd/fixturebuckets did not build"
note "built the listener, natsd and fixturebuckets from this checkout"
if [ -n "$needs_dispatch" ]; then
  go -C "$root/packages/envoy" build -tags testhooks -o "$work/bin/envoy-dispatch" ./cmd/dispatch ||
    fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from this checkout"
  dispatch_identity_start
fi
if [ -n "$needs_omp" ] || [ -n "$needs_claude" ]; then
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/logs/bun-install.log" 2>&1 ||
    fail "bun install failed; see $evidence/logs/bun-install.log"
fi
if [ -n "$needs_omp" ]; then
  # pi-envoy packed exactly as the release packs it and unpacked as the worker image unpacks it, so
  # `--extension` loads what a Legion pane loads; its bin/dispatch is the branch's own `dispatch`
  # command, which the issue-claim check runs as two different sessions.
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack" 2>"$evidence/logs/pack-pi-envoy.log") ||
    fail "pi-envoy did not pack; see $evidence/logs/pack-pi-envoy.log"
  mkdir -p "$work/pi-envoy"
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
  note "pi-envoy $(jq -r .version "$work/pi-envoy/package.json") from this checkout"
fi
if [ -n "$needs_claude" ]; then
  # Claude Code itself: the pinned release, installed from the image's own pin with `npm ci` into a
  # directory of the run's own under $TMPDIR, its cache under $TMPDIR too — the install a pod's
  # launch makes, held to the same version check.
  mkdir -p "$work/claude-code" "$work/npm-cache" "$work/claude-config"
  cp "$claude_pin/package.json" "$claude_pin/package-lock.json" "$work/claude-code/" ||
    fail "could not copy the Claude Code pin out of $claude_pin"
  (cd "$work/claude-code" && npm ci --ignore-scripts --omit=dev --no-audit --no-fund --cache "$work/npm-cache") \
    >"$evidence/logs/npm-claude-code.log" 2>&1 ||
    fail "installing the Claude Code $claude_version that $claude_pin pins failed; see $evidence/logs/npm-claude-code.log"
  claude_bin=$work/claude-code/node_modules/@anthropic-ai/claude-code-linux-x64/claude
  [ -x "$claude_bin" ] || fail "the install left no executable at $claude_bin"
  installed=$("$claude_bin" --version) || fail "the installed Claude Code does not run"
  [ "${installed%% *}" = "$claude_version" ] ||
    fail "the installed Claude Code prints --version '$installed'; $claude_pin pins $claude_version"
  # The claude-envoy plugin the session loads, built from this checkout outside it: a pull
  # request's tree carries no fresh dist/ or legion/.
  bun "$root/packages/claude-envoy/scripts/build.ts" --out "$work/claude-envoy" \
    >"$evidence/logs/build-claude-envoy.log" 2>&1 ||
    fail "packages/claude-envoy did not build; see $evidence/logs/build-claude-envoy.log"
  # The channel server is given the plugin data directory Claude Code itself hands this plugin's
  # hooks, `<config>/plugins/data/<plugin name>-inline` for a plugin loaded by `--plugin-dir`.
  # The hook writes the id Claude Code mints on `/clear` to
  # `$CLAUDE_PLUGIN_DATA/sessions/<pid>/session-id` and the server polls that file, and Claude
  # Code sets that variable for a hook itself, so a server told any other directory — including
  # one named in this launch's own environment, which Claude Code overrides for the hook — never
  # meets the handoff and never adopts the new id.
  jq -n --arg bun "$host_bin/bun" --arg channel "$work/claude-envoy/dist/envoy-channel.js" \
    --arg data "$work/claude-config/plugins/data/claude-envoy-inline" \
    '{mcpServers:{legion:{command:$bun,args:[$channel],env:{CLAUDE_PLUGIN_DATA:$data}}}}' >"$work/claude-mcp.json"
  note "Claude Code $installed from $claude_pin, with this checkout's claude-envoy as its one MCP server"
fi
echo "ok build"

# ---- services ---------------------------------------------------------------------------------------
# start_natsd starts natsd on a loopback address it claims for this script (-claim-for $$), waits
# for it to report ready, and reads its address into nats_address, nats_host, nats_port and
# nats_url for restart_natsd and the run's clients.
start_natsd() {
  start_process natsd "$work/bin/natsd" -claim-for "$$" -p -1 -store_dir "$work/nats-store"
  await_start natsd "$natsd_pid" 60 "natsd to be ready" grep -q 'Server is ready' "$evidence/logs/natsd.log"
  nats_address=$(report_address "$evidence/logs/natsd.log" 'Listening for client connections on ') ||
    fail "natsd logged no client address; see $evidence/logs/natsd.log"
  nats_host=${nats_address%:*}
  nats_port=${nats_address##*:}
  nats_url=nats://$nats_address
}

begin services
start_natsd
note "NATS on $nats_url, its JetStream store in $work/nats-store"
# No listener creates a bucket it copies or writes the session bucket's age: the run's provisioning
# step applies the table to its own server, at the table's 2h, before the listeners start. natsd's
# store keeps every store across the outage check's restart of natsd.
provision_fixture_buckets "$work/bin/fixturebuckets" "$nats_url" "$evidence/logs/fixturebuckets.log"

# restart_natsd starts natsd again once it has been stopped: on the address and the port its first
# start reported (-a "$nats_host" -p "$nats_port"), over the same JetStream store. It then waits,
# as a check waits (wait_until), for natsd's log to hold a second `Server is ready`: the first is
# the first start's. The address is the one natsd claimed for this script (-claim-for $$ above), so
# no other stack's server takes it while natsd is down, and the run's clients dial it again
# (nats_url). It is check 2's restart.
restart_natsd() {
  start_process natsd "$work/bin/natsd" -a "$nats_host" -p "$nats_port" -store_dir "$work/nats-store"
  wait_until 120 "natsd to be ready again" \
    log_count_at_least "$evidence/logs/natsd.log" 'Server is ready' 2
}

# start_listener NAME KEEPER starts one of the two running listeners on the port its keeper holds,
# so a listener stopped and started again comes back on the same port and nothing can take it in
# between. Neither writes the session bucket's age: both read the age and the inputs' digest the
# table's apply left, on every topology read, which is what lets a later apply move them under
# them (apply_session_age). Each listener of the run gets a machine id of its own, because the
# durable consumer a listener binds is named after it and a second listener of the same name is
# refused the bind and shuts itself down.
# Each setting is a --setting, so it is the listener's environment and nothing else's: its bearer
# token is in no process's arguments, where every user of the machine would read it.
start_listener() {
  local -a settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
    ENVOY_MACHINE_ID="envoy-session-states-$$-$1" ENVOY_LISTEN_HOST=127.0.0.1 NATS_URLS="$nats_url"
    ENVOY_SESSION_LIVE_WINDOW="$live_window" ENVOY_SESSION_GONE_HORIZON="$gone_horizon"
    ENVOY_SESSION_REAP_INTERVAL="$reap_interval"
    ENVOY_ROLE_CLAIM_REAP_INTERVAL="$role_reap_interval" "${dispatch_identity_listener_env[@]}")
  setting_flags "${settings[@]}"
  start_kept "$1" "$2" ENVOY_LISTEN_FD "${setting_flags[@]}" -- "$work/bin/envoy-listener"
}

serving() { curl -fsS --max-time 3 -H "@$work/envoy-auth-header" "http://127.0.0.1:$1/v1/sessions"; }

keep_port listener_a_keeper port_a
keep_port listener_b_keeper port_b
start_listener listener_a listener_a_keeper
await_start listener_a "$listener_a_pid" 60 "listener A to serve" serving "$port_a"
start_listener listener_b listener_b_keeper
await_start listener_b "$listener_b_pid" 60 "listener B to serve" serving "$port_b"
note "listener A on 127.0.0.1:$port_a, listener B on 127.0.0.1:$port_b"

# apply_session_age AGE LOG applies the table again at the session age AGE (fixturebuckets
# -session-max-age), the provisioning step's route to the bucket's age, writing what it printed to
# LOG, and answers its exit status. It is how this proof moves the age without restarting the
# listeners whose /healthz it then reads.
apply_session_age() {
  "$work/bin/fixturebuckets" -url "$nats_url" -session-max-age "$1" >"$2" 2>&1
}

# The run's store is new, so the run's apply made the session bucket at the table's 2h. Both
# listeners must read that age before any check runs.
until_true 120 "listener A to read the new bucket's $max_age maximum age" \
  healthz_max_age_is "$port_a" "$max_age_shown"
until_true 120 "listener B to read the new bucket's $max_age maximum age" \
  healthz_max_age_is "$port_b" "$max_age_shown"
note "the session bucket's maximum age is $max_age, the age the run's apply made it with"
watch_exceptions

if [ -n "$needs_dispatch" ]; then
  database=envoy_session_states_$$_$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
  psql "$pg_dsn" -X -q -v ON_ERROR_STOP=1 -c "create database \"$database\"" >/dev/null ||
    fail "could not create database $database in ENVOY_SESSION_STATES_PG_DSN"
  run_database_url database_url ENVOY_SESSION_STATES_PG_DSN "$pg_dsn" "$database" \
    "the run creates and drops a database there" || fail "$database_url"
  psql "$database_url" -X -q -v ON_ERROR_STOP=1 -c 'create extension if not exists vector' >/dev/null ||
    fail "the database $database has no pgvector; ENVOY_SESSION_STATES_PG_DSN must name a PostgreSQL carrying it"
  mkdir -p "$work/web-dist"
  keep_port dispatch_keeper dispatch_port
  # Dispatch is given the windows the two listeners judge a record by, as a deployment must give
  # them the same (ENVOY_SESSION_LIVE_WINDOW, ENVOY_SESSION_GONE_HORIZON,
  # cmd/dispatch/settings_envoy.go): its outbox reads the role and session buckets itself to
  # resolve a role route's holder (roleHolderWindows, roles.NewBuckets), and at its own five-minute
  # default it would call a holder live that both listeners already read unresponsive and forward a
  # role-routed event at a session that answers nothing.
  dispatch_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent
    DATABASE_URL="$database_url" DISPATCH_AGENT_TOKEN="$(cat "$work/dispatch-token")"
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_SERVER_URL="http://127.0.0.1:$dispatch_port"
    DISPATCH_SIGNING_KEY="$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"
    DISPATCH_WEB_DIST="$work/web-dist" ENVOY_URL="http://127.0.0.1:$port_a"
    ENVOY_TOKEN="$(cat "$work/envoy-token")" ENVOY_SESSION_LIVE_WINDOW="$live_window"
    ENVOY_SESSION_GONE_HORIZON="$gone_horizon" NATS_URLS="$nats_url"
    "${dispatch_identity_dispatch_env[@]}")
  setting_flags "${dispatch_settings[@]}"
  start_kept dispatch dispatch_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" -- \
    "$work/bin/envoy-dispatch"
  dispatch_url=http://127.0.0.1:$dispatch_port
  await_start dispatch "$dispatch_pid" 120 "Dispatch to serve" \
    curl -fsS --max-time 3 "$dispatch_url/healthz"
  note "Dispatch on $dispatch_url over the run's own database"
fi
echo "ok services"

# ---- Dispatch's own surface ---------------------------------------------------------------------------
# Every write names its own session as `actor`, the identity `dispatch claim` fills from the host's
# own runtime, and reaches Dispatch over the run's agent token, which curl reads on standard input,
# in no command line.
dispatch_project=ESS$(od -An -N2 -tu2 /dev/urandom | tr -d ' \n')

dispatch_api() { # dispatch_api METHOD PATH [BODY]
  local method=$1 path=$2 body=${3:-}
  answer=$evidence/answers/$check.dispatch.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H @-)
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(printf 'Authorization: Bearer %s' "$(cat "$work/dispatch-token")" |
    curl "${args[@]}" "$dispatch_url$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ] || [ "$api_status" = 201 ]
}

# dispatch_person METHOD PATH [BODY] is dispatch_api as a person makes the same call: the trusted
# identity header this run starts Dispatch with (DISPATCH_IDENTITY=header:X-Dispatch-User,
# DISPATCH_IDENTITY_HEADER_TRUSTED=1) and no bearer at all, which is what makes the actor a user
# rather than this run's agent (api/server.go). Only a person's write wakes an issue's route:
# events.Broker.Notify ends `return e.Actor.Kind == "user"`, and eventDestinations adds the
# issue's own route to an event's destinations only for an event that notifies, so the same
# comment written over the agent bearer is a comment on the issue's topic and nothing more.
# The person dispatch_person writes as, who is also the default assignee of the run's project.
dispatch_person_login=ess-person
dispatch_person() { # dispatch_person METHOD PATH [BODY]
  local method=$1 path=$2 body=${3:-} login=$dispatch_person_login
  answer=$evidence/answers/$check.person.$RANDOM.json
  local -a args=(-sS --max-time 20 -o "$answer" -w '%{http_code}' -X "$method" -H "X-Dispatch-User: $login")
  [ -z "$body" ] || args+=(-H 'content-type: application/json' --data "$body")
  api_status=$(curl "${args[@]}" "$dispatch_url$path" 2>>"$evidence/logs/curl.log") || api_status=000
  [ "$api_status" = 200 ] || [ "$api_status" = 201 ]
}

# dispatch_cli SESSION ARGS… runs the branch's own `dispatch` command as SESSION: the CLI the
# pi-envoy pack ships, against the run's Dispatch, with nothing of the caller's environment but a
# home and a state directory of the run's own, which the command makes its session state under.
# Its settings reach the command through the environment (exec_with_env, in a subshell so this
# shell goes on), so its token is in no process's arguments.
dispatch_cli() {
  local session=$1
  shift
  mkdir -p "$work/cli-home" "$work/cli-state"
  read_exec_env
  (exec_with_env PATH="$PATH" HOME="$work/cli-home" LEGION_E2E_RUN="$work" \
    XDG_CONFIG_HOME="$work/cli-home/config" XDG_STATE_HOME="$work/cli-state" \
    XDG_DATA_HOME="$work/cli-home/data" XDG_CACHE_HOME="$work/cli-home/cache" \
    DISPATCH_STATE_DIR="$work/cli-state/dispatch" DISPATCH_URL="$dispatch_url" \
    DISPATCH_TOKEN="$(cat "$work/dispatch-token")" DISPATCH_SESSION_ID="$session" \
    DISPATCH_HOST=omp -- "$work/pi-envoy/bin/dispatch" "$@")
}

# make_issue SESSION TITLE creates the run's project when Dispatch does not hold it yet and one
# issue in it, and prints the issue's key. Every project names the person its unowned work lands
# on, and the agent token acts for nobody, so Dispatch refuses its create naming no
# default_assignee (400 INVALID_PROJECT) or naming somebody who has not signed in (400
# ASSIGNEE_NOT_ALLOWED), both before it reads the key, so before an existing project's 409 too.
# The project names dispatch_person_login, whose own read of whoami first is their sign-in: the
# trusted identity header records every person it names in `people` (identity.HeaderIdentity).
# The create itself stays the session's.
make_issue() {
  local session=$1 title=$2
  dispatch_person GET /api/v1/whoami || return 1
  if ! dispatch_api POST /api/v1/projects \
    "$(jq -cn --arg k "$dispatch_project" --arg s "$session" --arg a "$dispatch_person_login" \
      '{key:$k,name:$k,default_assignee:$a,actor:{id:$s,kind:"session"}}')"; then
    { [ "$api_status" = 409 ] && jq -e '.code == "PROJECT_EXISTS"' "$answer" >/dev/null; } || return 1
  fi
  dispatch_api POST /api/v1/issues \
    "$(jq -cn --arg p "$dispatch_project" --arg t "$title" --arg s "$session" \
      '{project:$p,title:$t,force:true,spec:"A session-state proof issue.",actor:{id:$s,kind:"session"}}')" || return 1
  jq -er .key "$answer"
}

# ---- Oh My Pi ------------------------------------------------------------------------------------------
# It runs in `--mode rpc`, as a Legion pane runs it, with this checkout's Envoy plugin, under a HOME
# and agent directory of the run's own. Its RPC is newline JSON both ways, so the rig writes
# requests on a FIFO it holds open and reads answers out of the process's own stdout.
write_omp_profile() {
  local natives role url id key
  # The caller's native-module cache (omp_natives_dir, lib/omp-home.sh), so a fresh home downloads
  # nothing and the caller's own ~/.omp is neither written nor removed.
  natives=$(omp_natives_dir)
  mkdir -p "$natives" "$work/home/.omp" "$work/agent"
  ln -sfT "$natives" "$work/home/.omp/natives"
  # A selection with no check that needs a model turn needs no model route, and the run copies no
  # model key for it even where one is named; it still needs a session. The profile then names a
  # provider on a loopback port nothing listens on, so Oh My Pi starts, registers and heartbeats as
  # it always does, and the one thing it cannot do is take a turn — which no check of that
  # selection asks it to.
  url=$model_base_url
  id=${model_id#*/}
  key="'!cat $work/model-key'"
  if [ -z "$needs_model" ]; then
    url=http://127.0.0.1:1
    id=rig-unreachable-model
    key=rig-unreachable-key
  fi
  {
    printf 'providers:\n  anthropic:\n'
    printf '    baseUrl: %s\n' "$url"
    printf '    auth: apiKey\n    api: anthropic-messages\n'
    printf '    apiKey: %s\n' "$key"
    printf '    models:\n'
    printf '      - {id: %s, name: %s, reasoning: true, input: [text], contextWindow: 200000, maxTokens: 8192}\n' \
      "$id" "$id"
  } >"$work/agent/models.yml"
  {
    echo 'defaultThinkingLevel: low'
    echo 'modelRoles:'
    for role in default smol slow vision plan commit tiny task advisor review oracle deep; do
      echo "  $role: anthropic/$id"
    done
  } >"$work/agent/config.yml"
}

# omp_launch LABEL PIDVAR FDVAR starts one Oh My Pi of the run on $work/<label>.in and
# $work/<label>.out, sets PIDVAR to its pid and FDVAR to a descriptor open on its stdin. Two checks
# each want a session of their own, so the launch is a function.
#
# It opens the FIFO read-write because a writer's own open waits for a reader, and an Oh My Pi that
# failed to start never is one; and it runs the session in a session of its own (own_session),
# because a check stalls it with SIGSTOP.
omp_launch() {
  local label=$1
  local in=$work/$label.in out=$work/$label.out pidfile=$work/$label.pid fd
  rm -f "$in" "$pidfile"
  mkfifo "$in"
  : >"$out"
  own_session "$pidfile" \
    env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" PI_CODING_AGENT_DIR="$work/agent" LEGION_E2E_RUN="$work" \
    DISPATCH_URL="$dispatch_url" DISPATCH_TOKEN_FILE="$work/dispatch-token" \
    ENVOY_URL="http://127.0.0.1:$port_a" ENVOY_TOKEN_FILE="$work/envoy-token" \
    ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
    ENVOY_MACHINE_ID="envoy-session-states-$$" \
    "$omp_bin" --extension "$work/pi-envoy" --mode rpc \
    <"$in" >"$out" 2>"$evidence/logs/omp-$label.stderr.log" &
  exec {fd}<>"$in"
  printf -v "$3" '%s' "$fd"
  agent_pid "$pidfile" "$2"
}

rpc_answered() { # rpc_answered OUT ID
  [ -n "$(jq -r -R --arg id "$2" 'fromjson? | select(.id == $id) | @json' "$1" | sed -n 1p)" ]
}

rpc_answer() { jq -r -R --arg id "$2" 'fromjson? | select(.id == $id) | @json' "$1" | sed -n 1p; }

# running PID is whether that process is still there, so a wait for an agent's first line ends the
# moment the agent has gone instead of running out its own clock.
running() { kill -0 "$1" 2>/dev/null; }

omp_start() {
  write_omp_profile
  omp_launch omp omp_pid omp_fd
  wait_until 240 "Oh My Pi to print ready" grep -q '"type":"ready"' "$work/omp.out" ||
    refuse "Oh My Pi did not print ready$(running "$omp_pid" || printf ' and has gone'): $(tail -c 400 "$evidence/logs/omp-omp.stderr.log" 2>/dev/null)"
}

# omp_stop ends the run's Oh My Pi session as claude_stop ends Claude Code's: its stdin closed, the
# agent stopped (stop_agent), and its pid, descriptor and session id cleared, so the next check that
# needs a session starts one of its own.
omp_stop() {
  [ -n "$omp_fd" ] || return 0
  exec {omp_fd}>&-
  omp_fd=
  stop_agent "$omp_pid"
  omp_pid=
  omp_session=
}

# omp_ask TYPE EXTRA SECONDS sends one RPC request and prints its answer. EXTRA is a JSON object
# merged into the request, `{}` for a request that takes no field of its own.
omp_ask() {
  local id="rig-$RANDOM-$RANDOM" extra=${2:-}
  [ -n "$extra" ] || extra='{}'
  jq -cn --arg t "$1" --arg id "$id" --argjson extra "$extra" '$extra + {type:$t,id:$id}' >&"$omp_fd"
  wait_until "${3:-240}" "Oh My Pi to answer $1" rpc_answered "$work/omp.out" "$id" || return 1
  rpc_answer "$work/omp.out" "$id"
}

# omp_typed TEXT types TEXT at the session's terminal — a slash command, or a prompt the model
# answers — and answers when the host has taken it. The `prompt` request is answered the moment
# the text is taken, not when whatever it starts is over.
omp_typed() { omp_ask prompt "$(jq -cn --arg m "$1" '{message:$m}')" "${2:-600}"; }

# omp_turn TEXT types TEXT and waits for the model turn it starts to end, the way claude_turn
# waits for Claude Code's own `result`. A check that reads what the model did — its tool calls and
# their results, which the host writes to the session file — has to read it after the turn, and
# `prompt`'s own answer comes before the turn has even started.
omp_turn() {
  local after
  after=$(($(log_count "$work/omp.out" '"type":"agent_end"') + 1))
  omp_typed "$1" "${2:-600}" || return 1
  wait_until "${2:-600}" "Oh My Pi to finish its turn" \
    log_count_at_least "$work/omp.out" '"type":"agent_end"' "$after"
}

omp_session_id() { omp_ask get_state | jq -r '.data.sessionId'; }
omp_session_file() { omp_ask get_state | jq -r '.data.sessionFile'; }

# delivery_cards FILE TEXT counts the Envoy deliveries an Oh My Pi session file holds whose card
# names TEXT. A card the extension hands the host is written as one entry carrying both
# `"custom_message"` and the `"envoy-message"` type, which is how
# packages/pi-envoy/extensions/card-delivery-omp.test.ts counts the same entries. Counting every
# line that merely names a delivery's text would count the model's own reply quoting it back, a
# tool call it made with it and that call's result, and read one delivery as several.
delivery_cards() {
  local count
  count=$(grep -F -e "$2" -- "$1" | grep -F -e '"custom_message"' | grep -c -F -e '"envoy-message"') ||
    count=0
  printf '%s\n' "$count"
}

# stored_cards_landed FILE MARKER: the mention and the direct message naming MARKER have both
# reached that session file.
stored_cards_landed() {
  [ "$(delivery_cards "$1" "mention $2")" -ge 1 ] && [ "$(delivery_cards "$1" "direct $2")" -ge 1 ]
}

# agent_wakes_reported SESSION counts the `listener agent wake reported` lines listener A logged
# for SESSION. It counts rather than asks `grep -q`: under pipefail, a `grep -q` that exits at its
# first match can cut the first grep off mid-write, and the pipe would then read as no match.
agent_wakes_reported() {
  local count
  count=$(grep -F -e 'listener agent wake reported' -- "$evidence/logs/listener_a.log" |
    grep -c -F -e "\"session_id\":\"$1\"") || count=0
  printf '%s\n' "$count"
}

# kept_role_card_landed FILE MARKER: the role publish naming MARKER, which the listener kept on the
# role's kept lane while its holder was unresponsive, has reached that session file.
kept_role_card_landed() { [ "$(delivery_cards "$1" "role $2")" -ge 1 ]; }

# shows_state FILE: FILE shows a session row carrying both `state` and `last_seen`. Each host
# hands its model the listener's rows as JSON, and each of the two files this is asked of — an
# Oh My Pi session file and Claude Code's stream-json — carries that JSON inside a JSON string,
# where every quote is written `\"`. The backslashes are dropped before the
# keys are looked for, because `"state"` is not a substring of `\"state\"` and a check that
# looked for it would read every host as showing nothing.
# shellcheck disable=SC1003 # '\\' is tr's own spelling of one backslash, not an escaped quote
shows_state() {
  tr -d '\\' <"$1" | grep -q '"state"' || return 1
  tr -d '\\' <"$1" | grep -q '"last_seen"'
}

# ---- Claude Code ----------------------------------------------------------------------------------------
# Headless in stream-json both ways, the shape a Legion worker's bridge runs it in
# (claudelaunch.Argv), with this checkout's claude-envoy as its one MCP server, the implementer's
# own generated plugins (claudelaunch.RolePluginDirs), and that server told the plugin data
# directory Claude Code gives this plugin's hooks (see the build above).
claude_start() { # claude_start SESSION [--resume]
  local session=$1 flag=--session-id url=$model_base_url model=$claude_model key
  [ "${2:-}" != --resume ] || flag=--resume
  # As write_omp_profile does for Oh My Pi: a selection with no check that needs a model turn copies
  # no model key, and its Claude Code is pointed at a loopback port nothing listens on, so it
  # starts, registers and heartbeats as it always does and cannot take a turn, which no check of
  # that selection asks of it.
  if [ -n "$needs_model" ]; then
    key=$(cat "$work/model-key")
  else
    url=http://127.0.0.1:1
    model=rig-unreachable-model
    key=rig-unreachable-key
  fi
  rm -f "$work/claude.in" "$work/claude.pid"
  mkfifo "$work/claude.in"
  touch "$work/claude.out"
  # Its settings reach Claude Code through the environment (exec_with_env, in a subshell so this
  # shell goes on), so the model key is in no process's arguments; the subshell execs the session
  # of its own that own_session gives an agent, with the same pid file.
  local -a claude_settings=(PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp"
    CLAUDE_CONFIG_DIR="$work/claude-config" LEGION_E2E_RUN="$work"
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 ANTHROPIC_BASE_URL="$url"
    ANTHROPIC_MODEL="$model" ANTHROPIC_API_KEY="$key"
    DISPATCH_URL="$dispatch_url" DISPATCH_TOKEN_FILE="$work/dispatch-token"
    ENVOY_URL="http://127.0.0.1:$port_a" ENVOY_TOKEN_FILE="$work/envoy-token"
    ENVOY_NATS_URL="$nats_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms"
    ENVOY_MACHINE_ID="envoy-session-states-$$")
  read_exec_env
  (exec_with_env "${claude_settings[@]}" -- \
    setsid --fork sh -c "$record_pid_sh" record-pid "$work/claude.pid" \
    "$claude_bin" -p --input-format stream-json --output-format stream-json --verbose \
    --permission-mode bypassPermissions --strict-mcp-config --mcp-config "$work/claude-mcp.json" \
    --plugin-dir "$work/claude-envoy" --plugin-dir "$work/claude-envoy/legion/roles/implementer/legion" \
    --plugin-dir "$work/claude-envoy/legion/roles/implementer/superpowers" \
    --plugin-dir "$work/claude-envoy/legion/roles/implementer/compound-engineering" "$flag" "$session") \
    <"$work/claude.in" >>"$work/claude.out" 2>>"$evidence/logs/claude.stderr.log" &
  exec {claude_fd}<>"$work/claude.in"
  agent_pid "$work/claude.pid" claude_pid
}

# claude_snapshot_shows_state takes the evidence copy of Claude Code's output and judges that
# copy, so what a check waited for, what it asserted on and what its evidence holds are one file
# and one moment. Reading the live file instead has twice cost a refusal whose own evidence
# carried the answer: the host writes a turn's `result` line before it has written everything of
# that turn, and it keeps appending afterwards.
claude_snapshot_shows_state() {
  cp -f "$work/claude.out" "$evidence/answers/$check.claude.out"
  shows_state "$evidence/answers/$check.claude.out"
}

# claude_turn TEXT sends one user turn and waits for that turn's result line.
claude_turn() {
  local after
  after=$(($(log_count "$work/claude.out" '"type":"result"') + 1))
  jq -cn --arg t "$1" '{type:"user",message:{role:"user",content:[{type:"text",text:$t}]}}' >&"$claude_fd"
  wait_until "${2:-600}" "Claude Code to finish its turn" \
    log_count_at_least "$work/claude.out" '"type":"result"' "$after"
}

claude_stop() {
  [ -n "$claude_fd" ] || return 0
  exec {claude_fd}>&-
  claude_fd=
  stop_agent "$claude_pid"
  claude_pid=
}

# ---- 1. a stalled session reads unresponsive, and comes back ----------------------------------------------
# The whole of the change in one check: a session nothing heartbeats is not gone. Its own record —
# which is all any reader judges — carries the last registration it made, and both listeners say
# so, before and after one of them is restarted, since a listener that has just read the bucket
# must not disagree with one that has watched it all along.
check_stalled_session_reads_unresponsive() {
  local before stalled
  omp_start || return 1
  omp_session=$(omp_session_id) || refuse "Oh My Pi named no session id" || return 1
  wait_until 180 "the Oh My Pi session to register live" state_is "$port_a" "$omp_session" '' live || return 1
  before=$(last_seen "$port_a" "$omp_session") ||
    refuse "no last_seen for $omp_session while it is live" || return 1
  kill -STOP "$omp_pid" || refuse "could not stop the Oh My Pi process" || return 1
  note "SIGSTOPped Oh My Pi (pid $omp_pid); its last registration was $before"
  wait_until 180 "the stalled session to read unresponsive" \
    state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  stalled=$(last_seen "$port_a" "$omp_session")
  [ "$stalled" -ge "$before" ] ||
    refuse "the stalled session's last_seen moved backwards: $stalled, was $before" || return 1
  [ "$(date +%s%3N)" -gt "$((stalled + 30000))" ] ||
    refuse "it read unresponsive while its last registration $stalled was still inside the ${live_window} live window" || return 1
  # The default list and the default per-session read leave it out; include=unresponsive answers.
  ! listed "$port_a" "$omp_session" ||
    refuse "GET /v1/sessions lists the stalled session without include=unresponsive" || return 1
  ! api "$port_a" GET "/v1/registry/$omp_session" ||
    refuse "GET /v1/registry/<id> without include answered 200 for a stalled session" || return 1
  [ "$api_status" = 404 ] ||
    refuse "GET /v1/registry/<id> without include answered $api_status, not the 404 that names no live session" || return 1
  jq -e --arg s "$omp_session" '.error | startswith("no live session " + $s)' "$answer" >/dev/null ||
    refuse "the 404 body no longer begins 'no live session <id>': $(head -c 200 "$answer")" || return 1
  jq -e --arg l "$stalled" '.state == "unresponsive" and (.last_seen | tostring) == $l' "$answer" >/dev/null ||
    refuse "the 404 carries no unresponsive state beside last_seen $stalled: $(head -c 200 "$answer")" || return 1
  listed "$port_a" "$omp_session" unresponsive ||
    refuse "GET /v1/sessions?include=unresponsive does not list the stalled session" || return 1
  jq -e --arg s "$omp_session" --arg l "$stalled" \
    'map(select(.session_id == $s))[0] | .state == "unresponsive" and (.last_seen | tostring) == $l' "$answer" >/dev/null ||
    refuse "the listed row carries no unresponsive state beside last_seen $stalled" || return 1
  { session_state "$port_a" "$omp_session" unresponsive && [ "$state" = unresponsive ]; } ||
    refuse "GET /v1/registry/<id>?include=unresponsive did not answer state unresponsive" || return 1
  # Two listeners at once agree, and so does one that has only just read the bucket.
  state_is "$port_b" "$omp_session" unresponsive unresponsive ||
    refuse "listener B reads the stalled session '$state', not unresponsive" || return 1
  [ "$(last_seen "$port_b" "$omp_session")" = "$stalled" ] ||
    refuse "listener B names another last_seen than listener A for the stalled session" || return 1
  stop_pid "$listener_b_pid"
  start_listener listener_b listener_b_keeper
  wait_until 60 "listener B to serve again" serving "$port_b" || return 1
  wait_until 60 "the restarted listener to read the stalled session unresponsive" \
    state_is "$port_b" "$omp_session" unresponsive unresponsive || return 1
  [ "$(last_seen "$port_b" "$omp_session")" = "$stalled" ] ||
    refuse "the restarted listener names another last_seen for the stalled session" || return 1
  note "stalled since $stalled: unresponsive on both listeners, and across listener B's restart"
  kill -CONT "$omp_pid" || refuse "could not continue the Oh My Pi process" || return 1
  wait_until 180 "the continued session to read live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 60 "listener B to read it live again" state_is "$port_b" "$omp_session" '' live || return 1
  [ "$(last_seen "$port_a" "$omp_session")" -gt "$stalled" ] ||
    refuse "the continued session's last_seen did not move past $stalled" || return 1
  note "SIGCONT returned it to live on both listeners"
}

# ---- 2. a bus outage takes nothing from a stalled session -------------------------------------------------
# The failure this issue is about is a box under load, where the listener's copy of the registry and
# the bus itself both suffer. With the bus down for minutes around two stalled sessions, neither may
# lose its role claim or its issue claim: a claim is released only for a holder past the gone horizon.
check_bus_outage_keeps_claims() {
  local issue first second role=ess-outage-$$ outage=180 claimed_at record
  first=ses_ess_outage_first_$$
  second=ses_ess_outage_second_$$
  registered "$first" "notifications.agent.$first" || return 1
  registered "$second" "notifications.agent.$second" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$first" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the role claim was refused: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$second" "Bus outage keeps the claims") ||
    refuse "could not create the proof's issue in Dispatch" || return 1
  dispatch_cli "$second" claim --issue "$issue" >"$evidence/answers/$check.claim.txt" 2>&1 ||
    refuse "the issue claim was refused: $(head -c 300 "$evidence/answers/$check.claim.txt")" || return 1
  claimed_at=$(role_record "$role" | jq -r '.claimed_at')
  wait_until 180 "both sessions to read unresponsive" state_is "$port_a" "$first" unresponsive unresponsive || return 1
  state_is "$port_a" "$second" unresponsive unresponsive ||
    refuse "the second session did not reach unresponsive before the outage" || return 1
  stop_pid "$natsd_pid"
  natsd_pid=
  note "stopped NATS for ${outage}s with both sessions stalled and both claims held"
  sleep "$outage"
  restart_natsd || return 1
  wait_until 180 "listener A to serve again after the outage" serving "$port_a" || return 1
  # Still unresponsive, not gone: the records stood through the outage, and so did both claims.
  wait_until 180 "the first session to read unresponsive after the outage" \
    state_is "$port_a" "$first" unresponsive unresponsive || return 1
  state_is "$port_a" "$second" unresponsive unresponsive ||
    refuse "the second session reads '$state' after the outage, not unresponsive" || return 1
  ! api "$port_a" GET "/v1/roles/$role" ||
    refuse "the role lookup after the outage answered 200, not the lapsed-holder 404" || return 1
  [ "$api_status" = 404 ] ||
    refuse "the role lookup after the outage answered $api_status: $(head -c 200 "$answer")" || return 1
  jq -e --arg s "$first" '.holder == $s and .holder_state == "unresponsive" and .claim_released == false' "$answer" >/dev/null ||
    refuse "the role's claim did not survive the outage with its holder: $(head -c 300 "$answer")" || return 1
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$first" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") after the outage, not $first" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved across the outage: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  dispatch_api GET "/api/v1/issues/$issue" ||
    refuse "Dispatch would not read $issue after the outage: $api_status" || return 1
  jq -e --arg s "$second" '.claim.actor.id == $s' "$answer" >/dev/null ||
    refuse "the issue claim did not survive the outage with its holder: $(jq -c '.claim' "$answer")" || return 1
  jq -e '.holder_state == "unresponsive"' "$answer" >/dev/null ||
    refuse "the issue read names holder_state $(jq -r '.holder_state // "none"' "$answer"), not unresponsive" || return 1
  note "after a ${outage}s bus outage both sessions are unresponsive and keep the role claim and the issue claim"
}

# ---- 3a. a send to a stalled session is stored, not refused ------------------------------------------------
check_send_to_stalled_session_is_stored() {
  local target=ses_ess_send_target_$$
  registered "$target" "notifications.agent.$target" || return 1
  wait_until 180 "the target to read unresponsive" state_is "$port_a" "$target" unresponsive unresponsive || return 1
  api "$port_a" POST /v1/messages/send \
    "$(jq -cn --arg t "$target" '{source:"agent",source_session:"ess-sender",target_session:$t,message:"A stored message for a stalled session."}')" ||
    refuse "the send to an unresponsive self-subscribed session answered $api_status, not 200: $(head -c 300 "$answer")" || return 1
  jq -e --arg t "$target" '.recipient == $t and .recipient_state == "unresponsive" and (.last_seen | numbers)' "$answer" >/dev/null ||
    refuse "the accepted send does not name the recipient's unresponsive state and its last_seen: $(head -c 300 "$answer")" || return 1
  note "the send was accepted with recipient_state unresponsive and last_seen $(jq -r .last_seen "$answer")"
}

# ---- 3b. every stored delivery reaches the session once ------------------------------------------------------
# Writes on a stalled session's routes — a mention and a direct message on its own route, a publish
# on a role route it holds — are stored while it is stalled and arrive when it answers again. Each
# must show exactly once in the session's own transcript, the listener may report no wake for the
# session, which has a record throughout, and nothing may land on the exceptions topic: a stored
# delivery is not a failed one. The role publish is kept on the role's kept lane for one hour and
# answered 202 with kept_reason holder_lapsed. The holder keeps its claim through the stall, so no
# claim follows to hand the lane over: the registration that makes the holder live again after
# SIGCONT hands the copy over (subscribeHandler), and the listener's sweep, every five minutes
# (main.go), is only the backstop behind that handover.
check_stored_deliveries_arrive_once() {
  local role=ess-stored-$$ issue marker transcript mention direct published record claimed_at
  [ -n "$omp_pid" ] || omp_start || return 1
  [ -n "$omp_session" ] || omp_session=$(omp_session_id)
  wait_until 180 "the Oh My Pi session to be live" state_is "$port_a" "$omp_session" '' live || return 1
  transcript=$(omp_session_file) || refuse "Oh My Pi named no session file" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$omp_session" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the session could not take the role $role: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$omp_session" "Stored deliveries arrive once") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_cli "$omp_session" claim --issue "$issue" >"$evidence/answers/$check.claim.txt" 2>&1 ||
    refuse "the session could not claim $issue" || return 1
  record=$(role_record "$role")
  claimed_at=$(jq -r '.claimed_at' <<<"$record")
  marker=ess-stored-$RANDOM$RANDOM
  kill -STOP "$omp_pid" || refuse "could not stop Oh My Pi" || return 1
  wait_until 180 "the session to read unresponsive" state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  # Dispatch routes a mention from the comment's `mentions` field, each target a route
  # (`session:<id>` or `role:<name>`, model.ParseRoute), never from an `@…` written in the body:
  # a body naming the session and no mentions is a comment on the issue's topic alone, which this
  # session is not subscribed to, so nothing is sent to it and nothing is stored for it.
  dispatch_api POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg s "$omp_session" --arg m "$marker" \
      '{body:("mention " + $m),mentions:[{target:("session:" + $s)}],delivery:"steer",
        actor:{id:"ess-peer",kind:"session"}}')" ||
    refuse "the mention was refused $api_status: $(head -c 300 "$answer")" || return 1
  api "$port_a" POST /v1/messages/send \
    "$(jq -cn --arg t "$omp_session" --arg m "$marker" \
      '{source:"agent",source_session:"ess-peer",target_session:$t,message:("direct " + $m)}')" ||
    refuse "the direct message to the stalled session was refused $api_status: $(head -c 300 "$answer")" || return 1
  ! api "$port_a" POST /v1/messages/publish \
    "$(jq -cn --arg r "$role" --arg m "$marker" '{topic:("notifications.role." + $r),source:"agent",source_session:"ess-peer",message:("role " + $m)}')" ||
    refuse "the publish onto the role route of an unresponsive holder answered 200, as if that holder had taken it" || return 1
  [ "$api_status" = 202 ] ||
    refuse "the role publish answered $api_status, not 202 kept: $(head -c 300 "$answer")" || return 1
  jq -e --arg h "$omp_session" \
    '.kept == true and .kept_reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.kept_until | numbers)' \
    "$answer" >/dev/null ||
    refuse "the role publish's 202 does not keep it for the unresponsive holder by name with a kept_until: $(head -c 300 "$answer")" || return 1
  # The 202 carries no claim_released, which only the 404 has, so the claim is read where it is
  # kept: the role record names the same holder at the same claimed_at.
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$omp_session" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") after the kept publish, not $omp_session" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved at the kept publish: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  kill -CONT "$omp_pid" || refuse "could not continue Oh My Pi" || return 1
  wait_until 180 "the session to be live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 600 "the stored deliveries to reach the session's transcript" \
    stored_cards_landed "$transcript" "$marker" || return 1
  # A wait of its own for the kept role copy: a minute for the card, since the registration that
  # made the session live again starts the handover itself (subscribeHandler), which forwards the
  # copy milliseconds after it. The wait keeps no margin for the sweep: the check is not meant to
  # pass when the registration's handover fails, and it passes then only where a sweep happens to
  # fall before the card is waited out. It ends before the settling sleep below, so a second
  # forward would still land in time for the count.
  wait_until 60 "the registration that made the session live again to hand it the kept role copy" \
    kept_role_card_landed "$transcript" "$marker" || return 1
  # A second copy of a stored delivery would land behind the first, so the count is taken a
  # settling period after all three arrived, and the transcript it was taken from is kept as
  # evidence.
  sleep 30
  cp -f "$transcript" "$evidence/answers/$check.transcript.jsonl"
  mention=$(delivery_cards "$transcript" "mention $marker")
  direct=$(delivery_cards "$transcript" "direct $marker")
  published=$(delivery_cards "$transcript" "role $marker")
  { [ "$mention" -eq 1 ] && [ "$direct" -eq 1 ]; } ||
    refuse "the session's transcript holds $mention delivery cards for the mention naming $marker and $direct for the direct message; each stored delivery arrives exactly once" || return 1
  [ "$published" -eq 1 ] ||
    refuse "the transcript holds $published delivery cards for the role publish naming $marker, which the listener kept for its unresponsive holder; the kept copy arrives exactly once" || return 1
  [ "$(agent_wakes_reported "$omp_session")" -eq 0 ] ||
    refuse "the listener's log reports a wake for $omp_session, which has a record, for a stored message" || return 1
  [ ! -s "$work/exceptions.jsonl" ] ||
    refuse "an exception landed on notifications.envoy.exceptions.*: $(head -c 200 "$work/exceptions.jsonl")" || return 1
  note "the mention and the direct message each arrived once after SIGCONT; the role publish was kept 202 for the unresponsive holder with the claim standing, and the registration that made the holder live again handed it over once"
}

# ---- 3c. a Dispatch event routed to a role reaches its holder ------------------------------------------------
# The role arm of the same requirement, driven through Dispatch's own outbox rather than the
# listener's publish route: an issue routed to `role:<role>`, a person's comment on it, and
# Dispatch resolving the holder itself and forwarding the event to the holder's own agent subject
# (internal/dispatch/outbox/role.go). Three facts decide whether anything is routed at all, and
# getting one of them wrong leaves zero forwards for the wrong reason:
#   - the holder is this run's own Oh My Pi session, whose registrations this check stops and
#     resumes with SIGSTOP and SIGCONT: a session's state is its last registration and nothing
#     else, so stopping the process is what moves the holder from live to unresponsive and back,
#     which is what both arms turn on. The plugin registers a session consumer of its own and
#     the delivery capabilities a write may ask of it (aside and steer, and btw where the host
#     has a side turn), and answers a forward with nothing: a Dispatch envelope names no
#     delivery mode, so every holder takes it, and the stream's acknowledgement that it stored
#     the copy on the holder's agent subject is the whole of the forward's answer (forwardOf,
#     internal/dispatch/outbox/role.go);
#   - the comment is a person's (dispatch_person), the one actor whose write notifies and so
#     reaches the issue's route at all;
#   - the forward lands on `notifications.agent.<holder>`, never on `notifications.role.*`, under
#     a dedupe key beginning `envoy.role.forward.` (internal/contracts/dedupe.go).
# The live holder is this check's own control: without it, the zero the stalled arm reads would
# say "held for its holder" and "routed nowhere at all" in the same breath.
#
# While the holder is unresponsive Dispatch holds that event rather than storing a copy for it:
# forwardOf answers an error for session.Unresponsive, so the destination is backed off and
# retried, the role route is not counted reached, and nothing is sent. The claim and its
# claimed_at stand through the stall, and one SIGCONT later exactly one forward arrives.

# watch_role_forwards SESSION subscribes to that session's own agent subject over core NATS and
# appends every message that lands on it, whole and on one line, to $work/role-forwards.jsonl. It
# answers none of them: a forward is a Request on that subject whose answer is the stream's
# acknowledgement that it stored the copy, and every subscriber of the subject, the holder
# included, answers it with nothing (roleForward.forward, internal/dispatch/outbox/role.go), so a
# reply from the rig would reach the forward's reply subject ahead of the stream's own.
watch_role_forwards() {
  : >"$work/role-forwards.jsonl"
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root/scripts" && ESS_NATS_URL=$nats_url ESS_SUBJECT="notifications.agent.$1" \
    ESS_OUT=$work/role-forwards.jsonl exec bun -e '
    import { appendFileSync } from "node:fs";
    import { connect } from "nats";
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    const subscription = nc.subscribe(process.env.ESS_SUBJECT);
    await nc.flush();
    console.log(`subscribed ${process.env.ESS_SUBJECT}`);
    const decoder = new TextDecoder();
    for await (const message of subscription) {
      appendFileSync(process.env.ESS_OUT, `${decoder.decode(message.data).replace(/\s+/g, " ")}\n`);
    }
  ') >>"$evidence/logs/role-forwards.log" 2>&1 &
  role_forwards_pid=$!
  record_start "$role_forwards_pid" || true
  wait_until 60 "the watcher of notifications.agent.$1 to subscribe" \
    grep -q "subscribed notifications.agent.$1" "$evidence/logs/role-forwards.log"
}

# role_forwards MARKER counts the role forwards naming MARKER that landed on the holder's agent
# subject: the messages carrying both MARKER and the dedupe prefix every role forward's key begins
# with. Counting messages rather than forwards would read any other send to the same session — the
# subjects of this run are shared between its checks — as this event's forward.
role_forwards() {
  local count
  count=$(grep -F -e "$1" -- "$work/role-forwards.jsonl" | grep -c -F -e 'envoy.role.forward.') || count=0
  printf '%s\n' "$count"
}

# role_forwards_at_least MARKER N: at least N of them have landed, for wait_until.
role_forwards_at_least() { [ "$(role_forwards "$1")" -ge "$2" ]; }

# outbox_event ISSUE MARKER EXPRESSION prints EXPRESSION over the one comment of ISSUE the person
# wrote naming MARKER, out of Dispatch's own database: what the outbox came to for an event is in
# no answer it serves. `published_at` is set only once every destination of the event is reached,
# each reached destination is added to `published_destinations` under its own subject — a role
# route's is the role's topic, which the batch forwards from (addRoute) — `publish_error` holds why
# a destination that is still pending was backed off, and `attempt_count` is how often it has been
# tried (recordBatch, internal/dispatch/outbox/publisher.go).
#
# The actor is read as well as the marker because the holder is a real agent session: it is handed
# the comment and is free to answer it on the issue, and a reply of its own quoting the marker
# would otherwise be a second row of this read and leave every comparison below false.
outbox_event() {
  psql "$database_url" -X -At -q -v ON_ERROR_STOP=1 -c \
    "select $3 from events where issue_key = '$1' and type = 'comment.created'
       and actor ->> 'kind' = 'user' and payload::text like '%$2%'"
}

# outbox_event_is ISSUE MARKER EXPRESSION WANT is outbox_event as a predicate, for wait_until. A
# `::text` of a condition is `true` or `false`, which is what every WANT below is spelled in.
outbox_event_is() { [ "$(outbox_event "$1" "$2" "$3")" = "$4" ]; }

check_role_route_reaches_its_holder() {
  local role=ess-roleroute-$$ issue marker reached record claimed_at live held resumed attempts
  local event_id held_lines
  [ -n "$omp_pid" ] || omp_start || return 1
  [ -n "$omp_session" ] || omp_session=$(omp_session_id)
  wait_until 180 "the Oh My Pi session to be live" state_is "$port_a" "$omp_session" '' live || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$omp_session" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the session could not take the role $role: $(head -c 200 "$answer")" || return 1
  issue=$(make_issue "$omp_session" "A role route reaches its holder") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_api PATCH "/api/v1/issues/$issue" \
    "$(jq -cn --arg s "$omp_session" --arg r "$role" '{route:("role:" + $r),actor:{id:$s,kind:"session"}}')" ||
    refuse "routing $issue to role:$role answered $api_status: $(head -c 300 "$answer")" || return 1
  watch_role_forwards "$omp_session" || return 1
  reached="(published_at is not null)::text || ' ' || ('notifications.role.$role' = any(published_destinations))::text"
  # A marker no other check's writes carry, and one phrase per arm, so neither arm can be counted
  # for the other.
  marker=ess-roleroute-$RANDOM$RANDOM
  note "$issue is routed to role:$role, whose holder is the live $omp_session"
  # The control: with the holder live, a person's comment on the routed issue is forwarded once.
  dispatch_person POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg m "live $marker" '{body:$m}')" ||
    refuse "the person's comment on the routed issue answered $api_status: $(head -c 300 "$answer")" || return 1
  wait_until 180 "the role forward to reach the live holder" role_forwards_at_least "live $marker" 1 || return 1
  # A second copy would land behind the first, so each count is taken a settling period after the
  # one it waited for arrived, and the subject's whole traffic is kept as evidence.
  sleep 20
  live=$(role_forwards "live $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$live" -eq 1 ] ||
    refuse "the live holder's agent subject carries $live role forwards naming 'live $marker'; a role-routed event reaches its holder exactly once" || return 1
  wait_until 60 "the event forwarded to the live holder to be published" \
    outbox_event_is "$issue" "live $marker" "$reached" 'true true' || return 1
  note "with the holder live, the person's comment was forwarded once to notifications.agent.$omp_session"
  # The arm this check exists for: the same write while the holder is unresponsive.
  record=$(role_record "$role")
  claimed_at=$(jq -r '.claimed_at' <<<"$record")
  kill -STOP "$omp_pid" || refuse "could not stop Oh My Pi" || return 1
  wait_until 180 "the holder to read unresponsive" \
    state_is "$port_a" "$omp_session" unresponsive unresponsive || return 1
  dispatch_person POST "/api/v1/issues/$issue/comments" \
    "$(jq -cn --arg m "stalled $marker" '{body:$m}')" ||
    refuse "the person's comment for the stalled holder answered $api_status: $(head -c 300 "$answer")" || return 1
  # Dispatch has read the holder and held the event: the destination is backed off with the
  # holder's own state as the reason, which is the one thing that tells a hold apart from an event
  # the outbox has not reached yet.
  wait_until 180 "Dispatch to hold the event for the unresponsive holder" \
    outbox_event_is "$issue" "stalled $marker" "(coalesce(publish_error, '') like '%is unresponsive%')::text" true || return 1
  sleep 30
  held=$(role_forwards "stalled $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$held" -eq 0 ] ||
    refuse "$held role forwards naming 'stalled $marker' landed on the stalled holder's agent subject; an event whose role holder is unresponsive is held, not pushed at it" || return 1
  outbox_event_is "$issue" "stalled $marker" "$reached" 'false false' ||
    refuse "the held event reads published and role-route-reached '$(outbox_event "$issue" "stalled $marker" "$reached")', not 'false false': $(outbox_event "$issue" "stalled $marker" "coalesce(publish_error, 'no error')")" || return 1
  note "the held event's reason is $(outbox_event "$issue" "stalled $marker" "coalesce(publish_error, 'none')")"
  # The claim is where it was, and the lookup says so rather than reading as a free role.
  record=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$record")" = "$omp_session" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$record") while its holder's event waits, not $omp_session" || return 1
  [ "$(jq -r '.claimed_at' <<<"$record")" = "$claimed_at" ] ||
    refuse "the role's claimed_at moved while its holder was stalled: $(jq -r '.claimed_at' <<<"$record"), was $claimed_at" || return 1
  role_reason_is "$port_a" "$role" holder_lapsed ||
    refuse "the role lookup for the stalled holder answered $(head -c 200 "$answer")" || return 1
  jq -e --arg h "$omp_session" '.holder == $h and .holder_state == "unresponsive" and .claim_released == false' "$answer" >/dev/null ||
    refuse "the role lookup does not name the stalled holder, its state and its kept claim: $(head -c 300 "$answer")" || return 1
  # It answers again, and the held event is forwarded — once, after the back-off its own attempts
  # reached rather than at the heartbeat that made the holder live: the nth attempt waits
  # retry.Delay(n), 2^(n-1) seconds capped at retry.MaxDelay of five minutes
  # (internal/dispatch/retry), so a stall that reached its ninth attempt waits 256s after the
  # holder answers again and one at the ceiling a full five minutes. The window is fifteen
  # minutes — three such ceilings, with the scan's own wake on top — so a slow resume is a wait
  # here and never a failure.
  kill -CONT "$omp_pid" || refuse "could not continue Oh My Pi" || return 1
  wait_until 180 "the holder to be live again" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 900 "the held event to be forwarded once the holder answers again" \
    role_forwards_at_least "stalled $marker" 1 || return 1
  sleep 30
  resumed=$(role_forwards "stalled $marker")
  cp -f "$work/role-forwards.jsonl" "$evidence/answers/$check.forwards.jsonl"
  [ "$resumed" -eq 1 ] ||
    refuse "$resumed role forwards naming 'stalled $marker' arrived after SIGCONT; a held event is forwarded exactly once" || return 1
  outbox_event_is "$issue" "stalled $marker" "$reached" 'true true' ||
    refuse "after SIGCONT the event reads published and role-route-reached '$(outbox_event "$issue" "stalled $marker" "$reached")', not 'true true'" || return 1
  # Nothing anywhere calls the hold a failure: the outbox never gave the event up (its attempts
  # stayed under retry.DeadLetterAttempts, the tenth), the listener reports no wake for the holder,
  # which has a record throughout, Dispatch's log names no failed or given-up delivery, and nothing
  # landed on the exceptions topic.
  attempts=$(outbox_event "$issue" "stalled $marker" attempt_count)
  [ "$attempts" -lt 10 ] ||
    refuse "the held event was tried $attempts times, the dead-letter threshold the outbox gives an event up at" || return 1
  [ "$(agent_wakes_reported "$omp_session")" -eq 0 ] ||
    refuse "the listener's log reports a wake for $omp_session, which has a record, for a held role forward" || return 1
  # Dispatch's own log, in the words that code writes (internal/dispatch/outbox): the held event's
  # back-off is `dispatch outbox: event waits for its role's holder` at INFO, naming the holder it
  # waits on and that holder's state (waitForHolders, publisher.go), and nothing of this event is
  # at ERROR — neither `dispatch outbox: publish event`, the line a send NATS failed writes
  # (backOff), nor `dispatch outbox: event reached dead-letter threshold`, the give-up
  # (backOffAttempt). Every line is matched on the event's own id, since this one log holds every
  # event of every check.
  event_id=$(outbox_event "$issue" "stalled $marker" id)
  [ -n "$event_id" ] ||
    refuse "Dispatch's database names no event for 'stalled $marker'" || return 1
  held_lines=$(grep -E "(^|[[:space:]])event_id=$event_id([[:space:]]|$)" "$evidence/logs/dispatch.log") ||
    refuse "Dispatch's log holds no line for the held event $event_id" || return 1
  grep -qE "msg=\"dispatch outbox: event waits for its role's holder\".*holder=$omp_session holder_state=unresponsive" <<<"$held_lines" ||
    refuse "Dispatch's log does not say event $event_id waited for its unresponsive holder: $(head -c 300 <<<"$held_lines")" || return 1
  ! grep -qE 'level=ERROR|reached dead-letter threshold' <<<"$held_lines" ||
    refuse "Dispatch's log reports the held event as a failure: $(grep -m1 -E 'level=ERROR|reached dead-letter threshold' <<<"$held_lines" | head -c 200)" || return 1
  [ ! -s "$work/exceptions.jsonl" ] ||
    refuse "an exception landed on notifications.envoy.exceptions.*: $(head -c 200 "$work/exceptions.jsonl")" || return 1
  note "held through the stall over $attempts attempts, the role forward arrived once after SIGCONT with the claim untouched"
}

# ---- 4. a role claim outlives every lookup --------------------------------------------------------------
# What used to release a claim: a lookup, a publish through the listener, a message straight onto
# the role's topic, and a reaper pass. None of them may now, while the holder is only unresponsive,
# and each answer must say so rather than reading as "the role is free". The publish through the
# listener is kept on the role's kept lane for the holder that is not live, so the heir's soft
# claim below is handed that copy. The message straight onto the role's topic is plain text and no
# envelope, so the role lane drops it at decode (`listener decode failed`) and keeps nothing for
# it. No assertion after the soft claim reads the kept copy: it reaches the heir's own agent
# subject, and the claim record is what this check judges.
check_role_claim_survives_lookups() {
  local role=ess-lookup-$$ holder=ses_ess_lookup_holder_$$ heir=ses_ess_lookup_heir_$$
  local second=ses_ess_lookup_second_$$ i before after
  registered "$holder" "notifications.agent.$holder" "notifications.role.$role" || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$holder" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the role claim was refused: $(head -c 200 "$answer")" || return 1
  before=$(role_record "$role")
  [ -n "$before" ] || refuse "envoy_roles holds no claim for $role after it was set" || return 1
  wait_until 180 "the holder to read unresponsive" state_is "$port_a" "$holder" unresponsive unresponsive || return 1
  for i in 1 2 3 4 5; do
    ! api "$port_a" GET "/v1/roles/$role" ||
      refuse "lookup $i answered 200 for a holder that has stopped answering" || return 1
    [ "$api_status" = 404 ] ||
      refuse "lookup $i answered $api_status: $(head -c 200 "$answer")" || return 1
    jq -e --arg h "$holder" \
      '.reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.last_seen | numbers) and .claim_released == false' \
      "$answer" >/dev/null ||
      refuse "lookup $i does not name the holder, its unresponsive state, its last_seen and claim_released false: $(head -c 300 "$answer")" || return 1
  done
  ! api "$port_a" POST /v1/messages/publish \
    "$(jq -cn --arg r "$role" '{topic:("notifications.role." + $r),source:"agent",source_session:"ess-peer",message:"a publish onto a lapsed holder'\''s role"}')" ||
    refuse "the publish onto a lapsed holder's role answered 200, as if that holder had taken it" || return 1
  [ "$api_status" = 202 ] ||
    refuse "the publish answered $api_status, not 202 kept: $(head -c 200 "$answer")" || return 1
  jq -e --arg h "$holder" \
    '.kept == true and .kept_reason == "holder_lapsed" and .holder == $h and .holder_state == "unresponsive" and (.kept_until | numbers)' \
    "$answer" >/dev/null ||
    refuse "the publish's 202 does not keep it for the lapsed holder by name with a kept_until: $(head -c 300 "$answer")" || return 1
  # The 202 carries no claim_released, which only the 404 has, so the claim is read where it is
  # kept.
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$holder" ] ||
    refuse "envoy_roles no longer names $holder after the kept publish" || return 1
  # The same topic from a bare bus client, which never asks the listener at all. Its body is no
  # envelope, so the role lane drops it at decode and keeps nothing.
  nats_publish "notifications.role.$role" "a direct publish onto a lapsed holder's role" \
    >"$evidence/logs/nats-publish.log" 2>&1 ||
    refuse "the direct nats publish on notifications.role.$role failed; see $evidence/logs/nats-publish.log" || return 1
  # A role claim reaper pass, which is the one thing that may ever release a claim, and only for
  # a gone holder. It runs at ENVOY_ROLE_CLAIM_REAP_INTERVAL, this run's own.
  sleep "$((2 * ${role_reap_interval%s}))"
  after=$(role_record "$role")
  [ "$(jq -r '.holder_session_id' <<<"$after")" = "$holder" ] ||
    refuse "envoy_roles names $(jq -r '.holder_session_id' <<<"$after") after a reaper pass, not $holder" || return 1
  [ "$(jq -r '.claimed_at' <<<"$after")" = "$(jq -r '.claimed_at' <<<"$before")" ] ||
    refuse "the claim's claimed_at moved: $after, was $before" || return 1
  note "five lookups, a kept publish, a direct nats publish and a reaper pass left $role with $holder, claimed_at unchanged"
  # A soft claim is the one move that takes the role: a successor saying "this is me again", with
  # and without naming the predecessor it continues.
  registered "$heir" "notifications.agent.$heir" || return 1
  api "$port_a" POST /v1/roles/set \
    "$(jq -cn --arg s "$heir" --arg r "$role" --arg p "$holder" '{session_id:$s,role:$r,soft:true,previous_session_id:$p}')" ||
    refuse "a soft claim naming the stalled predecessor was refused $api_status: $(head -c 300 "$answer")" || return 1
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$heir" ] ||
    refuse "the soft claim naming a predecessor did not take the role" || return 1
  wait_until 180 "the heir to read unresponsive" state_is "$port_a" "$heir" unresponsive unresponsive || return 1
  registered "$second" "notifications.agent.$second" || return 1
  api "$port_a" POST /v1/roles/set \
    "$(jq -cn --arg s "$second" --arg r "$role" '{session_id:$s,role:$r,soft:true}')" ||
    refuse "a soft claim with no named predecessor was refused for a holder past the live window: $(head -c 300 "$answer")" || return 1
  [ "$(jq -r '.holder_session_id' <<<"$(role_record "$role")")" = "$second" ] ||
    refuse "the soft claim with no named predecessor did not take the role" || return 1
  note "a soft claim took the role, with and without a named predecessor"
}

# ---- 5. an issue claim refuses the take while its holder is only unresponsive ------------------------------
check_issue_claim_refuses_the_stalled_holder() {
  local issue holder=ses_ess_issue_holder_$$ other=ses_ess_issue_other_$$ out=$evidence/answers/$check
  registered "$holder" "notifications.agent.$holder" || return 1
  issue=$(make_issue "$holder" "An issue claim a stalled holder keeps") ||
    refuse "could not create the proof's issue" || return 1
  dispatch_cli "$holder" claim --issue "$issue" >"$out.claim.txt" 2>&1 ||
    refuse "the holder could not claim $issue: $(head -c 300 "$out.claim.txt")" || return 1
  wait_until 180 "the holder to read unresponsive" state_is "$port_a" "$holder" unresponsive unresponsive || return 1
  # Another agent's take, and its release of someone else's claim, are both refused, naming the
  # state and the moment the holder was last seen.
  ! dispatch_cli "$other" claim --issue "$issue" >"$out.take.txt" 2>&1 ||
    refuse "another session took the claim of an unresponsive holder: $(head -c 300 "$out.take.txt")" || return 1
  grep -q 'unresponsive since' "$out.take.txt" ||
    refuse "the refused take does not say since when the holder is unresponsive: $(head -c 300 "$out.take.txt")" || return 1
  grep -q 'not gone' "$out.take.txt" ||
    refuse "the refused take does not say the holder is not gone: $(head -c 300 "$out.take.txt")" || return 1
  ! dispatch_cli "$other" claim --issue "$issue" --release >"$out.release.txt" 2>&1 ||
    refuse "another session released the claim of an unresponsive holder: $(head -c 300 "$out.release.txt")" || return 1
  grep -q 'unresponsive since' "$out.release.txt" ||
    refuse "the refused release does not name the holder's state and since when: $(head -c 300 "$out.release.txt")" || return 1
  dispatch_cli "$other" read --issue "$issue" >"$out.read.txt" 2>&1 ||
    refuse "dispatch read --issue failed: $(head -c 300 "$out.read.txt")" || return 1
  grep -q 'unresponsive since' "$out.read.txt" ||
    refuse "dispatch read --issue does not print 'unresponsive since <t>': $(grep -i claim "$out.read.txt" | head -c 300)" || return 1
  grep -q 'takeable at' "$out.read.txt" ||
    refuse "dispatch read --issue names no takeable time beside the claim: $(grep -i claim "$out.read.txt" | head -c 300)" || return 1
  note "$(grep -m1 'unresponsive since' "$out.read.txt")"
}

# ---- 6. gone only past the horizon, and at once for a clean stop ---------------------------------------------
# The boundary the whole change turns on, measured rather than asserted: a SIGKILLed session stays
# unresponsive until the gone horizon and is gone past it, and only then does the role reaper take
# its claim. The horizon here is a listener of the run's own at 90s — the same boundary, which ten
# minutes of waiting would measure no better.
check_gone_only_past_the_horizon() {
  local role=ess-kill-$$ victim victim_pid victim_fd killed_at before_new topic boundary
  write_omp_profile
  omp_launch victim victim_pid victim_fd
  wait_until 240 "the victim session to print ready" grep -q '"type":"ready"' "$work/victim.out" || return 1
  printf '%s\n' '{"type":"get_state","id":"victim"}' >&"$victim_fd"
  wait_until 60 "the victim session to answer get_state" rpc_answered "$work/victim.out" victim || return 1
  victim=$(rpc_answer "$work/victim.out" victim | jq -r '.data.sessionId')
  [ -n "$victim" ] || refuse "the victim session named no id" || return 1
  wait_until 180 "the victim session to register live" state_is "$port_a" "$victim" '' live || return 1
  api "$port_a" POST /v1/roles/set "$(jq -cn --arg s "$victim" --arg r "$role" '{session_id:$s,role:$r}')" ||
    refuse "the victim could not take the role $role" || return 1
  # The listener that judges this boundary: a 90s gone horizon, and a pass of each reaper every
  # 10s — the session reaper, which deletes the dead holder's record, and the role claim reaper,
  # which then releases its claim.
  rm -f "$work/shortlistener.port"
  local -a short_settings=(PATH="$PATH" HOME=/nonexistent LEGION_E2E_RUN="$work"
    ENVOY_API_TOKEN="$(cat "$work/envoy-token")"
    ENVOY_MACHINE_ID="envoy-session-states-short-$$" ENVOY_LISTEN_HOST=127.0.0.1
    NATS_URLS="$nats_url" ENVOY_SESSION_LIVE_WINDOW=30s ENVOY_SESSION_GONE_HORIZON=90s
    ENVOY_SESSION_REAP_INTERVAL=10s ENVOY_ROLE_CLAIM_REAP_INTERVAL=10s)
  setting_flags "${short_settings[@]}"
  start_held shortlistener short_port ENVOY_LISTEN_FD "${setting_flags[@]}" -- \
    "$work/bin/envoy-listener"
  await_start shortlistener "$shortlistener_pid" 60 "the short-horizon listener to serve" serving "$short_port"
  exec {victim_fd}>&-
  kill -KILL "$victim_pid" || refuse "could not kill the victim session" || return 1
  killed_at=$(date +%s)
  # Everything from here to the stop runs through one status, so a refusal still stops the
  # short-horizon listener: left running, its 90s horizon reaps the later checks' sessions and
  # decides their verdicts rather than its own.
  boundary=0
  gone_horizon_boundary "$victim" "$role" "$killed_at" || boundary=$?
  stop_pid "$shortlistener_pid"
  shortlistener_pid=
  [ "$boundary" -eq 0 ] || return 1
  # /clear mints a new session id; the one it leaves must be gone at once, and a resume inside the
  # 15 minutes the registry remembers a last heartbeat for gets its topics back.
  topic=notifications.team.ess-$$.all
  claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
  claude_start "$claude_session"
  claude_turn "Call the envoy_subscribe tool for the topic $topic, then reply with the word SUBSCRIBED." || return 1
  wait_until 240 "the Claude Code session to register" state_is "$port_a" "$claude_session" '' live || return 1
  topics_hold "$port_a" "$claude_session" "$topic" ||
    refuse "the Claude Code session holds no subscribed topic to lose and get back: $(jq -c '.topics' "$answer")" || return 1
  claude_turn "/clear" || return 1
  wait_until 120 "the cleared session id to be gone" state_is "$port_a" "$claude_session" unresponsive gone || return 1
  claude_stop
  claude_start "$claude_session" --resume
  claude_turn "Reply with the single word RESUMED." || return 1
  wait_until 240 "the resumed session to get its topics back" topics_hold "$port_a" "$claude_session" "$topic" || return 1
  note "/clear left the old id gone at once, and claude --resume brought its topics back"
  # Oh My Pi's own new session does the same to the id it leaves. It is minted by the
  # `new_session` request, not by a `/new` typed at the terminal: Oh My Pi's commands are
  # `/fresh`, `/compact`, `/handoff` and the rest, with no `/new` among them, so typing one left
  # the session exactly where it was.
  [ -n "$omp_pid" ] || omp_start || return 1
  before_new=$(omp_session_id)
  omp_ask new_session >/dev/null || refuse "new_session was refused" || return 1
  wait_until 120 "the session new_session left to be gone" state_is "$port_a" "$before_new" unresponsive gone || return 1
  omp_session=$(omp_session_id)
  note "new_session left $before_new gone at once and registered $omp_session"
}

# gone_horizon_boundary is check 6's measurement, from the kill to the release of the dead
# holder's claim, on the short-horizon listener. The horizon runs from the session's last
# registration, not from the kill, so that is what the measurement compares: a heartbeat lands up
# to one interval before the kill, and measuring from the kill reads the boundary as that much
# shorter than it is.
gone_horizon_boundary() {
  local victim=$1 role=$2 killed_at=$3 victim_last_seen horizon_elapsed gone_at
  wait_until 120 "the killed session to read unresponsive" \
    state_is "$short_port" "$victim" unresponsive unresponsive || return 1
  victim_last_seen=$(last_seen "$short_port" "$victim") ||
    refuse "the unresponsive killed session names no last registration to measure its horizon from" || return 1
  role_reason_is "$short_port" "$role" holder_lapsed ||
    refuse "the role lookup for the killed-but-unresponsive holder answered $(head -c 200 "$answer")" || return 1
  jq -e --arg v "$victim" '.holder == $v and .claim_released == false' "$answer" >/dev/null ||
    refuse "the killed session lost its role claim while it was only unresponsive" || return 1
  wait_until 300 "the killed session to reach gone past its 90s horizon" \
    state_is "$short_port" "$victim" unresponsive gone || return 1
  gone_at=$(date +%s)
  measured_kill_latency=$((gone_at - killed_at))
  horizon_elapsed=$((gone_at - victim_last_seen / 1000))
  note "SIGKILL-to-gone latency: ${measured_kill_latency}s, and ${horizon_elapsed}s after the session's last registration (gone horizon 90s, a reaper pass every 10s)"
  [ "$horizon_elapsed" -ge 90 ] ||
    refuse "the killed session read gone ${horizon_elapsed}s after its last registration, inside its own 90s horizon" || return 1
  # The role claim reaper runs at this listener's own ENVOY_ROLE_CLAIM_REAP_INTERVAL, the ten
  # seconds set above (StartRoleClaimReaper, cmd/listener/main.go), so the release is one pass
  # behind the session reaper's that found the holder gone. At the deployment's own five minutes
  # this wait would be the five, which is why the rig sets its own.
  wait_until 120 "the role reaper to release the gone holder's claim" \
    role_reason_is "$short_port" "$role" unclaimed || return 1
  note "the role claim was released only once its holder was gone"
}

# ---- 7. every plugin shows the state ---------------------------------------------------------------------
# Both hosts show their model the same two facts about a peer: which state it is in, and
# when it was last seen. A host that showed membership of a list instead would show nothing at all
# when the list dropped a live session, which is the failure this issue is about.
check_every_plugin_shows_the_state() {
  local peer=ses_ess_peer_$$ transcript ask
  # The tool takes no `include`: it lists the unresponsive sessions by name on every call, which
  # is the behaviour this check reads. An ask that named one would have every host refuse the call
  # on its arguments (parseEnvoyToolArguments) before it reached the listener.
  ask="Call the envoy_sessions tool, then reply with the raw JSON row it gave for the session $peer and nothing else."
  registered "$peer" "notifications.agent.$peer" || return 1
  wait_until 180 "the peer to read unresponsive" state_is "$port_a" "$peer" unresponsive unresponsive || return 1
  [ -n "$omp_pid" ] || omp_start || return 1
  # omp_turn, not omp_typed: the transcript is read for what the tool answered, and the host takes
  # the text well before the turn that calls the tool has run.
  omp_turn "$ask" >"$evidence/answers/$check.omp.json" ||
    refuse "Oh My Pi would not answer the envoy_sessions turn" || return 1
  transcript=$(omp_session_file)
  cp -f "$transcript" "$evidence/answers/$check.transcript.jsonl"
  shows_state "$transcript" ||
    refuse "Oh My Pi's transcript shows no state and last_seen from envoy_sessions" || return 1
  grep -q "$peer" "$transcript" ||
    refuse "Oh My Pi's envoy_sessions answer does not name the unresponsive peer $peer" || return 1
  if [ -z "$claude_pid" ]; then
    claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
    claude_start "$claude_session"
  fi
  claude_turn "$ask" || return 1
  # Claude Code's turn ends on its `result` line, and the model is free to summarise rather than
  # quote what the tool answered, so one turn's prose is no measure of what envoy_sessions said.
  # A second turn asking for the tool's own two fields settles it; the assertion is unchanged, and
  # both turns' output is kept.
  #
  # The assertion reads the evidence copy rather than the live file, because the host keeps
  # appending to claude.out after the turn's `result` line lands: a run of this check has refused
  # on a read of the live file whose own evidence copy, taken a moment earlier, carried the two
  # fields. One snapshot is both what the check judged and what the evidence holds.
  # A turn ends on one more `result` line than the file held, and a line of that kind is written
  # for a resume as well as for an answer, so a turn can be judged finished on a resume while the
  # answer is still coming (seen once: a run whose claude.out ended SUBSCRIBED, '', RESUMED and
  # only then the tool's JSON). Each arm therefore waits for the answer itself, bounded, and the
  # retry is what a turn that truly answered something else gets.
  if ! wait_until 120 "Claude Code's answer to carry the session's state" claude_snapshot_shows_state; then
    claude_turn "Call the envoy_sessions tool again for $peer and reply with its answer's state and last_seen fields verbatim, as JSON." || return 1
    wait_until 180 "Claude Code's second answer to carry the session's state" claude_snapshot_shows_state ||
      refuse "Claude Code's envoy_sessions answer shows no state and last_seen" || return 1
  fi
  grep -q "$peer" "$evidence/answers/$check.claude.out" ||
    refuse "Claude Code's envoy_sessions answer does not name the unresponsive peer $peer" || return 1
  note "both hosts showed the peer's state and its last_seen"
}

# ---- 8. a change to the bucket's maximum age reaches both listeners ---------------------------------------
# The provisioning step owns the session bucket's age: no listener writes it, and each reads the
# deployed age (every ENVOY_SESSION_REAP_INTERVAL) and the inputs' digest (every topology read, 30
# seconds) from the stores. A second apply of the table at a longer age (apply_session_age) raises
# the bucket's age and stamps the new inputs' digest on every store, and both running listeners
# report both within one topology read. An apply at a shorter age is refused, naming the session
# bucket's age: internal/topology's Apply never lowers an age, since JetStream deletes every record
# older than a lower one at once. The bucket keeps the raised age, which both listeners still
# report a read later. After the refusal the check reads only the refusal and the age.
check_max_age_change_reaches_both_listeners() {
  local read_bound=45 before inputs_a inputs_b
  local raise_log="$evidence/logs/fixturebuckets-raise.log" lower_log="$evidence/logs/fixturebuckets-lower.log"
  before=$(healthz_inputs "$port_a") ||
    refuse "listener A's /healthz names no topology inputs digest before the raise" || return 1
  apply_session_age "$raised_max_age" "$raise_log" ||
    refuse "the apply at a session age of $raised_max_age failed; see $raise_log" || return 1
  wait_until "$read_bound" "listener A to read the raised $raised_max_age age and a new inputs digest" \
    healthz_reads_apply "$port_a" "$raised_max_age_shown" "$before" || return 1
  wait_until "$read_bound" "listener B to read the raised $raised_max_age age and a new inputs digest" \
    healthz_reads_apply "$port_b" "$raised_max_age_shown" "$before" || return 1
  inputs_a=$(healthz_inputs "$port_a") && inputs_b=$(healthz_inputs "$port_b") ||
    refuse "a listener's /healthz names no topology inputs digest after the raise" || return 1
  [ "$inputs_a" = "$inputs_b" ] ||
    refuse "after the raise listener A reports the inputs digest $inputs_a and listener B $inputs_b, want one digest" || return 1
  note "the raise to $raised_max_age reached both listeners within one topology read, with the inputs digest $inputs_a in place of $before"

  if apply_session_age "$lowered_max_age" "$lower_log"; then
    refuse "the apply at a session age of $lowered_max_age, below the applied $raised_max_age, succeeded; want it refused, since the apply never lowers an age" || return 1
  fi
  grep -qF "stream KV_envoy_sessions: max_age" "$lower_log" ||
    refuse "the refused apply at $lowered_max_age names no session bucket age (stream KV_envoy_sessions: max_age); see $lower_log" || return 1
  sleep "$read_bound"
  healthz_max_age_is "$port_a" "$raised_max_age_shown" ||
    refuse "a read after the refused apply, listener A reports the session age '$(jq -r '.session_max_age // empty' "$answer")', want the applied $raised_max_age_shown" || return 1
  healthz_max_age_is "$port_b" "$raised_max_age_shown" ||
    refuse "a read after the refused apply, listener B reports the session age '$(jq -r '.session_max_age // empty' "$answer")', want the applied $raised_max_age_shown" || return 1
  note "the apply at $lowered_max_age was refused naming the session bucket's age, and both listeners still report $raised_max_age_shown a read later"
}

# ---- 9. an unchanged heartbeat writes the session's entry alone -------------------------------------------
# A real session of each host, started and left alone: no prompt, no user turn, and nothing the
# script starts, stops or changes from the window's first read to its last. Neither host needs a
# turn to register: pi-envoy registers its session and starts its heartbeat on Oh My Pi's
# session_start (packages/pi-envoy/extensions/envoy.ts), and claude-envoy's channel server does
# both as it starts (startChannelSession, packages/claude-envoy/src/envoy-channel-server.ts), which
# is when Claude Code spawns its MCP servers, before any line reaches its stdin.
#
# Each heartbeat of a session whose registration did not change takes the listener's unchanged
# path, which writes the session's entry and neither its interest row nor its known record. So over
# the quiet window, whose length the header explains, listener A counts no full registration and at
# least unchanged_per_session unchanged ones for each session, each session's last_seen at the end
# read is at most three heartbeats old, and neither record of either session moves its revision on
# the run's own NATS server. A plugin whose registration changed from one heartbeat to the next
# would show as a full registration. The counter has no session label and both hosts register
# through listener A, so its counts are the two sessions' together; an agent an earlier check left
# running is stopped first, so that no third session heartbeats into them. Each session's own count
# is read off its entry instead (watch_entry_writes): an unchanged registration is one
# compare-and-swap of the session's entry (SessionRegistry.PutAt), so the puts of each session's
# entry inside the window are its unchanged registrations and any other write of that entry. With
# the full count standing still, the puts of both sessions together may pass the counter's
# unchanged rise by no more than the heartbeats that straddle its two reads, at most one of each
# session at each read, and each session's puts, less the writes other than unchanged
# registrations that this total and the rise leave room for, must reach unchanged_per_session.
# Both reads, the watcher's lines and their tally are kept as JSON under answers/, each value
# beside the time it was read or arrived at.
check_unchanged_heartbeats() {
  local status=0
  omp_stop
  claude_stop
  unchanged_heartbeats_window || status=$?
  # Whatever the window came to, both sessions and the watcher of their entries end here, and a
  # later check starts its own.
  stop_entry_writes
  omp_stop
  claude_stop
  return "$status"
}

# unchanged_heartbeats_window is check 9 from its two starts to its verdict, which
# check_unchanged_heartbeats wraps so that a refusal at any step still stops both sessions.
unchanged_heartbeats_window() {
  local before start=$evidence/answers/$check.start.json end=$evidence/answers/$check.end.json
  local writes=$evidence/answers/$check.entry-writes.jsonl tally=$evidence/answers/$check.entry-writes.json
  local full_start full_end unchanged_start unchanged_end want host session record was now
  local seen seen_at age joined settle_note watching='' delta=null puts total excess straddle other_unseen
  local failed=()
  # Each session's first registration takes the full path, so the full count before either session
  # starts is what tells the wait below that both have made theirs. A listener that has registered
  # nothing yet has no series, which is none made.
  registrations "$port_a" ||
    refuse "listener A's /metrics answered $api_status before the sessions started: $(head -c 200 "$answer")" || return 1
  before=${reg_full:-0}
  omp_start || return 1
  omp_session=$(omp_session_id) || refuse "Oh My Pi named no session id" || return 1
  claude_session=$(python3 -c 'import uuid; print(uuid.uuid4())')
  claude_start "$claude_session" || refuse "Claude Code wrote no pid for its session" || return 1
  wait_until 180 "the Oh My Pi session to register live" state_is "$port_a" "$omp_session" '' live || return 1
  wait_until 240 "the Claude Code session to register live" state_is "$port_a" "$claude_session" '' live ||
    refuse "$reason with no turn: the session's registration and heartbeat are claude-envoy's channel server's (startChannelSession), which runs once Claude Code spawns its MCP servers$(running "$claude_pid" || printf ', and Claude Code has gone'): $(tail -c 400 "$evidence/logs/claude.stderr.log" 2>/dev/null)" || return 1
  wait_until 60 "both sessions' first registrations to count on the full path" \
    full_count_at_least "$((before + 2))" || return 1
  # The settle wait opens the window on a start that is over. A count that has not settled when its
  # bound ends fails nothing here: the start read's file says so, and the window is held and judged
  # all the same, so heartbeats that keep taking the full path fail on the full count's rise inside
  # the window, as a correct build that kept registering again would too.
  settled_full=
  settled_unchanged=
  settled_at=
  settle_note=
  if ! wait_until 120 "both sessions' heartbeats to settle on the unchanged path" registrations_settled 2; then
    settle_note="the full count did not settle before the window"
    reason=
    note "$settle_note: its last read was full ${reg_full:-none}, unchanged ${reg_unchanged:-none}"
  fi
  # The watcher of both sessions' entries subscribes before the start read and is stopped after the
  # end read, so every write of either entry inside the window is in its file. One that does not
  # subscribe is a failure among the rest, and leaves no count of the window to judge.
  if watch_entry_writes "$writes" "$omp_session" "$claude_session"; then
    watching=1
  else
    failed+=("$reason")
  fi
  # A read either observation could not make is one failure among the rest. The window is held
  # whatever the start read found, and the verdict judges every condition its values allow: a
  # series a listener has never counted, as the unchanged path's is where no heartbeat takes it, is
  # missing at the start and does not keep the window from showing what the full path did in it.
  observe_heartbeats start "$start" "$settle_note" || failed+=("$reason")
  if ! hold_quiet_window "$quiet_window"; then
    failed+=("$reason")
    joined=$(printf '%s; ' "${failed[@]}")
    refuse "${joined%; }"
    return 1
  fi
  observe_heartbeats end "$end" || failed+=("$reason")
  stop_entry_writes
  # The verdict is read out of the files the evidence keeps, so what was judged and what a reader
  # finds are one thing. Every condition is judged, and the refusal names each that failed. A value
  # a read could not make is null in its file, which no condition below compares.
  full_start=$(jq -r .registrations.full "$start")
  full_end=$(jq -r .registrations.full "$end")
  unchanged_start=$(jq -r .registrations.unchanged "$start")
  unchanged_end=$(jq -r .registrations.unchanged "$end")
  want=$((2 * unchanged_per_session))
  if counted "$full_start" && counted "$full_end" && [ "$full_end" -ne "$full_start" ]; then
    failed+=("envoy_listener_registrations_total{path=\"full\"} read $full_start at the window's start and $full_end at its end, where no registration of the ${quiet_window}s window may take the full path")
  fi
  if counted "$unchanged_start" && counted "$unchanged_end" &&
    [ "$((unchanged_end - unchanged_start))" -lt "$want" ]; then
    failed+=("envoy_listener_registrations_total{path=\"unchanged\"} rose by $((unchanged_end - unchanged_start)), from $unchanged_start to $unchanged_end, over the ${quiet_window}s window, under the $want of $unchanged_per_session for each of the two sessions")
  fi
  for host in omp claude; do
    session=$(observed "$end" "$host" session_id)
    seen=$(observed "$end" "$host" last_seen)
    seen_at=$(observed "$end" "$host" last_seen_read_at_ms)
    if counted "$seen"; then
      age=$((seen_at - seen))
      [ "$age" -le "$fresh_bound_ms" ] ||
        failed+=("the $host session $session's last_seen $seen, answered with state $(observed "$end" "$host" last_seen_state), was ${age}ms older than the end read at $seen_at, past ${fresh_bound_ms}ms")
    fi
    for record in interest known; do
      was=$(observed "$start" "$host" "${record}_revision")
      now=$(observed "$end" "$host" "${record}_revision")
      if counted "$was" && counted "$now" && [ "$now" != "$was" ]; then
        failed+=("the $host session $session's $(record_name "$record") moved from revision $was to $now over the window")
      fi
    done
  done
  # Each session's own unchanged registrations, which the counter cannot tell apart, are read off
  # the puts of its entry inside the window, as entry_writes_tally counts them. A registration is
  # counted on sent once, just before the first send of its entry write that goes out
  # (SessionRegistry.PutAt, whose updateEntry writes through kv.CountingSends(sent).UpdateWithin),
  # and a send whose context has already ended counts nothing, since the bus counts a send only
  # while its context is live. The watcher subscribes to the entry's raw subject,
  # $KV.envoy_sessions.<session id>, so it sees each published write, whether the stream stores it
  # or refuses it. That subscription also keeps the bus from sending an entry write again inside
  # the window, a write sent twice and counted once that the total check below would read as
  # another writer: it gives every publish there a subscriber, so the server never answers one "no
  # responders", nats.go never answers "no response from stream" (nats.go v1.55.0
  # jetstream/publish.go:281-291), and the bus sends a write again only on that answer
  # (isNoStreamResponse, internal/bus/no_stream.go). A read samples the counter before
  # it stamps the window's bound (observe_heartbeats), so at each read one heartbeat of each
  # session can fall either way: in the rise and not in the puts, or in the puts and not in the
  # rise. A session's puts less its counted unchanged registrations are then at most the total less
  # the rise, plus the other session's heartbeats that the rise holds and the puts do not, at most
  # one at each read. A write counted and never sent is one more such heartbeat: the client keeps
  # no reconnect buffer, so a connection lost after BoundedOn's wait makes one, but its failure
  # sends that session's next heartbeat to the full path, which fails the full count, so only the
  # last heartbeat before the end read can be one, in place of that read's. The excess, the total
  # less the rise plus those two (other_unseen), is never below 0, and each session's puts less it
  # must reach unchanged_per_session. A total or a rise that was not counted has already failed
  # the check by name, and leaves the excess 0. The total itself may pass the rise by no more
  # than one heartbeat of each session at each read, in the puts and not in the rise
  # (straddle).
  if counted "$unchanged_start" && counted "$unchanged_end"; then
    delta=$((unchanged_end - unchanged_start))
  fi
  entry_writes_tally "$writes" "$start" "$end" "$delta" "$tally" || failed+=("$reason")
  if [ -n "$watching" ]; then
    straddle=$((2 * 2))
    other_unseen=2
    total=$(jq -r .entry_puts_total "$tally")
    excess=0
    if counted "$total" && counted "$delta" && [ "$((total - delta + other_unseen))" -gt 0 ]; then
      excess=$((total - delta + other_unseen))
    fi
    for host in omp claude; do
      session=$(observed "$tally" "$host" session_id)
      puts=$(observed "$tally" "$host" entry_puts)
      if counted "$puts" && [ "$((puts - excess))" -lt "$unchanged_per_session" ]; then
        failed+=("the $host session $session's entry in envoy_sessions was written $puts times over the ${quiet_window}s window, of which up to $excess may be writes other than its unchanged registrations, leaving $((puts - excess)) under the $unchanged_per_session asked of each session")
      fi
    done
    if counted "$total" && counted "$delta" && counted "$full_start" && counted "$full_end" &&
      [ "$full_end" -eq "$full_start" ] && [ "$total" -gt "$((delta + straddle))" ]; then
      failed+=("the two sessions' entries in envoy_sessions were written $total times over the ${quiet_window}s window, more often than the $delta unchanged registrations listener A counted and the $straddle heartbeats that may straddle its two reads: a write other than an unchanged registration reached them")
    fi
  fi
  joined=$(printf '%s; ' "${failed[@]}")
  [ "${#failed[@]}" -eq 0 ] || refuse "${joined%; }" || return 1
  note "over ${quiet_window}s: no full registration, $delta unchanged ones, the omp session's entry written $(observed "$tally" omp entry_puts) times and the claude session's $(observed "$tally" claude entry_puts), both sessions fresh at the end read, and neither session's interest row nor known record written"
}

# counted VALUE: VALUE is a whole number, not the null an observation writes for a read it could
# not make.
counted() { [[ $1 =~ ^[0-9]+$ ]]; }

# full_count_at_least N: listener A's /metrics counts at least N full registrations.
full_count_at_least() { registrations "$port_a" && [ -n "$reg_full" ] && [ "$reg_full" -ge "$1" ]; }

# registrations_settled SESSIONS: listener A's full count has stood still for three heartbeats, over
# which its unchanged count rose by at least two heartbeats of each of SESSIONS sessions. A
# registration that follows a change takes the full path as it should, and a host can make one as it
# finishes starting, so the window opens on heartbeats that have settled on the unchanged path, not
# on a start still under way. settled_full, settled_unchanged and settled_at hold the full count it
# last saw move, the unchanged count then, and when.
registrations_settled() {
  local now
  registrations "$port_a" && [ -n "$reg_full" ] && [ -n "$reg_unchanged" ] || return 1
  now=$(date +%s%3N)
  if [ "$reg_full" != "$settled_full" ]; then
    settled_full=$reg_full
    settled_unchanged=$reg_unchanged
    settled_at=$now
    return 1
  fi
  [ "$((now - settled_at))" -ge "$((3 * heartbeat_ms))" ] &&
    [ "$((reg_unchanged - settled_unchanged))" -ge "$((2 * $1))" ]
}

# observe_heartbeats LABEL FILE [NOTE] writes one read of check 9's window to FILE as JSON, each
# value beside the epoch milliseconds it was read at, with NOTE, when given, as its `note`:
# listener A's two registration counts, whose /metrics body it keeps beside FILE, and for each
# session its last_seen and the state it was answered with (registry_last_seen, so a session whose
# entry is gone answers the last heartbeat its known record keeps) and the revision of its interest
# row (envoy_interests) and of its known record (envoy_known_sessions), each key read on its own. A
# series, a last_seen or a revision it cannot read is written as null and refuses the check once
# the file is written, naming each: what is not there is no 0 and no revision to compare, and the
# file still holds every value that was there.
observe_heartbeats() {
  local label=$1 out=$2 note_text=${3:-} metrics_at row host session seen_at interest interest_at
  local known known_at sessions joined rows=() missing=()
  if registrations "$port_a"; then
    [ -n "$reg_full" ] || missing+=("the envoy_listener_registrations_total{path=\"full\"} series on listener A's /metrics")
    [ -n "$reg_unchanged" ] || missing+=("the envoy_listener_registrations_total{path=\"unchanged\"} series on listener A's /metrics")
  else
    missing+=("listener A's /metrics, which answered $api_status")
  fi
  metrics_at=$(date +%s%3N)
  [ ! -e "$answer" ] || cp -f "$answer" "${out%.json}.metrics.txt"
  for row in "omp $omp_session" "claude $claude_session"; do
    read -r host session <<<"$row"
    registry_last_seen "$port_a" "$session" ||
      missing+=("the $host session $session's last_seen, which listener A answered $api_status: $(head -c 200 "$answer" 2>/dev/null)")
    seen_at=$(date +%s%3N)
    interest=$(kv_revision envoy_interests "$session") || interest=
    interest_at=$(date +%s%3N)
    [ -n "$interest" ] ||
      missing+=("the $host session $session's interest row in envoy_interests (kv-revision.log has any error)")
    known=$(kv_revision envoy_known_sessions "$session") || known=
    known_at=$(date +%s%3N)
    [ -n "$known" ] ||
      missing+=("the $host session $session's known record in envoy_known_sessions (kv-revision.log has any error)")
    rows+=("$(jq -cn --arg host "$host" --arg session "$session" --argjson seen "${seen_last:-null}" \
      --arg seen_state "$seen_state" --argjson seen_at "$seen_at" --argjson interest "${interest:-null}" \
      --argjson interest_at "$interest_at" --argjson known "${known:-null}" --argjson known_at "$known_at" \
      '{host:$host,session_id:$session,last_seen:$seen,
        last_seen_state:(if $seen_state == "" then null else $seen_state end),last_seen_read_at_ms:$seen_at,
        interest_revision:$interest,interest_read_at_ms:$interest_at,
        known_revision:$known,known_read_at_ms:$known_at}')")
  done
  sessions=$(printf '%s\n' "${rows[@]}" | jq -cs .)
  jq -n --arg label "$label" --arg note "$note_text" --arg listener "http://127.0.0.1:$port_a" \
    --arg nats "$nats_url" --argjson at "$metrics_at" --argjson full "${reg_full:-null}" \
    --argjson unchanged "${reg_unchanged:-null}" --argjson sessions "$sessions" \
    '{observation:$label,note:(if $note == "" then null else $note end),listener:$listener,nats:$nats,
      registrations:{read_at_ms:$at,full:$full,unchanged:$unchanged},sessions:$sessions}' >"$out"
  note "$label read: full ${reg_full:-none}, unchanged ${reg_unchanged:-none}; $(jq -r '[.sessions[] | "\(.host) last_seen \(.last_seen) (\(.last_seen_state)), interest row revision \(.interest_revision), known record revision \(.known_revision)"] | join("; ")' "$out")"
  joined=$(printf '%s; ' "${missing[@]}")
  [ "${#missing[@]}" -eq 0 ] || refuse "the $label read is missing ${joined%; }; see $out" || return 1
}

# observed FILE HOST FIELD prints FIELD of HOST's session out of one of observe_heartbeats' files or
# entry_writes_tally's.
observed() { jq -r --arg host "$2" --arg field "$3" '.sessions[] | select(.host == $host) | .[$field]' "$1"; }

# record_name RECORD names the record whose revision observe_heartbeats keeps as RECORD_revision.
record_name() {
  case $1 in
    interest) echo "interest row (envoy_interests)" ;;
    known) echo "known record (envoy_known_sessions)" ;;
  esac
}

# watch_entry_writes FILE SESSION… starts check 9's watcher of $KV.envoy_sessions.<SESSION>, the
# subject every write of that session's entry in the session bucket is published on, for each
# SESSION, and waits up to a minute for it to subscribe, failing the check with the end of its log
# when it has not. It appends to FILE one JSON line for each message: the epoch milliseconds it
# arrived at, the key, and the operation, the KV-Operation header's DEL or PURGE, else PUT. It
# subscribes over core NATS and answers nothing, so it sees each write as it is sent, as the
# unchanged count counts it, a compare-and-swap the stream refused among them. It reports that it
# has subscribed only once the server has answered a flush behind every subscription, so no write
# after that report is missed.
watch_entry_writes() {
  local out=$1 prefix="\$KV.envoy_sessions." key subjects=()
  shift
  for key in "$@"; do subjects+=("$prefix$key"); done
  : >"$out"
  # The watcher leads a process group of its own, as start_process starts each service (lib/rig.sh):
  # stop_pid stops it with SIGSTOP before it ends it, and a stopped member of this shell's own group
  # has the kernel hang up every member of that group, this script among them, once the group is
  # orphaned, as it is under a supervisor. Its stdin is /dev/null, which monitor mode would
  # otherwise not give it.
  set -m
  # shellcheck disable=SC2016 # the bun program is passed verbatim; ${…} inside it is JavaScript's
  (cd "$root" && ESS_NATS_URL=$nats_url ESS_PREFIX=$prefix ESS_SUBJECTS="${subjects[*]}" \
    ESS_OUT=$out exec bun -e '
    import { appendFileSync } from "node:fs";
    import { connect } from "nats";
    const prefix = process.env.ESS_PREFIX;
    const subjects = process.env.ESS_SUBJECTS.split(" ");
    const nc = await connect({ servers: process.env.ESS_NATS_URL });
    for (const subject of subjects) {
      nc.subscribe(subject, {
        callback: (error, message) => {
          const received = Date.now();
          if (error) {
            console.error(`${subject}: ${error.message}`);
            return;
          }
          const line = {
            received_at_ms: received,
            key: message.subject.slice(prefix.length),
            operation: message.headers?.get("KV-Operation") || "PUT",
          };
          appendFileSync(process.env.ESS_OUT, `${JSON.stringify(line)}\n`);
        },
      });
    }
    await nc.flush();
    console.log(`subscribed ${subjects.join(" ")}`);
    await nc.closed();
  ') </dev/null >>"$evidence/logs/entry-writes.log" 2>&1 &
  entry_writes_pid=$!
  set +m
  record_start "$entry_writes_pid" || true
  wait_until 60 "the watcher of ${subjects[*]} to subscribe" \
    grep -qxF "subscribed ${subjects[*]}" "$evidence/logs/entry-writes.log" ||
    refuse "$reason; its log ends: $(tail -c 300 "$evidence/logs/entry-writes.log" 2>/dev/null)"
}

# stop_entry_writes ends check 9's watcher of the two sessions' entries, if one runs.
stop_entry_writes() {
  stop_pid "$entry_writes_pid"
  entry_writes_pid=
}

# entry_writes_tally WRITES START END DELTA OUT writes to OUT, as JSON, what check 9 judges of the
# watcher's file WRITES (watch_entry_writes): the window, from the read_at_ms of the start read in
# START to that of the end read in END, the moments listener A's registration counts were read at;
# for each session, the PUT lines of its key that arrived inside that window, both bounds included;
# their total; and DELTA, the unchanged count's rise between the two reads, null when either read
# could not count it. A window bound that is not a number, or a file that is not there or that jq
# cannot read, leaves every count null and refuses the check naming it: no line read is no count
# of 0.
entry_writes_tally() {
  local writes=$1 start=$2 end=$3 delta=$4 out=$5 from to sessions='' missing_observation=''
  from=$(jq -r .registrations.read_at_ms "$start" 2>/dev/null) || from=
  to=$(jq -r .registrations.read_at_ms "$end" 2>/dev/null) || to=
  counted "$from" || from=null
  counted "$to" || to=null
  if [ "$from" = null ] || [ "$to" = null ]; then
    missing_observation="the window's bounds, the start read's read_at_ms ($from) and the end read's ($to)"
  elif [ ! -f "$writes" ]; then
    missing_observation="the watcher's file $writes, which is not there"
  elif ! sessions=$(jq -cn --arg omp "$omp_session" --arg claude "$claude_session" \
    --argjson from "$from" --argjson to "$to" '
      [inputs] as $lines
      | [{host: "omp", session_id: $omp}, {host: "claude", session_id: $claude}]
      | map(. as $s | . + {entry_puts: ([$lines[] | select(.key == $s.session_id
          and .operation == "PUT" and .received_at_ms >= $from and .received_at_ms <= $to)] | length)})' \
    "$writes" 2>&1); then
    missing_observation="a count of the watcher's file $writes, which jq could not read: $(head -c 200 <<<"$sessions")"
    sessions=
  fi
  [ -n "$sessions" ] || sessions=$(jq -cn --arg omp "$omp_session" --arg claude "$claude_session" \
    '[{host: "omp", session_id: $omp, entry_puts: null}, {host: "claude", session_id: $claude, entry_puts: null}]')
  jq -n --arg file "$writes" --argjson from "$from" --argjson to "$to" --argjson sessions "$sessions" \
    --argjson delta "$delta" \
    '($sessions | map(.entry_puts)) as $puts
     | {file:$file,window:{from_ms:$from,to_ms:$to},sessions:$sessions,
        entry_puts_total:(if ($puts | map(select(. == null)) | length) > 0 then null else ($puts | add) end),
        unchanged_delta:$delta}' >"$out"
  [ -z "$missing_observation" ] || refuse "the entry-write tally is missing $missing_observation; see $out" || return 1
}

# hold_quiet_window SECONDS is check 9's one wait: a single sleep, under which the script starts,
# stops and changes no session and touches no service. A sleep that ends early or by a signal to it
# alone fails the check, naming how long the window held, and the checks after it still run; a
# signal to this script ends the run through its traps, as it does anywhere else.
hold_quiet_window() {
  local from held status=0
  from=$(date +%s%3N)
  note "holding the quiet window: ${1}s with nothing started, stopped or changed"
  sleep "$1" || status=$?
  held=$((($(date +%s%3N) - from) / 1000))
  [ "$status" -eq 0 ] ||
    refuse "the quiet window's wait was interrupted, status $status, after ${held}s of ${1}s" || return 1
  [ "$held" -ge "$1" ] || refuse "the quiet window's wait ended after ${held}s of ${1}s" || return 1
}

# ---- the run -----------------------------------------------------------------------------------------
for name in "${selected[@]}"; do
  run_check "$name"
done
check=summary
run_end
