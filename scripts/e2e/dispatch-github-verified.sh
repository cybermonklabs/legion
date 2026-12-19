#!/usr/bin/env bash
# Repeats five before-merge checks against local builds of the two commits production serves,
# Dispatch's and the GitHub webhook listener's: c-snippet, c-github-account, c-snippet-events and
# c-snippet-lifetimes (GitHub line snippets, the GitHub account link and the snippet cache) and
# c-sublist-editor (a sublist kept under its item in the Proof editor). An after-merge check runs
# it from a checkout of the main commit that merged it, with the serving commits as its inputs, so
# the code production serves is tested on resources of the run's own: no production database,
# bus, listener or secret.
#
#   bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>
#
# Each commit is named by its 40 lowercase hex characters, and the two may be the same commit. The
# run fetches each from origin into this repository (a clone made with --filter=blob:none is
# enough) and checks it out in a worktree of its own under TMPDIR, so the checkout it runs from
# keeps its files. Two inputs are optional: DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR (by default a
# fresh directory under TMPDIR; a given one must be empty) keeps each step's log, the Playwright
# reports and the summary, and is kept and printed; DISPATCH_GITHUB_VERIFIED_PG_PORT (15091) is
# the loopback port of the PostgreSQL the Go tests run on.
#
# Run it in a container of the CI browser image that .github/workflows/dispatch-browser.yaml pins
# for its shard job (node, PostgreSQL 18 in /usr/lib/postgresql/18/bin, Playwright's Chromium,
# weed, jq and wget), as a user other than root, with go and the Bun that .bun-version pins on
# PATH and the network to reach GitHub and the Go and npm registries. The file store binds 15092
# to 15099 (S3 and its gRPC port, then the master's, the filer's and the volume server's), which
# must be free. Neither PostgreSQL nor `weed server` can serve on a socket the run holds or report
# a port 0 bind, so these ports are fixed, held by no other proof, and checked below the machine's
# ephemeral port range (lib/port-range.sh): a gVisor pod's range is 16000-65535, and a port in it
# can be held by a client socket of the run itself.
#
# Before anything is built, the run prints the driver's own commit (this checkout's HEAD) and
# whether the driver is at a merged commit of main: origin is https://github.com/cybermonklabs/legion,
# HEAD is an ancestor of origin/main after a fetch of it, and this file and lib/run-verdict.sh are
# HEAD's. A run whose driver is not (an unmerged branch, a local edit, a copy from elsewhere) still
# makes every step, then says it is no evidence and exits 3.
#
# Each step runs in the run's own environment: every variable the shell inherited is dropped but
# PATH, the locale (LANG, LANGUAGE and LC_*), TMPDIR, TZ, TERM, the shell's own USER, LOGNAME,
# SHELL, HOSTNAME, PWD, OLDPWD and SHLVL, GOROOT, GOTOOLCHAIN, the Go module proxy settings
# (GOPROXY, GOSUMDB, GONOSUMDB, GOPRIVATE, GONOPROXY and GOINSECURE), the HTTP proxies (http_proxy,
# https_proxy and no_proxy, in either case) and SSL_CERT_FILE and SSL_CERT_DIR; the Go, Bun and
# Playwright caches are named by path, and HOME is a directory of the run's own, so no step reads
# a credential of the caller's. A step's output goes to its log, and the run prints the log's last
# lines, the step's exit and its seconds. A step that fails does not keep the next one from
# running, except the fetch and the Dispatch commit's worktree, which every later step needs. A
# step still running after 30 minutes gets timeout's TERM, to its shell and its process group; the
# run then waits up to 2 minutes until no process of that group runs, KILLs what still does, and
# goes on to the next step with the step's exit at 124. In order:
#
#   fetch, dispatch-tree   the commits, and the Dispatch commit's worktree
#   listener-tree          the listener commit's worktree, when it is another commit
#   toolchain              go, bun (failed unless it is the version the Dispatch commit's
#                          .bun-version pins), node, PostgreSQL, weed and Playwright's browsers
#   install, contracts,    bun install --frozen-lockfile --ignore-scripts, build:dispatch in
#   dashboard              packages/contracts and build:web in packages/dispatch, as CI's jobs
#   verified-binaries      dispatch, dev-oidc-issuer and natsd, cmd/dispatch's test binary as
#                          dispatch-iap-e2e, and fixturebuckets where the commit holds its
#                          command, each built with CGO_ENABLED=0 as
#                          //packages/envoy:dispatch_e2e_binaries and
#                          :dispatch_e2e_verified_github_binaries build them
#   listener               the listener commit's envoy listener, which the cache profile runs,
#                          built with CGO_ENABLED=0 as :dispatch_e2e_verified_github_binaries
#                          builds it, and, where the Dispatch commit's e2e/run-github-listener.sh
#                          provisions the stack's bus, the fixturebuckets beside it: the listener
#                          commit's own, else the Dispatch commit's
#   static-binaries        the ordinary profile's dispatch, dev-oidc-issuer, requestseed, natsd and
#                          broker, each built with CGO_ENABLED=0 as
#                          //packages/envoy:dispatch_e2e_binaries builds them
#   connections            the connection limit each browser stack's PostgreSQL allows
#   postgres               the Go tests' PostgreSQL 18, on a directory and a port of the run's own
#   file-store,            the S3 file store the ordinary profile uploads to, started and waited
#   file-store-ready       for as the shard job does
#   chromium               a launch of Playwright's Chromium
#   go-*                   the supporting Go tests the checks' before-merge results ran, in
#                          packages/envoy
#   <spec>-list, <spec>    each spec alone, listed and then run, under its check's profile
#
# Then the run prints a table of every step (its name, its checks, its exit, the exit it wanted and
# its seconds) and a line for each check, `<check>: PASS, all <n> of its steps met their wanted
# exit` or `<check>: FAIL, <k> of its <n> steps missed: <step> (exit <e>): <reason>; ...`, both
# kept as summary.md. A step's reason is the last line its judge printed (judge, below), or its
# log's last non-empty line where it printed none. The run exits 0 when every step met its wanted
# exit and the driver is at a merged commit of main. It exits 3 when the driver is not, whatever
# its steps did; 1 when a step missed its wanted exit; 2 when it refused to start (an argument, a
# tool, root, a port, the checkout, the evidence directory), before it fetched or built anything;
# 130, 143 or 129 when an INT, a TERM or a HUP ended it, once it has stopped the step it was
# running and torn down. A run with a commit of main that holds none of the change as both inputs,
# the parent of the earliest commit by which a part of the change merged, is c-production's
# negative control: none of the five checks passes, and it exits 1.
# scripts/e2e/docs/dispatch-github-verified.md says what each step runs and why.
set -euo pipefail

# A variable that a step's function reads is named dgv_*; the export further down says why.
here=$(cd "$(dirname "$0")" && pwd -P)
self=$here/$(basename "$0")
dgv_root=$(cd "$here/../.." && pwd -P)
started=$SECONDS
label='dispatch github verified e2e'
usage='bash scripts/e2e/dispatch-github-verified.sh --dispatch-commit <commit> --listener-commit <commit>'

refuse() {
  echo "FAIL prerequisites: $*" >&2
  exit 2
}

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$dgv_root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/port-range.sh
. "$dgv_root/scripts/e2e/lib/port-range.sh"

dispatch_commit=''
listener_commit=''
while [ $# -gt 0 ]; do
  case "$1" in
    --dispatch-commit | --listener-commit)
      [ $# -ge 2 ] || refuse "$1 takes a commit: $usage"
      if [ "$1" = --dispatch-commit ]; then dispatch_commit=$2; else listener_commit=$2; fi
      shift 2
      ;;
    --dispatch-commit=*)
      dispatch_commit=${1#*=}
      shift
      ;;
    --listener-commit=*)
      listener_commit=${1#*=}
      shift
      ;;
    *) refuse "unknown argument '$1': $usage" ;;
  esac
done
[[ "$dispatch_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--dispatch-commit must name the commit production's Dispatch serves by its 40 lowercase hex characters: $usage"
[[ "$listener_commit" =~ ^[0-9a-f]{40}$ ]] ||
  refuse "--listener-commit must name the commit production's GitHub webhook listener serves by its 40 lowercase hex characters: $usage"

# The run's own inputs, read before the environment below is dropped.
dgv_evidence=${DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR:-}
dgv_pg_port=${DISPATCH_GITHUB_VERIFIED_PG_PORT:-15091}
# The file store's ports, in the order its flags name them (file_store_start).
dgv_s3_port=15092
dgv_s3_grpc_port=15093
dgv_master_port=15094
dgv_master_grpc_port=15095
dgv_filer_port=15096
dgv_filer_grpc_port=15097
dgv_volume_port=15098
dgv_volume_grpc_port=15099
dgv_caller_home=$HOME
dgv_pg_bin=/usr/lib/postgresql/18/bin

port_answers() { (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null; }

[ "$(id -u)" -ne 0 ] || refuse "run it as a user other than root: initdb, which this run and the browser harness run, refuses root"
for tool in git go bun node curl wget weed jq timeout localedef sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
for tool in initdb pg_ctl postgres psql; do
  [ -x "$dgv_pg_bin/$tool" ] || refuse "$dgv_pg_bin/$tool is missing: the run needs PostgreSQL 18 there, as the CI browser image installs it"
done
# Every step runs with a HOME of the run's own, where a shim that reads its versions from the
# caller's HOME (mise's, say) finds none.
(cd / && HOME=/nonexistent go version) >/dev/null 2>&1 ||
  refuse "go does not run without the caller's HOME: put the go binary itself on PATH, not a shim"
(cd / && HOME=/nonexistent bun --version) >/dev/null 2>&1 ||
  refuse "bun does not run without the caller's HOME: put the bun binary itself on PATH, not a shim"
if ! [[ "$dgv_pg_port" =~ ^[1-9][0-9]{0,4}$ ]] || [ "$dgv_pg_port" -gt 65535 ]; then
  refuse "DISPATCH_GITHUB_VERIFIED_PG_PORT='$dgv_pg_port' is not a port"
fi
# The ports this run binds: PostgreSQL's, and the file store's eight, which file_store_start passes
# to `weed server` as flags (S3, the master and the filer are the ones the ordinary profile's
# DISPATCH_E2E_FILE_STORE_ENDPOINT and packages/envoy/internal/tests3/one-collection.sh's
# SEAWEED_*_PORT variables name).
dgv_ports=("$dgv_pg_port" "$dgv_s3_port" "$dgv_s3_grpc_port" "$dgv_master_port" "$dgv_master_grpc_port"
  "$dgv_filer_port" "$dgv_filer_grpc_port" "$dgv_volume_port" "$dgv_volume_grpc_port")
[ "$(printf '%s\n' "${dgv_ports[@]}" | sort -u | wc -l)" -eq "${#dgv_ports[@]}" ] ||
  refuse "DISPATCH_GITHUB_VERIFIED_PG_PORT=$dgv_pg_port is one of the file store's ports, 15092-15099"
ports_below_ephemeral_range "dispatch github verified" "${dgv_ports[@]}" ||
  refuse "a port this run binds lies inside the machine's ephemeral port range (above)"
for port in "${dgv_ports[@]}"; do
  if port_answers "$port"; then
    refuse "something already answers on 127.0.0.1:$port, which this run binds"
  fi
done
git -C "$dgv_root" rev-parse --git-dir >/dev/null 2>&1 ||
  refuse "$dgv_root is no git checkout: run the driver from a clone of this repository"
git -C "$dgv_root" remote get-url origin >/dev/null 2>&1 ||
  refuse "the checkout has no remote origin to fetch the commits from"
# The caches each step keeps using under the run's own HOME, read while HOME is still the caller's.
# They hold builds, modules, packages and browsers, never a credential.
go_cache=${GOCACHE:-$(cd / && go env GOCACHE)}
go_module_cache=${GOMODCACHE:-$(cd / && go env GOMODCACHE)}
bun_cache=${BUN_INSTALL_CACHE_DIR:-$dgv_caller_home/.bun/install/cache}
browsers=${PLAYWRIGHT_BROWSERS_PATH:-$dgv_caller_home/.cache/ms-playwright}

if [ -n "$dgv_evidence" ]; then
  mkdir -p "$dgv_evidence" || refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$dgv_evidence cannot be made"
  [ -z "$(ls -A "$dgv_evidence")" ] ||
    refuse "DISPATCH_GITHUB_VERIFIED_EVIDENCE_DIR=$dgv_evidence holds files already: name an empty directory, so the summary is this run's alone"
else
  dgv_evidence=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified-evidence.XXXXXXXX")
fi
dgv_evidence=$(cd "$dgv_evidence" && pwd -P)
mkdir -p "$dgv_evidence/logs" "$dgv_evidence/playwright"
: >"$dgv_evidence/steps.tsv"

# The work directory holds the worktrees, the builds, the Go tests' PostgreSQL and the file
# store's data; the teardown removes it whatever the run did, and the evidence directory stays.
dgv_work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-github-verified.XXXXXXXX")
# The Go tests' PostgreSQL makes its unix socket in a short directory of its own, which the teardown
# removes too: a unix socket path holds at most 107 bytes, and a long TMPDIR puts $dgv_work past it
# (`Unix-domain socket path ".../pg-socket/.s.PGSQL.19091" is too long`).
dgv_pg_socket_dir=$(umask 077 && mktemp -d /tmp/dgv-pg.XXXXXXXX) || {
  rm -rf "$dgv_work"
  refuse "could not create a private PostgreSQL socket directory in /tmp"
}
dispatch_tree=$dgv_work/dispatch-tree
listener_tree=$dgv_work/listener-tree
[ "$listener_commit" != "$dispatch_commit" ] || listener_tree=$dispatch_tree
dgv_verified_dir=$dispatch_tree/packages/envoy/out/dispatch-verified-github
dgv_static_dir=$dispatch_tree/packages/envoy/out/dispatch-e2e-broker
dgv_listener_bin=$dgv_work/listener-bin/listener
dgv_store_dir=$dgv_evidence/file-store
trees=()
step_seconds=1800
stop_seconds=120
dgv_step_log=''
step_pid=''
step_expired=''
last_rc=0
final_status=1
merged='not read'

# repo_git runs git on the checkout the driver runs from, with the caller's HOME (whose git
# configuration says, say, that the checkout is a safe directory) and no prompt for a credential.
repo_git() { HOME=$dgv_caller_home GIT_TERMINAL_PROMPT=0 git -C "$dgv_root" "$@"; }

# group_runs PGID succeeds while a process of the process group PGID still runs. It reads each
# process's /proc/PID/stat whole and past its last `) `, since the command name before it may hold
# both, and the state and the group are the first and third fields after it. A zombie is not
# counted: a member that has ended, which the container's first process has not reaped yet, still
# answers kill -0.
group_runs() {
  local stat_file stat
  local -a fields
  for stat_file in /proc/[0-9]*/stat; do
    stat=''
    { IFS= read -r -d '' stat <"$stat_file"; } 2>/dev/null || :
    [ -n "$stat" ] || continue
    read -r -a fields <<<"${stat##*) }"
    [ "${fields[2]:-}" != "$1" ] || [ "${fields[0]}" = Z ] || return 0
  done
  return 1
}

# wait_group PGID WHO waits until no process of the process group PGID runs, up to stop_seconds,
# then KILLs what still runs and waits up to 5 s more. PGID is the group a step's timeout leads,
# once it has had its TERM: timeout's own at step_seconds (step), or the one stop_step sends
# through timeout. It prints a line on the error output, led by WHO, when it starts to wait and
# when it KILLs. It returns 0, so step, which runs under set -e, goes on.
wait_group() {
  local deadline=$((SECONDS + stop_seconds))
  echo "$2: waiting up to ${stop_seconds}s until no process of the step whose log is $dgv_step_log runs" >&2
  while group_runs "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  if group_runs "$1"; then
    echo "$2: the step whose log is $dgv_step_log still ran ${stop_seconds}s after its TERM, so its process group gets a KILL, which leaves a browser harness's stacks running" >&2
    kill -KILL -- "-$1" 2>/dev/null || :
    deadline=$((SECONDS + 5))
    while group_runs "$1" && [ "$SECONDS" -lt "$deadline" ]; do sleep 1; done
  fi
  return 0
}

# stop_step ends the step that was running when a signal ended the run, with every process of its
# group. It sends one TERM to the step's timeout alone, which passes it to its child, the step's
# bash, and then to its process group, as timeout does at step_seconds: the step's bash gets two
# TERMs and every other process of the group one. Before timeout has made its group, right after
# the step starts, the TERM still ends it. One TERM is what the browser harness answers by stopping
# its stacks, whose processes it starts detached, in sessions of their own: it takes a second
# SIGTERM during that stop as stop now (packages/dispatch/e2e/harness-pool.ts) and leaves them
# running. That is why the Playwright runner must never be timeout's direct child: the step's bash
# runs it from a function of this file (step's `bash -c`), so that bash stands between them.
# timeout waits only for its child, which the TERM ends at once, so stop_step then waits for the
# group (wait_group), up to stop_seconds: longer than the harness's own stop, which its 15 s grace
# for a start in flight, its supervisor's KILL 10 s after its TERM and pg_ctl's stop bound. What
# still runs then gets a KILL, which leaves a browser harness's stacks running. A step that had
# expired (step_expired) has had timeout's TERM already, so stop_step sends none and only waits.
# stop_step runs in the driver's own shell (teardown), where a second Ctrl-C, TERM or HUP runs
# cleanup's ignored: it ends stop_step's wait for timeout at once, or at most one of wait_group's
# sleeps, which then reads the group a second early. Neither ends the stop, since wait_group still
# finds the group while any process of it runs.
stop_step() {
  if [ -z "$step_expired" ]; then
    kill -TERM "$step_pid" 2>/dev/null
    wait "$step_pid" 2>/dev/null
  fi
  wait_group "$step_pid" teardown
  step_pid=''
}

# teardown stops a step that is still running (stop_step), which happens only when a signal ended
# the run, then the file store and the Go tests' PostgreSQL. It removes each worktree and the work
# directory, and only then prunes the worktrees' entries from this repository, so a worktree whose
# remove failed loses its entry once its directory is gone; it says on the error output when the
# work directory is still there. stop_step runs in the driver's own shell, since it waits for the
# step. The rest runs in a subshell that ignores INT, TERM and HUP, which every command it starts
# inherits. A Ctrl-C at the run's terminal reaches the driver's whole process group, and bash runs
# each command it starts, each command substitution and each subshell with the default action for
# a signal it traps (cleanup's ignored), while an ignored signal stays ignored: a second Ctrl-C
# would otherwise end the rm -rf and leave the work directory, or the read of weed.pid and leave
# the file store on its ports. So the driver ignores the three signals itself while it forks the
# subshell, which then starts with them ignored, and a signal in that moment gets no line: a TERM
# or HUP to the group before a trap '' of the subshell's own ran, such as the two a closing
# terminal sends, would end the subshell before its first command. The driver then sets the
# ignored traps again, runs that subshell in the background and waits for it, as step does for a
# step, so that its trap prints at once, and waits again until it has ended.
teardown() {
  local commands
  [ -z "$step_pid" ] || stop_step
  trap '' INT TERM HUP
  (
    if [ -s "$dgv_work/weed.pid" ]; then
      pid=$(cat "$dgv_work/weed.pid")
      kill "$pid" 2>/dev/null
      for _ in 1 2 3 4 5 6 7 8 9 10; do
        kill -0 "$pid" 2>/dev/null || break
        sleep 1
      done
      kill -9 "$pid" 2>/dev/null
    fi
    if [ -f "$dgv_work/pg/postmaster.pid" ]; then
      "$dgv_pg_bin/pg_ctl" -D "$dgv_work/pg" -m fast -w -t 60 stop >/dev/null 2>&1
    fi
    for tree in "${trees[@]}"; do
      [ ! -d "$tree" ] || repo_git worktree remove --force "$tree" >/dev/null 2>&1
    done
    rm -rf "$dgv_work" "$dgv_pg_socket_dir"
    repo_git worktree prune >/dev/null 2>&1
  ) &
  commands=$!
  trap 'ignored INT' INT
  trap 'ignored TERM' TERM
  trap 'ignored HUP' HUP
  while kill -0 "$commands" 2>/dev/null; do wait "$commands"; done
  [ ! -e "$dgv_work" ] || echo "teardown: the work directory $dgv_work is still there: remove it by hand" >&2
}

# ignored SIGNAL is the trap of INT, TERM and HUP once cleanup runs. It says on the error output
# that SIGNAL is ignored, that the teardown's commands ignore it too (teardown), and how long the
# teardown can take: stop_step's stop_seconds and 5 s after its KILL, the file store's 10 s and
# pg_ctl's 60 s, then the work directory's removal.
ignored() {
  echo "teardown: $1 ignored, since the teardown is running, and the commands it runs after the step's stop ignore it too: it takes up to $((stop_seconds + 75))s to stop the step, the file store and the Go tests' PostgreSQL, then removes the work directory; a KILL ends the driver at once and can leave them running" >&2
}

# cleanup is the trap of EXIT, INT, TERM and HUP: the teardown, then the run's last line through
# lib/run-verdict.sh, which exits with rc: the script's own status for EXIT, 128 plus the signal's
# number for INT, TERM and HUP. The run waits on each step in the background (step), so a signal's
# trap runs at once rather than once the step is over, and the run never goes on to its next step.
# cleanup clears the EXIT trap alone and makes INT, TERM and HUP print that they are ignored
# (ignored) until the driver exits: ended by its default action, a second Ctrl-C, TERM or HUP
# during stop_step's wait would skip the rest of the teardown, leaving the file store and the Go
# tests' PostgreSQL running, so that the next run finds their ports taken and refuses to start,
# and would print no last line. The commands teardown runs after stop_step ignore them too
# (teardown). A KILL to the driver is what ends it at once.
cleanup() {
  local rc=$1
  trap - EXIT
  trap 'ignored INT' INT
  trap 'ignored TERM' TERM
  trap 'ignored HUP' HUP
  set +e
  teardown
  run_verdict "$rc" \
    "$label: PASS in $((SECONDS - started))s (evidence: $dgv_evidence)" \
    "$label: FAIL after $((SECONDS - started))s (evidence: $dgv_evidence)"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM
trap 'cleanup 129' HUP

# The run's own environment, which every step inherits.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    PATH | TMPDIR | LANG | LANGUAGE | LC_* | TZ | TERM | USER | LOGNAME | SHELL | HOSTNAME | PWD | OLDPWD | SHLVL) ;;
    GOROOT | GOTOOLCHAIN | GOPROXY | GOSUMDB | GONOSUMDB | GOPRIVATE | GONOPROXY | GOINSECURE) ;;
    http_proxy | https_proxy | no_proxy | HTTP_PROXY | HTTPS_PROXY | NO_PROXY | SSL_CERT_FILE | SSL_CERT_DIR) ;;
    *) unset "$name" 2>/dev/null || true ;;
  esac
done
export HOME=$dgv_work/home GOCACHE=$go_cache GOMODCACHE=$go_module_cache
export BUN_INSTALL_CACHE_DIR=$bun_cache PLAYWRIGHT_BROWSERS_PATH=$browsers
mkdir -p "$HOME"

# step NAME CHECKS DIR CMD... runs CMD in DIR, a command or a function of this file, in a shell of
# its own (unexported, below) under `timeout`. Its output goes to $dgv_evidence/logs/NAME.log,
# which the step's own judge reads as dgv_step_log. The step runs in the background and step waits
# for it: timeout leads a process group of its own, which a Ctrl-C at the run's terminal never
# reaches, and a trapped signal interrupts that wait at once, where it would wait for a step in the
# foreground to end. At step_seconds timeout sends a TERM to the step's shell and then to its
# group, as it passes on stop_step's, so that shell gets two and every other process one, and exits
# 124 once that shell has ended, which is at once, while the rest of the group may still be
# stopping, or never stop if it ignores TERM; a -k of timeout's would never fire, since timeout
# has exited by then. So on exit 124 step waits for the group (wait_group) with no TERM of its
# own, and marks the step expired meanwhile, so that a signal's stop_step sends none either: the
# next step, or the teardown, starts only once nothing of this step's group runs, or 5 s after
# wait_group's KILL, which leaves a browser harness's stacks running. No other exit makes step
# wait, since the file store's weed, which file_store_start leaves running, stays in its step's
# group. step prints the log's last lines, the exit and the seconds, appends the summary's row
# with the wanted exit 0 and the step's reason (the last line its judge printed, else its log's
# last non-empty line, else that its log holds no line), and sets last_rc; it returns 0, so the
# run goes on to its next step.
step() {
  local name=$1 checks=$2 dir=$3
  shift 3
  local from=$SECONDS seconds reason=''
  dgv_step_log=$dgv_evidence/logs/$name.log
  last_rc=0
  rm -f "$dgv_work/judge"
  echo "== $name ($checks)"
  echo "   in $dir: $*"
  (cd "$dir" && exec timeout "$step_seconds" bash -c 'unexported "$@"' _ "$@") \
    >"$dgv_step_log" 2>&1 </dev/null &
  step_pid=$!
  wait "$step_pid" || last_rc=$?
  if [ "$last_rc" -eq 124 ]; then
    step_expired=1
    wait_group "$step_pid" "$name expired at ${step_seconds}s"
    step_expired=''
  fi
  step_pid=''
  tail -n 15 "$dgv_step_log" | cut -c1-400 | sed 's/^/   | /'
  seconds=$((SECONDS - from))
  [ ! -s "$dgv_work/judge" ] || reason=$(tail -n 1 "$dgv_work/judge")
  [ -n "$reason" ] || reason=$(awk 'NF { line = $0 } END { print line }' "$dgv_step_log")
  [ -n "$reason" ] || reason='its log holds no line'
  reason=${reason//[$'\t\r']/ }
  printf '%s\t%s\t%s\t0\t%s\t%s\n' "$name" "$checks" "$last_rc" "$seconds" "${reason:0:400}" \
    >>"$dgv_evidence/steps.tsv"
  if [ "$last_rc" -eq 0 ]; then
    echo "ok $name (${seconds}s)"
  else
    echo "FAIL $name: exit $last_rc, wanted 0 (${seconds}s); its log is $dgv_step_log"
  fi
}

# report prints the summary table and a line for each check, keeps both as summary.md, and sets
# final_status: 3 when the driver is not at a merged commit of main, else 1 when a step missed its
# wanted exit, else 0. A check's steps are the rows of steps.tsv whose checks name it, and each
# that missed its wanted exit is named with its exit and its reason, the row's sixth column.
report() {
  local missed
  {
    echo "| Step | Checks | Exit | Wanted exit | Seconds |"
    echo "| --- | --- | ---: | ---: | ---: |"
    awk -F'\t' '{ printf "| %s | %s | %s | %s | %s |\n", $1, $2, $3, $4, $5 }' "$dgv_evidence/steps.tsv"
    echo
    awk -F'\t' -v every="$every" '
      BEGIN { n = split(every, order, /, */) }
      {
        k = split($2, own, /, */)
        for (i = 1; i <= k; i++) {
          steps[own[i]]++
          if ($3 != $4) {
            if (missed[own[i]]++) why[own[i]] = why[own[i]] "; "
            why[own[i]] = why[own[i]] $1 " (exit " $3 "): " $6
          }
        }
      }
      END {
        for (i = 1; i <= n; i++) {
          check = order[i]
          if (missed[check]) {
            printf "%s: FAIL, %d of its %d steps missed: %s\n", check, missed[check], steps[check], why[check]
          } else {
            printf "%s: PASS, all %d of its steps met their wanted exit\n", check, steps[check]
          }
        }
      }' "$dgv_evidence/steps.tsv"
  } >"$dgv_evidence/summary.md"
  echo "== summary"
  cat "$dgv_evidence/summary.md"
  missed=$(awk -F'\t' '$3 != $4 { n++ } END { print n + 0 }' "$dgv_evidence/steps.tsv")
  echo "steps that missed their wanted exit: $missed of $(wc -l <"$dgv_evidence/steps.tsv")"
  echo "Dispatch commit $dispatch_commit, listener commit $listener_commit"
  if [ "$merged" != yes ]; then
    echo "this run is no evidence: the driver is not at a merged commit of main ($merged)"
    final_status=3
  elif [ "$missed" -ne 0 ]; then
    final_status=1
  else
    final_status=0
  fi
}

# need runs a step that every later step needs, the fetch or the Dispatch commit's worktree, the
# only two steps that end the run: when it misses, the run reports and ends there.
need() {
  step "$@"
  [ "$last_rc" -ne 0 ] || return 0
  echo "every later step needs what $1 makes, so none of them ran: only fetch and dispatch-tree end the run when they fail"
  report
  exit "$final_status"
}

# read_provenance prints the driver's commit and each fact the merged-commit rule reads, and sets
# merged to yes or to the reason the driver is not at a merged commit of main.
read_provenance() {
  local head main pair path file blob own
  merged=yes
  head=$(repo_git rev-parse --verify -q 'HEAD^{commit}') || head=''
  echo "driver commit: ${head:-none} (HEAD of $dgv_root)"
  [ -n "$head" ] || merged="the checkout's HEAD names no commit"
  # The URL is not printed: a clone's URL can carry a token.
  case "$(repo_git remote get-url origin)" in
    https://github.com/cybermonklabs/legion | https://github.com/cybermonklabs/legion.git)
      echo "origin: https://github.com/cybermonklabs/legion"
      ;;
    *)
      echo "origin: not https://github.com/cybermonklabs/legion"
      [ "$merged" != yes ] || merged="origin is not https://github.com/cybermonklabs/legion, so its main is not this repository's"
      ;;
  esac
  main=''
  if repo_git fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main; then
    main=$(repo_git rev-parse --verify -q refs/remotes/origin/main) || main=''
  fi
  echo "origin/main: ${main:-not read}"
  if [ -z "$main" ]; then
    [ "$merged" != yes ] || merged="origin's main could not be fetched"
  elif [ -n "$head" ] && repo_git merge-base --is-ancestor "$head" "$main"; then
    echo "the driver commit is an ancestor of origin/main: yes"
  else
    echo "the driver commit is an ancestor of origin/main: no"
    [ "$merged" != yes ] || merged="the driver commit is not an ancestor of origin/main"
  fi
  for pair in "scripts/e2e/dispatch-github-verified.sh=$self" "scripts/e2e/lib/run-verdict.sh=$dgv_root/scripts/e2e/lib/run-verdict.sh"; do
    path=${pair%%=*}
    file=${pair#*=}
    blob=$(repo_git rev-parse --verify -q "${head:-HEAD}:$path") || blob=''
    own=$(repo_git hash-object --path="$path" -- "$file")
    if [ -n "$blob" ] && [ "$blob" = "$own" ]; then
      echo "$file: the driver commit's $path"
    else
      echo "$file: not the driver commit's $path"
      [ "$merged" != yes ] || merged="$file is not the driver commit's $path"
    fi
  done
  if [ "$merged" = yes ]; then
    echo "the driver is at a merged commit of main: yes"
  else
    echo "the driver is at a merged commit of main: no, $merged; the run makes every step and then exits 3"
  fi
}

# The functions below are what the steps run, each in a shell of its own (step's `bash -c`), so
# each sets its own options and reads only the dgv_ variables exported further down.

# unexported CMD... is each step's shell: it stops exporting the dgv_ variables and every function
# the shell took from its environment, then runs CMD. A function of this file still reads them in
# this shell, and no process the step starts inherits any of them: the scripts the browser harness
# starts assign names of their own and then unset every exported variable
# (packages/dispatch/e2e/run-github-listener.sh assigns listener_bin and sweeps `compgen -e`), so
# a variable of the run's under a name such a script assigns would leave that script's own
# variable exported, and its sweep would unset it under it.
unexported() {
  local -a names
  mapfile -t names < <(compgen -e dgv_)
  [ "${#names[@]}" -eq 0 ] || export -n "${names[@]}"
  mapfile -t names < <(compgen -A function)
  export -fn "${names[@]}"
  "$@"
}

# judge LINE prints LINE, a step's verdict on what it ran, and keeps it in the work directory's
# judge file, whose last line step gives as the step's reason. A step whose function prints no
# such line is given its log's last non-empty line instead.
judge() {
  echo "$1"
  echo "$1" >>"$dgv_work/judge"
}

fetch_commits() {
  set -euo pipefail
  local commit
  repo_git fetch --no-tags origin "$@"
  for commit in "$@"; do
    echo "$commit: $(repo_git log -1 --format='tree %T, parents %P, committed %cI' "$commit")"
  done
}

# add_tree DIR COMMIT checks COMMIT out in a detached worktree at DIR.
add_tree() {
  set -euo pipefail
  local checked_out
  repo_git worktree add --detach "$1" "$2"
  checked_out=$(git -C "$1" rev-parse HEAD)
  if [ "$checked_out" != "$2" ]; then
    judge "$1 holds $checked_out, not $2"
    return 1
  fi
  git -C "$1" log -1 --format='%H tree %T parents %P'
}

toolchain() {
  set -uo pipefail
  local status=0 go_version bun_version node_version pin weed_version
  go_version=$(cd packages/envoy && go version) || {
    judge "go version failed in packages/envoy"
    status=1
  }
  echo "go in packages/envoy: $go_version"
  bun_version=$(bun --version) || {
    judge "bun --version failed"
    status=1
  }
  echo "bun: $bun_version"
  if [ -f .bun-version ]; then
    pin=$(tr -d '[:space:]' <.bun-version)
    if [ "$bun_version" != "$pin" ]; then
      judge "bun $bun_version is not the $pin this commit's .bun-version pins, which CI installs and runs"
      status=1
    fi
  fi
  node_version=$(node --version) || {
    judge "node --version failed"
    status=1
  }
  echo "node: $node_version"
  "$dgv_pg_bin/postgres" --version || {
    judge "$dgv_pg_bin/postgres --version failed"
    status=1
  }
  weed_version=$(weed version 2>&1) || {
    judge "weed version failed"
    status=1
  }
  echo "weed: ${weed_version%%$'\n'*}"
  echo "Playwright's browsers: $PLAYWRIGHT_BROWSERS_PATH"
  return "$status"
}

# dashboard builds the commit's web app, `bun run build:web`, the build CI makes as
# //packages/dispatch:web_dist.
dashboard() {
  set -euo pipefail
  bun run build:web
  ls -l web/dist/THIRD_PARTY_NOTICES.txt
}

# static_build OUT PACKAGE... builds each package with CGO_ENABLED=0 and without the symbol table
# and the DWARF information, as //packages/envoy:dispatch_e2e_binaries builds them, to OUT: a
# directory, with its trailing slash, where each binary takes its package's name, or one file.
static_build() {
  CGO_ENABLED=0 go build -ldflags='-s -w' -o "$1" "${@:2}"
}

# verified_binaries builds, from packages/envoy, the binaries of the verified GitHub rows with
# CGO_ENABLED=0, as //packages/envoy:dispatch_e2e_binaries and
# :dispatch_e2e_verified_github_binaries build them: dispatch, dev-oidc-issuer and natsd,
# cmd/dispatch's test binary as dispatch-iap-e2e (its test-only entry is the signed-IAP server),
# and fixturebuckets. A commit without ./internal/testnats/cmd/fixturebuckets predates
# e2e/run-github-listener.sh's provisioning of the stack's bus, so none is built there.
verified_binaries() {
  set -euo pipefail
  mkdir -p "$dgv_verified_dir"
  static_build "$dgv_verified_dir/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/testnats/cmd/natsd
  CGO_ENABLED=0 go test -c -ldflags='-s -w' -o "$dgv_verified_dir/dispatch-iap-e2e" ./cmd/dispatch
  if [ -d ./internal/testnats/cmd/fixturebuckets ]; then
    static_build "$dgv_verified_dir/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  else
    echo "this commit holds no ./internal/testnats/cmd/fixturebuckets: none is built"
  fi
  (cd "$dgv_verified_dir" && sha256sum ./*)
}

# listener_build DISPATCH_TREE DISPATCH_COMMIT builds, from the listener commit's packages/envoy, the
# listener the cache profile runs (DISPATCH_E2E_LISTENER_BIN), with CGO_ENABLED=0 as
# :dispatch_e2e_verified_github_binaries builds it. Where the Dispatch commit's
# e2e/run-github-listener.sh provisions the stack's bus, it puts the fixturebuckets that script runs
# beside the listener: built from the listener commit where that commit holds the command, else
# copied from the Dispatch commit's verified binaries (a listener of such a commit creates the
# buckets it copies itself), and refused by name where neither holds one. Where that script
# provisions nothing, no fixturebuckets is placed.
listener_build() {
  set -euo pipefail
  local dispatch_tree=$1 dispatch_commit=$2 dir=${dgv_listener_bin%/*}
  mkdir -p "$dir"
  static_build "$dgv_listener_bin" ./cmd/listener
  sha256sum "$dgv_listener_bin"
  if ! grep -qs fixturebuckets "$dispatch_tree/packages/dispatch/e2e/run-github-listener.sh"; then
    echo "the Dispatch commit's e2e/run-github-listener.sh provisions no bus: no fixturebuckets is placed"
    return 0
  fi
  if [ -d ./internal/testnats/cmd/fixturebuckets ]; then
    static_build "$dir/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
    echo "fixturebuckets: built from the listener commit"
  elif [ -x "$dgv_verified_dir/fixturebuckets" ]; then
    cp "$dgv_verified_dir/fixturebuckets" "$dir/fixturebuckets"
    echo "fixturebuckets: copied from the verified binaries of the Dispatch commit $dispatch_commit, since the listener commit holds no ./internal/testnats/cmd/fixturebuckets"
  else
    judge "the Dispatch commit's e2e/run-github-listener.sh provisions the bus with fixturebuckets, but neither the listener commit holds ./internal/testnats/cmd/fixturebuckets nor the verified-binaries step built one"
    return 1
  fi
  sha256sum "$dir/fixturebuckets"
}

# static_binaries builds the programs the ordinary profile runs with CGO_ENABLED=0, as
# //packages/envoy:dispatch_e2e_binaries builds them, into packages/envoy/out/dispatch-e2e-broker:
# a commit's e2e/run-broker.sh may serve its broker from that directory alone.
static_binaries() {
  set -euo pipefail
  mkdir -p "$dgv_static_dir"
  static_build "$dgv_static_dir/" ./cmd/dispatch ./cmd/dev-oidc-issuer ./internal/cipher/ciphertest/requestseed ./internal/testnats/cmd/natsd
  static_build "$dgv_static_dir/broker" ./cmd/cipherd
  (cd "$dgv_static_dir" && sha256sum ./*)
}

# read_connections reads the connections each stack's PostgreSQL must allow, as
# .github/scripts/dispatch-browser-built-inputs.sh reads them from the `connections` program, and
# hands them to the harness as DISPATCH_E2E_PG_CONNECTIONS.
read_connections() {
  set -euo pipefail
  local connections
  connections=$(go run ./internal/dispatch/store/cmd/connections)
  [[ "$connections" =~ ^[1-9][0-9]*$ ]] || {
    judge "go run ./internal/dispatch/store/cmd/connections printed '$connections', not a positive whole number"
    return 1
  }
  echo "$connections" >"$dgv_work/connections"
  echo "connections=$connections"
}

# postgres_start starts the Go tests' PostgreSQL 18 on the run's own directory and port, from the
# Dispatch commit's worktree. The image holds no en_US.utf8 locale, and
# TestTheMigrationRefusesADatabaseItCannotRead creates databases in it, as production's database
# uses it; so the run compiles that locale with localedef into its own directory, which LOCPATH
# names to the server beside the image's own C.utf8, and then creates and drops a database in it.
# The server's settings are the words after `postgres` in what the commit's
# .github/scripts/postgres-service-settings.sh --command prints, the file every CI PostgreSQL
# service's command line is held to; a commit without that file gets the five settings it holds at
# main 8d2eb382.
postgres_start() {
  set -euo pipefail
  local script=.github/scripts/postgres-service-settings.sh settings
  local shape='^postgres( -c [A-Za-z_][A-Za-z0-9_.]*=[^[:space:]]+)+$'
  if [ -f "$script" ]; then
    settings=$(bash "$script" --command)
    if ! [[ "$settings" =~ $shape ]]; then
      judge "$script --command printed '$settings', not postgres and its -c <name>=<value> settings"
      return 1
    fi
    settings=${settings#postgres }
    echo "the server's settings, from this commit's $script --command: $settings"
  else
    settings='-c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1030 -c max_prepared_transactions=10'
    echo "this commit holds no $script: the server's settings are the five that file holds at main 8d2eb382: $settings"
  fi
  mkdir -p "$dgv_work/locale"
  localedef -i en_US -f UTF-8 "$dgv_work/locale/en_US.utf8" || [ -f "$dgv_work/locale/en_US.utf8/LC_COLLATE" ]
  export LOCPATH="$dgv_work/locale:/usr/lib/locale"
  "$dgv_pg_bin/initdb" -D "$dgv_work/pg" -U postgres --auth=trust -E UTF8
  "$dgv_pg_bin/pg_ctl" -D "$dgv_work/pg" -l "$dgv_evidence/logs/postgres-server.log" -w -t 60 start \
    -o "-c listen_addresses=127.0.0.1 -c port=$dgv_pg_port -c unix_socket_directories='$dgv_pg_socket_dir' $settings"
  "$dgv_pg_bin/psql" -X -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$dgv_pg_port" -U postgres -d postgres -At \
    -c 'select version()' \
    -c "create database locale_probe encoding 'UTF8' locale 'en_US.utf8' template template0" \
    -c 'drop database locale_probe'
  echo "the Go tests' DISPATCH_TEST_DATABASE_URL: postgres://postgres@127.0.0.1:$dgv_pg_port/postgres?sslmode=disable"
}

# file_store_start starts the S3 file store with the shard job's command on this run's eight ports
# (a store left to `weed server`'s defaults binds 18333, 9333, 8888, 8080 and their gRPC ports at
# +10000, all inside a gVisor pod's ephemeral range), its log where
# .github/scripts/dispatch-browser-wait-for-store.sh reads it ($RUNNER_TEMP/weed.log).
file_store_start() {
  set -euo pipefail
  mkdir -p "$dgv_work/weed" "$dgv_store_dir"
  nohup weed server -s3 -dir="$dgv_work/weed" -ip=127.0.0.1 \
    -s3.port="$dgv_s3_port" -s3.port.grpc="$dgv_s3_grpc_port" \
    -master.port="$dgv_master_port" -master.port.grpc="$dgv_master_grpc_port" \
    -filer.port="$dgv_filer_port" -filer.port.grpc="$dgv_filer_grpc_port" \
    -volume.port="$dgv_volume_port" -volume.port.grpc="$dgv_volume_grpc_port" \
    -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
    -master.raftHashicorp -master.raftBootstrap >"$dgv_store_dir/weed.log" 2>&1 </dev/null &
  echo "$!" >"$dgv_work/weed.pid"
  echo "weed server pid $!, its log $dgv_store_dir/weed.log"
}

# file_store_ready runs, from the driver's checkout, the shard job's readiness for the store
# file_store_start started, as dispatch-browser-shard-suite.sh calls it: under bash, the store's pid
# as its one argument, the checkout as GITHUB_WORKSPACE (it sources scripts/e2e/lib/process-tree.sh
# from there), the store's endpoint and bucket, and the master and filer ports
# packages/envoy/internal/tests3/one-collection.sh reaches. Since #9454 the script takes these, and
# a call under sh with none of them fails at once. The driver's own copy is the one that matches its
# own store, whatever the Dispatch commit's copy expects.
file_store_ready() {
  set -euo pipefail
  local pid
  pid=$(cat "$dgv_work/weed.pid")
  env RUNNER_TEMP="$dgv_store_dir" GITHUB_WORKSPACE="$dgv_root" \
    DISPATCH_E2E_FILE_STORE_ENDPOINT="http://127.0.0.1:$dgv_s3_port" \
    DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files \
    SEAWEED_MASTER_PORT="$dgv_master_port" SEAWEED_MASTER_GRPC_PORT="$dgv_master_grpc_port" \
    SEAWEED_FILER_PORT="$dgv_filer_port" SEAWEED_FILER_GRPC_PORT="$dgv_filer_grpc_port" \
    bash .github/scripts/dispatch-browser-wait-for-store.sh "$pid"
}

chromium_launch() {
  bun -e 'import("@playwright/test").then(({ chromium }) => chromium.launch()).then(async (b) => { console.log("chromium", b.version()); await b.close(); })'
}

# go_tests GO-TEST-ARGUMENT... runs go test on the run's PostgreSQL, then reads its own log:
# go test exits 0 for a -run that matches no test, so the step also needs a top-level PASS line,
# no FAIL line, no package that ran no test, whether it had no test to run or no test file, and no
# package go test could not build or set up, which it prints as `FAIL <package> [build failed]` or
# `[setup failed]` (a package directory that does not exist is one). A skipped test is printed and
# allowed: a package run whole has the opt-in tests that skip without their own setting. Its judge
# line, which awk keeps in the judge file as judge does, is the step's reason, one line: the
# counts, then, where there are any, the packages not built or set up, the packages that ran no
# test and the skipped tests, in that order, since a reason is cut at 400 characters and a skipped
# test fails nothing.
go_tests() {
  set -uo pipefail
  local status=0
  DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:$dgv_pg_port/postgres?sslmode=disable" go test "$@" || status=$?
  awk -v judge="$dgv_work/judge" '
    /^--- PASS: / { passed++ }
    /^--- FAIL: / { failed++ }
    /^--- SKIP: / { skipped++; names = names " " $3 }
    /^[ \t]+--- PASS: / { sub_passed++ }
    /^[ \t]+--- FAIL: / { sub_failed++ }
    /^[ \t]+--- SKIP: / { sub_skipped++ }
    /\[no tests to run\]|\[no test files\]/ { empty = empty " " $2 }
    /^FAIL[ \t]+[^ \t]+[ \t]+\[(build|setup) failed\]/ { broken = broken " " $2 }
    END {
      line = sprintf("go tests: top level %d passed, %d failed, %d skipped; subtests %d passed, %d failed, %d skipped", passed, failed, skipped, sub_passed, sub_failed, sub_skipped)
      if (broken != "") line = line "; not built or set up:" broken
      if (empty != "") line = line "; no test ran in" empty
      if (skipped) line = line "; skipped:" names
      print line
      print line >>judge
      exit !(passed > 0 && failed == 0 && sub_failed == 0 && empty == "" && broken == "")
    }
  ' "$dgv_step_log" || [ "$status" -ne 0 ] || status=1
  return "$status"
}

# profile_env PROFILE prints, one assignment a line, the harness's environment for a profile:
# verified, the two-process OIDC profile with the verified binaries; cache, the same
# with DISPATCH_E2E_GITHUB_EVENTS=1, whose stack starts the listener; ordinary, the shard job's
# profile with the static binaries and the file store.
profile_env() {
  echo "DISPATCH_E2E_PG_BIN=$dgv_pg_bin"
  if [ -s "$dgv_work/connections" ]; then
    echo "DISPATCH_E2E_PG_CONNECTIONS=$(cat "$dgv_work/connections")"
  fi
  case "$1" in
    verified | cache)
      echo DISPATCH_E2E_PROCESSES=2
      echo DISPATCH_E2E_SIGNIN=oidc
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$dgv_verified_dir"
      echo "DISPATCH_E2E_SERVER_BIN=$dgv_verified_dir/dispatch"
      echo "DISPATCH_E2E_IAP_SERVER_BIN=$dgv_verified_dir/dispatch-iap-e2e"
      echo "DISPATCH_E2E_ISSUER_BIN=$dgv_verified_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_LISTENER_BIN=$dgv_listener_bin"
      if [ "$1" = cache ]; then echo DISPATCH_E2E_GITHUB_EVENTS=1; fi
      ;;
    ordinary)
      echo "DISPATCH_E2E_SERVER_BIN=$dgv_static_dir/dispatch"
      echo "DISPATCH_E2E_ISSUER_BIN=$dgv_static_dir/dev-oidc-issuer"
      echo "DISPATCH_E2E_BROKER_BIN_DIR=$dgv_static_dir"
      echo "DISPATCH_E2E_FILE_STORE_ENDPOINT=http://127.0.0.1:$dgv_s3_port"
      echo DISPATCH_E2E_FILE_STORE_BUCKET=dispatch-e2e-files
      ;;
  esac
}

# playwright_test PROFILE SPEC ARGUMENT... runs Playwright's test command on SPEC alone under
# PROFILE, from packages/dispatch, with the selection pw_list and pw_run share: the config, the
# chromium project, one worker and no retry. pw_list adds --list, and pw_run its reporters and
# --output, so both select the same rows, which pw_run's pass rule counts against each other.
# Playwright's CLI runs under node and not bunx: bunx forwards each TERM it gets to its child, and
# a teardown's TERM reaches it from timeout and through the step's group, so the runner would get
# several, and the browser harness takes a second SIGTERM during its stop as stop now. Where node
# finds no @playwright/test here, it says so and returns 127, as a shell does for a command it
# does not find.
playwright_test() {
  local cli
  local -a assignments
  cli=$(node -p 'require.resolve("@playwright/test/cli")') || {
    judge "node finds no @playwright/test/cli from packages/dispatch, which the install step installs"
    return 127
  }
  mapfile -t assignments < <(profile_env "$1")
  printf 'environment: %s\n' "${assignments[@]}"
  echo "Playwright's CLI: $cli"
  env "${assignments[@]}" node "$cli" test --config e2e/playwright.config.ts --project=chromium \
    --workers=1 --retries=0 "${@:3}" "$2"
}

# pw_list NAME PROFILE SPEC lists SPEC's rows under PROFILE and keeps their count for pw_run in
# playwright/NAME.listed; a list that selects no row fails.
pw_list() {
  set -uo pipefail
  local status=0 listed
  playwright_test "$2" "$3" --list || status=$?
  listed=$(sed -nE 's/^Total: ([0-9]+) tests? in .*/\1/p' "$dgv_step_log" | tail -n 1)
  echo "${listed:-0}" >"$dgv_evidence/playwright/$1.listed"
  [ "$status" -eq 0 ] || return "$status"
  if [ "${listed:-0}" -eq 0 ]; then
    judge "the list selects no row of $3 under the $2 profile"
    return 1
  fi
  judge "listed $listed rows"
}

# pw_run NAME PROFILE SPEC runs SPEC's rows under PROFILE, with its JSON report and its traces in
# the evidence directory. Every row pw_list counted must pass: a skipped, flaky or failed row, or a
# count that differs from the list's, fails the step.
pw_run() {
  set -uo pipefail
  local status=0 listed rows report="$dgv_evidence/playwright/$1.json"
  listed=$(cat "$dgv_evidence/playwright/$1.listed" 2>/dev/null) || listed=0
  PLAYWRIGHT_JSON_OUTPUT_NAME=$report playwright_test "$2" "$3" --reporter=list,json \
    --output "$dgv_evidence/playwright/$1" || status=$?
  [ "$status" -ne 127 ] || return "$status"
  if [ ! -s "$report" ]; then
    judge "Playwright wrote no JSON report to $report"
    return 1
  fi
  jq -r '.suites[]? | recurse(.suites[]?) | .specs[]? | .title as $title | .tests[]? |
    "row \(.status) (\(.results[-1].status // "not run")): \($title)"' "$report"
  rows=$(jq -r --argjson listed "${listed:-0}" '.stats |
    "rows: \(.expected) expected, \(.unexpected) unexpected, \(.flaky) flaky, \(.skipped) skipped; \($listed) listed"' "$report")
  judge "$rows"
  jq -e --argjson listed "${listed:-0}" '.stats |
    $listed > 0 and .expected == $listed and .unexpected == 0 and .flaky == 0 and .skipped == 0' \
    "$report" >/dev/null || [ "$status" -ne 0 ] || status=1
  return "$status"
}

# A step's function reads these from the environment of its own shell (step's `bash -c`), so they
# are exported, and only they: each is named dgv_ (dispatch-github-verified), a prefix no script
# under packages/dispatch/e2e or packages/envoy uses, and unexported keeps all of them, and these
# functions, from every process a step starts. The worktrees' paths reach a step as its directory
# or its arguments.
export dgv_root dgv_caller_home dgv_evidence dgv_work dgv_pg_bin dgv_pg_port dgv_verified_dir
export dgv_static_dir dgv_listener_bin dgv_store_dir dgv_step_log dgv_pg_socket_dir
export dgv_s3_port dgv_s3_grpc_port dgv_master_port dgv_master_grpc_port dgv_filer_port
export dgv_filer_grpc_port dgv_volume_port dgv_volume_grpc_port
export -f unexported judge repo_git fetch_commits add_tree toolchain dashboard static_build
export -f verified_binaries listener_build static_binaries read_connections postgres_start
export -f file_store_start file_store_ready chromium_launch go_tests profile_env playwright_test
export -f pw_list pw_run

echo "== driver"
read_provenance >"$dgv_evidence/provenance.txt"
sed 's/^/   /' "$dgv_evidence/provenance.txt"
echo "   evidence: $dgv_evidence"

every='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes, c-sublist-editor'
verified='c-snippet, c-github-account, c-snippet-events, c-snippet-lifetimes'
cache='c-snippet, c-snippet-events, c-snippet-lifetimes'
ordinary='c-snippet, c-sublist-editor'
envoy=$dispatch_tree/packages/envoy
web=$dispatch_tree/packages/dispatch

# spec NAME PROFILE CHECKS SPEC lists SPEC under PROFILE and then runs it, from packages/dispatch.
spec() {
  step "$1-list" "$3" "$web" pw_list "$1" "$2" "$4"
  step "$1" "$3" "$web" pw_run "$1" "$2" "$4"
}

if [ "$listener_tree" = "$dispatch_tree" ]; then
  need fetch "$every" "$dgv_root" fetch_commits "$dispatch_commit"
else
  need fetch "$every" "$dgv_root" fetch_commits "$dispatch_commit" "$listener_commit"
fi
trees+=("$dispatch_tree")
need dispatch-tree "$every" "$dgv_work" add_tree "$dispatch_tree" "$dispatch_commit"
# Only the listener's build needs the listener commit's worktree, and the steps that run the
# listener fail on their own without it, so it is a step and not a need.
if [ "$listener_tree" != "$dispatch_tree" ]; then
  trees+=("$listener_tree")
  step listener-tree "$cache" "$dgv_work" add_tree "$listener_tree" "$listener_commit"
fi

step toolchain "$every" "$dispatch_tree" toolchain
step install "$every" "$dispatch_tree" bun install --frozen-lockfile --ignore-scripts
step contracts "$every" "$dispatch_tree/packages/contracts" bun run build:dispatch
step dashboard "$every" "$web" dashboard
step verified-binaries "$verified" "$envoy" verified_binaries
step listener "$cache" "$listener_tree/packages/envoy" listener_build "$dispatch_tree" "$dispatch_commit"
step static-binaries "$ordinary" "$envoy" static_binaries
step connections "$every" "$envoy" read_connections
step postgres 'c-snippet, c-github-account, c-snippet-lifetimes' "$dispatch_tree" postgres_start
step file-store "$ordinary" "$dgv_work" file_store_start
step file-store-ready "$ordinary" "$dgv_root" file_store_ready
step chromium "$every" "$web" chromium_launch

# The checks' words name their specs and the profiles they run under, and no Go test: these
# selections are the supporting Go tests that the checks' before-merge results ran at the change's
# head. go-store's Migration also matches TestTheMigrationRefusesADatabaseItCannotRead, which
# go-store-locale runs on the same server, so go-store skips it.
step go-store 'c-snippet, c-github-account' "$envoy" go_tests -count=1 -v -timeout 300s \
  -run 'GitHub|Refresh|Link|Migration|^TestEveryCheckConstraintHasAKind$|^TestEveryEnumerationCheckMatchesItsGoSet$|^TestEveryPredicateCheckAgreesWithItsGoCode$' \
  -skip '^TestTheMigrationRefusesADatabaseItCannotRead$' ./internal/dispatch/store/
step go-store-locale 'c-snippet, c-github-account' "$envoy" go_tests -count=1 -v \
  -run '^TestTheMigrationRefusesADatabaseItCannotRead$' ./internal/dispatch/store/
step go-api-github c-snippet "$envoy" go_tests -count=1 -v -run GitHub ./internal/dispatch/api/
step go-api-read-class c-snippet "$envoy" go_tests -count=1 -v -run 'EveryRead|ReadClass' ./internal/dispatch/api/
step go-githuboauth c-github-account "$envoy" go_tests -count=1 -v ./internal/dispatch/githuboauth/
step go-routes c-github-account "$envoy" go_tests -count=1 -v -run 'GitHubLink|BrowserPrincipal' ./internal/dispatch/routes/
step go-cmd-dispatch c-github-account "$envoy" go_tests -count=1 -v -run 'Settings|README|GitHub' ./cmd/dispatch/
step go-github-lifetimes c-snippet-lifetimes "$envoy" go_tests -count=1 -v \
  ./internal/dispatch/githubapp/ ./internal/dispatch/githubauthority/

# Each spec alone, under the profile its check names.
spec ui verified c-snippet e2e/github-line-snippets.e2e.ts
spec account verified c-github-account e2e/github-account-link.multiprocess.e2e.ts
spec cache cache "$cache" e2e/github-snippet-cache.multiprocess.e2e.ts
spec places ordinary c-snippet e2e/github-snippet-places.e2e.ts
spec sublist ordinary c-sublist-editor e2e/sublist-kept.e2e.ts

report
[ "$final_status" -eq 0 ] || exit "$final_status"
run_end
