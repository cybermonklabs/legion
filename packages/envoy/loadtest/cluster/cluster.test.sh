#!/usr/bin/env bash
# packages/envoy/loadtest/cluster/cluster.test.sh
#
# Run one part with `bash loadtest/cluster/cluster.test.sh <part>` or list the parts with `--parts`.
# To run every part, each alone in its own process and temporary directory, run:
# rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]
# Each part ends by stopping and waiting for its remaining processes, then checking all its
# kubectl calls for `-n loadtest-test`.
#
# Keeps the credential-protection cases and the daemon-lifecycle cases assigned to the
# timing-repair tree. Fakes kubectl, gh, curl, go, git, uv, dispatch, hostname and sleep
# so the retained cases need no cluster or network. The path, typing and open-docs parts
# check that credentials stay off command lines and out of recorded output, use private
# files and directories, and are removed after their jobs. The units part also checks
# token redaction and credential cleanup on signals. Kubernetes label validation stays
# as outside-system conformance.
#
# The other parts each prove one behaviour of cluster.sh, named by the part in parentheses: (kk) up
# runs the probe of Dispatch's image and, for an image that carries envoy-dispatch migrate,
# production's migrate Job of that image with the copy's Dispatch env as the default account, sees
# it complete before it scales
# a server, starts the servers with DISPATCH_MIGRATE_STEP=on and waits for them on /readyz, and logs
# the Job's completion beside each pod's start, and a rollout runs the to-build's Job before it rolls
# (migrate-order); a failed Job stops up and replay-mix --rollout-at, naming its error, and
# --no-migrate-job stops on /readyz's answer (migrate-failed); an image without migrate starts as
# before, on /healthz (migrate-absent); (ll) --layout split renders dispatch of api,rooms and
# dispatch-worker of worker with their own replicas, size and pool sizes, and the Services select
# the api pods alone (layout-split); the sampler names each Dispatch pod's Deployment
# (layout-samples); replay-mix writes layout.json, puts it and cgroup.jsonl where judge-input reads,
# and logs the copy's Deployments, pods and endpoints (layout-json); (mm) replay-mix counts the
# background work at the window's start and end, --stub-embed-latency starts the stub embedder
# first, and each malformed background flag is refused (background); (nn) a split roll runs the migrate Job, then each
# Deployment one pod at a time, logs each rollout history and writes rollout.json, and
# --grace-seconds and --prestop-seconds render in each Deployment (rollout-split); (oo) in-cluster
# tenfold --seed seeds the copy's Postgres pod and restores nothing, copies at multiple 1 from the
# seed's own time, and with --seed-image the head's migrate Job completes on the older build's seed
# before any pod of the head's build is scaled; it refuses the other sources beside it (tenfold-seed);
# (qq) each site of cluster.sh
# that scales a Dispatch Deployment above 0, sets its image or renders dispatch.yaml is a helper's,
# starts its build only after the probe of the build's image and then its migrate step, or is
# exempt with its reason, read from the lines of cluster.sh and of the files it sources, so a new or
# changed site no class names fails, naming its line (start-sites); (rr) up starts the model gateway's stand-in, loadgen
# stub-chat, in the runner on every run before Dispatch, with the run's token by file and its
# certificate in ConfigMap stub-chat-cert, the copy's Dispatch calling its Messages route through
# the command bar's model group and through Rewrite and Define's, and setting none of the answerer
# settings the command bar's group replaced; it answers on
# --chat-sample and --gateway-sample or after loadgen's fallbacks, which state.json keeps and each
# step's stand-ins.json names; a bad sample is refused before the lock (stand-ins); (fh) the GitHub
# fake reads the copy's open and merged heads from the copy's database through a DSN its pod
# composes from the run's address and login Secret, with no ConfigMap of them, so a copy whose list
# of heads is past 1 MiB starts (github-fake-heads); (si) up places
# Service stub-identity before any Dispatch render, the copy's Dispatch pods alone resolve
# accounts.google.com to its cluster IP, loadgen stub-identity starts in the runner before Dispatch
# with the run's client secret by file and its certificate in ConfigMap stub-identity-cert, the
# copy's Dispatch takes production's DISPATCH_SIGNIN_* settings and no header identity, and the
# runner's people sign in through the stand-in (sign-in); (mg) under
# --github-fake the copy's Dispatch runs production's merge-group cancel for the repository the fake
# serves, under production's cancel App id with a throwaway client id and key of the run's Secret
# (merge-group-cancel); (pw) replay-mix --background-multiple runs the pre-window phase's steps 0 to
# 7 in order before the window, step 3 replaying the writes and sending the webhooks M times, writes
# phase.json with state.json's stub embedder record and each api and rooms pod's stop, runs the
# webhook sender through the window at the run's multiple, stops at a failed count or sender, and
# refuses each malformed phase or sender flag (prewindow); (ss) replay-prepare
# on a build that carries migrate runs the migrate Job on the restored seed and sees it complete
# before it scales Dispatch; on 20261111210103's refusal of a seed whose project names no default
# assignee, with the column there and a null row, it logs the step's error, fills the defaults and
# runs the step once more, and a second failure, any other failure, or that refusal with nothing to
# fill stops it with the step's error (replay-prepare-migrate); (tt) copy step 2 runs the migrate
# Job on the ranking copy dispatch_rank and sees it complete before dispatch-rank, ready on /readyz,
# is scaled, and a failed one stops copy before dispatch-rank is applied (copy-rank-migrate); (uu)
# every Deployment the copy renders from dispatch.yaml, on layout split, in copy step 2, at a roll
# and for replay-mix --fleet, rolls as RollingUpdate maxSurge 1 maxUnavailable 0 (rolling-updates);
# (vv) state_set run where errexit is off stops on a failed filter with state.json as it was and no
# temporary file, and a roll stops, naming it, on a failed read of up --no-migrate-job's record or
# of the migrate Job's completion, with nothing rolled, and on a failed write of rollout.json
# (errexit-gaps); (ww) a render refusal of the migrate Job or of the probe stops the run naming the
# render, with no kubectl create called (render-refusals); (xx) all's synopsis in cluster.sh --help
# names each of up's flags all refuses and none it takes, read by running all with each (all-flags);
# (yy) run-job refuses local files whose sizes together pass the 1 MiB Kubernetes holds one
# ConfigMap's data to, naming each file and the sum, and carries files of exactly 1 MiB together
# (run-job-files-sum); (zz) replay-mix lists every pod of the run as the window opens, before loadgen
# run starts, and at its end, before any Dispatch Deployment is scaled to 0, into the step and the
# runner, declares the parts the harness runs with -step-parts and gives both samplers -meta,
# puts hub-store.json into the runner before judge-input and ships it, and its pods.json gives a pod
# killed in the window, ended, the address its follower recorded, each record naming its pod
# (replay-mix-window-pods); (aaa) a render refusal of a manifest apply_manifest
# applies, of the ranking Dispatch or of a --fleet build stops the run naming the render, with no
# kubectl apply of it and no kubectl failure reported (apply-render-refusals); (bbb) up starts
# the file store's stand-in, loadgen stub-file-store, in the runner on every run before Dispatch, on
# --file-store-no-record's stated fallback, with a throwaway service account of the copy's own
# universe and its certificate in their objects, and keeps a bearer of each project of
# --legion-sample bound to the Legion stand-in alone; replay-mix rewrites the versions whose rows
# hold no bytes, starts loadgen stub-legion and names it in each project's Legion setting before the
# window's first count, and writes what every stand-in served between its reads before and after
# the run into stand-ins.json; each missing or bad flag is refused before anything is taken
# (stand-ins-legion-file-store); (ccc) the run's sampler reads each hub pod's data volume from up
# on, a claim under the store watch's 80% stop line and a failed read stop nothing, the first
# reading past it stops the run by name (each live command of the run says the pod, its use and
# its claim and exits 143, each runner job still running takes a SIGTERM) once, and the step's
# hub-store.json gives each claim's size and peak, a pod no read reached with none (hub-store);
# (ddd) with a hub claim missing 120 s after its applies, up dies naming the missing claims, their
# size and the run's sum of claims before any rollout wait (hub-claims); (eee) replay-mix records,
# after the window's end listing and before any Dispatch Deployment is scaled to 0, each pod of the
# run the cluster disturbed into disturbed-pods.json, in the step and the runner before judge-input,
# and says each in its log: a preempted pod and a pod the taint manager deleted outright, each with
# its Deployment, node, reason, message and its event's time, and no event of a pod of no object of
# the run, from before the run, or of a stop, nor a Job's pod Failed by its own exit; with the pod
# events refused, the pods' statuses and the refusal; with the pod listing refused, no record and a
# line that says so; and down, before it deletes anything, records them into the run's last
# replay-mix step that wrote none (disturbed-pods); (fff) shape's step past 60 minutes, on a fake
# clock, ends at the prewarm's end once its window has run --prewarm-duration, at its yield file, at
# the instance's life and at the hub's store watch's cut, which stops nothing of the run, touching
# its window's end file each time and recording how it ended, the bytes read and left and the
# projected end (shape-past-60); (ggg) shape records the copy's build start, ready time and source's
# kind as its --reuse-copy copy.json gives them, --start-by and the replay's warm-up start, bounds the measured
# graph wait at --start-by, and a run that would start its warm-up past it, before or after that
# wait, sends no load, records itself late from its own steps and exits 75 (shape-start-by); (hhh)
# calibrate creates a scratch instance at a tier of production's series sized for the neighbour
# databases, seeds them behind the target guard, drives the writes alone, pauses for the profile
# made again from their work, drives the whole load on it, ships each run's records and deletes the
# instance, and each refusal, missing profile and failure stops it with the instance deleted
# (calibrate); (iii) prepare --seed-manifest restores the replay manifest's seed in place of a
# dump, by loadgen restore -seed-manifest in the restore's pod of the restore identity, with no
# dump mount and its /work sized for the seed's parts and joined dump, behind the restore's guards,
# waiting for the parts its carrier brings, then marks it, gives it replay-prepare's fixture
# preparation and runs the head's migrate step before copying it at multiple 1, and names the seed
# and its issue in state.json and prepare.json with no dump snapshot; each refusal, no carrier by
# the restore's wait, a carried part that does not verify and a fixture that does not prepare stop
# it before what follows (prepare-seed); (iv) seed-fetch fetches the seed's parts through the
# dispatch CLI where the pod holds no token file, each and their join checked (seed-fetch); (v)
# seed-carry copies them into the one restore pod of its Job once its restore waits, each through
# a .part, then ready, last, and stops on a refused cp or exec quoting kubectl (seed-carry).
set -euo pipefail

readonly -a cluster_test_parts=(refusals path typing open-docs units daemons waits rollout runner-job cloudsql-up github-fake-up cloudsql-broker cloudsql-no-dispatch copy copy-broker copy-resumes restore copy-pod replay-mix replay-mix-pod replay-mix-fault-delay replay-mix-fault-plant replay-mix-kill replay-mix-kill-outbox-holder replay-mix-rollout replay-mix-fleet replay-mix-rollback-after-ddl replay-mix-creds run-job incluster-up incluster-replay-mix-fleet reuse reuse-foreign tenfold tenfold-reuse tenfold-github-fake github-fake-heads tenfold-seed migrate-order migrate-failed migrate-absent start-sites layout-split layout-samples layout-json stand-ins stand-ins-refusals stand-ins-legion-file-store sign-in background prewindow rollout-split merge-group-cancel
  replay-prepare-migrate copy-rank-migrate rolling-updates errexit-gaps render-refusals all-flags run-job-files-sum replay-mix-window-pods disturbed-pods
  apply-render-refusals hub-store hub-claims scratch-sql restore-cloudsql prepare prepare-seed seed-fetch seed-carry derive calibrate shape shape-base-build shape-start-by embed-query-delays run-job-shape own-names catalog recall
  shape-window shape-past-60)
readonly cluster_test_part=${1-}
if [ "$#" -eq 1 ] && [ "$cluster_test_part" = --parts ]; then
  printf '%s\n' "${cluster_test_parts[@]}"
  exit 0
fi
part_known=false
for part_name in "${cluster_test_parts[@]}"; do
  [ "$part_name" != "$cluster_test_part" ] || part_known=true
done
if [ "$#" -ne 1 ] || ! "$part_known"; then
  {
    printf 'Usage: bash loadtest/cluster/cluster.test.sh <part>\nParts:\n'
    printf '%s\n' "${cluster_test_parts[@]}"
    printf '%s\n' 'Run all parts, each in its own process:' \
      'rc=0; for p in $(bash loadtest/cluster/cluster.test.sh --parts); do bash loadtest/cluster/cluster.test.sh "$p" || rc=1; done; [ "$rc" = 0 ]'
  } >&2
  exit 2
fi

# A forked subshell's /proc/<pid>/environ shows what its process was exec'd with.
# FAKE_DIR is exported after this shell starts, so it cannot identify those subshells.
# Pass on xtrace alone so a `bash -x` run traces the part without changing its children's options.
if [ ! -v CLUSTER_TEST_MARK ]; then
  export CLUSTER_TEST_MARK=$$.$EPOCHREALTIME
  reexec_bash_opts=()
  [[ $- != *x* ]] || reexec_bash_opts=(-x)
  exec bash "${reexec_bash_opts[@]}" "$0" "$@"
fi

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
readonly cluster=$here/cluster.sh
readonly real_path=$PATH
real_sleep=$(PATH=$real_path command -v sleep)
# Ten seconds gives the harness's processes time to finish handling TERM; only deliberate
# stand-ins should need longer.
readonly cleanup_term_seconds=10
# Not readonly: cluster.sh's functions, which (e) to (g) source, declare a local tmp.
tmp=$(mktemp -d "${TMPDIR:-/tmp}/cluster-test.XXXXXX")
readonly part_tmpdir=$tmp/scratch
# A killed cluster.sh can leave temporary files behind; keep them where the part's cleanup removes them.
mkdir -m 700 -- "$part_tmpdir"
export TMPDIR=$part_tmpdir
readonly fake=$tmp/fake bin=$tmp/bin
readonly ns=loadtest-test
# The runner Job's one pod has a generated name; the fake kubectl answers get pod -l job-name=runner
# with it, cluster.sh resolves it, and every assertion that names the runner pod reads it here, so
# no part asserts the old literal "runner".
readonly runner_pod=runner-7x9kq

# own_steps: each `cluster.sh step` of this suite still running, as "PID COMMAND LINE". The command
# line alone also names the steps of another copy of this suite running from this checkout at the
# same time; only FAKE_DIR, which every command of this one inherits, tells them apart.
own_steps() {
  local pid
  while read -r pid; do
    grep -qzxF -- "FAKE_DIR=$fake" "/proc/$pid/environ" 2>/dev/null || continue
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
  done < <(pgrep -f -- "$cluster step --namespace $ns ")
}

# Expand the glob before grep forks so grep is not among the processes it reads.
# Poll again after TERM because a process can still make a call while it handles the signal.
part_processes_gone() {
  local action=$1 proc pid cmdline pending=0
  grep -lszxF -- "CLUSTER_TEST_MARK=$mark" /proc/[0-9]*/environ >"$scan" || true
  while IFS= read -r proc; do
    pid=${proc#/proc/}
    pid=${pid%/environ}
    [[ $pid != "$$" && $pid != "$check_pid" ]] || continue
    ((++pending))
    printf '%s\n' "$pid"
    if [ "$action" = term ]; then
      kill -TERM "$pid" 2>/dev/null || true
    elif [ "$action" = kill ]; then
      cmdline=$(tr '\0' ' ' 2>/dev/null <"/proc/$pid/cmdline") || continue
      grep -qszxF -- "CLUSTER_TEST_MARK=$mark" "$proc" || continue
      if kill -KILL "$pid" 2>/dev/null; then
        printf 'cleanup: sent KILL to pid %s after %ss of TERM grace: %s\n' \
          "$pid" "$cleanup_term_seconds" "$cmdline" >&2
      fi
    fi
  done <"$scan"
  ((pending == 0))
}

# The pidfiles and step scan stop known workloads. Other marked processes can still write
# after TERM, so wait for all of them before removing the directory they can write into.
cleanup() {
  local f pid
  for f in "$tmp"/root*/*/heartbeat.pid "$tmp"/root*/*/sampler.pid; do
    # A daemon that stopped since the glob took its pidfile with it.
    pid=$(cat -- "$f" 2>/dev/null) || continue
    kill -TERM -- "-$pid" 2>/dev/null || true
  done
  # A failed case can leave a step shell, its disk watcher and its runner wait behind.
  while read -r pid _; do
    kill -TERM -- "$pid" 2>/dev/null || true
  done < <(own_steps)
  local mark=$CLUSTER_TEST_MARK scan=$tmp/cleanup-processes check_pid=$BASHPID
  if ! part_processes_gone term >/dev/null; then
    local action=wait now=${EPOCHREALTIME/[.,]/} deadline
    deadline=$((10#$now + cleanup_term_seconds * 1000000))
    until part_processes_gone "$action" >/dev/null; do
      now=${EPOCHREALTIME/[.,]/}
      if ((10#$now >= deadline)); then action=kill; fi
      "$real_sleep" 0.1 || true
    done
  fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  if [ -f "$tmp/out" ]; then
    printf -- '--- last output:\n' >&2
    cat "$tmp/out" >&2
  fi
  exit 1
}
pass() { printf 'PASS: %s\n' "$*"; }
# perm_bits PATH: PATH's permission bits in octal, without the setgid, setuid or sticky digit a
# directory made under a setgid $TMPDIR inherits (every Legion pod's is): 2700 reads 700.
perm_bits() {
  local m
  m=$(stat -c %a "$1")
  ((${#m} == 4)) && m=${m#?}
  printf '%s' "$m"
}

# The suite's one wait, scripts/e2e/lib/proof-wait.sh's wait_for, which ends at once where its fact
# can no longer come, naming the fact, through fail (above), and keeps its last poll in work; and
# its guard, proof_guard_from_env, which is Bazel's bound for the suite: the target cluster_test
# runs each part through bazel/sh/harness.sh --deadline LEGION_PROOF_DEADLINE_MS, which exports the
# part's start plus its test timeout less 30 s, and each wait gives up at that moment, naming its
# fact, before Bazel ends the part.
# Run anywhere else, with no such deadline set, the suite has no wall-time guard: each wait ends
# on its fact, and whoever runs the suite owns its hang guard. stop_watchdog guards around calls
# of cluster.sh's bounded waits end at that same deadline, and there are none without it.
work=$tmp
note() { printf '%s\n' "$*"; }
# shellcheck source=scripts/e2e/lib/proof-wait.sh
source "$here/../../../../scripts/e2e/lib/proof-wait.sh"
proof_guard_from_env

mkdir -p "$fake" "$bin" "$fake/stepdir"
mkfifo "$fake/sample-hold"

cat >"$bin/kubectl" <<'EOF'
#!/usr/bin/env bash
# The fake kubectl: records each call, flags one without -n <FAKE_NS>, answers from FAKE_DIR.
set -u
printf . >>"$FAKE_DIR/kubectl-count"
printf '%s\n' "$*" >>"$FAKE_DIR/kubectl.log"
# kubectl-calls.log: one line per call, tagged with the caller's session, so a check can pair two
# calls of one cluster.sh command whatever the run's daemons (each a session of its own, setsid)
# call in between, and whatever lines one call's arguments span. Not the process group: kube and
# kube_for run kubectl under timeout, which gives each call a process group of its own. Truncated
# to stay one short write, which the kernel appends whole.
# Read the fourth field after the command name with builtins, so each call starts no parser.
# Strip through the last ") " because the command name can itself contain ") ".
IFS= read -r stat_line <"/proc/$$/stat"
IFS=' ' read -r _ _ _ call_sid _ <<<"${stat_line##*) }"
call_args=${*//$'\n'/\\n}
printf '%s\t%s\n' "$call_sid" "${call_args:0:1000}" >>"$FAKE_DIR/kubectl-calls.log"
# FAKE_TERM_ON=TEXT: the first call whose arguments hold TEXT sends SIGTERM to the cluster.sh command
# that made it, as Kubernetes does to a Job pod it deletes: the outermost cluster.sh among the
# call's ancestors, so a call of the run's daemons (each a cluster.sh of its own session) never does.
if [ -n "${FAKE_TERM_ON:-}" ] && [[ $* == *"$FAKE_TERM_ON"* ]] && [ ! -e "$FAKE_DIR/term-sent" ]; then
  : >"$FAKE_DIR/term-sent"
  term_pid=$PPID term_target=""
  while [ "${term_pid:-0}" -gt 1 ]; do
    case $(tr '\0' ' ' <"/proc/$term_pid/cmdline" 2>/dev/null) in
      *cluster.sh\ *) term_target=$term_pid ;;
    esac
    IFS= read -r stat_line <"/proc/$term_pid/stat" || break
    IFS=' ' read -r _ term_pid _ <<<"${stat_line##*) }"
  done
  [ -z "$term_target" ] || kill -TERM "$term_target"
fi
# A run with a name of its own (LOADTEST_RUN_NAME, which each kubectl call inherits from cluster.sh)
# gives every object of its copy the prefix NAME-. Its calls are logged above as made, and each
# manifest it sends goes into FAKE_DIR/named.yaml as sent (read_input); the fake then answers them
# with the prefix taken out, as it answers a run with no name, and keeps the lock of each name
# apart (lockf).
fake_p=${LOADTEST_RUN_NAME:+$LOADTEST_RUN_NAME-}
[ -z "$fake_p" ] || set -- "${@//"$fake_p"/}"
lockf=$FAKE_DIR/${fake_p}lock.json
read_input() {
  input=$(cat)
  [ -z "$fake_p" ] || {
    printf '%s\n---\n' "$input" >>"$FAKE_DIR/named.yaml"
    input=${input//"$fake_p"/}
  }
}
verb="" sel="" ctr="" prev="" has_ns=false seen=false cmd=()
for a in "$@"; do
  if $seen; then
    cmd+=("$a")
  elif [ "$a" = -- ]; then
    seen=true
  else
    [ "$prev" = -n ] && [ "$a" = "$FAKE_NS" ] && has_ns=true
    [ "$prev" = -l ] && sel=$a
    [ "$prev" = -c ] && ctr=$a
    if [ -z "$verb" ] && [ "$prev" != -n ] && [[ $a != -* ]]; then verb=$a; fi
  fi
  prev=$a
done
$has_ns || printf '%s\n' "$*" >>"$FAKE_DIR/kubectl-no-ns.log"
c=${cmd[*]:-}
# JSON fixtures have no NUL bytes. read reaches EOF without dropping trailing newlines.
print_json_file() {
  local json
  {
    IFS= read -r -d '' json || :
    printf '%s' "$json"
  } <"$1"
}
# credential_reader JOB DIR LOG: the job a call that carries the copy's credentials starts here
# (runner_start -c, replay_checksum) in place of loadgen: one line per file of DIR, "JOB FILE MODE
# DIR-MODE CONTENT", appended to LOG -- what the job would read, and how the runner kept it.
# DIR-MODE is the permission bits alone: a setgid, setuid or sticky digit, which a directory made
# under a setgid $TMPDIR inherits (every Legion pod's is), is dropped, so 2700 reads 700 and 2750
# still reads 750.
# shellcheck disable=SC2016 # expanded by the runner's sh
credential_reader='d=$(stat -c %a "$2"); case $d in ????) d=${d#?} ;; esac; for f in "$2"/*; do printf "%s %s %s %s %s\n" "$1" "${f##*/}" "$(stat -c %a "$f")" "$d" "$(cat "$f")"; done >>"$3"'
# flags_name_dir DIR ARG...: every -token-file, -listener-token-file, -pg-file, -key-file and
# -client-secret-file or -secret-file of the job's command ARG... names a file in DIR, the
# directory its start claims, and there is one at least: a job whose flags named another directory
# would open no file at all.
flags_name_dir() {
  local dir=$1 prev="" a n=0
  shift
  for a in "$@"; do
    case $prev in
      -token-file | -listener-token-file | -pg-file | -dsn-file | -key-file | -client-secret-file | -secret-file)
        ((++n))
        [ "${a%/*}" = "$dir" ] || { echo "fake kubectl exec: the start claims $dir, and its job's $prev names $a" >&2; return 1; }
        ;;
    esac
    prev=$a
  done
  ((n > 0)) || { echo "fake kubectl exec: a start given credentials gives its job no -…-file flag" >&2; return 1; }
}
# graph_walkable_fake SCRIPT: loadgen graph-walkable on the DSN the runner composes, SCRIPT that
# call's script, which goes into graph-runs. As loadgen reads its -stall-log through the wait, the
# fake waits up to 10 s for that file to hold a line and records what it holds then, "<stall-log>:
# <its first line>", into graph-stall-logs. It writes its -out file in the runner and gives up as
# loadgen does: exit 1 (gave_up stalled, walkable_at null) for the step FAKE_GRAPH_COLD's wait
# before its replay and for the prewarm step FAKE_GRAPH_COLD_PREWARM's wait after its ready time,
# exit 3 (gave_up late) for the step FAKE_GRAPH_LATE's and exit 4 (gave_up stall-log) for the step
# FAKE_GRAPH_STALL_BAD's. Its -bound values are read as the runner's sh reads its script, each
# quoted: a catalog kind of meaning_vectors that none names is refused, exit 4 and no file, as
# loadgen refuses a catalog holding a kind with no bound. Its exit status is the call's. With
# FAKE_GRAPH_TAKES=SECONDS, each wait moves FAKE_DIR/clock, where a test keeps one, on by SECONDS
# before it answers, as the fake sleep moves it (one writer at a time, the new second renamed in).
graph_walkable_fake() {
  local c=$1 graph_out stall kind
  printf '%s\n' "$c" >>"$FAKE_DIR/graph-runs"
  graph_out=${c##* -out }
  graph_out=${graph_out%%[[:space:]]*}
  mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
  stall=${c##* -stall-log }
  stall=${stall%%[[:space:]]*}
  if [ "$stall" != "$c" ]; then
    for _ in $(seq 100); do
      [ ! -s "$FAKE_DIR/runner$stall" ] || break
      read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
    done
    printf '%s: %s\n' "$stall" "$(head -n1 "$FAKE_DIR/runner$stall" 2>/dev/null)" >>"$FAKE_DIR/graph-stall-logs"
  fi
  if [ -n "${FAKE_GRAPH_TAKES:-}" ] && [ -f "$FAKE_DIR/clock" ]; then
    {
      flock 9
      printf '%s\n' "$(($(<"$FAKE_DIR/clock") + FAKE_GRAPH_TAKES))" >"$FAKE_DIR/clock.$$"
      mv -f -- "$FAKE_DIR/clock.$$" "$FAKE_DIR/clock"
    } 9>>"$FAKE_DIR/clock.lock"
  fi
  for kind in ask_part comment_block document_block issue message_block; do
    if [[ $c != *" -bound '$kind>"* ]]; then
      echo "loadgen graph-walkable: the catalog holds copies of a kind with no -bound: $kind (in meaning_vectors_p0)" >&2
      return 4
    fi
  done
  # pre_wait STEP: this is the wait before the step STEP's replay, whose file is graphs-warm.json
  # for the measured step and graphs-warm-STEP.json for a later one.
  pre_wait() { [ "$graph_out" = "/work/steps/$1/graphs-warm.json" ] || [ "$graph_out" = "/work/steps/$1/graphs-warm-$1.json" ]; }
  if { [ -n "${FAKE_GRAPH_COLD:-}" ] && pre_wait "$FAKE_GRAPH_COLD"; } ||
    { [ -n "${FAKE_GRAPH_COLD_PREWARM:-}" ] && [ "$graph_out" = "/work/steps/prewarm-$FAKE_GRAPH_COLD_PREWARM/graphs-warm-$FAKE_GRAPH_COLD_PREWARM.json" ]; }; then
    printf '{"walkable_at": null, "gave_up": "stalled"}\n' >"$FAKE_DIR/runner$graph_out"
    echo 'loadgen graph-walkable: the stall log did not grow for 30m0s: meaning_vectors_p0_hnsw is not walkable' >&2
    return 1
  fi
  if [ -n "${FAKE_GRAPH_LATE:-}" ] && pre_wait "$FAKE_GRAPH_LATE"; then
    printf '{"walkable_at": null, "gave_up": "late"}\n' >"$FAKE_DIR/runner$graph_out"
    echo 'loadgen graph-walkable: the deadline passed: meaning_vectors_p0_hnsw is not walkable' >&2
    return 3
  fi
  if [ -n "${FAKE_GRAPH_STALL_BAD:-}" ] && pre_wait "$FAKE_GRAPH_STALL_BAD"; then
    printf '{"walkable_at": null, "gave_up": "stall-log"}\n' >"$FAKE_DIR/runner$graph_out"
    echo "loadgen graph-walkable: reading the stall log $stall: line 2: a pass end line without its partitions" >&2
    return 4
  fi
  printf '{"walkable_at": "%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$FAKE_DIR/runner$graph_out"
  echo 'loadgen graph-walkable: every meaning graph is walkable'
}
# The migrate step's two Jobs, migrate-probe and migrate-<deployment>, which the fake create keeps
# as FAKE_DIR/job.<name>.yaml until a delete of the Job by name removes it. job-events.log holds
# "create|poll|delete NAME LINE [END]", LINE the call's line in kubectl.log and END the end a poll
# answered ("running" while it has none), so a part orders them against the calls around them.
# An image carries envoy-dispatch migrate where FAKE_MIGRATE=carries, or where the image holds one
# of FAKE_MIGRATE_IMAGE's space-separated words; else its probe refuses migrate as an unknown
# subcommand, as an older build does. A migrate Job has no end for its first
# FAKE_MIGRATE_POLLS polls (default 0), then fails where FAKE_MIGRATE_FAIL is set, its pod's
# termination message that text, and completes otherwise. FAKE_MIGRATE_POD_GONE models
# restartPolicy OnFailure at the backoff limit: while the Job runs its pod waits in back-off, the
# attempt before holding that message, and once the Job has failed the Job controller has deleted
# the pod, so no pod and no log of it is left.
migrate_ended() {
  local polls=0
  [ ! -f "$FAKE_DIR/job.$1.polls" ] || polls=$(cat "$FAKE_DIR/job.$1.polls")
  ((polls > ${FAKE_MIGRATE_POLLS:-0}))
}
job_image() { awk '$1 == "image:" { print $2; exit }' "$FAKE_DIR/job.$1.yaml"; }
image_carries() {
  local word
  [ "${FAKE_MIGRATE:-}" != carries ] || return 0
  for word in ${FAKE_MIGRATE_IMAGE:-}; do
    [[ $1 != *"$word"* ]] || return 0
  done
  return 1
}
migrate_fail_text() { printf '%s' "${FAKE_MIGRATE_FAIL:-}"; }
job_line() { wc -l <"$FAKE_DIR/kubectl.log"; }
# The scratch-instance tool's Jobs (manifests/scratch-sql.yaml), each kept by its name as
# FAKE_DIR/sq.<name>.yaml from its create until a delete of it by name. scratch_args NAME: the
# Job's args, one a line. scratch-sql-calls holds "LINE ARGS..." for each create, LINE its line in
# kubectl.log, and scratch-sql-events "create|delete NAME LINE". A verb FAKE_SCRATCH_SQL_FAIL names
# fails: its container ends with exit 1 and its log gives the reason. Any other completes, create,
# clone, set and start printing the tool's instance line, its address FAKE_SCRATCH_ADDRESS or
# 10.9.8.7 and its login Secret <NAME>-login.
scratch_args() { awk '$1 == "args:" { sub(/^ *args: */, ""); print; exit }' "$FAKE_DIR/sq.$1.yaml" | jq -r '.[]'; }
scratch_failed() { [ -n "${FAKE_SCRATCH_SQL_FAIL:-}" ] && [ "$(scratch_args "$1" | head -n1)" = "$FAKE_SCRATCH_SQL_FAIL" ]; }
# cluster.sh catalog's Jobs (manifests/catalog.yaml), each kept by its name as
# FAKE_DIR/catalog.<name>.yaml from its create until a delete of it by name; catalog-events holds
# "create|delete NAME LINE". catalog_answers NAME: the Catalog answers the Job's loadgen
# catalog-fetch, as it answers the restore identity's ServiceAccount (dispatch-copy-restore) alone,
# dialled at Google's private API address, and not where FAKE_CATALOG=fail; else the Job fails.
catalog_answers() {
  local f=$FAKE_DIR/catalog.$1.yaml
  [ "${FAKE_CATALOG:-}" != fail ] && grep -qx '      serviceAccountName: dispatch-copy-restore' "$f" &&
    grep -qzF $'        - ip: 199.36.153.8\n          hostnames: [cloudbilling.googleapis.com]\n' "$f"
}
# cluster.sh recall's Jobs (manifests/recall.yaml) and the ConfigMap of each one's check, kept by
# name as FAKE_DIR/recall.<name>.yaml and FAKE_DIR/recall-cm.<name>/ (a file of each key) from their
# create until a delete of each by name; recall-events holds "create|delete job|configmap NAME
# LINE". recall_run NAME: the Job's one pod, run at its create: the container's own command, its
# mount of the ConfigMap read from that ConfigMap's directory and its /work/check from
# FAKE_DIR/recall-work.<name>, in an env of the container's env alone and the fake's own (FAKE_DIR,
# FAKE_RECALL_FILL_POLLS, and FAKE_FAST_SLEEP 30, so the readiness wait's naps move only the fake's
# clock), each secretKeyRef read from
# FAKE_DIR/secret.<name>.json (the test's login Secrets). Its output is the pod's log
# (FAKE_DIR/recall.<name>.log) and FAKE_DIR/recall.<name>.end holds "EXIT STARTED ENDED". A
# secretKeyRef of a Secret the fake holds no file of, or a ConfigMap not made, leaves the pod
# unstarted (EXIT "unstarted"), as the kubelet leaves it, until the Job's deadline fails the Job. A
# pod that runs a test binary from /work/check waits (EXIT "waiting") until an exec into it has made
# /work/check/ready, and runs then; FAKE_DIR/recall.<name>.created holds the clock at its create
# (FAKE_DIR/clock where the part keeps one), and the Job's deadline on that clock fails a pod still
# waiting. A cp into the pod with FAKE_RECALL_CP_FAIL set fails.
recall_run() {
  local name=$1 job script mount cm dir work=$FAKE_DIR/recall-work.$1 started ended code=0 n v s k
  local -a envs=()
  job=$(python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))' <"$FAKE_DIR/recall.$name.yaml") || return 1
  script=$(jq -er '.spec.template.spec.containers[0].command | select(.[0:2] == ["/bin/sh", "-c"]) | .[2]' <<<"$job") || return 1
  mount=$(jq -er '.spec.template.spec.containers[0].volumeMounts[] | select(.name == "command") | .mountPath' <<<"$job") || return 1
  cm=$(jq -er '.spec.template.spec.volumes[] | select(.name == "command") | .configMap.name' <<<"$job") || return 1
  dir=$FAKE_DIR/recall-cm.$cm
  while IFS=$'\x1f' read -r n v s k; do
    if [ -n "$s" ]; then
      [ -f "$FAKE_DIR/secret.$s.json" ] || { printf 'unstarted - -\n' >"$FAKE_DIR/recall.$name.end"; return 0; }
      v=$(jq -r --arg k "$k" '.[$k]' "$FAKE_DIR/secret.$s.json")
    fi
    envs+=("$n=$v")
  done < <(jq -r '.spec.template.spec.containers[0].env[] | "\(.name)\u001f\(.value // "")\u001f\(.valueFrom.secretKeyRef.name // "")\u001f\(.valueFrom.secretKeyRef.key // "")"' <<<"$job")
  [ -d "$dir" ] || { printf 'unstarted - -\n' >"$FAKE_DIR/recall.$name.end"; return 0; }
  mkdir -p "$work"
  if [[ $script == *"exec /work/check/recall.test "* ]] && [ ! -e "$work/ready" ]; then
    printf 'waiting - -\n' >"$FAKE_DIR/recall.$name.end"
    return 0
  fi
  script=${script//"$mount"/"$dir"}
  started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  env -i PATH="$PATH" HOME=/tmp FAKE_DIR="$FAKE_DIR" FAKE_FAST_SLEEP=30 FAKE_RECALL_FILL_POLLS="${FAKE_RECALL_FILL_POLLS:-0}" "${envs[@]}" \
    /bin/sh -c "${script//\/work\/check/$work}" >"$FAKE_DIR/recall.$name.log" 2>&1 || code=$?
  ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  printf '%s %s %s\n' "$code" "$started" "$ended" >"$FAKE_DIR/recall.$name.end"
}
recall_end() { read -r code started ended <"$FAKE_DIR/recall.$1.end"; }
fake_clock() { cat -- "$FAKE_DIR/clock" 2>/dev/null || date +%s; }
case $verb in
  get)
    case "$*" in
      *" get job catalog-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/catalog.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        if catalog_answers "$name"; then end=Complete; else end=Failed; fi
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n}, status: {conditions: [{type: $e, status: "True"}]}}'
        ;;
      # A recall Job's end: Complete where its command exited 0, Failed where it exited otherwise
      # (its one pod failed, backoffLimit 0), and Failed at its deadline where its pod never started
      # or still waits for its binary then; none while it waits before its deadline.
      *" get job recall-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/recall.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        recall_end "$name"
        case $code in
          unstarted) end=Failed reason=DeadlineExceeded ;;
          waiting)
            end="" reason=DeadlineExceeded
            (($(fake_clock) < $(cat "$FAKE_DIR/recall.$name.created") + $(awk '$1 == "activeDeadlineSeconds:" { print $2; exit }' "$FAKE_DIR/recall.$name.yaml"))) || end=Failed
            ;;
          0) end=Complete reason="" ;;
          *) end=Failed reason=BackoffLimitExceeded ;;
        esac
        jq -n --arg n "$name" --arg e "$end" --arg r "$reason" '{metadata: {name: $n},
          status: (if $e == "" then {} else {conditions: [{type: $e, status: "True"} + (if $r == "" then {} else {reason: $r} end)]} end)}'
        ;;
      *" get job scratch-sql-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/sq.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        if scratch_failed "$name"; then end=Failed; else end=Complete; fi
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n}, status: {conditions: [{type: $e, status: "True"}]}}'
        ;;
      # FAKE_POD_WATCH_FAIL: the watch exits at once; FAKE_POD_WATCH_ERROR: it sends an ERROR event.
      *" --watch-only --output-watch-events "*)
        [ -z "${FAKE_POD_WATCH_FAIL:-}" ] || exit 1
        if [ -n "${FAKE_POD_WATCH_ERROR:-}" ]; then
          echo '{"type":"ERROR","object":{"kind":"Status","status":"Failure","reason":"Expired","code":410}}'
        else
          jq -c '.items[0] | {type:"DELETED",object:.}' "$FAKE_DIR/pods.json"
        fi
        trap 'exit 0' TERM
        while [ -d "$FAKE_DIR" ]; do read -r -t 1 || :; done <>"$FAKE_DIR/sample-hold"
        ;;
      # The API's PodList of a label selector (get --raw), with the list's resourceVersion where the
      # fake's pods.json holds one, as the API gives it and kubectl get -o json does not.
      *" get --raw /api/v1/namespaces/"*"/pods?labelSelector="*)
        jq '. + {kind: "PodList", apiVersion: "v1"}' "$FAKE_DIR/pods.json"
        ;;
      *" get job migrate-"*" -o json")
        name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
        if [ ! -f "$FAKE_DIR/job.$name.yaml" ]; then
          echo "Error from server (NotFound): jobs.batch \"$name\" not found" >&2
          exit 1
        fi
        polls=0
        [ ! -f "$FAKE_DIR/job.$name.polls" ] || polls=$(cat "$FAKE_DIR/job.$name.polls")
        printf '%s\n' "$((polls + 1))" >"$FAKE_DIR/job.$name.polls"
        if [ "$name" = migrate-probe ]; then
          if image_carries "$(job_image "$name")"; then end=Complete; else end=Failed; fi
        elif ((polls < ${FAKE_MIGRATE_POLLS:-0})); then
          end=running
        elif [ -n "$(migrate_fail_text)" ]; then
          end=Failed
        else
          end=Complete
        fi
        printf 'poll %s %s %s\n' "$name" "$(job_line)" "$end" >>"$FAKE_DIR/job-events.log"
        jq -n --arg n "$name" --arg e "$end" '{metadata: {name: $n},
          status: (if $e == "running" then {active: 1} else {conditions: [{type: $e, status: "True"}]} end
            + (if $e == "Complete" then {completionTime: "2026-12-20T10:00:00Z"} else {} end))}'
        ;;
      *" get deployments,pods -l "*)
        # replay_listing's read: a table of the fake's pods with their Deployment and api columns.
        printf 'NAME READY STATUS DEPLOYMENT API\n'
        jq -r '.items[] | "pod/\(.metadata.name) 2/2 Running \(.metadata.labels["dispatch-loadtest/deployment"] // "") \(.metadata.labels["dispatch-loadtest/api"] // "")"' "$FAKE_DIR/pods.json"
        ;;
      # replay_listing's read of Service dispatch's EndpointSlices: one slice of the fake's api pods.
      # FAKE_SLICES_FORBIDDEN: the Role refuses the read, as one without the EndpointSlices rule does.
      *" get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=dispatch "*)
        if [ -n "${FAKE_SLICES_FORBIDDEN:-}" ]; then
          echo 'Error from server (Forbidden): endpointslices.discovery.k8s.io is forbidden' >&2
          exit 1
        fi
        printf 'SLICE POD READY\n'
        jq -r '[.items[] | select(.metadata.labels["dispatch-loadtest/api"] == "true") | .metadata.name] | "dispatch-x1y2 \(join(",")) \(map("true") | join(","))"' "$FAKE_DIR/pods.json"
        ;;
      *" get pods,deployments,statefulsets,jobs -l "*" -o json")
        # disturbed_pods_json's listing of the run's pods and the objects that own them:
        # FAKE_DIR/run-objects.json where a part writes one, else the fake's pods, each of kind Pod.
        # FAKE_RUN_OBJECTS_FAIL: the listing fails as one a Role refuses a kind of does.
        if [ -n "${FAKE_RUN_OBJECTS_FAIL:-}" ]; then
          echo "Error from server (Forbidden): statefulsets.apps is forbidden: User \"system:serviceaccount:$FAKE_NS:dispatch-scratch-runner\" cannot list resource \"statefulsets\" in API group \"apps\" in the namespace \"$FAKE_NS\"" >&2
          exit 1
        fi
        if [ -f "$FAKE_DIR/run-objects.json" ]; then
          print_json_file "$FAKE_DIR/run-objects.json"
        else
          jq '.items |= map(. + {kind: "Pod"})' "$FAKE_DIR/pods.json"
        fi
        ;;
      *" get events --field-selector involvedObject.kind=Pod -o json")
        # The namespace's pod events: FAKE_DIR/events.json where a part writes one, else none.
        # FAKE_EVENTS_FAIL: the Role refuses them, as one with no rule for events does.
        if [ -n "${FAKE_EVENTS_FAIL:-}" ]; then
          echo "Error from server (Forbidden): events is forbidden: User \"system:serviceaccount:$FAKE_NS:dispatch-scratch-runner\" cannot list resource \"events\" in API group \"\" in the namespace \"$FAKE_NS\"" >&2
          exit 1
        fi
        if [ -f "$FAKE_DIR/events.json" ]; then print_json_file "$FAKE_DIR/events.json"; else echo '{"items": []}'; fi
        ;;
      *"get deployment listener -o jsonpath="*ENVOY_DISPATCH_PRINCIPAL*)
        # The listener principal up applied in manifests/listener.yaml.
        awk '$1 == "-" && $2 == "name:" && $3 == "ENVOY_DISPATCH_PRINCIPAL" { getline; print $2; exit }' "$FAKE_DIR/applied.yaml"
        ;;
      *"configmap dispatch-loadtest-lock"*)
        [ ! -f "$lockf" ] || print_json_file "$lockf"
        ;;
      # sign_in_issuer_place's read of Service stub-identity's cluster IP: FAKE_STUB_IDENTITY_IP, or
      # 10.96.0.77.
      *"get service stub-identity -o jsonpath={.spec.clusterIP}") printf '%s' "${FAKE_STUB_IDENTITY_IP-10.96.0.77}" ;;
      # file_store_place's read of Service storage's cluster IP: 10.96.0.78.
      *"get service storage -o jsonpath={.spec.clusterIP}") printf '10.96.0.78' ;;
      # copy_load_state's read of Service postgres's run label: FAKE_PG_SERVICE_RUN, or the lock's
      # run, as up labels the Service it applies.
      *"get service postgres -o jsonpath={.metadata.labels.dispatch-loadtest/run}")
        if [ -n "${FAKE_PG_SERVICE_RUN+set}" ]; then
          printf '%s' "$FAKE_PG_SERVICE_RUN"
        elif [ -f "$FAKE_DIR/lock.json" ]; then
          jq -j '.data.run // ""' "$FAKE_DIR/lock.json"
        fi
        ;;
      *jsonpath*)
        # Before "-o json", since "-o jsonpath" holds "-o json" as a substring.
        # get pod -l job-name=runner -o jsonpath: the runner Job's pod name(s), from the file
        # reset_fake writes (one per line); the two-pod refusal case writes two. Any other jsonpath
        # is print_resources', answered with the runner container's requests and limits.
        if [ "$sel" = job-name=runner ]; then
          [ ! -f "$FAKE_DIR/runner-pods" ] || cat -- "$FAKE_DIR/runner-pods"
        else
          printf '%s\trunner: requests {"cpu":"8"}, limits {"cpu":"8"}\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)"
        fi
        ;;
      *"-o json"*)
        if [[ $sel == job-name=scratch-sql-* ]]; then
          name=${sel#job-name=} code=0
          ! scratch_failed "$name" || code=1
          jq -n --arg n "$name-p4k2x" --argjson c "$code" '{items: [{metadata: {name: $n},
            status: {phase: (if $c == 0 then "Succeeded" else "Failed" end), containerStatuses: [{name: "scratch-sql", state: {terminated: {exitCode: $c}}}]}}]}'
          exit 0
        fi
        if [[ $sel == job-name=recall-* ]]; then
          name=${sel#job-name=}
          recall_end "$name"
          if [ "$code" = unstarted ]; then
            jq -n --arg n "$name-r8m2c" '{items: [{metadata: {name: $n},
              status: {phase: "Pending", containerStatuses: [{name: "recall", state: {waiting: {reason: "CreateContainerConfigError"}}}]}}]}'
          elif [ "$code" = waiting ]; then
            jq -n --arg n "$name-r8m2c" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "recall", state: {running: {startedAt: "2026-12-23T01:00:00Z"}}}]}}]}'
          else
            jq -n --arg n "$name-r8m2c" --argjson c "$code" --arg s "$started" --arg e "$ended" '{items: [{metadata: {name: $n},
              status: {phase: (if $c == 0 then "Succeeded" else "Failed" end),
                containerStatuses: [{name: "recall", state: {terminated: {exitCode: $c, reason: (if $c == 0 then "Completed" else "Error" end),
                  startedAt: $s, finishedAt: $e}}}]}}]}'
          fi
          exit 0
        fi
        # A migrate Job's pod, its container ended with FAKE_MIGRATE_FAIL's text as its termination
        # message.
        if [[ $sel == job-name=migrate-* ]]; then
          name=${sel#job-name=}
          if [ -z "${FAKE_MIGRATE_POD_GONE:-}" ]; then
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text)" '{items: [{metadata: {name: $n},
              status: {phase: "Failed", containerStatuses: [{name: "envoy-dispatch", state: {terminated: {exitCode: 1, message: $m}}}]}}]}'
          elif migrate_ended "$name"; then
            echo '{"items": []}'
          else
            jq -n --arg n "$name-x2b7q" --arg m "$(migrate_fail_text)" '{items: [{metadata: {name: $n},
              status: {phase: "Running", containerStatuses: [{name: "envoy-dispatch", state: {waiting: {reason: "CrashLoopBackOff"}},
                lastState: {terminated: {exitCode: 1, message: $m}}}]}}]}'
          fi
          exit 0
        fi
        file=$FAKE_DIR/pods.json
        if [[ $sel =~ dispatch-loadtest/role=([a-z-]+) ]]; then
          file=$FAKE_DIR/pods.role.${BASH_REMATCH[1]}.json
          [ -f "$file" ] || file=$FAKE_DIR/pods-empty.json
        fi
        # kubectl get's own -o json List holds an empty resourceVersion, whatever the API's list held.
        jq '.metadata.resourceVersion = ""' "$file"
        ;;
      # up's wait for the hub's claims (hub_claims_wait): the claim the StatefulSet makes for each
      # pod FAKE_HUB_PVCS names (space-separated; unset, every hub pod; empty, none), its pod's name
      # carrying the run's prefix.
      *" get pvc -l "*" -o name")
        for p in ${FAKE_HUB_PVCS-nats-0 nats-1 nats-2}; do echo "persistentvolumeclaim/nats-js-$fake_p$p"; done
        ;;
      # The drive's and the restore's pods while their Jobs last (the fake create below writes
      # each, its delete removes it).
      *"-o name"*)
        if [[ $sel == *dispatch-loadtest/role=drive ]]; then
          [ ! -f "$FAKE_DIR/pods.role.drive.json" ] || echo pod/drive-x7k2p
        elif [[ $sel == *dispatch-loadtest/role=restore ]]; then
          [ ! -f "$FAKE_DIR/pods.role.restore.json" ] || echo pod/restore-q8x4m
        fi
        ;;
      *"-o wide"*) printf 'NAME     READY   STATUS\n%s   1/1     Running\n' "$(head -n1 "$FAKE_DIR/runner-pods" 2>/dev/null || echo runner)" ;;
      *) echo "No resources found in $FAKE_NS namespace." >&2 ;;
    esac
    ;;
  create)
    read_input
    if grep -q dispatch-loadtest-lock <<<"$input"; then
      if [ -f "$lockf" ]; then
        echo 'Error from server (AlreadyExists): configmaps "dispatch-loadtest-lock" already exists' >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$lockf"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: drive$' <<<"$input"; then
      # The drive's Job (manifests/drive.yaml), told from the runner's, which is a Job too, by its
      # role label: kept in created.yaml, and its one pod, drive-x7k2p, running until the Job is
      # deleted. AlreadyExists when a previous drive Job was left behind. drive-job.log holds
      # "create LINE SECONDS": the call's line in kubectl.log and its epoch second, with its
      # fraction.
      if [ -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo 'Error from server (AlreadyExists): jobs.batch "drive" already exists' >&2
        exit 1
      fi
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      jq -n '{items: [{metadata: {name: "drive-x7k2p", labels: {"dispatch-loadtest/role": "drive"}},
        spec: {nodeName: "node-2", containers: [{name: "drive", image: "example.io/x@sha256:00", resources: {}}]},
        status: {phase: "Running", containerStatuses: [{name: "drive", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.drive.json"
      printf 'create %s %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" "$EPOCHREALTIME" >>"$FAKE_DIR/drive-job.log"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: restore$' <<<"$input"; then
      # The restore Job (manifests/restore.yaml): kept in created.yaml, and its one pod,
      # restore-q8x4m, running until the Job is deleted, unless FAKE_RESTORE_NO_POD leaves it
      # pending. restore-job.log holds "create LINE", the call's line in kubectl.log.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      [ -n "${FAKE_RESTORE_NO_POD:-}" ] ||
        jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}},
          spec: {nodeName: "node-3", containers: [{name: "restore", image: "example.io/x@sha256:00", resources: {}}]},
          status: {phase: "Running", containerStatuses: [{name: "restore", restartCount: 0, lastState: {}}]}}]}' >"$FAKE_DIR/pods.role.restore.json"
      printf 'create %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: scratch-sql$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/sq.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/scratch-sql.yaml"
      printf '%s %s\n' "$(job_line)" "$(scratch_args "$name" | paste -sd' ')" >>"$FAKE_DIR/scratch-sql-calls"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: catalog$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/catalog.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/catalog-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: recall$' <<<"$input"; then
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      printf '%s\n' "$input" >"$FAKE_DIR/recall.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create job %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
      fake_clock >"$FAKE_DIR/recall.$name.created"
      recall_run "$name" || { echo "fake kubectl create: the recall Job $name holds no command, mount or ConfigMap the fake reads" >&2; exit 1; }
    elif jq -e '.kind == "ConfigMap" and .metadata.labels["dispatch-loadtest/role"] == "recall"' <<<"$input" >/dev/null 2>&1; then
      name=$(jq -r .metadata.name <<<"$input")
      mkdir -p "$FAKE_DIR/recall-cm.$name"
      while IFS= read -r key; do
        jq -j --arg k "$key" '.data[$k]' <<<"$input" >"$FAKE_DIR/recall-cm.$name/$key"
      done < <(jq -r '.data | keys[]' <<<"$input")
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
      printf 'create configmap %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
    elif grep -q '^kind: Job$' <<<"$input" && grep -qE '^ +dispatch-loadtest/role: migrate(-probe)?$' <<<"$input"; then
      # The migrate step's Jobs (manifests/migrate-probe.yaml, dispatch-migrate.yaml), kept by name;
      # AlreadyExists while an earlier one of the name is left.
      name=$(awk '$1 == "name:" { print $2; exit }' <<<"$input")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        echo "Error from server (AlreadyExists): jobs.batch \"$name\" already exists" >&2
        exit 1
      fi
      printf '%s\n' "$input" >"$FAKE_DIR/job.$name.yaml"
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/jobs.yaml"
      rm -f "$FAKE_DIR/job.$name.polls"
      printf 'create %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      [ "$name" != migrate-dispatch ] || : >"$FAKE_DIR/seed-migrated"
    else
      # Every other create is the runner Job's (apply_manifest runner.yaml create -f -), kept as an
      # apply's render is kept in applied.yaml.
      printf '%s\n---\n' "$input" >>"$FAKE_DIR/created.yaml"
    fi
    ;;
  apply)
    # FAKE_APPLY_FAIL=NAME: an apply of manifests/NAME (its first line is `# NAME: ...`) fails with
    # the first line left in FAKE_DIR/apply-errors, which it uses up. Each apply that goes through
    # adds its first line to FAKE_DIR/applies-ok.log.
    read_input
    if [ -n "${FAKE_APPLY_FAIL:-}" ] && [[ $input == "# $FAKE_APPLY_FAIL:"* ]] && [ -s "$FAKE_DIR/apply-errors" ]; then
      head -n1 "$FAKE_DIR/apply-errors" >&2
      sed -i 1d "$FAKE_DIR/apply-errors"
      exit 1
    fi
    printf '%s\n' "$input" >>"$FAKE_DIR/applied.yaml"
    printf -- '---\n' >>"$FAKE_DIR/applied.yaml"
    head -n1 <<<"$input" >>"$FAKE_DIR/applies-ok.log"
    ;;
  delete)
    if [[ " $* " == *" delete job migrate-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      if [ -f "$FAKE_DIR/job.$name.yaml" ]; then
        rm -f "$FAKE_DIR/job.$name.yaml" "$FAKE_DIR/job.$name.polls"
        printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/job-events.log"
      fi
      exit 0
    fi
    if [[ " $* " == *" delete job scratch-sql-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      rm -f "$FAKE_DIR/sq.$name.yaml"
      printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/scratch-sql-events"
      exit 0
    fi
    if [[ " $* " == *" delete job catalog-"* ]]; then
      name=$(awk '{ for (i = 1; i < NF; i++) if ($i == "job") { print $(i + 1); exit } }' <<<"$*")
      rm -f "$FAKE_DIR/catalog.$name.yaml"
      printf 'delete %s %s\n' "$name" "$(job_line)" >>"$FAKE_DIR/catalog-events"
      exit 0
    fi
    if [[ " $* " =~ \ delete\ (job|configmap)\ (recall-[^ ]+)\  ]]; then
      kind=${BASH_REMATCH[1]} name=${BASH_REMATCH[2]}
      if [ "$kind" = job ]; then rm -rf "$FAKE_DIR/recall.$name".* "$FAKE_DIR/recall-work.$name"; else rm -rf "$FAKE_DIR/recall-cm.$name"; fi
      printf 'delete %s %s %s\n' "$kind" "$name" "$(job_line)" >>"$FAKE_DIR/recall-events"
      exit 0
    fi
    # The drive's Job, by the run's and the role's labels: its pod goes with it, and drive-job.log
    # holds "delete LINE" as it holds the create.
    if [[ $sel == *,dispatch-loadtest/role=drive ]]; then
      rm -f "$FAKE_DIR/pods.role.drive.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/drive-job.log"
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=restore ]]; then
      rm -f "$FAKE_DIR/pods.role.restore.json"
      printf 'delete %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/restore-job.log"
      exit 0
    fi
    # FAKE_KILL_REMOVES: a pod deleted by name (replay-mix --kill-at) is gone from every listing
    # after it, as a pod no Deployment replaces is.
    if [ -n "${FAKE_KILL_REMOVES:-}" ] && [ -z "$sel" ] && [[ " $* " == *" delete pod "* ]]; then
      pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "pod") { print $(i + 1); exit } }' <<<"$*")
      for f in "$FAKE_DIR"/pods.json "$FAKE_DIR"/pods.role.*.json; do
        jq --arg p "$pod" '.items |= map(select(.metadata.name != $p))' "$f" >"$f.new" && mv -- "$f.new" "$f"
      done
      exit 0
    fi
    if [[ $sel == *,dispatch-loadtest/role=dispatch ]]; then
      printf 'delete-dispatch %s\n' "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/dispatch-delete.log"
      exit 0
    fi
    run=${sel#dispatch-loadtest/run=}
    if [ -f "$lockf" ] && [ "$(jq -r .data.run "$lockf")" = "$run" ]; then
      rm -f "$lockf"
    fi
    ;;
  exec)
    # FAKE_RUNNER_EXEC_FAIL=FILE: once FILE exists, every exec into the runner pod fails the way
    # kubectl answers an exec into a pod that has gone -- the reads of a job's .rc and .log and
    # the kill by its recorded pid alike, so nothing of that pod can be read or killed any more.
    if [ -n "${FAKE_RUNNER_EXEC_FAIL:-}" ] && [ -f "$FAKE_RUNNER_EXEC_FAIL" ] && [ "$ctr" = runner ]; then
      echo 'error: cannot exec into a container in a completed pod; current phase is Failed' >&2
      exit 1
    fi
    # A recall Job's pod: an exec runs here with its /work/check mapped to the pod's, which the fake
    # cp fills; once it has made /work/check/ready, a pod waiting for its binary runs.
    recall_re=' exec (recall-[0-9a-f]+)-r8m2c -c recall '
    if [[ " $* " =~ $recall_re ]]; then
      name=${BASH_REMATCH[1]}
      if [ ! -f "$FAKE_DIR/recall.$name.yaml" ]; then
        echo "Error from server (NotFound): pods \"$name-r8m2c\" not found" >&2
        exit 1
      fi
      "${cmd[@]//\/work\/check/$FAKE_DIR/recall-work.$name}" || exit $?
      recall_end "$name"
      [ "$code" != waiting ] || [ ! -e "$FAKE_DIR/recall-work.$name/ready" ] || recall_run "$name"
      exit 0
    fi
    # The drive's pod, drive-x7k2p: its sampling stream gives one block of the drive's container
    # (memory.max 8Gi) and then stays open; every other exec runs here as it would there, with each
    # /work of its arguments mapped to FAKE_DIR/drive/work, which the fake cp fills. So the start
    # runs cluster.sh's own script on its standard input, and the job it starts is the run's fake
    # loadgen open-docs, whose pid, log and exit status files are the ones cluster.sh then reads and
    # signals.
    drive_re=' exec (-i )?(drive-[a-z0-9]+) -c '
    if [[ " $* " =~ $drive_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.drive.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      case $c in
        "sh -c while :; do"*)
          printf 'usage_usec 2000000\nthrottled_usec 0\ncpu_max 400000 100000\nmemory_current 1073741824\ninactive_file 4096\nmemory_max 8589934592\nend\n'
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
          exit 0
          ;;
      esac
      mkdir -p "$FAKE_DIR/drive/work"
      "${cmd[@]//\/work/$FAKE_DIR/drive/work}"
      exit $?
    fi
    # The restore's pod, restore-q8x4m. On the copy's Postgres pod the one exec is loadgen restore
    # with the copy's DSN on its standard input: the fake records the command (restore-runs) and that
    # input (restore-stdin) in place of loadgen. FAKE_RESTORE=refuse answers as loadgen refuses a
    # changed part, naming it; otherwise it records the source as loadgen does (restore-source, which
    # the fake psql reads), its snapshot FAKE_RESTORE_SNAPSHOT or 2026-12-19T03:00:00.123456Z and its
    # restore's start 2026-12-19T10:00:00Z. A script that gives psql its login (pq), the restore of a
    # database outside the pod and the SQL pod's, runs here as that pod runs it, with each /work of
    # its arguments mapped to FAKE_DIR/restore/work, its loadgen the run's fake one and its psql the
    # fake below.
    restore_re=' exec (-i )?(restore-[a-z0-9]+) -c '
    if [[ " $* " =~ $restore_re ]]; then
      if [ ! -f "$FAKE_DIR/pods.role.restore.json" ]; then
        echo "Error from server (NotFound): pods \"${BASH_REMATCH[2]}\" not found" >&2
        exit 1
      fi
      if [[ $c == *"pq() {"* ]]; then
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
        mkdir -p "$FAKE_DIR/restore/work"
        "${cmd[@]//\/work/$FAKE_DIR/restore/work}"
        exit $?
      fi
      # The seed's carrier's reads and moves in /work/seed, run there as the pod runs them;
      # FAKE_SEED_EXEC_FAIL answers each as a kube identity that may not exec into the pod.
      if [[ " ${cmd[*]} " == *" /work/seed"* ]]; then
        if [ -n "${FAKE_SEED_EXEC_FAIL:-}" ]; then
          echo "Error from server (Forbidden): pods \"${BASH_REMATCH[2]}\" is forbidden: User \"system:serviceaccount:builds:issue\" cannot create resource \"pods/exec\" in API group \"\"" >&2
          exit 1
        fi
        mkdir -p "$FAKE_DIR/restore/work"
        "${cmd[@]//\/work/$FAKE_DIR/restore/work}"
        exit $?
      fi
      printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/restore-runs"
      cat >"$FAKE_DIR/restore-stdin"
      if [ "${FAKE_RESTORE:-}" = refuse ]; then
        echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
        exit 1
      fi
      jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "${cmd[5]:-}" \
        '{kind: "dump", snapshot_time: $s, build_started_at: "2026-12-19T10:00:00Z", dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
      echo "restore: restored the dump; the copy's source: $(cat "$FAKE_DIR/restore-source")"
      exit 0
    fi
    case $c in
      # What each stand-in served (stand_in_served, STAND_IN_SERVED_ROUTE), read from a Dispatch
      # pod: each key the stand-in at that host serves, 10 answers more at each read of that host
      # (FAKE_DIR/served-<host> counts them), and, more at each read, FAKE_SERVED_REFUSED refusals
      # for the file store's, FAKE_SERVED_ABANDONED abandoned calls for the answerer's and
      # FAKE_SERVED_FAILED_PUBLISHES failed publishes for the Legion daemons'; a host
      # FAKE_SERVED_DOWN names is not reached, and one FAKE_SERVED_NO_ABANDONED names answers no
      # abandoned count.
      *"curl -fsS"*"/loadgen/served")
        served_host=${cmd[-1]#*://}
        served_host=${served_host%%[.:]*}
        if [[ " ${FAKE_SERVED_DOWN:-} " == *" $served_host "* ]]; then
          echo "curl: (7) Failed to connect to $served_host" >&2
          exit 7
        fi
        served_n=0
        [ ! -f "$FAKE_DIR/served-$served_host" ] || served_n=$(cat "$FAKE_DIR/served-$served_host")
        served_n=$((served_n + 1))
        echo "$served_n" >"$FAKE_DIR/served-$served_host"
        case $served_host in
          stub-chat) served_keys='chat model_gateway' ;;
          stub-merge-window) served_keys=merge_window ;;
          stub-identity) served_keys=identity ;;
          stub-broker) served_keys=secrets_broker ;;
          stub-embed) served_keys='embed embed_documents' ;;
          stub-legion) served_keys=legion ;;
          storage) served_keys=file_store ;;
          *) served_keys=unknown ;;
        esac
        no_abandoned=false
        [[ " ${FAKE_SERVED_NO_ABANDONED:-} " != *" $served_host "* ]] || no_abandoned=true
        jq -cn --arg keys "$served_keys" --argjson n "$served_n" --argjson r "${FAKE_SERVED_REFUSED:-0}" \
          --argjson ab "${FAKE_SERVED_ABANDONED:-0}" --argjson fp "${FAKE_SERVED_FAILED_PUBLISHES:-0}" --argjson none "$no_abandoned" \
          '[$keys | split(" ")[] | {(.): ({alive: true, answered: (10 * $n), refused: (if . == "file_store" then $r * $n else 0 end),
            abandoned: (if . == "chat" then $ab * $n else 0 end), failed_publishes: (if . == "legion" then $fp * $n else 0 end)}
            | if $none then del(.abandoned) else . end)}] | add'
        ;;
      # The Legion daemons' stand-in told what to publish (stub_legion_publishing), from a Dispatch
      # pod: each mode recorded in legion-publishing, with the kubectl.log line it was sent at; the
      # stand-in refuses a mode that begins with FAKE_LEGION_PUBLISHING_FAIL, as it answers 400.
      *"curl -fsS -X POST"*"/loadgen/publishing?mode="*)
        publishing_mode=${cmd[-1]#*\?mode=}
        printf '%s %s\n' "$publishing_mode" "$(wc -l <"$FAKE_DIR/kubectl.log")" >>"$FAKE_DIR/legion-publishing"
        if [ -n "${FAKE_LEGION_PUBLISHING_FAIL:-}" ] && [[ $publishing_mode == "$FAKE_LEGION_PUBLISHING_FAIL"* ]]; then
          echo 'curl: (22) The requested URL returned error: 400' >&2
          exit 22
        fi
        echo "{\"mode\": \"${publishing_mode%%&*}\"}"
        ;;
      # The copy's record in the runner, which replay-mix reads the copy's multiple from:
      # FAKE_COPY_MULTIPLE, 10 unless set.
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" '{schema: 1, multiple: $m}' ;;
      # loadgen legion-settings in the runner (stub_legion_start), which names the Legion stand-in in
      # each project's setting as a signed-in person: each run recorded in legion-settings-runs; it
      # fails, as a refused setting does, where FAKE_LEGION_SETTINGS_FAIL is set.
      *"/work/loadgen legion-settings "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/legion-settings-runs"
        if [ -n "${FAKE_LEGION_SETTINGS_FAIL:-}" ]; then
          echo 'loadgen legion-settings: naming the stand-in in LGB'"'"'s Legion setting answered 403' >&2
          exit 1
        fi
        ;;
      # loadgen delivery-settings in the runner (delivery_settings_give), which gives a copy that
      # holds no delivery settings agent-infra's through Dispatch's own route: each run recorded in
      # delivery-settings-runs; it fails, as a PUT the route refuses does, where
      # FAKE_DELIVERY_SETTINGS_FAIL is set.
      *"/work/loadgen delivery-settings "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/delivery-settings-runs"
        if [ -n "${FAKE_DELIVERY_SETTINGS_FAIL:-}" ]; then
          echo 'loadgen delivery-settings: PUT /api/v1/settings/delivery refused the delivery settings of theorem-labs/agent-infra: 409 {"code":"DELIVERY_SETTINGS_ACCESS"}' >&2
          exit 1
        fi
        echo 'delivery-settings: the copy held no delivery settings: gave those of theorem-labs/agent-infra' >&2
        ;;
      # The file store's stand-in's certificate, which it writes once it holds its port.
      "cat /work/stub-file-store/cert.pem") printf -- '-----BEGIN CERTIFICATE-----\nc3RvcmU=\n-----END CERTIFICATE-----\n' ;;
      # A prewarm step's poll of a fresh connection to the copy's database (# prewarm-ready), which
      # prints the time the first one was accepted; each poll's script goes into prewarm-runs.
      *"# prewarm-ready"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        date -u +%Y-%m-%dT%H:%M:%S.%3NZ
        ;;
      # A prewarm step's poll from the restart's request (# prewarm-accepting), which prints the time
      # the instance accepted a fresh connection again after refusing one: 7 s after the poll
      # started; each poll's script goes into prewarm-runs.
      *"# prewarm-accepting"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        date -u -d '+7 seconds' +%Y-%m-%dT%H:%M:%S.%3NZ
        ;;
      # loadgen hnsw-count on the DSN the runner composes, each call's script into hnsw-runs. With
      # FAKE_HNSW=refuse a count with -compare refuses, naming the index, as loadgen does one whose
      # bytes or distinct indexed values at the multiple are below 0.9 times the multiples' ratio
      # times its count at multiple 1; with FAKE_HNSW=fail-m1 the count at multiple 1 fails. The
      # count at multiple 1, prepare's on its 1x clone beside the copy's multiply, holds until the
      # copy's last step has started (copy-rank-copy in runner-starts, at most 30 s), as a graph
      # build at multiple 1 can outlast the multiply, so a count at ten times before the join comes
      # first. A count writes its -out file in the runner: embeddings' graph, the largest, and two
      # meaning graphs, meaning_vectors_p1_hnsw the larger, each at the multiple's times its bytes.
      *"/work/loadgen hnsw-count "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/hnsw-runs"
        if [[ $c == *" -multiple 1 "* ]]; then
          for _ in $(seq 300); do
            ! grep -q '^copy-rank-copy ' "$FAKE_DIR/runner-starts" 2>/dev/null || break
            read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
          done
          if [ "${FAKE_HNSW:-}" = fail-m1 ]; then
            echo 'loadgen hnsw-count: reading meaning_vectors_p0_hnsw: canceling statement due to statement timeout' >&2
            exit 1
          fi
        fi
        if [ "${FAKE_HNSW:-}" = refuse ] && [[ $c == *" -compare "* ]]; then
          echo 'loadgen hnsw-count: index meaning_vectors_p0_hnsw holds 81234567 bytes at multiple 12, below 0.9 x 12 times its 9000000 bytes at multiple 1' >&2
          exit 1
        fi
        hnsw_out=${c##* -out }
        hnsw_out=${hnsw_out%%[[:space:]]*}
        hnsw_m=${c##* -multiple }
        hnsw_m=${hnsw_m%%[[:space:]]*}
        mkdir -p "$FAKE_DIR/runner${hnsw_out%/*}"
        jq -n --argjson m "$hnsw_m" '{multiple: $m, database: "dispatch", indexes: [
          {name: "public.embeddings_embedding_hnsw_idx", table: "public.embeddings", meaning: false, bytes: (90000000 * $m)},
          {name: "public.meaning_vectors_p0_hnsw", table: "public.meaning_vectors_p0", meaning: true, bytes: (9000000 * $m)},
          {name: "public.meaning_vectors_p1_hnsw", table: "public.meaning_vectors_p1", meaning: true, bytes: (12000000 * $m)}]}' >"$FAKE_DIR/runner$hnsw_out"
        echo 'loadgen hnsw-count: 3 HNSW indexes of embeddings and of meaning_vectors partitions counted'
        ;;
      "/work/loadgen prewarm-report "*) printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs" ;;
      # loadgen prewarm-rate of a step's prewarm-log.txt, each call into prewarm-runs; it writes its
      # -out file, its passes' read bytes 4 GB, its last pass line at 10:20 and its rate 2 MB/s, and
      # with FAKE_PREWARM_RATE_NONE exits 1, as loadgen does when no pass ended.
      "/work/loadgen prewarm-rate "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/prewarm-runs"
        graph_out=${c##* -out }
        mkdir -p "$FAKE_DIR/runner${graph_out%/*}"
        if [ -n "${FAKE_PREWARM_RATE_NONE:-}" ]; then
          printf '{"passes": []}\n' >"$FAKE_DIR/runner$graph_out"
          exit 1
        fi
        printf '{"form": "pass-end", "passes": [{"partitions": 2}], "totals": {"read_bytes": 4000000000}, "first_pass_start": "2026-12-22T10:00:01Z", "last_pass_end": "2026-12-22T10:20:00Z", "rate_bytes_per_s": 2000000}\n' >"$FAKE_DIR/runner$graph_out"
        ;;
      "cat /work/steps/"*"/prewarm-rate"*.json) cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      # Which step runs, written as each replay-mix step starts (steps-current keeps each): where
      # FAKE_YIELD_AT_CURRENT names that step, the campaign's yield of it follows at once.
      'sh -c printf "%s\n" "$1" >/work/steps/current sh '*)
        mkdir -p "$FAKE_DIR/runner/work/steps/${cmd[4]}"
        printf '%s\n' "${cmd[4]}" | tee "$FAKE_DIR/runner/work/steps/current" >>"$FAKE_DIR/steps-current"
        [ "${FAKE_YIELD_AT_CURRENT:-}" != "${cmd[4]}" ] || : >"$FAKE_DIR/runner/work/steps/${cmd[4]}/yield"
        ;;
      # The issue pod's answer to calibrate's pause: once the runner holds the pause file, the next
      # look for the profile made again finds FAKE_CALIBRATE_PROFILE there, as the issue pod copies
      # it in; with none set, no profile ever comes.
      "test -e /work/steps/calibrate/profile.json")
        if [ -n "${FAKE_CALIBRATE_PROFILE:-}" ] && [ -e "$FAKE_DIR/runner/work/steps/calibrate/paused" ]; then
          cp -- "$FAKE_CALIBRATE_PROFILE" "$FAKE_DIR/runner/work/steps/calibrate/profile.json"
        fi
        [ -e "$FAKE_DIR/runner${cmd[2]}" ] || exit 1
        ;;
      "cat /work/steps/calibrate/profile.json") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      # The yield file of a step past 60 minutes, and a stale window-end file removed before it runs.
      "test -e /work/steps/"*) [ -e "$FAKE_DIR/runner${cmd[2]}" ] || exit 1 ;;
      "rm -f -- /work/steps/"*) rm -f -- "$FAKE_DIR/runner${cmd[3]}" ;;
      # loadgen graph-walkable run in the exec (graph_walkable_script's script), as
      # graph_walkable_fake answers it; one started as a runner job is the start's, below.
      "sh -c # graph-walkable"*)
        graph_walkable_fake "$c"
        exit $?
        ;;
      # loadgen neighbour-seed on the DSN the runner composes, each call's script into neighbour-runs.
      *"/work/loadgen neighbour-seed "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/neighbour-runs"
        echo 'loadgen neighbour-seed: made loadtest_neighbour_broker and loadtest_neighbour_daemons'
        ;;
      # loadgen neighbour-drive's line once its schedule starts, which the replay waits for.
      "grep -qF neighbour-drive: driving"*) ;;
      "cat /work/copy/copy.json") jq -cn --argjson m "${FAKE_COPY_MULTIPLE:-10}" '{schema: 1, copy_id: "copy-20261219T030000Z", multiple: $m}' ;;
      "cat /work/copy/hnsw-m10.json") cat -- "$FAKE_DIR/runner/work/copy/hnsw-m10.json" ;;
      # shape's read of the measured replay's search p95 of its request lines, FAKE_SEARCH_P95 or 0.8 s.
      "cat /work/steps/shape/judge-input.json") jq -cn --argjson p "${FAKE_SEARCH_P95:-0.8}" '{request_line_p95: {search: $p}}' ;;
      # A replay's meta.json in the runner, where loadgen run writes its window as it opens: the fake
      # runner's file, or cat's failure where it holds none.
      "cat /work/steps/"*"/meta.json") cat -- "$FAKE_DIR/runner${cmd[1]}" ;;
      "test -s /work/copy/hnsw-m1.json") [ -z "${FAKE_HNSW_M1_MISSING:-}" ] || exit 1 ;;
      # prepare's loadgen job-files of the copy's step directory: the call's arguments into
      # job-files-runs and one framed line.
      'sh -c cd /work/copy '*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        printf 'loadtest-file %s prepare.json begin 0 %s 0\nloadtest-file %s prepare.json end\n' \
          "${cmd[4]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[4]:-run}"
        ;;
      # The copy target guard (copy_guard): the runner's sh composes the DSN of DSN_DBNAME and runs
      # loadgen copy -check-target. The fake answers it in place of loadgen. FAKE_GUARD=broker
      # refuses the guard on dispatch, FAKE_RANK_GUARD=broker the one on the ranking copy
      # (DSN_DBNAME=dispatch_rank), naming broker as the guard refuses a database that still holds
      # it; any other value passes. Each call is recorded so a part sees it ran.
      *"copy -check-target"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/guard-runs"
        guard_kind=${FAKE_GUARD:-pass}
        [[ $c != *DSN_DBNAME=dispatch_rank* ]] || guard_kind=${FAKE_RANK_GUARD:-pass}
        if [ "$guard_kind" = broker ]; then
          echo 'loadgen copy: refusing Cloud SQL clone: database "broker" still exists (INFRA-7289 deletes every database but dispatch and the system ones before the copy)' >&2
          exit 1
        fi
        exit 0
        ;;
      # start --reuse-copy's completeness check (reuse_check_complete): loadgen copy -check-complete
      # reads the clone's public.loadtest_copy_progress and exits 0 only when its -copy-id is a
      # complete copy. The fake answers it in place of loadgen, recording the call with its copy-id.
      # FAKE_REUSE=foreign refuses (the copy-id is not the clone's complete copy); any other value
      # passes.
      *"copy -check-complete"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/reuse-checks"
        if [ "${FAKE_REUSE:-pass}" = foreign ]; then
          echo 'loadgen copy: copy-id is not a complete copy in public.loadtest_copy_progress (a foreign or unfinished copy)' >&2
          exit 1
        fi
        exit 0
        ;;
      # replay-mix: loadgen fleet-peers reads the copy's server_processes for fleet.json. The fake
      # records the call; its script composes the DSN but carries no credential on a command line.
      *"/work/loadgen fleet-peers"*)
        printf '%s\n' "$c" >>"$FAKE_DIR/fleet-peers-runs"
        ;;
      'sh -c umask 077; IFS= read -r token'*)
        IFS= read -r service
        [ -n "$service" ] || exit 1
        ;;
      # cluster.sh copy step 2: the clone's ranking through dispatch-rank. The runner reads the
      # ranking copy's DSN on standard input and runs loadgen copy -rank -rank-side clone, then
      # touches the step dir's marker so copy --resume skips it; the fake records the call and the
      # marker without running loadgen.
      *"copy -rank -rank-side clone"*)
        printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/rank-clone-runs"
        : >"$FAKE_DIR/rank-clone-done"
        exit 0
        ;;
      # cluster.sh copy --resume's read of the step dir's clone-ranking marker (copy_rank_clone_done).
      'sh -c test -e "$1" sh '*)
        [ -f "$FAKE_DIR/rank-clone-done" ]
        exit $?
        ;;
      # loadgen copy -mark-ready T on the runner's copy.json (prepare's write of the copy's ready
      # time), each call into mark-ready-runs: as loadgen's, it writes T as ready_at once and
      # refuses a copy.json that holds one already, naming it.
      *"/work/loadgen copy -mark-ready "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/mark-ready-runs"
        mark_at=${c##*-mark-ready }
        mark_at=${mark_at%% *}
        mark_file=$FAKE_DIR/runner/work/copy/copy.json
        mark_was=$(jq -r '.ready_at // empty' "$mark_file" 2>/dev/null) || mark_was=""
        if [ -n "$mark_was" ]; then
          echo "loadgen copy: copy.json's ready_at is $mark_was already: a copy records the time it is ready once, so $mark_at is not written" >&2
          exit 1
        fi
        mkdir -p "${mark_file%/*}"
        { cat -- "$mark_file" 2>/dev/null || echo '{}'; } | jq --arg t "$mark_at" '.ready_at = $t' >"$mark_file.tmp" && mv -- "$mark_file.tmp" "$mark_file"
        ;;
      "sh -c while :; do"*)
        if [ -n "${FAKE_SAMPLE:-}" ]; then
          printf 'usage_usec 123456\nthrottled_usec 0\ncpu_max 1600000 100000\nmemory_current 1048576\ninactive_file 4096\nmemory_max 34359738368\nend\n'
        else
          # Keep the idle exec stream open on a read/write FIFO without a child.
          # sample_role_once sends TERM to this PID when parse_samples stops reading.
          while [ -d "$FAKE_DIR" ]; do
            read -r -t 1 || :
          done <>"$FAKE_DIR/sample-hold"
        fi
        ;;
      # A runner job's start (runner_start). One started with the copy's credentials (-c) runs the
      # runner's own script here, on the fake runner's /work with this call's standard input, so
      # the script itself writes the credentials and its job's EXIT trap removes them; the job it
      # starts is credential_reader, in place of the loadgen command the start line names.
      # FAKE_RUNNER_EXEC_FAIL_AT_START: the pod goes away once the job runs in it, so the start is
      # the last exec of the runner that answers, and a step has nothing left but its wait.
      "sh -c name="*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/runner-starts"
        # The copy's ranking marks the copy ready in the runner's copy.json, as loadgen's does, once,
        # at the time it ranks, but with -defer-ready.
        if [[ $c == *"/work/loadgen copy -rank -rank-side copy "* && $c != *" -defer-ready "* ]]; then
          rank_file=$FAKE_DIR/runner/work/copy/copy.json
          mkdir -p "${rank_file%/*}"
          { cat -- "$rank_file" 2>/dev/null || echo '{}'; } | jq --arg t "$(date -u +%Y-%m-%dT%H:%M:%S.%3NZ)" '.ready_at //= $t' >"$rank_file.tmp" &&
            mv -- "$rank_file.tmp" "$rank_file"
        fi
        if [[ $c == *"/work/loadgen mix-credentials "* ]]; then
          printf '%s\n' "$c" >>"$FAKE_DIR/mix-credentials-runs"
        fi
        if [[ ${cmd[2]} == *'read -r v'* ]]; then
          mkdir -p "$FAKE_DIR/runner/work"
          # The directory the start claims is in its script (runner_start -c DIR), and it is the
          # one the job's -…-file flags name.
          [[ ${cmd[2]} =~ secrets=\'(/work/secrets/[A-Za-z0-9._-]+)\' ]] || { echo "fake kubectl exec: a start given credentials names no directory: $c" >&2; exit 1; }
          claimed=${BASH_REMATCH[1]}
          flags_name_dir "$claimed" "${cmd[@]:5}" || exit 1
          sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "${cmd[4]}" \
            sh -c "$credential_reader" sh "${cmd[4]}" "$FAKE_DIR/runner$claimed" "$FAKE_DIR/runner-credentials" || exit $?
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_START:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        # loadgen run's warm-up as the fake honours it: given -warmup-end-file, it ends at that file
        # where the runner holds it as the run starts (ended_by file), else at -warmup (bound), and
        # the step's summary.json records it; a run given no such file records none. Given
        # -window-end-file, the run keeps the file's name (window-end-files/<job>), and its exit
        # status waits for the file (the cat of its .rc below).
        if [ "${cmd[5]:-} ${cmd[6]:-}" = "/work/loadgen run" ]; then
          end_file="" warm_min="" warm_max="" prev="" window_end=""
          for a in "${cmd[@]:7}"; do
            case $prev in
              -warmup-end-file) end_file=$a ;;
              -warmup-min) warm_min=${a%s} ;;
              -warmup) warm_max=${a%s} ;;
              -window-end-file) window_end=$a ;;
            esac
            prev=$a
          done
          if [ -n "$end_file" ]; then
            by=bound ended=2026-12-22T12:00:00Z
            [ ! -e "$FAKE_DIR/runner$end_file" ] || by=file ended=2026-12-22T10:41:00Z
            jq --arg by "$by" --arg e "$ended" --argjson min "$warm_min" --argjson max "$warm_max" \
              '.warmup = {start: "2026-12-22T10:00:00Z", end: $e, ended_by: $by, min_s: $min, max_s: $max}' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp"
          else
            jq 'del(.warmup)' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp"
          fi
          jq 'del(.window)' "$FAKE_DIR/summary.tmp" >"$FAKE_DIR/stepdir/summary.json" && rm -f -- "$FAKE_DIR/summary.tmp"
          if [ -n "$window_end" ]; then
            mkdir -p "$FAKE_DIR/window-end-files"
            printf '%s\n' "$window_end" >"$FAKE_DIR/window-end-files/${cmd[4]}"
          fi
        fi
        # A graph wait started as a runner job (the step past 60 minutes): graph_walkable_fake answers
        # it at once, its exit status the job's (graph-jobs/<job>.rc), but for the step
        # FAKE_GRAPH_HOLD names, whose wait runs on (graph-jobs/<job>.held) until a stop ends it.
        if [[ ${cmd[7]:-} == *"/work/loadgen graph-walkable "* ]]; then
          mkdir -p "$FAKE_DIR/graph-jobs"
          if [ -n "${FAKE_GRAPH_HOLD:-}" ] && [[ ${cmd[7]} == *" -out /work/steps/$FAKE_GRAPH_HOLD/"* ]]; then
            printf '%s\n' "${cmd[7]}" >"$FAKE_DIR/graph-jobs/${cmd[4]}.held"
          else
            graph_rc=0
            graph_walkable_fake "${cmd[7]}" >/dev/null 2>&1 || graph_rc=$?
            echo "$graph_rc" >"$FAKE_DIR/graph-jobs/${cmd[4]}.rc"
          fi
        fi
        ;;
      # replay_checksum: the runner's own script too, with credential_reader and then the checksum
      # line standing in for loadgen replay-checksum.
      'sh -c secrets=$1; '*)
        if [ "${cmd[5]:-} ${cmd[6]:-}" != "/work/loadgen replay-checksum" ]; then
          echo "fake kubectl exec: unexpected command given the copy's credentials: $c" >&2
          exit 1
        fi
        flags_name_dir "${cmd[4]}" "${cmd[@]:5}" || exit 1
        mkdir -p "$FAKE_DIR/runner/work"
        sh -c "${cmd[2]//\/work/$FAKE_DIR/runner/work}" sh "$FAKE_DIR/runner${cmd[4]}" \
          sh -c "$credential_reader"' && echo "{\"issues\": 1047, \"md5\": \"fakemd5\"}"' \
          sh replay-checksum "$FAKE_DIR/runner${cmd[4]}" "$FAKE_DIR/runner-credentials"
        exit $?
        ;;
      # The job a stop names (runner_stop, runner_wait's bound, typing_stop) and, in a file of
      # its own so that every exact check of runner-stops keeps reading one job name per line,
      # the job a SIGKILL names (runner_wait past its grace).
      # FAKE_RUNNER_EXEC_FAIL_AT_STOP: the pod goes away with that signal, so the stop is the
      # last exec of the runner that answers (the TERM left this pod, and nothing after it does).
      # FAKE_RUNNER_EXEC_FAIL_AT_KILL: the same at the SIGKILL alone -- the TERM is answered and
      # the job ignores it (FAKE_RC_UNTIL_KILL), the SIGKILL reaches the job, and no exec of the
      # runner answers after it, so the exit status that SIGKILL makes the job record is one no
      # read can ever bring back.
      "sh -c pid="*)
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-stops"
        if [[ ${cmd[2]} == *"kill -KILL"* ]]; then
          printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-kills"
          [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_KILL:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        fi
        [ -z "${FAKE_RUNNER_EXEC_FAIL_AT_STOP:-}" ] || : >"$FAKE_RUNNER_EXEC_FAIL"
        # A held graph wait ends on its signal as loadgen's does: gave_up signal, exit 1.
        if [ -f "$FAKE_DIR/graph-jobs/${cmd[4]}.held" ]; then
          held_out=$(<"$FAKE_DIR/graph-jobs/${cmd[4]}.held")
          held_out=${held_out##* -out }
          held_out=${held_out%%[[:space:]]*}
          mkdir -p "$FAKE_DIR/runner${held_out%/*}"
          printf '{"walkable_at": null, "gave_up": "signal"}\n' >"$FAKE_DIR/runner$held_out"
          echo 1 >"$FAKE_DIR/graph-jobs/${cmd[4]}.rc"
          rm -f -- "$FAKE_DIR/graph-jobs/${cmd[4]}.held"
        fi
        ;;
      # replay-prepare: the dump streamed into the Postgres pod, its sha256 there, the restore.
      'sh -c cat >"$1" sh '*) cat >"$FAKE_DIR/pod-dump" ;;
      "sha256sum "*) sha256sum "$FAKE_DIR/pod-dump" ;;
      pg_restore*)
        printf '%s\n' "$c" >>"$FAKE_DIR/restores"
        rm -f "$FAKE_DIR/seed-migrated"
        ;;
      "rm -f /var/lib/postgresql/copy/replay-seed.dump") ;;
      # runner_has: the runner's file (FAKE_DIR/runner, which cp fills) when it passes the test.
      'sh -c test "$1" "$2" && sha256sum "$2" sh '*)
        f=$FAKE_DIR/runner${cmd[5]}
        test "${cmd[4]}" "$f" && sha256sum "$f" || exit 1
        ;;
      # A step's directory and copy-meta file, removed from the runner once copied back.
      "rm -rf /work/steps/"*) ;;
      "rm -rf -- /work/secrets/mix-"*) ;;
      'sh -c rm -f "/work/meta/'*)
        if [ -n "${FAKE_HEAP_KEEP_REMOVE_FAIL:-}" ]; then
          echo 'error: unable to upgrade connection: container not found ("runner")' >&2
          exit 1
        fi
        printf '%s\n' "${cmd[4]}" >>"$FAKE_DIR/runner-heap-kept"
        ;;
      # Browser typing: the step's document list removed from the runner when typing stops. No
      # call writes a credential of the copy there, so a token write would reach the catch-all
      # below and fail the call.
      "rm -f /work/typing/"*) ;;
      # A replay step: the runner's directories, the bundle copied in and verified there.
      "sh -c rm -rf /work/bundle"*) ;;
      "tar -C /work -xf -") cat >/dev/null ;;
      "/work/loadgen replay-verify-bundle "*) echo '{"files": 28}' ;;
      # The listener's 400 answer names the role no claim can name; identity-probes records the
      # container the call names.
      'sh -c printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" |'*)
        printf '%s\n' "$ctr" >>"$FAKE_DIR/identity-probes"
        printf '%s\n%s' '{"error":"role \"-identity-probe\" is no role a claim can name","expected":["role"]}' 400
        ;;
      # A build with the migrate step answers /readyz as cmd/dispatch's readyz.go does: ready, or,
      # with FAKE_READYZ_MISSING, not ready, naming each release prerequisite it waits for as
      # readiness.Check names it.
      *"/readyz")
        if [ -n "${FAKE_READYZ_MISSING:-}" ]; then
          printf '{"ready":false,"missing":["migration 20261222175000_release_pass_receipts","pass parent-status-repair"]}\n'
        else
          printf '{"ready":true,"missing":[]}\n'
        fi
        ;;
      *"/healthz")
        # outbox_publisher is true only for FAKE_OUTBOX_HOLDER's pod (the exec names the pod right
        # after "exec "), so replay-mix --kill outbox-holder finds the lease holder by its /healthz.
        oh_pub=false
        [ -z "${FAKE_OUTBOX_HOLDER:-}" ] || [[ " $* " != *" exec ${FAKE_OUTBOX_HOLDER} "* ]] || oh_pub=true
        printf '{"ok":true,"nats":true,"schema_version":121,"outbox_publisher":%s}\n' "$oh_pub"
        # FAKE_QUIET: two good reads of an idle Dispatch, 40 s apart, after any quiet check's start.
        if [ -n "${FAKE_QUIET:-}" ] && [ -f "$lockf" ]; then
          for at in 2099-01-01T00:00:00.000000Z 2099-01-01T00:00:40.000000Z; do
            printf '{"at":"%s","role":"dispatch","pod":"dispatch-5d9c","container":"envoy-dispatch","usage_usec":5000000,"throttled_usec":0,"cpu_max":"1600000 100000","memory_current":1048576,"inactive_file":0,"memory_max":"34359738368","error":""}\n' \
              "$at" >>"$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$lockf")/cgroup.jsonl"
          done
        fi
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream info "*" --json") echo '{"config":{"num_replicas":3}}' ;;
      # The fixture's marker stream is listed while the fake fixturebuckets has made it and no stream
      # rm has removed it since.
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream ls --names")
        echo ENVOY_NOTIFICATIONS
        [ ! -f "$FAKE_DIR/fixture-marker" ] || echo ENVOY_TEST_FIXTURE
        ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 stream rm ENVOY_TEST_FIXTURE -f") rm -f "$FAKE_DIR/fixture-marker" ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 kv ls --names") echo interests ;;
      "nats --server nats://nats.$FAKE_NS.svc:4222 "*) ;;
      # The store watch's read of each stream's stored bytes (hub_stream_poll): ENVOY_NOTIFICATIONS
      # (discard old at 128,590 MiB) and KV_interests (discard new at 48,424 MiB), each on 3
      # replicas, their bytes FAKE_HUB_STREAMS's first line "B1 B2" (a read takes it, the last
      # repeated), or 1000000 and 2000.
      'sh -c for s in $(nats --server "$1" stream ls --names); '*)
        stream_line='1000000 2000'
        if [ -s "${FAKE_HUB_STREAMS:-}" ]; then
          stream_line=$(head -n1 "$FAKE_HUB_STREAMS")
          [ "$(wc -l <"$FAKE_HUB_STREAMS")" -le 1 ] || sed -i 1d "$FAKE_HUB_STREAMS"
        fi
        read -r stream_a stream_b <<<"$stream_line"
        printf '{\n  "config": {"name": "%s", "num_replicas": 3, "max_bytes": %s, "discard": "%s"},\n  "state": {"bytes": %s}\n}\n' \
          ENVOY_NOTIFICATIONS 134833684480 old "$stream_a" KV_interests 50776440832 new "$stream_b"
        ;;
      # A hub pod's monitoring endpoint (hub_max_file_store): JetStream's max_storage, 192 GiB.
      "wget -qO- http://127.0.0.1:8222/varz") printf '{"jetstream": {"config": {"max_memory": 0, "max_storage": 206158430208}}}\n' ;;
      # A restored seed with no older id map to move.
      *"to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null"*) echo f
        ;;
      *"public.loadtest_replay_ids"*) cat "$FAKE_DIR/replay-ids" ;;
      *"datname = 'dispatch_seed'"*) if [ -f "$FAKE_DIR/seeded" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_seed"*) : >"$FAKE_DIR/seeded" ;;
      *"datname = 'dispatch_replay'"*) if [ -f "$FAKE_DIR/replay-template" ]; then echo 1; else echo 0; fi ;;
      *"rename to dispatch_replay"*) : >"$FAKE_DIR/replay-template" ;;
      *"drop database if exists dispatch_replay"*) rm -f "$FAKE_DIR/replay-template" ;;
      *"to_regclass('pg_catalog.pg_stat_checkpointer')"*) echo f ;;
      *pg_stat_bgwriter*) echo '{"at": "2026-10-28T12:00:00+00:00", "bgwriter": {"buffers_clean": 0, "maxwritten_clean": 0}}' ;;
      *"select version()"*) echo 'PostgreSQL 18.6 (fake)' ;;
      *"show all"*) echo 'max_connections|800|Sets the maximum number of concurrent connections.' ;;
      *"max(version)"*) echo 121 ;;
      # The seed's counts: every key of common.sh's SEED_COUNTS_SQL (FAKE_DIR/seed-counts.sql) is
      # answered only for exactly that query, so a cluster.sh that counts less than stack.sh does
      # writes a seed.meta.json that lacks those counts; any other json_build_object read gets the
      # short object.
      *json_build_object*)
        if [ "${cmd[-1]}" = "$(<"$FAKE_DIR/seed-counts.sql")" ]; then
          echo '{"projects": 4, "issues": 1000, "comments": 2000, "artifacts": 300, "artifact_versions": 900, "ref_targets": 20, "ref_target_versions": 60, "ref_sources": 5, "artifact_refs": 40, "events": 8000}'
        else
          echo '{"projects": 4, "issues": 1000}'
        fi
        ;;
      # The stored-order evidence export: each table's CSV (a quoted field holding a line break and
      # quotes, so a record is not a line), doc_checkpoints with no row and failing for
      # 22222222-..., the issue's events, version 7's markdown as base64, and from a template
      # database (dispatch_seed or dispatch_replay) one doc_updates row and no row of the others.
      *"-d dispatch_"*"\\copy (select * from doc_updates "*) printf 'artifact_id,version,update\nfake,1,\\x01\n' ;;
      *"-d dispatch_"*"\\copy (select * from "*) printf 'artifact_id\n' ;;
      *"\\copy (select * from doc_checkpoints where artifact_id = '22222222-"*)
        echo 'ERROR:  canceling statement due to statement timeout' >&2
        exit 1
        ;;
      *"\\copy (select * from doc_checkpoints "*) printf 'artifact_id,ceiling,state\n' ;;
      *"\\copy (select * from artifacts "*) printf 'id,name\nfake,"a ""quoted""\nname"\n' ;;
      *"\\copy (select * from artifact_versions "*) printf 'number,markdown\n1,"# One\n\nbody"\n7,"# Seven ""x"""\n' ;;
      *"\\copy (select * from doc_updates "*) printf 'version,update\n1,\\x01\n2,\\x02\n3,\\x03\n' ;;
      *"\\copy (select * from doc_snapshots "*) printf 'artifact_id,name,version,state\nfake,main,3,\\x03\n' ;;
      *"\\copy (select e.* from events e "*) printf 'id,issue_key,seq,type,payload\n1,LGA-1,1,doc.updated,"{""a"":\n1}"\n2,LGA-1,2,doc.updated,{}\n' ;;
      *"encode(convert_to(markdown, 'UTF8'), 'base64')"*"number = 7 "*) printf '# Seven "x"\n\nbody\n' | base64 ;;
      *"-- replay fixture preparation "*)
        printf '%s\n' "${cmd[-1]}" >"$FAKE_DIR/fixture-preparation.sql"
        [ "${FAKE_REPLAY_NULL_DEFAULT:-}" != EMPTY ] || { echo 'fixture has no expected creator' >&2; exit 1; }
        sha=${cmd[-1]##*-- replay fixture preparation }
        jq -cn --arg sha "$sha" '{ran:true,seed_dump_sha256:$sha,project:"LINUX",person:"person-seed",events_changed:1}'
        ;;
      # The restore's reads of what it loaded: the source loadgen restore recorded (none before a
      # restore), and the database's size, FAKE_RESTORED_BYTES or 10 GiB.
      *"select record::text from loadtest_restore.source"*)
        [ -f "$FAKE_DIR/restore-source" ] || { echo 'ERROR:  relation "loadtest_restore.source" does not exist' >&2; exit 1; }
        cat "$FAKE_DIR/restore-source"
        ;;
      *"select pg_database_size('dispatch')"*) echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
      psql*) ;;
      *cpuinfo*) printf 'model name\t: Fake CPU @ 2.00GHz\n' ;;
      # Dispatch's container keeps its 16-core limit; Postgres's reads FAKE_DIR/cpu.max.
      "cat /sys/fs/cgroup/cpu.max") if [ "$ctr" = envoy-dispatch ]; then echo '1600000 100000'; else cat "$FAKE_DIR/cpu.max"; fi ;;
      # The Postgres data volume (pg_disk). FAKE_PG_DF_SEQ names a file of `size used avail`
      # lines, one per read, the last repeated; with none, a 100Gi volume a tenth used.
      # FAKE_PG_DF_DELAY=S: this read takes a while -- it leaves FAKE_DIR/pg-df-started behind
      # and answers once the test has written FAKE_DIR/pg-df-go, or S seconds have passed. It
      # waits in 0.05 s naps, which the fake sleep hands to the real one whatever
      # FAKE_FAST_SLEEP shortens, so a signal sent once the marker is there lands while the
      # caller is inside this exec, with every other sleep of its loop still fast.
      "df -B1 --output=size,used,avail /var/lib/postgresql/copy")
        if [ -n "${FAKE_PG_DF_DELAY:-}" ]; then
          : >"$FAKE_DIR/pg-df-started"
          df_until=$((EPOCHSECONDS + FAKE_PG_DF_DELAY))
          until [ -f "$FAKE_DIR/pg-df-go" ] || ((EPOCHSECONDS >= df_until)); do sleep 0.05; done
        fi
        df_line='107374182400 10737418240 96636764160'
        if [ -n "${FAKE_PG_DF_SEQ:-}" ] && [ -s "$FAKE_PG_DF_SEQ" ]; then
          df_line=$(head -n1 "$FAKE_PG_DF_SEQ")
          [ "$(wc -l <"$FAKE_PG_DF_SEQ")" -le 1 ] || sed -i 1d "$FAKE_PG_DF_SEQ"
        fi
        printf '%s %s %s\n%s\n' 1B-blocks Used Avail "$df_line"
        ;;
      # A hub pod's data volume (hub_store_read): busybox df -Pk's header and one line, in KiB.
      # FAKE_HUB_DF_DIR=DIR holds, for each pod, a file DIR/<pod> of `size used` KiB lines, one a
      # read, the last repeated; a pod with none answers a 114Gi volume a tenth used.
      # FAKE_HUB_DF_FAIL=POD: that pod's read fails as an exec into a gone container does.
      "df -Pk /data")
        hub_pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "exec") { print $(i + 1); exit } }' <<<"$*")
        if [ "$hub_pod" = "${FAKE_HUB_DF_FAIL:-}" ]; then
          echo "error: unable to upgrade connection: container not found (\"nats\") in $hub_pod" >&2
          exit 1
        fi
        hub_line='119537664 11953766'
        hub_seq=${FAKE_HUB_DF_DIR:-}/$hub_pod
        if [ -n "${FAKE_HUB_DF_DIR:-}" ] && [ -s "$hub_seq" ]; then
          hub_line=$(head -n1 "$hub_seq")
          [ "$(wc -l <"$hub_seq")" -le 1 ] || sed -i 1d "$hub_seq"
        fi
        read -r hub_size hub_used <<<"$hub_line"
        printf 'Filesystem           1024-blocks    Used Available Capacity Mounted on\n/dev/sdb %s %s %s %s%% /data\n' \
          "$hub_size" "$hub_used" "$((hub_size - hub_used))" "$((hub_used * 100 / hub_size))"
        ;;
      # The runner jobs that have recorded no exit status (hub_store_stop), one name a line from
      # FAKE_DIR/runner-running, none where it is absent.
      'sh -c for p in /work/logs/*.pid; '*) cat -- "$FAKE_DIR/runner-running" 2>/dev/null || true ;;
      # browsertype's exit status (FAKE_TYPING_RC, default 0) and its peer lines: with exit 1, a
      # third peer that failed to connect.
      "cat /work/logs/typing-"*.rc) echo "${FAKE_TYPING_RC:-0}" ;;
      "cat /work/logs/typing-"*.log)
        printf 'artifact=a peer=0 sent=40 skipped=1 errors=0 error=""\nartifact=a peer=1 sent=38 skipped=0 errors=0 error=""\n'
        [ "${FAKE_TYPING_RC:-0}" = 0 ] || printf 'artifact=b peer=0 sent=0 skipped=0 errors=1 error="websocket: bad handshake"\n'
        ;;
      # The stub embedder's, the answerer's and the sign-in's stand-ins' certificates, which each
      # writes once it holds its port, and the secrets broker's stand-in's log line that it serves,
      # which it writes then too. FAKE_STAND_IN_DOWN names a stand-in that never takes its port, so
      # it writes none.
      "cat /work/stub-embed/"*"/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-embed ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nZmFrZQ==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-chat/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-chat ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\nY2hhdA==\n-----END CERTIFICATE-----\n'
        ;;
      "cat /work/stub-identity/cert.pem")
        [ "${FAKE_STAND_IN_DOWN:-}" != stub-identity ] || exit 1
        printf -- '-----BEGIN CERTIFICATE-----\naWRlbnRpdHk=\n-----END CERTIFICATE-----\n'
        ;;
      "grep -qF loadgen stub-"*": serving "*" /work/logs/"*.log)
        serving_name=${cmd[-1]##*/}
        serving_name=${serving_name%.log}
        [[ $serving_name != "${FAKE_STAND_IN_DOWN:-}" && $serving_name != "${FAKE_STAND_IN_DOWN:-}"-* ]] || exit 1
        ;;
      "cat /work/logs/"*.rc)
        rc_job=${cmd[1]##*/}
        rc_job=${rc_job%.rc}
        [ ! -e "$FAKE_DIR/graph-jobs/$rc_job.held" ] || exit 1
        if [ -f "$FAKE_DIR/graph-jobs/$rc_job.rc" ]; then
          cat -- "$FAKE_DIR/graph-jobs/$rc_job.rc"
          exit 0
        fi
        # A loadgen run given -window-end-file has no exit status until the runner holds that file,
        # then ends its window by it (summary.json's window ended_by file); a file that never comes
        # ends it at -duration after three reads (ended_by duration), so a step that never ends its
        # window fails its test rather than hanging it.
        if [ -f "$FAKE_DIR/window-end-files/$rc_job" ]; then
          window_by=file
          if [ ! -e "$FAKE_DIR/runner$(<"$FAKE_DIR/window-end-files/$rc_job")" ]; then
            polls=0
            [ ! -f "$FAKE_DIR/window-end-files/$rc_job.polls" ] || polls=$(<"$FAKE_DIR/window-end-files/$rc_job.polls")
            if [ "$polls" -lt 3 ]; then
              echo $((polls + 1)) >"$FAKE_DIR/window-end-files/$rc_job.polls"
              exit 1
            fi
            window_by=duration
          fi
          jq --arg by "$window_by" '.window = {ended_by: $by, end: "2026-12-22T11:50:00Z"}' "$FAKE_DIR/stepdir/summary.json" >"$FAKE_DIR/summary.tmp" &&
            mv -- "$FAKE_DIR/summary.tmp" "$FAKE_DIR/stepdir/summary.json"
          rm -f -- "$FAKE_DIR/window-end-files/$rc_job" "$FAKE_DIR/window-end-files/$rc_job.polls"
          echo 0
          exit 0
        fi
        # FAKE_RC_UNTIL_STOP: the job has no exit status until something stops it (the disk
        # watcher), as a job that still runs has none. At most 200 reads, so a watcher that never
        # fires fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_STOP:-}" ] && [ ! -s "$FAKE_DIR/runner-stops" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-polls" ] || polls=$(cat "$FAKE_DIR/rc-polls")
          if [ "$polls" -lt 200 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_UNTIL_KILL: the job ignores the SIGTERM, so it records no exit status until a
        # SIGKILL reaches it (runner-kills), which is what the runner's sh wrapper does. The
        # wait polls the file on while the grace it gives the TERM runs out, so the cap here is
        # 2000 reads, again so that a wait that never kills fails the test instead of hanging it.
        if [ -n "${FAKE_RC_UNTIL_KILL:-}" ] && [ ! -s "$FAKE_DIR/runner-kills" ]; then
          polls=0
          [ ! -f "$FAKE_DIR/rc-kill-polls" ] || polls=$(cat "$FAKE_DIR/rc-kill-polls")
          if [ "$polls" -lt 2000 ]; then
            echo $((polls + 1)) >"$FAKE_DIR/rc-kill-polls"
            echo 'cat: /work/logs: No such file or directory' >&2
            exit 1
          fi
        fi
        # FAKE_RC_FAIL_JOB=NAME: the runner job NAME records exit status 1.
        if [ -n "${FAKE_RC_FAIL_JOB:-}" ] && [ "$c" = "cat /work/logs/$FAKE_RC_FAIL_JOB.rc" ]; then
          echo 1
          exit 0
        fi
        # FAKE_COPY_FULL_FAIL_ONCE: cluster.sh copy's multiply (job copy-multiply) records a
        # non-zero exit once, so copy --resume re-runs it; later reads of its .rc pass.
        if [ -n "${FAKE_COPY_FULL_FAIL_ONCE:-}" ] && [ "$c" = "cat /work/logs/copy-multiply.rc" ] && [ ! -f "$FAKE_DIR/copy-full-failed" ]; then
          : >"$FAKE_DIR/copy-full-failed"
          echo 1
        else
          echo 0
        fi
        ;;
      # The copy's seed-finish log: its wait for each work, each followed by its settled read, the
      # lines stamped as loadgen's logger stamps them, a second apart from the read on.
      "cat /work/logs/copy-seed-finish.log")
        i=0
        for line in "waiting for Dispatch's search_items_fill: the rebuild of search_items" 'search_items_fill settled' \
          "waiting for Dispatch's meaning_vectors: each partition's graph at the multiple" 'meaning_vectors settled' \
          "waiting for Dispatch's term statistics refresh to write every project's totals (search_term_totals)" 'the seed is finished'; do
          printf '%s loadgen seed-finish: %s\n' "$(date -u -d "@$((EPOCHSECONDS + ++i))" '+%Y/%m/%d %H:%M:%S.250000')" "$line"
        done
        ;;
      "cat /work/logs/"*) echo 'fake runner log' ;;
      "tail -n 40 -- /work/logs/"*.log) echo 'fake runner log tail' ;;
      "cat /work/seed.json") echo '{"projects": ["LGA"]}' ;;
      # loadgen pr-subscribers' record (replay_pr_subscribers_start), which the job writes once the
      # listener has taken its sessions. FAKE_PR_SUBSCRIBERS_DOWN: a job that registers none.
      "test -s /work/steps/"*"/pr-subscribers.json") [ -z "${FAKE_PR_SUBSCRIBERS_DOWN:-}" ] || exit 1 ;;
      # loadgen pr-heads' list of the copy's heads, which github_fake_start reads for the fake's
      # -repos: two of repositories production's merge window does not name, and one of one it
      # does. FAKE_SEEDED_HEADS_EMPTY: a copy that holds no head. FAKE_SEEDED_HEADS_LARGE: 12,000
      # heads of acme/widgets, a list past 1 MiB.
      "cat /work/copy/seeded-heads.json")
        if [ -n "${FAKE_SEEDED_HEADS_EMPTY:-}" ]; then
          echo '{"multiple": 10, "written": 0, "heads": []}'
        elif [ -n "${FAKE_SEEDED_HEADS_LARGE:-}" ]; then
          jq -cn '{multiple: 10, written: 12000, heads: [range(1; 12001) | {repo: "acme/widgets", number: ., sha: ("0000000000000000000000000000000000000000" + tostring | .[-40:]), state: "open", check_runs: 1, seeded: true}]}'
        else
          echo '{"multiple": 10, "written": 3, "heads": [{"repo": "acme/widgets", "number": 7, "sha": "1111111111111111111111111111111111111111", "state": "open", "check_runs": 3, "seeded": false}, {"repo": "acme/gears", "number": 9, "sha": "2222222222222222222222222222222222222222", "state": "merged", "check_runs": 2, "seeded": true}, {"repo": "cybermonklabs/legion", "number": 11, "sha": "3333333333333333333333333333333333333333", "state": "open", "check_runs": 1, "seeded": true}]}'
        fi
        ;;
      "tar -C /work/steps/"*)
        # Each step's meta.json starts now, so the steps' start order is the order they ran.
        jq --arg start "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" '.start = $start' "$FAKE_DIR/stepdir/meta.json" >"$FAKE_DIR/meta.tmp"
        mv "$FAKE_DIR/meta.tmp" "$FAKE_DIR/stepdir/meta.json"
        # The copy-back streams everything but heap.txt, compressed; heap.txt comes separately.
        tar -C "$FAKE_DIR/stepdir" --exclude=./heap.txt -czf - .
        ;;
      "sh -c if test -f "*)
        if [ -f "$FAKE_DIR/stepdir/heap.txt" ]; then echo yes; else echo no; fi
        ;;
      "gzip -1 -c /work/steps/"*)
        gzip -1 -c "$FAKE_DIR/stepdir/heap.txt"
        ;;
      # The step's prewarm log (replay_prewarm_stream_start), in the fake runner's /work: made empty
      # before the wait, then appended to by each Dispatch pod's stream with this call's standard
      # input.
      "touch /work/"*) mkdir -p "$FAKE_DIR/runner${cmd[1]%/*}" && : >>"$FAKE_DIR/runner${cmd[1]}" ;;
      "sh -c cat >>/work/"*) cat >>"$FAKE_DIR/runner${cmd[2]#cat >>}" ;;
      chmod* | mkdir*) ;;
      # The stored-order check: the runner's own script, on the fake runner's /work (where cp put
      # the fake envoy-dispatch), with this call's standard input and its exit status.
      "sh -c IFS= read -r DATABASE_URL;"*)
        sh -c "${cmd[2]//\/work\//$FAKE_DIR/runner/work/}" "${cmd[@]:3}"
        exit $?
        ;;
      # replay-mix: loadgen judge-input assembles the step's files in the runner. The fake records
      # the call and succeeds in place of loadgen.
      "/work/loadgen judge-input "*)
        printf '%s\n' "$c" >>"$FAKE_DIR/judge-input-runs"
        if [ -n "${FAKE_JUDGE_INPUT_FAIL:-}" ]; then
          echo 'loadgen judge-input: summary.json: no such file' >&2
          exit 1
        fi
        ;;
      # replay-mix: loadgen job-files writes the step's framed files to the runner's standard output,
      # which cluster.sh forwards to the Job's log. The fake records the call and prints one framed
      # line that holds no credential, so a part can prove no Secret value reaches the Job's log.
      'sh -c cd "/work/steps/'*)
        printf '%s\n' "${cmd[*]:4}" >>"$FAKE_DIR/job-files-runs"
        printf 'loadtest-file %s judge-input.json begin 0 %s 0\nloadtest-file %s judge-input.json end\n' \
          "${cmd[5]:-run}" "$(printf '' | sha256sum | cut -d' ' -f1)" "${cmd[5]:-run}"
        ;;
      # replay-mix: copy.json, the census and the rankings copied into the runner's step dir.
      'sh -c d=/work/steps/'*) ;;
      # replay-mix: the stub embedder's log copied into the step directory, where judge-input reads
      # it; each copy a line of runner-cps.
      "cp /work/logs/stub-embed-"*) printf '%s\n' "${cmd[*]}" >>"$FAKE_DIR/runner-cps" ;;
      *)
        echo "fake kubectl exec: unexpected command: $c" >&2
        exit 1
        ;;
    esac
    ;;
  # A probe's log: migrate's usage for an image that carries envoy-dispatch migrate, else the
  # refusal of a build before it; a migrate Job's log: its failure, or its completion line.
  logs)
    case " $* " in
      # A scratch-instance tool's Job's log: the reason it failed, or its progress and, for create,
      # clone, set and start, its instance line, its tier, edition and zone the call's own. create and
      # clone name the instance as the tool does, the test's prefix, PART and a suffix of their own.
      # Its disk is FAKE_SCRATCH_DISK_GB or 7000 GiB, and its data cache is on where the call gives
      # --data-cache or FAKE_SCRATCH_DATA_CACHE is set. Its track_io_timing flag is on, but where
      # FAKE_SCRATCH_TRACK_IO is off (every answer but a set's, which turns it on as the tool's does)
      # or stuck (every answer).
      *" job/scratch-sql-"*)
        for a in "$@"; do [[ $a != job/scratch-sql-* ]] || name=${a#job/}; done
        mapfile -t sq < <(scratch_args "$name")
        if scratch_failed "$name"; then
          printf 'scratch tool: %s %s: waiting for the operation\n' "${sq[0]}" "${sq[1]}"
          printf 'scratch tool: %s %s: Cloud SQL refused the operation: quota exceeded for the tier\n' "${sq[0]}" "${sq[1]}"
          exit 0
        fi
        case ${sq[0]} in
          create) inst=loadtest-clone-${sq[1]}-$FAKE_SCRATCH_SUFFIX ;;
          set | start) inst=${sq[1]} ;;
          clone) inst=loadtest-clone-${sq[2]}-$FAKE_SCRATCH_SUFFIX ;;
          *)
            printf 'scratch tool: %s %s: done\n' "${sq[0]}" "${sq[1]}"
            exit 0
            ;;
        esac
        tier=db-custom-32-212992 edition=ENTERPRISE zone=us-west1-b disk=PD_SSD prev="" cache=${FAKE_SCRATCH_DATA_CACHE:+true} tio=on
        case ${FAKE_SCRATCH_TRACK_IO:-}:${sq[0]} in
          off:set | :*) ;;
          *) tio=off ;;
        esac
        for a in "${sq[@]}"; do
          [ "$prev" != --tier ] || tier=$a
          [ "$prev" != --edition ] || edition=$a
          [ "$prev" != --zone ] || zone=$a
          [ "$prev" != --storage-type ] || disk=$a
          [ "$a" != --data-cache ] || cache=true
          prev=$a
        done
        # prepare's 1x clone (PART ending in -m1) answers an address of its own.
        addr=${FAKE_SCRATCH_ADDRESS:-10.9.8.7}
        [[ ${sq[0]} != clone || ${sq[2]} != *-m1 ]] || addr=10.9.8.11
        printf 'scratch tool: %s %s: done\n' "${sq[0]}" "$inst"
        printf 'instance %s\n' "$(jq -cn --arg n "$inst" --arg a "$addr" --arg t "$tier" --arg e "$edition" --arg z "$zone" --arg d "$disk" \
          --arg g "${FAKE_SCRATCH_DISK_GB:-7000}" --argjson c "${cache:-false}" --arg tio "$tio" '{name: $n,
          secret: ($n + "-login"), address: $a, databaseVersion: "POSTGRES_18", zone: $z, tier: $t, edition: $e,
          availabilityType: "ZONAL", dataDiskType: $d, dataDiskSizeGb: $g, dataDiskProvisionedIops: null,
          dataDiskProvisionedThroughput: null, dataCacheEnabled: $c, databaseFlags: {track_io_timing: $tio}}')"
        ;;
      *" job/migrate-probe "*)
        if image_carries "$(job_image migrate-probe)"; then
          echo 'Usage: envoy-dispatch migrate [--help] | migrate wait [--timeout <duration>]'
        else
          echo 'envoy-dispatch: unknown subcommand "migrate"; the subcommands are backfill-block-ids, census, stored-order, and envoy-dispatch with no argument serves'
        fi
        ;;
      *" job/migrate-"*)
        for a in "$@"; do [[ $a != job/migrate-* ]] || name=${a#job/}; done
        if [ -n "${FAKE_MIGRATE_POD_GONE:-}" ] && migrate_ended "$name"; then
          echo 'error: timed out waiting for the condition' >&2
          exit 1
        fi
        text=$(migrate_fail_text)
        if [ -n "$text" ]; then echo "$text"; else echo 'migrate: completed release build fake'; fi
        ;;
      # A Dispatch pod's followed log (-f), which ends here once printed: the lines of its
      # meaning-vector prewarm, one in each build's words, among its other lines.
      *" -c envoy-dispatch -f ")
        printf '%s\n' 'time=2026-12-22T10:00:00Z level=INFO msg="http: GET /readyz 200"' \
          'time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"' \
          'time=2026-12-22T10:00:02Z level=INFO msg="outbox: published 12"' \
          'time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"'
        ;;
      # A Dispatch pod's whole log, which prepare reads for its meaning graphs' build lines: one for
      # each of meaning_vectors_p0_hnsw and meaning_vectors_p1_hnsw, or none with
      # FAKE_GRAPH_BUILT_NONE, among its other lines.
      *" -c envoy-dispatch ")
        echo 'time=2026-12-22T09:00:00Z level=INFO msg="http: GET /readyz 200"'
        [ -n "${FAKE_GRAPH_BUILT_NONE:-}" ] ||
          printf '%s\n' 'time=2026-12-22T09:10:00Z level=INFO msg="dispatch: built a meaning vector index" index=meaning_vectors_p0_hnsw took=12m30.25s' \
            'time=2026-12-22T10:12:03Z level=INFO msg="dispatch: built a meaning vector index" index=meaning_vectors_p1_hnsw took=1h2m3.5s'
        echo 'time=2026-12-22T10:12:04Z level=INFO msg="outbox: published 12"'
        ;;
      *" job/recall-"*)
        for a in "$@"; do [[ $a != job/recall-* ]] || name=${a#job/}; done
        recall_end "$name"
        if [ "$code" = unstarted ]; then
          echo "Error from server (BadRequest): container \"recall\" in pod \"$name-r8m2c\" is waiting to start: CreateContainerConfigError" >&2
          exit 1
        fi
        [ "$code" = waiting ] || cat -- "$FAKE_DIR/recall.$name.log"
        ;;
      # A catalog Job's log: where catalog_answers, loadgen catalog-fetch's line and FAKE_DIR's
      # catalog-fixture.json framed as loadgen job-files frames it, in chunks of 48 KiB, the Job's
      # name its run; with FAKE_CATALOG=corrupt, one byte of the second chunk changed. Otherwise the
      # Catalog's refusal.
      *" job/catalog-"*)
        for a in "$@"; do [[ $a != job/catalog-* ]] || name=${a#job/}; done
        if ! catalog_answers "$name"; then
          echo 'loadgen catalog-fetch: listing the SKUs of Cloud SQL answered 401 Unauthorized'
          exit 0
        fi
        f=$FAKE_DIR/catalog-fixture.json
        bytes=$(stat -c %s "$f") n=$(( ($(stat -c %s "$f") + 49151) / 49152 ))
        echo "loadgen catalog-fetch: wrote the SKUs of Cloud SQL into /tmp/catalog/catalog.json"
        printf 'loadtest-file %s catalog.json begin %s %s %s\n' "$name" "$bytes" "$(sha256sum "$f" | cut -d' ' -f1)" "$n"
        for ((i = 1; i <= n; i++)); do
          chunk=$(tail -c "+$(((i - 1) * 49152 + 1))" "$f" | head -c 49152 | base64 -w0)
          if [ "${FAKE_CATALOG:-}" = corrupt ] && ((i == 2)); then
            if [ "${chunk:8:1}" = A ]; then chunk=${chunk:0:8}B${chunk:9}; else chunk=${chunk:0:8}A${chunk:9}; fi
          fi
          printf 'loadtest-file %s catalog.json %d/%d %s\n' "$name" "$i" "$n" "$chunk"
        done
        printf 'loadtest-file %s catalog.json end\n' "$name"
        ;;
      # A Dispatch pod's log with kubectl's timestamps: FAKE_DIR/podlog.POD where a part writes one.
      *" -c envoy-dispatch --timestamps "*)
        pod=$(awk '{ for (i = 1; i < NF; i++) if ($i == "logs") { print $(i + 1); exit } }' <<<"$*")
        [ ! -f "$FAKE_DIR/podlog.$pod" ] || cat -- "$FAKE_DIR/podlog.$pod"
        ;;
      *) echo 'fake log line' ;;
    esac
    ;;
  # A port-forward: the lines kubectl prints once it listens, on the port this fake always takes,
  # and then held until it is killed, as kubectl holds one.
  port-forward)
    printf 'Forwarding from 127.0.0.1:14222 -> 4222\nForwarding from [::1]:14222 -> 4222\n'
    exec tail -f /dev/null
    ;;
  cp)
    # A copy into the runner lands under FAKE_DIR/runner, where runner_has reads it, one into the
    # drive's pod under FAKE_DIR/drive, where that pod's execs run, and one into the restore's pod
    # under FAKE_DIR/restore. A link is copied as a link, as kubectl cp's tar copies one.
    # FAKE_CP_GROWING: a file a writer still appends to, whose copy kubectl cp's tar refuses once
    # the file outgrows the size it read first. FAKE_SEED_CP_FAIL: a copy into the restore pod's
    # /work/seed refused, as kubectl answers an identity that may not exec into the pod.
    if [ -n "${FAKE_CP_GROWING:-}" ] && [ "$(readlink -f -- "$4")" = "$(readlink -f -- "$FAKE_CP_GROWING")" ]; then
      echo 'error: archive/tar: write too long' >&2
      exit 1
    fi
    if [ -n "${FAKE_SEED_CP_FAIL:-}" ] && [[ $5 == restore-*:/work/seed/* ]]; then
      echo "error: unable to upgrade connection: Forbidden (user=system:serviceaccount:builds:issue, verb=create, resource=pods, subresource=exec)" >&2
      exit 1
    fi
    case $5 in
      drive-*:*) dst=$FAKE_DIR/drive${5#*:} ;;
      restore-*:*) dst=$FAKE_DIR/restore${5#*:} ;;
      recall-*-r8m2c:/work/check/*)
        if [ -n "${FAKE_RECALL_CP_FAIL:-}" ]; then
          echo "error: unable to upgrade connection: container not found (\"recall\")" >&2
          exit 1
        fi
        dst=${5%%-r8m2c:*}
        dst=$FAKE_DIR/recall-work.$dst${5#*:/work/check}
        ;;
      *) dst=$FAKE_DIR/runner${5#*:} ;;
    esac
    mkdir -p "${dst%/*}" && cp -P "$4" "$dst"
    ;;
  rollout)
    # FAKE_READYZ_MISSING: a Dispatch pod that is never ready, as a build with the migrate step is on
    # a database the step did not migrate.
    if [ -n "${FAKE_READYZ_MISSING:-}" ] && [[ " $* " == *" rollout status deployment/dispatch"* ]]; then
      echo 'error: timed out waiting for the condition' >&2
      exit 1
    fi
    if [[ " $* " == *" rollout history deployment/"* ]]; then
      args="$*"
      printf 'deployment.apps/%s\nREVISION  CHANGE-CAUSE\n1         <none>\n2         <none>\n' "${args##*deployment/}"
    fi
    ;;
  scale | set | wait | patch) ;;
  *)
    echo "fake kubectl: unexpected call: $*" >&2
    exit 1
    ;;
esac
exit 0
EOF

cat >"$bin/gh" <<'EOF'
#!/usr/bin/env bash
# The fake gh: the production repository's two files.
printf '%s\n' "$*" >>"$FAKE_DIR/gh.log"
case $* in
  *contents/dispatch/main.go*) printf 'const (\n\tdatabaseVersion = "POSTGRES_18"\n)\n' ;;
  *contents/dispatch/Pulumi.prod.yaml*) printf 'config:\n  example:listenerImage: ghcr.io/cybermonklabs/legion/envoy@sha256:%064d\n' 1 ;;
  *)
    echo "fake gh: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

cat >"$bin/curl" <<'EOF'
#!/usr/bin/env bash
# The fake curl: a registry manifest read answers 200 with a digest; a token read answers a token;
# a Dispatch artifact version download (-o OUT) writes FAKE_DIR/parts/<slug>, after it reads the
# bearer header from its standard input; the metadata server's project id answers example-project
# to a read that sends Metadata-Flavor: Google.
url=${*: -1}
case $url in
  */token\?*) echo '{"token": "anonymous"}' ;;
  */api/v1/issues/*/artifacts/*/versions/*)
    cat >/dev/null
    out="" prev=""
    for a in "$@"; do
      [ "$prev" = -o ] && out=$a
      prev=$a
    done
    slug=${url#*/artifacts/}
    cp "$FAKE_DIR/parts/${slug%%/versions/*}" "$out" || exit 22
    ;;
  */manifests/*)
    ref=${url##*/manifests/}
    if [[ $ref == sha256:* ]]; then
      printf 'HTTP/2 200 \r\ndocker-content-digest: %s\r\n\r\n' "$ref"
    else
      printf 'HTTP/2 200 \r\ndocker-content-digest: sha256:%s\r\n\r\n' "$(printf '%s' "$url" | sha256sum | cut -c1-64)"
    fi
    ;;
  http://metadata.google.internal/computeMetadata/v1/project/project-id)
    [[ " $* " == *" -H Metadata-Flavor: Google "* ]] || {
      echo "fake curl: a metadata server read without Metadata-Flavor: Google: $*" >&2
      exit 22
    }
    echo example-project
    ;;
  *)
    echo "fake curl: unexpected call: $*" >&2
    exit 22
    ;;
esac
EOF

cat >"$bin/go" <<'EOF'
#!/usr/bin/env bash
# The fake go: `go build -o PATH ./loadtest` writes a fake loadgen to PATH, `go build ... -o PATH
# ./cmd/dispatch`, in a directory that holds cmd/dispatch/storedorder.go, a fake envoy-dispatch,
# with GOWORK and CGO_ENABLED recorded in FAKE_DIR/go-dispatch.log, and
# `go build ... -o PATH ./loadtest/browsertype`, in a directory that holds loadtest/browsertype, a
# fake browsertype, recorded so in FAKE_DIR/go-browsertype.log.
out=""
prev=""
for a in "$@"; do
  [ "$prev" = -o ] && out=$a
  prev=$a
done
[ "${1:-}" = build ] && [ -n "$out" ] || {
  echo "fake go: unexpected call: $*" >&2
  exit 1
}
if [ "${*: -1}" = ./loadtest/browsertype ]; then
  [ -d loadtest/browsertype ] || {
    echo "fake go: $PWD holds no loadtest/browsertype" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-browsertype.log"
  # Its -help lists -protect and -person and names LOADTEST_SIGN_IN_ISSUER, as the driver that signs
  # its peers in does; FAKE_BT_NO_PERSON=1 builds one without -person, as the driver before it
  # connected as people, and FAKE_BT_NO_SIGN_IN=1 one that names no sign-in, as the driver that
  # names its people in a header.
  if [ -n "${FAKE_BT_NO_PERSON:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  elif [ -n "${FAKE_BT_NO_SIGN_IN:-}" ]; then
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  else
    printf '#!/usr/bin/env bash\n[ "$1" = -help ] && { echo "  -protect value"; echo "  -person string"; echo "with LOADTEST_SIGN_IN_ISSUER set"; exit 0; }\necho "fake browsertype: $*"\n' >"$out"
  fi
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./internal/testnats/cmd/fixturebuckets ]; then
  cat >"$out" <<'FIXTUREBUCKETS'
#!/usr/bin/env bash
# The fake fixturebuckets: as the real one, it leaves a server that holds the fixture's marker
# stream (FAKE_DIR/fixture-marker, which the fake nats-box lists and removes) as it is, and on any
# other makes the buckets and the marker.
[ -f "$FAKE_DIR/fixture-marker" ] || : >"$FAKE_DIR/fixture-marker"
FIXTUREBUCKETS
  chmod +x "$out"
  exit 0
fi
if [ "${*: -1}" = ./cmd/dispatch ]; then
  [ -f cmd/dispatch/storedorder.go ] || {
    echo "fake go: $PWD holds no cmd/dispatch/storedorder.go" >&2
    exit 1
  }
  printf 'GOWORK=%s CGO_ENABLED=%s go %s\n' "${GOWORK:-}" "${CGO_ENABLED:-}" "$*" >>"$FAKE_DIR/go-dispatch.log"
  cat >"$out" <<'DISPATCH'
#!/usr/bin/env bash
# The fake envoy-dispatch: stored-order records its arguments and DATABASE_URL, then answers as
# FAKE_STORED_ORDER says: clean (the default) or nosummary.
printf 'args %s\nDATABASE_URL %s\n' "$*" "${DATABASE_URL:-}" >>"$FAKE_DIR/stored-order.log"
case ${FAKE_STORED_ORDER:-clean} in
  clean)
    echo 'stored-order: 11111111-1111-4111-8111-111111111111 base=4 updates_checked=9 updates_skipped=3 versions_checked=2 versions_skipped=1 mismatches=0'
    echo 'stored-order: 22222222-2222-4222-8222-222222222222 base=0 updates_checked=5 updates_skipped=0 versions_checked=1 versions_skipped=0 mismatches=0'
    echo 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0'
    ;;
  nosummary)
    echo 'stored-order: open database: failed to connect: connection refused' >&2
    exit 1
    ;;
esac
DISPATCH
  chmod +x "$out"
  exit 0
fi
cat >"$out" <<'LOADGEN'
#!/usr/bin/env bash
# up's check that loadgen mints (loadgen_mints): oidc-mint -h prints its usage without adding a
# subcommand to loadgen.log.
if [ "$*" = "oidc-mint -h" ]; then
  echo 'usage: loadgen oidc-mint -issuer <url> -audience <aud> -lifetime <duration> -sub <subject>=<file> [-sub <subject>=<file>]...' >&2
  exit 0
fi
printf '%s\n' "$*" >>"$FAKE_DIR/loadgen.log"
if [ "${FAKE_LOADGEN_FAIL:-}" = "$1" ]; then
  echo "fake loadgen: $1 failed" >&2
  exit 1
fi
out="" prev=""
for a in "$@"; do
  [ "$prev" = -out ] && out=$a
  prev=$a
done
case $1 in
  sample-filter)
    sample=""
    for ((n=2; n<=$#; n++)); do [ "${!n}" != -sample ] || { n=$((n+1)); sample=${!n}; }; done
    # FAKE_SAMPLE_FILTER_REFUSE: a refusal that quotes the sample it refused, as a parser's error may.
    if [ -n "${FAKE_SAMPLE_FILTER_REFUSE:-}" ]; then cat "$sample"; cat "$sample" >&2; exit 1; fi
    jq '.lines |= map(if type == "object" then {time,message,duration} else sub(" caller=private"; "") | sub(" address=private"; "") | sub(" peer=private"; "") | sub(" user_agent=private"; "") end)' "$sample"
    ;;
  replay-creator-sql)
    [ "$2" = -seed-dump-sha256 ] && [ -n "$3" ] || exit 2
    printf '%s\n' "-- replay fixture preparation $3"
    ;;
  # The stand-ins' -describe: the answer time each applies, the sample's day and source, its count
  # of lines and a fixed p50 and p95, or the fallback at -latency (loadgen's default where none is
  # given) for -no-record's words; stub-chat's, of its two routes, and stub-embed's, of its meaning
  # searches and its document embedding calls (always the fallback at -documents-latency), by the
  # key stand-ins.json names each by.
  stub-chat | stub-merge-window | stub-broker | stub-embed | stub-identity | stub-file-store)
    declare -A given=()
    prev=""
    for a in "$@"; do
      case $prev in -sample | -gateway-sample | -no-record | -gateway-no-record | -latency | -gateway-latency | -documents-latency) given[$prev]=$a ;; esac
      prev=$a
    done
    # answer PREFIX DEFAULT: the answer time of one route, its flags named with PREFIX.
    answer() {
      if [ -n "${given[-$1sample]:-}" ]; then
        jq -c '{answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 3.4}' "${given[-$1sample]}"
      else
        jq -cn --arg l "${given[-$1latency]:-$2}" --arg w "${given[-$1no-record]:-no sample was given}" '{answer_time: "fallback", latency: $l, why: $w}'
      fi
    }
    case $1 in
      stub-chat)
        chat=$(answer "" 1s) && model_gateway=$(answer gateway- 5s) || exit 1
        printf '{"chat":%s,"model_gateway":%s}\n' "$chat" "$model_gateway"
        ;;
      stub-embed)
        embed=$(answer "" 0s) || exit 1
        jq -cn --argjson e "$embed" --arg l "${given[-documents-latency]:-0s}" \
          '{embed: $e, embed_documents: {answer_time: "fallback", latency: $l, why: "production logs no line of a document embedding call"}}'
        ;;
      *) answer "" 1s || exit 1 ;;
    esac
    ;;
  # The Legion daemons' stand-in's -describe: its sample's answer time (its count of lines and a
  # fixed p50 and p95) and each project its lines name, at fixed rates.
  stub-legion)
    sample="" prev=""
    for a in "$@"; do
      [ "$prev" != -sample ] || sample=$a
      prev=$a
    done
    jq -c '{legion: {answer_time: "sample", day, source, answers: (.lines | length), p50_seconds: 1.2, p95_seconds: 2.4},
      projects: ([.lines[] | capture("project=(?<p>[A-Z][A-Z0-9]+)").p] | unique | map({project: ., events_per_day: 86400, whole_reads_per_day: 2, issues: 100}))}' "$sample" || exit 1
    ;;
  # The fake plan-docs: the seed's spec documents, each with the planned versions
  # FAKE_PLAN_VERSIONS names (whitespace-separated, in the seed's order; 100 for the rest), most
  # versions first, the first -top of them; with -json the objects, else one artifact id per line.
  plan-docs)
    seed="" top=20 json=false prev=""
    for a in "$@"; do
      case $prev in
        -seed) seed=$a ;;
        -top) top=$a ;;
      esac
      [ "$a" != -json ] || json=true
      prev=$a
    done
    jq -r --argjson top "$top" --argjson json "$json" --arg counts "${FAKE_PLAN_VERSIONS:-}" '
      ($counts | split(" ") | map(select(. != "") | tonumber)) as $c
      | [.issues[] | .artifact_id] | to_entries
      | map(($c[.key] // 100) as $v | {artifact: .value, edits: ($v - ($v / 3 | floor)), uploads: ($v / 3 | floor), versions: $v})
      | sort_by(-.versions, .artifact) | .[:$top]
      | if $json then tojson else map(.artifact) | .[] end' "$seed"
    ;;
  # pod-cpu: the database's CPU of the step's window, written as <step>/db-cpu.json (C1's shape,
  # the pod's source), from the samples file it is given, which it records in pod-cpu.log.
  pod-cpu)
    step="" samples="" prev=""
    for a in "$@"; do
      case $prev in
        -step) step=$a ;;
        -samples) samples=$a ;;
      esac
      prev=$a
    done
    printf '%s %s\n' "$step" "$samples" >>"$FAKE_DIR/pod-cpu.log"
    [ -n "$step" ] && echo '{"source": "pod", "metric": "pod/postgres-0/postgres cpu usage over cpu limit", "instance": "postgres-0", "limit_cores": 32, "points": [0.1], "samples": 12}' >"$step/db-cpu.json"
    ;;
  # The target guard and the restore as the restore's pod runs them (the fake kubectl runs its
  # script here): each a line of FAKE_DIR/pod-calls, "guard DB [restore-create]" or "restore", DB
  # the database its -dsn-file names. As the guard does, it refuses database postgres but under
  # -restore-create, and under it a server that holds dispatch (FAKE_DIR/cloudsql-dispatch-db,
  # which the fake psql's create database makes), naming it. restore records the source as the
  # fake kubectl's does, or, with FAKE_RESTORE=refuse, refuses a changed part. Given -seed-manifest
  # (a manifest in the pod, "restore seed NAME ISSUE WAIT" its line), it writes waiting into its
  # -seed-dir, waits there for ready (at most FAKE_SEED_WAIT_S, 60 s), as loadgen's seed restore
  # does, then holds each part there to the manifest's SHA-256, naming a changed one, and records
  # the seed from that manifest; with no ready it ends naming its -seed-wait.
  copy)
    dsn="" create="" prev=""
    for a in "$@"; do
      [ "$prev" != -dsn-file ] || dsn=$a
      [ "$a" != -restore-create ] || create=" restore-create"
      prev=$a
    done
    db=$(sed -n -e 's/.* dbname=\([a-z_]*\) .*/\1/p' -e 's|^postgres://[^/]*/\([a-z_]*\)?.*|\1|p' "$dsn")
    printf 'guard %s%s\n' "$db" "$create" >>"$FAKE_DIR/pod-calls"
    if [ "$db" = postgres ] && [ -z "$create" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: current_database() is "postgres", want "dispatch" or its ranking copy "dispatch_rank"' >&2
      exit 1
    fi
    if [ "$db" = postgres ] && [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'loadgen copy: refusing Cloud SQL target: the server already holds database "dispatch", so a restore may not create it' >&2
      exit 1
    fi
    ;;
  restore)
    prefix="" seed="" issue="" dir="" wait="" prev=""
    for a in "$@"; do
      [ "$prev" != -dump-prefix ] || prefix=$a
      [ "$prev" != -seed-manifest ] || seed=$a
      [ "$prev" != -seed-issue ] || issue=$a
      [ "$prev" != -seed-dir ] || dir=$a
      [ "$prev" != -seed-wait ] || wait=$a
      prev=$a
    done
    if [ -n "$seed" ]; then
      printf 'restore seed %s %s %s\n' "${seed##*/}" "$issue" "$wait" >>"$FAKE_DIR/pod-calls"
      mkdir -p "$dir" && : >"$dir/waiting"
      for _ in $(seq $((${FAKE_SEED_WAIT_S:-60} * 10))); do
        [ ! -e "$dir/ready" ] || break
        read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
      done
      if [ ! -e "$dir/ready" ]; then
        echo "restore: no carrier finished the seed's parts: ${dir#"$FAKE_DIR"/restore}/ready was not there within the restore's -seed-wait $wait" >&2
        exit 1
      fi
      while IFS=' ' read -r file sha; do
        got=$(sha256sum <"$dir/$file" 2>/dev/null | cut -d' ' -f1)
        if [ "$got" != "$sha" ]; then
          echo "restore: part $file has SHA-256 ${got:-none}; the manifest says $sha" >&2
          exit 1
        fi
      done < <(jq -r '.seed.parts[] | "\(.file) \(.sha256)"' "$seed")
      jq -c --arg n "${seed##*/}" --arg i "$issue" '{kind: "seed", snapshot_time: .window.to, build_started_at: "2026-12-19T10:00:00Z", manifest_sha256: "abcd",
        seed_dump_sha256: .seed.dump_sha256, seed_manifest: $n, seed_issue: $i}' "$seed" >"$FAKE_DIR/restore-source" || exit 1
      exit 0
    fi
    printf 'restore\n' >>"$FAKE_DIR/pod-calls"
    if [ "${FAKE_RESTORE:-}" = refuse ]; then
      echo 'restore: part masked-post-data.sql: sha256 1111 differs from the manifest'"'"'s 2222; nothing was loaded' >&2
      exit 1
    fi
    jq -cn --arg s "${FAKE_RESTORE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" --arg p "$prefix" \
      '{kind: "dump", snapshot_time: $s, build_started_at: "2026-12-19T10:00:00Z", dump_prefix: $p, manifest_sha256: "abcd", release_last_migration: "20261217112819"}' >"$FAKE_DIR/restore-source"
    ;;
  series-sessions) echo 400 ;;
  replay-unpack)
    # The bundle: its meta, and FAKE_DIR/bundle-fixture's files (state.json, window.jsonl) when the
    # test wrote them.
    mkdir -p "$out"
    echo '{"project": "FAKE"}' >"$out/bundle.meta.json"
    [ ! -d "$FAKE_DIR/bundle-fixture" ] || cp "$FAKE_DIR/bundle-fixture"/* "$out/"
    ;;
  replay-verify-bundle) echo '{"bundle_meta_sha256": "feed", "files": 1}' ;;
  tables) [ -z "$out" ] || echo '# Load test tables' >"$out" ;;
  curves)
    mkdir -p "$out"
    echo '# Scaling curves' >"$out/CURVES.md"
    echo '# Knees' >"$out/KNEES.md"
    : >"$out/refine.txt"
    ;;
  codepaths) echo '# Code paths' >"$out/CODEPATHS.md" ;;
  # The fake job-files: each named file of -step framed on standard output as loadgen job-files
  # frames it, in chunks of 48 KiB, under -run.
  job-files)
    step="" run="" names=()
    shift
    while [ $# -gt 0 ]; do
      case $1 in
        -step) step=$2 && shift 2 ;;
        -run) run=$2 && shift 2 ;;
        *) names+=("$1") && shift ;;
      esac
    done
    for n in "${names[@]}"; do
      f=$step/$n
      [ -f "$f" ] || { echo "loadgen job-files: open $f: no such file or directory" >&2; exit 1; }
      bytes=$(stat -c %s "$f") chunks=$((($(stat -c %s "$f") + 49151) / 49152))
      printf 'loadtest-file %s %s begin %s %s %s\n' "$run" "$n" "$bytes" "$(sha256sum "$f" | cut -d' ' -f1)" "$chunks"
      for ((i = 1; i <= chunks; i++)); do
        printf 'loadtest-file %s %s %d/%d %s\n' "$run" "$n" "$i" "$chunks" "$(tail -c "+$(((i - 1) * 49152 + 1))" "$f" | head -c 49152 | base64 -w0)"
      done
      printf 'loadtest-file %s %s end\n' "$run" "$n"
    done
    ;;
  # The fake oidc-mint: for each -sub <subject>=<file>, a token of the shape loadgen's own writes
  # (three dot-joined segments), or FAKE_MINT_TOKEN's, written to that file by printf, a builtin, so
  # the token is in no argument the jq stand-in could record in part path. It then prints the
  # key id and point (43 base64url characters each).
  oidc-mint)
    prev=""
    for a in "$@"; do
      [ "$prev" != -sub ] || printf '%s' "${FAKE_MINT_TOKEN-fake-jose-header.fake-mint-claims.fake-mint-signature}" >"${a#*=}"
      prev=$a
    done
    printf '{"kid":"%s","x":"%s","y":"%s"}\n' "$(printf 'K%.0s' {1..43})" "$(printf 'X%.0s' {1..43})" "$(printf 'Y%.0s' {1..43})"
    ;;
  # The fake drive, loadgen open-docs as the drive's pod runs it (the fake kubectl maps that pod's
  # /work to FAKE_DIR/drive/work): it records how its token reached it (the file's mode, its
  # directory's mode and its content) in FAKE_DIR/drive-credentials, prints the holding line,
  # writes open-docs.json from the -mix rows, -multiple times, and exits 0.
  # FAKE_DRIVE_SAMPLED=FILE holds until FILE holds a good sample, at most 60 s.
  open-docs)
    mix="" token_file="" multiple=1 prev=""
    for a in "$@"; do
      case $prev in
        -mix) mix=$a ;;
        -token-file) token_file=$a ;;
        -multiple) multiple=$a ;;
      esac
      prev=$a
    done
    mkdir -p "$out"
    dir_mode=$(stat -c %a "${token_file%/*}")
    case $dir_mode in ????) dir_mode=${dir_mode#?} ;; esac
    printf '%s %s %s\n' "$(stat -c %a "$token_file")" "$dir_mode" "$(cat "$token_file")" >>"$FAKE_DIR/drive-credentials"
    docs=$(jq -c --argjson m "$multiple" '[range($m) as $c | .rows | to_entries[]
      | {id: "doc-\($c)-\(.key)", row: .key, target_bytes: .value.bytes, stored_bytes: .value.bytes, sockets: .value.sockets}]' "$mix")
    echo "open-docs: seeding $(jq length <<<"$docs") documents" >&2
    printf 'open-docs: holding %s documents, %s sockets\n' "$(jq length <<<"$docs")" "$(jq 'map(.sockets) | add' <<<"$docs")"
    # Keep the drive alive on TERM until it writes open-docs.json.
    trap ':' TERM
    for ((naps = 0; naps < 1200; naps++)); do
      if [ -n "${FAKE_DRIVE_SAMPLED:-}" ]; then
        ! grep -qF '"error":""' "$FAKE_DRIVE_SAMPLED" 2>/dev/null || break
      else
        break
      fi
      sleep 0.05
    done
    now=$(date -u +%Y-%m-%dT%H:%M:%S.000000Z)
    jq -n --argjson docs "$docs" --argjson m "$multiple" --arg mix "$mix" --arg now "$now" '{multiple: $m, mix_file: $mix,
      warmup_s: 300, duration_s: 3600, person_prefix: "opendocs", started: $now, holding_at: $now, ended: $now, documents: $docs,
      sockets: [$docs[] as $d | range($d.sockets) as $k | {doc: $d.id, caller: "opendocs-\($d.id)-\($k)", process: "dispatch-5d9c", opened: $now, closed: $now}]}' \
      >"$out/open-docs.json"
    exit 0
    ;;
  # The fake open-docs-series: series.json in -out, its target the -drive report's documents, its
  # window -from and -to (else fixed times), two readings of the drive's documents, and one Dispatch
  # process whose peak is 2 GiB of its 32 GiB limit.
  open-docs-series)
    drive="" from=2026-12-02T10:05:00Z to=2026-12-02T11:05:00Z prev=""
    for a in "$@"; do
      case $prev in
        -drive) drive=$a ;;
        -from) from=$a ;;
        -to) to=$a ;;
      esac
      prev=$a
    done
    jq --arg from "$from" --arg to "$to" '(.documents | length) as $t | {schema: 1, kind: "run", source: "cloud-logging",
      cadence_s: {memory: 15, documents: 15}, target: $t, measured: {from: $from, to: $to},
      drive: {caller_prefix: .person_prefix, seeded_at: .started, started: .started, warmup_s: .warmup_s, duration_s: .duration_s,
        sockets: (.sockets | length), lines_missing: 0},
      documents: [{at: $from, all: ($t + 2), drive: $t}, {at: $to, all: ($t + 1), drive: ($t - 1)}],
      processes: [{name: "dispatch-5d9c", first: $from, last: $to, ended: "running",
        readings: [{at: $from, working_set: 1073741824, limit: 34359738368}, {at: $to, working_set: 2147483648, limit: 34359738368}]}]}' \
      "$drive" >"$out/series.json"
    ;;
  # The fake open-docs-judge: its lines on stdout and in -out's judge.txt, and its verdict in
  # open-docs-judge.json.
  open-docs-judge)
    verdict=pass
    lines=$(printf '%s\n' "documents: the drive's documents: lowest 69 of the target 70 — $verdict" \
      'dispatch-5d9c: peak 2147483648 of 34359738368 (6.25%) at 2026-12-02T11:05:00Z' "verdict: ${verdict^^}")
    printf '%s\n' "$lines"
    if [ -n "$out" ]; then
      printf '%s\n' "$lines" >"$out/judge.txt"
      jq -n --arg v "$verdict" '{verdict: $v, clauses: []}' >"$out/open-docs-judge.json"
    fi
    ;;
esac
exit 0
LOADGEN
chmod +x "$out"
EOF

cat >"$bin/git" <<'EOF'
#!/usr/bin/env bash
# The fake git: the git store holds a commit SHA when FAKE_DIR/git-trees/SHA lists its tree's files,
# and its tree holds each listed file and each directory above one, each file empty unless
# FAKE_DIR/git-files/SHA/<path> holds its content; `cat-file -p SHA:PATH` prints a file, and
# `archive SHA PATH...` writes a tar of those files under the PATHs.
printf '%s\n' "$*" >>"$FAKE_DIR/git.log"
[ "${1:-}" != -C ] || shift 2
case ${1:-} in
  cat-file)
    obj=$3
    case $2:$obj in
      -e:*'^{commit}') [ -f "$FAKE_DIR/git-trees/${obj%'^{commit}'}" ] ;;
      -e:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && { grep -qxF -- "$path" "$tree" || awk -v p="$path/" 'index($0, p) == 1 { f = 1 } END { exit !f }' "$tree"; }
        ;;
      -p:*:*)
        tree=$FAKE_DIR/git-trees/${obj%%:*} path=${obj#*:}
        [ -f "$tree" ] && grep -qxF -- "$path" "$tree" || {
          echo "fatal: path '$path' does not exist in '${obj%%:*}'" >&2
          exit 128
        }
        content=$FAKE_DIR/git-files/${obj%%:*}/$path
        [ ! -f "$content" ] || cat -- "$content"
        ;;
      *) exit 1 ;;
    esac
    ;;
  archive)
    [ -f "$FAKE_DIR/git-trees/$2" ] || {
      echo "fatal: not a valid object name $2" >&2
      exit 128
    }
    d=$(mktemp -d)
    while read -r p; do
      mkdir -p "$d/${p%/*}" && : >"$d/$p"
      [ ! -f "$FAKE_DIR/git-files/$2/$p" ] || cp -- "$FAKE_DIR/git-files/$2/$p" "$d/$p"
    done <"$FAKE_DIR/git-trees/$2"
    tar -C "$d" -cf - "${@:3}"
    rc=$?
    rm -rf "$d"
    exit "$rc"
    ;;
  *)
    echo "fake git: unexpected call: $*" >&2
    exit 1
    ;;
esac
EOF

# zstd_compress's fetch does nothing here, and copy_stream passes its input through.
cat >"$bin/uv" <<'EOF'
#!/usr/bin/env bash
case ${!#} in
  *copy_stream*) exec cat ;;
esac
EOF

cat >"$bin/dispatch" <<'EOF'
#!/usr/bin/env bash
# The fake dispatch CLI: dispatch api --path /api/v1/issues/ISSUE/artifacts/SLUG/versions/N writes
# FAKE_DIR/artifacts/ISSUE/SLUG.vN's bytes, each call a line of FAKE_DIR/dispatch-api.log, and
# answers a version it holds none of, or every one under FAKE_DISPATCH_API_FAIL, as the CLI
# answers a refusal; anything else does nothing.
[ "${1:-}" = api ] && [ "${2:-}" = --path ] || exit 0
printf '%s\n' "$3" >>"$FAKE_DIR/dispatch-api.log"
re='^/api/v1/issues/([A-Z][A-Z0-9]*-[0-9]+)/artifacts/([a-z0-9-]+)/versions/([0-9]+)$'
[[ $3 =~ $re ]] || { echo "dispatch: GET $3: 404 Not Found" >&2; exit 1; }
file=$FAKE_DIR/artifacts/${BASH_REMATCH[1]}/${BASH_REMATCH[2]}.v${BASH_REMATCH[3]}
if [ -n "${FAKE_DISPATCH_API_FAIL:-}" ]; then
  echo "dispatch: GET $3: 403 Forbidden: {\"error\":\"the token may not read ${BASH_REMATCH[1]}\"}" >&2
  exit 1
fi
[ -f "$file" ] || { echo "dispatch: GET $3: 404 Not Found: {\"error\":\"no such version\"}" >&2; exit 1; }
cat -- "$file"
EOF

cat >"$bin/psql" <<'EOF'
#!/usr/bin/env bash
# The fake psql of the restore's and the SQL pod's scripts and of the recall pod's readiness wait,
# which the fake kubectl runs here: each
# call a line of FAKE_DIR/psql-runs, its arguments and login=env where the login reached it in its
# environment alone (PGUSER and PGPASSWORD the pod's DSN_USER and DSN_PASSWORD), else login=none,
# and a line "psql DB SQL" of FAKE_DIR/pod-calls. create database dispatch makes the server's
# dispatch (FAKE_DIR/cloudsql-dispatch-db) and refuses where it is there; the reads of the restored
# source and the database's size answer as the fake kubectl's do; a -f file runs, or fails as a
# statement Postgres refuses where FAKE_SQL_FILE_FAIL is set.
#
# A -f of a --before-multiply-sql file names itself in FAKE_DIR/before-running and holds until a
# second session's read of pg_locks has seen it (before-probed), at most 10 s, as a statement that
# holds its lock while the reader looks. That read answers the table such a file's session locks:
# the table of an `alter table T`, whose ACCESS EXCLUSIVE lock a write's lock waits on until
# lock_timeout, or of a `create index concurrently ... on T`, whose lock a write's lock is taken
# beside (before-lock keeps which, for the write's lock that follows); any other file locks no
# table. FAKE_BEFORE_LOCK_ERROR makes the write's lock fail otherwise. The settings read answers
# track_io_timing FAKE_TRACK_IO_TIMING or on. The read of the server's now() answers this host's
# clock, to the millisecond, as the server's to_char writes it.
#
# The copy's mark (a -f of mark.sql) makes the marker FAKE_DIR/copy-marker, naming its
# copy_instance, and refuses, as step 0a does, a copy already marked or a server that holds another
# database (the neighbour seed's, or FAKE_MARK_OTHER_DB's); the guard (a -f of guard.sql) passes a
# marked copy given both its prefixes and refuses any other, each refusal a statement's error.
login=none
if [ -n "${PGPASSWORD:-}" ] && [ "$PGPASSWORD" = "${DSN_PASSWORD:-}" ] && [ "${PGUSER:-}" = "${DSN_USER:-}" ]; then login=env; fi
printf '%s login=%s\n' "$*" "$login" >>"$FAKE_DIR/psql-runs"
db="" sql="" file="" prev=""
for a in "$@"; do
  case $prev in
    -d) db=$a ;;
    -c) sql=$a ;;
    -f) file=$a ;;
  esac
  prev=$a
done
printf 'psql %s %s\n' "$db" "${sql:-$file}" >>"$FAKE_DIR/pod-calls"
case $sql in
  "create database dispatch")
    if [ -f "$FAKE_DIR/cloudsql-dispatch-db" ]; then
      echo 'ERROR:  database "dispatch" already exists' >&2
      exit 1
    fi
    : >"$FAKE_DIR/cloudsql-dispatch-db"
    ;;
  "select record::text from loadtest_restore.source") cat -- "$FAKE_DIR/restore-source" || exit 1 ;;
  "select pg_database_size('dispatch')") echo "${FAKE_RESTORED_BYTES:-10737418240}" ;;
  "select to_char(now() at time zone 'UTC', "*) date -u +%Y-%m-%dT%H:%M:%S.%3NZ ;;
  # shellcheck disable=SC2086 # FAKE_NEIGHBOUR_DBS is a list of names, one a line here
  "select datname from pg_database where datname like"*) [ -z "${FAKE_NEIGHBOUR_DBS:-}" ] || printf '%s\n' $FAKE_NEIGHBOUR_DBS ;;
  "select datname from pg_database order by 1") printf '%s\n' cloudsqladmin dispatch postgres template0 template1 ;;
  "select name || '=' || current_setting(name) from pg_settings")
    printf '%s\n' work_mem=4MB "track_io_timing=${FAKE_TRACK_IO_TIMING:-on}" max_connections=1000 effective_cache_size=45GB shared_buffers=20480MB
    ;;
  "select extname || '=' || extversion from pg_extension order by 1") printf '%s\n' pg_stat_statements=1.11 vector=0.8.1 ;;
  "select l.relation::regclass from pg_locks "*)
    running=$(cat -- "$FAKE_DIR/before-running" 2>/dev/null) || running=""
    if [ -n "$running" ]; then
      body=$(cat -- "$running" 2>/dev/null) || body=""
      if [[ $body =~ alter\ table\ ([a-z_]+) ]]; then
        echo "${BASH_REMATCH[1]}"
        echo waits >"$FAKE_DIR/before-lock"
      elif [[ $body =~ create\ index\ concurrently\ [a-z0-9_]+\ on\ ([a-z_]+) ]]; then
        echo "${BASH_REMATCH[1]}"
        echo taken >"$FAKE_DIR/before-lock"
      fi
      : >"$FAKE_DIR/before-probed"
    fi
    ;;
  "begin; set local lock_timeout = '1s'; lock table "*)
    if [ -n "${FAKE_BEFORE_LOCK_ERROR:-}" ]; then
      echo 'ERROR:  permission denied for table embeddings' >&2
      exit 1
    elif [ "$(cat -- "$FAKE_DIR/before-lock" 2>/dev/null)" = waits ]; then
      echo 'ERROR:  canceling statement due to lock timeout' >&2
      exit 1
    fi
    ;;
  # The meaning graphs the graph build made, each <partition>_hnsw of a partition of meaning_vectors.
  "select ic.relname from pg_inherits"*) printf '%s\n' meaning_vectors_p0_hnsw meaning_vectors_p1_hnsw ;;
  # The dump's snapshot a clone of a prepared copy holds (derive's read of its restore record).
  "select record->>'snapshot_time' from loadtest_restore.source") echo "${FAKE_DERIVE_SNAPSHOT:-2026-12-19T03:00:00.123456Z}" ;;
  # The meaning_vectors fill's row (prepare's PREPARE_FILL_SQL): FAKE_FILL_STATE where set, else
  # filling at the first read and done at every later one, so prepare's wait reads it again.
  "select case when done then 'done'"*)
    if [ -n "${FAKE_FILL_STATE:-}" ]; then
      echo "$FAKE_FILL_STATE"
    elif [ -f "$FAKE_DIR/fill-read" ]; then
      echo done
    else
      : >"$FAKE_DIR/fill-read"
      echo filling
    fi
    ;;
  # The related checks of a measured window as psql's one JSON document: of five rows, one in the
  # warm-up before the fake step's window (meta.json's 2026-10-28T10:00:00Z to 10:01:00Z), two in
  # it, one at its end and one in a later step, those the statement's created_at bounds hold (at or
  # after its >= bound, before its < or at or before its <= bound), a bound it does not give
  # holding every row, as Postgres reads the statement.
  *" from related_checks r where "*)
    rc_lo=$(sed -n "s/.*r\.created_at >= '\([^']*\)'.*/\1/p" <<<"$sql")
    read -r rc_op rc_hi < <(sed -n "s/.*r\.created_at \(<=\{0,1\}\) '\([^']*\)'.*/\1 \2/p" <<<"$sql") || :
    jq -cn --arg lo "$rc_lo" --arg op "${rc_op:-}" --arg hi "${rc_hi:-}" '
      def t: sub("\\.[0-9]+"; "") | sub("\\+00:00$"; "Z") | fromdateiso8601;
      [["5f0c-warm", "2026-10-28T09:59:59.5+00:00", "LGA", "found", 12.5, false, null],
       ["5f0c-in-1", "2026-10-28T10:00:00+00:00", "LGA", "none", null, true, "slot_wait"],
       ["5f0c-in-2", "2026-10-28T10:00:59.5+00:00", "LGB", "found", 7, false, null],
       ["5f0c-end", "2026-10-28T10:01:00+00:00", "LGA", "found", 3, false, null],
       ["5f0c-later", "2026-10-28T10:30:00+00:00", "LGB", "found", 4, false, null]] as $all
      | {columns: ["id", "created_at", "project_key", "outcome", "cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"],
         rows: [$all[] | select(($lo == "" or (.[1] | t) >= ($lo | t))
           and ($hi == "" or (if $op == "<=" then (.[1] | t) <= ($hi | t) else (.[1] | t) < ($hi | t) end)))]}'
    ;;
  # The recall pod's readiness read (RECALL_READY_SH), as Postgres answers it: the fill not done for
  # the first FAKE_RECALL_FILL_POLLS reads (FAKE_DIR/recall-ready-polls counts them) and done after,
  # then each key column of each valid btree index the instance holds: FAKE_DIR/recall-indexes where
  # the part wrote one, else the four pass indexes under the names Postgres gives them.
  "select 'fill', "*)
    polls=$(($(cat -- "$FAKE_DIR/recall-ready-polls" 2>/dev/null || echo 0) + 1))
    echo "$polls" >"$FAKE_DIR/recall-ready-polls"
    if ((polls > ${FAKE_RECALL_FILL_POLLS:-0})); then echo 'fill|true|||'; else echo 'fill|false|||'; fi
    if [ -f "$FAKE_DIR/recall-indexes" ]; then
      cat -- "$FAKE_DIR/recall-indexes"
    else
      printf '%s\n' 'key|issues|issues_project_key_status_idx|1|project_key' 'key|issues|issues_project_key_status_idx|2|status' \
        'key|search_items|search_items_project_key_kind_expr_idx|1|project_key' 'key|search_items|search_items_project_key_kind_expr_idx|2|kind' \
        "key|search_items|search_items_project_key_kind_expr_idx|3|(author ->> 'id'::text)" \
        'key|search_items|search_items_project_key_kind_issue_key_idx|1|project_key' 'key|search_items|search_items_project_key_kind_issue_key_idx|2|kind' \
        'key|search_items|search_items_project_key_kind_issue_key_idx|3|issue_key' \
        'key|search_items|search_items_project_key_kind_written_at_idx|1|project_key' 'key|search_items|search_items_project_key_kind_written_at_idx|2|kind' \
        'key|search_items|search_items_project_key_kind_written_at_idx|3|written_at'
    fi
    ;;
  # 114 is the test manifest's seed.migration.
  "select max(version) from schema_migrations") echo "${FAKE_SEED_MIGRATION:-114}" ;;
  "select to_regclass('loadtest.replay_ids') is not null and to_regclass('public.loadtest_replay_ids') is null")
    if [ -n "${FAKE_SEED_OLD_IDS:-}" ]; then echo t; else echo f; fi
    ;;
  "begin; alter table loadtest.replay_ids set schema public;"*) : >"$FAKE_DIR/seed-ids-moved" ;;
  "select to_regnamespace('loadtest') is null") echo t ;;
  # The fake loadgen replay-creator-sql's statement.
  "-- replay fixture preparation "*)
    changed=1
    [ "${FAKE_FIXTURE:-}" != unverified ] || changed=0
    jq -cn --arg sha "${sql#-- replay fixture preparation }" --argjson n "$changed" \
      '{ran: true, seed_dump_sha256: $sha, project: "LINUX", person: "person-seed", events_changed: $n}'
    ;;
esac
case $file in
  */mark.sql)
    if [ -f "$FAKE_DIR/copy-marker" ] || [ -s "$FAKE_DIR/neighbour-runs" ] || [ -n "${FAKE_MARK_OTHER_DB:-}" ]; then
      echo "psql:$file:17: ERROR:  refusing to mark: not this copy's address, another database or session, no pg_read_all_stats, or already marked" >&2
      exit 3
    fi
    for a in "$@"; do [[ $a != copy_instance=* ]] || printf '%s\n' "${a#copy_instance=}" >"$FAKE_DIR/copy-marker"; done
    exit 0
    ;;
  */guard.sql)
    [ -z "${FAKE_GUARD_REFUSE_MARKED:-}" ] && [ -f "$FAKE_DIR/copy-marker" ] && [[ " $* " =~ \ neighbour_prefix=[^\ ] && " $* " =~ \ instance_prefix=[^\ ] ]] && exit 0
    echo "psql:$file:11: ERROR:  refusing: not the marked copy" >&2
    exit 3
    ;;
esac
if [ -n "$file" ]; then
  if [[ $file == */before-multiply-*.sql ]]; then
    rm -f -- "$FAKE_DIR/before-probed" "$FAKE_DIR/before-lock"
    printf '%s' "$file" >"$FAKE_DIR/before-running"
    for _ in $(seq 100); do
      [ ! -f "$FAKE_DIR/before-probed" ] || break
      read -r -t 0.1 <>"$FAKE_DIR/sample-hold" || :
    done
    rm -f -- "$FAKE_DIR/before-running"
  fi
  if [ -n "${FAKE_SQL_FILE_FAIL:-}" ]; then
    echo "psql:$file:1: ERROR:  relation \"embeddings_missing\" does not exist" >&2
    exit 3
  fi
  echo 'CREATE INDEX'
fi
EOF

cat >"$bin/hostname" <<'EOF'
#!/usr/bin/env bash
echo test-worker-0
EOF

# The fake sleep: apply_manifest's 3 s wait between tries, and a wait of any of FAKE_FAST_SLEEP's
# seconds (space-separated: kube_read's 5 s, the daemons' 60 s, runner_wait's 15 s and the disk
# watcher's 30 s, where a test sets them), are recorded and return at once; every other sleep (the
# daemons' loops, their start waits) is the real one. FAKE_DIR/clock, where a test makes it, is a
# fake epoch second that each recorded wait moves forward by its seconds: a cluster.sh whose now()
# or timer_now() the test replaced reads its bound on it, so a bound of minutes costs the test no
# real second.
#
# FAKE_SLEEP_GATE=FILE holds each 60-second nap until FILE exists.
# A nap past the gate follows the rules above. A daemon removes its own pidfile
# when it stops, and with FAKE_FAST_SLEEP's fast periods it stops as soon as the last command of
# its run has ended -- before the case that ran that command reads the pidfile, or after, as the
# box schedules them. A command run with the gate leaves its daemons in their first period, alive
# and with their pidfiles, until the case has read their pids and made FILE. A step run with the
# gate leaves runner_wait in a nap the same way. The wait is in real 0.05 s naps, and
# it ends too once FAKE_DIR is gone, so a daemon the suite's cleanup missed does not wait for ever.
#
# FAKE_SLEEP_HOLD=SECONDS: a sleep of SECONDS that comes once sleep.log already records one holds
# until a signal ends it, as the TERM a disk watcher takes ends the nap it is in, or until FAKE_DIR
# is gone. So the first such sleep is the fast one FAKE_FAST_SLEEP makes it, and the next naps
# until the case sends its signal, however long a loaded box takes to send it.
#
# Every call, fast or real, of any length, is also a line "CALLER SECONDS" in naps.log. CALLER is
# the pid of the shell that napped, so naps_by can count that shell's naps of every length. The
# two disk watcher stop cases use their own caller pids to add "CALLER check WHAT" lines.
cat >"$bin/sleep" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s %s\n' "\$PPID" "\$*" >>"\$FAKE_DIR/naps.log"
if [ "\$*" = 60 ] && [ -n "\${FAKE_SLEEP_GATE:-}" ]; then
  until [ -e "\$FAKE_SLEEP_GATE" ] || [ ! -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
fi
if [ "\$*" = "\${FAKE_SLEEP_HOLD:-}" ] && grep -qxF -- "\$*" "\$FAKE_DIR/sleep.log" 2>/dev/null; then
  while [ -d "\$FAKE_DIR" ]; do $real_sleep 0.05; done
  exit 0
fi
if [ "\$*" = 3 ] || [[ " \${FAKE_FAST_SLEEP:-none} " == *" \$* "* ]]; then
  printf '%s\n' "\$*" >>"\$FAKE_DIR/sleep.log"
  # One writer at a time (flock), and each new second published whole by a rename, so a wait that
  # reads the clock while another process's wait moves it never reads it empty or half written,
  # and two waits that move it at once lose neither's seconds.
  if [ -f "\$FAKE_DIR/clock" ] && [[ \$* =~ ^[0-9]+\$ ]]; then
    {
      flock 9
      printf '%s\n' "\$((\$(<"\$FAKE_DIR/clock") + \$*))" >"\$FAKE_DIR/clock.\$\$"
      mv -f -- "\$FAKE_DIR/clock.\$\$" "\$FAKE_DIR/clock"
    } 9>>"\$FAKE_DIR/clock.lock"
  fi
  exit 0
fi
exec $real_sleep "\$@"
EOF

# The jq stand-in is on PATH only during part path and case (ff) in waits. It records arguments in
# jq-argv.log, one call a line, then runs the real jq. In path, no_credential_in_args reads that log
# as it reads kubectl.log, since any pod user can read arguments in /proc/<pid>/cmdline.
# Case (ff) uses the stand-in to hold each daemon before it writes its pidfile.
#
# FAKE_DAEMON_START_NAPS=N holds a daemon's start, as a loaded machine does: the first jq call of a
# `cluster.sh _heartbeat` or `_sampler` on its run's state.json, which use_run makes before the
# daemon writes its pidfile, waits until the shell that started the daemon (the waiter, the first
# process above the daemon that is not the daemon) has taken N more naps through the fake sleep,
# of any length (naps.log), as start_daemon naps while it waits; or until that shell is gone, as
# a start_daemon that gave up is. Each held start is a line "NAME RUN_DIR" in daemon-start-holds,
# and its end a line "NAME RUN_DIR NAPS" in daemon-start-releases, NAPS the naps the waiter took
# meanwhile or "gone". The hold polls in real 0.01 s naps, and it ends too once FAKE_DIR is gone.
real_jq=$(PATH=$real_path command -v jq)
cat >"$tmp/jq-stand-in" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_DIR:-}" ] || [ ! -d "\$FAKE_DIR" ] || printf '%s\n' "\$*" >>"\$FAKE_DIR/jq-argv.log"
if [ -n "\${FAKE_DAEMON_START_NAPS:-}" ] && [[ \${!#} == */state.json ]]; then
  case \$(tr '\0' ' ' <"/proc/\$PPID/cmdline" 2>/dev/null) in
    *" _heartbeat --namespace "*) held=heartbeat ;;
    *" _sampler --namespace "*) held=sampler ;;
    *) held="" ;;
  esac
  run_dir=\${!#}
  run_dir=\${run_dir%/state.json}
  if [ -n "\$held" ] && [ ! -e "\$run_dir/\$held.pid" ] && ! grep -qxF -- "\$held \$run_dir" "\$FAKE_DIR/daemon-start-holds" 2>/dev/null; then
    printf '%s %s\n' "\$held" "\$run_dir" >>"\$FAKE_DIR/daemon-start-holds"
    # The waiter: up from jq's parent past every process that runs the daemon's command line (the
    # daemon, and a subshell of it where the call is a command substitution).
    waiter=\$PPID
    while tr '\0' ' ' <"/proc/\$waiter/cmdline" 2>/dev/null | grep -q -- " _\$held --namespace "; do
      stat=\$(<"/proc/\$waiter/stat")
      read -r _ waiter _ <<<"\${stat##*) }"
    done
    naps() { awk -v p="\$waiter" '\$1 == p { n++ } END { print n + 0 }' "\$FAKE_DIR/naps.log" 2>/dev/null || echo 0; }
    from=\$(naps)
    released=gone
    while [ -d "/proc/\$waiter" ] && [ -d "\$FAKE_DIR" ]; do
      n=\$(naps)
      if ((n >= from + FAKE_DAEMON_START_NAPS)); then released=\$((n - from)); break; fi
      $real_sleep 0.01
    done
    [ ! -d "\$FAKE_DIR" ] || printf '%s %s %s\n' "\$held" "\$run_dir" "\$released" >>"\$FAKE_DIR/daemon-start-releases"
  fi
fi
exec $real_jq "\$@"
EOF
chmod +x "$bin"/* "$tmp/jq-stand-in"

export FAKE_DIR=$fake FAKE_NS=$ns
export LOADTEST_CLUSTER_ROOT=$tmp/root
export POD_UID=00000000-1111-2222-3333-444444444444 LEGION_ISSUE=TEST-1
export PATH="$bin:$PATH"
unset FAKE_SAMPLE FAKE_CP_GROWING FAKE_LOADGEN_FAIL FAKE_QUIET FAKE_STORED_ORDER \
  FAKE_FAST_SLEEP FAKE_TYPING_RC \
  FAKE_PG_DF_SEQ FAKE_PG_DF_DELAY FAKE_RC_UNTIL_STOP FAKE_RC_UNTIL_KILL \
  FAKE_RUNNER_EXEC_FAIL FAKE_RUNNER_EXEC_FAIL_AT_STOP FAKE_RUNNER_EXEC_FAIL_AT_KILL FAKE_RUNNER_EXEC_FAIL_AT_START \
  FAKE_SLEEP_GATE FAKE_SLEEP_GATE_SECONDS FAKE_SLEEP_GATE_FROM FAKE_SLEEP_HOLD \
  FAKE_IDENTITY_ANSWER FAKE_LISTENER_NO_PRINCIPAL FAKE_MINT_TOKEN FAKE_LOADGEN_NO_MINT FAKE_DAEMON_START_NAPS \
  FAKE_DRIVE_HOLD FAKE_DRIVE_SAMPLED FAKE_DRIVE_NO_HOLD FAKE_DRIVE_RC FAKE_JUDGE_RC FAKE_METADATA_FAIL \
  FAKE_DRIVE_POD_WAIT_POLLS FAKE_REPLAY_NULL_DEFAULT FAKE_UV_FETCH \
  FAKE_MIGRATE FAKE_MIGRATE_IMAGE FAKE_MIGRATE_POLLS FAKE_MIGRATE_FAIL FAKE_MIGRATE_POD_GONE FAKE_READYZ_MISSING FAKE_RC_FAIL_JOB \
  CLUSTER_TEST_OVERRIDE CLUSTER_TEST_JQ_FAULT FAKE_KILL_REMOVES CLUSTER_TEST_REFUSE \
  FAKE_HUB_DF_DIR FAKE_HUB_DF_FAIL FAKE_HUB_PVCS FAKE_RUN_OBJECTS_FAIL FAKE_EVENTS_FAIL \
  FAKE_POD_WATCH_FAIL FAKE_POD_WATCH_ERROR FAKE_SAMPLE_FILTER_REFUSE FAKE_DELIVERY_SETTINGS_FAIL \
  FAKE_SCRATCH_SQL_FAIL FAKE_SCRATCH_ADDRESS FAKE_HNSW FAKE_HNSW_M1_MISSING FAKE_COPY_MULTIPLE FAKE_JUDGE_INPUT_FAIL FAKE_SQL_FILE_FAIL FAKE_SEARCH_P95 \
  FAKE_NEIGHBOUR_DBS FAKE_GRAPH_COLD FAKE_GRAPH_COLD_PREWARM FAKE_PREWARM_RATE_NONE FAKE_GRAPH_LATE FAKE_GRAPH_STALL_BAD FAKE_FILL_STATE \
  FAKE_GRAPH_HOLD FAKE_YIELD_AT_CURRENT FAKE_SCRATCH_TRACK_IO FAKE_HUB_STREAMS FAKE_GRAPH_TAKES FAKE_CALIBRATE_PROFILE
# The session that runs up labels every pod of the copy: none, but where a case sets one, so
# the session that runs this suite labels nothing.
unset OMP_SESSION_ID DISPATCH_SESSION_ID PI_SESSION_ID
export DISPATCH_URL=http://dispatch.invalid DISPATCH_TOKEN_FILE=$fake/token
# The manifest names no issue: the operator does, and replay-prepare refuses without it.
export LOADTEST_REPLAY_ISSUE=INFRA-639
echo fake-token >"$fake/token"
# The seed's counts query, as common.sh holds it: the fake kubectl answers every count only for
# exactly this query, so a cluster.sh seed that asks for less is seen.
(
  # shellcheck source=packages/envoy/loadtest/common.sh
  source "$here/../common.sh"
  printf '%s' "$SEED_COUNTS_SQL"
) >"$fake/seed-counts.sql"

readonly commit_ok=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
mkdir -p "$fake/git-trees"
so_files=(packages/envoy/internal/dispatch/docs/storedorder.go packages/envoy/cmd/dispatch/storedorder.go)
so_registry=packages/envoy/cmd/dispatch/subcommands.go
# The table's opener, an entry before the overlay's place, and INFRA-707's stored-order entry.
so_opener='var subcommands = []subcommand{'
so_census=$'\t{"census", func(ctx context.Context, _ []string, env settingValues, stdout, stderr io.Writer) int {\n\t\treturn census(ctx, env.get("DATABASE_URL"), stdout, stderr)\n\t}},'
so_entry=$'\t{"stored-order", func(ctx context.Context, args []string, env settingValues, stdout, _ io.Writer) int {\n\t\treturn storedOrder(ctx, args, env.get("DATABASE_URL"), stdout)\n\t}},'
# fake_tree SHA SUBCOMMANDS PATH...: the fake git store's commit SHA, whose tree holds go.mod,
# cmd/dispatch/main.go, the subcommand table (content SUBCOMMANDS) and each PATH.
fake_tree() {
  local sha=$1 table=$2
  shift 2
  printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go "$so_registry" "$@" >"$fake/git-trees/$sha"
  mkdir -p "$fake/git-files/$sha/${so_registry%/*}"
  printf 'package main\n\n%s\n' "$table" >"$fake/git-files/$sha/$so_registry"
}
fake_tree "$commit_ok" "$(printf '%s\n' "$so_opener" "$so_census" "$so_entry" '}')" "${so_files[@]}"
# The browsertype commit, whose tree has loadtest/browsertype.
readonly commit_bt=abababababababababababababababababababab
printf '%s\n' packages/envoy/go.mod packages/envoy/cmd/dispatch/main.go packages/envoy/loadtest/browsertype/main.go >"$fake/git-trees/$commit_bt"
jq -n '{window_start: "2026-10-28T10:00:00Z", window_end: "2026-10-28T10:01:00Z"}' >"$fake/stepdir/meta.json"
echo '{"config": {"step": "fake"}}' >"$fake/stepdir/summary.json"
printf 'heap profile: fake\n# runtime.MemStats\n# HeapInuse = 1\n' >"$fake/stepdir/heap.txt"

# The replay's fixture: two bundle parts and one seed dump part, served by the fake curl by slug.
mkdir -p "$fake/parts"
for slug in fake-replay-tar-zst-part00 fake-replay-tar-zst-part01 fake-seed-dump-part00; do
  head -c 3000 /dev/urandom >"$fake/parts/$slug"
done

# part_entry FILE SLUG: a manifest part entry for FAKE_DIR/parts/SLUG.
part_entry() {
  jq -n --arg f "$1" --arg s "$2" --arg sha "$(sha256sum <"$fake/parts/$2" | cut -d' ' -f1)" --argjson b "$(stat -c %s "$fake/parts/$2")" \
    '{file: $f, slug: $s, version: 1, bytes: $b, sha256: $sha}'
}

# write_manifest OUT: a schema 1 replay manifest of the fixture's parts whose seed (at migration
# 121, the fake Postgres's) passes its seed check, with both counts 0.
write_manifest() {
  jq -n --argjson b0 "$(part_entry fake-replay.tar.zst.part00 fake-replay-tar-zst-part00)" \
    --argjson b1 "$(part_entry fake-replay.tar.zst.part01 fake-replay-tar-zst-part01)" \
    --argjson s0 "$(part_entry fake-seed.dump.part00 fake-seed-dump-part00)" \
    --arg tar "$(cat "$fake/parts/fake-replay-tar-zst-part00" "$fake/parts/fake-replay-tar-zst-part01" | sha256sum | cut -d' ' -f1)" \
    --arg dump "$(sha256sum <"$fake/parts/fake-seed-dump-part00" | cut -d' ' -f1)" \
    '{schema: 1, project: "FAKE", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      bundle: {tar_zst_sha256: $tar, parts: [$b0, $b1]},
      seed: {dump_sha256: $dump, migration: 121,
        check: {passed: true, version_size_mismatches: 0, anchors_outside_logged_block: 0}, parts: [$s0]}}' >"$1"
}
readonly seeded=$fake/replay-seeded.json
write_manifest "$seeded"

# write_pods [DISPATCH_RESTARTS [DISPATCH_REASON]]: the full list and its role-filtered replies.
write_pods() {
  local role roles
  local filter='if $role == "" then . else .items |= map(select(.metadata.labels["dispatch-loadtest/role"] == $role)) end'
  jq -n --argjson r "${1:-0}" --arg reason "${2:-}" --arg rp "$runner_pod" '
    def c($name): {name: $name, restartCount: 0, lastState: {}};
    def pod($name; $role; $containers): {metadata: {name: $name, labels: {"dispatch-loadtest/role": $role}},
      spec: {nodeName: "node-1", containers: [$containers[] | {name, image: "example.io/x@sha256:00", resources: {}}]},
      status: {phase: "Running", containerStatuses: $containers}};
    {items: [
      (pod("dispatch-5d9c"; "dispatch"; [{name: "envoy-dispatch", restartCount: $r,
        lastState: (if $reason == "" then {} else {terminated: {reason: $reason}} end)}, c("pprof")])
        | .metadata.labels += {"dispatch-loadtest/deployment": "dispatch", "dispatch-loadtest/api": "true"}),
      pod("postgres-0"; "postgres"; [c("postgres")]),
      pod("nats-0"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-1"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-2"; "nats"; [c("nats"), c("reloader")]),
      pod("nats-box-7f6d"; "nats-box"; [c("nats-box")]),
      pod("listener-6b8f"; "listener"; [c("envoy-listener")]),
      pod($rp; "runner"; [c("runner")])]}' >"$fake/pods.json"
  roles=$(jq -r '[.items[].metadata.labels["dispatch-loadtest/role"]] | unique[]' "$fake/pods.json")
  while IFS= read -r role; do
    jq --arg role "$role" "$filter" "$fake/pods.json" >"$fake/pods.role.$role.json"
  done <<<"$roles"
  # Underscores are outside the fake kubectl's role-selector alphabet.
  jq --arg role '__missing__' "$filter" "$fake/pods.json" >"$fake/pods-empty.json"
}

# split_pods [IMAGE]: the fake's Dispatch pods as a copy of --layout split runs them, in place of
# write_pods' one: dispatch-a1 and dispatch-a2 of the Deployment dispatch (api,rooms) and
# dispatch-worker-w1 of dispatch-worker, each with the labels dispatch.yaml gives it and its
# envoy-dispatch container of IMAGE (default the fixture's).
split_pods() {
  jq --arg image "${1:-example.io/x@sha256:00}" '.items |= (map(select(.metadata.labels["dispatch-loadtest/role"] != "dispatch")) + [
    {name: "dispatch-a1", d: "dispatch", api: "true"}, {name: "dispatch-a2", d: "dispatch", api: "true"},
    {name: "dispatch-worker-w1", d: "dispatch-worker", api: "false"}] | map(if .d then
      {metadata: {name: .name, labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": .d, "dispatch-loadtest/api": .api}},
       spec: {nodeName: "node-1", containers: [{name: "envoy-dispatch", image: $image, resources: {}}, {name: "pprof", image: "example.io/x@sha256:00", resources: {}}]},
       status: {phase: "Running", podIP: "10.0.0.\(.name | length)", containerStatuses: [{name: "envoy-dispatch", restartCount: 0, lastState: {}}, {name: "pprof", restartCount: 0, lastState: {}}]}}
      else . end))' "$fake/pods.json" >"$fake/pods.split.json"
  mv -- "$fake/pods.split.json" "$fake/pods.json"
  jq '.items |= map(select(.metadata.labels["dispatch-loadtest/role"] == "dispatch"))' "$fake/pods.json" >"$fake/pods.role.dispatch.json"
}

reset_fake() {
  rm -f -- "$fake/lock.json" "$fake/applied.yaml" "$fake/created.yaml" "$fake/kubectl.log" "$fake/jq-argv.log" "$fake/seeded" "$fake/runner-starts" "$fake/runner-credentials" "$fake/loadgen.log" \
    "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls" "$fake/rc-kill-polls" "$fake/df-seq" \
    "$fake/sleep.log" "$fake/replay-template" "$fake/pod-dump" \
    "$fake/stored-order.log" "$fake/go-dispatch.log" "$fake/go-browsertype.log" "$fake/git.log" \
    "$fake/go-dispatch-tree.log" "$fake/go-subcommands.go" "$fake/runner-exec-fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/lock-get-started" "$fake/lock-get-go" \
    "$fake/fixturebuckets.log" "$fake/fixture-marker" "$fake/applies-ok.log" \
    "$fake/identity-probes" "$fake/identity-probe-times" "$fake/identity-answers" "$fake/mint-help.log" "$fake/clock" \
    "$fake"/served-* "$fake/legion-settings-runs" "$fake/legion-publishing" "$fake/delivery-settings-runs" \
    "$fake/naps.log" "$fake/daemon-start-holds" "$fake/daemon-start-releases" \
    "$fake/guard-runs" "$fake/rank-clone-runs" "$fake/rank-clone-done" "$fake/copy-full-failed" "$fake/reuse-checks" \
    "$fake/drive-job.log" "$fake/drive-credentials" "$fake/drive-term" "$fake/drive-term-at" "$fake/drive-pod-wait-polls" \
    "$fake/pods.role.drive.json" "$fake/cgroup-merge-roles.log" \
    "$fake/pods.role.restore.json" "$fake/restore-job.log" "$fake/restore-runs" "$fake/restore-stdin" "$fake/restore-source" "$fake/pod-cpu.log" "$fake"/podlog.* \
    "$fake/dispatch-delete.log" "$fake/replay-ids-move.sql" "$fake/fixture-preparation.sql" "$fake/mix-credentials-runs" \
    "$fake"/job.migrate-* "$fake/jobs.yaml" "$fake/job-events.log" "$fake/term-sent" "$fake/seed-migrated" "$fake/runner-running" \
    "$fake/run-objects.json" "$fake/events.json" \
    "$fake"/sq.*.yaml "$fake/scratch-sql.yaml" "$fake/scratch-sql-calls" "$fake/scratch-sql-events" "$fake/psql-runs" "$fake/pod-calls" \
    "$fake/cloudsql-dispatch-db" "$fake/hnsw-runs" "$fake/prewarm-runs" "$fake/job-files-runs" "$fake/judge-input-runs" "$fake/runner-cps" \
    "$fake/neighbour-runs" "$fake/graph-runs" "$fake/graph-stall-logs" "$fake/fill-read" "$fake/named.yaml" "$fake"/*-lock.json "$fake/mark-ready-runs" \
    "$fake/before-probed" "$fake/before-running" "$fake/before-lock" "$fake"/catalog.*.yaml "$fake/catalog-events" \
    "$fake"/recall.* "$fake/recall-events" "$fake/recall-ready-polls" "$fake/recall-indexes" "$fake"/secret.*.json "$fake/steps-current" "$fake/copy-marker"
  rm -rf -- "$fake/runner" "$fake/bundle-fixture" "$fake/drive" "$fake/restore" "$fake"/recall-cm.* "$fake"/recall-work.* "$fake/graph-jobs" "$fake/window-end-files"
  write_pods
  # The runner Job's one pod, as get pod -l job-name=runner answers it; a part that tests the
  # two-pod refusal overwrites this with two names before its up.
  printf '%s\n' "$runner_pod" >"$fake/runner-pods"
  echo '1600000 100000' >"$fake/cpu.max"
}

# run_cluster ARGS: cluster.sh ARGS, its output in $tmp/out and its status in RC.
run_cluster() {
  set +e
  bash "$cluster" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# run_cluster_fake_clock ARGS: run_cluster ARGS with cluster.sh's now() on a fake clock:
# FAKE_DIR/clock, which starts at clock_start and moves only by the fake sleep's waits. A bound the
# command reads by now() then costs a test no real second, and a time it measures from now() is
# the one the test set up, however long a loaded machine takes to run the command.
readonly clock_start=1800000000
cat >"$tmp/cluster-fake-clock.sh" <<EOF
source "$cluster"
now() { printf %s "\$(<"\$FAKE_DIR/clock")"; }
main "\$@"
EOF
run_cluster_fake_clock() {
  printf '%s\n' "$clock_start" >"$fake/clock"
  set +e
  bash "$tmp/cluster-fake-clock.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}

# no_create: no kubectl call so far created or applied anything.
no_create() {
  ! grep -qE "^-n $ns (create|apply) " "$fake/kubectl.log" 2>/dev/null
}

# own_calls_mark: a mark for own_calls_since, the number of calls in kubectl-calls.log now.
own_calls_mark() { wc -l <"$fake/kubectl-calls.log" 2>/dev/null || echo 0; }

# own_calls_since MARK: the kubectl calls made since MARK (own_calls_mark) by this test's own
# session, one per line: the commands it runs (run_cluster, or a sourced helper) share its session,
# and the run's daemons, each a session of its own (setsid), are left out, so a heartbeat patch or
# a sampler exec that lands meanwhile is never read as the command's own call.
own_calls_since() {
  local sid
  sid=$(sed -E 's/^.*\) //' "/proc/$$/stat" | cut -d' ' -f4)
  awk -F '\t' -v from="$1" -v g="$sid" 'NR > from && $1 == g { sub(/^[^\t]*\t/, ""); print }' \
    "$fake/kubectl-calls.log" 2>/dev/null || true
}

# logged_steps PREFIX: the step names, in argument order, of the last loadgen call that started
# with PREFIX.
logged_steps() {
  local words=() w names=()
  read -ra words < <(grep -- "^$1 " "$fake/loadgen.log" | tail -n1)
  for w in "${words[@]}"; do
    if [[ $w == */steps/* ]]; then names+=("${w##*/}"); fi
  done
  printf '%s\n' "${names[*]}"
}

# The stand-ins' answer times every up and replay-mix needs, no sample of production's record being
# at hand: the words that state why, which become each fallback's reason, and the stub embedder's
# stated times of a meaning search and of a document embedding call. identity_no_record is the
# sign-in stand-in's, which part sign-in replaces with a sample beside the others'
# (other_stand_in_args); file_store_no_record the file store's. legion_sample is a sample of
# production's whole read lines of the mix's named day, of two projects, for the Legion daemons'
# stand-in, which replay-mix needs. mix_day is the mix's named day as a sample states it.
readonly file_store_why="the bucket's request counts hold no answer time of the day"
readonly legion_sample=$tmp/legion-sample.json
readonly mix_day='"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z"'
printf '%s\n' '{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-11-30T08:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGA reason=gap reasons=gap stateSeq=100 stateId=s1 stateRun=r1 bytes=40000 duration=1.2s started=2026-11-30T08:00:00Z ok=true rows=3",' \
  '"time=2026-11-30T09:00:00Z level=INFO msg=\"legion intake: whole read\" project=LGB reason=retry reasons=retry stateSeq=13 stateId=s2 stateRun=r2 bytes=20000 duration=900ms started=2026-11-30T09:00:00Z ok=true rows=3"]}' >"$legion_sample"
identity_no_record=(--identity-no-record "the test's sign-in has no record of the day")
file_store_no_record=(--file-store-no-record "$file_store_why")
other_stand_in_args=(--chat-no-record "the test's answerer has no record of the day" --gateway-no-record "the test's model gateway has no record of the day"
  --broker-no-record "the test's broker has no record of the day")
stand_in_args=("${other_stand_in_args[@]}" "${identity_no_record[@]}" "${file_store_no_record[@]}")
embed_args=(--embed-no-record "no record of production's embedding calls holds the test's day" --stub-embed-latency 250ms --stub-embed-documents-latency 100ms)
up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --legion-sample "$legion_sample")
# The 36-character session id that the retained session-label cases give up.
readonly session_id=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37
# The saved mix cluster.sh replay-mix replays. tenfold reads its source bounds for the copy census;
# the rest of its content is loadgen's to read, and the fake loadgen never opens it.
readonly replay_mix_file=$tmp/mix-2026-11-30.json
echo '{"schema": 1, "source": {"from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z"}}' >"$replay_mix_file"

# pod_field PATH [FILE...]: one line for each pod the manifests in FILE (or the standard input) make
# -- each Deployment's, StatefulSet's and Job's pod template (spec.template.<PATH>) and each bare Pod
# (<PATH>) -- "<kind>/<name> <value>": the value at PATH, a pod-relative key path such as
# metadata/labels/theorem.dev/omp-session, as the YAML holds it, or "-" where the pod has none.
# Documents end at `---` and at a file's end; each key's path comes from its indentation, and a
# block scalar's lines are skipped.
pod_field() {
  local want=$1
  shift
  awk -v want="$want" '
    function flush() {
      if (kind == "Deployment" || kind == "StatefulSet" || kind == "Pod" || kind == "Job") print kind "/" name, (value == "" ? "-" : value)
      kind = name = value = ""
      n = 0
      block = -1
    }
    BEGIN { block = -1 }
    FNR == 1 { flush() }
    /^---$/ { flush(); next }
    /^[[:space:]]*(#.*)?$/ { next }
    {
      indent = match($0, /[^ ]/) - 1
      if (block >= 0) {
        if (indent > block) next
        block = -1
      }
      line = substr($0, indent + 1)
      if (line ~ /^- /) {
        while (n > 0 && (ind[n] > indent || (ind[n] == indent && key[n] == "-"))) n--
        n++; ind[n] = indent; key[n] = "-"
        indent += 2
        line = substr(line, 3)
      }
      if (!match(line, /^[^ :#][^:]*:( |$)/)) next
      k = substr(line, 1, RLENGTH)
      sub(/: ?$/, "", k)
      v = substr(line, RLENGTH + 1)
      while (n > 0 && ind[n] >= indent) n--
      n++; ind[n] = indent; key[n] = k
      path = key[1]
      for (i = 2; i <= n; i++) path = path "/" key[i]
      if (path == "kind") kind = v
      else if (path == "metadata/name") name = v
      else if (path == (kind == "Pod" ? "" : "spec/template/") want) value = v
      if (v ~ /^[|>][-+0-9]*$/) block = indent
    }
    END { flush() }' "$@"
}

# pod_sessions: pod_field's lines for the theorem.dev/omp-session label of the manifests on the
# standard input.
pod_sessions() {
  pod_field metadata/labels/theorem.dev/omp-session
}

# pods_with VALUE: pod_sessions' lines, sorted, for the seven pods of the copy, each with VALUE.
pods_with() {
  local pod
  for pod in Deployment/dispatch Deployment/listener Deployment/nats-box Deployment/oidc-issuer Job/runner StatefulSet/nats StatefulSet/postgres; do
    printf '%s %s\n' "$pod" "$1"
  done
}

# checker_refused WHAT: up's refusal of WHAT left nothing: no kubectl create or apply, no lock, no
# envoy-dispatch built, and no checker scratch directory.
checker_refused() {
  no_create || fail "up created something before refusing $1"
  [ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing $1"
  [ ! -s "$fake/go-dispatch.log" ] || fail "up built envoy-dispatch before refusing $1"
  [ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after refusing $1"
}

# A 150Gi volume with 10% free, as the fake df reports it.
readonly pg_size=161061273600 pg_used_high=144955146240 pg_free_high=16106127360
# df_seq LINE...: the readings the fake kubectl answers with, in order, the last repeated.
df_seq() {
  printf '%s\n' "$@" >"$fake/df-seq"
  rm -f -- "$fake/rc-polls" "$fake/runner-stops"
}

# write_lock RUN HEARTBEAT [UID]: another run's lock ConfigMap.
write_lock() {
  jq -n --arg run "$1" --arg hb "$2" --arg uid "${3:-99999999-8888-7777-6666-555555555555}" \
    '{metadata: {name: "dispatch-loadtest-lock"}, data: {"holder-pod": "other-worker-3", "holder-uid": $uid,
      issue: "OTHER-9", run: $run, started: $hb, heartbeat: $hb}}' >"$fake/lock.json"
}
readonly other_run=lt-20261028t080000-beef

# session_live SID: each live process (no zombie) of session SID, "pid command line" a line; true
# when there is one. A daemon cluster.sh starts under setsid leads a session of its own, its pid
# the session's id, and every child it starts, its role loops and their kubectl execs among them,
# stays in it.
session_live() {
  local stat line state sid pid found=1
  for stat in /proc/[0-9]*/stat; do
    { read -r line <"$stat"; } 2>/dev/null || continue
    read -r state _ _ sid _ <<<"${line##*) }"
    if [ "$sid" != "$1" ] || [ "$state" = Z ]; then continue; fi
    pid=${stat#/proc/}
    pid=${pid%/stat}
    printf '%s %s\n' "$pid" "$(tr '\0' ' ' <"/proc/$pid/cmdline" 2>/dev/null)"
    found=0
  done
  return "$found"
}

# session_gone SID: no live process of session SID is left, for wait_for, which shows the ones
# left at its last poll.
session_gone() { ! session_live "$1"; }

# copy_credentials: the three credentials of the run in run_dir as a runner job reads them, one a
# line in RUNNER_CREDENTIALS' order and with its file's name: dispatch-token, listener-token,
# pg-url. A run whose state.json lacks one fails here, so no check below compares against nothing.
copy_credentials() {
  local dt lt pw
  dt=$(jq -r '.secrets.dispatch_token // empty' "$run_dir/state.json")
  lt=$(jq -r '.secrets.listener_token // empty' "$run_dir/state.json")
  pw=$(jq -r '.secrets.pg_password // empty' "$run_dir/state.json")
  [ -n "$dt" ] && [ -n "$lt" ] && [ -n "$pw" ] || fail "$run_dir/state.json lacks a credential of the copy"
  printf '%s\n' "dispatch-token $dt" "listener-token $lt" "pg-url postgres://dispatch:$pw@postgres.$ns.svc:5432/dispatch?sslmode=disable"
}

# The run's state must identify the checker built from the dispatch commit, with no overlay
# and with the hash of the binary in run_dir. Keep the record for later comparisons.
assert_dispatch_checker() {
  checker=$(jq -c .stored_order "$run_dir/state.json")
  jq -e --arg c "$commit_ok" --arg s "$(sha256sum <"$run_dir/envoy-dispatch" | cut -d' ' -f1)" \
    '. == {dispatch_commit: $c, built_from: $c, overlay_source: null, overlay_files: [], registration: null, renderer_matches: true, sha256: $s}' \
    <<<"$checker" >/dev/null || fail "$1 does not record the checker built from the dispatch commit and its sha256: $checker"
}

# job_credentials JOB: the runner job JOB read the copy's three credentials from files of mode 600
# in a directory of mode 700 of its own, each holding the copy's own value (credential_reader's
# record), and that directory is gone once the job has ended: the EXIT trap of the runner sh that
# waited on the job removed it. A detached job's removal lands a moment after its start returned.
job_credentials() {
  local job=$1 naps=0 file value creds
  creds=$(copy_credentials)
  while compgen -G "$fake/runner/work/secrets/$job.*" >/dev/null; do
    ((++naps <= 200)) || fail "runner job $job's credentials are still in the runner after it ended: $(ls -ld "$fake/runner/work/secrets/$job".*)"
    sleep 0.05
  done
  while read -r file value; do
    grep -qxF -- "$job $file 600 700 $value" "$fake/runner-credentials" 2>/dev/null ||
      fail "runner job $job read no $file of mode 600, in a directory of mode 700, holding the copy's own value: $(grep "^$job " "$fake/runner-credentials" 2>/dev/null)"
  done <<<"$creds"
}

# line_of PATTERN [first|last]: the line number in kubectl.log of PATTERN's first (or last) match.
line_of() {
  local n
  n=$(grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi)
  [ -n "$n" ] || fail "kubectl.log has no '$1'"
  printf '%s\n' "$n"
}

# doc_of KIND NAME [FILE]: the last document of FILE (default the fake's applied.yaml) whose kind is
# KIND and whose metadata name is NAME, as applied: renders and their documents end at `---`.
doc_of() {
  awk -v k="kind: $1" -v n="  name: $2" '
    $0 == "---" { if (kind && name) last = doc; doc = ""; kind = name = 0; next }
    { doc = doc $0 "\n" }
    $0 == k { kind = 1 }
    $0 == n { name = 1 }
    END { if (kind && name) last = doc; printf "%s", last }' "${3:-$fake/applied.yaml}"
}

# manifest_deadlines FILE...: each render in FILEs (renders end at `---`) whose first line names its
# manifest and that sets activeDeadlineSeconds, as that manifest and the deadline, sorted, each pair
# once: "runner.yaml 172800".
manifest_deadlines() {
  awk '$0 == "---" { n = 0; next }
    ++n == 1 { m = ($1 == "#" && $2 ~ /^[a-z-]+\.yaml:$/) ? substr($2, 1, length($2) - 1) : "" }
    m != "" && $1 == "activeDeadlineSeconds:" { print m, $2; m = "" }' "$@" | sort -u
}

# The replay fixture for browser typing: a bundle state of one issue with four documents and a
# file, its window's events, and public.loadtest_replay_ids's artifact rows. In 0-5m after the state's
# 22:55: doc-1 has 3 agent writes (one at a fractional second, one with a +00:00 offset), doc-2 2
# (and 2 by a person and a settlement, which do not count), doc-3 2 (and 3 more after 5m and one
# before 22:55); doc-4 4 but no replay_ids row; file-1 5 but a file; doc-5 5 but not in the state
# (a document the window creates); and comment events on doc-3, which are no document writes.
readonly typing_l1=10000000-0000-4000-8000-000000000001 typing_l2=10000000-0000-4000-8000-000000000002
readonly typing_l3=10000000-0000-4000-8000-000000000003
# typing_event TYPE ACTOR_KIND CREATED_AT ARTIFACT [NAMED DIFF]: one window.jsonl line.
typing_event() {
  jq -nc --arg t "$1" --arg k "$2" --arg at "$3" --arg a "$4" --argjson named "${5:-false}" --argjson diff "${6:-\"@@ -1 +1 @@\"}" \
    '{id: 1, issue_key: "FAKE-1", artifact_id: $a, project: "FAKE", seq: 1, type: $t, actor: {kind: $k, id: "s-1"}, notify: false,
      created_at: $at, payload: {artifact_id: $a, name: "doc", diff: $diff, version: {named: $named, size: 10}}}'
}
# write_typing_bundle DIR IDS: the fixture's state.json and window.jsonl into DIR, its
# replay_ids rows ("<logged>|<local>", as psql -At prints them) into IDS.
write_typing_bundle() {
  local v=artifact.version t
  mkdir -p "$1"
  jq -n '{project: "FAKE", at: "2026-10-26T22:55:00Z", until: "2026-10-26T23:34:00Z", issues: [{key: "FAKE-1", number: 1, exists: true,
    created_at: "2026-10-01T00:00:00Z", artifacts: ([("doc-1", "doc-2", "doc-3", "doc-4") | {id: ., name: ., slug: ., kind: "doc"}]
      + [{id: "file-1", name: "f", slug: "f", kind: "file"}])}]}' >"$1/state.json"
  {
    typing_event "$v" session 2026-10-26T22:55:10Z doc-1
    typing_event "$v" session 2026-10-26T22:55:20.5Z doc-1
    typing_event "$v" session 2026-10-26T22:56:00+00:00 doc-1
    typing_event "$v" session 2026-10-26T22:57:00Z doc-2
    typing_event "$v" user 2026-10-26T22:57:30Z doc-2
    typing_event "$v" user 2026-10-26T22:57:31Z doc-2
    typing_event "$v" session 2026-10-26T22:58:00Z doc-2
    typing_event "$v" session 2026-10-26T22:59:00Z doc-2 true null
    typing_event "$v" session 2026-10-26T22:54:00Z doc-3
    typing_event "$v" session 2026-10-26T22:56:30Z doc-3
    typing_event "$v" session 2026-10-26T22:59:59.999Z doc-3
    for t in 23:01:00 23:02:00 23:03:00; do typing_event "$v" session "2026-10-26T${t}Z" doc-3; done
    for t in 22:55:01 22:55:02 22:55:03; do typing_event comment.created session "2026-10-26T${t}Z" doc-3; done
    for t in 22:56:01 22:56:02 22:56:03 22:56:04; do typing_event "$v" session "2026-10-26T${t}Z" doc-4; done
    for t in 22:57:01 22:57:02 22:57:03 22:57:04 22:57:05; do typing_event "$v" session "2026-10-26T${t}Z" file-1; done
    for t in 22:58:01 22:58:02 22:58:03 22:58:04 22:58:05; do typing_event "$v" session "2026-10-26T${t}Z" doc-5; done
  } >"$1/window.jsonl"
  printf '%s\n' "doc-1|$typing_l1" "doc-2|$typing_l2" "doc-3|$typing_l3" "doc-5|10000000-0000-4000-8000-000000000005" \
    "file-1|10000000-0000-4000-8000-00000000000f" >"$2"
}

# The daemon and sampler can remove their pidfiles before the last process of their sessions
# ends. Wait for the marker, not the pidfiles, before reading either log. A part of
# cluster_test_static_parts makes no kubectl call: start-sites reads the lines of cluster.sh and of
# the files it sources and runs none of them, all-flags runs cluster.sh only as far as its flags are
# read, and seed-fetch reaches the seed's parts through Dispatch alone, in the issue pod.
readonly cluster_test_static_parts=" start-sites all-flags seed-fetch "
part_end_check() {
  local label=$1 mark=$2 fake_dir=$3 check_pid=$BASHPID scan=$3/part-processes count
  part_processes_gone term >/dev/null || true
  wait_for "the remaining processes of part $label to end (PIDs at the last poll)" part_processes_gone wait
  if [ -s "$fake_dir/kubectl-no-ns.log" ]; then
    fail "part $label: kubectl was called without -n $ns: $(head -n 5 "$fake_dir/kubectl-no-ns.log")"
  fi
  if [[ $cluster_test_static_parts == *" $label "* ]]; then
    [ ! -s "$fake_dir/kubectl-count" ] || fail "part $label makes no kubectl call by design, yet kubectl was called"
    pass "part $label: no kubectl call, as a part that reaches none of cluster.sh's kubectl calls"
    return 0
  fi
  [ -s "$fake_dir/kubectl-count" ] || fail "part $label: no kubectl call was recorded"
  count=$(wc -c <"$fake_dir/kubectl-count")
  pass "part $label: every kubectl call of the part ($count of them, the daemons' included) carries -n $ns"
}

# all_gone PID...: none of the pids is a live process any more.
all_gone() {
  local pid
  for pid in "$@"; do
    if kill -0 "$pid" 2>/dev/null; then return 1; fi
  done
}

part_refusals() {
# A browsertype whose -help lists no -person connects with the copy's agent token, which
# Dispatch's document room does not admit: refused after its build and before the lock.
reset_fake
FAKE_BT_NO_PERSON=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype with no -person"
grep -qF -- "has no -person flag" "$tmp/out" || fail "up's refusal of a browsertype without -person does not say so: $(tail -3 "$tmp/out")"
grep -qF -- "67ac05a4" "$tmp/out" || fail "up's refusal of a browsertype without -person names no commit that has the flag: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype without -person"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype without -person"
pass "up refuses a browsertype with no -person before the lock, naming the flag and the commit that has it"

# A browsertype that names its people in a header opens no room of the copy's Dispatch, which takes
# a person from Google sign-in alone: refused the same way, after its build and before the lock.
reset_fake
FAKE_BT_NO_SIGN_IN=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC != 0)) || fail "up accepted a browsertype that signs no person in"
grep -qF -- "signs no person in (its -help names no LOADTEST_SIGN_IN_ISSUER)" "$tmp/out" || fail "up's refusal of a browsertype that signs no person in does not say so: $(tail -3 "$tmp/out")"
no_create || fail "up created something before refusing a browsertype that signs no person in"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a browsertype that signs no person in"
pass "up refuses a browsertype that signs no person in before the lock, naming the environment it reads"

reset_fake
# Own the clock: up reads the heartbeat's age by now(), here the fake clock at clock_start, and the
# heartbeat was written 120 s before clock_start, so the age up reports is exactly 120 s however
# long a loaded machine takes between this write and up's read of the lock -- the window the
# wall-clock form left it (120-159 s) was that read's slack.
write_lock "$other_run" "$(date -u -d "@$((clock_start - 120))" +%Y-%m-%dT%H:%M:%SZ)"
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 2)) || fail "up while the lock exists exited $RC, not 2"
grep -q 'holder pod other-worker-3' "$tmp/out" || fail "up's lock refusal does not name the holder"
grep -qE 'last heartbeat [^ ]+, 120 s ago' "$tmp/out" || fail "up's lock refusal does not give the heartbeat's age"
! grep -q stale "$tmp/out" || fail "up called a 2-minute-old heartbeat stale"
no_create || fail "up created something while the lock existed"
[ -z "$(find "$LOADTEST_CLUSTER_ROOT" -maxdepth 1 -name '.checker.*' 2>/dev/null)" ] || fail "up left the checker's scratch directory after the lock refused it"
pass "up refuses with exit 2 while the lock exists, naming the holder and the heartbeat's age, and removes the checker it built"

}

part_path() {
# ---- (c) the whole path ----------------------------------------------------------------------------

ln -s -- ../jq-stand-in "$bin/jq"
hash -r

reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[ "$(jq -r '.data."holder-pod"' "$fake/lock.json")" = test-worker-0 ] || fail "the lock does not name this pod"
for key in holder-pod holder-uid issue run started heartbeat; do
  [ -n "$(jq -r --arg k "$key" '.data[$k] // empty' "$fake/lock.json")" ] || fail "the lock has no $key"
done
[ "$(stat -c %a "$run_dir/state.json")" = 600 ] || fail "state.json is not mode 600"
pg_password=$(jq -r .secrets.pg_password "$run_dir/state.json")
checker=$(jq -c .stored_order "$run_dir/state.json")

# COPY_SECRETS: the secrets up makes for a copy, which state.json's secrets must each hold.
COPY_SECRETS=(account_token dispatch_token file_store_account listener_token pg_password push_vapid_key
  service_token sign_in_client_secret signing_key stub_broker_token stub_chat_token stub_legion_tokens)

# no_credential_in_args: no kubectl call and no jq call so far carries a credential of the copy
# among its arguments, where every user of this pod can read it (/proc/<pid>/cmdline).
no_credential_in_args() {
  local log name value
  for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
    # A log no call wrote cannot show a credential in a call, so the check would prove nothing.
    [ -s "$log" ] || fail "no call wrote $log, so no_credential_in_args can see no argument in it"
  done
  # Every secret state.json holds, each string of each: the Postgres password stands for the URL
  # that holds it, whose rest is no secret, the account token is Dispatch's identity token and the
  # service token the replay's, both of which loadgen oidc-mint signed, the stand-ins' tokens are
  # their bearers (one for each project of stub-legion), the sign-in client's secret is
  # stub-identity's, the Web Push key is Dispatch's own, and the file store's account stands by the
  # first line of its private key, the rest of that account being no secret.
  while read -r name value; do
    [ -n "$value" ] || fail "$run_dir/state.json has no $name"
    for log in "$fake/kubectl.log" "$fake/jq-argv.log"; do
      ! grep -qF -- "$value" "$log" ||
        fail "a ${log##*/} call carries the copy's $name on its command line: $(grep -m1 -F -- "$value" "$log" | cut -c1-300)"
    done
  done < <(jq -r '.secrets | to_entries[]
    | if .key == "file_store_account" then "\(.key).private_key \(.value.private_key | split("\n")[1])"
      elif (.value | type) == "object" then .key as $k | .value | to_entries[] | "\($k).\(.key) \(.value)"
      else "\(.key) \(.value)" end' "$run_dir/state.json")
  # Each secret up makes is required by name, so a state.json without one fails here and no check
  # below compares against nothing, while a secret a later change adds is read above without
  # breaking this list.
  for name in "${COPY_SECRETS[@]}"; do
    jq -e --arg k "$name" '.secrets | has($k)' "$run_dir/state.json" >/dev/null ||
      fail "$run_dir/state.json does not hold the copy's $name: $(jq -c '.secrets | keys' "$run_dir/state.json")"
  done
}

# up made each of the copy's secrets and wrote them into state.json: no call of up carried one as an
# argument (the logs hold only up's calls here, since reset_fake ran before it).
no_credential_in_args
pass "up writes each of the copy's secrets (${COPY_SECRETS[*]}) into state.json with no kubectl or jq call carrying one, or a string of one, as an argument"
# The run's Web Push key is its own, in production's form, 32 bytes as unpadded base64url, and the
# run's Secret holds it for Dispatch and its migrate Job; production's stays production's.
push_vapid_key=$(jq -r .secrets.push_vapid_key "$run_dir/state.json")
[[ $push_vapid_key =~ ^[A-Za-z0-9_-]{43}$ ]] || fail "state.json holds no Web Push key of 32 bytes as unpadded base64url"
grep -qxF "  DISPATCH_PUSH_VAPID_KEY: $push_vapid_key" "$fake/applied.yaml" || fail "the run's Secret does not hold state.json's Web Push key"
pass "up makes the run's own Web Push key, 32 random bytes as unpadded base64url, and the run's Secret holds it"

# Dispatch's identity at the copy's listener. applied_env NAME: the value of the first env entry
# NAME up applied; configmap_doc KEY: the oidc-issuer ConfigMap's KEY as up applied it.
applied_env() { awk -v n="$1" '$1 == "-" && $2 == "name:" && $3 == n { getline; sub(/^ *value: */, ""); print; exit }' "$fake/applied.yaml"; }
configmap_doc() { sed -n "s/^  $1: '\\(.*\\)'\$/\\1/p" "$fake/applied.yaml" | head -n1; }
issuer=http://oidc-issuer.$ns.svc:8080
! grep -q -- ' get --raw ' "$fake/kubectl.log" || fail "up still reads the cluster's own token issuer, which no pod of the copy can reach: $(grep -m1 -- ' get --raw ' "$fake/kubectl.log")"
[ "$(grep -c '^oidc-mint ' "$fake/loadgen.log")" = 1 ] || fail "up did not run loadgen oidc-mint once: $(grep '^oidc-mint' "$fake/loadgen.log")"
# The token's claims are the listener's settings as up applied them, so the listener admits it as
# Dispatch's principal, and its file is one of the run's own of mode 600.
want="oidc-mint -issuer $(applied_env ENVOY_OIDC_ISSUER) -audience $(applied_env ENVOY_OIDC_AUDIENCE) -lifetime 168h -sub $(applied_env ENVOY_DISPATCH_PRINCIPAL)=$run_dir/tmp/account-token."
mint_line=$(grep '^oidc-mint ' "$fake/loadgen.log")
[[ $mint_line == "$want"??????" -sub system:serviceaccount:$ns:loadgen-replay=$run_dir/tmp/service-token."?????? ]] ||
  fail "oidc-mint did not mint Dispatch and replay service subjects together: $mint_line"
[[ $(jq -r .secrets.service_token "$run_dir/state.json") == *.*.* ]] || fail "up kept no replay service token"
[ "$(applied_env DISPATCH_OIDC_ISSUER)" = "$issuer" ] && [ "$(applied_env DISPATCH_OIDC_AUDIENCE)" = envoy-listener-loadtest ] ||
  fail "Dispatch does not verify the copy's service issuer and audience"
[ "$(applied_env ENVOY_OIDC_ISSUER)" = "$issuer" ] && [ "$(applied_env ENVOY_DISPATCH_PRINCIPAL)" = "system:serviceaccount:$ns:default" ] ||
  fail "the listener does not verify against the copy's own issuer $issuer for system:serviceaccount:$ns:default"
jq -e --arg i "$issuer" '.oidc_issuer == $i and .oidc_key == {kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the copy's issuer and the minted key: $(jq -c '{oidc_issuer, oidc_key}' "$run_dir/state.json")"
[ "$(jq -r .secrets.account_token "$run_dir/state.json")" = fake-jose-header.fake-mint-claims.fake-mint-signature ] ||
  fail "state.json does not keep the minted token as secrets.account_token"
[ -z "$(find "$run_dir/tmp" -name 'account-token.*')" ] || fail "up left the file loadgen oidc-mint wrote Dispatch's token to in $run_dir/tmp"
# The issuer serves the minted key under the copy's own issuer, on the Service the issuer's URL names.
jq -e --arg i "$issuer" '. == {issuer: $i, jwks_uri: ($i + "/jwks"), response_types_supported: ["id_token"], subject_types_supported: ["public"], id_token_signing_alg_values_supported: ["ES256"]}' \
  <<<"$(configmap_doc openid-configuration)" >/dev/null || fail "the issuer's discovery document does not name $issuer: $(configmap_doc openid-configuration)"
jq -e '.keys == [{kty: "EC", crv: "P-256", alg: "ES256", use: "sig", kid: ("K" * 43), x: ("X" * 43), y: ("Y" * 43)}]' <<<"$(configmap_doc jwks)" >/dev/null ||
  fail "the issuer's key set is not the minted key: $(configmap_doc jwks)"
awk '/^kind: Service$/ { s = 1 } s && /^  name: oidc-issuer$/ { n = 1 } n && /port: 8080$/ { found = 1 } /^---$/ { s = n = 0 } END { exit !found }' "$fake/applied.yaml" ||
  fail "no Service oidc-issuer on port 8080, the one $issuer names"
# Dispatch's token is the minted one, from the run's Secret; no kubelet projection of the cluster's.
grep -qxF '  ENVOY_ACCOUNT_TOKEN: fake-jose-header.fake-mint-claims.fake-mint-signature' "$fake/applied.yaml" ||
  fail "the run's Secret does not hold the minted token as ENVOY_ACCOUNT_TOKEN"
! grep -q serviceAccountToken "$fake/applied.yaml" || fail "a manifest still projects the cluster's ServiceAccount token, whose issuer no pod of the copy can reach"
grep -A5 -- '- name: envoy-listener-token$' "$fake/applied.yaml" | tr -d ' \n' | grep -qF -- '-name:envoy-listener-tokensecret:secretName:dispatch-credentialsitems:-key:ENVOY_ACCOUNT_TOKENpath:token' ||
  fail "Dispatch's envoy-listener-token volume is not the run's Secret's ENVOY_ACCOUNT_TOKEN as file token"
# The issuer before the listener, which reads it when it starts; the check once Dispatch is up.
issuer_at=$(grep -n -m1 '^# oidc-issuer.yaml:' "$fake/applied.yaml" | cut -d: -f1)
listener_at=$(grep -n -m1 '^# listener.yaml:' "$fake/applied.yaml" | cut -d: -f1)
[ -n "$issuer_at" ] && [ -n "$listener_at" ] && ((issuer_at < listener_at)) || fail "up did not apply manifests/oidc-issuer.yaml before manifests/listener.yaml"
rollout_at=$(grep -n -m1 -- 'rollout status deployment/oidc-issuer' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 -- 'scale deployment listener --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
probe_at=$(grep -n -m1 -- 'printf "Authorization: Bearer' "$fake/kubectl.log" | cut -d: -f1)
dispatch_at=$(grep -n -m1 -- 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
[ -n "$rollout_at" ] && [ -n "$scale_at" ] && ((rollout_at < scale_at)) || fail "up did not wait for the issuer's rollout before it scaled the listener"
[ -n "$probe_at" ] && [ -n "$dispatch_at" ] && ((dispatch_at < probe_at)) || fail "up did not check Dispatch's identity once Dispatch was up"
[ "$(cat "$fake/identity-probes")" = envoy-dispatch ] || fail "up did not check Dispatch's identity once, from Dispatch's container: $(cat "$fake/identity-probes" 2>/dev/null)"
grep -qF "the listener takes a send's role mark from Dispatch's token: system:serviceaccount:$ns:default, issued by $issuer" "$tmp/out" ||
  fail "up did not say the listener takes the role mark from Dispatch's token"
pass "up mints the copy's own token issuer, serves its key inside the namespace before the listener starts, gives Dispatch the minted token for the listener's issuer, principal and audience, and checks the listener takes the role mark from it"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
[ -f "$run_dir/seed.json" ] || fail "seed kept no seed.json in the run directory"
# seed.meta.json's counts are stack.sh's (common.sh SEED_COUNTS_SQL), the reference documents'
# among them, so a seed with loadgen seed-refs is told from one without. The fake kubectl answers
# every count only for exactly that query, so counts that are missing here are counts the seed
# did not ask Postgres for.
for k in artifact_versions ref_targets ref_target_versions ref_sources artifact_refs; do
  jq -e --arg k "$k" '.counts | has($k)' "$run_dir/seed.meta.json" >/dev/null ||
    fail "seed.meta.json's counts lack $k, which common.sh's SEED_COUNTS_SQL counts: $(jq -c .counts "$run_dir/seed.meta.json" 2>/dev/null)"
done
# Each of the seed's loadgen jobs is given the -…-file forms of its credentials, naming files the
# runner wrote for that job alone, and no kubectl call carries a credential.
for job in seed seed-refs seed-finish; do
  start=$(grep "^$job /work/loadgen " "$fake/runner-starts") || fail "the seed started no loadgen $job in the runner"
  wants=("-pg-file /work/secrets/$job\.[0-9a-f]+/pg-url ")
  [ "$job" = seed-finish ] ||
    wants+=("-token-file /work/secrets/$job\.[0-9a-f]+/dispatch-token " "-listener-token-file /work/secrets/$job\.[0-9a-f]+/listener-token ")
  for want in "${wants[@]}"; do
    [[ "$start " =~ \ $want ]] || fail "loadgen $job is not given '$want': $start"
  done
  for gone in "-token " "-listener-token " "-pg "; do
    [[ "$start " != *" $gone"* ]] || fail "loadgen $job is still given ${gone% } as a value: $start"
  done
  job_credentials "$job"
done
no_credential_in_args
pass "seed's loadgen jobs read the copy's credentials from files of mode 600 the runner writes for each job alone and removes when it ends, and no kubectl call carries one"

run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC"
for f in reset.json copy-meta.json meta.json summary.json postgres-settings.txt containers-before.tsv containers-after.tsv pg-stats-before.json pg-stats-after.json; do
  [ -f "$run_dir/steps/smoke/$f" ] || fail "the step directory has no $f"
done
[ ! -f "$run_dir/steps/smoke/step-failed.json" ] || fail "a step with no restart was marked failed"
# heap.txt comes back by its own compressed stream (one tar of a 1 GB heap.txt once ended early),
# byte for byte, and the step's other files by the first.
cmp -s "$fake/stepdir/heap.txt" "$run_dir/steps/smoke/heap.txt" || fail "heap.txt did not come back from the runner"
grep -q -- 'gzip -1 -c /work/steps/smoke/heap.txt' "$fake/kubectl.log" || fail "heap.txt did not come back by its own stream"
start=$(grep '^step-smoke ' "$fake/runner-starts") || fail "the step started no loadgen run in the runner"
for want in "run -allow-foreign" "-events 4 " "-sessions 400 " "-requests 60 " "-duration 1m " "-warmup 30s " "-grace 20s " \
  "-rng-seed 1 " "-copy-meta /work/meta/smoke.json" "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/step-smoke\.[0-9a-f]+)/dispatch-token\  ]] || fail "the step's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "the step's loadgen run lacks '$want': $start"
done
job_credentials step-smoke
no_credential_in_args
jq -e '.namespace == "'"$ns"'" and .postgres.version != "" and .postgres.settings_sha256 != "" and .node_cpu_model.dispatch == "Fake CPU @ 2.00GHz" and (.pods | length) == 8' \
  "$run_dir/steps/smoke/copy-meta.json" >/dev/null || fail "copy-meta.json lacks a field: $(cat "$run_dir/steps/smoke/copy-meta.json")"
# The phase and the reads-only flag, which loadgen curves reads to place the step in the curves.
jq -e '.phase == "steps" and .reads_only == false' "$run_dir/steps/smoke/copy-meta.json" >/dev/null ||
  fail "copy-meta.json does not record the step's phase and reads_only: $(cat "$run_dir/steps/smoke/copy-meta.json")"
jq -e '.bgwriter.buffers_clean == 0' "$run_dir/steps/smoke/pg-stats-after.json" >/dev/null ||
  fail "pg-stats-after.json does not hold pg_stat_bgwriter: $(cat "$run_dir/steps/smoke/pg-stats-after.json")"
# The stored-order check after the step: --since the window start, DATABASE_URL set from standard
# input, the password on no command line and in no recorded file, and a clean run's counts.
grep -qx -- "args stored-order --since 2026-10-28T10:00:00Z" "$fake/stored-order.log" ||
  fail "envoy-dispatch was not run as stored-order --since the window start: $(cat "$fake/stored-order.log" 2>/dev/null)"
grep -qxF -- "DATABASE_URL postgres://dispatch:$pg_password@postgres.$ns.svc:5432/dispatch?sslmode=disable" "$fake/stored-order.log" ||
  fail "stored-order ran without the copy's DATABASE_URL"
so_call=$(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log") || fail "no kubectl call ran stored-order in the runner"
[[ $so_call == "-n $ns exec -i $runner_pod -c runner -- sh -c "*" sh 7200 2026-10-28T10:00:00Z" ]] ||
  fail "stored-order's kubectl call is not an exec -i in the runner bounded at 7200 s since the window start, over every document: $so_call"
[ ! -e "$run_dir/steps/smoke/stored-order-typed.json" ] || fail "a step that did not type ran the typed stored-order call"
! grep -qF -- "$pg_password" <<<"$so_call" || fail "stored-order's kubectl call carries the Postgres password"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$run_dir/steps/smoke/stored-order.txt" ||
  fail "stored-order.txt does not hold the command's output: $(cat "$run_dir/steps/smoke/stored-order.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null, evidence: []}' \
  "$run_dir/steps/smoke/stored-order.json" >/dev/null || fail "a clean run's stored-order.json is wrong: $(cat "$run_dir/steps/smoke/stored-order.json" 2>/dev/null)"
grep -qF "step smoke: stored-order (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2 mismatched=0 refused=0 failed=0" "$tmp/out" ||
  fail "step smoke did not print the stored-order counts"
# A clean run exports no evidence.
! grep -qF -- '\copy' "$fake/kubectl.log" || fail "a clean stored-order run exported evidence: $(grep -F -- '\copy' "$fake/kubectl.log")"
[ ! -e "$run_dir/steps/smoke/stored-order-evidence" ] || fail "a clean stored-order run wrote stored-order-evidence/"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare exited $RC"
FAKE_STORED_ORDER=nosummary run_cluster replay --namespace "$ns" r16
((RC == 0)) || fail "replay r16 exited $RC"
jq -e --argjson k "$checker" '. == $k + {exit: 1, since: "2026-10-28T10:00:00Z", documents: null, clean: null, mismatched: null, refused: null, failed: null, unchecked: null, evidence: []}' \
  "$run_dir/steps/r16/stored-order.json" >/dev/null || fail "a stored-order run with no summary line does not record null counts: $(cat "$run_dir/steps/r16/stored-order.json" 2>/dev/null)"
grep -qF 'stored-order: open database: failed to connect' "$run_dir/steps/r16/stored-order.txt" || fail "stored-order.txt does not hold the command's standard error"
[ "$(grep -c -- "^-n $ns cp $run_dir/envoy-dispatch $runner_pod:/work/envoy-dispatch " "$fake/kubectl.log")" = 1 ] ||
  fail "envoy-dispatch was copied into the runner again although the runner held it since up"
! grep -rlF -- "$pg_password" "$run_dir"/steps/*/stored-order.txt "$run_dir"/steps/*/stored-order.json || fail "a stored-order file holds the Postgres password"
start=$(grep '^replay-r16 ' "$fake/runner-starts") || fail "replay r16 started no loadgen run in the runner"
for want in "env LOADTEST_ROOT=/work/root LOADTEST_GOMAXPROCS=16 /work/loadgen run -allow-foreign -source replay " \
  "-events 0 -requests 0 -replay-inputs /work/bundle -replay-rate 1 -replay-from 0 -replay-to 39m -rng-seed 1 -warmup 30s " \
  "-copy-meta /work/meta/r16.json" "-pprof http://dispatch-pprof.$ns.svc:6061" "-metrics http://dispatch.$ns.svc:8766" \
  "-nats-server-name nats-0"; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
[[ $start =~ \ -token-file\ (/work/secrets/replay-r16\.[0-9a-f]+)/dispatch-token\  ]] || fail "replay r16's loadgen run has no -token-file of a directory of its own: $start"
for want in "-listener-token-file ${BASH_REMATCH[1]}/listener-token " "-pg-file ${BASH_REMATCH[1]}/pg-url "; do
  [[ $start == *"$want"* ]] || fail "replay r16's loadgen run lacks '$want': $start"
done
# The replay and the checksums replay-prepare and its reset read (replay_checksum) take the copy's
# credentials as the seed and the step do, and still no kubectl call carries one.
job_credentials replay-r16
job_credentials replay-checksum
grep -qE -- "sh /work/secrets/replay-checksum\.[0-9a-f]+ /work/loadgen replay-checksum -allow-foreign -url http://dispatch\.$ns\.svc:8766 -token-file /work/secrets/replay-checksum\.[0-9a-f]+/dispatch-token " "$fake/kubectl.log" ||
  fail "no loadgen replay-checksum was given its credentials' files: $(grep -F 'replay-checksum' "$fake/kubectl.log" | tail -n1)"
no_credential_in_args
pass "replay and replay-checksum read the copy's credentials from files the runner writes for each and removes when it ends, and no kubectl or jq call of up, seed, step, replay-prepare or replay carries one"

run_cluster collect --namespace "$ns" --upload-issue TEST-1
((RC == 0)) || fail "collect exited $RC"
! grep -qF -- "$pg_password" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md holds the Postgres password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC"
}
part_typing() {

# ---- (c) browser typing ----------------------------------------------------------------------------

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-typing
write_typing_bundle "$fake/bundle-fixture" "$fake/replay-ids"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --browsertype-commit "$commit_bt"
((RC == 0)) || fail "up --browsertype-commit exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
assert_dispatch_checker "the typing run's state.json"
jq -e --arg c "$commit_bt" --arg s "$(sha256sum <"$run_dir/browsertype" | cut -d' ' -f1)" '.browsertype == {commit: $c, sha256: $s}' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not record the browsertype commit and binary's sha256: $(jq -c .browsertype "$run_dir/state.json")"
grep -qx -- "-C $(cd -- "$here/../../../.." && pwd) archive $commit_bt packages/envoy" "$fake/git.log" ||
  fail "up did not git archive packages/envoy of $commit_bt: $(cat "$fake/git.log")"
# Built in up's scratch directory before the lock, then moved to $run_dir/browsertype.
grep -qxE -- "GOWORK=off CGO_ENABLED=0 go build -buildvcs=false -o $LOADTEST_CLUSTER_ROOT/\.checker\.[^/]+/browsertype \./loadtest/browsertype" "$fake/go-browsertype.log" ||
  fail "up did not build a static browsertype with build_at_commit before the lock: $(cat "$fake/go-browsertype.log" 2>/dev/null)"
[ -x "$run_dir/browsertype" ] || fail "up did not move browsertype into $run_dir"
{ [ -s "$fake/go-dispatch.log" ] && [ -x "$run_dir/envoy-dispatch" ]; } || fail "up --browsertype-commit did not build the stored-order checker too"
[ -z "$(find "$run_dir" -maxdepth 1 -name '.build-src.*')" ] || fail "up left a build's scratch source in the run directory"
[ "$(grep -c -- "^-n $ns cp $run_dir/browsertype $runner_pod:/work/browsertype " "$fake/kubectl.log")" = 1 ] || fail "up did not copy browsertype into the runner"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
# Five issues, out of key order; the step's sessions (400) cover them all.
jq -n '{projects: ["LGA"], issues: [3, 1, 5, 2, 4 | {key: "LGA-\(.)", project: "LGA", artifact_id: "20000000-0000-4000-8000-00000000000\(.)"}]}' >"$run_dir/seed.json"
for c in "--typing-rate 0|--typing-rate '0' is not a number" "--typing-peers x|--typing-peers 'x' is not a whole number" \
  "--typing-docs 0|--typing-docs '0' is not a whole number"; do
  read -ra words <<<"${c%%|*}"
  run_cluster step --namespace "$ns" bad 1 --typing "${words[@]}"
  { ((RC != 0)) && grep -qF -- "${c#*|}" "$tmp/out"; } || fail "step accepted --typing ${c%%|*}"
  [ ! -e "$run_dir/steps/bad" ] || fail "step --typing ${c%%|*} made its step directory"
done

# The step's documents: the 3 that loadgen plan-docs, over the step's own flags, says its
# in-window edits and uploads plan the most versions for (the fake plan-docs reads
# FAKE_PLAN_VERSIONS in the seed's order: LGA-3 40, LGA-1 12, LGA-5 7, LGA-2 30, LGA-4 60).
FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing 10 --duration 1m --typing --typing-docs 3 --typing-peers 3 --typing-rate 2.5
((RC == 0)) || fail "step --typing exited $RC"
tdir=$run_dir/steps/10x-typing
want_docs=$(printf '20000000-0000-4000-8000-00000000000%s\n' 4 3 2)
grep -qxF -- "plan-docs -json -seed $run_dir/seed.json -sessions 400 -top 3 -events 40 -warmup 30s -duration 1m -rng-seed 1" "$fake/loadgen.log" ||
  fail "the step did not choose its typing documents with loadgen plan-docs over its own flags: $(grep '^plan-docs' "$fake/loadgen.log")"
[ "$(cat "$fake/runner/work/typing/10x-typing.docs")" = "$want_docs" ] ||
  fail "the step's typing documents are not the 3 plan-docs plans the most versions for: $(cat "$fake/runner/work/typing/10x-typing.docs" 2>/dev/null)"
! grep -q 'WARNING: step 10x-typing:' "$tmp/out" ||
  fail "a step whose 3rd typed document has 30 planned versions warned: $(grep 'WARNING: step 10x-typing:' "$tmp/out")"
grep -qxF -- "typing-10x-typing /work/browsertype -url http://dispatch.$ns.svc:8766 -identity-header X-Dispatch-User -person browsertype -artifacts-file /work/typing/10x-typing.docs -peers 3 -rate 2.5 -duration 8810s -seed 1 -protect Revision token" \
  "$fake/runner-starts" || fail "browsertype did not start with the step's flags: $(grep '^typing-' "$fake/runner-starts")"
# Its peers are people, not the copy's agent: the start line names -person and neither of the
# agent token's flags.
bt_start=$(grep -F 'typing-10x-typing /work/browsertype ' "$fake/runner-starts")
{ [[ $bt_start != *-token-file* ]] && [[ $bt_start != *-session* ]]; } ||
  fail "browsertype still starts with the agent token's flags: $bt_start"
[[ $bt_start == *" -person browsertype "* ]] || fail "browsertype's start line names no -person: $bt_start"
# No call of the typing path writes a credential of the copy into the runner.
# shellcheck disable=SC2016 # the runner script an older cluster.sh wrote the token with
! grep -qF 'cat >"$1/token"' "$fake/kubectl.log" ||
  fail "a kubectl call of the typing path wrote a token into the runner: $(grep -F 'cat >"$1/token"' "$fake/kubectl.log" | tail -n1)"
[ ! -e "$fake/runner/work/typing/token" ] ||
  fail "the typing path left a token in the runner: $(cat "$fake/runner/work/typing/token")"
# (browsertype's calls are those naming it, its job or its runner directory.) The step's own
# loadgen run reads the copy's credentials from the runner, which shows the record below can hold
# a job's; browser typing reads none (runner_start without -c).
grep -E 'browsertype|/work/typing|sh typing-' "$fake/kubectl.log" >"$tmp/typing-calls" || fail "kubectl.log holds no browsertype call"
! grep -qF -- "$dispatch_token" "$tmp/typing-calls" || fail "a browsertype kubectl call carries the agent token on its command line"
job_credentials step-10x-typing
! grep -q '^typing-' "$fake/runner-credentials" ||
  fail "a browsertype job was given the copy's credentials: $(grep '^typing-' "$fake/runner-credentials")"
! grep -rqF -- "$dispatch_token" "$tdir" || fail "a file under the step directory holds the agent token: $(grep -rlF -- "$dispatch_token" "$tdir")"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "step --typing printed the agent token"
# The order in kubectl.log: the document list copied in, browsertype's start, loadgen's start
# (its warm-up, then its window), the two stored-order commands, then browsertype's SIGTERM.
docs_at=$(line_of "$runner_pod:/work/typing/10x-typing.docs") bt_at=$(line_of 'sh typing-10x-typing /work/browsertype ') lg_at=$(line_of ' sh step-10x-typing ')
so_at=$(line_of '/work/envoy-dispatch stored-order' last) kill_at=$(line_of 'kill -TERM' last)
grep -n -- 'kill -TERM' "$fake/kubectl.log" | tail -n1 | grep -qF 'sh typing-10x-typing' || fail "the SIGTERM did not go to typing-10x-typing"
((docs_at < bt_at && bt_at < lg_at && lg_at < so_at && so_at < kill_at)) ||
  fail "the order is not the document list, browsertype, loadgen, stored-order, SIGTERM (kubectl.log lines $docs_at, $bt_at, $lg_at, $so_at, $kill_at)"
# The typed documents first, one --artifact each, then the run over every document, both since the
# window start and both within the 7200 s bound.
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log")
[ "${#so_calls[@]}" = 2 ] ||
  fail "a typing step ran ${#so_calls[@]} stored-order commands, not the typed documents' and then every document's: $(printf '%s\n' "${so_calls[@]}")"
mapfile -t want_docs_a <<<"$want_docs"
typed_args=$(printf -- ' --artifact %s' "${want_docs_a[@]}")
[[ ${so_calls[0]} == *" sh 7200 2026-10-28T10:00:00Z$typed_args" ]] ||
  fail "the first stored-order call is not the typed documents' within the bound: ${so_calls[0]}"
{ [[ ${so_calls[1]} =~ \ sh\ ([0-9]+)\ 2026-10-28T10:00:00Z$ ]] && ((BASH_REMATCH[1] > 0 && BASH_REMATCH[1] <= 7200)); } ||
  fail "the second stored-order call is not the run over every document within what is left of the bound: ${so_calls[1]}"
grep -qx 'stored-order: documents=2 clean=2 mismatched=0 refused=0 failed=0' "$tdir/stored-order-typed.txt" ||
  fail "stored-order-typed.txt does not hold the typed call's output: $(cat "$tdir/stored-order-typed.txt" 2>/dev/null)"
jq -e --argjson k "$checker" '. == $k + {exit: 0, since: "2026-10-28T10:00:00Z", documents: 2, clean: 2, mismatched: 0, refused: 0, failed: 0, unchecked: null}' \
  "$tdir/stored-order-typed.json" >/dev/null || fail "the typed call's stored-order-typed.json is wrong: $(cat "$tdir/stored-order-typed.json" 2>/dev/null)"
grep -qF 'step 10x-typing: stored-order over the 3 typed documents (envoy-dispatch of dispatch commit aaaaaaaaaaaa, renderer_matches true) since 2026-10-28T10:00:00Z: exit 0, documents=2 clean=2' "$tmp/out" ||
  fail "the typed stored-order call printed no line of its own"
grep -qx 'artifact=a peer=1 sent=38 skipped=0 errors=0 error=""' "$tdir/browsertype.txt" || fail "browsertype.txt does not hold browsertype's output"
jq -e --arg c "$commit_bt" --argjson d "$(jq -Rn '[inputs]' <<<"$want_docs")" \
  --argjson p "$(jq -nc --args '{($ARGS.positional[0]): 60, ($ARGS.positional[1]): 40, ($ARGS.positional[2]): 30}' "${want_docs_a[@]}")" \
  '. == {commit: $c, docs: $d, planned_versions: $p, peers: 3, rate: 2.5, exit: 0, sent: 78, skipped: 1, errors: 0}' "$tdir/browsertype.json" >/dev/null ||
  fail "browsertype.json is wrong: $(cat "$tdir/browsertype.json")"
grep -qF 'step 10x-typing: browsertype exit 0: sent=78 skipped=1 errors=0' "$tmp/out" || fail "step --typing did not print browsertype's sums"
[ ! -f "$tdir/step-failed.json" ] || fail "a typing step was marked failed: $(cat "$tdir/step-failed.json")"

# --typing-docs 20 over a seed of 5 documents: one warning line, since the 20th has no planned
# version and INFRA-707's acceptance 2 needs 10 of every typed document.
FAKE_TYPING_RC=1 FAKE_PLAN_VERSIONS='40 12 7 30 60' run_cluster step --namespace "$ns" 10x-typing-err 10 --duration 1m --typing
((RC == 0)) || fail "step --typing with a peer error exited $RC"
grep -qF 'WARNING: step 10x-typing-err: typed document number 20 has 0 planned versions, under the 10 versions INFRA-707'"'"'s acceptance 2 needs of every typed document (loadgen plan-docs named 5 documents of --typing-docs 20); the step runs on' "$tmp/out" ||
  fail "a step whose 20th typed document has no planned version did not warn: $(grep WARNING "$tmp/out")"
grep -q '^typing-10x-typing-err .* -peers 2 -rate 5 ' "$fake/runner-starts" || fail "step --typing's defaults are not 2 peers at 5 keystrokes/s"
jq -e '.exit == 1 and .errors == 1 and .sent == 78 and (.docs | length) == 5 and (.planned_versions | length) == 5
  and .planned_versions["20000000-0000-4000-8000-000000000005"] == 7' "$run_dir/steps/10x-typing-err/browsertype.json" >/dev/null ||
  fail "browsertype.json with a peer error is wrong: $(cat "$run_dir/steps/10x-typing-err/browsertype.json")"

FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare for the typing replay exited $RC"
run_cluster replay --namespace "$ns" r16-typing --to 5m --typing --typing-docs 2
((RC == 0)) || fail "replay --typing exited $RC"
grep -qF -- "-d dispatch -v ON_ERROR_STOP=1 -At -c select logged_id, local_id from public.loadtest_replay_ids where kind = 'artifact'" "$fake/kubectl.log" ||
  fail "replay --typing did not read public.loadtest_replay_ids from database dispatch"
jq -e --arg a "$typing_l1" --arg b "$typing_l2" '.docs == [$a, $b] and .exit == 0 and .planned_versions == null' "$run_dir/steps/r16-typing/browsertype.json" >/dev/null ||
  fail "replay --typing did not type into the 2 documents the window writes most, with no planned versions: $(cat "$run_dir/steps/r16-typing/browsertype.json")"
mapfile -t so_calls < <(grep -F '/work/envoy-dispatch stored-order' "$fake/kubectl.log" | tail -n2)
[[ ${so_calls[0]} == *" --artifact $typing_l1 --artifact $typing_l2" && ${so_calls[1]} != *--artifact* ]] ||
  fail "replay --typing did not run the typed documents' stored-order call first: $(printf '%s\n' "${so_calls[@]}")"
bt_at=$(line_of 'sh typing-r16-typing /work/browsertype ') lg_at=$(line_of ' sh replay-r16-typing ') kill_at=$(line_of 'kill -TERM' last)
so_at=$(line_of '/work/envoy-dispatch stored-order' last)
((bt_at < lg_at && lg_at < so_at && so_at < kill_at)) || fail "replay --typing's order is not browsertype, loadgen, stored-order, SIGTERM"

run_cluster step --namespace "$ns" plain 1 --duration 1m
((RC == 0)) || fail "step plain exited $RC"
{ [ ! -e "$run_dir/steps/plain/browsertype.json" ] && ! grep -q '^typing-plain ' "$fake/runner-starts"; } || fail "a step without --typing ran browsertype"
run_cluster collect --namespace "$ns"
((RC == 0)) || fail "collect of the typing run exited $RC"
grep -qF "built from commit $commit_bt" "$run_dir/STORED-ORDER.md" || fail "STORED-ORDER.md does not name the browsertype commit"
sed -n '/^| --- /,$p' "$run_dir/STORED-ORDER.md" | tail -n +2 | awk -F' [|] ' '{ print $1 " " $(NF - 6) " " $NF }' >"$tmp/typing-column"
printf '%s\n' '| 10x-typing 2 78 |' '| 10x-typing-err 2 78 |' '| r16-typing 2 78 |' '| plain none none |' | diff -u - "$tmp/typing-column" >&2 ||
  fail "STORED-ORDER.md's typed documents and typing columns are not each step's typed count and sent updates, or none"
[ "$(logged_steps 'curves -out')" = plain ] || fail "collect's curves took a typing step: '$(logged_steps 'curves -out')'"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the typing run exited $RC"
pass "up --browsertype-commit builds browsertype; step and replay --typing start it before loadgen as people (-identity-header, -person, no token anywhere), type into the documents their own writes plan the most versions for, stop it after the stored-order commands, and record browsertype.txt and browsertype.json; a peer error is no step failure; collect's STORED-ORDER.md has the typed and typing columns and its curves leave typing steps out"
}

part_open_docs() {

# ---- (jj) the open-documents drive -------------------------------------------------------------------

local mix run job dispatch_token mark odir create_line delete_line copy_at start want
mix=$here/../open-docs-2026-11-30.json
# The drive's waits poll every 10 s (1 s after SIGTERM); the fake sleep makes each poll's nap fast.
export FAKE_FAST_SLEEP="1 10"
# job_doc: the last Job (manifests/drive.yaml) the fake kubectl created.
job_doc() { awk '/^# drive\.yaml:/ { doc = ""; on = 1 } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml"; }
# job_at WHAT: the kubectl.log line of the drive Job's last create or delete (drive-job.log).
job_at() { awk -v w="$1" '$1 == w { v = $2 } END { print v }' "$fake/drive-job.log" 2>/dev/null; }
# od_line MARK PATTERN: the line number in kubectl.log of PATTERN's last match after line MARK.
od_line() {
  local n
  n=$(awk -v m="$1" -v p="$2" 'NR > m && index($0, p) { n = NR } END { if (n) print n }' "$fake/kubectl.log")
  [ -n "$n" ] || fail "kubectl.log has no '$2' after line $1"
  printf '%s\n' "$n"
}
# no_drive_secrets: the drive's pod holds no token directory any more.
# shellcheck disable=SC2329 # wait_for calls it by name
no_drive_secrets() { ! compgen -G "$fake/drive/work/secrets/drive.*" >/dev/null; }

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-open-docs
OMP_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-memory 21Gi
((RC == 0)) || fail "up --dispatch-memory 21Gi exited $RC"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

# manifests/drive.yaml renders from the run's state.json and a deadline: a batch/v1 Job of the
# run's labels on itself and its pod, the runner's image, no retry, the deadline in
# activeDeadlineSeconds and in its container's sleep, 4 CPU / 8Gi request = limit, /work an
# emptyDir, no service account token and no service links; a deadline of another shape is refused.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  mapfile -t values < <(manifest_values)
  job=$(render_manifest "$here/manifests/drive.yaml" "${values[@]}" DRIVE_DEADLINE=5400) || fail "drive.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$job" || fail "drive.yaml keeps a placeholder once rendered: $job"
  for want in 'apiVersion: batch/v1' 'kind: Job' '  name: drive' "  namespace: $ns" '  backoffLimit: 0' '  activeDeadlineSeconds: 5400' \
    '      restartPolicy: Never' '      automountServiceAccountToken: false' '      enableServiceLinks: false' \
    "          image: $(state .images.runner)" '          command: [sleep, "5400"]' '              mountPath: /work' '          emptyDir:'; do
    grep -qxF -- "$want" <<<"$job" || fail "drive.yaml renders no line '$want': $job"
  done
  for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
    "theorem.dev/omp-session: \"$session_id\""; do
    [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "drive.yaml does not label both the Job and its pod with '$want': $job"
  done
  { [ "$(grep -cxF '              cpu: "4"' <<<"$job")" = 2 ] && [ "$(grep -cxF '              memory: 8Gi' <<<"$job")" = 2 ] &&
    [ "$(grep -cxF '              ephemeral-storage: 5Gi' <<<"$job")" = 2 ]; } ||
    fail "drive.yaml's container does not request and limit 4 CPU, 8Gi and 5Gi of ephemeral storage: $job"
  for bad in 0 9x; do
    refusal=$( (render_manifest "$here/manifests/drive.yaml" "${values[@]}" "DRIVE_DEADLINE=$bad") 2>&1) &&
      fail "drive.yaml rendered a deadline of '$bad'"
    [[ $refusal == *"DRIVE_DEADLINE value '$bad' is not a valid drive_deadline"* ]] ||
      fail "the refusal of a deadline of '$bad' does not name it: $refusal"
  done
)
pass "drive.yaml renders a batch/v1 Job of the run's labels on the Job and its pod, the runner's image, backoffLimit 0, the deadline as activeDeadlineSeconds and its container's sleep, 4 CPU / 8Gi request = limit and /work an emptyDir; a deadline of another shape is refused"

run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC"
dispatch_token=$(jq -r .secrets.dispatch_token "$run_dir/state.json")

# open-docs: the drive's Job, the token, the drive's flags, the copy back before the delete.
mark=$(wc -l <"$fake/kubectl.log")
odir=$run_dir/steps/od-pass
FAKE_DRIVE_SAMPLED=$odir/drive-cgroup.jsonl run_cluster open-docs --namespace "$ns" od-pass --multiple 2 --warmup 1m --duration 2m --updates-per-minute 0.5
((RC == 0)) || fail "open-docs od-pass exited $RC"
[ ! -e "$odir/step-failed.json" ] || fail "a drive that ended on its own left a step failure: $(cat "$odir/step-failed.json")"
job=$(job_doc)
for want in 'kind: Job' '  activeDeadlineSeconds: 1980' '          command: [sleep, "1980"]'; do
  grep -qxF -- "$want" <<<"$job" || fail "open-docs created no Job of the drive's deadline (1m + 2m + 30 min) with '$want': $job"
done
for want in 'app.kubernetes.io/part-of: dispatch-loadtest' "dispatch-loadtest/run: $run" 'dispatch-loadtest/role: drive' \
  "theorem.dev/omp-session: \"$session_id\""; do
  [ "$(grep -cF -- "$want" <<<"$job")" = 2 ] || fail "the drive's Job and its pod do not both carry '$want': $job"
done
create_line=$(job_at create) delete_line=$(job_at delete)
((mark < create_line && create_line < delete_line)) || fail "open-docs did not create the drive's Job and then delete it (kubectl.log lines $create_line, $delete_line)"
grep -qxF -- "-n $ns cp $run_dir/loadgen drive-x7k2p:/work/loadgen -c drive" "$fake/kubectl.log" ||
  fail "open-docs did not copy the run's loadgen into the drive's pod"
cmp -s -- "$mix" "$fake/drive/work/open-docs-2026-11-30.json" || fail "open-docs did not copy the reading file into the drive's pod"
start=$(awk -v m="$mark" 'NR > m && index($0, " exec -i drive-x7k2p -c drive -- sh -c ") && index($0, "/work/loadgen open-docs ")' "$fake/kubectl.log" | tail -n1)
want=" sh (/work/secrets/drive\\.[0-9a-f]{16}) /work/loadgen open-docs -url http://dispatch\\.$ns\\.svc:8766 -multiple 2 -mix /work/open-docs-2026-11-30\\.json -project LGD -token-file (/work/secrets/drive\\.[0-9a-f]{16})/dispatch-token -warmup 1m -duration 2m -updates-per-minute 0\\.5 -out /work/out$"
{ [[ $start =~ $want ]] && [ "${BASH_REMATCH[1]}" = "${BASH_REMATCH[2]}" ]; } ||
  fail "open-docs did not start loadgen open-docs in the drive's pod, on an exec given its standard input, with the drive's flags and its token's file in the directory that start claims: $start"
grep -qxF -- "600 700 $dispatch_token" "$fake/drive-credentials" ||
  fail "the drive did not read the copy's Dispatch agent token from a file of mode 600 in a directory of mode 700: $(cat "$fake/drive-credentials" 2>/dev/null)"
! grep -qF -- "$dispatch_token" "$fake/kubectl.log" || fail "a kubectl call carries the copy's Dispatch agent token as an argument: $(grep -F -- "$dispatch_token" "$fake/kubectl.log" | head -n1)"
! grep -qF -- "$dispatch_token" "$tmp/out" || fail "open-docs printed the copy's Dispatch agent token"
! grep -rqF -- "$dispatch_token" "$odir" || fail "a file of the step directory holds the copy's Dispatch agent token: $(grep -rlF -- "$dispatch_token" "$odir")"
wait_for "the drive's token directory to be removed once the drive ended" no_drive_secrets
cmp -s -- "$fake/drive/work/out/open-docs.json" "$odir/open-docs.json" || fail "open-docs did not copy the drive's report back"
grep -qx 'open-docs: holding 70 documents, 98 sockets' "$odir/open-docs.log" || fail "open-docs did not copy the drive's log back: $(cat "$odir/open-docs.log" 2>/dev/null)"
copy_at=$(od_line "$mark" "exec drive-x7k2p -c drive -- cat /work/out/open-docs.json")
((copy_at < delete_line)) || fail "the drive's report was read (kubectl.log line $copy_at) after its Job was deleted (line $delete_line)"
pass "open-docs creates the drive's Job with the run's labels and the session, copies loadgen and the reading file into its pod, gives it the token on an exec's standard input (a file of mode 600 in a directory of mode 700, removed once the drive ends) and never as an argument, starts loadgen open-docs with the drive's flags, and copies the report and log back before it deletes the Job"

# A read of state.json's values for the drive's Job that fails creates no Job and says so.
mark=$(own_calls_mark)
CLUSTER_TEST_JQ_FAULT='"NAMESPACE=' run_cluster_override "$jq_fault" open-docs --namespace "$ns" od-values --multiple 1 --warmup 1m --duration 2m
{ ((RC != 0)) && grep -qF "reading state.json's values for the drive's Job" "$tmp/out" && grep -qF 'failed, so it was not created' "$tmp/out"; } ||
  fail "open-docs whose read of state.json's values for the drive's Job failed did not stop naming the read: exit $RC: $(tail -n 3 "$tmp/out")"
! own_calls_since "$mark" | grep -qE -- "^-n $ns create " || fail "open-docs created the drive's Job after its read of state.json's values failed"
pass "drive_create creates no Job, and says why, where its read of state.json's values fails"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the drive's run exited $RC"
unset FAKE_FAST_SLEEP
}
part_units() {

# A mint that fails, or answers a token of another shape, stops up before any manifest.
for case_ in fail shape; do
  reset_fake
  if [ "$case_" = fail ]; then
    FAKE_LOADGEN_FAIL=oidc-mint run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint failed, so the copy has no token issuer for its listener"
  else
    FAKE_MINT_TOKEN=not-a-token run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
    want="up: loadgen oidc-mint answered no P-256 key id, point and token of the shapes the copy's issuer serves"
    ! grep -qF not-a-token "$tmp/out" || fail "up's refusal of the minted token repeats it"
  fi
  ((RC == 1)) || fail "up with a mint that $case_ exited $RC, not 1"
  grep -qF "$want" "$tmp/out" || fail "up's refusal of a mint that $case_ does not say: $want"
  # The lock is the one thing up creates before the mint.
  ! grep -q "^-n $ns apply " "$fake/kubectl.log" && [ ! -s "$fake/applied.yaml" ] || fail "up applied a manifest after a mint that $case_"
  mint_run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
  [ -d "$mint_run_dir/tmp" ] && [ -z "$(find "$mint_run_dir/tmp" -name 'account-token.*')" ] ||
    fail "up left the file for Dispatch's minted token in $mint_run_dir/tmp after a mint that $case_"
  run_cluster down --namespace "$ns"
  ((RC == 0)) || fail "down after the up whose mint $case_ exited $RC"
done
pass "up stops before any manifest when loadgen oidc-mint fails or answers a token of another shape, leaving no answer file"

# ---- (e) templates ---------------------------------------------------------------------------------

(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  digest=sha256:$(printf '%064d' 7)
  values=(NAMESPACE=loadtest RUN_ID=lt-20261028t120000-abcd STORAGE_CLASS=premium-rwo DISPATCH_NAME=dispatch DISPATCH_ROLE=dispatch DISPATCH_BUILD= "DISPATCH_COMMAND=[/usr/local/bin/envoy-dispatch]"
    "OIDC_ISSUER=http://oidc-issuer.$ns.svc:8080"
    "ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest" "LISTENER_IMAGE=ghcr.io/cybermonklabs/legion/envoy@$digest"
    "PG_IMAGE=mirror.gcr.io/pgvector/pgvector@$digest" "SOCAT_IMAGE=mirror.gcr.io/alpine/socat@$digest"
    "RUNNER_IMAGE=mirror.gcr.io/library/debian@$digest")
  mapfile -t -O "${#values[@]}" values < <(pg_tier 16 60 | jq -r '"PG_TIER=\(.tier)", "PG_CPU=\(.cpu)", "PG_MEMORY=\(.memory)",
    (.settings | to_entries[] | "PG_\(.key | ascii_upcase)=\(.value)")')
  values+=(PG_VOLUME=100Gi NATS_CLAIM=114Gi DISPATCH_MEMORY=32Gi "PG_PASSWORD=$(random_hex 24)" "DISPATCH_TOKEN=$(random_hex 32)" "LISTENER_TOKEN=$(random_hex 32)" "SIGNING_KEY=$(random_hex 32)"
    "PUSH_VAPID_KEY=$(printf 'v%.0s' {1..43})"
    "STUB_CHAT_KEY=$(random_hex 32)" "SIGN_IN_CLIENT_SECRET=$(random_hex 32)" SIGN_IN_ISSUER_IP=10.96.0.77 FILE_STORE_IP=10.96.0.78 "STUB_BROKER_KEY=$(random_hex 32)" LEGION_STATE_TOKEN_URLS=
    "ACCOUNT_JWT=fake-jose-header.fake-claims.fake-signature" "OIDC_KEY_ID=$(printf 'k%.0s' {1..43})"
    "OIDC_KEY_X=$(printf 'x%.0s' {1..43})" "OIDC_KEY_Y=$(printf 'y%.0s' {1..43})"
    "DSN_HOST=postgres.loadtest.svc" DSN_PORT=5432 DSN_LOGIN_SECRET=postgres-credentials DSN_SSLMODE=disable
    DSN_INSTANCE=postgres DSN_DBNAME=dispatch DATABASE_URL_KEY=DATABASE_URL PG_COMPUTE_CLASS=dispatch-scratch-db
    DISPATCH_SERVICE=dispatch DISPATCH_API=true DISPATCH_ROLES= DISPATCH_CPU=16 DISPATCH_REPLICAS=0 DISPATCH_MIGRATE_STEP=
    READY_PATH=/healthz READY_DELAY=5 READY_PERIOD=10 READY_TIMEOUT=3 GRACE_SECONDS=35 PRESTOP_SECONDS=5 MIGRATE_NAME=migrate-dispatch MIGRATE_DEADLINE=1800 RUNNER_DEADLINE=43200)
  # The runner and the SQL pods of a run of the campaign's copies and shapes (prepare, derive, shape)
  # inside a run-job Job take that Job's own deadline; a pod-database run's (tenfold, replay-mix)
  # keep 12 hours, as does any run outside a run-job Job; the runner renders the deadline it is given.
  local deadlines=() dcmd
  for dcmd in prepare derive shape tenfold replay-mix; do deadlines+=("$(CMD=$dcmd JOB_DEADLINE_SECONDS=172800 job_pod_deadline "$RUNNER_DEADLINE_SECONDS")"); done
  deadlines+=("$(CMD=shape JOB_DEADLINE_SECONDS="" job_pod_deadline "$RUNNER_DEADLINE_SECONDS")")
  [ "${deadlines[*]}" = "172800 172800 172800 43200 43200 43200" ] ||
    fail "the pods' deadlines of prepare, derive, shape, tenfold and replay-mix in a Job of 172800 s, and of shape in none, are not the Job's for the campaign's runs and 12 hours for the others: ${deadlines[*]}"
  grep -qx '  activeDeadlineSeconds: 172800' <(render_manifest "$MANIFESTS/runner.yaml" "${values[@]/#RUNNER_DEADLINE=43200/RUNNER_DEADLINE=172800}" OMP_SESSION=) ||
    fail "runner.yaml does not render the run's deadline as the runner Job's activeDeadlineSeconds"
  for setting in "${POOL_SETTINGS[@]}"; do
    values+=("$setting=")
  done
  manifests=(secrets.yaml.tmpl postgres.yaml nats.yaml oidc-issuer.yaml listener.yaml dispatch.yaml runner.yaml stub-identity.yaml)
  values+=("OMP_SESSION=$session_id")
  for m in "${manifests[@]}"; do
    out=$(render_manifest "$MANIFESTS/$m" "${values[@]}") || fail "$m did not render"
    ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "$m keeps a placeholder once rendered"
    if grep -E '^[[:space:]]*image:' <<<"$out" | grep -vqE '@sha256:[0-9a-f]{64}$'; then
      fail "$m names an image not by digest"
    fi
  done
  # Each pool size setting up's --<role>-pools takes, and layout split's roles, render as an env
  # line of its own in the Deployment and in no migrate Job, which production makes from the app
  # pod before any role's settings and which a build without roles refuses to run under; a
  # setting the run leaves unset renders in neither.
  local value
  for setting in "${POOL_SETTINGS[@]}" DISPATCH_ROLES; do
    value=7
    [ "$setting" != DISPATCH_ROLES ] || value=api,rooms
    out=$(render_manifest "$MANIFESTS/dispatch.yaml" "$setting=$value" "${values[@]}") || fail "dispatch.yaml did not render with $setting=$value"
    grep -qxF "            - {name: $setting, value: \"$value\"}" <<<"$out" || fail "dispatch.yaml renders no env line of $setting, which up sets"
    out=$(render_manifest "$MANIFESTS/dispatch-migrate.yaml" "$setting=$value" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") ||
      fail "dispatch-migrate.yaml did not render with $setting=$value"
    ! grep -qF "{name: $setting," <<<"$out" || fail "dispatch-migrate.yaml renders the Deployment's $setting into the migrate Job"
    for m in dispatch.yaml dispatch-migrate.yaml; do
      out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
      ! grep -qF "{name: $setting," <<<"$out" || fail "$m renders $setting for a run that sets none"
    done
  done
  # The Legion bearers' bindings render for each project bound to the Legion stand-in's Service, in
  # Dispatch and its migrate Job alike, are left out of a run that binds none, and a binding to any
  # other URL, production's daemon's among them, is refused. (A value given before values' empty
  # one is substituted before that one's delete of the line.)
  for m in dispatch.yaml dispatch-migrate.yaml; do
    out=$(render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render with the Legion bindings"
    grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$out" ||
      fail "$m renders no binding of each project's bearer to the Legion stand-in"
    out=$(render_manifest "$MANIFESTS/$m" "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") || fail "$m did not render"
    ! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$out" || fail "$m renders Legion bindings for a run that binds none"
    ! (render_manifest "$MANIFESTS/$m" "LEGION_STATE_TOKEN_URLS=LGA=http://legion.legion.svc:13370" \
      "MIGRATE_COMMAND=[/usr/local/bin/envoy-dispatch, migrate]" "${values[@]}") >/dev/null 2>&1 || fail "$m rendered a Legion bearer bound to a URL other than the stand-in's"
  done
  # The merge window's stand-in runs with its sample's mounted file, or at its fallback with the
  # words that state production's record lacks the day; a sample anywhere else, and words a manifest
  # cannot carry, are refused.
  local mw_why="the test's worker has no record of the day"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" "STUB_MERGE_WINDOW_NO_RECORD=$mw_why" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render at its fallback"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-latency=1s"\n            - "-no-record=%s"' "$mw_why")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in at its fallback with the no-record words: $(grep -A4 'args:' <<<"$out")"
  out=$(render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=$STUB_MERGE_WINDOW_SAMPLE_PATH" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") ||
    fail "stub-merge-window.yaml did not render with its sample"
  [ "$(grep -A4 -x '          args:' <<<"$out")" = "$(printf '          args:\n            - stub-merge-window\n            - -listen=:8780\n            - "-sample=%s"\n          volumeMounts:' "$STUB_MERGE_WINDOW_SAMPLE_PATH")" ] ||
    fail "stub-merge-window.yaml does not run the stand-in on its sample alone: $(grep -A4 'args:' <<<"$out")"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-sample=/tmp/sample.json" "STUB_MERGE_WINDOW_NO_RECORD=" "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered the stand-in with a sample outside its mounted file"
  ! (render_manifest "$MANIFESTS/stub-merge-window.yaml" "GITHUB_FAKE_IMAGE=ghcr.io/cybermonklabs/legion/loadtest@$digest" \
    "STUB_MERGE_WINDOW_ANSWER_TIME=-latency=1s" 'STUB_MERGE_WINDOW_NO_RECORD=a "quoted" why' "${values[@]}") >/dev/null 2>&1 ||
    fail "stub-merge-window.yaml rendered no-record words holding a quote"
  grep -q 'shared_buffers=20480MB' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not carry db-custom-16-61440's shared_buffers"
  # The Postgres pod selects the ComputeClass by name, and a run that names none selects none.
  grep -qx '        cloud.google.com/compute-class: "dispatch-scratch-db"' <(render_manifest "$MANIFESTS/postgres.yaml" "${values[@]}") ||
    fail "postgres.yaml does not select the ComputeClass dispatch-scratch-db"
  ! grep -q 'cloud.google.com/compute-class' <(render_manifest "$MANIFESTS/postgres.yaml" PG_COMPUTE_CLASS= "${values[@]}") ||
    fail "postgres.yaml selects a ComputeClass for a run that names none"
  # Every pod a manifest makes, each Job's included, is one the cluster autoscaler may not evict to
  # scale a node down: an evicted pod ends the run it belongs to.
  evictable=$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | grep -v ' "false"$' || true)
  [ "$(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | wc -l)" -ge 12 ] ||
    fail "the safe-to-evict census read fewer pods than the manifests make: $(pod_field metadata/annotations/cluster-autoscaler.kubernetes.io/safe-to-evict "$MANIFESTS"/*.yaml "$MANIFESTS"/*.tmpl | tr '\n' ' ')"
  [ -z "$evictable" ] || fail "a pod the manifests make does not carry cluster-autoscaler.kubernetes.io/safe-to-evict: \"false\": $(tr '\n' ' ' <<<"$evictable")"
  # The restore Job: the restore identity's ServiceAccount, the dump's prefix alone (only-dir, its
  # colons kept) read-only through the Cloud Storage FUSE CSI driver, the Postgres image by digest,
  # the role label restore on its pod (by which the run finds it), /work and the pod's storage at the
  # sizes given, and no placeholder left.
  out=$(render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 RESTORE_WORK=3Gi RESTORE_EPHEMERAL=4Gi \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/2026-12-19T03:00:00Z "${values[@]}") || fail "restore.yaml did not render"
  ! grep -qE '__[A-Z][A-Z0-9_]*__' <<<"$out" || fail "restore.yaml keeps a placeholder once rendered"
  [ "$(grep -cx '              ephemeral-storage: 4Gi' <<<"$out")" = 2 ] && grep -qx '            sizeLimit: 3Gi' <<<"$out" ||
    fail "restore.yaml does not size /work and the pod's storage as given: $(grep -n 'sizeLimit\|ephemeral-storage' <<<"$out")"
  for want in 'serviceAccountName: dispatch-copy-restore' 'driver: gcsfuse.csi.storage.gke.io' \
    'bucketName: example-dump-bucket' 'mountOptions: "implicit-dirs,only-dir=dumps/2026-12-19T03:00:00Z"' \
    'gke-gcsfuse/volumes: "true"' "image: mirror.gcr.io/pgvector/pgvector@$digest" 'activeDeadlineSeconds: 86400'; do
    grep -qF -- "$want" <<<"$out" || fail "restore.yaml does not carry '$want'"
  done
  [ "$(grep -c 'readOnly: true' <<<"$out")" = 2 ] || fail "restore.yaml does not mount the dump read-only, in the pod and the CSI volume"
  [ "$(grep -cx '        dispatch-loadtest/role: restore' <<<"$out")" = 1 ] || fail "the restore Job's pod template carries no role label restore"
  ! (render_manifest "$MANIFESTS/restore.yaml" RESTORE_SERVICE_ACCOUNT=dispatch-copy-restore RESTORE_DEADLINE=86400 RESTORE_WORK=1Gi RESTORE_EPHEMERAL=2Gi \
    DUMP_BUCKET=example-dump-bucket DUMP_PREFIX=dumps/a,uid=0 "${values[@]}") >/dev/null 2>&1 ||
    fail "restore.yaml took a DUMP_PREFIX holding a comma, which would add a mount option"
  # The session label: with a session, each of the seven pods the manifests make carries it, in
  # double quotes, and no other object does; with an empty one no line holds the label. A label
  # value YAML would read as a number is written as a string, and one that is no label value (a
  # character outside them, a dash at an end, 64 characters) is refused, naming it.
  # render_all VALUES...: every manifest rendered with VALUES, as one stream of documents.
  render_all() {
    local m
    for m in "${manifests[@]}"; do
      render_manifest "$MANIFESTS/$m" "$@" && printf -- '---\n'
    done
  }
  rendered=$(render_all "${values[@]}") || fail "the manifests did not render with a session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with "\"$session_id\"")" ] ||
    fail "the pods the manifests make do not each carry the session in double quotes: $(pod_sessions <<<"$rendered")"
  [ "$(grep -c 'theorem.dev/omp-session' <<<"$rendered")" = 7 ] ||
    fail "the session label is on an object that is no pod: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  nosession=()
  for kv in "${values[@]}"; do
    [[ $kv == OMP_SESSION=* ]] || nosession+=("$kv")
  done
  rendered=$(render_all "${nosession[@]}" OMP_SESSION=) || fail "the manifests did not render with an empty session"
  [ "$(pod_sessions <<<"$rendered" | LC_ALL=C sort)" = "$(pods_with -)" ] && ! grep -q 'theorem.dev/omp-session' <<<"$rendered" ||
    fail "a manifest rendered with an empty session still holds the session label: $(grep -n 'theorem.dev/omp-session' <<<"$rendered")"
  grep -qxF '        theorem.dev/omp-session: "123"' <(render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" OMP_SESSION=123) ||
    fail "runner.yaml does not write a session of digits in double quotes"
  (render_manifest "$MANIFESTS/runner.yaml" "${nosession[@]}" "OMP_SESSION=$(printf 'a%.0s' {1..63})") >/dev/null 2>&1 ||
    fail "render refused a session of 63 characters, the most a label value holds"
  for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
    refusal=$( (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" "OMP_SESSION=$bad") 2>&1) &&
      fail "render accepted the session '$bad', which is no label value"
    [[ $refusal == *"OMP_SESSION value '$bad' is not a valid label_value"* ]] ||
      fail "render's refusal of the session '$bad' does not name it: $refusal"
  done
  if (render_manifest "$MANIFESTS/runner.yaml" "${values[@]}" RUNNER_IMAGE=mirror.gcr.io/library/debian:bookworm-slim) 2>/dev/null; then
    fail "render accepted an image given by tag"
  fi
  if (render_manifest "$MANIFESTS/runner.yaml" NAMESPACE=loadtest) 2>/dev/null; then
    fail "render accepted a manifest with placeholders left"
  fi
  # The listener's issuer is the copy's own, inside the namespace: the cluster's, which no pod of
  # the copy can reach, is refused, and so is a token or a key of another shape, the token without
  # its value in the refusal.
  if (render_manifest "$MANIFESTS/listener.yaml" "${values[@]}" \
    OIDC_ISSUER=https://container.googleapis.com/v1/projects/example-project/locations/us-west1/clusters/example) 2>/dev/null; then
    fail "render accepted a listener issuer outside the namespace"
  fi
  # Another namespace's issuer, of the same shape, is refused too: the listener would verify against
  # keys outside the copy's namespace.
  refusal=$( (render_manifest "$MANIFESTS/listener.yaml" "${values[@]}" OIDC_ISSUER=http://oidc-issuer.kube-system.svc:8080) 2>&1) &&
    fail "render accepted another namespace's issuer, http://oidc-issuer.kube-system.svc:8080"
  [[ $refusal == *"OIDC_ISSUER value 'http://oidc-issuer.kube-system.svc:8080' is not a valid issuer"* ]] ||
    fail "render's refusal of another namespace's issuer does not name it: $refusal"
  if (render_manifest "$MANIFESTS/oidc-issuer.yaml" "${values[@]}" "OIDC_KEY_X=x'y") 2>/dev/null; then
    fail "render accepted a key coordinate that is not 43 base64url characters"
  fi
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'ACCOUNT_JWT=a.b.c|x') 2>&1) &&
    fail "render accepted an account token that is not three base64url segments"
  [[ $refusal == *"ACCOUNT_JWT value '<redacted>' is not a valid jwt"* && $refusal != *'a.b.c|x'* ]] ||
    fail "render's refusal of an account token does not name it redacted: $refusal"
  # The App keys are credentials too, so a refused one is named redacted.
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'GITHUB_APP_PEM_B64=cHJpdmF0ZWtleQ|x') 2>&1) &&
    fail "render accepted an App key that is not base64 of 100 characters or more"
  [[ $refusal == *"GITHUB_APP_PEM_B64 value '<redacted>' is not a valid pem_b64"* && $refusal != *'cHJpdmF0ZWtleQ'* ]] ||
    fail "render's refusal of an App key does not name it redacted: $refusal"
  # The Web Push key is a credential too: one of another shape is refused, named redacted.
  refusal=$( (render_manifest "$MANIFESTS/secrets.yaml.tmpl" "${values[@]}" 'PUSH_VAPID_KEY=c2lnbmluZ2tleQ|x') 2>&1) &&
    fail "render accepted a Web Push key that is not 43 base64url characters"
  [[ $refusal == *"PUSH_VAPID_KEY value '<redacted>' is not a valid vapid_key"* && $refusal != *'c2lnbmluZ2tleQ'* ]] ||
    fail "render's refusal of a Web Push key does not name it redacted: $refusal"
)
pass "every manifest renders with no placeholder left and every image by digest; a tag, a missing value, an issuer outside the namespace or of another namespace, a key or token of another shape and a session that is no label value are refused, the token and the keys redacted; the seven pods carry the session label in double quotes and no other object does, and with an empty session none does"

# up refuses a session that is no Kubernetes label value, the first set one, before it creates or
# builds anything, although a later variable holds a good one.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-badsession
for bad in not/a-label -leading-dash "$(printf 'a%.0s' {1..64})"; do
  OMP_SESSION_ID=$bad DISPATCH_SESSION_ID=$session_id run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
  ((RC != 0)) || fail "up accepted OMP_SESSION_ID '$bad', which is no Kubernetes label value"
  grep -qF "up: OMP_SESSION_ID '$bad' is not a Kubernetes label value (at most 63 characters, letters, digits, '-', '_' and '.', beginning and ending with a letter or digit)" "$tmp/out" ||
    fail "up's refusal of OMP_SESSION_ID '$bad' does not name the variable and the rule: $(cat "$tmp/out")"
  checker_refused "OMP_SESSION_ID '$bad'"
done
pass "up refuses a session that is no Kubernetes label value, naming its variable, before anything is created or built"

# ---- (g2) a runner job's credential directory ----------------------------------------------------

# The runner's own scripts (RUNNER_CREDENTIALS, RUNNER_SECRETS_CLEANUP), run here under dash, the
# runner image's sh, against a directory under this test's own root standing in for /work/secrets.
# Without dash this section cannot run them as the runner does, so it fails naming dash rather than
# blaming the scripts for a 127.
command -v dash >/dev/null ||
  fail "(g2) needs dash, the runner image's sh, to run the runner's credential scripts as the runner does; install dash (Debian and Ubuntu: apt-get install dash)"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  secrets_root=$tmp/secrets-work/secrets
  creds=$'agent-token\nlistener-token\npostgres://dispatch:pw@postgres/dispatch'
  # Two starts of one job name -- this command's, or another command's of the same run -- are
  # given two directories, so neither's end removes the other's credentials.
  endpoints seed
  first=$JOB_SECRETS
  endpoints seed
  [[ $first == /work/secrets/seed.* && $JOB_SECRETS == /work/secrets/seed.* && $first != "$JOB_SECRETS" ]] ||
    fail "two starts of the job seed were given the directories $first and $JOB_SECRETS, not one of their own each"
  # A start claims its directory with one mkdir: given one that is there, it writes nothing into
  # it, removes nothing of it and ends with 1, so its job is never started.
  mkdir -p "$secrets_root/seed.taken"
  printf 'keep\n' >"$secrets_root/seed.taken/dispatch-token"
  rc=0
  # shellcheck disable=SC2016 # expanded by dash
  dash -c 'secrets=$1; '"$RUNNER_CREDENTIALS"'; echo started' sh "$secrets_root/seed.taken" <<<"$creds" >"$tmp/claim.out" 2>&1 || rc=$?
  ((rc == 1)) || fail "a start given a directory that is there ended with $rc, not 1"
  [ "$(cat "$secrets_root/seed.taken/dispatch-token")" = keep ] || fail "a start wrote into a directory another start holds"
  ! grep -q started "$tmp/claim.out" || fail "a start whose claim failed went on to start its job"
  # The shell that waits on a job -- in the foreground, as replay_checksum's, or with the job in
  # the background, as runner_start's -- removes the directory on a TERM or a HUP of its own, on
  # which dash otherwise ends without running its EXIT trap, and so does a foreground one on an
  # INT, which reaches a foreground shell, one not started ignoring it (env --default-signal gives
  # that shell INT back, which bash's background job here would start ignoring).
  #
  # The job is a stand-in that holds until this case opens its gate, a FIFO the case holds open:
  # it reads one line of it, and then writes `kept` or `gone` beside the directory, as it finds the
  # directory then. So the signal always lands while the job runs, however slow the box, and the
  # job is let go only once the signal has been sent.
  # credentials_written DIR PID: whether the shell PID wrote its last credential, pg-url, into
  # DIR, for wait_for; a shell that ended never will.
  # shellcheck disable=SC2317 # wait_for calls it by name
  credentials_written() {
    [ -f "$1/pg-url" ] && return 0
    kill -0 "$2" 2>/dev/null || wait_impossible="the shell (pid $2) ended before it wrote $1/pg-url"
    return 1
  }
  # shellcheck disable=SC2016 # expanded by dash, and by the job's sh
  for case in foreground:TERM foreground:HUP foreground:INT detached:TERM detached:HUP detached:INT; do
    wrapper=${case%:*} sig=${case#*:}
    dir=$secrets_root/job-$wrapper-$sig
    start_cmd=(dash)
    case $wrapper in
      foreground)
        script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; '"$RUNNER_SECRETS_CLEANUP"'"$@"'
        start_cmd=(env --default-signal=INT dash)
        ;;
      detached) script='secrets=$1; shift; '"$RUNNER_CREDENTIALS"'; trap - HUP INT TERM; '"$RUNNER_SECRETS_CLEANUP"'"$@" & wait $!' ;;
    esac
    gate=$tmp/gate-$wrapper-$sig
    mkfifo "$gate"
    exec {gate_fd}<>"$gate"
    "${start_cmd[@]}" -c "$script" sh "$dir" \
      sh -c 'read -r _ <"$1"; if [ -d "$2" ]; then echo kept; else echo gone; fi >"$3"' job "$gate" "$dir" "$dir.job" \
      <<<"$creds" &
    pid=$!
    wait_for "the $wrapper shell to write its job's credentials into $dir" credentials_written "$dir" "$pid"
    [ "$(perm_bits "$dir")" = 700 ] && [ "$(stat -c %a "$dir/pg-url")" = 600 ] ||
      fail "the $wrapper shell's directory is mode $(perm_bits "$dir") and its pg-url $(stat -c %a "$dir/pg-url"), not 700 and 600"
    kill -"$sig" "$pid"
    printf 'go\n' >&"$gate_fd"
    exec {gate_fd}>&-
    rc=0
    wait "$pid" || rc=$?
    if [ "$case" = detached:INT ]; then
      # A background job of a non-interactive sh ignores INT, the runner's detached wait shell as
      # much as this one, so an INT ends neither it nor its job: the job, let go after the INT,
      # finds the directory still there, and the shell ends with the job's own 0, where an INT it
      # took would have ended it with 130, or 143 through its trap.
      ((rc == 0)) || fail "the detached shell given an INT ended with $rc, not its job's 0: the INT ended it"
      [ "$(cat "$dir.job" 2>/dev/null)" = kept ] ||
        fail "the detached shell's job, let go after the INT, found its credentials '$(cat "$dir.job" 2>/dev/null)', not kept: the INT removed them while the job ran"
    else
      ((rc == 143)) || fail "the $wrapper shell ended with $rc on a $sig, not 143"
    fi
    [ ! -e "$dir" ] || fail "the $wrapper shell left its job's credentials in $dir after a $sig"
  done
)
pass "two starts of one runner job name get directories of their own, a start never writes into or removes one it did not claim, and the shell that waits on a job removes its directory on a TERM or a HUP, and a foreground one on an INT, while an INT leaves a detached one running until its job ends"

# (o) The heartbeat renews the lock only while a command of its run is alive. The daemons run in a
# session of their own, so a run whose command dies without its EXIT trap (a killed process, a
# worker turn the daemon interrupts, an OOM) leaves the heartbeat patching the lock every 60 s for
# ever: the lock never ages, up never calls it stale and never names the down command, and the
# full-size copy runs on with nothing driving it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-orphan FAKE_FAST_SLEEP=60
# The daemons stay in their first period until the heartbeat's pid is read (FAKE_SLEEP_GATE): with
# fast periods the heartbeat could otherwise stop, and take its pidfile with it, before that read.
FAKE_SLEEP_GATE=$fake/root-orphan.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
orphan_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
orphan_hb=$(<"$orphan_dir/heartbeat.pid")
kill -0 "$orphan_hb" 2>/dev/null ||
  fail "the heartbeat up started (pid $orphan_hb) is not running, though the gate holds it in its first period: $(cat "$orphan_dir/logs/heartbeat.log")"
: >"$fake/root-orphan.gate"
# up has returned, so no cluster.sh command of this run is alive any more.
for ((i = 0; i < 50; i++)); do
  kill -0 "$orphan_hb" 2>/dev/null || break
  sleep 0.1
done
orphan_alive=no
kill -0 "$orphan_hb" 2>/dev/null && orphan_alive=yes
[ "$orphan_alive" = no ] ||
  fail "the heartbeat daemon (pid $orphan_hb) still runs 5 s after the last command of its run ended: it renews the lock for ever, so the lock never goes stale and the copy is never reclaimed"
orphan_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
# Once the heartbeat's session is gone, nothing in it can patch the lock again.
wait_for "the heartbeat (pid $orphan_hb) and every process of its session to end after up has returned" \
  session_gone "$orphan_hb"
orphan_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
run_cluster down --namespace "$ns"
[ "$orphan_patches_after" = "$orphan_patches" ] ||
  fail "the lock was patched $((orphan_patches_after - orphan_patches)) more times after the last command of the run ended: an abandoned run keeps its lock fresh"
unset FAKE_FAST_SLEEP
pass "the heartbeat stops once no command of its run is alive, so an abandoned run's lock goes stale"

}

part_daemons() {

# (r) The sampler ends with its run's heartbeat. Its eight role loops, each holding a kubectl exec
# of a copy container, outlived every command of the run and the heartbeat alike: a killed run
# kept eight execs open for ever, and a run torn down from elsewhere appended an error line of
# each to cgroup.jsonl every 5 s with nothing left to read.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sampler-stop FAKE_FAST_SLEEP=60
# Gated as in (o), so the sampler cannot stop, and take its pidfile with it, before its pid is read.
FAKE_SLEEP_GATE=$fake/root-sampler-stop.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC"
sampler_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
sampler_pid=$(<"$sampler_dir/sampler.pid")
kill -0 "$sampler_pid" 2>/dev/null ||
  fail "the sampler up started (pid $sampler_pid) is not running, though the gate holds it in its first period: $(cat "$sampler_dir/logs/sampler.log")"
: >"$fake/root-sampler-stop.gate"
# up has returned, so no command of this run is alive: its heartbeat stops, and the sampler with it.
sampler_alive=yes
for ((i = 0; i < 200; i++)); do
  kill -0 "$sampler_pid" 2>/dev/null || {
    sampler_alive=no
    break
  }
  sleep 0.1
done
[ "$sampler_alive" = no ] ||
  fail "the sampler daemon (pid $sampler_pid) still runs 20 s after the last command of its run ended and its heartbeat stopped: its eight kubectl execs stay open and it appends an error line of each to cgroup.jsonl every 5 s for ever"
sampler_lines=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
# Wait for the whole session so no role loop or its kubectl exec can still be running.
wait_for "the sampler (pid $sampler_pid) and every role loop and kubectl exec of its session to end after the heartbeat stops" \
  session_gone "$sampler_pid"
sampler_lines_after=$(wc -l <"$sampler_dir/cgroup.jsonl" 2>/dev/null || echo 0)
# Check before down, which removes the pidfile even if the sampler left it behind.
[ ! -f "$sampler_dir/sampler.pid" ] || fail "the sampler that stopped left its pidfile $sampler_dir/sampler.pid"
run_cluster down --namespace "$ns"
[ "$sampler_lines_after" = "$sampler_lines" ] ||
  fail "cgroup.jsonl grew by $((sampler_lines_after - sampler_lines)) lines while the sampler's session was ending: a role loop of it still sampled"
unset FAKE_FAST_SLEEP
pass "the sampler stops once no heartbeat of its run is alive, with the kubectl exec of every role loop, and removes its pidfile"

# (hh) A daemon that ends between two reads of its pidfile. The heartbeat and the sampler each
# remove their own pidfile when they end. stop_daemon read the pidfile twice: once to see that the
# daemon was alive, and once to get the pid it stops. A heartbeat that ended between those reads
# made the second read fail under set -e, and down of the typing run exited 1 (envoy-go-checks run
# 46180025050). Here the pidfile goes right after its first read. stop_daemon must still stop the
# daemon that read named, write nothing and exit 0.
(
  race_dir=$tmp/stop-race race_run=lt-20261128t000000-race
  mkdir -p "$race_dir"
  # A stand-in with the heartbeat's command line, in a session of its own as start_daemon starts
  # one: with job control off, setsid runs it in place, so $! is the stand-in itself. The subshell
  # that starts it ends at once, so the stand-in is no child of this shell and leaves no zombie
  # that kill -0 still finds.
  (
    set +m
    setsid bash -c 'trap "exit 0" TERM; while :; do "$0" 0.1; done' "$real_sleep" \
      _heartbeat --namespace "$ns" --run "$race_run" </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" >"$race_dir/heartbeat.pid"
  )
  race_hb=$(<"$race_dir/heartbeat.pid")
  race_named() { tr '\0' ' ' <"/proc/$1/cmdline" 2>/dev/null | grep -qF -- "_heartbeat --namespace $ns --run $race_run"; }
  wait_for "the stand-in heartbeat (pid $race_hb) to carry the heartbeat's command line" race_named "$race_hb"
  # A bash of its own, as down is, so its set -e holds whatever context this case runs in. Its cat
  # removes the pidfile right after it reads it, as a heartbeat that ends there does.
  race_rc=0
  bash -c 'source "$1"
    NS=$2 RUN=$3 RUN_DIR=$4
    cat() {
      command cat "$@" || return
      [ "$*" != "-- $RUN_DIR/heartbeat.pid" ] || rm -f -- "$RUN_DIR/heartbeat.pid"
    }
    stop_daemon heartbeat' bash "$cluster" "$ns" "$race_run" "$race_dir" >"$tmp/stop-race.out" 2>&1 || race_rc=$?
  ((race_rc == 0)) || fail "stop_daemon exited $race_rc when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -s "$tmp/stop-race.out" ] || fail "stop_daemon wrote output when the heartbeat's pidfile went right after its first read: $(<"$tmp/stop-race.out")"
  [ ! -e "$race_dir/heartbeat.pid" ] || fail "the pidfile $race_dir/heartbeat.pid is back after stop_daemon"
  wait_for "the stand-in heartbeat (pid $race_hb), which stop_daemon's one read of its pidfile named, to end after its TERM" \
    all_gone "$race_hb"
)
pass "stop_daemon stops the daemon that its one read of the pidfile names, writes nothing and exits 0 when the daemon's pidfile goes right after that read"

# up sizes the Postgres claim by --pg-volume, or by the source's size times the multiple over 0.7,
# and refuses one above what the namespace's quota leaves beside the hub's three 114Gi claims.
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 6691Gi
{ ((RC != 0)) && grep -q -- '--pg-volume 6691Gi is more than the 6690Gi the namespace.s quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub.s 3 claims of 114Gi take 342Gi)' "$tmp/out"; } ||
  fail "up accepted --pg-volume 6691Gi, a Gi past what the quota leaves beside the hub's claims: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --pg-volume 6691Gi"
# tenfold's default claim, production's 642.6 GiB at multiple 7 with 30% free, fits beside them.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  tenfold_claim=$(awk -v s="$SOURCE_SIZE_GIB_DEFAULT" -v m="$TENFOLD_CLAIM_MULTIPLE" -v f="$PG_CLAIM_FILL" 'BEGIN { v = s * m / f; c = int(v); if (c < v) c++; print c }')
  ((tenfold_claim == 6426 && tenfold_claim <= PG_VOLUME_MAX_GI)) ||
    fail "tenfold's default Postgres claim is ${tenfold_claim}Gi, which does not fit in the ${PG_VOLUME_MAX_GI}Gi the quota leaves beside the hub's claims"
)
# The claim of a run at a multiple: 1000 GiB at multiple 7 with 30% free is 10000Gi, above it; each
# of the two flags alone, or beside --pg-volume, is refused by name.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 1000 --claim-multiple 7
{ ((RC != 0)) && grep -q -- 'at multiple 7 with 30% free is 10000Gi, more than the 6690Gi' "$tmp/out"; } ||
  fail "up accepted a claim of 10000Gi for a 1000 GiB source at multiple 7: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --source-size-gib 642.6
{ ((RC != 0)) && grep -q -- '--source-size-gib and --claim-multiple size the claim together' "$tmp/out"; } ||
  fail "up accepted --source-size-gib without --claim-multiple: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi --source-size-gib 10 --claim-multiple 7
{ ((RC != 0)) && grep -q -- '--pg-volume and --source-size-gib/--claim-multiple both size the Postgres claim' "$tmp/out"; } ||
  fail "up accepted --pg-volume beside --source-size-gib and --claim-multiple: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the claim's flags"
pass "up refuses a Postgres claim past what the quota leaves beside the hub's claims, and either claim flag alone or beside --pg-volume, before it creates anything"

}
part_waits() {

# keep_timer_readings FILE: in a shell that has sourced cluster.sh, timer_now also appends each
# reading to FILE, "WHAT SECOND" a line: the record of the clock runner_wait and pg_disk_watch_stop
# judge their bounds by, which the cases below are held to, rather than to this test's
# own clock. Where the case has made FAKE_DIR/clock, that clock is the fake one, which only the
# fake sleep's recorded waits move: a wait whose polls are fast sleeps then reaches a bound of
# seconds or minutes at the poll that would reach it in production, with no real second passing.
# shellcheck disable=SC2317 # timer_now runs where cluster.sh's waits call it, by name
keep_timer_readings() {
  timer_readings=$1
  : >"$timer_readings"
  timer_now() {
    if [ -f "$FAKE_DIR/clock" ]; then NOW=$(<"$FAKE_DIR/clock"); else NOW=$EPOCHSECONDS; fi
    printf '%s %s\n' "$*" "$NOW" >>"$timer_readings"
  }
}

# timer_lags PREFIX: for each reading in timer_readings whose WHAT starts with PREFIX, how many
# seconds past the second it judged (its due= or deadline=) it was read, one a line, in order.
timer_lags() {
  awk -v p="$1 " 'index($0, p) == 1 { d = $0; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d); print $NF - d }' \
    "$timer_readings"
}

# ends_at_bound PREFIX BOUND: the readings of PREFIX (timer_lags) stay under BOUND seconds past
# their second until the last, which is at or past it: the wait ended at its first judgment past
# its bound, by its own clock, neither before its bound nor at a later one. Prints the lags when not.
ends_at_bound() {
  timer_lags "$1" | awk -v b="$2" '
    { lag[NR] = $1 }
    END {
      ok = NR > 0 && lag[NR] >= b
      for (i = 1; i < NR; i++) if (lag[i] >= b) ok = 0
      if (!ok) { for (i = 1; i <= NR; i++) printf "%s ", lag[i]; exit 1 }
    }'
}

# armed_after AT NEXT SECONDS: the first reading whose WHAT starts with NEXT, after the last that
# starts with AT, judges the second SECONDS after that reading of AT: the deadline the wait armed
# when it acted at AT. Prints both readings when not.
armed_after() {
  awk -v at="$1 " -v next_="$2 " -v s="$3" '
    index($0, at) == 1 { t = $NF; armed = ""; seen = 1; next }
    seen && armed == "" && index($0, next_) == 1 { armed = $0 }
    END {
      d = armed; sub(/^.*(due|deadline)=/, "", d); sub(/ .*/, "", d)
      if (!seen || armed == "" || d + 0 != t + s) { printf "%s at %s, then %s", at, t, armed; exit 1 }
    }' "$timer_readings"
}

# stop_watchdog PID, stop_watchdog_end: the hang guard of one call of cluster.sh's own bounded
# waits, which the cases below judge by the wait's own clock (timer_now) once the call returns. Where
# the CI step exports the suite's deadline (proof_guard_from_env), the guard kills PID at that
# deadline and leaves $fake/stop-late behind, so a call that never returns fails its case by name
# before GitHub ends the step. With no deadline exported there is no guard, as for every wait of
# the suite, so no span of wall clock, and no stall of the whole machine, decides a case. The nap
# is a real one (never one of FAKE_FAST_SLEEP's), a child the guard waits on and kills when
# stop_watchdog_end TERMs the guard: a TERM to the subshell alone left its `sleep` running past the
# suite's own exit.
stop_watchdog() {
  rm -f -- "$fake/stop-late"
  stop_guard=""
  [ -n "$proof_deadline_ms" ] || return 0
  (
    left=$(((LEGION_PROOF_DEADLINE_MS - $(proof_now_ms) + 999) / 1000))
    ((left > 0)) || left=0
    "$real_sleep" "$left" &
    nap=$!
    trap 'kill "$nap" 2>/dev/null; exit 0' TERM
    wait "$nap"
    kill -KILL "$1" 2>/dev/null || true
    : >"$fake/stop-late"
  ) &
  stop_guard=$!
}
stop_watchdog_end() {
  [ -n "$stop_guard" ] || return 0
  kill "$stop_guard" 2>/dev/null || true
  wait "$stop_guard" 2>/dev/null || true
}
# (ee) A runner pod no exec reaches bounds the wait, so the step ends and stops holding the lock.
# Past its deadline the wait stops the job and then polls that job's .rc for the exit status the
# stop makes it record. A runner pod that has gone answers every exec with "cannot exec into a
# container in a completed pod", so neither the stop nor the .rc read ever answers again: with
# nothing to bound it the wait polls for an exit status nothing is left to record, the step's
# command never returns, and its heartbeat renews the lock for ever while no load runs.
# RUNNER_STOP_GRACE_SECONDS bounds each step of the stop instead -- the TERM after the deadline,
# the SIGKILL after the TERM, the exit status after the SIGKILL -- and the wait ends non-zero
# naming the pod it could not reach, which ends the step command and lets the lock age.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-unreach
# Gated as in (o), and never opened: up's daemons stay in their first period until the heartbeat
# is killed below and down stops the sampler, however long the checks in between take.
FAKE_SLEEP_GATE=$fake/root-unreach.gate run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --pg-volume 150Gi
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
unreach_run=$(jq -r .data.run "$fake/lock.json")
unreach_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgterm
unreach_read_dir=$LOADTEST_CLUSTER_ROOT/$unreach_run/steps/pgread
unreach_fail=$fake/runner-exec-fail
unreach_out=$tmp/unreachable.out
unreach_print=$tmp/unreachable.print
unreach_rc=$tmp/unreachable.rc
unreach_stop=$tmp/unreachable-stop.out
unreach_step=$tmp/unreachable-step.out
# stop_tries: how many kills of a runner job the fake kubectl has been asked for, delivered or
# not; kill_tries: how many of those named SIGKILL.
stop_tries() { grep -c -- "exec $runner_pod -c runner -- sh -c pid=" "$fake/kubectl.log" || true; }
kill_tries() { grep -c -- 'kill -KILL' "$fake/kubectl.log" || true; }
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  keep_timer_readings "$tmp/timer-unreach"
  NS=$ns
  set_run "$unreach_run"
  mkdir -p "$RUN_DIR/logs" "$unreach_dir"
  self=$BASHPID
  self_start=$(proc_start "$self")
  # The guard's 2 s between tries and the wait's 15 s poll are fast sleeps, and the wait reads
  # its clock on FAKE_DIR/clock, which only those sleeps move (keep_timer_readings): each stage
  # of its stop takes one poll, no assertion counts a spin, and none waits a real second. Three
  # seconds of grace, so the bound is one poll wide.
  printf '%s\n' "$clock_start" >"$fake/clock"
  export FAKE_FAST_SLEEP="2 15"
  RUNNER_STOP_GRACE_SECONDS=3
  export FAKE_RUNNER_EXEC_FAIL=$unreach_fail
  # The deadline has passed and the runner pod is gone: no TERM leaves this pod, and the job's
  # .rc cannot be read either.
  rm -f -- "$fake/runner-stops" "$fake/runner-kills"
  : >"$unreach_fail"
  (
    rc=0
    runner_wait step-unreach 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait past its deadline had not ended at the CI step's deadline while every exec of the runner pod failed: it polls for an exit status nothing can record, and its step never returns"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no TERM reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  # By the wait's own clock (timer_now): its TERM fell due at its deadline, the start (0 s), and
  # it gave up at its first reading a grace or more past that, when no TERM had left this pod.
  armed=$(armed_after "wait step-unreach start" "wait step-unreach poll" 0) ||
    fail "that wait did not take its deadline, 0 s, as when its TERM fell due, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-unreach unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its TERM at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the TERM fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "that wait recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  # The TERM lands and the pod goes away with it (FAKE_RUNNER_EXEC_FAIL_AT_STOP): the SIGKILL
  # its grace then calls for reaches nothing, and a second grace past the TERM ends the wait.
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-polls"
  export FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL_AT_STOP=1
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-termed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose TERM was the last exec the runner pod answered had not ended at the CI step's deadline: it polls for an exit status the SIGKILL it cannot send would have made"
  grep -qx 'step-termed' "$fake/runner-stops" ||
    fail "that wait sent no TERM at its deadline, so this case never reached the pod going away: $(cat "$unreach_out")"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although no SIGKILL reached the job and no exit status was read: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  # By the wait's own clock: the SIGKILL fell due a grace after the TERM left, and the wait gave
  # up at its first reading a grace or more past that, when no SIGKILL had left this pod.
  armed=$(armed_after "wait step-termed sent" "wait step-termed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not take the SIGKILL as due $RUNNER_STOP_GRACE_SECONDS s after its TERM left, by its own clock: $armed"
  lags=$(ends_at_bound "wait step-termed unsent" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give up on its SIGKILL at its first reading $RUNNER_STOP_GRACE_SECONDS s or more past when the SIGKILL fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one attempt its second grace leaves room for: $(cat "$unreach_out")"
  grep -qF 'runner pod' "$unreach_out" ||
    fail "that wait's note does not name the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_STOP FAKE_RUNNER_EXEC_FAIL_AT_STOP
  # The SIGKILL lands and the pod goes away with it (FAKE_RUNNER_EXEC_FAIL_AT_KILL): the job
  # records the exit status that SIGKILL makes it record, and no exec of the runner answers
  # after it, so no read of the wait's can ever bring that exit status back. The last of the
  # three bounds ends the wait one grace past the SIGKILL; with none the wait polls for ever
  # for a .rc nothing can hand it. Here the grace is three of the wait's 15 s polls wide, so
  # what the wait waits out is that grace and not a poll: a wait that kept no bound of its own
  # would end at its first poll after the SIGKILL, 30 s short of the grace by its own clock.
  RUNNER_STOP_GRACE_SECONDS=45
  export FAKE_RC_UNTIL_KILL=1 FAKE_RUNNER_EXEC_FAIL_AT_KILL=1
  rm -f -- "$unreach_fail" "$fake/runner-stops" "$fake/runner-kills" "$fake/rc-kill-polls"
  kills=$(kill_tries)
  (
    rc=0
    runner_wait step-killed 0 "$RUN_DIR/logs" "$self" "$self_start" >"$unreach_print" 2>"$unreach_out" || rc=$?
    printf '%s\n' "$rc" >"$unreach_rc"
  ) &
  waiter=$!
  stop_watchdog "$waiter"
  wait "$waiter" 2>/dev/null || true
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "the wait whose SIGKILL was the last exec the runner pod answered had not ended at the CI step's deadline: it polls on for an exit status no read of that pod can bring back"
  grep -qx 'step-killed' "$fake/runner-kills" ||
    fail "that wait sent no SIGKILL, so this case never reached the pod going away with it: $(cat "$unreach_out")"
  # By the wait's own clock: the end fell due a grace after the SIGKILL left, and the wait ended at
  # its first reading at or past that, and at none before it.
  armed=$(armed_after "wait step-killed sent" "wait step-killed poll" "$RUNNER_STOP_GRACE_SECONDS") ||
    fail "that wait did not give the killed job $RUNNER_STOP_GRACE_SECONDS s after its SIGKILL to record an exit status, by its own clock: $armed"
  [ "$(cat "$unreach_rc")" != 0 ] ||
    fail "that wait ended with status 0 although it read no exit status after the SIGKILL it sent: $(cat "$unreach_out")"
  [ ! -s "$unreach_print" ] ||
    fail "that wait printed '$(cat "$unreach_print")', which its caller reads as the job's exit status"
  lags=$(ends_at_bound "wait step-killed poll signal=none" 0) ||
    fail "that wait did not end at its first reading at or past a grace after its SIGKILL (seconds past it at each poll, by its own clock: $lags): it ended inside the grace, bounding nothing, or polled on past it: $(cat "$unreach_out")"
  [ "$(($(kill_tries) - kills))" = 1 ] ||
    fail "that wait asked for $(($(kill_tries) - kills)) SIGKILL(s), not the one a job that ignored the TERM gets: $(cat "$unreach_out")"
  grep -qF 'no exit status was read from the runner pod' "$unreach_out" ||
    fail "that wait's note does not say that no exit status was read from the runner pod it could not reach: $(cat "$unreach_out")"
  unset FAKE_RC_UNTIL_KILL FAKE_RUNNER_EXEC_FAIL_AT_KILL
  # The disk watcher's stops below are judged on the real clock: a watcher that leaves on its TERM
  # ends them at once.
  rm -f -- "$unreach_fail" "$fake/clock"
  # The disk watcher's TERM, between an act that failed and its next nap: the watcher took the
  # act's answer (the lock is this run's, the kill never left this pod), recorded the step
  # failed and went back to polling, and the TERM there leaves it without a second act --
  # instead of a watcher that polls on until pg_disk_watch_stop kills it at its bound.
  export FAKE_PG_DF_SEQ=$fake/df-seq FAKE_RC_UNTIL_STOP=1
  df_seq "$pg_size $pg_used_high $pg_free_high"
  rm -f -- "$fake/runner-stops" "$unreach_dir/step-failed.json"
  : >"$unreach_fail"
  stops=$(stop_tries)
  # The watcher's first 30 s nap is a fast one and the next holds until a signal ends it
  # (FAKE_SLEEP_HOLD), so the act below is its only one, however long the box takes to send the
  # TERM: a watcher that took the TERM leaves from the nap it ends, and one that lost it naps on
  # until pg_disk_watch_stop kills it at its bound and says so.
  : >"$fake/sleep.log"
  export FAKE_FAST_SLEEP="2 30" FAKE_SLEEP_HOLD=30
  pg_disk_watch pgterm "$unreach_dir" step-pgterm "$unreach_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgterm
  watcher=$PG_DISK_WATCHER
  until [ -f "$unreach_dir/step-failed.json" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$unreach_dir/step-failed.json" ] ||
    fail "the watcher ended before it recorded the step failed, so no TERM of this case lands after an act that failed: $(cat "$unreach_out")"
  PG_DISK_STOP_SECONDS=5
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent between the watcher's failed act and its next nap: $(cat "$unreach_stop")"
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM between its failed act and its next nap was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  jq -e '[.reasons[] | select(.kind == "pg_disk")] | length == 1' "$unreach_dir/step-failed.json" >/dev/null 2>&1 ||
    fail "the watcher recorded $(jq -r '[.reasons[] | select(.kind == "pg_disk")] | length' "$unreach_dir/step-failed.json" 2>/dev/null) pg_disk failure(s), not the one it records however many polls the stop takes: $(cat "$unreach_dir/step-failed.json" 2>/dev/null)"
  [ "$(($(stop_tries) - stops))" = 1 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kills of its job, not the one act it made before the TERM: it acted again after it"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher recorded a TERM as delivered although every exec of the runner pod failed: $(cat "$fake/runner-stops")"
  # The disk watcher's TERM, this time while it is inside its read of the volume: the read is a
  # foreground exec, so the trap runs only once that read is over, and the watcher leaves there
  # without acting at all. The step it watched has ended, so however low the volume reads --
  # under the threshold at every reading here -- it records no failure, stops no runner job and
  # stops no browser typing, and pg_disk_watch_stop returns well inside its bound.
  # FAKE_PG_DF_DELAY holds that one exec open until this case lets it answer; the watcher's
  # 30 s poll is a fast sleep, so the read it waits in is all it waits in.
  unset FAKE_SLEEP_HOLD
  export FAKE_PG_DF_DELAY=60 FAKE_FAST_SLEEP="2 30"
  rm -f -- "$unreach_fail" "$fake/pg-df-started" "$fake/pg-df-go" "$fake/runner-stops" "$fake/runner-kills"
  df_seq "$pg_size $pg_used_high $pg_free_high"
  mkdir -p "$unreach_read_dir"
  # A step with browser typing: a watcher that acted would stop that job too, and both stops
  # would be in runner-stops and in the kubectl log.
  TYPING=1
  stops=$(stop_tries)
  pg_disk_watch pgread "$unreach_read_dir" step-pgread "$unreach_read_dir/.pg-disk.jsonl" "$self" "$self_start" 2>"$unreach_out" &
  PG_DISK_WATCHER=$! PG_DISK_WATCH_STEP=pgread
  watcher=$PG_DISK_WATCHER
  until [ -f "$fake/pg-df-started" ] || ! kill -0 "$watcher" 2>/dev/null; do sleep 0.05; done
  [ -f "$fake/pg-df-started" ] ||
    fail "the watcher ended before its read of the volume began, so no TERM of this case lands inside one: $(cat "$unreach_out")"
  # This case sends the watcher's TERM itself, while the watcher is inside that read, and only
  # then lets the read answer, so the TERM lands inside the read however slow the box is.
  # pg_disk_watch_stop then sends its own TERM, which finds the watcher leaving or gone, and waits
  # for it to go.
  kill -TERM "$watcher"
  : >"$fake/pg-df-go"
  PG_DISK_STOP_SECONDS=30
  stop_watchdog "$watcher"
  pg_disk_watch_stop 2>"$unreach_stop"
  stop_watchdog_end
  [ ! -f "$fake/stop-late" ] ||
    fail "pg_disk_watch_stop had not returned at the CI step's deadline after the TERM it sent while the watcher was inside its read of the volume: $(cat "$unreach_stop")"
  # A watcher that lost that TERM polls on, its naps fast, until pg_disk_watch_stop kills it at
  # its bound and says so (below).
  ! grep -qF 'so it was killed' "$unreach_stop" ||
    fail "pg_disk_watch_stop had to kill the watcher at its bound: the TERM that landed inside its read of the volume was lost: $(cat "$unreach_stop")"
  ! kill -0 "$watcher" 2>/dev/null ||
    fail "the disk watcher still runs after pg_disk_watch_stop returned: $(cat "$unreach_out")"
  [ ! -f "$unreach_read_dir/step-failed.json" ] ||
    fail "the watcher recorded the step failed although its TERM landed inside the volume read it would have acted on: $(cat "$unreach_read_dir/step-failed.json")"
  [ "$(($(stop_tries) - stops))" = 0 ] ||
    fail "the watcher asked for $(($(stop_tries) - stops)) kill(s) of a job although its TERM landed inside its volume read: $(cat "$unreach_out")"
  [ ! -s "$fake/runner-stops" ] ||
    fail "the watcher stopped the step's loadgen run or its browser typing after a TERM that landed inside its volume read: $(cat "$fake/runner-stops")"
  [ ! -f "$unreach_read_dir/browsertype.txt" ] ||
    fail "the watcher stopped the step's browser typing after a TERM that landed inside its volume read"
  unset FAKE_PG_DF_DELAY
)
rm -f -- "$unreach_fail"
# A whole step command whose runner pod goes away once its loadgen run has started: it ends
# non-zero within its bound, and nothing of that run renews the lock after it has.
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
# The heartbeat up started is held in its first period; the step below starts one whose 60 s is a
# fast sleep, so the periods this case waits out cost it no clock.
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -TERM -- "-$unreach_hb" 2>/dev/null || true
until ! kill -0 "$unreach_hb" 2>/dev/null; do sleep 0.05; done
# Two bounds the test can reach: the slack the wait gives the loadgen
# run over the bound that run was started with, and the grace each step of its stop gets.
# Everything else -- the parse, the lock, the run's daemons, the step's shell and its EXIT trap
# -- is the step command's own.
# The step's waits keep their clock's readings in timer-step and read FAKE_DIR/clock,
# which only the wait's fast 15 s polls move
# while the step runs. The slack of 9 s makes the wait's deadline 60 s (30 s of warm-up, the 1 s
# window, 20 s of grace and the slack), the reading of its fifth poll (0, 15, 30, 45, 60 s), so its
# TERM falls due at a reading of its own and the grace after it is judged from there.
cat >"$tmp/step-bounded.sh" <<EOF
source "$cluster"
RUNNER_RUN_SLACK_SECONDS=9
RUNNER_STOP_GRACE_SECONDS=3
timer_now() { NOW=\$(<"\$FAKE_DIR/clock"); printf '%s %s\n' "\$*" "\$NOW" >>"$tmp/timer-step"; }
main "\$@"
EOF
rm -f -- "$tmp/timer-step"
rm -f -- "$fake/runner-starts" "$fake/runner-stops" "$fake/rc-polls"
printf '%s\n' "$clock_start" >"$fake/clock"
# The pod goes away once the load runs in it (FAKE_RUNNER_EXEC_FAIL_AT_START), which is when a
# step has nothing but this wait left. The step's heartbeat is gated as in (o) until its pid is
# read below: with fast periods it could otherwise stop, and take its pidfile with it, as soon as
# the step command has ended. The disk watcher's 30 s nap is a real one, which the step's EXIT
# trap ends. The stop in that trap (pg_disk_watch_stop) takes 20 real 0.05 s naps first, which
# leave FAKE_DIR/clock unchanged. Only its fast 1 s naps after that advance the fake clock.
# If the watcher ignores TERM and nothing else advances the clock, poll 321 reaches the 300 s
# bound, or reading 322 including the TERM. The first poll precedes all 320 naps.
# The test then fails below by name. A frozen clock would leave the stop polling until the CI
# step's deadline.
FAKE_RC_UNTIL_STOP=1 FAKE_RUNNER_EXEC_FAIL=$unreach_fail FAKE_RUNNER_EXEC_FAIL_AT_START=1 FAKE_FAST_SLEEP="1 15 60" \
  FAKE_SLEEP_GATE=$fake/root-unreach-step.gate \
  bash "$tmp/step-bounded.sh" step --namespace "$ns" unreach 1 --duration 1s >"$unreach_step" 2>&1 &
unreach_pid=$!
until grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null || ! kill -0 "$unreach_pid" 2>/dev/null; do sleep 0.05; done
grep -q '^step-unreach ' "$fake/runner-starts" 2>/dev/null ||
  fail "the step command ended before it started its loadgen run, so no runner pod of it went away: $(cat "$unreach_step")"
stop_watchdog "$unreach_pid"
unreach_step_rc=0
wait "$unreach_pid" 2>/dev/null || unreach_step_rc=$?
stop_watchdog_end
rm -f -- "$fake/clock"
[ ! -f "$fake/stop-late" ] ||
  fail "the step command had not ended at the CI step's deadline, with a runner pod that answers no exec: it waits for an exit status nothing can record, and its heartbeat renews the lock while no load runs: $(cat "$unreach_step")"
((unreach_step_rc != 0)) ||
  fail "the step command exited 0 although its runner job was never stopped and gave no exit status: $(cat "$unreach_step")"
# By the step's own clock: its wait gave up on its TERM at its first reading a grace or more past
# when the TERM fell due, and the stop of its disk watcher, in its EXIT trap, ended with every
# reading of its clock still short of its deadline: the watcher left on its TERM.
timer_readings=$tmp/timer-step
lags=$(ends_at_bound "wait step-unreach unsent" 3) ||
  fail "the step's wait did not give up on its TERM at its first reading 3 s or more past when it fell due (seconds past it at each try, by its own clock: $lags): $(cat "$unreach_step")"
grep -q '^stop unreach term ' "$timer_readings" ||
  fail "the step's EXIT trap read no clock of pg_disk_watch_stop, so it stopped no disk watcher: $(cat "$unreach_step")"
lags=$(timer_lags "stop unreach poll" | tr '\n' ' ')
! timer_lags "stop unreach poll" | awk '$1 >= 0 { found = 1 } END { exit !found }' ||
  fail "the stop of the step's disk watcher reached its deadline (seconds past it at each reading of its own clock: $lags), so the watcher did not leave on its TERM: $(cat "$unreach_step")"
# The heartbeat ends with the command, as (o) has it for a run whose command is gone: the lock
# it renewed every 60 s is renewed no more, so it ages and up calls it stale.
unreach_hb=$(<"$LOADTEST_CLUSTER_ROOT/$unreach_run/heartbeat.pid")
kill -0 "$unreach_hb" 2>/dev/null ||
  fail "the heartbeat the step started (pid $unreach_hb) is not running, though the gate holds it in its first period: $(cat "$LOADTEST_CLUSTER_ROOT/$unreach_run/logs/heartbeat.log")"
unreach_patches=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
: >"$fake/root-unreach-step.gate"
# As in (o): once no process of the heartbeat's session is left, nothing of the run can patch the
# lock again, so the count below is final.
wait_for "the heartbeat the step started (pid $unreach_hb) and every process of its session to end, the step command having ended" \
  session_gone "$unreach_hb"
unreach_patches_after=$(grep -c "patch configmap dispatch-loadtest-lock" "$fake/kubectl.log" || true)
[ "$unreach_patches_after" = "$unreach_patches" ] ||
  fail "the lock was patched $((unreach_patches_after - unreach_patches)) more times after the step command ended: the copy's lock never ages, so no other worker may take it"
rm -f -- "$unreach_fail"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
pass "a runner pod that stops answering exec bounds the wait past its deadline, after its TERM, after the SIGKILL it could not send and after the SIGKILL the pod took before it went, each end naming the runner pod and giving no exit status, so the step command ends and its heartbeat stops renewing the lock, while a TERM between the disk watcher's failed act and its next nap leaves it without a second act, and one inside its read of the volume leaves it without acting at all"

# (ff) A daemon's start that a loaded machine holds. start_daemon gave a daemon 50 naps of 0.1 s to
# write its pidfile and then refused, "the heartbeat daemon did not start", though the daemon was
# still starting: on a loaded machine the heartbeat's start took longer than that, and the case
# whose up it was failed for it. Here the fake jq holds each daemon before its pidfile until the
# shell that started it has napped FAKE_DAEMON_START_NAPS more times, of any length (naps.log), or
# has gone, so a wait that counts its naps refuses the daemon at any count below that, however fast
# or slow the machine is, and one that waits for the pidfile takes it; the naps are fast ones
# (FAKE_FAST_SLEEP=0.1). A daemon that ends without writing its pidfile -- here one whose run has
# no state.json, which use_run refuses -- ends that wait, which then names the daemon's end without
# a shell error for the /proc entry that is gone. And a shell with job control on (as
# SHELLOPTS=monitor or a sourcing interactive shell gives it) still starts a daemon that lives: its
# background job leads a process group of its own, so setsid would fork, and a wait that took the
# exiting launcher for the daemon would call a live daemon ended. Those two starts are judged by
# start_daemon's naps as well (judged_start): once the fact it waits for holds, it may nap
# start_spare more times and no more, so no wall clock decides any part of this case.
ln -s -- ../jq-stand-in "$bin/jq"
hash -r
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-slowstart
readonly start_naps=100 start_spare=20
# Gated as in (o), and never opened: down below stops both daemons, and until then they stay in
# their first period.
FAKE_FAST_SLEEP=0.1 FAKE_DAEMON_START_NAPS=$start_naps FAKE_SLEEP_GATE=$fake/root-slowstart.gate \
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) ||
  fail "up gave up on a daemon whose start was held for $start_naps of start_daemon's naps, though it was still starting: $(cat "$tmp/out")"
slow_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
for daemon in heartbeat sampler; do
  grep -qxF -- "$daemon $slow_dir" "$fake/daemon-start-holds" 2>/dev/null ||
    fail "the fake jq held no start of the $daemon daemon of $slow_dir, so this case proved nothing of up's wait for it: $(cat "$fake/daemon-start-holds" 2>/dev/null)"
  released=$(awk -v d="$daemon" -v r="$slow_dir" '$1 == d && $2 == r { print $3 }' "$fake/daemon-start-releases" 2>/dev/null)
  [[ $released =~ ^[0-9]+$ ]] && ((released >= start_naps)) ||
    fail "the fake jq let the $daemon daemon's start go after '${released:-nothing}', not after $start_naps of start_daemon's naps: the hold did not hold"
  kill -0 "$(cat -- "$slow_dir/$daemon.pid" 2>/dev/null)" 2>/dev/null ||
    fail "the $daemon daemon up waited for is not running: $(cat "$slow_dir/logs/$daemon.log" 2>/dev/null)"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"

# naps_by PID: the naps the shell PID has taken through the fake sleep, of any length (naps.log).
naps_by() { awk -v p="$1" '$1 == p { n++ } END { print n + 0 }' "$fake/naps.log" 2>/dev/null || echo 0; }
# proc_live PID: PID is a process that has not ended (a zombie has).
proc_live() {
  local stat
  read -r stat 2>/dev/null <"/proc/$1/stat" || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}
# live_child PID TEXT: a live child of PID has a command line that holds TEXT.
live_child() {
  local kid
  for kid in $(cat /proc/"$1"/task/*/children 2>/dev/null); do
    proc_live "$kid" && tr '\0' ' ' 2>/dev/null <"/proc/$kid/cmdline" | grep -qF -- "$2" && return 0
  done
  return 1
}
# pidfile_live FILE: FILE names a live process.
pidfile_live() {
  local pid
  pid=$(cat -- "$1" 2>/dev/null) && [[ $pid =~ ^[0-9]+$ ]] && kill -0 "$pid" 2>/dev/null
}
# judged_start PID FACT...: waits on start_daemon, running in the background as PID, until it ends,
# and returns its status. Once FACT holds, start_daemon has nothing left to wait for, so after
# start_spare more naps of its own it is killed and the status is 124: its wait does not end on
# that fact. Each poll here is a real 0.05 s nap; what decides is start_daemon's own count.
judged_start() {
  local pid=$1 from="" rc=0
  shift
  while proc_live "$pid"; do
    if [ -z "$from" ] && "$@"; then from=$(naps_by "$pid"); fi
    if [ -n "$from" ] && (($(naps_by "$pid") - from > start_spare)); then
      kill -KILL "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      return 124
    fi
    sleep 0.05
  done
  wait "$pid" || rc=$?
  return "$rc"
}
# The daemon that ends first.
readonly dead_run=lt-20261122t000000-dead
mkdir -p "$LOADTEST_CLUSTER_ROOT/$dead_run/logs"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$dead_run"
  FAKE_FAST_SLEEP=0.1 start_daemon heartbeat
) 2>"$tmp/dead-start.err" &
dead_start=$!
# dead_daemon_ended: the daemon logged use_run's refusal, and no live child of the starting shell
# runs it any more.
dead_daemon_ended() {
  grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" 2>/dev/null &&
    ! live_child "$dead_start" "_heartbeat --namespace $ns --run $dead_run"
}
dead_rc=0
judged_start "$dead_start" dead_daemon_ended || dead_rc=$?
((dead_rc != 124)) ||
  fail "start_daemon napped $start_spare more times after its daemon had ended without writing its pidfile: its wait does not end on the daemon's end: $(cat "$tmp/dead-start.err")"
((dead_rc != 0)) || fail "start_daemon returned 0 for a daemon that ended without writing its pidfile"
grep -qF "the heartbeat daemon ended before this command saw its pidfile name it running" "$tmp/dead-start.err" ||
  fail "start_daemon's refusal of a daemon that ended does not name its end: $(cat "$tmp/dead-start.err")"
! grep -q 'No such file' "$tmp/dead-start.err" ||
  fail "start_daemon's check of a daemon that had gone printed the shell's error for its /proc entry: $(cat "$tmp/dead-start.err")"
grep -qF "no $LOADTEST_CLUSTER_ROOT/$dead_run/state.json" "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log" ||
  fail "the daemon did not end where this case ends it, at use_run's refusal of a run with no state.json: $(cat "$LOADTEST_CLUSTER_ROOT/$dead_run/logs/heartbeat.log")"
# The shell with job control on, starting a daemon whose run has the state.json it needs. Its
# heartbeat is gated as in (o), and never opened: it stays in its first period until it is killed
# below.
readonly monitor_run=lt-20261122t000000-0b0e
monitor_dir=$LOADTEST_CLUSTER_ROOT/$monitor_run
mkdir -p "$monitor_dir/logs"
jq -n --arg ns "$ns" '{namespace: $ns}' >"$monitor_dir/state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
  source "$cluster"
  NS=$ns
  set_run "$monitor_run"
  set -m
  FAKE_FAST_SLEEP=0.1 FAKE_SLEEP_GATE=$fake/root-slowstart.gate start_daemon heartbeat
) 2>"$tmp/monitor-start.err" &
monitor_start=$!
monitor_rc=0
judged_start "$monitor_start" pidfile_live "$monitor_dir/heartbeat.pid" || monitor_rc=$?
((monitor_rc != 124)) ||
  fail "start_daemon with job control on napped $start_spare more times after its daemon had written its pidfile and was running: $(cat "$tmp/monitor-start.err")"
((monitor_rc == 0)) ||
  fail "start_daemon with job control on refused a daemon it had started: $(cat "$tmp/monitor-start.err")"
monitor_hb=$(cat -- "$monitor_dir/heartbeat.pid" 2>/dev/null) && kill -0 "$monitor_hb" 2>/dev/null ||
  fail "the heartbeat start_daemon started with job control on is not running: $(cat "$monitor_dir/logs/heartbeat.log" 2>/dev/null)"
kill -TERM -- "-$monitor_hb" 2>/dev/null || true
pass "up waits for each daemon until it writes its pidfile, however many naps its start is held for, start_daemon ends non-zero, naming the daemon's end, once a daemon has ended without writing it, and a shell with job control on starts a daemon that lives"
rm -- "$bin/jq"
hash -r

}

part_rollout() {
# ---- rollout keeps the replicas and the database ---------------------------------------------------

# The commit the replay-mix --rollout-at arm rolls Dispatch to: a 40-hex commit of its own, whose
# image the fake registry resolves to a digest.
local commit_roll=dddddddddddddddddddddddddddddddddddddddd

reset_fake
echo '400000 100000' >"$fake/cpu.max"
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up applies the dispatch Deployment under RollingUpdate maxSurge 1 maxUnavailable 0, so a roll in
# place keeps a replica and the clone's connections through it, unlike Recreate.
awk '/^# dispatch.yaml:/ { d = 1 } d && /^kind: Deployment$/ { dep = 1 }
  dep && /type: RollingUpdate/ { ru = 1 } dep && /maxSurge: 1/ { ms = 1 } dep && /maxUnavailable: 0/ { mu = 1 }
  END { exit !(ru && ms && mu) }' "$fake/applied.yaml" ||
  fail "up's dispatch Deployment is not RollingUpdate maxSurge 1 maxUnavailable 0"

base=$(wc -l <"$fake/kubectl.log")
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout exited $RC: $(cat "$tmp/out")"
new_image=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] ||
  fail "rollout did not record the new dispatch commit: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
# The roll in place: the Deployment's render applied at its replica with the new image, then a wait
# on its rollout.
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $new_image" <<<"$dep" && grep -qx '  replicas: 1' <<<"$dep"; } ||
  fail "rollout did not apply dispatch at its one replica with the image $new_image: $dep"
set_at=$(awk -v b="$base" 'NR > b && / apply --server-side / { n = NR } END { print n }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] ||
  fail "rollout did not wait for the Deployment to finish rolling after it applied the image"
# Keeps the replicas: rollout never scales Dispatch to zero, unlike redeploy's scale to 0 and reset.
! grep -q -- 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" ||
  fail "rollout scaled Dispatch to 0, which drops its replica and the clone's connections"
# Keeps the database: rollout runs no reset, so it writes no reset log and recreates no database.
[ -z "$(find "$run_dir/logs" -name 'rollout-*' 2>/dev/null)" ] || fail "rollout wrote a reset log"
! grep -qiE 'create database|drop database' "$fake/kubectl.log" || fail "rollout reset the copy's database"
grep -qF "Dispatch rolled to $new_image (commit $commit_roll)" "$tmp/out" ||
  fail "rollout did not report the roll: $(cat "$tmp/out")"
pass "rollout keeps the replicas and the database: it applies Dispatch's render with the new image at its replicas and waits for the RollingUpdate, with no scale to zero and no reset"
}

part_runner_job() {
# ---- the runner is a Job -------------------------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-job
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run

# The runner manifest up created is a batch/v1 Job named runner with backoffLimit 0, restartPolicy
# Never, activeDeadlineSeconds 43200 and no ttlSecondsAfterFinished. Only the runner Job is created
# (the lock's create goes to lock.json), so created.yaml holds it alone.
grep -qx 'apiVersion: batch/v1' "$fake/created.yaml" || fail "the runner manifest is not batch/v1: $(cat "$fake/created.yaml")"
grep -qx 'kind: Job' "$fake/created.yaml" || fail "the runner manifest is not a Job"
grep -qE '^  name: runner$' "$fake/created.yaml" || fail "the runner Job is not named runner"
grep -qE '^  backoffLimit: 0$' "$fake/created.yaml" || fail "the runner Job has no backoffLimit 0"
grep -qE '^ +restartPolicy: Never$' "$fake/created.yaml" || fail "the runner Job's pod has no restartPolicy Never"
grep -qE '^ +activeDeadlineSeconds: 43200$' "$fake/created.yaml" || fail "the runner Job has no activeDeadlineSeconds 43200"
! grep -qE '^ +ttlSecondsAfterFinished:' "$fake/created.yaml" || fail "the runner Job sets ttlSecondsAfterFinished, so its pod would go before down deletes it"
! grep -qE '^ +serviceAccountName:' "$fake/created.yaml" || fail "the runner Job names a serviceAccountName"
grep -qE '^ +automountServiceAccountToken: false$' "$fake/created.yaml" || fail "the runner Job's pod does not keep automountServiceAccountToken false"

# up resolved the Job's one generated pod and recorded it; it waited for the pod by its label and
# read the name once.
grep -qF -- "wait --for=condition=Ready pod -l job-name=runner" "$fake/kubectl.log" ||
  fail "up did not wait for the runner Job's pod by its label"
grep -qF -- "get pod -l job-name=runner -o jsonpath=" "$fake/kubectl.log" ||
  fail "up did not read the runner Job's pod name by its label"
[ "$(jq -r '.runner_pod // ""' "$run_dir/state.json")" = "$runner_pod" ] ||
  fail "up did not record the runner Job's pod in state.json: $(jq -c .runner_pod "$run_dir/state.json")"

# A step so there are execs and copies into the runner, each of which names the resolved pod and
# none the bare literal "runner".
run_cluster seed --namespace "$ns"
((RC == 0)) || fail "seed exited $RC: $(cat "$tmp/out")"
run_cluster step --namespace "$ns" smoke 1 --duration 1m
((RC == 0)) || fail "step exited $RC: $(cat "$tmp/out")"
grep -q -- "exec $runner_pod -c runner" "$fake/kubectl.log" ||
  fail "no exec of the part named the resolved runner pod $runner_pod"
grep -q -- "cp $run_dir/loadgen $runner_pod:/work/loadgen" "$fake/kubectl.log" ||
  fail "no cp of the part named the resolved runner pod $runner_pod"
! grep -qE -- "exec (-i )?runner -c runner" "$fake/kubectl.log" ||
  fail "a call named the runner pod by the old literal: $(grep -nE -- 'exec (-i )?runner -c runner' "$fake/kubectl.log" | head -n1)"
! grep -qE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" ||
  fail "a cp named the runner pod by the old literal: $(grep -nE -- 'cp [^ ]+ runner:/work' "$fake/kubectl.log" | head -n1)"

# down deletes the Job with --cascade=foreground, so its generated pod goes with it.
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down exited $RC: $(cat "$tmp/out")"
grep -qE -- "delete jobs -l dispatch-loadtest/run=$run .*--cascade=foreground" "$fake/kubectl.log" ||
  fail "down did not delete the runner Job with --cascade=foreground: $(grep -- 'delete jobs' "$fake/kubectl.log" || echo none)"
[ ! -f "$fake/lock.json" ] || fail "down left the lock"

# A Job that lists two pods for the label makes up refuse, naming both.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-runner-two
printf '%s\n%s\n' "$runner_pod" runner-abc12 >"$fake/runner-pods"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up accepted a runner Job with two pods"
{ grep -qF "$runner_pod" "$tmp/out" && grep -qF runner-abc12 "$tmp/out"; } ||
  fail "up's refusal of a two-pod runner Job does not name both pods: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
pass "the runner is a Job of one pod: up applies a batch/v1 Job with backoffLimit 0, restartPolicy Never, activeDeadlineSeconds 43200 and no ttlSecondsAfterFinished, resolves and records its one generated pod, every exec and cp names that pod, down deletes the Job with --cascade=foreground, and a Job of two pods makes up refuse naming both"
}

# cloudsql_args: up --database cloudsql naming a database outside the pod by address and login: its
# host and instance, the Secret whose keys user and password are its login, the production address
# the guard refuses and the instance-name prefix it requires. The password lives only in that
# Secret, never a cluster.sh flag; the sentinel below stands in for it so a part can prove no
# recorded command line holds it.
readonly cloudsql_secret=scratch1 cloudsql_prod_addr=10.0.0.9 cloudsql_prefix=loadtest-clone-
readonly cloudsql_host=10.9.9.9 cloudsql_instance=loadtest-clone-1
readonly cloudsql_pw='p@ss w/ord'"'"'!'
cloudsql_args=(--database cloudsql --db-host "$cloudsql_host" --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret"
  --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix")
# The database's DSN parts as the runner pod carries them (values and secretKeyRef env). The fake
# runner's sh composes the guard DSN and the run's pg-url from them, so the parts that drive a run
# set them; DSN_PASSWORD is cloudsql_pw, whose @, space, / and single quote the composed URL must
# percent-encode.
readonly -a dsn_sentinel_env=("DSN_HOST=$cloudsql_host" DSN_PORT=5432 DSN_USER=copyuser "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=require "DSN_INSTANCE=$cloudsql_instance")

part_cloudsql_up() {
# ---- up --database cloudsql with a passing guard --------------------------------------------------

local secret_refs
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-up
export "${dsn_sentinel_env[@]}"
# The database's address may not be production's, and the pod's run takes no outside flag.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --database cloudsql --db-host "$cloudsql_prod_addr" \
  --db-instance "$cloudsql_instance" --db-login-secret "$cloudsql_secret" --prod-address "$cloudsql_prod_addr" --instance-prefix "$cloudsql_prefix"
{ ((RC != 0)) && grep -qF -- "--db-host $cloudsql_prod_addr is production's address" "$tmp/out"; } ||
  fail "up took production's address as --db-host: $(cat "$tmp/out")"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-host "$cloudsql_host"
{ ((RC != 0)) && grep -qF -- "--db-host is only for --database cloudsql" "$tmp/out"; } ||
  fail "up on the pod took --db-host: $(cat "$tmp/out")"
no_create || fail "up created something before refusing the database's flags"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on
((RC == 0)) || fail "up --database cloudsql with a passing guard exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up's --dispatch-env: kept in state.json and set on the Dispatch Deployment it applies at 0.
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}' "$run_dir/state.json" >/dev/null ||
  fail "up did not record its --dispatch-env in state.json: $(jq -c .dispatch_env "$run_dir/state.json")"
grep -qF -- 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on' "$fake/kubectl.log" ||
  fail "up did not set its --dispatch-env on the Dispatch Deployment: $(grep -F 'set env' "$fake/kubectl.log")"

# No Postgres pod: postgres.yaml was never applied, so no Postgres StatefulSet.
! grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "up --database cloudsql applied the Postgres StatefulSet"
# The target guard ran in the runner before Dispatch was ever scaled above 0.
[ -s "$fake/guard-runs" ] || fail "up --database cloudsql ran no target guard in the runner"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "the guard call is not loadgen copy -check-target -target cloudsql: $(cat "$fake/guard-runs")"
grep -q -- "-prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix" "$fake/guard-runs" ||
  fail "the guard call names no -prod-address and -instance-prefix: $(cat "$fake/guard-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF -- '-instance "$DSN_INSTANCE"' "$fake/guard-runs" || fail "the guard call does not take the instance from the runner's env: $(cat "$fake/guard-runs")"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "up --database cloudsql scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"

# The Dispatch Deployment is applied at 0 replicas and composes DATABASE_URL in its own command
# from the address as values and the login Secret's two keys as secretKeyRef env.
awk '/^# dispatch.yaml:/ { d = 1 } d && /^kind: Deployment$/ { dep = 1 }
  dep && /replicas: 0/ { r = 1 } END { exit !(dep && r) }' "$fake/applied.yaml" ||
  fail "up did not apply the Dispatch Deployment at 0 replicas"
grep -q 'command: \[/bin/sh, -ec\]' "$fake/applied.yaml" || fail "the Dispatch container does not compose DATABASE_URL in its own command"
grep -q 'exec /usr/local/bin/envoy-dispatch' "$fake/applied.yaml" || fail "the Dispatch command does not exec envoy-dispatch after composing the DSN"
grep -A1 -- '- name: DSN_HOST' "$fake/applied.yaml" | grep -qF "value: \"$cloudsql_host\"" || fail "the Dispatch Deployment does not take the database's host as a value"
for key in user password; do
  grep -qE "key: $key$" "$fake/applied.yaml" || fail "the Dispatch Deployment has no secretKeyRef for key $key"
done
[ "$(grep -c -- "name: $cloudsql_secret$" "$fake/applied.yaml")" -ge 2 ] ||
  fail "the Dispatch Deployment's login env do not both read the Secret $cloudsql_secret"
# The Secrets the manifests read: a secretKeyRef's or envFrom secretRef's name, and a secret
# volume's secretName. The file store's bucket, gs://dispatch-copy-files, is no Secret.
secret_refs=$(awk '{ indent = match($0, /[^ ]/) - 1 }
  ref && indent <= ref_indent { ref = 0 }
  ref && $1 == "name:" { gsub(/"/, "", $2); print $2 }
  /^ *(- )?(secretKeyRef|secretRef):$/ { ref = 1; ref_indent = indent }
  $1 == "secretName:" { gsub(/"/, "", $2); print $2 }' "$fake/applied.yaml" "$fake/created.yaml")
grep -qxF -- "$cloudsql_secret" <<<"$secret_refs" || fail "the manifests' Secret references do not name the login Secret $cloudsql_secret, so their reading is broken: $secret_refs"
! grep -q '^dispatch-copy-' <<<"$secret_refs" || fail "a manifest still reads an INFRA-7289 Secret dispatch-copy-*: $(grep '^dispatch-copy-' <<<"$secret_refs" | sort -u | tr '\n' ' ')"
# The runner Job reads the same login and takes the instance and TLS mode as values.
grep -A1 -- '- name: DSN_INSTANCE' "$fake/created.yaml" | grep -qF "value: \"$cloudsql_instance\"" || fail "the runner Job does not carry the instance"
grep -A1 -- '- name: DSN_SSLMODE' "$fake/created.yaml" | grep -qF 'value: require' || fail "the runner Job does not carry sslmode require"
# state.json records the mode and the database, not the password (which cluster.sh never holds).
[ "$(jq -r .database "$run_dir/state.json")" = cloudsql ] || fail "state.json does not record database cloudsql"
[ "$(jq -r '[.cloudsql.host, .cloudsql.port, .cloudsql.instance, .cloudsql.login_secret] | join(" ")' "$run_dir/state.json")" = "$cloudsql_host 5432 $cloudsql_instance $cloudsql_secret" ] ||
  fail "state.json does not record the database: $(jq -c .cloudsql "$run_dir/state.json")"
! grep -qF -- "$cloudsql_pw" "$run_dir/state.json" || fail "state.json holds the Secret's password"
# No recorded command line of cluster.sh holds the Secret's password value.
! grep -qF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null ||
  fail "a recorded kubectl command line holds the Secret's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the cloudsql run exited $RC: $(cat "$tmp/out")"
pass "up --database cloudsql names the database by address and login: it refuses production's address, applies no Postgres StatefulSet, runs the target guard in the runner, applies Dispatch at 0 replicas with the login Secret's secretKeyRefs and a command that composes DATABASE_URL, sets and records its --dispatch-env, and holds no part of the Secret's password on any command line"
}

part_own_names() {
# ---- a run with a name of its own: its own lock and object names, beside another run --------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-own-names
export "${dsn_sentinel_env[@]}"
# A bad name and an in-cluster database are refused before anything is made.
for bad in Own7 own7- "$(printf 'a%.0s' {1..31})"; do
  LOADTEST_RUN_NAME=$bad run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
  { ((RC != 0)) && grep -qF "LOADTEST_RUN_NAME '$bad' is not" "$tmp/out"; } || fail "up took LOADTEST_RUN_NAME '$bad': exit $RC: $(cat "$tmp/out")"
done
LOADTEST_RUN_NAME=own7 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
{ ((RC != 0)) && grep -qF 'a run with a name of its own (LOADTEST_RUN_NAME own7) takes --database cloudsql' "$tmp/out"; } ||
  fail "up took a run with a name of its own on the in-cluster database: exit $RC: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a run's name"

# Another run holds the namespace's lock, and a run named own7 comes up beside it.
write_lock "$other_run" "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
other_lock=$(cat "$fake/lock.json")
LOADTEST_RUN_NAME=own7 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up of a run named own7 beside another run's lock exited $RC: $(cat "$tmp/out")"
[ "$(cat "$fake/lock.json")" = "$other_lock" ] || fail "up of own7 changed the other run's lock: $(cat "$fake/lock.json")"
[ -f "$fake/own7-lock.json" ] || fail "up of own7 took no lock of its own"
run=$(jq -r .data.run "$fake/own7-lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
[[ $run =~ ^lt-[0-9]{8}t[0-9]{6}-[0-9a-f]{4}$ ]] || fail "own7's run id is not one cluster.sh makes: $run"
# Every object own7 sent, its lock among them, is named own7-..., and every Service selects this
# run's pods alone: by its run label, or the hub by its own instance.
named_docs=$(PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d: print(json.dumps(d))' "$fake/named.yaml") || fail "named.yaml does not parse as YAML"
names=$(jq -r '.metadata.name // ""' <<<"$named_docs" | grep -v '^$' | sort -u)
for want in own7-dispatch-loadtest-lock own7-dispatch own7-dispatch-pprof own7-listener own7-nats own7-nats-headless own7-nats-box own7-nats-config \
  own7-oidc-issuer own7-runner own7-storage own7-stub-identity own7-stub-chat own7-stub-broker own7-dispatch-credentials own7-listener-credentials \
  own7-stub-file-store-account own7-migrate-probe; do
  grep -qxF "$want" <<<"$names" || fail "own7 made no $want: $(tr '\n' ' ' <<<"$names")"
done
! grep -v '^own7-' <<<"$names" || fail "own7 named objects without its prefix: $(grep -v '^own7-' <<<"$names" | tr '\n' ' ')"
unselected=$(jq -r 'select(.kind == "Service") | .metadata.name + " " + ([.spec.selector // {} | to_entries[] | .key + "=" + .value] | join(","))' <<<"$named_docs" |
  grep -vE "dispatch-loadtest/run=$run(,|\$)|app.kubernetes.io/instance=own7-nats(,|\$)" || true)
[ -z "$unselected" ] || fail "Services of own7 select pods other than its own: $unselected"
# Every address of the namespace own7's pods dial is its own: the Services by name, and the file
# store's fixed host by the alias of its own Service's cluster IP.
hosts=$(grep -oE "[-a-z0-9]+\.$ns\.svc" "$fake/named.yaml" | sort -u)
[ -z "$(grep -vE '^own7-' <<<"$hosts" | grep -vxF "storage.$ns.svc")" ] || fail "own7's pods dial hosts of the namespace not its own: $(tr '\n' ' ' <<<"$hosts")"
jq -e '.file_store_ip == "10.96.0.78"' "$run_dir/state.json" >/dev/null || fail "state.json does not keep Service own7-storage's cluster IP: $(jq -c .file_store_ip "$run_dir/state.json")"
grep -qF "get service own7-storage -o jsonpath={.spec.clusterIP}" "$fake/kubectl.log" || fail "up did not read Service own7-storage's cluster IP"
grep -qzF $'        - ip: "10.96.0.78"\n          hostnames: [storage.'"$ns"$'.svc.cluster.local]\n' <<<"$(doc_of Deployment own7-dispatch "$fake/named.yaml")" ||
  fail "own7's Dispatch does not resolve the file store's host to its own Service: $(doc_of Deployment own7-dispatch "$fake/named.yaml" | grep -A6 hostAliases)"
# Every kubectl call that names an object of the copy names one of own7's.
named=$(grep -oE '(^| )((deployment|statefulset|job|service|svc|configmap|secret)s?[/ ][a-z0-9][-a-z0-9.]*|job-name=[-a-z0-9]+)' "$fake/kubectl.log" | sed 's/^ //' | sort -u)
[ -n "$named" ] || fail "kubectl.log names no object"
! grep -vE '([/ ]|=)own7-' <<<"$named" || fail "a kubectl call names an object that is not own7's: $(grep -vE '([/ ]|=)own7-' <<<"$named" | tr '\n' ' ')"
jq -e '[.deployments[].name] == ["own7-dispatch"]' "$run_dir/state.json" >/dev/null || fail "state.json's Deployments are not own7's: $(jq -c .deployments "$run_dir/state.json")"

# down of own7 removes its lock and leaves the other run's.
LOADTEST_RUN_NAME=own7 run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of own7 exited $RC: $(cat "$tmp/out")"
[ ! -f "$fake/own7-lock.json" ] || fail "down of own7 left its lock"
[ "$(cat "$fake/lock.json")" = "$other_lock" ] || fail "down of own7 changed the other run's lock"
pass "a run with a name of its own (LOADTEST_RUN_NAME) comes up beside another run's lock with a lock and objects of its own, each named NAME-..., its Services selecting its own pods, its pods dialling its own Services and the file store's host aliased to its own, every kubectl call naming its own objects, and down leaves the other run's lock; a bad name and the in-cluster database are refused before anything is made"
}

part_github_fake_up() {
# ---- up --github-fake: the copy's Dispatch names the fake with a throwaway App --------------------

fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-refused
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake 5 --github-fake-image "$fake_image"
{ ((RC != 0)) && grep -q -- "--github-fake '5' is not sample or 0" "$tmp/out"; } || fail "up took --github-fake 5: exit $RC"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample
{ ((RC != 0)) && grep -q -- "--github-fake-image <ref@sha256> is required" "$tmp/out"; } || fail "up took --github-fake with no --github-fake-image: exit $RC"
[ ! -f "$fake/applied.yaml" ] || ! grep -q '^kind:' "$fake/applied.yaml" || fail "a refused up applied a manifest"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-up
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merge-window-no-record "the test's merge window worker has no record of the day"
((RC == 0)) || fail "up --github-fake sample exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
dispatch=$(awk '/^# dispatch.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# dispatch.yaml:/ { d = 0 } d' "$fake/applied.yaml")
grep -A1 -- '- name: DISPATCH_GITHUB_API_BASE' <<<"$dispatch" | grep -q "value: http://github-fake.$ns.svc:9022" ||
  fail "the copy's Dispatch names no DISPATCH_GITHUB_API_BASE of the fake's Service"
for key in DISPATCH_APP_CLIENT_ID DISPATCH_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
! grep -qE 'name: DISPATCH_DEV_SIGNIN$' "$fake/applied.yaml" || fail "the copy's Dispatch sets DISPATCH_DEV_SIGNIN"
pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
base64 -d <<<"$pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit' ||
  fail "the run's Secret holds no 2048-bit RSA key as DISPATCH_APP_PEM_B64"
[ "$(jq -r '.github_fake.latency + " " + .github_fake.image + " " + (.github_fake.ci_revisions_seed | tostring)' "$run_dir/state.json")" = "sample $fake_image true" ] ||
  fail "state.json does not record the fake: $(jq -c .github_fake "$run_dir/state.json")"
# The copy's listener runs production's GitHub route with CI verify on, checking each webhook
# against the run's own throwaway secret, which the listener's Secret and state.json hold and no
# command line or output shows.
listener=$(awk '/^# listener.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# listener.yaml:/ { d = 0 } d' "$fake/applied.yaml")
for want in 'name: ENVOY_WEBHOOKS' 'value: github' 'name: ENVOY_CI_VERIFY' 'name: ENVOY_CI_LANE' 'key: ENVOY_GITHUB_WEBHOOK_SECRET' 'name: ENVOY_MERGE_WINDOW_APP_ID'; do
  grep -qF -- "$want" <<<"$listener" || fail "the copy's listener under --github-fake lacks '$want': $(grep -n 'ENVOY_' <<<"$listener")"
done
grep -A1 -- '- name: ENVOY_CI_VERIFY' <<<"$listener" | grep -qF 'value: "on"' || fail "the copy's listener does not run ENVOY_CI_VERIFY=on"
hook=$(jq -r '.secrets.github_webhook_secret' "$run_dir/state.json")
[[ $hook =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway webhook secret: '$hook'"
grep -qxF "  ENVOY_GITHUB_WEBHOOK_SECRET: $hook" "$fake/applied.yaml" || fail "the listener's Secret does not hold state.json's webhook secret"
! grep -qF -- "$hook" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the webhook secret is on a recorded command line or in the output"
! grep -qF -- "$pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" 2>/dev/null || fail "a recorded kubectl command line holds the App key"
# A Dispatch with no NATS (prepare's dispatch-fill and dispatch-m1) renders on this run's state with
# none of the fake's settings: neither the App's nor the merge window's, which such a server refuses.
nonats=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns STATE=$run_dir/state.json
  mapfile -t values < <(manifest_values)
  RENDER_WITHOUT_GITHUB_FAKE=1 render_manifest "$MANIFESTS/dispatch.yaml" DISPATCH_NAME=dispatch-m1 DISPATCH_SERVICE=dispatch-m1 DISPATCH_ROLE=dispatch-m1 "${values[@]}"
) || fail "dispatch.yaml did not render for a Dispatch with no NATS on the fake's run"
grep -qx '  name: dispatch-m1' <<<"$nonats" &&
  ! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|DISPATCH_MERGE_GROUP_CANCELS)' <<<"$nonats" ||
  fail "a Dispatch with no NATS rendered with the GitHub fake's settings: $(grep -nE 'GITHUB|DISPATCH_APP_|MERGE' <<<"$nonats")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the github-fake run exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE '(name|key): (DISPATCH_GITHUB_API_BASE|DISPATCH_APP_|DISPATCH_VERDICT_APP_ID|DISPATCH_MERGE_WINDOW_|DISPATCH_MERGE_BOT_|ENVOY_WEBHOOKS|ENVOY_GITHUB_WEBHOOK_SECRET|ENVOY_CI_VERIFY)|^  ENVOY_GITHUB_WEBHOOK_SECRET:' "$fake/applied.yaml" ||
  fail "a run that names no fake applied a GitHub App, a base, a merge window or a GitHub route, which run only with the fake"
run_cluster down --namespace "$ns"
pass "up --github-fake sample names the fake's Service as the copy's DISPATCH_GITHUB_API_BASE with a throwaway 2048-bit App key from the run's Secret and no DISPATCH_DEV_SIGNIN, gives the copy's listener production's GitHub route with ENVOY_CI_VERIFY=on and a throwaway webhook secret kept in the listener's Secret and state.json, records the fake in state.json, keeps the key and the secret off every command line, refuses a bad delay and a missing image, and a run with no fake gets none of them; a Dispatch with no NATS renders on the fake's run with none of the fake's settings"
}

part_cloudsql_broker() {
# ---- the guard refuses a clone that still holds broker --------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-broker
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a guard that refuses broker exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/guard-runs" ] || fail "up ran no target guard in the runner"
grep -qF 'broker' "$tmp/out" || fail "up's refusal does not name broker: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "up does not say the target guard refused: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "the guard refuses a clone that still holds broker: up --database cloudsql exits 1 and prints the guard's refusal naming broker"
}

part_cloudsql_no_dispatch() {
# ---- a refused target never starts Dispatch ------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-cloudsql-nodispatch
FAKE_GUARD=broker run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 1)) || fail "up --database cloudsql with a refusing guard exited $RC, not 1: $(cat "$tmp/out")"
# No Postgres StatefulSet was applied, and Dispatch was never scaled above 0 replicas.
! grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "a refused target applied the Postgres StatefulSet"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "a refused target scaled Dispatch above 0: $(grep -- 'scale deployment dispatch' "$fake/kubectl.log")"
! grep -q -- 'scale deployment/dispatch' "$fake/kubectl.log" ||
  fail "a refused target scaled deployment/dispatch: $(grep -- 'scale deployment' "$fake/kubectl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused cloudsql up exited $RC: $(cat "$tmp/out")"
pass "a refused target never starts Dispatch: with a refusing guard no kubectl call scales Dispatch above 0 and no Postgres StatefulSet is applied"
}

# copy_args: cluster.sh copy's flags on a database no restore loaded (the outside database), whose
# source's snapshot time --recovery-point gives and whose creation, the start of the copy's build,
# --build-start gives. The ranking copy is dispatch_rank, a file copy of the source on the same
# server, which the runner reaches through its own env with DSN_DBNAME=dispatch_rank, so no step
# reads a second Secret.
readonly copy_recovery=2026-12-01T04:00:00Z copy_build_start=2026-12-01T05:00:00Z
# shellcheck disable=SC2054 # ACME,BETA is one --private-projects flag value, not two elements
copy_args=(--multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start")
# The copy's Postgres pod's DSN parts as the runner pod carries them (values and the
# postgres-credentials Secret's keys).
readonly -a pod_dsn_env=("DSN_HOST=postgres.$ns.svc" DSN_PORT=5432 DSN_USER=dispatch "DSN_PASSWORD=$cloudsql_pw"
  DSN_SSLMODE=disable DSN_INSTANCE=postgres)
readonly restore_bucket=example-dump-bucket restore_prefix=dumps/2026-12-19T03:00:00Z/
readonly restore_snapshot=2026-12-19T03:00:00.123456Z restore_start=2026-12-19T10:00:00Z

part_copy() {
# ---- cluster.sh copy: the five steps on the fakes -------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# up ran its own target guard; drop it so a refused copy is seen to run none.
rm -f "$fake/guard-runs"

# On a database no restore loaded, --recovery-point is required and validated, and so is
# --build-start on a database outside the pod; a copy that chooses its multiple needs the three
# counts of 2026-12-01 by name. Each is refused before any step touches the cluster.
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA
{ ((RC != 0)) && grep -qF -- '--recovery-point <RFC3339 UTC> is required' "$tmp/out"; } ||
  fail "copy accepted a missing --recovery-point on a database no restore loaded: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point not-a-date
{ ((RC != 0)) && grep -qF -- "--recovery-point 'not-a-date' is not an RFC3339" "$tmp/out"; } ||
  fail "copy accepted a malformed --recovery-point: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF -- '--build-start <RFC3339 UTC> is required' "$tmp/out"; } ||
  fail "copy accepted a missing --build-start on a database outside the pod: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 10 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start not-a-date
{ ((RC != 0)) && grep -qF -- "--build-start 'not-a-date' is not an RFC3339" "$tmp/out"; } ||
  fail "copy accepted a malformed --build-start: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start" \
  --baseline-comments 268870 --baseline-asks 13293
{ ((RC != 0)) && grep -qF -- '--baseline-documents <n> is required' "$tmp/out"; } ||
  fail "copy chose a multiple with no --baseline-documents: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --multiple 0 --private-projects ACME,BETA --recovery-point "$copy_recovery" --build-start "$copy_build_start"
{ ((RC != 0)) && grep -qF -- "--multiple '0' is not a whole number >= 1" "$tmp/out"; } ||
  fail "copy took --multiple 0: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"

# up applied its Dispatch; drop that render so what is left in applied.yaml is cluster.sh copy's.
rm -f "$fake/applied.yaml"
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy exited $RC: $(cat "$tmp/out")"

# Step 1 and step 2's guard: one on dispatch and one on the ranking copy dispatch_rank, each
# composed in the runner from its own env.
[ "$(grep -c -- 'copy -check-target -target cloudsql' "$fake/guard-runs")" = 2 ] ||
  fail "copy did not run exactly two target guards: $(cat "$fake/guard-runs")"
[ "$(grep -c 'DSN_DBNAME=dispatch_rank' "$fake/guard-runs")" = 1 ] || fail "copy ran no guard on the ranking copy dispatch_rank: $(cat "$fake/guard-runs")"
# Step 2: the ranking copy is made by loadgen copy -make-rank-copy and dropped by -drop-rank-copy;
# the ranking Dispatch is manifests/dispatch.yaml rendered with DISPATCH_NAME=dispatch-rank on the
# database dispatch_rank, scaled to 1, ranked, scaled to 0, and every object it made deleted.
grep -q '/work/loadgen copy -make-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not make the ranking copy with loadgen copy -make-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -q '/work/loadgen copy -drop-rank-copy -target cloudsql' "$fake/runner-starts" ||
  fail "copy did not drop the ranking copy with loadgen copy -drop-rank-copy: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -q '^# dispatch.yaml:' "$fake/applied.yaml" || fail "copy applied no dispatch.yaml render for the ranking Dispatch"
for n in dispatch-rank dispatch-rank-pprof; do
  grep -qE "^  name: $n\$" "$fake/applied.yaml" || fail "the ranking render has no object named $n: $(grep -E '^  name:' "$fake/applied.yaml")"
done
grep -qE 'dispatch-loadtest/role: dispatch-rank$' "$fake/applied.yaml" || fail "the ranking render's role label is not dispatch-rank"
grep -q 'dbname=dispatch_rank sslmode=require' "$fake/applied.yaml" || fail "the ranking render does not read the database dispatch_rank"
grep -qE 'scale deployment dispatch-rank --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the ranking Dispatch to 1"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy did not rank the source once: $(cat "$fake/rank-clone-runs" 2>/dev/null)"
grep -q -- '-server http://dispatch-rank.loadtest-test.svc:8766' "$fake/rank-clone-runs" || fail "the source's ranking does not go through the dispatch-rank server: $(cat "$fake/rank-clone-runs")"
grep -q 'DSN_DBNAME=dispatch_rank' "$fake/rank-clone-runs" || fail "the source's ranking does not read dispatch_rank: $(cat "$fake/rank-clone-runs")"
grep -q -- '-out /work/copy' "$fake/rank-clone-runs" || fail "the source's ranking does not write /work/copy: $(cat "$fake/rank-clone-runs")"
grep -qE 'scale deployment dispatch-rank --replicas 0' "$fake/kubectl.log" || fail "copy did not scale dispatch-rank to 0"
grep -qE 'delete deployment/dispatch-rank service/dispatch-rank service/dispatch-rank-pprof' "$fake/kubectl.log" ||
  fail "copy did not delete every object the ranking render made: $(grep 'delete deployment/dispatch-rank' "$fake/kubectl.log" || echo none)"
# Steps 2 to 5 ran as runner jobs, in order (each record's first line names its job).
[ "$(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)" = copy-rank-make,copy-rank-drop,copy-multiply,copy-probe,copy-seed-finish,copy-rank-copy ] ||
  fail "copy's runner jobs did not run in order: $(grep -oE '^copy-[a-z-]+ sh -c' "$fake/runner-starts" | awk '{print $1}' | paste -sd, -)"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point $copy_recovery -build-start $copy_build_start( |$)" "$fake/runner-starts" ||
  fail "the multiply call lacks -multiple 10 -private-projects ACME,BETA -out /work/copy -copy-id $run -recovery-point and -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
! grep -q -- '-max-multiple' "$fake/runner-starts" || fail "a run whose claim up sized for no multiple passed -max-multiple"
grep -qE '/work/loadgen copy -probe-projects .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the probe call is not loadgen copy -probe-projects through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 15m( sh)?$' "$fake/runner-starts" ||
  fail "the seed-finish call is not loadgen seed-finish -pg-file with copy's own -timeout 15m: $(grep -- /work/loadgen "$fake/runner-starts")"
grep -qE '/work/loadgen copy -rank -rank-side copy .* -server http://dispatch.loadtest-test.svc:8766 -out /work/copy' "$fake/runner-starts" ||
  fail "the copy ranking is not loadgen copy -rank -rank-side copy through the copy's Dispatch: $(grep -- /work/loadgen "$fake/runner-starts")"
# The copy's ranking ends the build of the copy cluster.sh copy makes, so it marks the copy ready as
# it ranks, and no later step writes the copy's ready time.
jq -e '.ready_at | strings' "$fake/runner/work/copy/copy.json" >/dev/null && [ ! -e "$fake/mark-ready-runs" ] ||
  fail "copy's ranking did not mark the copy ready, or a later step wrote its ready time: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null) $(cat "$fake/mark-ready-runs" 2>/dev/null)"
# Step 4 scaled the copy's Dispatch up (one replica). Only the multiply takes the source's
# snapshot and its build's start; state.json records them with the multiple.
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "copy did not scale the copy's Dispatch to 1"
[ "$(grep -c -- "-recovery-point $copy_recovery -build-start $copy_build_start" "$fake/runner-starts")" = 1 ] ||
  fail "a call other than the multiply carries -recovery-point or -build-start: $(grep -- /work/loadgen "$fake/runner-starts")"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.build_start) \(.copy.multiple)"' "$run_dir/state.json")" = "$copy_recovery $copy_build_start 10" ] ||
  fail "state.json does not record the source's snapshot, its build's start and the multiple: $(jq -c .copy "$run_dir/state.json")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/runner-starts" "$fake/guard-runs" "$fake/rank-clone-runs" ||
  fail "a recorded command line holds the database's password"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the copy run exited $RC: $(cat "$tmp/out")"
pass "cluster.sh copy runs its steps in order on the fakes -- the guards on dispatch and dispatch_rank, the ranking copy made, the source's ranking through dispatch-rank, the ranking copy dropped, the multiply, the probe projects and seed-finish through the copy's Dispatch, and the copy's ranking -- each loadgen copy call's flags are right, a missing or malformed flag is refused by name before any step, and no command line holds the database's password"
}

part_copy_broker() {
# ---- copy refuses a ranking copy that still holds broker ------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-broker
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f "$fake/applied.yaml"
FAKE_RANK_GUARD=broker run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy with a ranking copy that holds broker exited $RC, not 1: $(cat "$tmp/out")"
grep -qF broker "$tmp/out" || fail "copy's refusal does not name broker: $(cat "$tmp/out")"
grep -qF "the copy target guard refused the database dispatch_rank" "$tmp/out" || fail "copy does not say the ranking copy's guard refused: $(cat "$tmp/out")"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied the ranking Dispatch although the ranking copy's guard refused"
! grep -qE 'scale deployment dispatch(-rank)? --replicas [1-9]' "$fake/kubectl.log" ||
  fail "copy scaled a Dispatch above 0 although the ranking copy's guard refused: $(grep 'scale deployment' "$fake/kubectl.log")"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source although the ranking copy's guard refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused copy exited $RC: $(cat "$tmp/out")"
pass "copy refuses a ranking copy that still holds broker: it exits 1 naming broker, applies no dispatch-rank and scales no Dispatch above 0"
}

part_copy_resumes() {
# ---- copy resumes ---------------------------------------------------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-resumes
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
# The multiply (step 3) fails once, after the source's ranking (step 2) is already in the step
# directory, so copy exits non-zero.
export FAKE_COPY_FULL_FAIL_ONCE=1
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 1)) || fail "copy whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "the first copy did not rank the source once"
[ -f "$fake/rank-clone-done" ] || fail "the first copy left no source-ranking marker in the step directory"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 1 ] || fail "the first copy did not start the multiply once"
# copy --resume does not rank the source again (its ranking is in the step directory) and runs the
# multiply again, which now passes, so steps 4 and 5 run. Before that multiply it scales the copy's
# Dispatch to 0, as a resume after a failed step 4 or 5 finds it scaled up.
kubectl_lines=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}" --resume
((RC == 0)) || fail "copy --resume exited $RC: $(cat "$tmp/out")"
first_scale=$(tail -n +"$((kubectl_lines + 1))" "$fake/kubectl.log" | grep -oE 'scale deployment dispatch --replicas [0-9]+' | head -n 1)
[ "$first_scale" = "scale deployment dispatch --replicas 0" ] ||
  fail "copy --resume's first scale of the copy's Dispatch is '$first_scale', not to 0 before the multiply"
grep -qF "step 2 is skipped" "$tmp/out" || fail "copy --resume did not skip the source's ranking: $(cat "$tmp/out")"
[ "$(grep -c -- '-rank -rank-side clone' "$fake/rank-clone-runs")" = 1 ] || fail "copy --resume ranked the source again: $(cat "$fake/rank-clone-runs")"
[ "$(grep -c '^copy-rank-make ' "$fake/runner-starts")" = 1 ] || fail "copy --resume made the ranking copy again"
[ "$(grep -c '^copy-multiply ' "$fake/runner-starts")" = 2 ] || fail "copy --resume did not run the multiply again"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "copy --resume did not reach the copy's ranking (step 5)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the resumed copy exited $RC: $(cat "$tmp/out")"
pass "copy resumes: after a failed multiply, copy --resume skips the source's ranking (already in the step directory) and runs the multiply again, then the probe projects, seed-finish and the copy's ranking"
}

# pod_up ROOT [UP FLAGS...]: up on the copy's Postgres pod (the default) with the pod's DSN env in
# the runner; sets run, run_dir and pg_pw (the pod's password, from state.json).
pod_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  shift
  export "${pod_dsn_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "$@"
  ((RC == 0)) || fail "up on the copy's Postgres pod exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  pg_pw=$(jq -r .secrets.pg_password "$run_dir/state.json")
}

part_restore() {
# ---- cluster.sh restore: the dump into the copy's Postgres pod -------------------------------------

pod_up "$tmp/root-restore" --source-size-gib 1 --claim-multiple 7
# up sized the claim for the source at the multiple with 30% free (1 GiB × 7 ÷ 0.7 = 10Gi), on the
# default tier and ComputeClass.
[ "$(jq -r '"\(.postgres.volume) \(.postgres.claim_multiple) \(.postgres.tier) \(.postgres.compute_class)"' "$run_dir/state.json")" = "10Gi 7 db-custom-32-212992 dispatch-scratch-db" ] ||
  fail "up did not record the claim, its multiple, the tier and the class: $(jq -c .postgres "$run_dir/state.json")"
grep -q '^ *storage: 10Gi$' "$fake/applied.yaml" || fail "the Postgres claim is not 10Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF 'cloud.google.com/compute-class: "dispatch-scratch-db"' "$fake/applied.yaml" || fail "the Postgres pod does not select the ComputeClass dispatch-scratch-db"
{ grep -qF 'cpu: "32"' "$fake/applied.yaml" && grep -qF 'memory: 208Gi' "$fake/applied.yaml"; } ||
  fail "the Postgres pod is not at production's tier, 32 CPU and 208Gi"

# Each flag is refused by name before anything of the run changes.
mark=$(own_calls_mark)
run_cluster restore --namespace "$ns" --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF -- '--dump-bucket <bucket> is required' "$tmp/out"; } || fail "restore took no --dump-bucket: $(cat "$tmp/out")"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix 'dumps/a,uid=0/'
{ ((RC != 0)) && grep -qF -- "--dump-prefix 'dumps/a,uid=0/' is not a path of the bucket" "$tmp/out"; } || fail "restore took a prefix with a comma: $(cat "$tmp/out")"
# The restore keeps its own start, so it takes no run's start.
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --run-start "$restore_start"
{ ((RC != 0)) && grep -qF -- "restore takes no --run-start" "$tmp/out"; } || fail "restore took a --run-start: $(cat "$tmp/out")"
# A read of state.json's values for the restore Job that fails stops restore, naming the read, with
# the copy as it was: nothing stopped, dropped or created.
CLUSTER_TEST_JQ_FAULT='"NAMESPACE=' run_cluster_override "$jq_fault" restore --namespace "$ns" --dump-bucket "$restore_bucket" \
  --dump-prefix "$restore_prefix"
{ ((RC != 0)) && grep -qF "restore: reading state.json's values for manifests/restore.yaml failed, so nothing was changed" "$tmp/out"; } ||
  fail "restore whose read of state.json's values failed did not stop naming the read: exit $RC: $(tail -n 3 "$tmp/out")"
writes=$(own_calls_since "$mark" | grep -E -- "^-n $ns (scale|apply|create|delete|exec) " || true)
[ -z "$writes" ] || fail "a refused restore changed the copy: $writes"

run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --jobs 8
((RC == 1)) || fail "restore into a claim too small for the restored database exited $RC, not 1: $(cat "$tmp/out")"
# The restore ran whole: Dispatch and the listener stopped, database dispatch made empty, the Job
# created and its pod given loadgen, loadgen restore run there with the DSN on standard input,
# the Job deleted, pg_stat_statements created, and the source recorded.
stop=$(grep -n 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
dropped=$(grep -n 'drop database if exists dispatch with (force)' "$fake/kubectl.log" | cut -d: -f1)
created=$(grep -n 'create database dispatch owner dispatch' "$fake/kubectl.log" | cut -d: -f1)
job=$(awk '$1 == "create" { print $2 }' "$fake/restore-job.log")
loaded=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | cut -d: -f1)
gone=$(awk '$1 == "delete" { print $2 }' "$fake/restore-job.log")
ext=$(grep -n 'create extension if not exists pg_stat_statements' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
for v in stop dropped created job loaded gone ext; do
  [ -n "${!v}" ] || fail "restore made no $v call: $(cat "$fake/kubectl.log")"
done
((stop < dropped && dropped < created && created <= job && job < loaded && loaded <= gone && gone < ext)) ||
  fail "restore's order is wrong (stop $stop, drop $dropped, create $created, Job $job, load $loaded, delete $gone, extension $ext)"
grep -qF 'serviceAccountName: dispatch-copy-restore' "$fake/created.yaml" || fail "the restore Job does not run as dispatch-copy-restore"
grep -qF "bucketName: $restore_bucket" "$fake/created.yaml" || fail "the restore Job does not mount the bucket $restore_bucket"
grep -qF "mountOptions: \"implicit-dirs,only-dir=${restore_prefix%/}\"" "$fake/created.yaml" || fail "the restore Job does not mount the dump's prefix alone"
[ -x "$fake/restore/work/loadgen" ] || fail "restore did not copy loadgen into the restore's pod"
run_line=$(cat "$fake/restore-runs")
# shellcheck disable=SC2016 # the restore pod's sh variables, as the recorded script holds them
for want in '/work/loadgen restore -dump "$1" -dump-prefix "$2" -dsn-file "$f" -jobs "$3"' \
  " sh /dump $restore_prefix 8"; do
  [[ $run_line == *"$want"* ]] || fail "loadgen restore's call lacks '$want': $run_line"
done
grep -qxF "host=postgres.$ns.svc port=5432 user=dispatch password='$pg_pw' dbname=dispatch sslmode=disable" "$fake/restore-stdin" ||
  fail "loadgen restore did not get the copy's DSN on its standard input: $(cat "$fake/restore-stdin")"
! grep -rqF -- "$pg_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/restore-runs" ||
  fail "a recorded command line holds the Postgres password"
[ "$(jq -r '"\(.restore.snapshot) \(.restore.dump_prefix) \(.restore.build_started_at) \(.restore.size_bytes)"' "$run_dir/state.json")" = "$restore_snapshot $restore_prefix $restore_start 10737418240" ] ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the restore's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
# The restored 10 GiB at multiple 7 with 30% free needs 100Gi; this run's claim, sized before any
# restore for a source of 1 GiB, is refused naming how to size it.
grep -qF -- "needs a 100Gi claim, more than this run's 10Gi; bring the copy up again with --source-size-gib 10.0 --claim-multiple 7" "$tmp/out" ||
  fail "restore did not refuse a claim too small for the restored database: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

# A refused dump: loadgen's message, exit 1, the Job deleted, and state.json's restore unfinished,
# which copy refuses.
pod_up "$tmp/root-restore-refused"
FAKE_RESTORE=refuse run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore of a refused dump exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'loadgen restore ended with 1' "$tmp/out" && grep -qF 'masked-post-data.sql' "$tmp/out"; } ||
  fail "restore's refusal does not carry loadgen's message naming the part: $(cat "$tmp/out")"
grep -qF 'masked-post-data.sql' "$run_dir/logs/restore.log" || fail "restore.log does not hold loadgen's refusal"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job of a refused dump was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1
{ ((RC != 0)) && grep -qF 'holds a restore that did not finish' "$tmp/out"; } || fail "copy took a database whose restore did not finish: $(cat "$tmp/out")"
! grep -q '^copy-' "$fake/runner-starts" 2>/dev/null || fail "copy started a step on an unfinished restore"
run_cluster down --namespace "$ns"
pass "restore stops Dispatch, empties database dispatch, runs loadgen restore in a Job of the restore identity with the dump's prefix mounted alone and the DSN on standard input, deletes the Job, records the snapshot and size and prints both times, refuses a claim too small for the restored database, a refused dump and a malformed flag before any change, and copy refuses an unfinished restore"
}

part_copy_pod() {
# ---- cluster.sh copy on the copy's Postgres pod, after the restore --------------------------------

pod_up "$tmp/root-copy-pod" --source-size-gib 10 --claim-multiple 7
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 0)) || fail "restore exited $RC: $(cat "$tmp/out")"
rm -f "$fake/guard-runs"
# A restored dump gives the source's snapshot and its build's start, the restore's, so
# --recovery-point and --build-start are refused.
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads; it takes no --recovery-point' "$tmp/out"; } ||
  fail "copy took --recovery-point after a restore: $(cat "$tmp/out")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --build-start "$copy_build_start"
{ ((RC != 0)) && grep -qF 'it takes no --build-start' "$tmp/out"; } ||
  fail "copy took --build-start after a restore: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a refused copy ran a target guard"
# The guard is handed Service postgres's own run label and the lock's run id, each as Kubernetes
# answers it, and a Service that carries no run label stops the copy before any guard runs.
FAKE_PG_SERVICE_RUN='' run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 \
  --baseline-comments 268870 --baseline-asks 13293
{ ((RC != 0)) && grep -qF "copy: Service postgres's run label ('') and the lock dispatch-loadtest-lock's run id ('$run') in $ns must each be a run id" "$tmp/out"; } ||
  fail "copy went on with a Service that carries no run label (exit $RC): $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "a copy refused for the Service's missing run label ran a target guard"
FAKE_PG_SERVICE_RUN=lt-another-run FAKE_GUARD=broker run_cluster copy --namespace "$ns" --private-projects none \
  --baseline-documents 130089 --baseline-comments 268870 --baseline-asks 13293
((RC != 0)) || fail "copy went on past a guard that refused: $(cat "$tmp/out")"
grep -qF -- '-service-run lt-another-run -lock-run '"$run" "$fake/guard-runs" ||
  fail "copy's guard was not handed the Service's own run label where it differs from the lock's: $(cat "$fake/guard-runs" 2>/dev/null)"
rm -f "$fake/guard-runs"
run_cluster copy --namespace "$ns" --private-projects none --baseline-documents 130089 --baseline-comments 268870 \
  --baseline-asks 13293
((RC == 0)) || fail "copy on the pod exited $RC: $(cat "$tmp/out")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF 'copy -check-target -target incluster -dsn-file "$f" -namespace loadtest-test -service-run '"$run"' -lock-run '"$run" "$fake/guard-runs" ||
  fail "copy's guard on the pod is not -target incluster in the run's namespace with the Service's and the lock's run read from Kubernetes: $(cat "$fake/guard-runs")"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects none -out /work/copy -copy-id $run( |$)" "$fake/runner-starts" ||
  fail "the multiply on the pod does not choose its multiple from the three counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -qE -- '-recovery-point|-build-start' "$fake/runner-starts" || fail "a call on a restored dump carries -recovery-point or -build-start"
[ "$(jq -r '"\(.copy.snapshot) \(.copy.build_start) \(.copy.multiple)"' "$run_dir/state.json")" = "null null 0" ] ||
  fail "state.json does not record a chosen multiple on the restored dump: $(jq -c .copy "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the copy on the pod exited $RC: $(cat "$tmp/out")"
pass "copy on the copy's Postgres pod reads the restored dump's snapshot and build start (refusing --recovery-point and --build-start), guards -target incluster with Service postgres's run label and the lock's run id as kubectl reads them (stopping before the guard where the Service carries none), and chooses its multiple from the three counts of 2026-12-01 within the multiple up sized the claim for"
}

# ---- replay-mix (the mix replay against the Cloud SQL copy, and its arms) --------------------------
#
# Each part brings a --database cloudsql run up (replay_mix_setup, whose write_pods copy has a
# running Dispatch pod), then runs cluster.sh replay-mix and reads only that command's own kubectl
# calls (kubectl.log is one ordered log; base is its line count after up). The fake loadgen never
# runs: scrape-processes, pg-statements, run, judge-input and job-files are recorded by the fake and
# answered, so the parts assert the order and shape of the calls cluster.sh makes, not a real run.

# replay_mix_setup ROOT [UP FLAGS...]: up --database cloudsql, with UP FLAGS; sets run, run_dir and
# base.
replay_mix_setup() {
  reset_fake
  # The drain (70 s) and the arms' offsets (30 s) go to the real sleep otherwise.
  # shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
  export FAKE_FAST_SLEEP='70 30'
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${@:2}"
  ((RC == 0)) || fail "replay-mix setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  base=$(wc -l <"$fake/kubectl.log")
}

# rline PATTERN: the first kubectl.log line after base (replay-mix's own calls) holding PATTERN.
rline() { awk -v b="$base" -v p="$1" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
# rline2 P Q: the first such line holding both P and Q (a stop, which holds its job name and kill -).
rline2() { awk -v b="$base" -v p="$1" -v q="$2" 'NR > b && index($0, p) && index($0, q) { print NR; exit }' "$fake/kubectl.log"; }
# image_digest_of COMMIT: the digest the fake registry answers for envoy's image of COMMIT, the one
# image_for_commit resolves it to.
image_digest_of() { printf '%s' "https://ghcr.io/v2/cybermonklabs/legion/envoy/manifests/$1" | sha256sum | cut -c1-64; }
# jobs_created NAME AFTER: "LINE IMAGE" for each Job NAME the fake created past kubectl.log line
# AFTER, LINE the create's line there: job-events.log and jobs.yaml hold the creates in one order.
jobs_created() {
  paste -d' ' <(awk '$1 == "create" { print $2, $3 }' "$fake/job-events.log" 2>/dev/null) \
    <(awk '/^---$/ { print (img == "" ? "-" : img); img = ""; next } $1 == "image:" && img == "" { img = $2 }' "$fake/jobs.yaml" 2>/dev/null) |
    awk -v n="$1" -v a="$2" '$1 == n && $2 > a { print $2, $3 }'
}

part_replay_mix() {
replay_mix_setup "$tmp/root-replay-mix"
# The mix as run-job's ConfigMap mounts it: a link into the mount's ..data directory, which the
# runner does not hold, so replay-mix must copy the file the link names.
mkdir -p "$tmp/mix-mount/..data"
cp "$replay_mix_file" "$tmp/mix-mount/..data/${replay_mix_file##*/}"
ln -sfn "..data/${replay_mix_file##*/}" "$tmp/mix-mount/${replay_mix_file##*/}"
run_cluster replay-mix --namespace "$ns" smoke --mix "$tmp/mix-mount/${replay_mix_file##*/}" "${embed_args[@]}" \
  --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --graph-bound 'issue>=5100' --graph-bound 'ask_part>10000'
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
runner_mix=$fake/runner/work/steps/smoke/${replay_mix_file##*/}
if ! { [ -f "$runner_mix" ] && [ ! -L "$runner_mix" ] && cmp -s "$runner_mix" "$replay_mix_file"; }; then
  fail "replay-mix put the mix into the runner as $(ls -l "$runner_mix" 2>&1), not as the file its ConfigMap link names"
fi
# The copy's Dispatch carries DISPATCH_FINAL_METRICS_LOG=1 (from up's dispatch.yaml), and replay-mix
# applies the headless Service dispatch-pods.
grep -q 'name: DISPATCH_FINAL_METRICS_LOG' "$fake/applied.yaml" || fail "the copy's Dispatch does not carry DISPATCH_FINAL_METRICS_LOG"
grep -q 'name: dispatch-pods' "$fake/applied.yaml" || fail "replay-mix did not apply the headless Service dispatch-pods"
# Each Dispatch pod is followed for its final metrics lines (kubectl logs -f).
grep -q -- 'logs dispatch-5d9c -c envoy-dispatch -f' "$fake/kubectl.log" || fail "replay-mix did not follow the Dispatch pod's log"
# The order on the one ordered kubectl.log (the follower is async, so its position is not asserted).
svc=$(rline 'apply'); scrape=$(rline 'scrape-processes'); pgstart=$(rline 'pg-statements')
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-smoke 'kill -TERM'); scrapestop=$(rline2 scrape-smoke 'kill -TERM')
scale0=$(rline 'scale deployment dispatch --replicas 0'); judge=$(rline 'loadgen judge-input'); jobfiles=$(rline 'job-files')
for v in svc scrape pgstart run_at pgstop scrapestop scale0 judge jobfiles; do
  [ -n "${!v}" ] || fail "replay-mix made no $v call:"$'\n'"$(tail -n +"$((base + 1))" "$fake/kubectl.log")"
done
((svc < scrape && scrape < pgstart && pgstart < run_at)) ||
  fail "replay-mix start order wrong (service $svc, sampler $scrape, pg-statements $pgstart, run $run_at)"
((run_at < pgstop && pgstop < scrapestop && scrapestop < scale0)) ||
  fail "replay-mix did not SIGTERM pg-statements at the window's end before the drain and the final lines (run $run_at, pgstop $pgstop, scrapestop $scrapestop, scale0 $scale0)"
((scale0 < judge && judge < jobfiles)) ||
  fail "replay-mix did not run judge-input then job-files after the final lines (scale0 $scale0, judge $judge, jobfiles $jobfiles)"
# The stub embedder's log goes into the step directory after its stop and before judge-input, which
# takes no -embed-query-delays from a run without --embed-query-delays.
in_order "embed-stop=$(rline2 stub-embed-smoke 'kill -TERM')" "embed-log=$(rline 'cp /work/logs/stub-embed-smoke.log /work/steps/smoke/stub-embed.log')" "judge-input=$judge"
! grep -q -- '-embed-query-delays' "$fake/judge-input-runs" || fail "judge-input took -embed-query-delays from a run without it: $(cat "$fake/judge-input-runs")"
! grep -q -- '-base-build' "$fake/judge-input-runs" || fail "judge-input took -base-build from a run that is no shape run on the base's build: $(cat "$fake/judge-input-runs")"
# pg-statements waits for window_start in meta.json and reads the meaning graphs' state at the
# window's start and end, at each --graph-bound as given.
grep -qE '^pg-smoke .*/work/loadgen pg-statements -step /work/steps/smoke -meta /work/steps/smoke/meta.json -pg-file [^ ]+ -meaning-graphs -bound issue>=5100 -bound ask_part>10000( |$)' "$fake/runner-starts" ||
  fail "replay-mix ran pg-statements without -meta or without -meaning-graphs at each --graph-bound: $(grep '^pg-' "$fake/runner-starts")"
[ ! -e "$fake/runner/work/steps/smoke/meaning-graphs.json" ] && ! grep -qF 'the meaning graphs are not read' "$tmp/out" ||
  fail "replay-mix given --graph-bound recorded its meaning graphs as not read: $(cat "$fake/runner/work/steps/smoke/meaning-graphs.json" 2>/dev/null)"
# The run drives the mix with the copy's copy.json and its DSN by file, and the probe.
start=$(grep '^replay-mix-smoke ' "$fake/runner-starts") || fail "replay-mix started no loadgen run in the runner"
for want in "run -source mix" "-events 0 " "-requests 0 " "-mix /work/steps/smoke/mix-2026-11-30.json" \
  "-copy /work/copy/copy.json" "-mix-hour peak" "-rate-multiple 10" "-session-multiple 1" "-duration 2m" \
  "-probe both" "-pg-file /work/secrets/replay-mix-smoke."; do
  [[ $start == *"$want"* ]] || fail "replay-mix's run is missing '$want': $start"
done
grep -q 'mix-credentials.*-target cloudsql.*-pg-file.*-copy /work/copy/copy.json' "$fake/mix-credentials-runs" ||
  fail "replay credentials were not minted against the guarded copy"
for want in -personal-token-file -service-token-file -broker-token-file -broker-key-file -daemon-broker-tokens-file; do
  [[ $start == *" $want /work/secrets/mix-smoke."* ]] || fail "the replay lacks $want from its private minted directory"
done
grep '^stub-broker ' "$fake/runner-starts" | grep -q -- '-introspections /work/secrets/mix-smoke.' ||
  fail "the broker was not restarted with the replay introspections"
# A run that publishes no merges gives the copy no delivery settings, and its run reads no record.
{ [ ! -e "$fake/delivery-settings-runs" ] && [[ $start != *-merge-settings* ]]; } ||
  fail "replay-mix with no --merges-per-day ran loadgen delivery-settings, or its run reads a record of it: $(cat "$fake/delivery-settings-runs" 2>/dev/null)"
grep -q 'loadtest-file' "$tmp/out" || fail "replay-mix did not write framed step files to the Job's log (loadtest-file lines)"
# Every run writes images.json (build commit -> image) and runs loadgen fleet-peers for fleet.json,
# shipped with job-files; a run without --fleet does it for its one build.
jq -e --arg c "$commit_ok" 'has($c)' "$run_dir/steps/smoke/images.json" >/dev/null ||
  fail "replay-mix did not write images.json mapping the build commit to its image: $(cat "$run_dir/steps/smoke/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "replay-mix did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/smoke/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
grep -qE 'job-files .*effects-faults.json' "$fake/kubectl.log" || fail "job-files did not ship effects-faults.json"
# The per-process sampler scrapes Dispatch's API port, where it serves /metrics.
grep -q -- "-targets dispatch-pods.$ns.svc:8766 " "$fake/runner-starts" || fail "the per-process sampler does not scrape port 8766: $(grep scrape-processes "$fake/runner-starts")"
# A database outside the pod has its CPU read by the judge from Cloud Monitoring: no db-cpu.json.
[ ! -s "$fake/pod-cpu.log" ] || fail "replay-mix on a database outside the pod ran loadgen pod-cpu: $(cat "$fake/pod-cpu.log")"
# QS 3: --mix-hour accepts only 00-23; 24-29 are refused (loadgen refuses any hour above 23).
for badhour in 24 29; do
  run_cluster replay-mix --namespace "$ns" "badhour$badhour" --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour "$badhour" --duration 1m
  { ((RC != 0)) && grep -qF "not day, peak or a UTC hour (00 to 23)" "$tmp/out"; } ||
    fail "replay-mix accepted --mix-hour $badhour (only 00-23 are hours): $(cat "$tmp/out")"
done
# The merges driver: a rate that is no number, views with no rate, and merges on a run with no
# GitHub fake (whose seeded heads they merge) are refused by name before anything is applied.
for bad in "--merges-per-day lots|--merges-per-day 'lots' is not a number above 0" \
  "--merge-views 20|--merge-views belongs to --merges-per-day" \
  "--merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeded"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" merges --mix "$replay_mix_file" "${embed_args[@]}" \
    --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took ${bad%%|*}: $(cat "$tmp/out")"
done
[ ! -d "$run_dir/steps/merges" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix: the Service, the log followers, the sampler on port 8766, pg-statements -meaning-graphs, run -source mix, the SIGTERM to pg-statements before the drain, the final lines, judge-input and job-files, in that order, driving the mix with the copy's DSN; no db-cpu.json for a database outside the pod; malformed or unseeded merges refused by name"
}

part_replay_mix_pod() {
# ---- replay-mix on the copy's Postgres pod writes the database's CPU ------------------------------

pod_up "$tmp/root-replay-mix-pod"
export FAKE_FAST_SLEEP='70 30'
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" podcpu --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix on the pod exited $RC: $(cat "$tmp/out")"
# loadgen pod-cpu read the run's cgroup samples over the step's window after the step's files
# came back, and db-cpu.json went into the runner's step directory before job-files shipped it.
grep -qxF "$run_dir/steps/podcpu $run_dir/cgroup.jsonl" "$fake/pod-cpu.log" ||
  fail "replay-mix did not run loadgen pod-cpu on the step and the run's cgroup samples: $(cat "$fake/pod-cpu.log" 2>/dev/null)"
[ -s "$fake/runner/work/steps/podcpu/db-cpu.json" ] || fail "replay-mix did not put db-cpu.json into the runner's step directory"
put=$(rline 'steps/podcpu/db-cpu.json'); jobfiles=$(rline 'job-files')
{ [ -n "$put" ] && [ -n "$jobfiles" ] && ((put < jobfiles)); } || fail "db-cpu.json did not reach the runner before job-files (put $put, job-files $jobfiles)"
grep -qE 'job-files .*db-cpu.json' "$fake/kubectl.log" || fail "job-files does not ship db-cpu.json"
# The replay's DSN on the pod has the pod's TLS mode.
start=$(grep '^replay-mix-podcpu ' "$fake/runner-starts") || fail "replay-mix on the pod started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-podcpu."* ]] || fail "the replay on the pod reads no -pg-file: $start"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on the pod exited $RC: $(cat "$tmp/out")"
pass "replay-mix on the copy's Postgres pod writes db-cpu.json from the run's cgroup samples over the step's window and ships it with job-files"
}

part_replay_mix_fault_delay() {
replay_mix_setup "$tmp/root-replay-mix-fault-delay"
run_cluster replay-mix --namespace "$ns" fd --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-delay 'GET /api/v1/issues/{key}=250ms'
((RC == 0)) || fail "replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_ROUTE_DELAY')
[ -n "$se" ] || fail "--fault-delay did not set the route-delay hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-delay did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_PLANT_ITEM' "$fake/kubectl.log" || fail "--fault-delay set the plant hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-delay set the hook after the run started (set env $se, run $run_at)"
# Given no --graph-bound, the run reads no meaning graph and says why, in its output and in the
# step's meaning-graphs.json, which job-files ships.
grep -qE '^pg-fd /work/loadgen pg-statements -step /work/steps/fd -meta /work/steps/fd/meta\.json -pg-file [^ ]+$' "$fake/runner-starts" ||
  fail "replay-mix with no --graph-bound ran pg-statements with -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
grep -qF 'replay-mix fd: the meaning graphs are not read at the window'"'"'s edges: replay-mix was given no --graph-bound' "$tmp/out" &&
  jq -e '.meaning_graphs == null and (.meaning_graphs_unmeasured | test("no --graph-bound"))' "$fake/runner/work/steps/fd/meaning-graphs.json" >/dev/null ||
  fail "replay-mix with no --graph-bound did not say and record that it read no meaning graph: $(cat "$fake/runner/work/steps/fd/meaning-graphs.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-delay exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-delay: the route-delay hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no plant hook; with no --graph-bound, pg-statements reads no meaning graph and the step's meaning-graphs.json says why"
}

part_replay_mix_fault_plant() {
replay_mix_setup "$tmp/root-replay-mix-fault-plant"
run_cluster replay-mix --namespace "$ns" fp --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fault-plant 'GET /api/v1/issues/{key}/references=ACME-1'
((RC == 0)) || fail "replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
se=$(rline2 'set env deployment/dispatch' 'DISPATCH_TEST_PLANT_ITEM')
[ -n "$se" ] || fail "--fault-plant did not set the plant hook: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
grep -q 'DISPATCH_TEST_HOOKS=1' "$fake/kubectl.log" || fail "--fault-plant did not set DISPATCH_TEST_HOOKS=1"
! grep -q 'DISPATCH_TEST_ROUTE_DELAY' "$fake/kubectl.log" || fail "--fault-plant set the route-delay hook too"
run_at=$(rline 'run -source mix')
((se < run_at)) || fail "--fault-plant set the hook after the run started (set env $se, run $run_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fault-plant exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fault-plant: the plant hook set on Dispatch with DISPATCH_TEST_HOOKS=1 before the run, and no route-delay hook"
}

part_replay_mix_kill() {
replay_mix_setup "$tmp/root-replay-mix-kill"
run_cluster replay-mix --namespace "$ns" k --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill dispatch-pod did not delete a Dispatch pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-k 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill-at: no run or pg-statements stop to place the kill between"
((run_at < kill && kill < pgstop)) || fail "--kill-at did not fire at its offset during the window (run $run_at, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill-at --kill dispatch-pod: a Dispatch pod deleted with --grace-period=0 at its offset, during the window"
}

part_replay_mix_kill_outbox_holder() {
replay_mix_setup "$tmp/root-replay-mix-kill-outbox-holder"
# The fake answers /healthz outbox_publisher true for dispatch-5d9c, so the arm finds that pod as
# the outbox publisher's lease holder and deletes it.
FAKE_OUTBOX_HOLDER=dispatch-5d9c run_cluster replay-mix --namespace "$ns" oh --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill outbox-holder
((RC == 0)) || fail "replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
hz=$(rline2 'exec dispatch-5d9c' /healthz)
[ -n "$hz" ] || fail "--kill outbox-holder did not read a Dispatch pod's /healthz to find the holder: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
kill=$(rline2 'delete pod dispatch-5d9c' 'grace-period=0')
[ -n "$kill" ] || fail "--kill outbox-holder did not delete the holder pod with --grace-period=0: $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-oh 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--kill outbox-holder: no run or pg-statements stop to place the kill between"
((run_at < hz && hz < kill && kill < pgstop)) ||
  fail "--kill outbox-holder did not read /healthz then delete the holder at its offset during the window (run $run_at, healthz $hz, kill $kill, pgstop $pgstop)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill outbox-holder exited $RC: $(cat "$tmp/out")"
pass "replay-mix --kill outbox-holder: the outbox publisher's lease holder found by its /healthz outbox_publisher and its pod deleted --grace-period=0 at the offset, during the window"
}

part_replay_mix_rollout() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd
replay_mix_setup "$tmp/root-replay-mix-rollout"
run_cluster replay-mix --namespace "$ns" ro --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
run_at=$(rline 'run -source mix'); pgstop=$(rline2 pg-ro 'kill -TERM')
[ -n "$run_at" ] && [ -n "$pgstop" ] || fail "--rollout-at: no run or pg-statements stop to place the roll between"
set_at=$(awk -v b="$run_at" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
status_at=$(awk -v s="${set_at:-0}" 'NR > s && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$set_at" ] && [ -n "$status_at" ] || fail "--rollout-at did not roll Dispatch in place (an apply, then its rollout's wait): $(tail -n +"$((base + 1))" "$fake/kubectl.log")"
((set_at < pgstop)) || fail "--rollout-at did not fire at its offset during the window (run $run_at, roll $set_at, pgstop $pgstop)"
grep -qxF "          image: $(jq -r .images.dispatch "$run_dir/state.json")" <<<"$(doc_of Deployment dispatch)" ||
  fail "--rollout-at's roll did not apply Dispatch with the new image"
[ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_roll" ] || fail "--rollout-at did not record the new Dispatch commit"
jq -e --arg c "$commit_roll" '.migrate_job == null and (.pods | length) >= 1 and all(.pods[]; has("pod") and has("deployment") and has("build") and has("started_at") and has("ready_at") and has("deleted_at"))' \
  "$run_dir/steps/ro/rollout.json" >/dev/null ||
  fail "--rollout-at wrote no rollout.json of the roll's pods: $(cat "$run_dir/steps/ro/rollout.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollout-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollout-at: Dispatch rolled in place (its render applied with the new image, then its rollout waited for) at its offset, during the window, into rollout.json"
}

part_replay_mix_fleet() {
local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb dep img_a img_b probe_a probe_b job_a done_a scale_a
# Build A's image, which is the run's own (commit_ok), carries envoy-dispatch migrate and build B's
# does not, so B rendered with the run's values would take A's migrate step setting and readiness.
export FAKE_MIGRATE_IMAGE
FAKE_MIGRATE_IMAGE=$(image_digest_of "$sha_a")
replay_mix_setup "$tmp/root-replay-mix-fleet"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "the run's own build, build A's image, was not probed as one that carries migrate"
run_cluster replay-mix --namespace "$ns" fl --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --drain-at 30s --drain "$sha_a"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# The single Dispatch deployment scaled to 0, then two build Deployments, one per build.
grep -q 'scale deployment dispatch --replicas 0' "$fake/kubectl.log" || fail "--fleet did not scale the single Dispatch deployment to 0"
for dep in "$dep_a" "$dep_b"; do
  grep -q "name: $dep\$" "$fake/applied.yaml" || fail "--fleet did not apply the build Deployment $dep"
done
# The builds carry a distinct build label and the shared role=dispatch label the one dispatch
# Service and the sampler's dispatch-pods Service select, so that one Service reaches both.
[ "$(grep -c 'dispatch-loadtest/build: "dispatch-' "$fake/applied.yaml")" -ge 2 ] || fail "--fleet's builds carry no distinct build label"
grep -q 'dispatch-loadtest/role: dispatch' "$fake/applied.yaml" || fail "--fleet's build pods do not carry the shared role=dispatch label the one Service selects"
grep -q "scale deployment $dep_a --replicas 1" "$fake/kubectl.log" || fail "--fleet did not scale $dep_a to 1"
grep -q "scale deployment $dep_b --replicas 2" "$fake/kubectl.log" || fail "--fleet did not scale $dep_b to 2"
# --drain-at scales the build of --drain's sha to 0 at its offset, during the window.
run_at=$(rline 'run -source mix'); drain=$(rline "scale deployment $dep_a --replicas 0"); pgstop=$(rline2 pg-fl 'kill -TERM')
[ -n "$run_at" ] && [ -n "$drain" ] && [ -n "$pgstop" ] || fail "--fleet drain: no run, drain or pg-statements stop to order"
((run_at < drain && drain < pgstop)) || fail "--fleet --drain-at did not scale the build to 0 at its offset during the window (run $run_at, drain $drain, pgstop $pgstop)"
# QS 7: a fleet build's pods carry role=dispatch and build=<name>, not role=<name>; scale_to 0 must
# wait on the build label, or the drain and the final stop return before the build's pods are gone.
for dep in "$dep_a" "$dep_b"; do
  grep -qF "dispatch-loadtest/run=$run,dispatch-loadtest/build=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep did not wait on its build label for its pods to go: $(grep -F "$dep -o name" "$fake/kubectl.log" || echo 'no pod get names it')"
  ! grep -qF "dispatch-loadtest/role=$dep -o name" "$fake/kubectl.log" ||
    fail "scale_to 0 of the fleet build $dep waited on role=$dep, which no fleet build pod carries"
done
# images.json maps both build commits to their images; loadgen fleet-peers writes fleet.json.
jq -e --arg a "$sha_a" --arg b "$sha_b" 'has($a) and has($b)' "$run_dir/steps/fl/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds: $(cat "$run_dir/steps/fl/images.json" 2>/dev/null)"
grep -q '/work/loadgen fleet-peers' "$fake/kubectl.log" || fail "--fleet run did not run loadgen fleet-peers"
grep -q -- '-out /work/steps/fl/fleet.json' "$fake/kubectl.log" || fail "fleet-peers did not write fleet.json"
grep -qE 'job-files .*fleet.json' "$fake/kubectl.log" || fail "job-files did not ship fleet.json"
# Each build is started as every build of the copy is: the probe of its own image; for A, which carries
# migrate, its migrate Job of A's image, complete before A is scaled, then A rendered with
# DISPATCH_MIGRATE_STEP=on and readiness on /readyz and waited for there; for B, which does not, no
# migrate Job, and B rendered without the step's setting and ready on /healthz.
img_a=$(jq -r --arg c "$sha_a" '.[$c]' "$run_dir/steps/fl/images.json") img_b=$(jq -r --arg c "$sha_b" '.[$c]' "$run_dir/steps/fl/images.json")
[[ $img_a == *"@sha256:$FAKE_MIGRATE_IMAGE" && $img_b != *"$FAKE_MIGRATE_IMAGE"* ]] ||
  fail "the fake does not give build A ($img_a) the image that carries migrate and build B ($img_b) one that does not"
probe_a=$(jobs_created migrate-probe "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
probe_b=$(jobs_created migrate-probe "$base" | awk -v i="$img_b" '$2 == i { print $1; exit }')
job_a=$(jobs_created "migrate-$dep_a" "$base" | awk -v i="$img_a" '$2 == i { print $1; exit }')
done_a=$(job_event poll "migrate-$dep_a" "$base" Complete)
scale_a=$(rline "scale deployment $dep_a --replicas 1")
{ [ -n "$probe_a" ] && [ -n "$job_a" ] && [ -n "$done_a" ] && [ -n "$scale_a" ] && ((probe_a < job_a && job_a < done_a && done_a < scale_a)); } ||
  fail "--fleet did not probe build $dep_a's image, then run the migrate Job of that image and see it complete, before it scaled the build (probe $probe_a, Job $job_a, complete $done_a, scale $scale_a)"
dep=$(doc_of Deployment "$dep_a")
{ grep -qxF "          image: $img_a" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "build $dep_a, whose image carries migrate, is not rendered with its image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
grep -qF "deployment $dep_a: 1 pod(s) ready on /readyz" "$tmp/out" || fail "--fleet did not wait for build $dep_a on /readyz: $(cat "$tmp/out")"
[ -n "$probe_b" ] || fail "--fleet did not probe build $dep_b's image $img_b"
[ -z "$(jobs_created "migrate-$dep_b" 0)" ] || fail "--fleet ran a migrate Job for build $dep_b, whose image carries no migrate"
dep=$(doc_of Deployment "$dep_b")
{ grep -qxF "          image: $img_b" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "build $dep_b, whose image carries no migrate, is not rendered with its image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
# With --stub-embed-latency beside --fleet, the stub embedder's roll of the run's own Deployment
# comes before the fleet scales it to 0, and nothing brings it back while the builds serve; the
# builds render with the stub embedder.
base=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" fl-bg --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:2"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
roll_at=$(awk -v b="$base" 'NR > b && /rollout status deployment\/dispatch --/ { print NR; exit }' "$fake/kubectl.log")
down_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$roll_at" ] && [ -n "$down_at" ] && ((roll_at < down_at)); } ||
  fail "the stub embedder's roll of dispatch did not come before the fleet scaled it to 0 (roll $roll_at, scale to 0 $down_at)"
! awk -v d="$down_at" -v r="$(rline 'run -source mix')" 'NR > d && NR < r && /rollout status deployment\/dispatch --|scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "something started the run's own dispatch again beside the fleet before the window"
grep -q 'name: DISPATCH_EMBEDDER' <<<"$(doc_of Deployment "$dep_a")" || fail "the fleet build $dep_a does not render with the stub embedder"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"
pass "replay-mix --fleet: two build Deployments behind the one dispatch Service, each at its replicas, --drain-at scaling one build to 0 at its offset, images.json and loadgen fleet-peers for fleet.json; each build probed, the one that carries migrate started only after its migrate Job completed, with DISPATCH_MIGRATE_STEP=on and waited for on /readyz, the one that does not with neither, ready on /healthz; with the stub embedder every replay-mix starts, the run's own dispatch stays at 0 and the builds embed through the stub"
}

part_replay_mix_rollback_after_ddl() {
local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_step=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
local image jobfiles probe job done_ apply scale ready dep
# An older build without migrate: once the run's own files are shipped, the probe of its image, no
# migrate Job, then Dispatch rendered with its image, without DISPATCH_MIGRATE_STEP and ready on
# /healthz, scaled to 1 and read on /healthz.
replay_mix_setup "$tmp/root-replay-mix-rollback-after-ddl"
run_cluster replay-mix --namespace "$ns" rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC == 0)) || fail "replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_roll")
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
apply=$(awk -v p="${probe:-0}" 'NR > p && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, then render Dispatch, scale it to 1 and read its /healthz (job-files $jobfiles, probe $probe, render $apply, scale $scale, /healthz $ready)"
[ -z "$(jobs_created migrate-dispatch "$base")" ] || fail "--rollback-after-ddl ran a migrate Job for an older build whose image carries no migrate"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && ! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, without DISPATCH_MIGRATE_STEP and ready on /healthz: $dep"
jq -e --arg c "$commit_roll" --arg i "$image" '.dispatch_commit == $c and .images.dispatch == $i and .migrate_step == false' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build and its probe's answer: $(jq -c '{dispatch_commit, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_roll serves the head-migrated copy (/healthz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /healthz answer: $(cat "$tmp/out")"

# An older build that carries migrate: its probe, then its migrate Job of its image, complete before
# Dispatch is rendered with its image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz, scaled to 1
# and waited for on /readyz.
base=$(wc -l <"$fake/kubectl.log")
image=ghcr.io/cybermonklabs/legion/envoy@sha256:$(image_digest_of "$commit_step")
FAKE_MIGRATE_IMAGE=$(image_digest_of "$commit_step") run_cluster replay-mix --namespace "$ns" rb-step --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_step"
((RC == 0)) || fail "replay-mix --rollback-after-ddl of a build that carries migrate exited $RC: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
probe=$(jobs_created migrate-probe "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
job=$(jobs_created migrate-dispatch "${jobfiles:-0}" | awk -v i="$image" '$2 == i { print $1; exit }')
done_=$(job_event poll migrate-dispatch "${job:-0}" Complete)
apply=$(awk -v d="${done_:-0}" 'NR > d && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
scale=$(awk -v a="${apply:-0}" 'NR > a && /scale deployment dispatch --replicas 1/ { print NR; exit }' "$fake/kubectl.log")
ready=$(awk -v s="${scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$jobfiles" ] && [ -n "$probe" ] && [ -n "$job" ] && [ -n "$done_" ] && [ -n "$apply" ] && [ -n "$scale" ] && [ -n "$ready" ] &&
  ((jobfiles < probe && probe < job && job < done_ && done_ < apply && apply < scale && scale < ready)); } ||
  fail "--rollback-after-ddl did not, once the run's own files were shipped, probe the older build's image $image, run its migrate Job of that image and see it complete, and only then render Dispatch, scale it to 1 and wait on /readyz (job-files $jobfiles, probe $probe, Job $job, complete $done_, render $apply, scale $scale, /readyz $ready)"
dep=$(doc_of Deployment dispatch)
{ grep -qxF "          image: $image" <<<"$dep" && grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" &&
  grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "--rollback-after-ddl did not render Dispatch with the older build's image, DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
jq -e --arg c "$commit_step" '.dispatch_commit == $c and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "--rollback-after-ddl did not record the older build that carries migrate: $(jq -c '{dispatch_commit, migrate_step}' "$run_dir/state.json")"
grep -qF "the server of $commit_step serves the head-migrated copy (/readyz " "$tmp/out" ||
  fail "--rollback-after-ddl did not report that the older server serves, with its /readyz answer: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --rollback-after-ddl exited $RC: $(cat "$tmp/out")"
pass "replay-mix --rollback-after-ddl <sha>: once the run's own files are shipped, the older build's image is probed; one without migrate is rendered without the step's setting, scaled to 1 and read on /healthz, and one that carries it runs its migrate Job first and is rendered with DISPATCH_MIGRATE_STEP=on, scaled to 1 and waited for on /readyz; whether it serves is reported with that answer"
}

part_replay_mix_creds() {
replay_mix_setup "$tmp/root-replay-mix-creds"
run_cluster replay-mix --namespace "$ns" creds --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m
((RC == 0)) || fail "replay-mix (creds) exited $RC: $(cat "$tmp/out")"
# No part of the clone's Secret password is on any recorded command line or in the Job's log.
for f in kubectl.log kubectl-calls.log runner-starts; do
  ! grep -qF -- "$cloudsql_pw" "$fake/$f" 2>/dev/null || fail "the clone's Secret password is in $f"
done
! grep -qF -- "$cloudsql_pw" "$tmp/out" || fail "the clone's Secret password reached the Job's log"
# The run reads the copy's DSN by file (its own secret dir), never a -pg with a value on the line.
start=$(grep '^replay-mix-creds ' "$fake/runner-starts") || fail "the creds run started no loadgen run"
[[ $start == *"-pg-file /work/secrets/replay-mix-creds."* ]] || fail "the run does not read the DSN by -pg-file in its own secret dir: $start"
! grep -qE -- ' -pg ([^-]|$)' <<<"$start" || fail "the run passed -pg with a value on its command line: $start"
# The DSN and the two API tokens were composed/written in the runner (credential_reader recorded
# them): the DSN a postgres:// URL, every byte of copyuser and of cloudsql_pw percent-encoded. The
# expected URL is put together from its parts, so no line of this file holds a URL with a login.
user_enc=%63%6f%70%79%75%73%65%72 pw_enc=%70%40%73%73%20%77%2f%6f%72%64%27%21
want_url="postgres:/"
want_url+="/$user_enc:$pw_enc@10.9.9.9:5432/dispatch?sslmode=require"
grep -qxF -- "replay-mix-creds pg-url 600 700 $want_url" "$fake/runner-credentials" ||
  fail "the composed pg-url is not the clone's postgres:// URL with the user and password percent-encoded: $(grep 'replay-mix-creds pg-url' "$fake/runner-credentials")"
grep -q 'replay-mix-creds dispatch-token ' "$fake/runner-credentials" || fail "the run's Dispatch token was not written in the runner"
grep -q 'replay-mix-creds listener-token ' "$fake/runner-credentials" || fail "the run's listener token was not written in the runner"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix (creds) exited $RC: $(cat "$tmp/out")"
pass "replay-mix leaves no credential in the log: the clone's Secret password is on no command line, in no runner-start and in no Job log line (runner-credentials holds it by design), the run reads the DSN and tokens by file from its own runner secret dir, and the composed pg-url is the clone's postgres:// URL with the user and password percent-encoded"
}

part_run_job() {
# ---- run-job: the run's Job manifest (a v1 List), printed, never applied --------------------------

reset_fake
local image envimg
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
run_cluster run-job --name lt-20261203t010101-ab12 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- up --database cloudsql --dispatch-image "$envimg" --db-login-secret scratch1
((RC == 0)) || fail "run-job exited $RC: $(cat "$tmp/out")"
# It makes no kubectl call (it prints, never applies).
[ ! -s "$fake/kubectl.log" ] || fail "run-job made a kubectl call: $(cat "$fake/kubectl.log")"
# The output is a v1 List a parser reads; with no --mix/--reuse-copy file in the args it carries the
# Job alone (no ConfigMap).
yq() { PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$1"; }
local doc job; doc=$(yq "$tmp/out") || fail "run-job did not print valid YAML: $(cat "$tmp/out")"
go build -o "$tmp/sample-loadgen" ./loadtest
export LOADTEST_CLUSTER_LOADGEN=$tmp/sample-loadgen
jq -e '.apiVersion == "v1" and .kind == "List"' <<<"$doc" >/dev/null || fail "run-job did not print a v1 List: $doc"
[ "$(jq '.items | length' <<<"$doc")" = 1 ] || fail "run-job with no file args carried more than the Job: $(jq -c '[.items[].kind]' <<<"$doc")"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
[ -n "$job" ] || fail "run-job's List names no Job: $doc"
jq -e '.apiVersion == "batch/v1"' <<<"$job" >/dev/null || fail "run-job's Job is not batch/v1: $job"
jq -e '.metadata.name == "lt-20261203t010101-ab12" and .metadata.namespace == "dispatch-scratch"' <<<"$job" >/dev/null ||
  fail "run-job's metadata is wrong: $(jq -c .metadata <<<"$job")"
jq -e '.spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 14400' <<<"$job" >/dev/null ||
  fail "run-job's backoffLimit/activeDeadlineSeconds is wrong: $(jq -c .spec <<<"$job")"
jq -e '.spec.template.spec.serviceAccountName == "dispatch-scratch-runner"
  and .spec.template.spec.automountServiceAccountToken == true
  and .spec.template.spec.restartPolicy == "Never"' <<<"$job" >/dev/null ||
  fail "run-job's pod spec does not name the ServiceAccount with its token mounted and restartPolicy Never: $(jq -c .spec.template.spec <<<"$job")"
jq -e '.spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"' <<<"$job" >/dev/null ||
  fail "run-job's pod is one the cluster autoscaler may evict to scale a node down, which ends the run: $(jq -c .spec.template.metadata <<<"$job")"
jq -e --arg i "$image" --arg e "$envimg" '.spec.template.spec.containers[0].image == $i
  and .spec.template.spec.containers[0].command == ["/usr/local/bin/cluster.sh"]
  and .spec.template.spec.containers[0].args == ["up","--database","cloudsql","--dispatch-image",$e,"--db-login-secret","scratch1"]' <<<"$job" >/dev/null ||
  fail "run-job's container does not run cluster.sh with the args after -- (including the --dispatch-image by digest): $(jq -c '.spec.template.spec.containers[0]' <<<"$job")"
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "LOADTEST_CLUSTER_IN_CLUSTER")][0].value == "1"' <<<"$job" >/dev/null ||
  fail "run-job's container does not set LOADTEST_CLUSTER_IN_CLUSTER=1 (in-cluster mode): $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
# POD_UID comes from the downward API (metadata.uid) and LEGION_ISSUE from the printing shell: up's
# lock needs both.
jq -e '[.spec.template.spec.containers[0].env[] | select(.name == "POD_UID")][0].valueFrom.fieldRef.fieldPath == "metadata.uid"' <<<"$job" >/dev/null ||
  fail "run-job's container does not take POD_UID from the downward API metadata.uid: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e --arg i "$LEGION_ISSUE" '[.spec.template.spec.containers[0].env[] | select(.name == "LEGION_ISSUE")][0].value == $i' <<<"$job" >/dev/null ||
  fail "run-job's container does not carry LEGION_ISSUE from the printing shell: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
# The Job's own deadline reaches cluster.sh inside it, whose campaign runs give it to their pods.
jq -e '.spec.activeDeadlineSeconds as $d | [.spec.template.spec.containers[0].env[] | select(.name == "LOADTEST_JOB_DEADLINE_SECONDS")][0].value == ($d | tostring)' <<<"$job" >/dev/null ||
  fail "run-job's container does not carry the Job's activeDeadlineSeconds as LOADTEST_JOB_DEADLINE_SECONDS: $(jq -c '.spec.template.spec.containers[0].env' <<<"$job")"
jq -e '.spec.template.spec.containers[0].resources.requests.cpu and .spec.template.spec.containers[0].resources.limits.memory' <<<"$job" >/dev/null ||
  fail "run-job's container names no resources"
# It is the one manifest that names a ServiceAccount, and holds no secret value.
[ "$(jq '[.. | objects | select(has("serviceAccountName"))] | length' <<<"$doc")" = 1 ] ||
  fail "run-job's manifest names a ServiceAccount more than once"
# No secret value: no secretKeyRef block, no inline credential. (automountServiceAccountToken is a
# field name, not a value; the token the Job mounts is the ServiceAccount's, injected by the kubelet.)
! grep -qiE 'secretKeyRef|BEGIN [A-Z ]*PRIVATE KEY|password:' "$tmp/out" || fail "run-job's YAML holds a secret value: $(cat "$tmp/out")"
# Each item is a kind the runner creates: a batch/v1 Job or a v1 ConfigMap. kubectl's client dry run
# maps each kind through an API server's discovery, and the test has no server to ask.
run_job_kinds() {
  jq -e '[.items[] | "\(.apiVersion) \(.kind)"] | all(. == "batch/v1 Job" or . == "v1 ConfigMap")' <<<"$1" >/dev/null ||
    fail "run-job's List holds an item that is no batch/v1 Job or v1 ConfigMap: $(jq -c '[.items[] | [.apiVersion, .kind]]' <<<"$1")"
}
run_job_kinds "$doc"
# A local --mix/--reuse-copy file is carried in a ConfigMap, mounted read-only, with the command line
# rewritten to the mounted path. The mix is the size of a real day's (about 800 KB), well over the
# 128 KiB one argument may hold, so a render that passes the file in an argument fails here.
local mixfile=$tmp/run-job-mix.json
{
  printf '{"schema": 1, "mix": "'
  head -c 900000 /dev/zero | tr '\0' x
  printf '"}\n'
} >"$mixfile"
run_cluster run-job --name lt-20261203t010101-cd34 --namespace dispatch-scratch --image "$image" \
  --active-deadline-seconds 14400 -- tenfold --mix "$mixfile" --dump-bucket example-dump-bucket --dump-prefix dumps/2026-12-19T03:00:00Z/
((RC == 0)) || fail "run-job -- tenfold --mix exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job -- tenfold --mix did not print valid YAML: $(cat "$tmp/out")"
local cm; cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
[ -n "$cm" ] || fail "run-job -- tenfold --mix printed no ConfigMap: $(jq -c '[.items[].kind]' <<<"$doc")"
[ "$(jq -r '.data.mix' <<<"$cm")" = "$(cat "$mixfile")" ] ||
  fail "the ConfigMap does not carry the mix file's bytes: its mix holds $(jq -r '.data.mix // "" | length' <<<"$cm") characters, the file $(wc -c <"$mixfile") bytes"
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
jq -e --arg cm "$(jq -r .metadata.name <<<"$cm")" '.spec.template.spec.volumes[0].configMap.name == $cm
  and .spec.template.spec.containers[0].volumeMounts[0].readOnly == true' <<<"$job" >/dev/null ||
  fail "the Job does not mount the ConfigMap read-only: $(jq -c '.spec.template.spec | {volumes, volumeMounts: .containers[0].volumeMounts}' <<<"$job")"
local mountdir; mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
jq -e --arg p "$mountdir/mix" '.spec.template.spec.containers[0].args | index("--mix") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "the Job's --mix arg is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
! grep -qF -- "$mixfile" "$tmp/out" || fail "run-job left the local mix path in the manifest: $(grep -F -- "$mixfile" "$tmp/out")"
run_job_kinds "$doc"
# The stand-ins' samples ride in the same ConfigMap, each under its flag's name, the args rewritten.
local chatfile=$tmp/run-job-chat-sample.json gwfile=$tmp/run-job-gateway-sample.json mwfile=$tmp/run-job-merge-window-sample.json flag file
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$chatfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gwfile"
echo '{"day": "2026-12-01", "source": "a test", "lines": [{"message": "mw"}]}' >"$mwfile"
run_cluster run-job --name lt-20261203t010101-ef56 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 \
  -- tenfold --mix "$mixfile" --chat-sample "$chatfile" --gateway-sample "$gwfile" --merge-window-sample "$mwfile" --github-fake sample --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job -- tenfold --chat-sample --gateway-sample --merge-window-sample exited $RC: $(cat "$tmp/out")"
doc=$(yq "$tmp/out") || fail "run-job with the samples did not print valid YAML: $(cat "$tmp/out")"
cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
for flag in chat-sample gateway-sample merge-window-sample; do
  case $flag in
    chat-sample) file=$chatfile ;;
    gateway-sample) file=$gwfile ;;
    *) file=$mwfile ;;
  esac
  [ "$(jq -r --arg k "$flag" '.data[$k] | fromjson' <<<"$cm" | jq -Sc .)" = "$(jq -Sc '.lines |= map(if type == "object" then {time,message,duration} else . end)' "$file")" ] ||
    fail "the Job's ConfigMap does not carry the filtered --$flag timing fields"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
done
local raw=$tmp/raw-chat.json source_before
printf '%s\n' '{"day":"2026-11-30","from":"2026-11-30T04:00:00Z","to":"2026-12-01T04:00:00Z","source":"operator","lines":["time=2026-11-30T10:00:00Z msg=\"going: the short answer\" steps=\"model 0-1\" caller=private address=private peer=private user_agent=private"]}' >"$raw"
source_before=$(sha256sum "$raw")
run_cluster run-job --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
((RC == 0)) || fail "run-job could not filter the raw sample: $(cat "$tmp/out")"
! grep -q private "$tmp/out" || fail "raw sample fields reached the ConfigMap"
jq -e '.items[] | select(.kind == "ConfigMap") | .data["chat-sample"] | fromjson | .from == "2026-11-30T04:00:00Z" and (.lines[0] | contains("steps="))' "$tmp/out" >/dev/null ||
  fail "filtered sample lost its window or timing fields"
[ "$(sha256sum "$raw")" = "$source_before" ] || fail "sample filtering rewrote the operator input"
FAKE_SAMPLE_FILTER_REFUSE=1 run_cluster run-job --name privacy --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 -- up --chat-sample "$raw"
{ ((RC != 0)) && ! grep -q '"kind":' "$tmp/out" && ! grep -q private "$tmp/out"; } ||
  fail "run-job printed a manifest or the refused sample after filtering failed: $(cat "$tmp/out")"
# A file over the ConfigMap's 1 MiB limit is refused, naming the limit.
local bigmix=$tmp/run-job-bigmix.json
head -c 1048577 /dev/zero | tr '\0' x >"$bigmix"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$bigmix" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job accepted a --mix file over the ConfigMap's 1 MiB limit"
grep -qF '1 MiB' "$tmp/out" || fail "run-job's refusal of an over-limit file does not name the limit: $(cat "$tmp/out")"
# It refuses a missing --, a bad image and a missing deadline.
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 up
((RC != 0)) || fail "run-job accepted args with no -- separator"
grep -qF -- '--' "$tmp/out" || fail "run-job's refusal of a missing -- does not name it: $(cat "$tmp/out")"
run_cluster run-job --name x --namespace dispatch-scratch --image not-a-digest --active-deadline-seconds 10 -- up
((RC != 0)) || fail "run-job accepted an --image that is not a digest"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" -- up
((RC != 0)) || fail "run-job accepted a missing --active-deadline-seconds"
# run-job itself makes no kubectl call; a status call gives part_end_check one to check carries -n.
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job part exited $RC: $(cat "$tmp/out")"
pass "run-job prints a v1 List in --namespace carrying a batch/v1 Job that runs cluster.sh <args...> in in-cluster mode, with serviceAccountName dispatch-scratch-runner (the one ServiceAccount) and its token mounted, backoffLimit 0, restartPolicy Never, the operator's activeDeadlineSeconds, POD_UID from the downward API, LEGION_ISSUE from the printing shell, the --image and resources for cluster.sh alone, and no secret value; it carries each local --mix, --reuse-copy, --chat-sample, --gateway-sample and --merge-window-sample file in a ConfigMap mounted read-only with the command line rewritten to the mounted path, refuses a file over 1 MiB, holds no kind but a batch/v1 Job and a v1 ConfigMap, makes no kubectl call and refuses a missing --, a bad image and a missing deadline"
}

part_incluster_up() {
# ---- up in in-cluster mode: no kubeconfig, no gh, no go, no git ------------------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-incluster-up
# The image's baked static loadgen, built here with the fake go so it answers oidc-mint; up in
# in-cluster mode installs it in place of a go build. Built before reset so its go call does not
# count against the "no go build" assertions below.
local incluster_loadgen=$tmp/incluster-loadgen
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
# The image's baked static fixturebuckets, which in-cluster up installs in place of a go build.
local incluster_fixturebuckets=$tmp/incluster-fixturebuckets
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
reset_fake
local envimg; envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
local listenerimg; listenerimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})
rm -f "$fake/gh.log"
: >"$fake/go.log"
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" "${cloudsql_args[@]}"
((RC == 0)) || fail "up in in-cluster mode exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
# It read no GitHub (no production file, no image walk), built no checker and ran no git archive.
[ ! -s "$fake/gh.log" ] || fail "up in in-cluster mode called gh: $(cat "$fake/gh.log")"
[ ! -s "$fake/git.log" ] || fail "up in in-cluster mode called git: $(cat "$fake/git.log")"
[ ! -s "$fake/go-dispatch.log" ] || fail "up in in-cluster mode built the stored-order checker: $(cat "$fake/go-dispatch.log")"
# The namespace's egress reaches no registry: every image, the listener, the pinned socat and runner
# images and nats.yaml's three, goes in by its own digest, unread.
! grep -q '/manifests/' "$fake/curl.log" || fail "up in in-cluster mode read a registry: $(grep -m1 '/manifests/' "$fake/curl.log")"
[ "$(jq -r .images.listener "$run_dir/state.json")" = "$listenerimg" ] || fail "state.json does not record the --listener-image by its digest: $(jq -r .images.listener "$run_dir/state.json")"
# No kubectl call passes a kubeconfig or a --context: it runs on the pod's ServiceAccount token.
! grep -qE -- '--kubeconfig|--context' "$fake/kubectl.log" || fail "up in in-cluster mode passed a kubeconfig or --context: $(grep -nE -- '--kubeconfig|--context' "$fake/kubectl.log" | head -n1)"
# state.json records in-cluster and the head's image by digest; it stages no envoy-dispatch checker.
jq -e '.in_cluster == true' "$run_dir/state.json" >/dev/null || fail "state.json does not record in_cluster true: $(jq -c '{in_cluster, production_repo}' "$run_dir/state.json")"
[ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$envimg" ] || fail "state.json does not record the --dispatch-image by digest: $(jq -r .images.dispatch "$run_dir/state.json")"
jq -e '.stored_order == null' "$run_dir/state.json" >/dev/null || fail "in-cluster up recorded a stored_order checker: $(jq -c .stored_order "$run_dir/state.json")"
[ ! -e "$run_dir/envoy-dispatch" ] || fail "in-cluster up staged a stored-order checker binary"
! grep -q -- "cp $run_dir/envoy-dispatch " "$fake/kubectl.log" || fail "in-cluster up copied a stored-order checker into the runner"
# The run's loadgen is the baked one, and the target guard still ran in the runner before any scale.
cmp -s "$incluster_loadgen" "$run_dir/loadgen" || fail "the run's loadgen is not the baked in-cluster loadgen"
cmp -s "$incluster_fixturebuckets" "$run_dir/fixturebuckets" || fail "the run's fixturebuckets is not the baked in-cluster one"
! grep -q 'fixturebuckets' "$fake/go.log" 2>/dev/null || fail "up in in-cluster mode built fixturebuckets: $(cat "$fake/go.log")"
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "in-cluster up ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "in-cluster up scaled Dispatch above 0"
# In-cluster, the Job's log is the run's one record: a stop that names a log of the run prints that
# log's last lines, and outside the mode it names the log alone.
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1; see $run_dir/logs/seed.log" "$tmp/out" &&
  grep -qF "the last 40 lines of $run_dir/logs/seed.log:" "$tmp/out"; } ||
  fail "in-cluster seed's stop did not print the last lines of the seed's log (exit $RC): $(cat "$tmp/out")"
FAKE_RC_FAIL_JOB=seed run_cluster seed --namespace "$ns"
{ ((RC != 0)) && grep -qF "loadgen seed ended with 1" "$tmp/out" && ! grep -qF 'the last 40 lines of' "$tmp/out"; } ||
  fail "seed's stop outside in-cluster mode printed a log's lines or did not stop (exit $RC): $(cat "$tmp/out")"
# A stop that names state.json prints none of it: the Job's log leaves the cluster, and state.json
# holds the run's credentials.
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets CLUSTER_TEST_JQ_FAULT='.hub_claim_gi' \
  run_cluster_override "$jq_fault" replay-mix --namespace "$ns" sf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix sf: reading the hub's claim from $run_dir/state.json failed" "$tmp/out" &&
  ! grep -qF "$(jq -r .secrets.pg_password "$run_dir/state.json")" "$tmp/out" && ! grep -qF 'the last 40 lines of' "$tmp/out"; } ||
  fail "in-cluster, a stop that names state.json printed its lines or did not stop (exit $RC): $(cat "$tmp/out")"
# --dispatch-image is refused outside in-cluster mode, and in-cluster up refuses --stored-order-source.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --dispatch-image "$envimg" "${cloudsql_args[@]}"
((RC != 0)) || fail "up accepted --dispatch-image outside in-cluster mode"
grep -qF 'in-cluster mode' "$tmp/out" || fail "up's refusal of --dispatch-image outside in-cluster mode does not say so: $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image "$listenerimg" --stored-order-source "$commit_ok" "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted --stored-order-source"
# An image with no digest has nothing in-cluster mode can read it from, so up refuses it by name.
: >"$fake/curl.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets \
  run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}" \
  --dispatch-image "$envimg" --listener-image ghcr.io/cybermonklabs/legion/envoy:listener "${cloudsql_args[@]}"
((RC != 0)) || fail "in-cluster up accepted a --listener-image with no digest"
grep -qF "image 'ghcr.io/cybermonklabs/legion/envoy:listener' names no digest" "$tmp/out" || fail "in-cluster up's refusal of a listener image with no digest does not name it: $(cat "$tmp/out")"
! grep -q '/manifests/' "$fake/curl.log" || fail "in-cluster up read a registry for a listener image with no digest: $(grep -m1 '/manifests/' "$fake/curl.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down of the in-cluster run exited $RC: $(cat "$tmp/out")"
pass "up in in-cluster mode runs on the pod's ServiceAccount token (no kubeconfig, no --context), reads no gh, reads no registry (every image by its own digest, the --listener-image's recorded as given), builds no checker and runs no git, takes the head's image by digest as --dispatch-image and requires --listener-image, uses the baked loadgen and fixturebuckets, records in_cluster true, stages no stored-order checker, still runs the target guard before any scale, prints the last lines of each log of the run a stop names, which outside the mode it names alone, and refuses --dispatch-image outside the mode, --stored-order-source inside it, and inside it an image with no digest, by name and with no registry read"
}

# reuse_up ROOT: a --database cloudsql run up, Dispatch at 0, and a finished copy.json file. Sets
# run, run_dir and reuse_file.
reuse_up() {
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$1
  export "${dsn_sentinel_env[@]}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
  ((RC == 0)) || fail "reuse setup: up --database cloudsql exited $RC: $(cat "$tmp/out")"
  run=$(jq -r .data.run "$fake/lock.json")
  run_dir=$LOADTEST_CLUSTER_ROOT/$run
  reuse_file=$tmp/reuse-copy.json
  jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
  # up ran its own target guard; drop it so a refused reuse is seen to run none.
  rm -f "$fake/guard-runs"
}

part_reuse() {
# ---- start --reuse-copy: starts Dispatch only on its own finished copy -----------------------------

reuse_up "$tmp/root-reuse"
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 0)) || fail "start --reuse-copy exited $RC: $(cat "$tmp/out")"
# It guarded the target, checked the copy-id was complete, and only then scaled Dispatch up.
grep -q 'copy -check-target -target cloudsql' "$fake/guard-runs" || fail "start --reuse-copy ran no target guard: $(cat "$fake/guard-runs" 2>/dev/null)"
grep -q -- '-copy-id copy-20261201T040000Z-m10' "$fake/reuse-checks" || fail "start --reuse-copy did not check the file's copy-id for completeness: $(cat "$fake/reuse-checks" 2>/dev/null)"
grep -qE 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "start --reuse-copy did not scale the copy's Dispatch to 1"
guard_at=$(grep -n 'copy -check-target' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$guard_at" ] && [ -n "$check_at" ] && [ -n "$scale_at" ] && ((guard_at < check_at && check_at < scale_at)) ||
  fail "start --reuse-copy's order is not guard, completeness check, scale (lines $guard_at, $check_at, $scale_at)"
# Once Dispatch served, it ran loadgen seed-finish on the copy as the runner job reuse-seed-finish
# and waited for its exit status, and only after that said the copy is ready: a copy whose first run
# stopped before seed-finish owes the search items fill, until which Dispatch refuses every search.
grep -q '^reuse-seed-finish sh -c' "$fake/runner-starts" || fail "start --reuse-copy started no runner job reuse-seed-finish: $(grep -oE '^[a-z-]+ sh -c' "$fake/runner-starts")"
grep -qE '/work/loadgen seed-finish -pg-file ' "$fake/runner-starts" ||
  fail "start --reuse-copy's reuse-seed-finish is not loadgen seed-finish -pg-file: $(grep -- /work/loadgen "$fake/runner-starts")"
healthz_at=$(grep -n 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
finish_at=$(grep -n 'sh reuse-seed-finish sh -c' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
waited_at=$(grep -n 'cat /work/logs/reuse-seed-finish.rc' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$healthz_at" ] && [ -n "$finish_at" ] && [ -n "$waited_at" ] && ((scale_at < healthz_at && healthz_at < finish_at && finish_at < waited_at)) ||
  fail "start --reuse-copy's order is not scale, /healthz, seed-finish's start, its wait (lines $scale_at, $healthz_at, $finish_at, $waited_at)"
finish_note_at=$(grep -n 'start --reuse-copy: finishing the seed on copy' "$tmp/out" | head -n1 | cut -d: -f1)
ready_note_at=$(grep -n "start --reuse-copy: the copy's Dispatch is up on copy" "$tmp/out" | head -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$finish_note_at" ] && [ -n "$ready_note_at" ] && ((finish_note_at < ready_note_at)) ||
  fail "start --reuse-copy said the copy is ready (line $ready_note_at of its output) before it finished the seed (line $finish_note_at): $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after start --reuse-copy exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy guards the target, checks the copy.json's copy-id is a complete copy on the run's database, and only then scales Dispatch up; once Dispatch serves it runs loadgen seed-finish and waits for it before it says the copy is ready"
}

part_reuse_foreign() {
# ---- start --reuse-copy refuses a foreign or unfinished copy, with no scale ------------------------

reuse_up "$tmp/root-reuse-foreign"
FAKE_REUSE=foreign run_cluster start --namespace "$ns" --reuse-copy "$reuse_file"
((RC == 1)) || fail "start --reuse-copy of a foreign copy exited $RC, not 1: $(cat "$tmp/out")"
[ -s "$fake/reuse-checks" ] || fail "start --reuse-copy ran no completeness check"
! grep -qE 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" ||
  fail "start --reuse-copy scaled Dispatch above 0 on a foreign copy: $(grep 'scale deployment dispatch' "$fake/kubectl.log")"
grep -qiF 'not a complete copy' "$tmp/out" || fail "start --reuse-copy's refusal does not say the copy is not complete: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused start exited $RC: $(cat "$tmp/out")"
pass "start --reuse-copy refuses a foreign or unfinished copy: it exits 1 and scales no Dispatch above 0"
}

part_tenfold() {
# ---- tenfold: up, restore, copy, replay-mix, down, in one Job, no judge -----------------------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold
export FAKE_FAST_SLEEP='70 30'
export "${pod_dsn_env[@]}"
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf "${embed_args[@]}")
# The pod's run restores the dump, so it needs the dump's bucket and prefix and takes no reuse,
# --recovery-point or --build-start; an outside database restored from the dump takes no
# --recovery-point either, and one no dump is restored into needs its build's start; merges need
# the GitHub fake; a phase above the copy's --multiple writes to replicas the copy lacks; a run of
# production's data with the fake needs the day's deliveries or the words that state it holds none,
# and either beside no fake is refused. Each is refused by name before anything is created.
local fimg dump_args=(--dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --private-projects "ACME,BETA")
fimg=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
for bad in "--private-projects ACME,BETA|--dump-bucket <bucket> is required" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --build-start $copy_build_start|--build-start is for a source no restore loaded" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --reuse-copy $replay_mix_file|--reuse-copy reuses a finished copy on a database outside the pod" \
  "--dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects ACME,BETA --merges-per-day 1450|--merges-per-day merges the open heads the GitHub fake's run seeds, so it needs --github-fake" \
  "${cloudsql_args[*]} --dump-bucket $restore_bucket --private-projects ACME,BETA --recovery-point $copy_recovery|--recovery-point is for a source no restore loaded; the copy reads" \
  "${cloudsql_args[*]} --private-projects ACME,BETA --recovery-point $copy_recovery|--build-start <RFC3339 UTC> is required" \
  "${dump_args[*]} --multiple 5 --background-multiple 10 --phase-duration 5m --embed-pending 1500|tenfold: --background-multiple 10 is above the copy's multiple 5 (--multiple)" \
  "${dump_args[*]} --github-fake sample --github-fake-image $fimg|needs --webhook-rates FILE, the named day's deliveries to production's listener, or --webhook-no-record WHY" \
  "${dump_args[*]} --webhook-no-record none|--webhook-no-record is for the deliveries naming the open heads the GitHub fake's run seeded (seeded-heads.json), and the run names no --github-fake"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done
# A sample of another day than the mix's is refused by up's check, which tenfold gives its mix,
# before anything is created.
jq '{day, source, lines}' "$legion_sample" >"$tmp/tenfold-legion-utc.json"
run_cluster tenfold "${up_args[@]/$legion_sample/$tmp/tenfold-legion-utc.json}" --dispatch-commit "$commit_ok" "${dump_args[@]}" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- "up: --legion-sample '$tmp/tenfold-legion-utc.json' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z (--mix '$replay_mix_file')" "$tmp/out"; } ||
  fail "tenfold took a Legion sample of the mix's UTC date: $(tail -n 3 "$tmp/out")"
no_create || fail "tenfold created something before refusing a sample of another day than the mix's"

# A window of 4 h at --rate-multiple 10 needs hub claims of 228Gi, 684Gi, which beside the dump's
# Postgres claim of 6426Gi pass the namespace's quota of 7032Gi: up refuses, naming the run's inputs,
# before anything is created.
local big_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 4h --probe both --name tf "${embed_args[@]}")
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${big_args[@]}"
{ ((RC != 0)) && grep -qF "is 6426Gi, more than the 6348Gi the namespace's quota leaves for the Postgres claim (requests.storage 7032Gi, of which the hub's 3 claims of 228Gi take 684Gi); its window of 30 + 14400 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 1351454 B/s × (10 × (30 + 14400) + 0 × 0) = 195014812200 B (181.6 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 228Gi" "$tmp/out"; } ||
  fail "tenfold took hub claims for a 4 h window that the quota cannot hold beside its Postgres claim: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing hub claims the quota cannot hold"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${mix_args[@]}"
((RC == 0)) || fail "tenfold exited $RC: $(cat "$tmp/out")"
# up installed the copy on the Postgres pod with the claim of production's size at multiple 7 with
# 30% free; the restore loaded the dump; copy chose its multiple from the read of production's
# counts within that multiple; replay-mix ran its window and wrote the database's CPU; down
# removed the lock.
grep -q '^# postgres.yaml:' "$fake/applied.yaml" || fail "tenfold's up applied no Postgres StatefulSet"
grep -q '^ *storage: 6426Gi$' "$fake/applied.yaml" || fail "tenfold's claim is not 642.6 GiB at multiple 7 with 30% free (6426Gi): $(grep -n 'storage:' "$fake/applied.yaml")"
grep -q '^ *storage: 20Gi$' "$fake/applied.yaml" || fail "tenfold's 2 min window at multiple 10 did not take the hub claims' floor, 20Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
grep -qE "/work/loadgen copy -target incluster .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -max-multiple 7 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply does not choose its multiple from the default counts within the claim's multiple: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold did not run the copy's ranking"
grep -q '^replay-mix-tf ' "$fake/runner-starts" || fail "tenfold did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold's replay-mix did not run the mix"
grep -q ':/work/steps/tf/db-cpu.json' "$fake/kubectl.log" || fail "tenfold's replay-mix wrote no db-cpu.json into the runner"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down (the lock is still there)"
# The order: the restore, then the copy's multiply, then replay-mix's run, then down.
restore_at=$(grep -n 'exec -i restore-q8x4m -c restore' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
mult_at=$(grep -n 'copy-multiply' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$restore_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] && ((restore_at < mult_at && mult_at < run_at && run_at < down_at)) ||
  fail "tenfold's order is not restore, copy, replay-mix, down (lines $restore_at, $mult_at, $run_at, $down_at)"
# It runs no judge: judge-input and job-files reach the Job's log, loadgen judge does not.
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold ran loadgen judge; the judge runs in the issue pod, not in the Job"
grep -q 'loadgen judge-input' "$fake/kubectl.log" || fail "tenfold did not leave the judge's input in the Job's log (judge-input)"
grep -q 'job-files' "$fake/kubectl.log" || fail "tenfold did not run job-files to write the run's files to the Job's log"

# On a database outside the pod, tenfold restores nothing and copies from the --recovery-point,
# with the --build-start the run gives.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${mix_args[@]}"
((RC == 0)) || fail "tenfold --database cloudsql exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/restore-job.log" ] || fail "tenfold on a database outside the pod created the restore Job"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 10 -private-projects ACME,BETA .* -recovery-point $copy_recovery -build-start $copy_build_start -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the outside database lacks -multiple 10, -recovery-point and -build-start: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
[ ! -s "$fake/pod-cpu.log" ] || fail "tenfold on a database outside the pod ran loadgen pod-cpu"
[ ! -f "$fake/lock.json" ] || fail "tenfold --database cloudsql did not run down"
pass "tenfold runs up, restore, copy, replay-mix and down in one process on the copy's Postgres pod by default, in that order, with the claim of production's size at multiple 7 and the copy choosing its multiple from production's counts, writes the database's CPU, leaves the judge's input in the Job's log and runs no judge; on a database outside the pod it restores nothing; its refusals come before anything is created"
}

part_tenfold_github_fake() {
# ---- tenfold --github-fake: the heads seed, the fake, the intake-record seed and the replay's fake -

local fake_image change pr_at fake_at scale_at seed_at run_at stub_at render_at creds_at settings_at replay_token mw_sample=$tmp/merge-window-sample.json
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
change='move 0.5 GET /api/v1/issues/{key}/results -> GET /api/v2/issues/{key}/checks'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake
export FAKE_FAST_SLEEP='70 30'
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change 'move 0.5 GET /api/v1/issues/{key}/results' --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merge-window-no-record "the test's merge window worker has no record of the day"
{ ((RC != 0)) && grep -q -- "--mix-change 'move 0.5 GET /api/v1/issues/{key}/results' is not" "$tmp/out"; } ||
  fail "tenfold took a --mix-change with no target: exit $RC"

reset_fake
# A sample of production's worker's answers for the merge window's stand-in to draw from.
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, the worker'"'"'s container", "lines": [' \
  '{"time": "2026-11-30T09:00:00Z", "message": "merge window: answered conflict questions", "duration": "1.2s"},' \
  '{"time": "2026-11-30T09:01:00Z", "message": "merge window: answered forward-merge questions", "duration": "300ms"}]}' >"$mw_sample"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --mix-change "$change" --github-fake sample --github-fake-image "$fake_image" --ci-revisions-seed \
  --merges-per-day 1450 --merge-views 20 --merge-window-sample "$mw_sample" --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
# The heads seed ran in the runner on the copy's DSN, writing the list the fake's -repos is read from,
# naming production's merge window repositories for a seed's clone heads, and giving no delivery
# settings, which go through the route of the copy's Dispatch once it and the fake serve.
# shellcheck disable=SC2016 # "$f" is the runner's own shell variable, matched as written.
{ grep -q '^pr-heads sh -c' "$fake/runner-starts" &&
  grep -qF '/work/loadgen pr-heads -pg-file "$f" -copy /work/copy/copy.json -out /work/copy/seeded-heads.json -seed-repos cybermonklabs/legion,theorem-labs/agent-infra' "$fake/runner-starts" &&
  ! grep -F '/work/loadgen pr-heads ' "$fake/runner-starts" | grep -qF -- '-delivery-settings'; } ||
  fail "tenfold --merges-per-day ran no loadgen pr-heads on the copy naming the merge window repositories, or gave it -delivery-settings: $(grep -- /work/loadgen "$fake/runner-starts")"
# The fake is the loadtest image's loadgen github-fake, at the sampled delay, serving the heads'
# repositories and reading the copy's open and merged heads from the copy's database (-pg-file),
# whose DSN its pod composes from the run's address and login; no ConfigMap carries the heads.
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/gears,acme/widgets,cybermonklabs/legion"
# The order: the heads seed and the fake's rollout before the copy's Dispatch starts, the
# intake-record seed after it serves, and the replay after both, naming the fake and the change.
pr_at=$(grep -n -m1 'pr-heads' "$fake/kubectl.log" | cut -d: -f1)
fake_at=$(grep -n -m1 'rollout status deployment/github-fake' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
seed_at=$(grep -n -m1 'ci-revisions-seed' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$pr_at" ] && [ -n "$fake_at" ] && [ -n "$scale_at" ] && [ -n "$seed_at" ] && [ -n "$run_at" ] &&
  ((pr_at < fake_at && fake_at < scale_at && scale_at < seed_at && seed_at < run_at)) ||
  fail "tenfold's order is not pr-heads, the fake's rollout, Dispatch up, ci-revisions-seed, the replay (kubectl.log lines $pr_at, $fake_at, $scale_at, $seed_at, $run_at)"
# Once the copy's Dispatch and the fake serve and the replay's personal token is made, and before
# the window, loadgen delivery-settings gives a copy that holds no delivery settings those the
# merges driver reads, as that token's bearer, keeping its record beside the copy.
creds_at=$(grep -n -m1 'loadgen mix-credentials' "$fake/kubectl.log" | cut -d: -f1)
settings_at=$(grep -n -m1 'loadgen delivery-settings' "$fake/kubectl.log" | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$creds_at" ] && [ -n "$settings_at" ] && ((fake_at < settings_at && scale_at < settings_at && creds_at < settings_at && settings_at < run_at)) ||
  fail "tenfold's delivery settings are not given after the fake, Dispatch up and the replay's credentials, and before the replay (kubectl.log lines fake $fake_at, Dispatch $scale_at, credentials $creds_at, settings $settings_at, replay $run_at)"
replay_token=$(grep '^replay-mix-tf ' "$fake/runner-starts" | grep -o -- '-personal-token-file /work/secrets/mix-tf\.[^ ]*' | cut -d' ' -f2)
{ [ -n "$replay_token" ] && [ "$(cat "$fake/delivery-settings-runs" 2>/dev/null)" = "/work/loadgen delivery-settings -url http://dispatch.loadtest-test.svc:8766 -token-file $replay_token -out /work/copy/delivery-settings.json" ]; } ||
  fail "the delivery settings are not given once by loadgen delivery-settings through the copy's Dispatch as the replay's personal token ($replay_token), its record beside the copy: $(cat "$fake/delivery-settings-runs" 2>/dev/null)"
{ grep -q '^ci-revisions-seed sh -c' "$fake/runner-starts" &&
  grep -qF '/work/loadgen ci-revisions-seed -nats nats://nats.loadtest-test.svc:4222 -heads /work/copy/seeded-heads.json -dispatch http://dispatch.loadtest-test.svc:8766 -replicas 3 ' "$fake/runner-starts"; } ||
  fail "the intake-record seed is not loadgen ci-revisions-seed on the copy's NATS and Dispatch at 3 replicas: $(grep -- ci-revisions-seed "$fake/runner-starts")"
grep -qF -- '-github-fake http://github-fake.loadtest-test.svc:9022' "$fake/runner-starts" ||
  fail "the replay does not read the fake's counts (-github-fake)"
grep -qF -- "-mix-change $change" "$fake/runner-starts" || fail "the replay does not carry the mix change"
# The merges driver merges the heads the fake's run seeded, at the rate and with the views given,
# and reads whether the load test gave the copy its delivery settings from delivery-settings' record.
grep -qF -- '-merges-per-day 1450 -merge-heads /work/copy/seeded-heads.json -merge-settings /work/copy/delivery-settings.json -merge-views 20' "$fake/runner-starts" ||
  fail "the replay does not run the merges driver on the seeded heads and delivery-settings' record: $(grep '^replay-mix-tf ' "$fake/runner-starts")"
# Production's merge window runs on the copy for production's repositories the fake serves, its
# bot at production's settings and with no queue cap, asking loadgen stub-merge-window of the
# loadtest image, which draws its answer times from the run's sample, carried in ConfigMap
# stub-merge-window-sample: that ConfigMap and the stand-in roll out, then Dispatch is rendered
# again naming it and the repositories, and only then starts.
awk '/^# stub-merge-window.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# stub-merge-window.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/stub-merge-window.yaml"
{ grep -q "image: $fake_image" "$tmp/stub-merge-window.yaml" &&
  grep -qxF '            - "-sample=/etc/stub-merge-window/sample.json"' "$tmp/stub-merge-window.yaml" &&
  ! grep -qF -- '-no-record=' "$tmp/stub-merge-window.yaml" &&
  grep -A3 -- '- name: sample' "$tmp/stub-merge-window.yaml" | grep -q 'name: stub-merge-window-sample' &&
  grep -qx '      port: 8780' "$tmp/stub-merge-window.yaml"; } ||
  fail "tenfold --github-fake ran no loadgen stub-merge-window of $fake_image drawing from the mounted sample behind Service stub-merge-window:8780: $(cat "$tmp/stub-merge-window.yaml")"
awk '/^\{$/ { b = ""; o = 1 } o { b = b $0 "\n" } /^\}$/ && o { if (b ~ /"stub-merge-window-sample"/) printf "%s", b; o = 0 }' "$fake/applied.yaml" >"$tmp/stub-merge-window-sample.json"
[ "$(jq -r '.metadata.labels["dispatch-loadtest/run"] != null and (.data["sample.json"] | fromjson) == $s[0]' --slurpfile s "$mw_sample" "$tmp/stub-merge-window-sample.json" 2>/dev/null | head -n1)" = true ] ||
  fail "ConfigMap stub-merge-window-sample does not hold the run's --merge-window-sample under the run's label: $(cat "$tmp/stub-merge-window-sample.json")"
stub_at=$(grep -n -m1 'rollout status deployment/stub-merge-window' "$fake/kubectl.log" | cut -d: -f1)
render_at=$(awk -v s="${stub_at:-0}" 'NR > s && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$stub_at" ] && [ -n "$render_at" ] && ((fake_at < stub_at && stub_at < render_at && render_at < scale_at)); } ||
  fail "tenfold did not roll out the stand-in after the fake and render Dispatch again before it started (fake $fake_at, stand-in $stub_at, render $render_at, scale $scale_at)"
dispatch=$(doc_of Deployment dispatch)
for want in '{name: DISPATCH_MERGE_WINDOW_REPOS, value: "cybermonklabs/legion"}' \
  '{name: DISPATCH_MERGE_WINDOW_WORKER_URL, value: "http://stub-merge-window.loadtest-test.svc:8780"}' \
  '{name: DISPATCH_MERGE_BOT_MODES, value: "cybermonklabs/legion=off"}' '{name: DISPATCH_MERGE_BOT_GROUP_SIZES, value: "cybermonklabs/legion=8"}'; do
  grep -qxF -- "            - $want" <<<"$dispatch" || fail "the copy's Dispatch does not set $want: $(grep -n 'DISPATCH_MERGE' <<<"$dispatch")"
done
! grep -q 'DISPATCH_MERGE_WINDOW_QUEUE_CAPS' <<<"$dispatch" || fail "the copy's Dispatch sets a merge queue cap, which production sets for no repository"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
jq -e '.stub_merge_window == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, the worker'"'"'s container", answers: 2, p50_seconds: 1.2, p95_seconds: 3.4}
  and .github_fake.merge_window == {repos: "cybermonklabs/legion", bot_modes: "cybermonklabs/legion=off", bot_group_sizes: "cybermonklabs/legion=8"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not name the stand-in's answer time, loadgen stub-merge-window -describe's of the sample, and the merge window: $(jq -c '{stub_merge_window, github_fake}' "$run_dir/state.json")"
# The step's stand-ins.json names the merge window's answer time beside the answerer's, the model
# gateway's, the sign-in's, the broker's and the stub embedder's, at the fallbacks for the no-record
# words the run gave, and the Legion daemons' and the file store's, each with what it served in the
# window, and goes into the Job's log with the step's files.
jq -e --slurpfile st "$run_dir/state.json" '{alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0} as $s | . == {merge_window: ($st[0].stub_merge_window + {served: $s}),
    chat: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s answerer has no record of the day", served: $s},
    model_gateway: {answer_time: "fallback", latency: "5s", why: "the test'"'"'s model gateway has no record of the day", served: $s},
    identity: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s sign-in has no record of the day", served: $s},
    secrets_broker: {answer_time: "fallback", latency: "1s", why: "the test'"'"'s broker has no record of the day", served: $s},
    embed: {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day", served: $s},
    embed_documents: {answer_time: "fallback", latency: "100ms", why: "production logs no line of a document embedding call", served: $s},
    legion: ($st[0].stub_legion + {served: $s}), file_store: ($st[0].stub_file_store + {served: $s})}' \
  "$run_dir/steps/tf/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name the merge window's sample, the other stand-ins' fallbacks, and the Legion daemons' and the file store's, each with what it served: $(cat "$run_dir/steps/tf/stand-ins.json" 2>/dev/null)"
grep -qE '^tf [^ ]+ .* stand-ins\.json( |$)' "$fake/job-files-runs" || fail "replay-mix did not ship stand-ins.json with the step's files: $(cat "$fake/job-files-runs")"
# Production's other merge window repository has no head in the copy (as for a repository the
# copy's scrub renamed), so the window runs without it and the run says so.
grep -qF "the copy holds no head of production's merge window repository theorem-labs/agent-infra under that name" "$tmp/out" ||
  fail "tenfold did not name theorem-labs/agent-infra, which the copy holds no head of, as left out of the merge window: $(grep -F 'merge window' "$tmp/out")"

# A refusal of loadgen delivery-settings stops the run, naming the command's message, before the
# replay runs.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake-settings-refused
FAKE_DELIVERY_SETTINGS_FAIL=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merges-per-day 1450 --merge-window-sample "$mw_sample" \
  --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -qF 'loadgen delivery-settings gave the copy no delivery settings: ' "$tmp/out" &&
  grep -qF 'refused the delivery settings of theorem-labs/agent-infra: 409 {"code":"DELIVERY_SETTINGS_ACCESS"}' "$tmp/out"; } ||
  fail "tenfold went on after loadgen delivery-settings was refused, or did not name its message: exit $RC: $(grep -F delivery "$tmp/out")"
! grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold ran the replay after loadgen delivery-settings was refused"

# A copy that holds no head gives the fake no repository to serve, and tenfold stops before the
# copy's Dispatch starts.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-github-fake-none
FAKE_SEEDED_HEADS_EMPTY=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
{ ((RC != 0)) && grep -q 'name no repository the fake can serve' "$tmp/out"; } || fail "tenfold went on with a copy that holds no head: exit $RC"
! grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" || fail "tenfold started the copy's Dispatch with no fake to answer it"
pass "tenfold --github-fake writes the copy's heads (loadgen pr-heads) and rolls out the fake on their repositories, then loadgen stub-merge-window drawing from the run's --merge-window-sample (ConfigMap stub-merge-window-sample), and renders the copy's Dispatch with production's merge window for the repositories of it the fake serves, the stand-in as its worker and production's bot settings, before Dispatch starts; it seeds the copy of intake's record once Dispatch serves, and replays with the fake's counts, the mix change and the merges driver on the seeded heads, its stand-ins.json naming the sample's answer time; loadgen delivery-settings gives the copy delivery settings through Dispatch's route as the replay's personal token before the replay, whose merges driver reads its record; a refusal of it, a malformed change and a copy with no head stop it"
}

# github_fake_reads_the_database FILE IMAGE REPOS: FILE, the applied github-fake.yaml of a run on
# cloudsql_args' database, runs loadgen github-fake of IMAGE at the sampled delay on REPOS, reading
# the copy's heads from the database through a DSN file its pod composes from the run's address and
# login Secret (-pg-file), and no ConfigMap of the heads was applied.
github_fake_reads_the_database() {
  grep -q "image: $2" "$1" || fail "the fake's Deployment does not run $2"
  # shellcheck disable=SC2016 # "$f" is the pod's own shell variable, matched as written.
  grep -qF "exec /usr/local/bin/loadgen github-fake -listen :9022 -latency \"sample\" -repos \"$3\" -pg-file \"\$f\"" "$1" ||
    fail "the fake does not serve $3 at the sampled delay from the copy's database (-pg-file): $(grep -n 'loadgen' "$1")"
  { grep -A1 -- '- name: DSN_HOST' "$1" | grep -qF "value: \"$cloudsql_host\"" &&
    grep -A3 -- '- name: DSN_USER' "$1" | grep -qF "name: $cloudsql_secret" &&
    grep -A3 -- '- name: DSN_PASSWORD' "$1" | grep -qF "name: $cloudsql_secret"; } ||
    fail "the fake's pod does not read the run's database by its address and login Secret $cloudsql_secret: $(grep -n -A3 'DSN_' "$1")"
  ! grep -qF 'github-fake-heads' "$fake/applied.yaml" || fail "a ConfigMap of the heads was applied"
}

part_github_fake_heads() {
# ---- the fake reads the copy's heads from its database, so a list past a ConfigMap's 1 MiB serves ----

local fake_image list
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-github-fake-heads
export "${dsn_sentinel_env[@]}"
FAKE_SEEDED_HEADS_LARGE=1 run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --github-fake on a copy whose list of heads is past 1 MiB exited $RC: $(cat "$tmp/out")"
list=$(find "$LOADTEST_CLUSTER_ROOT" -name seeded-heads.json -print -quit)
{ [ -n "$list" ] && (($(wc -c <"$list") > 1048576)); } || fail "UNKNOWN: the copy's list of heads ($list) is not past 1 MiB, so this run proves nothing"
awk '/^# github-fake.yaml:/ { d = 1 } /^# [a-z-]+\.yaml(\.tmpl)?:/ && !/^# github-fake.yaml:/ { d = 0 } d' "$fake/applied.yaml" >"$tmp/github-fake.yaml"
github_fake_reads_the_database "$tmp/github-fake.yaml" "$fake_image" "acme/widgets"
{ grep -q 'rollout status deployment/github-fake' "$fake/kubectl.log" && grep -q 'scale deployment dispatch --replicas 1' "$fake/kubectl.log"; } ||
  fail "tenfold did not roll out the fake and start the copy's Dispatch on a copy whose list of heads is past 1 MiB"
pass "tenfold --github-fake rolls out the fake reading the copy's open and merged heads from the copy's database through a DSN its pod composes from the run's address and login Secret, with no ConfigMap of the heads, so a copy whose list of heads is past 1 MiB starts"
}

part_merge_group_cancel() {
# ---- --github-fake: production's merge-group cancel under a throwaway cancel App -------------------

local fake_image dispatch run_dir cc app_pem cancel_pem
fake_image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'f%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel
export FAKE_FAST_SLEEP='70 30'
export "${dsn_sentinel_env[@]}"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" "${embed_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf \
  --github-fake sample --github-fake-image "$fake_image" --merge-window-no-record "the test's merge window worker has no record of the day" \
  --webhook-no-record "the test's day holds no delivery"
((RC == 0)) || fail "tenfold --github-fake exited $RC: $(cat "$tmp/out")"
# The fake serves cybermonklabs/legion (the heads' repositories), so the copy's Dispatch cancels
# production's entry of it, under the cancel App production names, with a throwaway client id and
# key of the run's Secret.
dispatch=$(doc_of Deployment dispatch)
grep -qxF -- '            - {name: DISPATCH_MERGE_GROUP_CANCELS, value: "cybermonklabs/legion/ci.yaml"}' <<<"$dispatch" ||
  fail "the copy's Dispatch does not cancel production's merge-group entry of the repository the fake serves: $(grep -n 'MERGE_GROUP\|CANCEL' <<<"$dispatch")"
for key in DISPATCH_CANCEL_APP_CLIENT_ID DISPATCH_CANCEL_APP_PEM_B64; do
  grep -q "key: $key$" <<<"$dispatch" || fail "the copy's Dispatch reads no $key from the run's Secret"
done
grep -A1 -- '- name: DISPATCH_CANCEL_APP_ID' <<<"$dispatch" | grep -qF 'value: "5341240"' ||
  fail "the copy's Dispatch does not name production's cancel App id: $(grep -A1 CANCEL_APP_ID <<<"$dispatch")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
cc=$(jq -r .github_fake.cancel_client_id "$run_dir/state.json")
[[ $cc =~ ^Iv1\.[0-9a-f]{16}$ ]] && [ "$cc" != "$(jq -r .github_fake.client_id "$run_dir/state.json")" ] ||
  fail "state.json holds no throwaway cancel App client id of its own: '$cc'"
grep -qxF "  DISPATCH_CANCEL_APP_CLIENT_ID: $cc" "$fake/applied.yaml" || fail "the run's Secret does not hold state.json's cancel App client id"
app_pem=$(awk '$1 == "DISPATCH_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
cancel_pem=$(awk '$1 == "DISPATCH_CANCEL_APP_PEM_B64:" { print $2; exit }' "$fake/applied.yaml")
{ [ -n "$cancel_pem" ] && [ "$cancel_pem" != "$app_pem" ] && base64 -d <<<"$cancel_pem" | openssl pkey -noout -text 2>/dev/null | grep -q 'Private-Key: (2048 bit'; } ||
  fail "the run's Secret holds no 2048-bit RSA key of its own as DISPATCH_CANCEL_APP_PEM_B64"
! grep -qF -- "$cancel_pem" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the cancel App's key is on a recorded command line or in the output"
grep -qF "the copy's Dispatch cancels the merge-group runs of cybermonklabs/legion/ci.yaml" "$tmp/out" ||
  fail "tenfold did not say the copy's merge-group cancel: $(grep -F 'merge-group' "$tmp/out")"
jq -e '.github_fake.merge_group_cancels == "cybermonklabs/legion/ci.yaml"' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the copy's merge-group cancels: $(jq -c .github_fake "$run_dir/state.json")"

# A run with no fake gets no cancel, no cancel App and no key.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-merge-group-cancel-none
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up with no fake exited $RC: $(cat "$tmp/out")"
! grep -qE 'DISPATCH_MERGE_GROUP_CANCELS|DISPATCH_CANCEL_APP_' "$fake/applied.yaml" || fail "a run that names no fake applied the merge-group cancel or its App"
run_cluster down --namespace "$ns"
pass "under --github-fake the copy's Dispatch runs production's merge-group cancel for its entry of the repository the fake serves, under production's cancel App id with a throwaway client id and 2048-bit key of the run's Secret kept off every command line; a run with no fake gets none of it"
}

part_incluster_replay_mix_fleet() {
# ---- in-cluster replay-mix --fleet takes each build's image by digest from --fleet-image ----------

local sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local dep_a=dispatch-aaaaaaaaaaaa dep_b=dispatch-bbbbbbbbbbbb
local img_a img_b
img_a=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '1%.0s' {1..64})
img_b=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf '2%.0s' {1..64})
replay_mix_setup "$tmp/root-incluster-fleet"
# A normal up ran; drop its gh log so the in-cluster replay-mix below is seen to walk gh for nothing.
rm -f "$fake/gh.log"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflt --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a,$sha_b=$img_b"
((RC == 0)) || fail "in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# Each build Deployment carries the image the flag gave by digest, and nothing walked gh.
grep -qF "image: $img_a" "$fake/applied.yaml" || fail "build $dep_a was not applied with its --fleet-image digest: $(grep -F 'image:' "$fake/applied.yaml" | head)"
grep -qF "image: $img_b" "$fake/applied.yaml" || fail "build $dep_b was not applied with its --fleet-image digest"
[ ! -s "$fake/gh.log" ] || fail "in-cluster replay-mix --fleet walked gh for a build image: $(cat "$fake/gh.log")"
jq -e --arg a "$sha_a" --arg b "$sha_b" --arg ia "$img_a" --arg ib "$img_b" '.[$a] == $ia and .[$b] == $ib' \
  "$run_dir/steps/iflt/images.json" >/dev/null ||
  fail "images.json does not map both fleet builds to their --fleet-image digests: $(cat "$run_dir/steps/iflt/images.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after in-cluster replay-mix --fleet exited $RC: $(cat "$tmp/out")"
# A --fleet build with no --fleet-image is refused by name before anything is applied.
replay_mix_setup "$tmp/root-incluster-fleet-missing"
rm -f "$fake/applied.yaml"
LOADTEST_CLUSTER_IN_CLUSTER=1 run_cluster replay-mix --namespace "$ns" iflm --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m \
  --fleet "$sha_a:1,$sha_b:2" --fleet-image "$sha_a=$img_a"
((RC != 0)) || fail "in-cluster replay-mix --fleet accepted a build with no --fleet-image"
grep -qF "$sha_b" "$tmp/out" || fail "the refusal does not name the build with no --fleet-image: $(cat "$tmp/out")"
! grep -q "name: $dep_b\$" "$fake/applied.yaml" || fail "a build with no --fleet-image was applied before the refusal"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused in-cluster fleet exited $RC: $(cat "$tmp/out")"
pass "in-cluster replay-mix --fleet takes each build's image by digest from --fleet-image (no gh walk), applies and maps both, and refuses by name a fleet build with no image before anything is applied"
}

part_tenfold_reuse() {
# ---- tenfold --reuse-copy: up, start --reuse-copy, replay-mix, down, no copy step -----------------

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-reuse
export FAKE_FAST_SLEEP='70 30'
local reuse_file=$tmp/tenfold-reuse-copy.json
jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
# A phase is held to the reused copy's multiple, read from its copy.json, before anything is created.
local reuse5=$tmp/tenfold-reuse-copy-m5.json phase_args=(--background-multiple 10 --phase-duration 5m --embed-pending 1500)
jq '. + {multiple: 5}' "$reuse_file" >"$reuse5"
for bad in "$reuse_file|tenfold: --reuse-copy '$reuse_file' records no multiple, which --background-multiple is held to" \
  "$reuse5|tenfold: --background-multiple 10 is above the copy's multiple 5 (--reuse-copy '$reuse5')"; do
  run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" --reuse-copy "${bad%%|*}" "${phase_args[@]}" \
    --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tfr
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold --reuse-copy took a phase it cannot hold to the copy's multiple: $(tail -n 3 "$tmp/out")"
  no_create || fail "tenfold created something before refusing a phase above the reused copy's multiple"
done
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${embed_args[@]}" \
  --reuse-copy "$reuse_file" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tfr
((RC == 0)) || fail "tenfold --reuse-copy exited $RC: $(cat "$tmp/out")"
grep -q '^# dispatch.yaml:' "$fake/applied.yaml" || fail "tenfold --reuse-copy's up applied no Dispatch Deployment"
[ -s "$fake/reuse-checks" ] || fail "tenfold --reuse-copy ran no completeness check"
grep -q -- '-copy-id copy-20261201T040000Z-m10' "$fake/reuse-checks" || fail "tenfold --reuse-copy did not check the file's copy-id: $(cat "$fake/reuse-checks")"
# No copy step: neither the multiply nor the copy's ranking ran.
! grep -q '^copy-multiply ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy multiply; it must reuse the finished copy"
! grep -q '^copy-rank-copy ' "$fake/runner-starts" || fail "tenfold --reuse-copy ran a copy ranking; it must reuse the finished copy"
grep -q '^replay-mix-tfr ' "$fake/runner-starts" || fail "tenfold --reuse-copy did not run replay-mix"
grep -q 'run -source mix' "$fake/kubectl.log" || fail "tenfold --reuse-copy's replay-mix did not run the mix"
[ ! -f "$fake/lock.json" ] || fail "tenfold --reuse-copy did not run down (the lock is still there)"
# Order: the reuse guard and completeness check, then the reuse scale, then replay-mix's run, then down.
check_at=$(grep -n 'copy -check-complete' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
scale_at=$(grep -n 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
run_at=$(grep -n 'run -source mix' "$fake/kubectl.log" | head -n1 | cut -d: -f1)
down_at=$(grep -n -- 'delete ' "$fake/kubectl.log" | tail -n1 | cut -d: -f1)
# shellcheck disable=SC2015 # the || fail is the intended else when the ordering check is false
[ -n "$check_at" ] && [ -n "$scale_at" ] && [ -n "$run_at" ] && [ -n "$down_at" ] &&
  ((check_at < scale_at && scale_at < run_at && run_at < down_at)) ||
  fail "tenfold --reuse-copy's order is not check, reuse scale, replay-mix, down (lines $check_at, $scale_at, $run_at, $down_at)"
! grep -qE '/work/loadgen judge( |$)' "$fake/kubectl.log" "$fake/runner-starts" 2>/dev/null ||
  fail "tenfold --reuse-copy ran loadgen judge; the judge runs in the issue pod, not in the Job"
pass "tenfold --reuse-copy runs up, start --reuse-copy (its guard and completeness check) with no copy step, then replay-mix and down, in that order, running no judge"
}

# ---- the migrate step, the layout, the background work and the roll ---------------------------------

# env_block DOC: the envoy-dispatch container's env of a rendered Deployment or Job, its comment
# lines left out.
env_block() { awk '/^          env:$/ { on = 1; next } on && /^          [a-z]/ { exit } on && !/^ *#/' <<<"$1"; }

# job_event KIND NAME [AFTER [END]]: the kubectl.log line of the first job-events.log line of KIND
# (create, poll, delete) for the Job NAME past line AFTER (default 0), and, for a poll, of the end
# END; empty when there is none.
job_event() {
  awk -v k="$1" -v n="$2" -v a="${3:-0}" -v e="${4:-}" '$1 == k && $2 == n && $3 > a && (e == "" || $4 == e) { print $3; exit }' \
    "$fake/job-events.log" 2>/dev/null || true
}

part_migrate_order() {
# ---- the migrate Job of a build completes before any server of the build is created -------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd image new probe job dep env_job env_dep
local create complete running scale readyz roll_create roll_complete roll_apply roll_status
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-order
export FAKE_MIGRATE=carries FAKE_MIGRATE_POLLS=2
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.labels["dispatch-loadtest/role"] == "dispatch" then .status.startTime = "2026-12-20T10:00:05Z" else . end)' \
    "$fake/$f" >"$fake/$f.new" && mv -- "$fake/$f.new" "$fake/$f"
done
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
image=$(jq -r .images.dispatch "$run_dir/state.json")
# The probe: one pod of the image running migrate --help, with no env or volume of the copy.
probe=$(doc_of Job migrate-probe "$fake/jobs.yaml")
{ grep -qxF "          image: $image" <<<"$probe" && grep -qxF '          command: [/usr/local/bin/envoy-dispatch, migrate, --help]' <<<"$probe" &&
  ! grep -qE '^ +(env|volumeMounts|volumes):' <<<"$probe"; } || fail "the probe is not migrate --help of $image with no env: $probe"
jq -e '.migrate_step == true' "$run_dir/state.json" >/dev/null || fail "up did not record that the image carries envoy-dispatch migrate"
# The step: production's Job, the build's image and command, as the namespace's default
# ServiceAccount, with the copy's Dispatch env.
job=$(doc_of Job migrate-dispatch "$fake/jobs.yaml")
for want in "          image: $image" '          command: [/usr/local/bin/envoy-dispatch, migrate]' '  backoffLimit: 2' \
  '      restartPolicy: OnFailure' '          terminationMessagePolicy: FallbackToLogsOnError'; do
  grep -qxF -- "$want" <<<"$job" || fail "the migrate Job lacks '$want': $job"
done
! grep -q 'serviceAccountName' <<<"$job" || fail "the migrate Job names a ServiceAccount; it runs as the namespace's default"
dep=$(doc_of Deployment dispatch)
env_job=$(env_block "$job") env_dep=$(env_block "$dep")
{ [ -n "$env_dep" ] && [ "$env_job" = "$env_dep" ]; } ||
  fail "the migrate Job's env is not the copy's Dispatch env:"$'\n'"$(diff <(printf '%s\n' "$env_dep") <(printf '%s\n' "$env_job") || true)"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$env_dep" || fail "the build's servers do not run with DISPATCH_MIGRATE_STEP=on"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep" || fail "the build's servers are not ready on /readyz: $dep"
# Production's /readyz probe (infra/gcp's dispatch_kube.go): 2 s delay, every 5 s, 2 s timeout.
{ grep -qxF '            initialDelaySeconds: 2' <<<"$dep" && grep -qxF '            periodSeconds: 5' <<<"$dep" &&
  grep -qxF '            timeoutSeconds: 2' <<<"$dep"; } || fail "the /readyz probe's timings are not production's: $dep"
# The order: the Job created, polled while it runs, seen complete, and only then a server scaled.
create=$(job_event create migrate-dispatch)
complete=$(job_event poll migrate-dispatch 0 Complete)
running=$(awk '$1 == "poll" && $2 == "migrate-dispatch" && $4 == "running"' "$fake/job-events.log" | wc -l)
scale=$(grep -n -m1 -E -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && ((running == 2 && create < complete && complete < scale)); } ||
  fail "up did not create the migrate Job, wait out its two polls with no end and see it complete before it scaled a server (create $create, polls with no end $running, complete $complete, scale $scale)"
readyz=$(awk -v s="$scale" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$readyz" ] && grep -qF 'deployment dispatch: 1 pod(s) ready on /readyz' "$tmp/out"; } ||
  fail "up did not wait for the build's server on /readyz: $(cat "$tmp/out")"
! grep -qF 'http://127.0.0.1:8766/healthz' "$fake/kubectl.log" || fail "up waited on /healthz for a build with the migrate step"
grep -qxF "cluster.sh: migrate step: the Job migrate-dispatch completed at 2026-12-20T10:00:00Z; the build's server pods started at: dispatch-5d9c 2026-12-20T10:00:05Z" "$tmp/out" ||
  fail "up's log does not give the migrate Job's completion beside each server pod's start: $(grep -F 'migrate step' "$tmp/out")"
pass "up runs the probe of the image (migrate --help, no env), then the migrate Job of production's image and command with the copy's Dispatch env as the default account, waits until it completes, and only then scales the build's servers, which run DISPATCH_MIGRATE_STEP=on and are waited for on /readyz; its log gives the Job's completion beside each server pod's start"

# At a rollout: the to-build's probe and migrate Job, its completion, then the roll.
base=$(wc -l <"$fake/kubectl.log")
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout to a build with the migrate step exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
[ "$new" != "$image" ] || fail "rollout kept the image $image"
grep -qxF "          image: $new" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the rollout's migrate Job does not run the to-build's image $new"
roll_create=$(job_event create migrate-dispatch "$base")
roll_complete=$(job_event poll migrate-dispatch "$base" Complete)
roll_apply=$(awk -v b="$base" 'NR > b && / apply --server-side / { print NR; exit }' "$fake/kubectl.log")
roll_status=$(awk -v a="${roll_apply:-0}" 'NR > a && /rollout status deployment\/dispatch/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$roll_create" ] && [ -n "$roll_complete" ] && [ -n "$roll_apply" ] && [ -n "$roll_status" ] &&
  ((roll_create < roll_complete && roll_complete < roll_apply && roll_apply < roll_status)); } ||
  fail "rollout did not complete the to-build's migrate Job before it rolled (create $roll_create, complete $roll_complete, roll $roll_apply, wait $roll_status)"
grep -qxF "          image: $new" <<<"$(doc_of Deployment dispatch)" || fail "rollout did not roll dispatch to $new"
jq -e '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}' "$run_dir/rollout-$commit_roll.json" >/dev/null ||
  fail "the rollout's record does not name its migrate Job and its completion: $(cat "$run_dir/rollout-$commit_roll.json" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the migrate rollout exited $RC: $(cat "$tmp/out")"
pass "rollout runs the to-build's probe and migrate Job of its image and sees the Job complete before it rolls Dispatch, and its record names the Job and its completion"
}

part_migrate_failed() {
# ---- a migrate step that fails stops the run, naming its error ----------------------------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd commit_fleet=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb old jobfiles
local err='migrate: migrate database: 20261219120000_split_roles: column "roles" of relation "server_processes" already exists'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-failed
export FAKE_MIGRATE=carries
FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step that failed: $(cat "$tmp/out")"
{ grep -qF 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "up's stop does not name the step's error: $(cat "$tmp/out")"
! grep -qE -- 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up scaled a server of a build whose migrate step failed"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log || fail "logs/migrate-dispatch.log does not keep the Job's log"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

# At the backoff limit the Job controller deletes the OnFailure pod, so no pod and no log is left
# once the Job has failed: the stop names the message the pod's container left while the Job ran,
# not the error kubectl gives for a Job with no pod, and the run's log keeps that message.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-pod-gone
FAKE_MIGRATE_POD_GONE=1 FAKE_MIGRATE_POLLS=2 FAKE_MIGRATE_FAIL=$err run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a migrate step whose pod the Job controller deleted: $(cat "$tmp/out")"
stop=$(grep -F 'the migrate step failed: the Job migrate-dispatch of ' "$tmp/out") || stop=""
{ grep -qF -- "$err" <<<"$stop" && ! grep -qF 'timed out waiting for the condition' <<<"$stop"; } ||
  fail "up's stop does not name the message the deleted pod left while the Job ran: $(cat "$tmp/out")"
grep -qF -- "$err" "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log ||
  fail "logs/migrate-dispatch.log does not keep the deleted pod's last message: $(cat "$LOADTEST_CLUSTER_ROOT"/lt-*/logs/migrate-dispatch.log)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed step exited $RC: $(cat "$tmp/out")"

# At a rollout mid-window: the run stops, naming the step's error, with nothing rolled to the
# to-build and the run's loadgen jobs stopped.
replay_mix_setup "$tmp/root-migrate-failed-roll"
old=$(jq -r .images.dispatch "$run_dir/state.json")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollout-at 30s --to-commit "$commit_roll"
((RC != 0)) || fail "replay-mix went on past the to-build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollout-at stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix's stop does not name the step's error: $(cat "$tmp/out")"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "a Deployment was rolled to the build whose migrate step failed"
grep -qx 'replay-mix-mf' "$fake/runner-stops" || fail "the run's loadgen run was not stopped: $(cat "$fake/runner-stops" 2>/dev/null)"

# A --fleet build whose migrate step fails stops the run, naming the step's error, before any
# Deployment of that build is rendered or scaled and before the replay starts.
base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-fleet --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$commit_ok:1,$commit_fleet:1"
((RC != 0)) || fail "replay-mix --fleet went on past a build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--fleet stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --fleet's stop does not name the step's error: $(cat "$tmp/out")"
[ -n "$(jobs_created migrate-dispatch-aaaaaaaaaaaa "$base")" ] || fail "replay-mix --fleet ran no migrate Job of its first build"
! grep -q '^  name: dispatch-[0-9a-f]\{12\}$' "$fake/applied.yaml" || fail "replay-mix --fleet rendered a build Deployment although the first build's migrate step failed"
! awk -v b="$base" 'NR > b && /scale deployment dispatch-[0-9a-f]+ --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --fleet scaled a build up although the first build's migrate step failed"
[ -z "$(rline 'run -source mix')" ] || fail "replay-mix --fleet started the replay although a build's migrate step failed"

# An older build of --rollback-after-ddl whose migrate step fails stops the run, naming the step's
# error, once the run's own files are shipped, with no server of that build started and state.json
# still naming the run's build.
base=$(wc -l <"$fake/kubectl.log")
FAKE_MIGRATE_FAIL=$err run_cluster replay-mix --namespace "$ns" mf-rb --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --rollback-after-ddl "$commit_roll"
((RC != 0)) || fail "replay-mix --rollback-after-ddl went on past the older build's migrate step that failed: $(cat "$tmp/out")"
{ grep -qF -- '--rollback-after-ddl stopped the run' "$tmp/out" && grep -qF -- "$err" "$tmp/out"; } ||
  fail "replay-mix --rollback-after-ddl's stop does not name the step's error: $(cat "$tmp/out")"
jobfiles=$(rline 'job-files')
{ [ -n "$jobfiles" ] && [ -n "$(jobs_created migrate-dispatch "$jobfiles")" ]; } ||
  fail "replay-mix --rollback-after-ddl did not ship the run's own files and then run the older build's migrate Job (job-files $jobfiles)"
! awk -v j="$jobfiles" 'NR > j && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "replay-mix --rollback-after-ddl started a server of the older build whose migrate step failed"
{ [ "$(jq -r .images.dispatch "$run_dir/state.json")" = "$old" ] && [ "$(jq -r .dispatch_commit "$run_dir/state.json")" = "$commit_ok" ]; } ||
  fail "state.json moved to the older build whose migrate step failed: $(jq -c '{dispatch_commit, images}' "$run_dir/state.json")"
grep -qxF "          image: $old" <<<"$(doc_of Deployment dispatch)" || fail "Dispatch was rendered with the older build whose migrate step failed"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed roll exited $RC: $(cat "$tmp/out")"

# --no-migrate-job, c-copy-migrate's control: no Job runs, the build's servers wait on /readyz over
# a database no step migrated, and up stops with /readyz's answer.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-skipped
FAKE_READYZ_MISSING=1 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --no-migrate-job
((RC != 0)) || fail "up --no-migrate-job went on with servers never ready on /readyz: $(cat "$tmp/out")"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up --no-migrate-job ran the migrate Job"
grep -qF '/readyz answers {"ready":false,"missing":["migration 20261222175000_release_pass_receipts","pass parent-status-repair"]}' "$tmp/out" ||
  fail "up's stop does not name /readyz's answer: $(cat "$tmp/out")"
grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$(doc_of Deployment dispatch)" ||
  fail "up --no-migrate-job did not start the build's servers with the migrate step's setting"
jq -e '.migrate_job == false' "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not record --no-migrate-job"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after --no-migrate-job exited $RC: $(cat "$tmp/out")"
pass "a migrate Job that fails stops up, naming the step's error, with no server scaled; it stops replay-mix --rollout-at and its loadgen jobs, naming it, with nothing rolled, replay-mix --fleet before any build is rendered, scaled or loaded, and replay-mix --rollback-after-ddl with no server of the older build started; --no-migrate-job runs no Job and stops on /readyz's answer"
}

part_migrate_absent() {
# ---- a build whose image carries no migrate keeps the start before the step --------------------

local dep scale healthz
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-migrate-absent
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image without envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
{ [ -n "$(job_event create migrate-probe)" ] && [ -n "$(job_event delete migrate-probe)" ]; } || fail "up did not probe the image and delete its probe"
grep -qF 'carries no envoy-dispatch migrate' "$tmp/out" || fail "up did not say the image carries no migrate: $(cat "$tmp/out")"
jq -e '.migrate_step == false' "$run_dir/state.json" >/dev/null || fail "state.json does not record that the image carries no migrate"
[ -z "$(job_event create migrate-dispatch)" ] || fail "up ran a migrate Job for an image that carries no migrate"
dep=$(doc_of Deployment dispatch)
! grep -q 'DISPATCH_MIGRATE_STEP' <<<"$dep" || fail "a build without migrate runs with DISPATCH_MIGRATE_STEP"
grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/healthz]' <<<"$dep" || fail "a build without migrate is not ready on /healthz: $dep"
{ grep -qxF '            initialDelaySeconds: 5' <<<"$dep" && grep -qxF '            periodSeconds: 10' <<<"$dep" &&
  grep -qxF '            timeoutSeconds: 3' <<<"$dep"; } || fail "the /healthz probe's timings are not production's step-off ones: $dep"
scale=$(line_of 'scale deployment dispatch --replicas 1')
healthz=$(awk -v s="$scale" 'NR > s && /8766\/healthz/ { print NR; exit }' "$fake/kubectl.log")
[ -n "$healthz" ] || fail "up did not wait for a build without migrate on /healthz"
! grep -qF '8766/readyz' "$fake/kubectl.log" || fail "up read /readyz of a build without migrate"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "an image whose probe refuses migrate as an unknown subcommand runs no migrate command: its servers start as before, without DISPATCH_MIGRATE_STEP, ready on /healthz and waited for there"
}

# start_sites_problems FILE...: each problem of the start sites of the FILEs, cluster.sh and the files
# it sources, one a line, by the classes of part_start_sites (its caller's local array): a site whose
# function no class names, a class no site needs, and a site of a guarded function that a build
# carrying migrate can reach without the probe and the migrate step. Nothing where there is none.
# The count of sites goes to descriptor 3.
start_sites_problems() {
  local lines sites helpers=" " guarded=" " used=" " called=" " f line fn what text
  lines=$(mktemp "$tmp/start-site-lines.XXXXXX") sites=$(mktemp "$tmp/start-sites.XXXXXX")
  for f in "${!classes[@]}"; do
    case ${classes[$f]} in
      helper) helpers+="$f " ;;
      guarded) guarded+="$f " ;;
      "exempt: "?*) ;;
      *) printf '%s\n' "$f is classified '${classes[$f]}', which is none of helper, guarded, or exempt with a reason" ;;
    esac
  done
  # Every line of the FILEs that is no comment, as "FILE:LINE<TAB>FUNCTION<TAB>TEXT<TAB>CHAIN": FUNCTION
  # the function whose body holds it ("(top level)" outside any; a one-line function's body is its own
  # line), and CHAIN the if blocks of that function around it, outermost first, each
  # "LINE:then|else:p|x", p where every part of its condition tests the probe's answer
  # (MIGRATE_CARRIES, state.json's migrate_step) or up --no-migrate-job (migrate_job) and none is
  # negated. An if a line opens is not in that line's own chain.
  awk '
    function kind_of(c,   n, parts, i, p) {
      sub(/^(el)?if +/, "", c); sub(/; *then$/, "", c)
      gsub(/&&|\|\|/, "\034", c)
      n = split(c, parts, "\034")
      for (i = 1; i <= n; i++) {
        p = parts[i]; gsub(/^[ \t]+|[ \t]+$/, "", p)
        if (p ~ /^!/ || p !~ /MIGRATE_CARRIES|\.migrate_step|\.migrate_job != false/) return "x"
      }
      return "p"
    }
    function chain(   s, i) { s = ""; for (i = 1; i <= depth; i++) s = s (i > 1 ? "," : "") open[i] ":" branch[i] ":" kind[i]; return s }
    FNR == 1 { fn = ""; depth = 0; file = FILENAME; sub(/^.*\//, "", file) }
    /^[a-z_][a-z0-9_]*\(\) \{.*\}$/ { body = $0; sub(/^[^{]*\{/, "", body); print file ":" FNR "\t" substr($0, 1, index($0, "(") - 1) "\t" body "\t"; next }
    /^[a-z_][a-z0-9_]*\(\) \{/ { fn = substr($0, 1, index($0, "(") - 1); depth = 0; next }
    /^}$/ { fn = ""; depth = 0; next }
    {
      text = $0; sub(/^[[:space:]]+/, "", text)
      if (text == "" || substr(text, 1, 1) == "#") next
      print file ":" FNR "\t" (fn == "" ? "(top level)" : fn) "\t" text "\t" chain()
      if (fn == "") next
      if (text ~ /^if / && text ~ /; *then$/) { depth++; open[depth] = FNR; branch[depth] = "then"; kind[depth] = kind_of(text) }
      else if (text ~ /^elif / && depth > 0) { open[depth] = FNR; branch[depth] = "then"; kind[depth] = "x" }
      else if (text == "else" && depth > 0) { branch[depth] = "else" }
      else if (text ~ /^fi($|[ ;)|&])/ && depth > 0) { depth-- }
    }' "$@" >"$lines"
  # The start sites, as "FILE:LINE<TAB>FUNCTION<TAB>WHAT<TAB>CHAIN<TAB>TEXT", WHAT the helper the line
  # calls, or the kubectl write or the render it makes. A scale to 0 starts nothing, and the
  # listener is no Dispatch, so neither is a start site.
  awk -F'\t' -v helpers="$helpers" '
    BEGIN { n = split(helpers, h, " ") }
    {
      text = $3; what = ""
      if (text ~ /(^|[^A-Za-z0-9_$-])kube(ctl|_[a-z]+)?([^A-Za-z0-9_-][^|;&]*)? (scale|set image|rollout (restart|undo)|patch "?deploy)/) what = "kubectl"
      else if (text ~ /(apply_manifest|render_manifest)[^|;&]*[ \/"]dispatch\.yaml/) what = "dispatch.yaml"
      else for (i = 1; i <= n; i++) if (text ~ ("(^|[^A-Za-z0-9_$/.-])" h[i] "([ \t;)]|$)")) { what = h[i]; break }
      if (what == "") next
      if (text ~ /(scale_to|dispatch_scale_ready) +("[^"]*"|[^ ]+) +0([ ;)]|$)/ || text ~ /--replicas +0([ ;)]|$)/) next
      if (text ~ /scale_to +("\$\{P\})?listener"?([ ;)]|$)/) next
      print $1 "\t" $2 "\t" what "\t" $4 "\t" text
    }' "$lines" >"$sites"
  grep -qP '\tkubectl\t' "$sites" && grep -qP '\tdispatch\.yaml\t' "$sites" ||
    printf '%s\n' "the start-site inventory found no kubectl scale or no render of dispatch.yaml in $*, so its reading of the lines is broken"
  # Without the chain, which is empty outside any if block: read folds a run of tabs into one.
  while IFS=$'\t' read -r line fn what text; do
    [[ $helpers != *" $what "* ]] || called+="$what "
    if [ -z "${classes[$fn]:-}" ]; then
      printf '%s\n' "$line in $fn, which no class names, so it is neither guarded nor exempt with a reason: $text"
      continue
    fi
    used+="$fn "
  done < <(cut -f1-3,5- "$sites")
  # A guarded function's site is reached by a build that carries migrate only after the probe and
  # its migrate step where the probe comes first and either the site is in the else of a block on
  # the probe's answer (a build without migrate, or up --no-migrate-job), or a migrate_job_run comes
  # before it whose every if block the site is not inside is the then of a block on that answer.
  # A function's lines are in one file, so their order is their line numbers'.
  awk -F'\t' -v fns="$guarded" '
    function at(where) { sub(/^.*:/, "", where); return where + 0 }
    NR == FNR {
      if ($3 ~ /migrate_probe_result|\.migrate_step/ && !(($2) in probe)) probe[$2] = $1
      if ($3 ~ /(^|[^A-Za-z0-9_])migrate_job_run( |$)/) { nm[$2]++; mline[$2, nm[$2]] = $1; mchain[$2, nm[$2]] = $4 }
      next
    }
    index(fns, " " $2 " ") {
      ok = 0
      if (($2 in probe) && at(probe[$2]) < at($1)) {
        n = split($4, c, ",")
        for (i = 1; i <= n; i++) { split(c[i], e, ":"); if (e[2] == "else" && e[3] == "p") ok = 1 }
        for (k = 1; !ok && k <= nm[$2]; k++) {
          if (at(mline[$2, k]) >= at($1)) continue
          m = split(mchain[$2, k], mc, ","); good = 1
          for (j = 1; j <= m; j++) if (index("," $4 ",", "," mc[j] ",") == 0) { split(mc[j], e, ":"); if (e[2] != "then" || e[3] != "p") good = 0 }
          ok = good
        }
      }
      if (!ok) printf "%s in %s, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): %s\n", $1, $2, $5
    }' "$lines" "$sites"
  for f in "${!classes[@]}"; do
    [[ $used == *" $f "* ]] || printf '%s\n' "$f is classified ${classes[$f]%%:*}, but holds no start site of cluster.sh or a file it sources"
    [ "${classes[$f]}" != helper ] || [[ $called == *" $f "* ]] || printf '%s\n' "$f is classified helper, but no start site of cluster.sh or a file it sources calls it"
  done
  printf 'sites %s\n' "$(wc -l <"$sites")" >&3
}

part_start_sites() {
# ---- R18: each start of a Dispatch build in cluster.sh is guarded, or exempt with its reason ------

# classes: each function of cluster.sh that holds a start site, by its class. A start site is a line
# that scales a Deployment, sets its image, restarts, undoes or patches it (kubectl), or applies or
# renders manifests/dispatch.yaml, or a line that calls a helper. The classes:
#   helper: it starts what its caller names, so each line that calls it is a start site of its own;
#   guarded: it starts a build only after the probe of the build's image (migrate_probe_result, or
#     state.json's migrate_step, which the build's own probe recorded) and, for a build that carries
#     migrate, the build's migrate step (migrate_job_run), which start_sites_problems checks on its
#     if blocks; the cases of the parts migrate-order, migrate-failed, migrate-absent,
#     replay-mix-fleet and replay-mix-rollback-after-ddl prove what its start does;
#   exempt: REASON: it starts no server of a build whose probe and migrate step have not run.
local -A classes=(
  [scale_to]=helper
  [dispatch_scale_ready]=helper
  [apply_dispatch_one]=helper
  [apply_dispatch]=helper
  [dispatch_roll]=helper
  [apply_dispatch_rank]=helper
  [apply_dispatch_fleet]=helper
  [dispatch_start]=guarded
  [dispatch_rollout]=guarded
  [copy_run]=guarded
  [replay_prepare_start_dispatch]=guarded
  [replay_fleet_build_up]=guarded
  [replay_rollback_after_ddl]=guarded
  [up_run]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [redeploy_apply]="exempt: it renders each Deployment at 0 replicas once the probe of the build's image has set the render's migrate step setting and readiness path; dispatch_start runs the migrate step before it scales any of them"
  [github_fake_start]="exempt: it renders each Deployment at 0 replicas again with the merge window, of the build state.json names, whose probe set its migrate step setting and readiness path; dispatch_start, which its callers run next, runs the migrate step before it scales any of them"
  [stub_embed_start]="exempt: it rolls the run's own Deployments, of the build whose probe and migrate step ran before its servers first started, to a render that adds the stub embedder"
  [replay_phase_stop_pods]="exempt: it scales the run's own api and rooms Deployments, of the build whose probe and migrate step ran before its servers first started, back to their replicas once step 4 of the pre-window phase, which runs on layout split and so beside no --fleet build, has seen their pods gone"
  [replay_prewindow]="exempt: it scales the run's own dispatch-worker, of the build whose probe and migrate step ran before its servers first started, back to its replicas at step 7 of the pre-window phase, which runs on layout split and so beside no --fleet build, after its step 2 scaled it to 0"
  [prepare_natsfree_apply]="exempt: it renders a Dispatch with no NATS at 0 replicas; prepare_fill and prepare_m1_build scale it"
  [prepare_fill]="exempt: prepare_run runs it after prepare_migrate, which runs the head's build's migrate step on dispatch wherever up's probe of the build's image found migrate (state.json migrate_step) and up took no --no-migrate-job, as dispatch_start's condition is"
  [prepare_m1_build]="exempt: it starts the head's build on the 1x clone, a clone of dispatch made after prepare_migrate and prepare_fill ran that build on it"
)
local problems count mutated=$tmp/cluster-mutated.sh s
# The functions of the files cluster.sh sources are its own, so their start sites are its too.
local -a sourced=()
# shellcheck disable=SC2016 # cluster.sh's source lines, matched as written
while IFS= read -r s; do
  [ -f "${cluster%/*}/$s" ] || fail "cluster.sh sources $s, which is not beside it"
  sourced+=("${cluster%/*}/$s")
done < <(sed -n 's|^source "\$here/\([^"]*\)"$|\1|p' "$cluster")
((${#sourced[@]} > 0)) || fail "the start-site inventory found no file that cluster.sh sources, so its reading of the source lines is broken"
problems=$(start_sites_problems "$cluster" "${sourced[@]}" 3>"$tmp/start-sites-count")
[ -z "$problems" ] || fail "$(printf '%s\n' "R18's start sites of $cluster and the files it sources:" "$problems")"
count=$(awk '{ print $2 }' "$tmp/start-sites-count")
pass "each of the $count start sites of cluster.sh and the files it sources (${sourced[*]##*/}) (a scale above 0 of a Deployment other than the listener, a set image, or a render of dispatch.yaml, each a helper's or the call of one) is a helper's, guarded by the probe of its build's image and then, on every path a build that carries migrate takes, its migrate step, or exempt with its reason"

# A migrate step that a condition beside the probe's answer can skip leaves the starts after it in
# order but unguarded: the part names them.
awk '/^replay_fleet_build_up\(\) \{/ { f = 1 } f && /migrate_job != false/ { sub(/; then$/, " \\&\\& [ -z \"${FAST:-}\" ]; then") } /^}$/ { f = 0 } 1' "$cluster" >"$mutated"
# shellcheck disable=SC2016 # cluster.sh's own text, matched as written
grep -qF '&& [ -z "${FAST:-}" ]; then' "$mutated" || fail "the start-site case could not put a second condition on replay_fleet_build_up's migrate step"
problems=$(start_sites_problems "$mutated" "${sourced[@]}" 3>/dev/null)
# shellcheck disable=SC2016 # the problem quotes cluster.sh's line as written
grep -qF 'in replay_fleet_build_up, which is classified guarded, starts where a build that carries migrate can reach it without the probe of its image and then its migrate step (migrate_job_run): apply_dispatch_fleet "$d" "$image" on /readyz' <<<"$problems" ||
  fail "a fleet build's start after a migrate step a second condition can skip was not named: $problems"
pass "a start after a migrate step that a condition beside the probe's answer can skip is named, although it comes after that step in the function's lines"
}

# selects SERVICE DEPLOYMENT: every key and value of the rendered Service's selector is a label of
# the rendered Deployment's pod template.
selects() {
  local kv
  local -a sel=() labels=()
  mapfile -t sel < <(awk '/^  selector:$/ { on = 1; next } on && /^    [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$1")
  mapfile -t labels < <(awk '/^  template:$/ { t = 1 } t && /^      labels:$/ { on = 1; next } on && /^        [^ ]/ { sub(/^ +/, ""); print; next } on { exit }' <<<"$2")
  ((${#sel[@]} > 0)) || return 1
  for kv in "${sel[@]}"; do
    printf '%s\n' "${labels[@]}" | grep -qxF -- "$kv" || return 1
  done
}

part_layout_split() {
# ---- --layout split: a Deployment of api,rooms and one of worker, the load reaching api alone ----

local api worker want svc bad flags
# shellcheck disable=SC2054 # each --*-pools value is one comma-separated flag value, not two elements
local split_args=(--layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi --api-pools DISPATCH_POOL_SIZE_SHARED=48,DISPATCH_POOL_SIZE_LEASES=40
  --worker-cpu 4 --worker-memory 8Gi --worker-pools DISPATCH_POOL_SIZE_OUTBOX=4,DISPATCH_POOL_SIZE_SHARED=16)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-split
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${split_args[@]}"
((RC == 0)) || fail "up --layout split exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
jq -e '.layout == "split" and .deployments == [
  {name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48", DISPATCH_POOL_SIZE_LEASES: "40"}},
  {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {DISPATCH_POOL_SIZE_OUTBOX: "4", DISPATCH_POOL_SIZE_SHARED: "16"}}]' \
  "$run_dir/state.json" >/dev/null || fail "state.json does not keep the layout and its Deployments: $(jq -c '{layout, deployments}' "$run_dir/state.json")"
api=$(doc_of Deployment dispatch) worker=$(doc_of Deployment dispatch-worker)
for want in '            - {name: DISPATCH_ROLES, value: "api,rooms"}' '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "48"}' \
  '            - {name: DISPATCH_POOL_SIZE_LEASES, value: "40"}' '              cpu: "8"' '              memory: 16Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$api" || fail "the Deployment dispatch lacks '$want': $api"
done
for want in '            - {name: DISPATCH_ROLES, value: "worker"}' '            - {name: DISPATCH_POOL_SIZE_OUTBOX, value: "4"}' \
  '            - {name: DISPATCH_POOL_SIZE_SHARED, value: "16"}' '              cpu: "4"' '              memory: 8Gi' \
  "              value: http://dispatch.$ns.svc:8766"; do
  grep -qxF -- "$want" <<<"$worker" || fail "the Deployment dispatch-worker lacks '$want': $worker"
done
! grep -q 'DISPATCH_POOL_SIZE_OUTBOX' <<<"$api" || fail "the api Deployment sizes the worker's outbox pool"
{ grep -q -- 'scale deployment dispatch --replicas 2' "$fake/kubectl.log" && grep -q -- 'scale deployment dispatch-worker --replicas 1' "$fake/kubectl.log"; } ||
  fail "up did not start each Deployment at its replicas: $(grep 'scale deployment' "$fake/kubectl.log")"
# The Services the load calls select the pods of dispatch, and none of dispatch-worker.
for svc in dispatch dispatch-pprof; do
  selects "$(doc_of Service "$svc")" "$api" || fail "Service $svc does not select the pods of dispatch: $(doc_of Service "$svc")"
  ! selects "$(doc_of Service "$svc")" "$worker" || fail "Service $svc selects the pods of dispatch-worker: $(doc_of Service "$svc")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --layout split exited $RC: $(cat "$tmp/out")"
pass "up --layout split renders the Deployment dispatch of api,rooms and dispatch-worker of worker, each with its roles, size, pool sizes and replicas, keeps them in state.json, and the Services the load calls select the api pods alone"

# --layout all, the default, still renders one Deployment of every role, with no roles setting.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-layout-all
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
api=$(doc_of Deployment dispatch)
{ [ -n "$api" ] && [ -z "$(doc_of Deployment dispatch-worker)" ]; } || fail "layout all does not render one Deployment of Dispatch"
! grep -q 'DISPATCH_ROLES' <<<"$api" || fail "layout all sets DISPATCH_ROLES"
selects "$(doc_of Service dispatch)" "$api" || fail "layout all's Service does not select its pods"
jq -e '.layout == "all" and .deployments == [{name: "dispatch", roles: ["all"], replicas: 1, cpu: "16", memory: "32Gi", pools: {}}]' \
  "$LOADTEST_CLUSTER_ROOT"/lt-*/state.json >/dev/null || fail "state.json does not keep layout all"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"

# Each malformed layout flag is refused by name before anything is created.
for bad in "--layout both|--layout 'both' is not all" "--api-replicas 2|--api-replicas is only for --layout split" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_OUTBOX=2|sizes DISPATCH_POOL_SIZE_OUTBOX, a pool the api,rooms Deployment does not open" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_NOPE=2|holds 'DISPATCH_POOL_SIZE_NOPE=2', which is not SETTING=SIZE" \
  "--layout split --worker-pools DISPATCH_POOL_SIZE_SHARED=0|gives DISPATCH_POOL_SIZE_SHARED '0', not a whole number" \
  "--layout split --api-pools DISPATCH_POOL_SIZE_SHARED=8,DISPATCH_POOL_SIZE_SHARED=9|gives DISPATCH_POOL_SIZE_SHARED twice" \
  "--layout split --worker-cpu 0|--worker-cpu '0' is not whole cores"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "up created something before refusing ${bad%%|*}"
done
pass "layout all still renders the one Deployment of every role with no roles setting, and every malformed layout flag is refused by name before anything is created"
}

part_layout_samples() {
# ---- the sampler streams every Dispatch pod, each line naming its Deployment ---------------------

# shellcheck disable=SC2030,SC2031 # cluster.sh's run state (LOADTEST_CLUSTER_ROOT, RUN_DIR) stays in this part's subshell
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  NS=$ns
  LOADTEST_CLUSTER_ROOT=$tmp/root-layout-samples
  # shellcheck disable=SC2034 # set_run, which cluster.sh defines, reads it
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run lt-20261028t120000-abcd
  mkdir -p "$RUN_DIR/tmp"
  write_pods 0
  split_pods
  out=$RUN_DIR/cgroup.jsonl
  FAKE_SAMPLE=1 sample_dispatch_loop dispatch "$out" &
  loop=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  sampled() { [ "$(jq -r 'select(.error == "") | .pod' "$out" 2>/dev/null | sort -u | wc -l)" -ge 3 ]; }
  wait_for "a good sample of each of the three Dispatch pods in $out" sampled
  kill "$loop" 2>/dev/null || true
  [ "$(jq -r 'select(.error == "") | "\(.pod) \(.deployment) \(.role) \(.container)"' "$out" | sort -u)" = "$(printf '%s\n' \
    'dispatch-a1 dispatch dispatch envoy-dispatch' 'dispatch-a2 dispatch dispatch envoy-dispatch' \
    'dispatch-worker-w1 dispatch-worker dispatch envoy-dispatch')" ] ||
    fail "the sampler's lines do not name each Dispatch pod's Deployment: $(jq -c 'select(.error == "")' "$out" | sort -u)"
  ! jq -e 'select(.error == "" and .pod == "dispatch-worker-w1" and .deployment != "dispatch-worker")' "$out" >/dev/null ||
    fail "a line of the worker pod names another Deployment"
)
pass "the sampler streams every Dispatch pod of every Deployment, the worker's among them, and each line names the pod's Deployment"
}

part_layout_json() {
# ---- replay-mix writes layout.json and puts it, with the cgroup samples, where judge-input reads --

replay_mix_setup "$tmp/root-layout-json" --layout split --api-replicas 2 --api-cpu 8 --api-memory 16Gi \
  --api-pools DISPATCH_POOL_SIZE_SHARED=48 --worker-cpu 4 --worker-memory 8Gi
split_pods
# A sample line the run's cgroup.jsonl holds, which the step's copy in the runner must hold too. The
# run's file is one the sampler still appends to, which the fake's kubectl cp refuses to copy.
printf '{"at":"2026-12-20T10:00:00.000000Z","role":"dispatch","deployment":"dispatch-worker","pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,"throttled_usec":0,"cpu_max":"400000 100000","memory_current":1,"inactive_file":0,"memory_max":"max","error":""}\n' >>"$run_dir/cgroup.jsonl"
FAKE_CP_GROWING=$run_dir/cgroup.jsonl run_cluster replay-mix --namespace "$ns" lj --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix on layout split exited $RC: $(cat "$tmp/out")"
jq -e '. == {layout: "split",
  deployments: [{name: "dispatch", roles: ["api", "rooms"], replicas: 2, cpu: "8", memory: "16Gi", pools: {DISPATCH_POOL_SIZE_SHARED: "48"}},
    {name: "dispatch-worker", roles: ["worker"], replicas: 1, cpu: "4", memory: "8Gi", pools: {}}],
  pods: [{pod: "dispatch-a1", deployment: "dispatch", roles: ["api", "rooms"]}, {pod: "dispatch-a2", deployment: "dispatch", roles: ["api", "rooms"]},
    {pod: "dispatch-worker-w1", deployment: "dispatch-worker", roles: ["worker"]}]}' "$run_dir/steps/lj/layout.json" >/dev/null ||
  fail "layout.json does not give the layout, each Deployment and each pod's Deployment and roles: $(cat "$run_dir/steps/lj/layout.json" 2>/dev/null)"
cmp -s "$run_dir/steps/lj/layout.json" "$fake/runner/work/steps/lj/layout.json" || fail "layout.json did not reach the runner's step directory"
grep -qF '"pod":"dispatch-worker-w1","container":"envoy-dispatch","usage_usec":1,' "$fake/runner/work/steps/lj/cgroup.jsonl" 2>/dev/null ||
  fail "the run's cgroup samples did not reach the runner's step directory"
put=$(rline ':/work/steps/lj/layout.json'); judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "layout.json reached the runner after judge-input ran (put $put, judge-input $judge)"
# The listings in the run's log, read before the window's run: the Deployments and pods of the run,
# each pod with its Deployment and api columns, and apart, Service dispatch's EndpointSlices, whose
# endpoints are the api pods alone.
list=$(rline "get deployments,pods -l dispatch-loadtest/run=$run -L dispatch-loadtest/deployment,dispatch-loadtest/api -o wide")
slices=$(rline "get endpointslices.discovery.k8s.io -l kubernetes.io/service-name=dispatch -o custom-columns=")
runat=$(rline 'run -source mix')
{ [ -n "$list" ] && [ -n "$slices" ] && [ -n "$runat" ] && ((list < runat && slices < runat)) &&
  grep -qxF "cluster.sh: replay-mix lj: the copy's Deployments and pods at the window's start:" "$tmp/out" &&
  grep -qxF 'pod/dispatch-worker-w1 2/2 Running dispatch-worker false' "$tmp/out" &&
  grep -qxF "cluster.sh: replay-mix lj: the endpoints of Service dispatch at the window's start:" "$tmp/out" &&
  grep -q '^dispatch-x1y2 dispatch' "$tmp/out" && ! grep -q '^dispatch-x1y2 .*dispatch-worker' "$tmp/out"; } ||
  fail "replay-mix did not log the copy's Deployments and pods, and Service dispatch's endpoints of its api pods alone, before the window's run (listing $list, slices $slices, run $runat): $(cat "$tmp/out")"
# The final stop scales each Deployment to 0 and waits on its own pods.
for dep in dispatch dispatch-worker; do
  { grep -q -- "scale deployment $dep --replicas 0" "$fake/kubectl.log" &&
    grep -qF -- "dispatch-loadtest/run=$run,dispatch-loadtest/deployment=$dep -o name" "$fake/kubectl.log"; } ||
    fail "replay-mix's final stop did not scale $dep to 0 and wait on its pods"
done
# A Role without the EndpointSlices read loses that read alone: the Deployments and pods are still
# logged, the log says the Service's endpoints were not read, and the step goes on.
FAKE_SLICES_FORBIDDEN=1 run_cluster replay-mix --namespace "$ns" lk --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC == 0)) && grep -qxF "cluster.sh: replay-mix lk: the copy's Deployments and pods at the window's start:" "$tmp/out" &&
  grep -qxF 'pod/dispatch-worker-w1 2/2 Running dispatch-worker false' "$tmp/out" &&
  grep -q "^the Service's endpoints were not read: .*forbidden" "$tmp/out"; } ||
  fail "a refused EndpointSlices read did not leave the Deployments and pods logged and say the Service's endpoints were not read (exit $RC): $(cat "$tmp/out")"
# --fleet runs builds as one Deployment of every role, so a split run refuses it.
run_cluster replay-mix --namespace "$ns" lf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --fleet "$commit_ok:1,dddddddddddddddddddddddddddddddddddddddd:1"
{ ((RC != 0)) && grep -qF -- '--fleet and --rollback-after-ddl run a build as one Deployment of every role' "$tmp/out"; } ||
  fail "replay-mix took --fleet on layout split: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/lf" ] || fail "the refused --fleet made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix on layout split exited $RC: $(cat "$tmp/out")"
pass "replay-mix writes layout.json (the layout, each Deployment's roles, replicas, pod size and pool sizes, each pod's Deployment and roles), puts it and the cgroup samples in the runner's step directory before judge-input, logs the copy's Deployments, pods and endpoints at the window's start, stops each Deployment, and refuses --fleet on layout split"
}

part_rollout_split() {
# ---- a roll of layout split: the migrate step, then each Deployment one pod at a time ------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd d dep new create complete apply_w status_w apply_a status_a pgstop hist_w
export FAKE_MIGRATE=carries
replay_mix_setup "$tmp/root-rollout-split" --layout split --api-replicas 2 --grace-seconds 0 --prestop-seconds 0
split_pods "$(jq -r .images.dispatch "$run_dir/state.json")"
# The control's shutdown, --grace-seconds 0 and --prestop-seconds 0, in each Deployment.
for d in dispatch dispatch-worker; do
  dep=$(doc_of Deployment "$d")
  { grep -qxF '      terminationGracePeriodSeconds: 0' <<<"$dep" && grep -qxF '                command: [sleep, "0"]' <<<"$dep" &&
    grep -qxF '      maxSurge: 1' <<<"$dep" && grep -qxF '      maxUnavailable: 0' <<<"$dep"; } ||
    fail "the Deployment $d is not rolled one pod at a time with the grace and preStop wait of 0: $dep"
done
jq -e '.grace_seconds == 0 and .prestop_seconds == 0' "$run_dir/state.json" >/dev/null || fail "state.json does not keep the grace and preStop seconds"
run_cluster replay-mix --namespace "$ns" rs --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" \
  --rollout-at 30s --to-commit "$commit_roll"
((RC == 0)) || fail "replay-mix --rollout-at on layout split exited $RC: $(cat "$tmp/out")"
new=$(jq -r .images.dispatch "$run_dir/state.json")
create=$(job_event create migrate-dispatch "$base"); complete=$(job_event poll migrate-dispatch "$base" Complete)
# Every replay-mix first rolls the run's own Deployments to the stub embedder's render
# (stub_embed_start), so the --rollout-at roll's calls are the first of their kind past the Job.
apply_w=$(kube_after "${complete:-0}" ' apply --server-side ')
status_w=$(kube_after "${complete:-0}" 'rollout status deployment/dispatch-worker ')
apply_a=$(kube_after "${status_w:-0}" ' apply --server-side ')
status_a=$(kube_after "${complete:-0}" 'rollout status deployment/dispatch --timeout')
pgstop=$(rline2 pg-rs 'kill -TERM')
{ [ -n "$create" ] && [ -n "$complete" ] && [ -n "$apply_w" ] && [ -n "$status_w" ] && [ -n "$apply_a" ] && [ -n "$status_a" ] &&
  ((create < complete && complete < apply_w && apply_w < status_w && status_w < apply_a && apply_a < status_a && status_a < pgstop)); } ||
  fail "the roll is not the migrate Job, then dispatch-worker rolled and waited for, then dispatch, inside the window (create $create, complete $complete, worker $apply_w/$status_w, api $apply_a/$status_a, pg-statements stop $pgstop)"
for d in dispatch dispatch-worker; do
  grep -qxF "          image: $new" <<<"$(doc_of Deployment "$d")" || fail "the Deployment $d was not rolled to $new"
done
jq -e --arg old "$commit_ok" '.migrate_job == {name: "migrate-dispatch", completed_at: "2026-12-20T10:00:00Z"}
  and ([.pods[] | "\(.pod) \(.deployment) \(.build)"] | sort) == ["dispatch-a1 dispatch \($old)", "dispatch-a2 dispatch \($old)", "dispatch-worker-w1 dispatch-worker \($old)"]' \
  "$run_dir/steps/rs/rollout.json" >/dev/null || fail "rollout.json does not name the migrate Job and each pod's Deployment and build: $(cat "$run_dir/steps/rs/rollout.json" 2>/dev/null)"
# Each Deployment's rollout history in the run's log, read once its roll is done.
for d in dispatch-worker dispatch; do
  grep -A1 -F "cluster.sh: deployment $d rolled to $new," "$tmp/out" | grep -qxF "deployment.apps/$d" ||
    fail "replay-mix did not log the rollout history of $d after its roll to $new: $(cat "$tmp/out")"
done
hist_w=$(kube_after "${complete:-0}" 'rollout history deployment/dispatch-worker')
{ [ -n "$hist_w" ] && ((status_w < hist_w && hist_w < apply_a)); } ||
  fail "the rollout history of dispatch-worker was not read after its roll and before dispatch's (status $status_w, history $hist_w, next apply $apply_a)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split roll exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll of layout split runs the to-build's migrate Job to completion, then rolls dispatch-worker and then dispatch, each waited for and its rollout history logged, inside the window, and rollout.json names the Job and each pod; --grace-seconds 0 --prestop-seconds 0 render in each Deployment"

# The defaults are production's 35 s of grace and 5 s of preStop wait, and a wait the grace does
# not cover is refused.
reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-rollout-defaults
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
dep=$(doc_of Deployment dispatch)
{ grep -qxF '      terminationGracePeriodSeconds: 35' <<<"$dep" && grep -qxF '                command: [sleep, "5"]' <<<"$dep"; } ||
  fail "the default render is not production's 35 s of grace and 5 s of preStop wait: $dep"
run_cluster down --namespace "$ns"
reset_fake
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --grace-seconds 3 --prestop-seconds 5
{ ((RC != 0)) && grep -qF -- '--prestop-seconds 5 is above --grace-seconds 3' "$tmp/out"; } || fail "up took a preStop wait above the grace: $(cat "$tmp/out")"
no_create || fail "up created something before refusing a preStop wait above the grace"

# rollout.json from a roll's listings: a pod's deletion is its deletionTimestamp, or the first
# listing after the last that named it; a pod still there has none.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  listings=$tmp/rollout-listings.jsonl
  printf '%s\n' \
    '{"at":"T0","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T1","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":null},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":null,"deleted_at":null},{"pod":"dispatch-worker-x","deployment":"dispatch-worker","image":"img-old","started_at":"S9","ready_at":"R9","deleted_at":null}]}' \
    '{"at":"T2","pods":[{"pod":"dispatch-old","deployment":"dispatch","image":"img-old","started_at":"S0","ready_at":"R0","deleted_at":"D2"},{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' \
    '{"at":"T3","pods":[{"pod":"dispatch-new","deployment":"dispatch","image":"img-new","started_at":"S1","ready_at":"R2","deleted_at":null}]}' >"$listings"
  got=$(rollout_json "$listings" '{"name":"migrate-dispatch","completed_at":"C"}' '{"img-old":"aaa","img-new":"ddd"}') || fail "rollout_json failed"
  jq -e '. == {migrate_job: {name: "migrate-dispatch", completed_at: "C"}, pods: [
    {pod: "dispatch-old", deployment: "dispatch", build: "aaa", started_at: "S0", ready_at: "R0", deleted_at: "D2"},
    {pod: "dispatch-worker-x", deployment: "dispatch-worker", build: "aaa", started_at: "S9", ready_at: "R9", deleted_at: "T2"},
    {pod: "dispatch-new", deployment: "dispatch", build: "ddd", started_at: "S1", ready_at: "R2", deleted_at: null}]}' <<<"$got" >/dev/null ||
    fail "rollout_json did not give each pod's build, start, readiness and deletion: $got"
)
pass "the grace and preStop wait default to production's 35 s and 5 s and a wait above the grace is refused; rollout.json gives each pod's build, its start and readiness, and its deletion from its deletionTimestamp or the first listing it was gone from"
}

part_tenfold_seed() {
# ---- tenfold --seed: the harness's seed in place of the dump, in-cluster, nothing of production ---

local incluster_loadgen=$tmp/incluster-loadgen incluster_fixturebuckets=$tmp/incluster-fixturebuckets
local envimg oldimg mix_args incluster_env incluster_args bad flags run_dir created seedfin_at mult_at run_at
local seed_create head_create head_complete head_scale readyz
# The image's baked static loadgen and fixturebuckets, which in-cluster up installs in place of a go
# build (as part incluster-up builds them).
go build -o "$incluster_loadgen" ./loadtest
chmod +x "$incluster_loadgen"
go build -o "$incluster_fixturebuckets" ./internal/testnats/cmd/fixturebuckets
envimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'b%.0s' {1..64})
oldimg=ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'a%.0s' {1..64})
incluster_env=(LOADTEST_CLUSTER_IN_CLUSTER=1 "LOADTEST_CLUSTER_LOADGEN=$incluster_loadgen" "LOADTEST_CLUSTER_FIXTUREBUCKETS=$incluster_fixturebuckets")
incluster_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --dispatch-commit "$commit_ok" "${stand_in_args[@]}"
  --dispatch-image "$envimg" --listener-image "ghcr.io/cybermonklabs/legion/envoy@sha256:$(printf 'c%.0s' {1..64})"
  --legion-sample "$legion_sample")
mix_args=(--mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour peak --duration 2m --name ts "${embed_args[@]}")

# The seed is a source of its own: beside the dump, a database outside the pod or copy's own flags,
# and --seed-image without it, tenfold refuses by name before anything is created.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-refusals
export "${incluster_env[@]}"
for bad in "--seed --dump-bucket $restore_bucket --dump-prefix $restore_prefix|are two sources of the copy's data" \
  "--seed ${cloudsql_args[*]}|not into --database cloudsql" \
  "--seed --multiple 2|it takes no --multiple" \
  "--seed --private-projects ACME|it takes no --multiple" \
  "--seed --build-start $copy_build_start|it takes no --multiple" \
  "--seed --seed-image ghcr.io/cybermonklabs/legion/envoy:old|is not registry/repository@sha256:<digest>" \
  "--seed --seed-multiple 0|--seed-multiple '0' is not a whole number >= 1" \
  "--seed --background-multiple 2 --phase-duration 5m --embed-pending 1500|give a --seed-multiple of at least 2" \
  "--seed-multiple 2 --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed" \
  "--seed-image $oldimg --dump-bucket $restore_bucket --dump-prefix $restore_prefix --private-projects none|belong to --seed"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster tenfold "${incluster_args[@]}" "${flags[@]}" "${mix_args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "tenfold took ${bad%%|*}: $(cat "$tmp/out")"
  no_create || fail "tenfold created something before refusing ${bad%%|*}"
done

# The seed source in-cluster: up on the pod's Postgres, the seed (loadgen seed, seed-refs and
# seed-finish in the runner), no restore, database dispatch made again from the seed, then copy at
# multiple 1 with no private project and the seed's own time as its snapshot, replay-mix and down.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed
export FAKE_FAST_SLEEP='70 30'
export "${pod_dsn_env[@]}"
rm -f "$fake/gh.log"
run_cluster tenfold "${incluster_args[@]}" --seed "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
[ ! -s "$fake/gh.log" ] || fail "in-cluster tenfold --seed called gh: $(cat "$fake/gh.log")"
for job in seed seed-refs seed-finish; do
  grep -q "^$job " "$fake/runner-starts" || fail "tenfold --seed ran no loadgen $job: $(cut -d' ' -f1 "$fake/runner-starts" | tr '\n' ' ')"
done
{ [ ! -s "$fake/restore-job.log" ] && [ ! -s "$fake/restore-runs" ]; } || fail "tenfold --seed restored a dump"
grep -q '^ *storage: 100Gi$' "$fake/applied.yaml" || fail "tenfold --seed's claim is not up's 100Gi: $(grep -n 'storage:' "$fake/applied.yaml")"
created=$(jq -r .created_at "$run_dir/seed.meta.json")
jq -e --arg c "$commit_ok" --arg i "$envimg" '.build_commit == $c and .build_image == $i' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the head's build as the seed's: $(cat "$run_dir/seed.meta.json")"
# The seed wrote no event on the mix's named day, so the write targets are its own events, every one
# it wrote: from the epoch to one second past its end, created_at (its start) plus seed_seconds. The
# seed's build starts at its snapshot, so the run gives no -build-start.
seed_seconds=$(jq -r '.seed_seconds | floor' "$run_dir/seed.meta.json")
seed_to=$(date -u -d "@$(($(date -u -d "$created" +%s) + seed_seconds + 1))" +%Y-%m-%dT%H:%M:%SZ)
grep -qE "/work/loadgen copy -target incluster .* -multiple 1 -private-projects none -out /work/copy -copy-id [^ ]+ -recovery-point $created -write-targets-from 1970-01-01T00:00:00Z -write-targets-to $seed_to( |$)" "$fake/runner-starts" ||
  fail "tenfold --seed's multiply is not at multiple 1, with no private project, from the seed's created_at $created, with the seed's own events before $seed_to, its end, as its write targets: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
mult_at=$(grep -n -m1 'copy-multiply' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'run -source mix' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$seedfin_at" ] && [ -n "$mult_at" ] && [ -n "$run_at" ] && ((seedfin_at < mult_at && mult_at < run_at)); } ||
  fail "tenfold --seed's order is not the seed, the copy, replay-mix (kubectl.log lines $seedfin_at, $mult_at, $run_at)"
grep -q 'create database dispatch template dispatch_seed' "$fake/kubectl.log" || fail "tenfold --seed did not make database dispatch again from the seed"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed did not run down (the lock is still there)"
pass "in-cluster tenfold --seed runs up, the seed (loadgen seed, seed-refs, seed-finish) and no restore, makes database dispatch again from it, copies at multiple 1 with no private project from the seed's own created_at, then replay-mix and down; it refuses the dump's flags, --database cloudsql and copy's flags beside it, and --seed-image without it, before anything is created"

# A TERM mid-seed, as Kubernetes sends a Job pod it deletes: tenfold exits 143, not the status of
# whatever ran before the signal, starts nothing after the seed, and tears its run down.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-term
FAKE_TERM_ON=' sh seed ' run_cluster tenfold "${incluster_args[@]}" --seed "${mix_args[@]}"
((RC == 143)) || fail "tenfold --seed stopped by a TERM mid-seed exited $RC, not 143: $(tail -n 5 "$tmp/out")"
[ -e "$fake/term-sent" ] || fail "the fake kubectl sent no TERM: no call held ' sh seed '"
grep -qF 'tenfold: exiting with status 143; tearing run' "$tmp/out" || fail "tenfold's exit after a TERM does not say status 143: $(grep -F 'tenfold: exiting' "$tmp/out")"
! grep -q '^seed-refs ' "$fake/runner-starts" || fail "tenfold went on to loadgen seed-refs after the TERM"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed stopped by a TERM did not run down (the lock is still there)"
pass "a TERM mid-seed ends tenfold with 143, starts nothing after the seed, and tears the run down"

# --seed-image: an older build without migrate makes the seed; the head's build, which carries it, is
# then applied in its place, and its migrate Job completes on the seed before any pod of the head's
# build is scaled. --seed-multiple 2 multiplies the seed twice.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-image
export FAKE_MIGRATE_IMAGE=${envimg#*@}
run_cluster tenfold "${incluster_args[@]}" --seed --seed-image "$oldimg" --seed-multiple 2 "${mix_args[@]}"
((RC == 0)) || fail "tenfold --seed --seed-image exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -type d)
grep -qE "/work/loadgen copy -target incluster .* -multiple 2 -private-projects none " "$fake/runner-starts" ||
  fail "tenfold --seed-multiple 2 did not multiply the seed twice: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
jq -e --arg o "$oldimg" '.build_commit == null and .build_image == $o' "$run_dir/seed.meta.json" >/dev/null ||
  fail "seed.meta.json does not name the older build's image as the seed's: $(cat "$run_dir/seed.meta.json")"
jq -e --arg o "$oldimg" --arg h "$envimg" '.seed_image == $o and .images.dispatch == $h and .migrate_step == true' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the seed image and run the head's: $(jq -c '{seed_image, images: .images.dispatch, migrate_step}' "$run_dir/state.json")"
grep -qxF "          image: $envimg" <<<"$(doc_of Deployment dispatch)" || fail "the head's build $envimg was not applied after the seed"
seed_create=$(grep -n -m1 ' sh seed ' "$fake/kubectl.log" | cut -d: -f1)
seedfin_at=$(grep -n -m1 ' sh seed-finish ' "$fake/kubectl.log" | cut -d: -f1)
head_create=$(job_event create migrate-dispatch)
head_complete=$(job_event poll migrate-dispatch 0 Complete)
head_scale=$(awk -v c="${head_create:-0}" 'NR > c && /scale deployment dispatch --replicas [1-9]/ { print NR; exit }' "$fake/kubectl.log")
readyz=$(awk -v s="${head_scale:-0}" 'NR > s && /8766\/readyz/ { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$seed_create" ] && [ -n "$seedfin_at" ] && [ -n "$head_create" ] && [ -n "$head_complete" ] && [ -n "$head_scale" ] && [ -n "$readyz" ] &&
  ((seed_create < seedfin_at && seedfin_at < head_create && head_create < head_complete && head_complete < head_scale)); } ||
  fail "the head's migrate Job did not run on the seed and complete before any pod of the head's build was scaled (seed $seed_create, seed-finish $seedfin_at, Job create $head_create, complete $head_complete, scale $head_scale, /readyz $readyz)"
grep -qxF "          image: $envimg" <<<"$(doc_of Job migrate-dispatch "$fake/jobs.yaml")" || fail "the migrate Job does not run the head's image $envimg"
awk -v c="$head_create" 'NR < c && /scale deployment dispatch --replicas [1-9]/' "$fake/kubectl.log" | grep -q . ||
  fail "the older build served no seed before the head's migrate Job"
[ ! -f "$fake/lock.json" ] || fail "tenfold --seed --seed-image did not run down"
unset FAKE_MIGRATE_IMAGE

# In-cluster, a stop that names a log in the runner pod prints that log's last lines, read from the
# pod, since the pod goes with the run.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-tenfold-seed-runner-log
FAKE_STAND_IN_DOWN=stub-broker run_cluster tenfold "${incluster_args[@]}" --seed "${mix_args[@]}"
{ ((RC != 0)) && grep -qF 'its log is /work/logs/stub-broker.log in the runner pod' "$tmp/out" &&
  grep -qF 'the last 40 lines of /work/logs/stub-broker.log in the runner pod:' "$tmp/out" && grep -qxF 'fake runner log tail' "$tmp/out"; } ||
  fail "in-cluster, the stop that names the stand-in's log in the runner pod did not print its last lines (exit $RC): $(tail -n 5 "$tmp/out")"
pass "tenfold --seed --seed-image makes the seed with the older build, then applies the head's build in its place, whose migrate Job runs on the seed and completes before any pod of the head's build is scaled, and the head's servers are waited for on /readyz; --seed-multiple 2 multiplies the seed twice; --background-multiple above --seed-multiple is refused; in-cluster, a stop naming a log in the runner pod prints its last lines"
}

# run_cluster_override CODE ARGS: run_cluster ARGS with cluster.sh sourced and CODE evaluated after
# its definitions and before main, so a case puts a fault where the command reads or renders: a jq
# that fails on one read (jq_fault, with CLUSTER_TEST_JQ_FAULT naming a text of that read's
# arguments), an image of the wrong shape, a constant out of its range.
cat >"$tmp/cluster-override.sh" <<EOF
source "$cluster"
eval "\$CLUSTER_TEST_OVERRIDE"
main "\$@"
EOF
run_cluster_override() {
  local code=$1
  shift
  set +e
  CLUSTER_TEST_OVERRIDE=$code bash "$tmp/cluster-override.sh" "$@" >"$tmp/out" 2>&1
  RC=$?
  set -e
}
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
readonly jq_fault='jq() { local a; for a in "$@"; do [[ $a != *"$CLUSTER_TEST_JQ_FAULT"* ]] || { echo "jq: the read the test fails" >&2; return 5; }; done; command jq "$@"; }'

# kube_after MARK PATTERN: the first kubectl.log line past MARK holding PATTERN, or nothing.
kube_after() { awk -v b="$1" -v p="$2" 'NR > b && index($0, p) { print NR; exit }' "$fake/kubectl.log"; }
# job_creates NAME AFTER: the kubectl.log line of each create of the Job NAME past line AFTER.
job_creates() { awk -v n="$1" -v a="$2" '$1 == "create" && $2 == n && $3 > a { print $3 }' "$fake/job-events.log" 2>/dev/null || true; }

part_replay_prepare_migrate() {
# ---- R18: replay-prepare migrates its seed before the build serves it (4.1, 5.2) ------------------

local refusal='20261111210103 refuses: ' mark restore creates create complete scale prepare err
local other='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-replay-prepare-migrate
export FAKE_MIGRATE=carries
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with an image that carries envoy-dispatch migrate exited $RC: $(cat "$tmp/out")"

# The step on the restored seed: the migrate Job of the run's build, created after the restore and
# seen complete before Dispatch is scaled on the seed.
mark=$(wc -l <"$fake/kubectl.log")
FAKE_QUIET=1 run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
((RC == 0)) || fail "replay-prepare on a build that carries migrate exited $RC: $(cat "$tmp/out")"
restore=$(kube_after "$mark" 'pg_restore --no-owner')
prepare=$(kube_after "$mark" '-- replay fixture preparation ')
creates=$(job_creates migrate-dispatch "$mark")
create=$(head -n1 <<<"$creates")
complete=$(job_event poll migrate-dispatch "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch --replicas 1')
{ [ -n "$restore" ] && [ -n "$prepare" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] &&
  ((restore < prepare && prepare < create && create < complete && complete < scale)); } ||
  fail "replay-prepare order was not restore, fixture preparation, one migrate Job, completion, scale"
[ "$(wc -l <<<"$creates")" = 1 ] || fail "replay-prepare ran the migrate Job $(wc -l <<<"$creates") times on a seed it migrates in one step"
pass "replay-prepare runs the migrate Job of the run's build on the restored seed and sees it complete before it scales Dispatch on the seed"

for err in "$refusal" "$other"; do
  rm -f -- "$fake/replay-template"
  mark=$(wc -l <"$fake/kubectl.log")
  FAKE_QUIET=1 FAKE_MIGRATE_FAIL=$err run_cluster replay-prepare --namespace "$ns" --manifest "$seeded"
  ((RC != 0)) || fail "replay-prepare went on past the first migrate failure: $(cat "$tmp/out")"
  creates=$(job_creates migrate-dispatch "$mark")
  [ "$(grep -c . <<<"$creates")" = 1 ] || fail "replay-prepare retried a failed migrate Job"
  grep -qF "$err" "$tmp/out" || fail "replay-prepare lost the migrate error: $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" 'scale deployment dispatch --replicas 1')" ] || fail "replay-prepare scaled Dispatch after a failed migration"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-prepare exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "replay-prepare prepares the restored fixture before one fail-fast migrate Job and never repairs or retries a failed migration"
}

part_copy_rank_migrate() {
# ---- R18: copy step 2 migrates the ranking copy before dispatch-rank serves it (4.2) ---------------

local mark job create complete scale clone make dep image
local err='migrate: migrate database: apply migration 20261219120000: ERROR: relation "server_processes" does not exist (SQLSTATE 42P01)'
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
mark=$(wc -l <"$fake/kubectl.log")
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy of a build that carries migrate exited $RC: $(cat "$tmp/out")"
job=$(doc_of Job migrate-dispatch-rank "$fake/jobs.yaml")
[ -n "$job" ] || fail "copy ran no migrate Job of the ranking Dispatch dispatch-rank"
{ grep -qxF "          image: $image" <<<"$job" && grep -qF 'dbname=dispatch_rank sslmode=require' <<<"$job"; } ||
  fail "the ranking Dispatch's migrate Job does not run the run's build $image on the ranking copy dispatch_rank: $job"
make=$(kube_after "$mark" 'loadgen copy -make-rank-copy')
create=$(head -n1 <<<"$(job_creates migrate-dispatch-rank "$mark")")
complete=$(job_event poll migrate-dispatch-rank "$mark" Complete)
scale=$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')
clone=$(kube_after "$mark" '-rank -rank-side clone')
{ [ -n "$make" ] && [ -n "$create" ] && [ -n "$complete" ] && [ -n "$scale" ] && [ -n "$clone" ] &&
  ((make < create && create < complete && complete < scale && scale < clone)); } ||
  fail "copy step 2 did not make the ranking copy, run its migrate Job and see it complete before it scaled dispatch-rank and ranked through it (make ${make:-none}, Job ${create:-none}, complete ${complete:-none}, scale ${scale:-none}, rank ${clone:-none})"
dep=$(doc_of Deployment dispatch-rank)
{ grep -qxF '            - {name: DISPATCH_MIGRATE_STEP, value: "on"}' <<<"$dep" && grep -qF 'command: [curl, -fsS, http://127.0.0.1:8766/readyz]' <<<"$dep"; } ||
  fail "dispatch-rank of a build that carries migrate is not rendered with DISPATCH_MIGRATE_STEP=on and readiness on /readyz: $dep"
pass "copy step 2 runs the migrate Job of the run's build on the ranking copy dispatch_rank and sees it complete before dispatch-rank, ready on /readyz, is scaled and ranks the source"

# A failed migrate step of the ranking copy stops copy, naming the step's error, before
# dispatch-rank is applied or scaled.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-copy-rank-migrate-failed
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql of a build that carries migrate exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
rm -f -- "$fake/applied.yaml"
FAKE_MIGRATE_FAIL=$err run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past the ranking copy's migrate step that failed: $(cat "$tmp/out")"
{ tail -n1 "$tmp/out" | grep -F 'copy: the migrate step failed: the Job migrate-dispatch-rank of ' | grep -qF -- "$err"; } ||
  fail "copy's stop does not name the ranking copy's migrate step and its error: $(tail -n1 "$tmp/out")"
[ -z "$(kube_after "$mark" 'scale deployment dispatch-rank --replicas 1')" ] || fail "copy scaled dispatch-rank on a ranking copy whose migrate step failed"
! grep -qE '^  name: dispatch-rank$' "$fake/applied.yaml" 2>/dev/null || fail "copy applied dispatch-rank on a ranking copy whose migrate step failed"
[ ! -s "$fake/rank-clone-runs" ] || fail "copy ranked the source through a dispatch-rank whose migrate step failed"
unset FAKE_MIGRATE
pass "a failed migrate step of the ranking copy stops copy with the step's error before dispatch-rank is applied, scaled or ranked through"
}

part_rolling_updates() {
# ---- R22: each Deployment the copy renders from dispatch.yaml rolls one pod at a time --------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
local seen=$tmp/dispatch-deployments.txt name type surge unav problems="" path
: >"$seen"
# dispatch_deployments: each Deployment of applied.yaml whose pod runs envoy-dispatch, which only
# manifests/dispatch.yaml makes, as "NAME TYPE MAXSURGE MAXUNAVAILABLE", "-" for a field it does not
# set; every apply of such a Deployment is a line, so a later render that changes it is read too.
dispatch_deployments() {
  awk '
    function flush() {
      if (deployment && dispatch) print name, (type == "" ? "-" : type), (surge == "" ? "-" : surge), (unav == "" ? "-" : unav)
      deployment = dispatch = strategy = 0; name = type = surge = unav = ""
    }
    $0 == "---" { flush(); next }
    $0 == "kind: Deployment" { deployment = 1 }
    /^  name: / && name == "" { name = $2 }
    /^        - name: envoy-dispatch$/ { dispatch = 1 }
    /^  strategy:$/ { strategy = 1; next }
    strategy && /^  [a-z]/ { strategy = 0 }
    strategy && /^    type: / { type = $2 }
    strategy && /^      maxSurge: / { surge = $2 }
    strategy && /^      maxUnavailable: / { unav = $2 }
    END { flush() }' "$fake/applied.yaml"
}

# Layout split's two Deployments, then the ranking Dispatch of copy step 2, then a roll of each
# Deployment in place to another build; and, on layout all, replay-mix --fleet's build Deployments.
replay_mix_setup "$tmp/root-rolling-split" --layout split --api-replicas 2
run_cluster copy --namespace "$ns" "${copy_args[@]}"
((RC == 0)) || fail "copy on layout split exited $RC: $(cat "$tmp/out")"
run_cluster rollout --namespace "$ns" --to-commit "$commit_roll"
((RC == 0)) || fail "rollout on layout split exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the split runs exited $RC: $(cat "$tmp/out")"
replay_mix_setup "$tmp/root-rolling-fleet"
run_cluster replay-mix --namespace "$ns" ru --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1" "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --fleet exited $RC: $(cat "$tmp/out")"
dispatch_deployments >>"$seen"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --fleet exited $RC: $(cat "$tmp/out")"

# Each render path these commands take gave a Deployment, so the reading below covers them.
for path in "dispatch layout split's api Deployment" "dispatch-worker layout split's worker Deployment" \
  "dispatch-rank copy step 2's ranking Dispatch" "dispatch-aaaaaaaaaaaa replay-mix --fleet's build"; do
  grep -q "^${path%% *} " "$seen" || fail "the runs rendered no Deployment ${path%% *} (${path#* }), so its strategy was not read: $(cut -d' ' -f1 "$seen" | sort -u | tr '\n' ' ')"
done
while read -r name type surge unav; do
  [ "$type $surge $unav" = "RollingUpdate 1 0" ] ||
    problems+="the Deployment $name the copy rendered from dispatch.yaml rolls as $type (maxSurge $surge, maxUnavailable $unav), not RollingUpdate maxSurge 1 maxUnavailable 0"$'\n'
done <"$seen"
[ -z "$problems" ] || fail "$(sort -u <<<"${problems%$'\n'}")"
pass "each Deployment the copy rendered from dispatch.yaml ($(cut -d' ' -f1 "$seen" | sort -u | paste -sd, -)) rolls as RollingUpdate maxSurge 1 maxUnavailable 0, in each of its $(wc -l <"$seen") applies"
}

part_errexit_gaps() {
# ---- state.json and the roll's steps fail loudly where errexit is off (5.4) -----------------------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark image fault
# state_set from a function an if runs: a filter that fails leaves state.json as it was and no
# temporary file, and its caller goes no further.
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  RUN_DIR=$tmp/state-set
  STATE=$RUN_DIR/state.json
  mkdir -p -- "$RUN_DIR"
  printf '%s\n' '{"secrets": {"pg_password": "kept"}}' >"$STATE"
  chmod 600 "$STATE"
  cp -- "$STATE" "$RUN_DIR/before.json"
  writes() {
    state_set 'error("refused")'
    : >"$RUN_DIR/went-on"
  }
  if (writes) 2>"$RUN_DIR/err"; then :; fi
  cmp -s "$STATE" "$RUN_DIR/before.json" ||
    fail "state_set, run where errexit is off, left state.json as '$(cat "$STATE")' after its filter failed"
  [ ! -e "$RUN_DIR/went-on" ] || fail "a caller where errexit is off went on past state_set's failed filter"
  [ -z "$(find "$RUN_DIR" -name '.state.*')" ] || fail "state_set left its temporary file: $(find "$RUN_DIR" -name '.state.*')"
  grep -qF "state.json: the filter 'error(\"refused\")' failed, so state.json is unchanged" "$RUN_DIR/err" ||
    fail "state_set's stop does not name its filter: $(cat "$RUN_DIR/err")"
)
pass "state_set run where errexit is off stops on a failed filter, naming it, with state.json as it was and no temporary file left"

# A roll's reads and writes, each failed in turn: the roll stops there, naming it, and a failure
# before the roll leaves the run's build in state.json and every Deployment unrolled.
export FAKE_MIGRATE=carries
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-errexit-gaps
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/lock.json")
image=$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")
for fault in ".migrate_job != false|reading .migrate_job != false from state.json failed" \
  "completed_at: .status.completionTime|the Job migrate-dispatch completed, and reading its completion time from kubectl's answer failed"; do
  mark=$(wc -l <"$fake/kubectl.log")
  CLUSTER_TEST_JQ_FAULT=${fault%%|*} run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
  ((RC != 0)) || fail "rollout went on past a failed read of '${fault%%|*}': $(cat "$tmp/out")"
  grep -qF -- "${fault#*|}" "$tmp/out" || fail "rollout's stop on a failed read of '${fault%%|*}' does not say '${fault#*|}': $(cat "$tmp/out")"
  [ -z "$(kube_after "$mark" ' apply --server-side ')" ] || fail "rollout rolled a Deployment after a failed read of '${fault%%|*}'"
  [ "$(jq -r .images.dispatch "$LOADTEST_CLUSTER_ROOT/$run/state.json")" = "$image" ] ||
    fail "state.json moved to the to-build after a failed read of '${fault%%|*}': $(jq -c .images "$LOADTEST_CLUSTER_ROOT/$run/state.json")"
done
# shellcheck disable=SC2016 # jq's own text, which jq_fault looks for in jq's arguments
CLUSTER_TEST_JQ_FAULT='as $snaps' run_cluster_override "$jq_fault" rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a failed write of its record rollout-$commit_roll.json: $(cat "$tmp/out")"
grep -qF "writing $LOADTEST_CLUSTER_ROOT/$run/rollout-$commit_roll.json from the roll's pod listings failed" "$tmp/out" ||
  fail "rollout's stop on a failed write of its record does not name the record: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the failed rolls exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a roll stops, naming it, on a failed read of up --no-migrate-job's record or of the migrate Job's completion, with nothing rolled and state.json on the run's build, and on a failed write of rollout.json"
}

part_render_refusals() {
# ---- a render refusal of the migrate step's Jobs stops the run as a render refusal (5.5) ----------

local commit_roll=dddddddddddddddddddddddddddddddddddddddd mark
export FAKE_MIGRATE=carries
# The migrate Job's deadline out of its range: up stops on the render of dispatch-migrate.yaml,
# creating no Job and naming no kubectl failure.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-job
run_cluster_override 'MIGRATE_DEADLINE_SECONDS=9' up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC != 0)) || fail "up went on past a render refusal of the migrate Job: $(cat "$tmp/out")"
{ grep -qF "render: MIGRATE_DEADLINE value '9' is not a valid migrate_deadline" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch-migrate.yaml for the Job migrate-dispatch failed (above), so no Job was created' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of the migrate Job: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-dispatch' "$tmp/out" || fail "up reported the render refusal of the migrate Job as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(job_creates migrate-dispatch 0)" ] || fail "up created a migrate Job from a render it refused"

# The probe of an image of the wrong shape: rollout stops on the render of migrate-probe.yaml,
# calling no kubectl create.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-render-refusal-probe
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
mark=$(wc -l <"$fake/kubectl.log")
run_cluster_override 'image_for_commit() { printf "%s\n" ghcr.io/cybermonklabs/legion/envoy:no-digest; }' rollout --namespace "$ns" --to-commit "$commit_roll"
((RC != 0)) || fail "rollout went on past a render refusal of the probe: $(cat "$tmp/out")"
{ grep -qF "render: ENVOY_IMAGE value 'ghcr.io/cybermonklabs/legion/envoy:no-digest' is not a valid image" "$tmp/out" &&
  grep -qF 'rendering manifests/migrate-probe.yaml for the probe of ghcr.io/cybermonklabs/legion/envoy:no-digest failed (above), so no Job was created' "$tmp/out"; } ||
  fail "rollout's stop does not name the render refusal of the probe: $(cat "$tmp/out")"
! grep -qF 'kubectl could not create the Job migrate-probe' "$tmp/out" || fail "rollout reported the render refusal of the probe as a kubectl failure: $(cat "$tmp/out")"
[ -z "$(kube_after "$mark" ' create -f -')" ] || fail "rollout called kubectl create with a probe it refused to render"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused probe exited $RC: $(cat "$tmp/out")"
unset FAKE_MIGRATE
pass "a render refusal of the migrate Job or of the probe stops the run naming the render and its refusal, with no kubectl create called and no kubectl failure reported"
}

part_all_flags() {
# ---- all's synopsis names each of up's flags all refuses, and none all takes ----------------------

local lists=() flag refused=" " named=" " synopsis problems=""
# up's flags and the layout's, from cluster.sh's own lists.
mapfile -t lists < <(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  printf '%s\n' "$UP_VALUE_FLAGS" "$UP_BOOLEAN_FLAGS" "$UP_LAYOUT_FLAGS"
)
{ [ "${#lists[@]}" = 3 ] && [ -n "${lists[0]}" ] && [ -n "${lists[1]}" ] && [ -n "${lists[2]}" ]; } ||
  fail "cluster.sh's UP_VALUE_FLAGS, UP_BOOLEAN_FLAGS and UP_LAYOUT_FLAGS were not read: ${lists[*]}"
# Which of them all refuses, by running all with each: a refusal names the flag, and a flag all
# takes reaches the missing --profile, before anything touches the copy.
reset_fake
for flag in ${lists[0]}; do
  run_cluster all --namespace "$ns" "--$flag" x
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
for flag in ${lists[1]}; do
  run_cluster all --namespace "$ns" "--$flag"
  ! grep -qF "all takes no --$flag " "$tmp/out" || refused+="$flag "
done
[ ! -s "$fake/kubectl.log" ] || fail "all called kubectl while its flags were read: $(cat "$fake/kubectl.log")"
[ "$refused" != " " ] || fail "all refused none of up's flags, so the reading of its refusals is broken"
# The flags all's synopsis in cluster.sh --help names as refused: each --flag between "<up's flags
# except" and ">", "the layout flags" standing for UP_LAYOUT_FLAGS.
synopsis=$(bash "$cluster" --help | tr '\n' ' ' | tr -s ' ' | sed -n "s/.*cluster\.sh all --namespace NS <up's flags except \([^>]*\)>.*/\1/p")
[ -n "$synopsis" ] || fail "cluster.sh --help gives all no synopsis of the form '<up's flags except ...>'"
while read -r flag; do named+="${flag#--} "; done < <(grep -oE -- '--[a-z][a-z-]*' <<<"$synopsis")
[[ $synopsis != *"the layout flags"* ]] || for flag in ${lists[2]}; do named+="$flag "; done
for flag in $refused; do
  [[ $named == *" $flag "* ]] || problems+="all refuses --$flag, which its synopsis in cluster.sh --help does not name"$'\n'
done
for flag in $named; do
  [[ $refused == *" $flag "* ]] || problems+="all's synopsis in cluster.sh --help names --$flag as one of up's flags it refuses, but all takes it"$'\n'
done
[ -z "$problems" ] || fail "${problems%$'\n'}"
pass "all's synopsis in cluster.sh --help names each of up's flags that all refuses ($(tr ' ' '\n' <<<"$refused" | grep -c .) of them) and none that it takes"
}

part_run_job_files_sum() {
# ---- run-job refuses files that pass the ConfigMap's 1 MiB together -------------------------------

local image mix=$tmp/sum-mix.json chat=$tmp/sum-chat.json total
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
reset_fake
head -c 600000 /dev/zero | tr '\0' x >"$mix"
head -c 600000 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC != 0)) || fail "run-job carried --mix and --reuse-copy files of 1200000 bytes together"
grep -qF "the files the cluster.sh args name are 1200000 bytes together (--mix '$mix' 600000 bytes, --reuse-copy '$chat' 600000 bytes), over the 1 MiB (1048576 bytes)" "$tmp/out" ||
  fail "run-job's refusal of files over 1 MiB together does not name each file and the sum: $(cat "$tmp/out")"
head -c 524288 /dev/zero | tr '\0' x >"$mix"
head -c 524288 /dev/zero | tr '\0' x >"$chat"
run_cluster run-job --name x --namespace dispatch-scratch --image "$image" --active-deadline-seconds 10 \
  -- tenfold --mix "$mix" --reuse-copy "$chat" --dump-bucket example-dump-bucket
((RC == 0)) || fail "run-job refused files of exactly 1048576 bytes together: $(cat "$tmp/out")"
total=$(jq '[.items[] | select(.kind == "ConfigMap") | .data[] | length] | add' "$tmp/out")
[ "$total" = 1048576 ] || fail "run-job's ConfigMap does not carry the two files' 1048576 bytes: $total"
# run-job itself makes no kubectl call; a status call gives part_end_check one to check carries -n.
run_cluster status --namespace "$ns"
((RC == 0)) || fail "status in the run-job-files-sum part exited $RC: $(cat "$tmp/out")"
pass "run-job refuses files that pass the ConfigMap's 1 MiB together, naming each file and the sum, and carries files of exactly 1 MiB together"
}

part_replay_mix_window_pods() {
# ---- replay-mix's pod listings, step parts, pods.json addresses and the sampler's -meta ------------

local sdir f listing start_at run_at end_at stop_at w
replay_mix_setup "$tmp/root-replay-mix-window-pods"
# The Dispatch pod's address, which Kubernetes gives a running pod.
for f in pods.json pods.role.dispatch.json; do
  jq '.items |= map(if .metadata.name == "dispatch-5d9c" then .status.podIP = "10.1.2.3" else . end)' "$fake/$f" >"$fake/$f.new" &&
    mv -- "$fake/$f.new" "$fake/$f"
done
FAKE_KILL_REMOVES=1 run_cluster replay-mix --namespace "$ns" wp --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --kill-at 30s --kill dispatch-pod "${embed_args[@]}"
((RC == 0)) || fail "replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
sdir=$run_dir/steps/wp
# The two listings of every pod of the run: the start one before loadgen run starts, holding the
# Dispatch pod the kill then deletes, the end one after the window and before Dispatch is scaled to
# 0, without it; each in the step and in the runner's step directory.
listing="get --raw /api/v1/namespaces/$ns/pods?labelSelector=dispatch-loadtest%2Frun%3D$run"
start_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { print NR; exit }' "$fake/kubectl.log")
end_at=$(awk -v b="$base" -v p="$listing" 'NR > b && substr($0, length($0) - length(p) + 1) == p { n = NR } END { print n }' "$fake/kubectl.log")
run_at=$(rline 'run -source mix')
stop_at=$(rline 'scale deployment dispatch --replicas 0')
{ [ -n "$start_at" ] && [ -n "$end_at" ] && [ -n "$run_at" ] && [ -n "$stop_at" ] && ((start_at < run_at && run_at < end_at && end_at < stop_at)); } ||
  fail "replay-mix did not list the run's pods before loadgen run started and again before Dispatch was scaled to 0 (start listing ${start_at:-none}, run ${run_at:-none}, end listing ${end_at:-none}, scale to 0 ${stop_at:-none})"
for w in start end; do
  [ -s "$sdir/pods-window-$w.json" ] || fail "replay-mix wrote no pods-window-$w.json"
  cmp -s "$sdir/pods-window-$w.json" "$fake/runner/work/steps/wp/pods-window-$w.json" ||
    fail "replay-mix did not put pods-window-$w.json into the runner's step directory"
  jq -e '.items | any(.metadata.labels["dispatch-loadtest/role"] == "postgres")' "$sdir/pods-window-$w.json" >/dev/null ||
    fail "pods-window-$w.json does not list every pod of the run (no postgres pod): $(jq -c '[.items[].metadata.name]' "$sdir/pods-window-$w.json")"
done
jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-start.json" >/dev/null ||
  fail "pods-window-start.json does not hold the Dispatch pod running as the window opened"
! jq -e 'any(.items[]; .metadata.name == "dispatch-5d9c")' "$sdir/pods-window-end.json" >/dev/null ||
  fail "pods-window-end.json holds the Dispatch pod the kill deleted in the window, so it was not listed at the window's end"
grep -q '^replay-mix-wp .* -step-parts pod_restarts,pg_statements,hub_store,layout,background,stand_ins ' "$fake/runner-starts" ||
  fail "loadgen run did not declare its pod, statements, hub, layout, background and stand-in parts: $(grep '^replay-mix-wp ' "$fake/runner-starts")"
# The hub store part's file: each hub pod's claim and peak from the run's readings, in the step and
# in the runner's step directory before judge-input reads it, and shipped with the step's files.
jq -e '[.pods[].pod] == ["nats-0", "nats-1", "nats-2"] and .stop_pct == 80' "$sdir/hub-store.json" >/dev/null ||
  fail "replay-mix wrote no hub-store.json of the three hub pods: $(cat "$sdir/hub-store.json" 2>/dev/null)"
cmp -s "$sdir/hub-store.json" "$fake/runner/work/steps/wp/hub-store.json" || fail "replay-mix did not put hub-store.json into the runner's step directory"
put=$(rline ':/work/steps/wp/hub-store.json')
judge=$(rline 'loadgen judge-input')
{ [ -n "$put" ] && [ -n "$judge" ] && ((put < judge)); } || fail "hub-store.json reached the runner after judge-input ran (put ${put:-none}, judge-input ${judge:-none})"
grep -q 'job-files .* stand-ins.json hub-store.json ' "$fake/kubectl.log" || fail "replay-mix did not ship hub-store.json with the step's files"
grep -q '^scrape-wp .* -meta /work/steps/wp/meta.json ' "$fake/runner-starts" ||
  fail "loadgen scrape-processes was not given -meta /work/steps/wp/meta.json: $(grep '^scrape-wp ' "$fake/runner-starts")"
jq -e '.[] | select(.pod == "dispatch-5d9c") | .address == "10.1.2.3:8766" and .ended == true and .final_log == "final-metrics-dispatch-5d9c.log"' "$sdir/pods.json" >/dev/null ||
  fail "pods.json does not give the Dispatch pod the kill deleted its recorded address 10.1.2.3:8766, ended, by its name: $(cat "$sdir/pods.json")"
jq -e 'all(.[]; .pod != null and .pod != "")' "$sdir/pods.json" >/dev/null || fail "a pods.json record names no pod: $(cat "$sdir/pods.json")"
jq -e '.complete == false and (.error | length > 0)' "$sdir/pods-window-deleted.json" >/dev/null ||
  fail "a listing with no resourceVersion claimed a complete deleted-pod watch"
# A window of 3 h at --rate-multiple 10 writes 1351454 × 10 × (30 + 10800) B, a 171Gi claim's worth,
# more than the copy's default 114Gi claims: refused, naming both, before anything starts.
starts_before=$(wc -l <"$fake/runner-starts")
run_cluster replay-mix --namespace "$ns" big --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour day --duration 3h "${embed_args[@]}"
{ ((RC != 0)) && grep -qF "replay-mix big: run $run's hub claims are 114Gi each, and its window of 30 + 10800 s at --rate-multiple 10 and its pre-window phase of 0 s at --background-multiple 0 write 1351454 B/s × (10 × (30 + 10800) + 0 × 0) = 146362468200 B (136.3 GiB) into each hub pod, which under the store watch's 80% stop line need a claim of 171Gi; nothing was started" "$tmp/out"; } ||
  fail "replay-mix ran a window its copy's hub claims cannot hold: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/runner-starts")" = "$starts_before" ] && [ ! -e "$run_dir/steps/big" ] ||
  fail "replay-mix started something of a run its hub claims cannot hold: $(tail -n 2 "$fake/runner-starts")"
# The deleted-pod watch runs from the start listing's resourceVersion to the window's end: the stop's
# own TERM leaves it complete, with each DELETED event's whole pod; a watch that exits early, or that
# sends an ERROR event, leaves it incomplete.
write_pods
jq '.metadata.resourceVersion = "4242"' "$fake/pods.json" >"$fake/pods.json.new" && mv -- "$fake/pods.json.new" "$fake/pods.json"
run_cluster replay-mix --namespace "$ns" wc --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a watched window exited $RC: $(cat "$tmp/out")"
grep -qF -- "get pods -l dispatch-loadtest/run=$run --watch-only --output-watch-events --resource-version=4242 --request-timeout=0 -o json" "$fake/kubectl.log" ||
  fail "replay-mix did not watch the run's pods from the start listing's resourceVersion: $(grep -F -- --watch-only "$fake/kubectl.log")"
jq -e '.complete == true and .error == "" and .resource_version == "4242"
  and [.events[].type] == ["DELETED"] and .events[0].object.metadata.name == "dispatch-5d9c"' "$run_dir/steps/wc/pods-window-deleted.json" >/dev/null ||
  fail "the watch replay-mix stopped at the window's end is not complete with the deleted pod: $(cat "$run_dir/steps/wc/pods-window-deleted.json")"
cmp -s "$run_dir/steps/wc/pods-window-deleted.json" "$fake/runner/work/steps/wc/pods-window-deleted.json" ||
  fail "replay-mix did not put pods-window-deleted.json into the runner's step directory"
FAKE_POD_WATCH_FAIL=1 run_cluster replay-mix --namespace "$ns" wf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a failed watch exited $RC: $(cat "$tmp/out")"
jq -e '.complete == false and (.error | length > 0)' "$run_dir/steps/wf/pods-window-deleted.json" >/dev/null ||
  fail "a watch that exited before the window's end claimed complete: $(cat "$run_dir/steps/wf/pods-window-deleted.json")"
FAKE_POD_WATCH_ERROR=1 run_cluster replay-mix --namespace "$ns" we --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a watch ERROR event exited $RC: $(cat "$tmp/out")"
jq -e '.complete == false and (.error | length > 0) and .events == []' "$run_dir/steps/we/pods-window-deleted.json" >/dev/null ||
  fail "a watch that sent an ERROR event claimed complete: $(cat "$run_dir/steps/we/pods-window-deleted.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix --kill-at exited $RC: $(cat "$tmp/out")"
pass "replay-mix lists every pod of the run before loadgen run starts and before Dispatch is scaled to 0, into the step and runner, declares every part it runs and gives both samplers meta.json; hub-store.json reaches judge-input and the Job log, and pods.json names a killed pod's recorded address; the deleted-pod watch from the start listing's resourceVersion is complete after the stop's own TERM, and incomplete with no resourceVersion, an early exit or an ERROR event"
}

part_disturbed_pods() {
# ---- each pod of the run the cluster disturbed, recorded before the run's pods can go -------------

local t0 at_preempt at_status at_evict at_old at_other want status_want rec rec_at ev_at end_at stop_at put judge base_down down_at del_at
replay_mix_setup "$tmp/root-disturbed-pods"
t0=$(date -u -d "$(jq -r .created "$run_dir/state.json")" +%s)
at_preempt=$(date -u -d "@$((t0 + 300))" +%Y-%m-%dT%H:%M:%SZ)
at_status=$(date -u -d "@$((t0 + 306))" +%Y-%m-%dT%H:%M:%SZ)
at_evict=$(date -u -d "@$((t0 + 400))" +%Y-%m-%dT%H:%M:%SZ)
at_old=$(date -u -d "@$((t0 - 3600))" +%Y-%m-%dT%H:%M:%SZ)
at_other=$(date -u -d "@$((t0 + 100))" +%Y-%m-%dT%H:%M:%SZ)
# The run's listing: the fake's pods; a pod of dispatch-worker the kubelet preempted to admit a
# critical pod, Failed, its status saying so; the migrate probe's pod, Failed by its own exit, as a
# Job's pod ends; and the Deployment dispatch-worker and the StatefulSet nats. The namespace's pod
# events: that pod's Preempting; a TaintManagerEviction of a pod of dispatch-worker deleted outright,
# timed to the microsecond; the taint manager's cancel of the deletion it had scheduled of another
# pod of dispatch-worker, which stays; an eviction of a pod of no object of the run; a taint
# eviction of a CronJob's pod whose name only starts with dispatch-worker's; a Preempted of
# nats-0 from an hour before the run was created; and the kubelet's Killing of nats-0, a stop of no
# loss.
jq --arg s "$at_status" '{kind: "List", items: ([.items[] | . + {kind: "Pod"}] + [
  {kind: "Pod", metadata: {name: "dispatch-worker-7c9d-x2b7q", labels: {"dispatch-loadtest/role": "dispatch", "dispatch-loadtest/deployment": "dispatch-worker"}},
   spec: {nodeName: "gke-pool-b-1"}, status: {phase: "Failed", reason: "Preempting", message: "Preempted in order to admit critical pod",
     conditions: [{type: "DisruptionTarget", status: "True", reason: "TerminationByKubelet", lastTransitionTime: $s}]}},
  {kind: "Pod", metadata: {name: "migrate-probe-k2j4x", labels: {"dispatch-loadtest/role": "migrate-probe"}, ownerReferences: [{kind: "Job", name: "migrate-probe"}]},
   spec: {nodeName: "gke-pool-a-1"}, status: {phase: "Failed"}},
  {kind: "Deployment", metadata: {name: "dispatch-worker", labels: {"dispatch-loadtest/deployment": "dispatch-worker"}}},
  {kind: "StatefulSet", metadata: {name: "nats", labels: {}}}])}' "$fake/pods.json" >"$fake/run-objects.json"
jq -n --arg p "$at_preempt" --arg e "${at_evict%Z}.123456Z" --arg o "$at_old" --arg x "$at_other" --arg ns "$ns" '{kind: "List", items: [
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-x2b7q"}, reason: "Preempting", message: "Preempted in order to admit critical pod",
   lastTimestamp: $p, source: {component: "kubelet", host: "gke-pool-b-1"}},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-q8w2e"}, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-7c9d-q8w2e", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-7c9d-m4n5p"}, reason: "TaintManagerEviction",
   message: "Cancelling deletion of Pod \($ns)/dispatch-worker-7c9d-m4n5p", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "other-7f8g-k2j4x"}, reason: "Evicted", message: "The node was low on resource: memory.", lastTimestamp: $x},
  {involvedObject: {kind: "Pod", name: "dispatch-worker-sweep-29966550-h8dlx"}, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-sweep-29966550-h8dlx", eventTime: $e, source: {component: "taint-eviction-controller"}},
  {involvedObject: {kind: "Pod", name: "nats-0"}, reason: "Preempted", message: "Preempted by a pod of an earlier run", lastTimestamp: $o},
  {involvedObject: {kind: "Pod", name: "nats-0"}, reason: "Killing", message: "Stopping container nats", lastTimestamp: $x}]}' >"$fake/events.json"
want=$(jq -nc --arg p "$at_preempt" --arg e "$at_evict" --arg ns "$ns" '[
  {pod: "dispatch-worker-7c9d-x2b7q", deployment: "dispatch-worker", node: "gke-pool-b-1", reason: "Preempting",
   message: "Preempted in order to admit critical pod", at: $p, from: "event"},
  {pod: "dispatch-worker-7c9d-q8w2e", deployment: "dispatch-worker", node: null, reason: "TaintManagerEviction",
   message: "Marking for deletion Pod \($ns)/dispatch-worker-7c9d-q8w2e", at: $e, from: "event"}]')

run_cluster replay-mix --namespace "$ns" dp --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dp exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dp/disturbed-pods.json
jq -e --argjson want "$want" '.pods == $want and .events_error == null and (.read_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$"))' "$rec" >/dev/null ||
  fail "disturbed-pods.json does not name the preempted pod and the pod the taint manager deleted, and them alone, by their events: $(cat "$rec" 2>/dev/null)"
cmp -s "$rec" "$fake/runner/work/steps/dp/disturbed-pods.json" || fail "replay-mix did not put disturbed-pods.json into the runner's step directory"
# The record is read after the window's end listing and before Dispatch is scaled to 0, whose stop
# deletes pods by intent, and reaches the runner before judge-input reads the step.
rec_at=$(rline 'get pods,deployments,statefulsets,jobs -l dispatch-loadtest/run=')
ev_at=$(rline 'get events --field-selector involvedObject.kind=Pod -o json')
stop_at=$(rline 'scale deployment dispatch --replicas 0')
end_at=$(awk -v b="$base" -v s="${stop_at:-0}" -v p="get --raw /api/v1/namespaces/$ns/pods?labelSelector=dispatch-loadtest%2Frun%3D$run" \
  'NR > b && NR < s && substr($0, length($0) - length(p) + 1) == p { n = NR } END { print n }' "$fake/kubectl.log")
put=$(rline ':/work/steps/dp/disturbed-pods.json')
judge=$(rline 'loadgen judge-input')
{ [ -n "$end_at" ] && [ -n "$rec_at" ] && [ -n "$ev_at" ] && [ -n "$stop_at" ] && [ -n "$put" ] && [ -n "$judge" ] &&
  ((end_at < rec_at && rec_at < ev_at && ev_at < stop_at && put < judge)); } ||
  fail "replay-mix did not read the disturbed pods after the window's end listing and before Dispatch was scaled to 0, into the runner before judge-input (end listing ${end_at:-none}, pods ${rec_at:-none}, events ${ev_at:-none}, scale to 0 ${stop_at:-none}, put ${put:-none}, judge-input ${judge:-none})"
grep -qF "replay-mix dp: pod dispatch-worker-7c9d-x2b7q of dispatch-worker on node gke-pool-b-1: Preempting at $at_preempt (its event): Preempted in order to admit critical pod" "$tmp/out" ||
  fail "replay-mix's log does not say the preempted pod: $(grep -F 'replay-mix dp: pod ' "$tmp/out")"

# Events the Role refuses leave the pods' statuses: the preempted pod, timed by its DisruptionTarget
# condition, and the refusal, so the record says a pod deleted outright is unread.
status_want=$(jq -nc --arg s "$at_status" '[{pod: "dispatch-worker-7c9d-x2b7q", deployment: "dispatch-worker", node: "gke-pool-b-1",
  reason: "Preempting", message: "Preempted in order to admit critical pod", at: $s, from: "status"}]')
FAKE_EVENTS_FAIL=1 run_cluster replay-mix --namespace "$ns" dpe --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dpe, whose pod events kubectl refused, exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dpe/disturbed-pods.json
jq -e --argjson want "$status_want" '.pods == $want and (.events_error | contains("events is forbidden"))' "$rec" >/dev/null ||
  fail "disturbed-pods.json of a step whose events kubectl refused does not hold the preempted pod's status and the refusal: $(cat "$rec" 2>/dev/null)"
grep -qF "replay-mix dpe: kubectl could not list the namespace's pod events (Error from server (Forbidden): events is forbidden: " "$tmp/out" ||
  fail "replay-mix did not say kubectl refused the pod events: $(grep -F 'replay-mix dpe: ' "$tmp/out")"

# A listing of the run's pods that fails writes no record, here or in the runner, and says so.
FAKE_RUN_OBJECTS_FAIL=1 run_cluster replay-mix --namespace "$ns" dpf --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix dpf, whose pod listing kubectl refused, exited $RC: $(cat "$tmp/out")"
[ ! -e "$run_dir/steps/dpf/disturbed-pods.json" ] && [ ! -e "$fake/runner/work/steps/dpf/disturbed-pods.json" ] ||
  fail "replay-mix wrote disturbed-pods.json from a listing kubectl refused: $(cat "$run_dir/steps/dpf/disturbed-pods.json" 2>/dev/null)"
{ grep -qF "replay-mix dpf: kubectl could not list the run's pods (above), so there is no disturbed-pods.json: which pods the cluster preempted, evicted or lost is unmeasured" "$tmp/out" &&
  grep -qF 'statefulsets.apps is forbidden' "$tmp/out"; } ||
  fail "replay-mix did not say the refused listing left the disturbed pods unmeasured: $(cat "$tmp/out")"

# down records them before it deletes anything: into the last replay-mix step, which wrote none.
base_down=$(wc -l <"$fake/kubectl.log")
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the disturbed pods' steps exited $RC: $(cat "$tmp/out")"
rec=$run_dir/steps/dpf/disturbed-pods.json
jq -e --argjson want "$want" '.pods == $want' "$rec" >/dev/null ||
  fail "down did not record the disturbed pods into the last replay-mix step, which wrote none: $(cat "$rec" 2>/dev/null)"
[ ! -e "$run_dir/disturbed-pods.json" ] || fail "down wrote the run's record beside the last step's: $(cat "$run_dir/disturbed-pods.json")"
down_at=$(awk -v b="$base_down" 'NR > b && index($0, "get pods,deployments,statefulsets,jobs -l") { print NR; exit }' "$fake/kubectl.log")
del_at=$(awk -v b="$base_down" 'NR > b && index($0, "delete jobs -l") { print NR; exit }' "$fake/kubectl.log")
{ [ -n "$down_at" ] && [ -n "$del_at" ] && ((down_at < del_at)); } ||
  fail "down did not read the disturbed pods before its first delete (listing ${down_at:-none}, delete ${del_at:-none})"
grep -qF "down: pod dispatch-worker-7c9d-q8w2e of dispatch-worker on node unknown: TaintManagerEviction at $at_evict (its event): " "$tmp/out" ||
  fail "down's log does not say the pod the taint manager deleted: $(grep -F 'down: ' "$tmp/out")"
pass "replay-mix records, after the window's end listing and before Dispatch is scaled to 0, each pod of the run the cluster disturbed (a preempted pod and a pod the taint manager deleted, by their events; no pod of another owner, no event before the run, no stop, no Job pod's own failure) into the step and the runner before judge-input, and says each; refused events leave the pods' statuses and the refusal; a refused pod listing writes no record and says so; down records them into the last step that wrote none before it deletes anything"
}

part_apply_render_refusals() {
# ---- a render refusal at an apply stops the run as a render refusal --------------------------------

local mark sha_a=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa sha_b=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
# refuse_one: valid refuses the one KIND:VALUE CLUSTER_TEST_REFUSE names, as render_manifest checks
# each value, so only the render that passes that value refuses.
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
local refuse_one='eval "$(declare -f valid | sed "1s/^valid /valid_real /")"; valid() { [ "$1:$2" != "$CLUSTER_TEST_REFUSE" ] || return 1; valid_real "$@"; }'

# apply_manifest: layout split's worker Deployment, the one render that passes DISPATCH_ROLES=worker.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal
CLUSTER_TEST_REFUSE=roles:worker run_cluster_override "$refuse_one" up "${up_args[@]}" --dispatch-commit "$commit_ok" --layout split --api-replicas 2
((RC != 0)) || fail "up went on past a render refusal of dispatch-worker: $(cat "$tmp/out")"
{ grep -qF "render: DISPATCH_ROLES value 'worker' is not a valid roles" "$tmp/out" &&
  grep -qF 'rendering manifests/dispatch.yaml failed (above), so kubectl apply was not run' "$tmp/out"; } ||
  fail "up's stop does not name the render refusal of manifests/dispatch.yaml: $(cat "$tmp/out")"
! grep -qF 'kubectl apply of manifests/dispatch.yaml failed' "$tmp/out" || fail "up reported the render refusal of manifests/dispatch.yaml as a kubectl failure"
! grep -q '^  name: dispatch-worker$' "$fake/applied.yaml" || fail "up applied dispatch-worker from a render it refused"

# apply_dispatch_rank: copy step 2's ranking Dispatch.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-apply-render-refusal-rank
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up --database cloudsql exited $RC: $(cat "$tmp/out")"
rm -f -- "$fake/applied.yaml"
CLUSTER_TEST_REFUSE=pod:dispatch-rank run_cluster_override "$refuse_one" copy --namespace "$ns" "${copy_args[@]}"
((RC != 0)) || fail "copy went on past a render refusal of dispatch-rank: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-rank' is not a valid pod" "$tmp/out" &&
  grep -qF 'copy: rendering dispatch-rank (the ranking Dispatch) from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "copy's stop does not name the render refusal of dispatch-rank: $(cat "$tmp/out")"
! grep -qF 'copy: applying dispatch-rank (the ranking Dispatch) failed' "$tmp/out" || fail "copy reported the render refusal of dispatch-rank as an apply failure"
[ ! -s "$fake/applied.yaml" ] || fail "copy applied something from a dispatch-rank render it refused: $(grep -E '^  name:' "$fake/applied.yaml")"

# apply_dispatch_fleet: replay-mix --fleet's first build.
replay_mix_setup "$tmp/root-apply-render-refusal-fleet"
CLUSTER_TEST_REFUSE=pod:dispatch-aaaaaaaaaaaa run_cluster_override "$refuse_one" replay-mix --namespace "$ns" rf --mix "$replay_mix_file" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --fleet "$sha_a:1,$sha_b:1" "${embed_args[@]}"
((RC != 0)) || fail "replay-mix went on past a render refusal of a fleet build: $(cat "$tmp/out")"
{ grep -qF "value 'dispatch-aaaaaaaaaaaa' is not a valid pod" "$tmp/out" &&
  grep -qF 'replay-mix: rendering the fleet build dispatch-aaaaaaaaaaaa from manifests/dispatch.yaml failed (above), so it was not applied' "$tmp/out"; } ||
  fail "replay-mix's stop does not name the render refusal of the fleet build: $(cat "$tmp/out")"
! grep -qF 'replay-mix: applying the fleet build dispatch-aaaaaaaaaaaa failed' "$tmp/out" || fail "replay-mix reported the render refusal of a fleet build as an apply failure"
! grep -q '^  name: dispatch-aaaaaaaaaaaa$' "$fake/applied.yaml" || fail "replay-mix applied the fleet build from a render it refused"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused fleet render exited $RC: $(cat "$tmp/out")"
pass "a render refusal of a manifest apply_manifest applies, of the ranking Dispatch or of a --fleet build stops the run naming the render, with nothing of it applied and no kubectl failure reported"
}

part_hub_store() {
# ---- (ccc) the hub's store watch --------------------------------------------------------------------

# The hub's max_file_store is above each pod's claim (nats-values.yaml), so a pod's disk can fill
# before any stream's limit holds. The watch, a loop of the run's sampler from up on, reads each hub
# pod's data volume; the first reading past HUB_STORE_STOP_PCT of a claim stops the run by name:
# each live command of it takes a TERM and says the pod, its use and its claim, and each runner job
# still running takes a TERM. A claim a KiB under the line, and a read that fails, stop nothing,
# and the step's hub-store.json gives each claim's peak and size, a pod no read reached with none.
local hub_run hub_dir hub_df=$fake/hub-df hub_err=$tmp/hub-command.err
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-store
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up exited $RC: $(cat "$tmp/out")"
hub_run=$(jq -r .data.run "$fake/lock.json")
hub_dir=$LOADTEST_CLUSTER_ROOT/$hub_run
# shellcheck disable=SC2329 # wait_for calls it by name
hub_sampled() { [ "$(jq -rs '[.[] | select(has("used_bytes")) | .pod] | unique | length' "$hub_dir/hub-store.jsonl" 2>/dev/null)" = 3 ]; }
wait_for "the run's sampler to read each hub pod's data volume into hub-store.jsonl" hub_sampled
grep -qF -- "-n $ns exec nats-2 -c nats -- df -Pk /data" "$fake/kubectl.log" ||
  fail "the sampler read no hub pod's data volume by df in its nats container: $(grep -F 'df -Pk' "$fake/kubectl.log" | head -n 3)"
[ "$(jq -r .hub_claim_gi "$hub_dir/state.json")" = 114 ] && [ "$(grep -c '^ *storage: 114Gi$' "$fake/applied.yaml")" = 1 ] ||
  fail "up alone did not record the default hub claim, 114Gi, in state.json and render the hub's claim template of it: $(jq -c .hub_claim_gi "$hub_dir/state.json"), $(grep -n 'storage:' "$fake/applied.yaml")"
pass "the run's sampler reads each hub pod's data volume, from up on, into hub-store.jsonl, and up alone makes the default hub claim, 114Gi, which state.json records"
mkdir -p "$hub_df"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091 # followed under shellcheck -x
  source "$cluster"
  NS=$ns
  # shellcheck disable=SC2034 # set_run, which cluster.sh defines, reads it
  CLUSTER_ROOT=$LOADTEST_CLUSTER_ROOT
  set_run "$hub_run"
  # The run's own sampler reads these volumes too; each case below watches them alone.
  stop_daemon sampler
  readings=$hub_dir/$HUB_STORE_READINGS
  # shellcheck disable=SC2030 # these stay in this subshell, for the store watches it starts; a later part exports its own
  export FAKE_FAST_SLEEP=$HUB_STORE_POLL_SECONDS FAKE_HUB_DF_DIR=$hub_df
  # hub_polls N: whether the readings hold N or more of each hub pod.
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_polls() { [ "$(jq -rs --argjson n "$1" '[group_by(.pod)[] | select(length >= $n)] | length' "$readings" 2>/dev/null)" = 3 ]; }
  # hub_command ERR NAME: a command of the run that stops on a TERM as up, all, tenfold and
  # replay-mix do (exit_on_signal), registered as each command of a run is, its standard error in
  # ERR; its pid in HUB_CMD.
  hub_command() {
    bash -c 'source "$1"; RUN_DIR=$2; CMD=$3; exit_on_signal; while :; do sleep 1; done' hub-command "$cluster" "$hub_dir" "$2" 2>"$1" &
    HUB_CMD=$!
    proc_start "$HUB_CMD" >"$hub_dir/commands/$HUB_CMD"
  }

  # Under the line: nats-0 at 50% and then just under 70%, nats-1 a KiB under 80% at every read,
  # and nats-2's read failing.
  rm -f -- "$readings"
  printf '%s\n' '119537664 59768832' '119537664 83676364' >"$hub_df/nats-0"
  printf '%s\n' '119537664 95630131' >"$hub_df/nats-1"
  export FAKE_HUB_DF_FAIL=nats-2
  hub_command "$hub_err.under" up
  under=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  wait_for "two readings of each hub pod under the stop line" hub_polls 2
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  [ ! -e "$hub_dir/$HUB_STORE_STOP" ] || fail "a claim a KiB under 80% stopped the run: $(cat "$hub_dir/$HUB_STORE_STOP")"
  kill -0 "$under" 2>/dev/null || fail "a command of the run ended with no claim past 80%: $(cat "$hub_err.under")"
  [ ! -s "$fake/runner-stops" ] || fail "the store watch stopped runner jobs with no claim past 80%: $(cat "$fake/runner-stops")"
  jq -se 'map(select(.pod == "nats-2")) | length > 0 and all(has("error") and (.error | test("nats-2")) and (has("used_bytes") | not))' "$readings" >/dev/null ||
    fail "a failed read is not a reading with its error and no number: $(grep nats-2 "$readings" | head -n 2)"
  declare -A OPT=([rate-multiple]=10 [background-multiple]=10 [phase-duration]=1h [duration]=1h)
  hub_store_json >"$tmp/hub-store.json"
  jq -e --argjson poll "$HUB_STORE_POLL_SECONDS" '.stop_pct == 80 and .poll_seconds == $poll and [.pods[].pod] == ["nats-0", "nats-1", "nats-2"]
    and .sizing == {write_bytes_per_second: 1351454, rate_multiple: 10, background_multiple: 10, phase_seconds: 3600, warmup_seconds: 30,
      window_seconds: 3600, need_bytes: 97710124200, claim_bytes: 122406567936}
    and (.pods[0] | .size_bytes == 122406567936 and .peak_used_bytes == 85684596736 and .readings >= 2 and .errors == 0 and (.peak_at | test("Z$")))
    and (.pods[1] | .size_bytes == 122406567936 and .peak_used_bytes == 97925254144)
    and (.pods[2] | .size_bytes == null and .peak_used_bytes == null and .readings == 0 and .errors >= 2 and (.last_error | test("nats-2")))' \
    "$tmp/hub-store.json" >/dev/null ||
    fail "hub-store.json does not give the claims' sizing, each claim's size and peak, and the pod no read reached none: $(cat "$tmp/hub-store.json")"
  # The claim a run's inputs need, never below the floor: at both multiples 10, an hour of phase
  # and an hour of window, 114Gi; three hours of phase, 228Gi; a quarter hour of each, 29Gi; a
  # five-minute phase at --background-multiple 2 and a ten-minute window at multiple 1, and a
  # five-minute window alone at multiple 1, the floor, 20Gi.
  for c in "10 10 1h 1h 97710124200 114" "10 10 3h 1h 195014812200 228" "10 10 15m 15m 24731608200 29" \
    "1 2 5m 10m 1662288420 20" "1 - - 5m 445979820 20"; do
    read -r r m t w bytes gi <<<"$c"
    OPT=([rate-multiple]=$r [duration]=$w)
    [ "$m" = - ] || OPT+=([background-multiple]=$m [phase-duration]=$t)
    hub_claim_inputs
    hub_claim_size
    [ "$HUB_NEED_BYTES $HUB_NEED_GI" = "$bytes $gi" ] ||
      fail "a run at --rate-multiple $r, --background-multiple $m, --phase-duration $t and --duration $w needs $HUB_NEED_BYTES B and a ${HUB_NEED_GI}Gi claim, not $bytes B and ${gi}Gi: $HUB_NEED_WORDS"
  done
  OPT=()
  # Each stream's stored bytes, read through the run's nats-box at 0 s, 900 s and 1800 s: its growth
  # an hour by stream, first read to last, and one hub pod's, the streams' on 3 replicas each; each
  # stream's own limit (max_bytes and its discard policy) and the hub's max_file_store beside them.
  streams=$RUN_DIR/$HUB_STREAM_READINGS
  rm -f -- "$streams"
  printf '%s\n' '1000000 5000' '1500000 5000' '3000000 5000' >"$fake/hub-streams"
  utc_now() { date -u -d "@$hub_clock" +%Y-%m-%dT%H:%M:%SZ; }
  for hub_clock in "$clock_start" $((clock_start + 900)) $((clock_start + 1800)); do
    FAKE_HUB_STREAMS=$fake/hub-streams hub_stream_poll "$streams" || fail "the read of each stream's bytes through nats-box failed"
  done
  unset -f utc_now
  hub_store_json "$clock_start" $((clock_start + 1800)) >"$tmp/hub-store-streams.json"
  jq -e --arg a "$(date -u -d "@$clock_start" +%Y-%m-%dT%H:%M:%SZ)" --arg b "$(date -u -d "@$((clock_start + 1800))" +%Y-%m-%dT%H:%M:%SZ)" \
    '.streams == [{stream: "ENVOY_NOTIFICATIONS", replicas: 3, first_at: $a, last_at: $b, first_bytes: 1000000, last_bytes: 3000000, growth_bytes_per_hour: 4000000,
        max_bytes: 134833684480, discard: "old"},
      {stream: "KV_interests", replicas: 3, first_at: $a, last_at: $b, first_bytes: 5000, last_bytes: 5000, growth_bytes_per_hour: 0,
        max_bytes: 50776440832, discard: "new"}]
    and .stream_growth_bytes_per_hour_per_replica == 4000000 and .max_file_store == 206158430208' "$tmp/hub-store-streams.json" >/dev/null ||
    fail "hub-store.json does not give each stream's growth an hour over the run with its limit, one hub pod's growth and the hub's max_file_store: $(jq -c '{streams, stream_growth_bytes_per_hour_per_replica, max_file_store}' "$tmp/hub-store-streams.json")"
  grep -qF -- "exec nats-box-7f6d -c nats-box -- sh -c for s in \$(nats --server \"\$1\" stream ls --names); do nats --server \"\$1\" stream info \"\$s\" --json; done sh nats://nats.$ns.svc:4222" "$fake/kubectl.log" ||
    fail "the streams' bytes were not read with nats stream info --json of each stream nats stream ls names, in the run's nats-box: $(grep -F 'stream ls' "$fake/kubectl.log" | tail -n 2)"
  pass "hub-store.json gives each stream's growth an hour over the run from its stored bytes, read through the run's nats-box, its replicas and its own limit (max_bytes, discard), one hub pod's growth an hour, and the hub's max_file_store from its monitoring endpoint"
  # A TERM that is not the watch's is said as no stop of the watch's.
  kill -TERM "$under"
  rc=0
  wait "$under" || rc=$?
  ((rc == 143)) || fail "a command of the run TERMed exited $rc, not 143"
  ! grep -qF "store watch" "$hub_err.under" || fail "a command TERMed with no claim past 80% named the store watch: $(cat "$hub_err.under")"
  pass "a claim a KiB under 80% and a failed read stop nothing, and hub-store.json gives each claim's size and peak, a pod no read reached with none"

  # Past the line: nats-1 just under 70%, then a KiB past 80%, with two runner jobs still running.
  rm -f -- "$readings"
  unset FAKE_HUB_DF_FAIL
  printf '%s\n' '119537664 59768832' >"$hub_df/nats-0"
  printf '%s\n' '119537664 83676364' '119537664 95630132' >"$hub_df/nats-1"
  printf '%s\n' '119537664 11953766' >"$hub_df/nats-2"
  printf '%s\n' replay-mix-tf webhooks-tf >"$fake/runner-running"
  hub_command "$hub_err" tenfold
  stopped=$HUB_CMD
  hub_store_watch "$readings" &
  watch=$!
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_stopped() { [ -s "$hub_dir/$HUB_STORE_STOP" ] && ! kill -0 "$stopped" 2>/dev/null; }
  wait_for "the store watch to stop the run once nats-1's claim passed 80%" hub_stopped
  rc=0
  wait "$stopped" || rc=$?
  ((rc == 143)) || fail "the command the store watch stopped exited $rc, not 143"
  want="the hub's store watch stopped run $hub_run: nats-1's claim holds 91.2 GiB of its 114.0 GiB (80.0%), past the 80% stop line"
  [ "$(cat "$hub_dir/$HUB_STORE_STOP")" = "$want" ] ||
    fail "the store watch's stop does not name the pod, its use and its claim: $(cat "$hub_dir/$HUB_STORE_STOP")"
  grep -qF "tenfold: $want" "$hub_err" || fail "the command the store watch stopped does not say why: $(cat "$hub_err")"
  [ "$(sort "$fake/runner-stops" 2>/dev/null)" = "$(printf '%s\n' replay-mix-tf webhooks-tf)" ] ||
    fail "the store watch did not send each runner job still running its SIGTERM: $(cat "$fake/runner-stops" 2>/dev/null)"
  # A later reading past the line stops nothing more: a command of the run that starts after the
  # stop runs on through two more polls.
  hub_command "$hub_err.after" tenfold
  after=$HUB_CMD
  seen=$(wc -l <"$readings")
  # shellcheck disable=SC2329 # wait_for calls it by name
  hub_more() { (($(wc -l <"$readings") >= seen + 6)); }
  wait_for "two more polls of each hub pod past the stop" hub_more
  kill "$watch" 2>/dev/null || true
  wait "$watch" 2>/dev/null || true
  kill -0 "$after" 2>/dev/null || fail "a reading past the line after the stop stopped a later command again: $(cat "$hub_err.after")"
  [ "$(wc -l <"$fake/runner-stops")" = 2 ] || fail "a reading past the line after the stop stopped runner jobs again: $(cat "$fake/runner-stops")"
  kill "$after" 2>/dev/null || true
  wait "$after" 2>/dev/null || true
  # A stop whose sentence cannot be written still stops the run: the watch says the sentence and the
  # failed write in its own log, sends each runner job still running its SIGTERM, and a later
  # reading past the line stops nothing more.
  HUB_STORE_STOP=no-such-dir/hub-store-stop.txt
  rm -f -- "$fake/runner-stops"
  hub_store_stop nats-0 122406567936 110000000000 >"$hub_err.unwritten" 2>&1 ||
    fail "a stop whose sentence could not be written did not go on: $(cat "$hub_err.unwritten")"
  grep -qF "the hub's store watch stopped run $hub_run: nats-0's claim holds 102.4 GiB of its 114.0 GiB (89.9%), past the 80% stop line; writing that to $hub_dir/no-such-dir/hub-store-stop.txt failed" "$hub_err.unwritten" ||
    fail "a stop whose sentence could not be written did not say the sentence and the failed write: $(cat "$hub_err.unwritten")"
  [ "$(sort "$fake/runner-stops" 2>/dev/null)" = "$(printf '%s\n' replay-mix-tf webhooks-tf)" ] ||
    fail "a stop whose sentence could not be written sent no runner job its SIGTERM: $(cat "$fake/runner-stops" 2>/dev/null)"
  hub_store_stop nats-0 122406567936 110000000000 >"$hub_err.unwritten" 2>&1
  [ ! -s "$hub_err.unwritten" ] && [ "$(wc -l <"$fake/runner-stops")" = 2 ] ||
    fail "a later reading past the line stopped the run again after a failed write: $(cat "$hub_err.unwritten")"
)
pass "the first reading past 80% of a claim stops the run by name: each live command of it says the pod, its use and its claim and exits 143, each runner job still running takes a SIGTERM, and a later reading past the line stops nothing more"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the store watch's cases exited $RC: $(cat "$tmp/out")"
}

part_hub_claims() {
# ---- (ddd) up's wait for the hub's claims -----------------------------------------------------------

# A namespace quota below the run's claims refuses the StatefulSet's claims, so the hub's pods never
# come and its rollout wait would hold up for its whole 15 minutes. After its applies up reads the
# run's claims every 10 s for 120 s and dies naming the missing ones, their size and the run's sum
# of claims, before any rollout wait; with every claim there it reads them once and goes on.
local claims_run
reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-hub-claims FAKE_FAST_SLEEP=10 FAKE_HUB_PVCS=nats-0
run_cluster_fake_clock up "${up_args[@]}" --dispatch-commit "$commit_ok"
claims_run=$(jq -r .data.run "$fake/lock.json")
{ ((RC == 1)) && grep -qF "up: the hub's claims nats-js-nats-1, nats-js-nats-2 (114Gi each) did not exist within 120 s of its apply; the run's claims sum to 442Gi (the Postgres claim of 100Gi and the hub's 3 × 114Gi), and a namespace quota below them (requests.storage, which the runner cannot read) is the usual cause" "$tmp/out"; } ||
  fail "up with the claims of nats-1 and nats-2 missing did not die naming them, their size, the run's sum of claims and the quota (exit $RC): $(cat "$tmp/out")"
! grep -q ' rollout status ' "$fake/kubectl.log" || fail "up waited on a rollout with the hub's claims missing: $(grep ' rollout status ' "$fake/kubectl.log")"
[ "$(grep -cF -- "-n $ns get pvc -l dispatch-loadtest/run=$claims_run -o name" "$fake/kubectl.log")" = 13 ] && [ "$(grep -cx 10 "$fake/sleep.log")" = 12 ] ||
  fail "up did not read the run's claims every 10 s for 120 s: $(grep -c ' get pvc ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the refused up exited $RC: $(cat "$tmp/out")"
reset_fake
unset FAKE_HUB_PVCS
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with every hub claim there exited $RC: $(cat "$tmp/out")"
{ [ "$(grep -c ' get pvc -l ' "$fake/kubectl.log")" = 1 ] && ! grep -qx 10 "$fake/sleep.log" 2>/dev/null; } ||
  fail "up with every hub claim there did not read them once and go on: $(grep -c ' get pvc -l ' "$fake/kubectl.log") reads, sleeps $(tr '\n' ' ' <"$fake/sleep.log" 2>/dev/null)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up exited $RC: $(cat "$tmp/out")"
pass "up reads the run's hub claims after its applies and, with any missing after 120 s, dies naming them, their size and the run's sum of claims before any rollout wait; with every claim there it reads them once and goes on"
}

# ---- scratch Cloud SQL instances: the tool's Job, the restore into one, prepare and shape ------------
#
# The scratch-instance tool's inputs are the deployment's, so the tests take placeholders: its
# ConfigMap, the key that holds its script, and the prefix every scratch name starts with
# (cloudsql_prefix). Its image is the public one cluster.sh pins.
readonly tool_configmap=example-scratch-tool tool_key=scratch-tool.py
tool_args=(--instance-prefix "$cloudsql_prefix" --tool-configmap "$tool_configmap" --tool-key "$tool_key")
readonly scratch_image=gcr.io/google.com/cloudsdktool/google-cloud-cli@sha256:98c1ee595323614b2047419ac313080c65c033d166eca1f8d642ea6925d47a25
readonly scratch_addr=10.9.8.7
# scratch_env NAME: the DSN env the runner and the restore's pod carry for the scratch instance NAME.
scratch_env() {
  export "DSN_HOST=$scratch_addr" DSN_PORT=5432 DSN_USER=postgres "DSN_PASSWORD=$cloudsql_pw" DSN_SSLMODE=require "DSN_INSTANCE=$1"
}
# delete_after HOURS: the UTC time HOURS from now, as the tool's DELETE_AFTER.
delete_after() {
  date -u -d "@$((EPOCHSECONDS + $1 * 3600))" +%Y-%m-%dT%H:%M:%SZ
}
# The suffix the fake tool gives each instance it creates or clones, as the tool gives one of 6
# random characters; scratch_full PART is the full name it gives from PART.
export FAKE_SCRATCH_SUFFIX=q7x2k9
scratch_full() {
  printf '%s%s-%s' "$cloudsql_prefix" "$1" "$FAKE_SCRATCH_SUFFIX"
}
# scratch_doc: the last Job of the scratch-instance tool the fake kubectl created, as JSON.
scratch_doc() {
  awk '/^---$/ { if (doc != "") last = doc; doc = ""; next } { doc = doc $0 "\n" } END { printf "%s", last }' "$fake/scratch-sql.yaml" |
    PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))'
}
# scratch_verbs: each call of the tool so far, its verb and arguments, one a line.
scratch_verbs() { cut -d' ' -f2- "$fake/scratch-sql-calls" 2>/dev/null || true; }
# kline PATTERN [first|last]: the kubectl.log line of PATTERN's first (or last) match, or nothing.
kline() { grep -nF -- "$1" "$fake/kubectl.log" | cut -d: -f1 | if [ "${2:-first}" = last ]; then tail -n1; else head -n1; fi; }
# in_order NAME=LINE...: each LINE is set and below the next one's; fails naming them all.
in_order() {
  local kv prev="" ok=true
  for kv in "$@"; do
    [ -n "${kv#*=}" ] || ok=false
    if [ -n "$prev" ] && [ -n "${kv#*=}" ] && ((prev >= ${kv#*=})); then ok=false; fi
    prev=${kv#*=}
  done
  "$ok" || fail "out of order or missing (kubectl.log lines): $*"
}

part_scratch_sql() {
# ---- cluster.sh instance: one verb of the scratch-instance tool in a Job of its own ----------------

local part=t1 inst bad args doc job inst_file created read_at deleted other_image da far long
inst=$(scratch_full "$part")
da=$(delete_after 4) far=$(delete_after 37) long=$(printf 'p%.0s' {1..40})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-scratch-sql FAKE_FAST_SLEEP=10
inst_file=$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json
# Each refusal names what it refuses, before the tool's Job.
for bad in "create Bad_Part $da|PART 'Bad_Part' is not" "create $long $da|PART '$long' is not" \
  "create $part 2020-01-01T00:00:00Z|DELETE_AFTER '2020-01-01T00:00:00Z' is not a UTC time" "create $part $far|DELETE_AFTER '$far' is not a UTC time" \
  "create $part ${da%Z}|DELETE_AFTER '${da%Z}' is not a UTC time" "create $part 4|DELETE_AFTER '4' is not a UTC time" \
  "create $part $da --tier db-custom-2-7680;id|--tier 'db-custom-2-7680;id' is not" "create $part $da --flag max_connections|--flag 'max_connections' is not" \
  "create $part $da --edition STANDARD|--edition 'STANDARD' is not" "set $inst|set takes NAME and at least one SHAPE flag" \
  "set $inst --tier db-custom-2-7680 --zone us-central1-a|--zone is create's alone" "keep $inst $da|VERB 'keep' is not one of" \
  "clone $inst $da|clone takes SOURCE PART DELETE_AFTER" "clone other-instance $part $da|'other-instance' is not a scratch instance's name" \
  "restart other-instance|'other-instance' is not a scratch instance's name"; do
  read -r -a args <<<"${bad%%|*}"
  run_cluster instance --namespace "$ns" "${tool_args[@]}" "${args[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "instance took ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster instance --namespace "$ns" --tool-configmap "$tool_configmap" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--instance-prefix <prefix> is required' "$tmp/out"; } || fail "instance took no --instance-prefix: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" --instance-prefix "$cloudsql_prefix" --tool-key "$tool_key" delete "$inst"
{ ((RC != 0)) && grep -qF -- '--tool-configmap <name> is required' "$tmp/out"; } || fail "instance took no --tool-configmap: $(cat "$tmp/out")"
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image not-a-digest delete "$inst"
{ ((RC != 0)) && grep -qF -- "--scratch-sql-image 'not-a-digest' is not" "$tmp/out"; } || fail "instance took an image named by no digest: $(cat "$tmp/out")"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused instance call created the tool's Job: $(cat "$fake/scratch-sql-calls")"

# create: the verb and its arguments as the Job's args list, the tool's instance line kept.
run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da" --tier db-custom-N4-48-393216 --edition ENTERPRISE_PLUS --regional \
  --data-cache --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200 --flag max_connections=500 --flag cloudsql.iam_authentication=on --zone us-central1-a
((RC == 0)) || fail "instance create exited $RC: $(cat "$tmp/out")"
doc=$(scratch_doc) || fail "the tool's Job is not YAML: $(cat "$fake/scratch-sql.yaml")"
jq -e --arg p "$part" --arg da "$da" '.spec.template.spec.containers[0].args == ["create", $p, $da, "--tier", "db-custom-N4-48-393216", "--edition", "ENTERPRISE_PLUS",
  "--regional", "--data-cache", "--storage-type", "HYPERDISK_BALANCED", "--iops", "60000", "--throughput", "1200", "--flag", "max_connections=500",
  "--flag", "cloudsql.iam_authentication=on", "--zone", "us-central1-a"]' <<<"$doc" >/dev/null ||
  fail "the tool's Job does not carry the verb and its arguments as its args list: $(jq -c '.spec.template.spec.containers[0].args' <<<"$doc")"
jq -e --arg img "$scratch_image" --arg cm "$tool_configmap" --arg key "$tool_key" '.spec.template.spec as $s | $s.containers[0] as $c
  | $c.image == $img and $c.command == ["python3", ("/opt/dispatch-scratch-sql/" + $key)]
  and $s.serviceAccountName == "dispatch-copy-restore" and $s.automountServiceAccountToken == true and $s.restartPolicy == "Never"
  and $s.hostAliases == [{ip: "199.36.153.8", hostnames: ["sqladmin.googleapis.com"]}]
  and $s.volumes[0].configMap.name == $cm and ($s.volumes[0].configMap | has("items") | not)
  and $c.volumeMounts[0].mountPath == "/opt/dispatch-scratch-sql" and $c.volumeMounts[0].readOnly == true
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 8100
  and ([$c.env[] | select(.name == "DISPATCH_SCRATCH_WAIT") | .value] == ["7200"])' <<<"$doc" >/dev/null ||
  fail "the tool's Job is not the pinned image running the ConfigMap's script from /opt/dispatch-scratch-sql as the restore identity, with the whole ConfigMap mounted there, sqladmin.googleapis.com at Google's private address, backoffLimit 0, the tool's wait and a margin as its deadline and DISPATCH_SCRATCH_WAIT that deadline less the margin: $doc"
jq -e --arg i "$inst" --arg a "$scratch_addr" '.name == $i and .address == $a and .secret == ($i + "-login") and .tier == "db-custom-N4-48-393216"
  and .edition == "ENTERPRISE_PLUS" and .zone == "us-central1-a"' "$inst_file" >/dev/null 2>&1 ||
  fail "instance create did not keep the tool's instance line under the name the tool gave: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"
grep -qF "\"address\":\"$scratch_addr\"" "$tmp/out" || fail "instance create did not print the instance line: $(cat "$tmp/out")"
# The Job's log is read once it has ended, and the Job deleted after.
job=$(jq -r .metadata.name <<<"$doc")
created=$(awk -v j="$job" '$1 == "create" && $2 == j { print $3 }' "$fake/scratch-sql-events")
read_at=$(kline "logs job/$job")
deleted=$(awk -v j="$job" '$1 == "delete" && $2 == j { print $3 }' "$fake/scratch-sql-events")
in_order "create=$created" "log=$read_at" "delete=$deleted"

# A failed create: the tool's reason and exit status, one Job, deleted, never retried, and no
# instance file.
rm -f -- "$inst_file"
: >"$fake/scratch-sql-calls"
FAKE_SCRATCH_SQL_FAIL=create run_cluster instance --namespace "$ns" "${tool_args[@]}" create "$part" "$da"
((RC == 1)) || fail "a failed create exited $RC, not 1: $(cat "$tmp/out")"
{ grep -qF 'Cloud SQL refused the operation: quota exceeded for the tier' "$tmp/out" && grep -qF 'ended Failed (exit 1)' "$tmp/out" && grep -qF 'It is not retried' "$tmp/out"; } ||
  fail "the tool's failure does not carry its reason, its exit status and that it is not retried: $(cat "$tmp/out")"
[ "$(wc -l <"$fake/scratch-sql-calls")" = 1 ] || fail "a failed create ran the tool more than once: $(cat "$fake/scratch-sql-calls")"
[ "$(scratch_verbs)" = "create $part $da" ] || fail "a create without --zone gave the tool a zone: $(scratch_verbs)"
job=$(scratch_doc | jq -r .metadata.name)
grep -q "^delete $job " "$fake/scratch-sql-events" || fail "the failed tool's Job $job was not deleted: $(cat "$fake/scratch-sql-events")"
[ -z "$(ls "$LOADTEST_CLUSTER_ROOT/instances/"instance-*.json 2>/dev/null)" ] || fail "a failed create kept an instance file: $(ls "$LOADTEST_CLUSTER_ROOT/instances")"

# --scratch-sql-image runs the tool of another image; delete prints no instance line.
other_image=gcr.io/example/scratch-tool@sha256:$(printf 'c%.0s' {1..64})
run_cluster instance --namespace "$ns" "${tool_args[@]}" --scratch-sql-image "$other_image" delete "$inst"
((RC == 0)) || fail "instance delete exited $RC: $(cat "$tmp/out")"
[ "$(scratch_doc | jq -c '[.spec.template.spec.containers[0].image, .spec.template.spec.containers[0].args]')" = "[\"$other_image\",[\"delete\",\"$inst\"]]" ] ||
  fail "instance --scratch-sql-image did not run delete in that image: $(scratch_doc | jq -c .spec.template.spec.containers[0])"
pass "cluster.sh instance validates the verb and each argument (create's and clone's PART, every full NAME, and a DELETE_AFTER that is no UTC time after now and within 36 hours among them) before any Job, runs the tool in a Job of the pinned image (or --scratch-sql-image's) as the restore identity with the whole ConfigMap mounted and the verb and its arguments as the args list, keeps a create's instance line under the name the tool gave, names a failed verb's reason and exit status and runs it once, and deletes the Job after reading its log either way"
}

part_restore_cloudsql() {
# ---- restore into a Cloud SQL instance: a guard before every write, the login in the pod alone -----

local run run_dir doc want restore_at runner_guard_at
local mix_args=(--mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --probe both --name tf --warmup 45s "${embed_args[@]}")
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql
export "${dsn_sentinel_env[@]}"
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --db-empty
{ ((RC != 0)) && grep -qF -- '--db-empty is only for --database cloudsql' "$tmp/out"; } || fail "up on the pod took --db-empty: $(cat "$tmp/out")"
no_create || fail "up created something before refusing --db-empty"
# On an instance that holds no database dispatch yet, up opens nothing on it.
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --database cloudsql --db-empty exited $RC: $(cat "$tmp/out")"
[ ! -s "$fake/guard-runs" ] || fail "up --db-empty ran a target guard on an instance that holds no dispatch yet: $(cat "$fake/guard-runs")"
run=$(jq -r .data.run "$fake/lock.json")
run_dir=$LOADTEST_CLUSTER_ROOT/$run
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --jobs 8
((RC == 0)) || fail "restore into the Cloud SQL instance exited $RC: $(cat "$tmp/out")"
# In the pod, in order: the guard on postgres (-restore-create), the create of dispatch, the guard on
# dispatch, the restore, then pg_stat_statements.
[ "$(sed -n 1,5p "$fake/pod-calls")" = "guard postgres restore-create
psql postgres create database dispatch
guard dispatch
restore
psql dispatch create extension if not exists pg_stat_statements" ] ||
  fail "the restore's pod did not run the guard on postgres before create database, then the guard on dispatch before the restore: $(cat "$fake/pod-calls")"
[ ! -s "$fake/guard-runs" ] || fail "something opened the instance from the runner before the restore's guard: $(cat "$fake/guard-runs")"
# The Job's pod reads the login Secret as secretKeyRef env and the address as values.
doc=$(awk '/^# restore.yaml:/ { on = 1; doc = "" } on { doc = doc $0 "\n" } /^---$/ { on = 0 } END { printf "%s", doc }' "$fake/created.yaml")
for want in "name: $cloudsql_secret" 'key: user' 'key: password' "value: \"$cloudsql_host\"" 'value: require' "value: \"$cloudsql_instance\"" \
  "bucketName: $restore_bucket" 'serviceAccountName: dispatch-copy-restore'; do
  grep -qF -- "$want" <<<"$doc" || fail "the restore Job lacks '$want': $doc"
done
# The login reaches psql in its environment and loadgen in a file, and is on no command line and in
# no recorded file.
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of the restore's pod had its login from somewhere other than its environment: $(grep login=none "$fake/psql-runs")"
[ "$(grep -c -- ' -dsn-file ' "$fake/loadgen.log")" = 3 ] || fail "loadgen in the restore's pod did not read each DSN from a file: $(cat "$fake/loadgen.log")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/restore-runs" "$fake/created.yaml" "$run_dir" ||
  fail "the login's password is on a command line or in a recorded file"
jq -e --arg s "$restore_snapshot" --arg p "$restore_prefix" --arg r "$restore_start" '.restore.snapshot == $s and .restore.dump_prefix == $p
  and .restore.build_started_at == $r and .restore.size_bytes == 10737418240' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the restore: $(jq -c .restore "$run_dir/state.json")"
grep -qF "restore done: the dump's snapshot $restore_snapshot, the restore's start $restore_start; database dispatch is 10.0 GiB" "$tmp/out" ||
  fail "restore did not print both times and the size: $(cat "$tmp/out")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the restore Job was not deleted once: $(cat "$fake/restore-job.log")"
run_cluster copy --namespace "$ns" --private-projects none --multiple 1 --recovery-point "$copy_recovery"
{ ((RC != 0)) && grep -qF 'restored from a dump, whose snapshot the copy reads' "$tmp/out"; } || fail "copy took --recovery-point after the restore: $(cat "$tmp/out")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the restore exited $RC: $(cat "$tmp/out")"

# An instance that already holds dispatch: the first guard refuses, naming it, and nothing is written.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql-held
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --db-empty
((RC == 0)) || fail "up --db-empty exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
: >"$fake/cloudsql-dispatch-db"
run_cluster restore --namespace "$ns" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix"
((RC == 1)) || fail "restore into an instance that holds dispatch exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'already holds database "dispatch"' "$tmp/out" || fail "the refusal does not name dispatch: $(cat "$tmp/out")"
[ "$(cat "$fake/pod-calls")" = "guard postgres restore-create" ] || fail "the restore's pod went on after its guard refused: $(cat "$fake/pod-calls")"
[ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] || fail "the refused restore's Job was not deleted"
[ "$(jq -r '.restore | has("started_at") and (has("snapshot") | not)' "$run_dir/state.json")" = true ] ||
  fail "state.json does not mark the refused restore unfinished: $(jq -c .restore "$run_dir/state.json")"
run_cluster down --namespace "$ns"

# tenfold --database cloudsql restores the dump in place of --recovery-point.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-restore-cloudsql-tenfold FAKE_FAST_SLEEP='70 30'
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA --recovery-point "$copy_recovery" "${mix_args[@]}"
{ ((RC != 0)) && grep -qF -- '--recovery-point is for a source no restore loaded' "$tmp/out"; } ||
  fail "tenfold took --recovery-point beside the dump: $(cat "$tmp/out")"
no_create || fail "tenfold created something before refusing --recovery-point beside the dump"
run_cluster tenfold "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" \
  --private-projects ACME,BETA "${mix_args[@]}"
((RC == 0)) || fail "tenfold --database cloudsql with the dump exited $RC: $(cat "$tmp/out")"
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" || fail "tenfold's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
restore_at=$(kline 'exec restore-q8x4m -c restore')
runner_guard_at=$(kline "-c runner -- sh -c DSN_DBNAME=")
in_order "restore=$restore_at" "runner-guard=$runner_guard_at"
grep -qE "/work/loadgen copy -target cloudsql .* -multiple 0 -baseline-documents 130089 -baseline-comments 268870 -baseline-asks 13293 -private-projects ACME,BETA -out /work/copy -copy-id [^ ]+ -write-targets-from " "$fake/runner-starts" ||
  fail "tenfold's multiply on the restored instance is not from the dump's snapshot at the default counts: $(grep -- '/work/loadgen copy -target' "$fake/runner-starts")"
! grep -q -- '-recovery-point' "$fake/runner-starts" || fail "a call on the restored instance carries -recovery-point"
grep -q -- '-warmup 45s ' "$fake/runner-starts" || fail "tenfold --warmup 45s did not reach loadgen run: $(grep -- 'run -source mix' "$fake/runner-starts")"
[ ! -f "$fake/lock.json" ] || fail "tenfold did not run down"
pass "restore on a Cloud SQL instance runs in its pod, in order, the guard on postgres with -restore-create, create database dispatch, the guard on dispatch, loadgen restore and pg_stat_statements, with the login from the run's Secret in the pod's env alone, refuses an instance that holds dispatch before any write, records the restore as the pod's does; up --db-empty opens nothing on the instance, and tenfold --database cloudsql restores the dump in place of --recovery-point"
}

part_prepare() {
# ---- prepare: the copy at ten times on a new scratch instance, as one Job ---------------------------

local part=prep1 inst m1inst verbs clone_at m1_delete_at run_dir bad flags m1 m10 steps before=$tmp/before-multiply.sql fill=$tmp/fill.sql da nprofile=$tmp/neighbour-profile.json
local index=$tmp/before-index.sql nschema=$tmp/neighbour-schema.json prep_json settle at mark=$tmp/mark-0a.sql guard=$tmp/guard-g1.sql i ct
inst=$(scratch_full "$part") m1inst=$(scratch_full "$part-m1")
printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
printf '{"schema": 1, "databases": [{"name": "broker", "tables": []}]}\n' >"$nschema"
da=$(delete_after 24)
printf 'alter table embeddings add column vector_a2 vector(1536);\n' >"$before"
printf 'call fill_meaning_vectors_to_done();\n' >"$fill"
printf 'create index concurrently embeddings_a2_idx on embeddings (id);\n' >"$index"
printf -- '-- the mark: copy_scratch.marker for :copy_instance\n' >"$mark"
printf -- '-- the guard: the marked copy alone\n' >"$guard"
local prep_core=(--instance-part "$part" --delete-after "$da" --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000
  --flag max_connections=1000 --dump-bucket "$restore_bucket" --dump-prefix "$restore_prefix" --private-projects ACME,BETA --multiple 10
  --before-multiply-sql "$before" --before-multiply-sql "$fill" --before-multiply-sql "$index" "${tool_args[@]}"
  --mark-sql "$mark" --guard-sql "$guard" --neighbour-prefix loadtest_neighbour_)
local prep_base=("${prep_core[@]}" --neighbour-profile "$nprofile" --neighbour-schema "$nschema")
local prep_args=("${prep_base[@]}" --prod-address "$cloudsql_prod_addr" --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --graph-build-timeout 18h)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare FAKE_FAST_SLEEP='70 30 10' FAKE_COPY_MULTIPLE=12
scratch_env "$inst"
# Each refusal comes before the tool's create.
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|prepare takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --database incluster|prepare takes no --database" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --recovery-point $copy_recovery|prepare takes no --recovery-point" \
  "--prod-address $cloudsql_prod_addr --maintenance-work-mem 2GB|prepare takes no --maintenance-work-mem" \
  "--prod-address $cloudsql_prod_addr --instance $inst|prepare takes no --instance" \
  "--prod-address $cloudsql_prod_addr --graph-wait-estimate 2h|prepare takes no --graph-wait-estimate" \
  "--prod-address $cloudsql_prod_addr --graph-wait-measured 45m|prepare takes no --graph-wait-measured" \
  "--prod-address $cloudsql_prod_addr --graph-build-timeout 2x|--graph-build-timeout '2x' is not" \
  "--prod-address $cloudsql_prod_addr --graph-start-bound 2h|prepare takes no --graph-start-bound"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "prepare took '${bad%%|*}': $(cat "$tmp/out")"
done
# The mark's and the guard's inputs are each required, the guard's neighbour prefix among them.
for flag in --mark-sql --guard-sql --neighbour-prefix; do
  flags=()
  for ((i = 0; i < ${#prep_args[@]}; i++)); do
    if [ "${prep_args[i]}" = "$flag" ]; then i=$((i + 1)); else flags+=("${prep_args[i]}"); fi
  done
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qE -- "prepare: $flag [A-Z]+ is required" "$tmp/out"; } || fail "prepare took no $flag: $(cat "$tmp/out")"
done
# The neighbour seed reads a profile and the schemas together: each is refused without the other.
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-profile "$nprofile"
{ ((RC != 0)) && grep -qF -- '--neighbour-profile needs --neighbour-schema FILE' "$tmp/out"; } || fail "prepare took --neighbour-profile without --neighbour-schema: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-schema "$nschema"
{ ((RC != 0)) && grep -qF -- '--neighbour-schema belongs to --neighbour-profile' "$tmp/out"; } || fail "prepare took --neighbour-schema without --neighbour-profile: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_core[@]}" --prod-address "$cloudsql_prod_addr" --neighbour-profile "$nprofile" --neighbour-schema "$tmp/no-schema.json"
{ ((RC != 0)) && grep -qF -- "--neighbour-schema '$tmp/no-schema.json' is not a file" "$tmp/out"; } || fail "prepare took a --neighbour-schema that is no file: $(cat "$tmp/out")"
write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "prepare created an instance while another run held the namespace: $(cat "$tmp/out")"
rm -f -- "$fake/lock.json"
no_create || fail "a refused prepare created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare ran the tool: $(cat "$fake/scratch-sql-calls")"

LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_MIGRATE=carries run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "dispatch-migrate.yaml 1800
migrate-probe.yaml 900
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 8100" ] ||
  fail "a prepare in a run-job Job did not give its runner, restore and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
verbs=$(scratch_verbs)
[ "$(sed -n 1p <<<"$verbs")" = "create $part $da --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000 --flag max_connections=1000" ] &&
  [[ $(sed -n 2p <<<"$verbs") =~ ^clone\ $inst\ $part-m1\ [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] &&
  [ "$(sed -n '3,$p' <<<"$verbs")" = "delete $m1inst" ] ||
  fail "prepare's tool calls are not the create from PART with its SHAPE flags, the 1x clone PART-m1 of the instance and that clone's delete alone: $verbs"
# up named the instance by the name and Secret of the tool's instance line, and opened nothing on it.
jq -e --arg h "$scratch_addr" --arg i "$inst" --arg p "$cloudsql_prod_addr" --arg x "$cloudsql_prefix" '.database == "cloudsql"
  and .cloudsql == {host: $h, port: "5432", instance: $i, login_secret: ($i + "-login"), prod_address: $p, instance_prefix: $x}' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the tool's instance, its address and its login Secret: $(jq -c .cloudsql "$run_dir/state.json")"
# The steps in order: the create, up, the restore's pod (its own guard first), the head's migrate
# Job on dispatch, the SQL before the multiply, the database's settings, the fill's row read,
# dispatch-fill (a Dispatch with no NATS) up until the row reads done, then down and deleted, the
# drop of the meaning graphs, the 1x clone; then the copy (its ranking copy, the multiply, its
# Dispatch, its seed-finish), the 10x count with -compare, the read of its largest meaning graph,
# the instance's databases, the neighbour seed, the freeze, the checkpoint, frozen_at, the copy's
# ready time written, job-files, down.
clone_at=$(awk '$2 == "clone" { print $1; exit }' "$fake/scratch-sql-calls")
ct=$(awk -v m="$(kline '-f /work/mark.sql')" 'NR < m && /-check-target/ { n = NR } END { print n }' "$fake/kubectl.log")
m1_delete_at=$(awk -v i="$m1inst" '$2 == "delete" && $3 == i { print $1; exit }' "$fake/scratch-sql-calls")
in_order "create=$(head -n1 "$fake/scratch-sql-calls" | cut -d' ' -f1)" "up=$(kline 'apply --server-side')" \
  "restore=$(kline 'exec restore-q8x4m -c restore')" "check-target=$ct" "guard-before=$(kline '-f /work/guard.sql')" "mark=$(kline '-f /work/mark.sql')" \
  "guard-after=$(kline '-f /work/guard.sql' last)" "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" \
  "before-multiply-1=$(kline '/work/before-multiply-1.sql')" "before-multiply-2=$(kline '/work/before-multiply-2.sql')" \
  "before-multiply-3=$(kline '/work/before-multiply-3.sql')" "settings=$(kline 'from pg_settings')" \
  "fill-read=$(kline 'from public.meaning_vectors_fill where singleton')" \
  "fill-nats-off=$(kline 'set env deployment/dispatch-fill DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "fill-up=$(kline 'scale deployment dispatch-fill --replicas 1')" "fill-done=$(kline 'from public.meaning_vectors_fill where singleton' last)" \
  "fill-down=$(kline 'scale deployment dispatch-fill --replicas 0')" "fill-deleted=$(kline 'delete deployment/dispatch-fill')" \
  "drop=$(kline 'drop index public."meaning_vectors_p1_hnsw"')" "clone=$clone_at" \
  "rank-make=$(kline 'copy-rank-make')" "rank-drop=$(kline 'copy-rank-drop')" "multiply=$(kline 'copy-multiply')" \
  "dispatch-up=$(kline 'scale deployment dispatch --replicas 1')" "fills=$(kline 'copy-seed-finish')" "m10=$(kline '-out /work/copy/hnsw-m10.json')" \
  "largest-graph=$(kline 'cat /work/copy/hnsw-m10.json')" "graph-builds=$(kline 'logs dispatch-5d9c -c envoy-dispatch')" \
  "databases=$(kline 'select datname from pg_database order by 1')" "neighbour-seed=$(kline '/work/loadgen neighbour-seed')" \
  "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" "checkpoint=$(kline 'CHECKPOINT')" "frozen-at=$(kline "select to_char(now() at time zone 'UTC'")" \
  "mark-ready=$(kline '/work/loadgen copy -mark-ready ')" "job-files=$(kline 'sh -c cd /work/copy ')" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
! grep -qi 'maintenance_work_mem' "$fake/kubectl.log" "$fake/pod-calls" || fail "prepare set maintenance_work_mem: $(grep -i maintenance_work_mem "$fake/pod-calls")"
# The disk holds the restored 10 GiB with 30% free up to multiple 490 of its 7000 GiB, which the
# multiply takes as -max-multiple.
grep -A12 -- '^copy-multiply ' "$fake/runner-starts" | grep -qE -- ' -max-multiple 490( |$)' ||
  fail "the multiply does not take the largest multiple the instance's disk holds as -max-multiple: $(grep -A12 -- '^copy-multiply ' "$fake/runner-starts")"
[ "$(grep -c "^psql dispatch select case when done then 'done'" "$fake/pod-calls")" = 2 ] ||
  fail "prepare did not read the fill's row before dispatch-fill and again until it was done: $(grep meaning_vectors_fill "$fake/pod-calls")"
# Beside the copy, on the clone: its guard, dispatch-m1 (a Dispatch with no NATS) up, seed-finish
# -only meaning_vectors, dispatch-m1 down and deleted, the 1x count, the clone's delete; all of it
# before the 10x count, which waits for it (the join). The 1x count, started before the copy's last
# step, returned only after it (the fake holds it), so the two sides ran at once.
in_order "clone=$clone_at" "m1-guard=$(kline "DSN_INSTANCE=$m1inst")" \
  "m1-nats-off=$(kline 'set env deployment/dispatch-m1 DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE-')" \
  "m1-up=$(kline 'scale deployment dispatch-m1 --replicas 1')" "m1-seed-finish=$(kline '-only meaning_vectors')" \
  "m1-down=$(kline 'scale deployment dispatch-m1 --replicas 0')" "m1-deleted=$(kline 'delete deployment/dispatch-m1')" \
  "m1=$(kline '-out /work/copy/hnsw-m1.json')" "m1-delete=$m1_delete_at" "m10=$(kline '-out /work/copy/hnsw-m10.json')"
in_order "m1=$(kline '-out /work/copy/hnsw-m1.json')" "copy-last-step=$(kline 'copy-rank-copy')" "m1-delete=$m1_delete_at"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qF '/work/loadgen seed-finish -pg-file "$f" -only meaning_vectors -timeout 18h' "$fake/runner-starts" &&
  grep -A1 -- '^prepare-m1-seed-finish ' "$fake/runner-starts" | grep -qxF 'DSN_HOST=10.9.8.11' ||
  fail "the 1x clone's graph build is not loadgen seed-finish -only meaning_vectors -timeout --graph-build-timeout on the clone's address: $(grep -A3 -- '-seed-finish ' "$fake/runner-starts")"
# --graph-build-timeout is the copy's seed-finish's -timeout too, which builds the graphs at the
# multiple.
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 18h( sh)?$' ||
  fail "the copy's seed-finish does not take --graph-build-timeout as its -timeout: $(grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts")"
grep -qF "DSN_HOST=10.9.8.11" "$fake/guard-runs" && grep -qF "DSN_INSTANCE=$m1inst" "$fake/guard-runs" ||
  fail "no target guard ran on the 1x clone before its server: $(cat "$fake/guard-runs")"
# Each server with no NATS is its own Deployment on its own database's address and login, with no
# GitHub fake's settings.
grep -qx '  name: dispatch-fill' "$fake/applied.yaml" && grep -qx '  name: dispatch-m1' "$fake/applied.yaml" &&
  grep -qF "name: $m1inst-login" "$fake/applied.yaml" && grep -qF '10.9.8.11' "$fake/applied.yaml" ||
  fail "dispatch-fill and dispatch-m1 were not applied, dispatch-m1 on the clone's address and login Secret: $(grep -n 'name: dispatch-\|10.9.8' "$fake/applied.yaml")"
# Each call's script spans lines of hnsw-runs; the first is the count at multiple 1 on the clone, the
# second at ten times on the instance.
m1=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 1' "$fake/hnsw-runs")
m10=$(awk '/^sh -c # hnsw-count$/ { n++ } n == 2' "$fake/hnsw-runs")
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
{ [[ $m1 == *DSN_DBNAME=dispatch$'\n'DSN_HOST=10.9.8.11$'\n'DSN_INSTANCE=$m1inst$'\n'* && $m1 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 1 -out /work/copy/hnsw-m1.json'* ]] &&
  [[ $m10 == *DSN_DBNAME=dispatch$'\n'* && $m10 != *DSN_HOST=* && $m10 == *'/work/loadgen hnsw-count -pg-file "$f" -multiple 12 -out /work/copy/hnsw-m10.json -compare /work/copy/hnsw-m1.json'* ]]; } ||
  fail "the counts are not at multiple 1 on the clone and at copy.json's multiple with -compare on the instance: $(cat "$fake/hnsw-runs")"
grep -qxF 'psql dispatch drop index public."meaning_vectors_p0_hnsw"' "$fake/pod-calls" && grep -qxF 'psql dispatch drop index public."meaning_vectors_p1_hnsw"' "$fake/pod-calls" ||
  fail "prepare did not drop each meaning graph on dispatch: $(cat "$fake/pod-calls")"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] && grep -q '^psql dispatch VACUUM (FREEZE, ANALYZE)$' "$fake/pod-calls" ||
  fail "prepare did not freeze and checkpoint database dispatch once each: $(cat "$fake/pod-calls")"
! grep -q 'login=none' "$fake/psql-runs" || fail "a psql of prepare had its login from somewhere other than its environment"
grep -qE "^$(basename "$run_dir") instance.json copy.json hnsw-m1.json hnsw-m10.json prepare.json neighbour-seed.json$" "$fake/job-files-runs" ||
  fail "prepare's job-files does not ship the instance, the copy, the two counts, prepare.json and neighbour-seed.json: $(cat "$fake/job-files-runs")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qxF 'DSN_DBNAME=dispatch' "$fake/neighbour-runs" &&
  grep -qF "/work/loadgen neighbour-seed -dsn-file \"\$f\" -profile /work/copy/neighbour-profile.json -schema /work/copy/neighbour-schema.json -instance $inst -prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix -out /work/copy/neighbour-seed.json" "$fake/neighbour-runs" ||
  fail "loadgen neighbour-seed did not run on the instance's DSN with the profile, the schemas, the instance, production's address and the prefix: $(cat "$fake/neighbour-runs" 2>/dev/null)"
cmp -s "$nprofile" "$fake/runner/work/copy/neighbour-profile.json" && cmp -s "$nschema" "$fake/runner/work/copy/neighbour-schema.json" ||
  fail "the neighbour profile and schemas were not staged in the runner"
cmp -s "$fake/runner/work/copy/instance.json" "$LOADTEST_CLUSTER_ROOT/instances/instance-$inst.json" ||
  fail "the runner's instance.json is not the tool's instance line: $(cat "$fake/runner/work/copy/instance.json" 2>/dev/null)"
prep_json=$fake/runner/work/copy/prepare.json
steps=$(jq -r '[.steps[].step] | join(" ")' "$prep_json" 2>/dev/null)
[ "$steps" = "create up restore mark migrate before-multiply-1 before-multiply-2 before-multiply-3 settings fill drop-meaning-graphs clone-m1 copy ranking multiply probe fills-after-multiply graph-build-sized search-items-rebuild word-counts graph-build-1x hnsw-m1 delete-m1 hnsw-m10 databases neighbour-seed vacuum checkpoint" ] ||
  fail "prepare.json's steps are not each step in order: '$steps'"
grep -q "^psql dispatch .*/work/before-multiply-1.sql$" "$fake/pod-calls" && grep -q "^psql dispatch .*/work/before-multiply-2.sql$" "$fake/pod-calls" ||
  fail "each SQL before the multiply did not run on dispatch: $(cat "$fake/pod-calls")"
{ cmp -s "$before" "$fake/restore/work/before-multiply-1.sql" && cmp -s "$fill" "$fake/restore/work/before-multiply-2.sql" && cmp -s "$index" "$fake/restore/work/before-multiply-3.sql"; } ||
  fail "the files before the multiply did not reach the SQL pod in the order given: $(head -n1 "$fake/restore/work/before-multiply-"*.sql 2>/dev/null)"
jq -e --arg i "$inst" --arg s "$restore_snapshot" '.instance.name == $i and .snapshot == $s and .database_size_bytes == 10737418240
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and ([.steps[] | {(.step): .}] | add) as $t | $t["fills-after-multiply"].started_at >= $t.copy.started_at and $t["fills-after-multiply"].ended_at <= $t.copy.ended_at
  and $t.ranking.started_at >= $t.copy.started_at and $t.ranking.ended_at <= $t.multiply.started_at and $t.multiply.ended_at <= $t.probe.started_at
  and $t.probe.ended_at <= $t["fills-after-multiply"].started_at
  and .meaning_graphs_dropped.indexes == ["meaning_vectors_p0_hnsw", "meaning_vectors_p1_hnsw"]
  and .meaning_graphs_dropped.sql == ["drop index public.\"meaning_vectors_p0_hnsw\"", "drop index public.\"meaning_vectors_p1_hnsw\""]
  and (.meaning_graphs_dropped.listed_by | test("pg_inherits") and test("meaning_vectors") and test("_hnsw"))
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}
  and .build_started_at == "2026-12-19T10:00:00Z" and ((has("graph_wait_estimate") or has("graph_wait_measured") or has("first_wave_replay_start")) | not)
  and .frozen_at >= ([.steps[] | select(.step == "checkpoint")][0].ended_at) and (.frozen_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$"))
  and .graph_build_timeout == "18h"' \
  "$prep_json" >/dev/null ||
  fail "prepare.json lacks the instance, the dump's snapshot, the size, a step's times, the fills and the copy's steps inside the copy, the dropped graphs, the --dispatch-env, the restore's start or frozen_at, or records a graph wait: $(cat "$prep_json")"
# The copy's build ends at the freeze, after its ranking: the ranking left ready_at unwritten, and
# the one write of it gives copy.json the copy server's frozen_at.
jq -e --slurpfile p "$prep_json" '.ready_at == $p[0].frozen_at' "$fake/runner/work/copy/copy.json" >/dev/null &&
  [ "$(grep -c -- '-mark-ready ' "$fake/mark-ready-runs")" = 1 ] ||
  fail "copy.json's ready_at is not prepare.json's frozen_at, written once: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null) frozen_at $(jq -r .frozen_at "$prep_json") $(cat "$fake/mark-ready-runs" 2>/dev/null)"
# The records of the restored size against the disk, of each file before the multiply, of the
# settings and extensions, of the largest meaning graph's build and of the databases.
jq -e '.disk == {restored_bytes: 10737418240, data_disk_size_gb: 7000, holds_multiple: 490}
  and .before_multiply == [
    {step: "before-multiply-1", file: "before-multiply.sql", table: "embeddings", blocks_writes: true, lock_error: null},
    {step: "before-multiply-2", file: "fill.sql", table: null, blocks_writes: false, lock_error: null},
    {step: "before-multiply-3", file: "before-index.sql", table: "embeddings", blocks_writes: false, lock_error: null}]
  and .largest_graph == {index: "meaning_vectors_p1_hnsw", bytes: 144000000, build_took_s: 3723.5} and .largest_graph_note == null
  and .databases_before_neighbours == ["cloudsqladmin", "dispatch", "postgres", "template0", "template1"]
  and .settings == {show_all_sha256: "'"$(printf '%s\n' effective_cache_size=45GB max_connections=1000 shared_buffers=20480MB track_io_timing=on work_mem=4MB | sha256sum | cut -d' ' -f1)"'",
    show_all_settings: 5, track_io_timing: "on", extensions: [{name: "pg_stat_statements", version: "1.11"}, {name: "vector", version: "0.8.1"}]}' "$prep_json" >/dev/null ||
  fail "prepare.json does not record the disk, whether each file before the multiply blocks writes, the largest meaning graph's build, the databases or the settings: $(jq -c '{disk, before_multiply, largest_graph, largest_graph_note, databases_before_neighbours, settings}' "$prep_json")"
# Each part of the copy's seed-finish runs from the copy's Dispatch's start to the line after its
# wait in seed-finish's log.
for settle in "graph-build-sized|waiting for Dispatch's meaning_vectors:" "search-items-rebuild|waiting for Dispatch's search_items_fill:" \
  "word-counts|waiting for Dispatch's term statistics refresh"; do
  at=$(awk -v l="${settle#*|}" 'found { print $1 " " $2; exit } index($0, l) { found = 1 }' "$run_dir/logs/copy-seed-finish.log" | sed -E 's#^([0-9]{4})/([0-9]{2})/([0-9]{2}) ([0-9:]{8}\.[0-9]{3}).*#\1-\2-\3T\4Z#')
  jq -e --arg s "${settle%%|*}" --arg at "$at" '([.steps[] | {(.step): .}] | add) as $t | $t[$s].ended_at == $at and $t[$s].started_at >= $t.multiply.ended_at
    and $t[$s].started_at <= $t.probe.started_at' "$prep_json" >/dev/null ||
    fail "prepare.json's step ${settle%%|*} does not run from the copy's Dispatch's start to seed-finish's settled read at $at: $(jq -c --arg s "${settle%%|*}" '.steps[] | select(.step == $s)' "$prep_json")"
done
# The restore holds the dump's snapshot to 24 hours before its own start, which the copy reads from
# the restored source as its build's start; no step takes a run start of its own.
grep -qF " sh /dump $restore_prefix 4" "$fake/restore-runs" ||
  fail "prepare's restore did not load the dump: $(cat "$fake/restore-runs" 2>/dev/null)"
[ "$(jq -r '"\(.restore.build_started_at) \(.copy.build_start)"' "$run_dir/state.json")" = "2026-12-19T10:00:00Z null" ] &&
  ! grep -qF -- '-run-start' "$fake/kubectl.log" ||
  fail "the copy's build start is not the restore's own: $(jq -c '[.restore.build_started_at, .copy.build_start]' "$run_dir/state.json")"
# --dispatch-env is set on each Dispatch Deployment prepare starts, the copy's, the ranking one and
# the two with no NATS, before it first serves.
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "dispatch-serves=$(kline 'scale deployment dispatch --replicas 1')"
in_order "rank-env=$(kline 'set env deployment/dispatch-rank DISPATCH_MEANING_VECTOR_ARMS=on')" "rank-serves=$(kline 'scale deployment dispatch-rank --replicas 1')"
in_order "fill-env=$(kline 'set env deployment/dispatch-fill DISPATCH_MEANING_VECTOR_ARMS=on')" "fill-serves=$(kline 'scale deployment dispatch-fill --replicas 1')"
in_order "m1-env=$(kline 'set env deployment/dispatch-m1 DISPATCH_MEANING_VECTOR_ARMS=on')" "m1-serves=$(kline 'scale deployment dispatch-m1 --replicas 1')"
[ ! -f "$fake/lock.json" ] || fail "prepare did not run down"
grep -qF "prepare: the instance $inst holds the prepared copy" "$tmp/out" || fail "prepare did not name the instance it keeps: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/loadgen.log" "$fake/psql-runs" "$fake/hnsw-runs" "$fake/neighbour-runs" "$run_dir" ||
  fail "the instance's password is on a command line or in a recorded file"

# The mark: the guard refused the copy before it and passed it after, both given the neighbour and
# instance prefixes; the mark ran as the restoring login on the instance's address, production's
# and the instance's name, its file and the guard's reached the SQL pod, and prepare.json holds them.
cmp -s "$mark" "$fake/restore/work/mark.sql" && cmp -s "$guard" "$fake/restore/work/guard.sql" || fail "the mark's and the guard's files did not reach the SQL pod"
grep -F -- "-v copy_host=$scratch_addr -v prod_address=$cloudsql_prod_addr -v copy_instance=$inst -f $fake/restore/work/mark.sql login=env" "$fake/psql-runs" | grep -q -- '-X ' ||
  fail "the mark did not run with psql -X on the instance's address, production's and the instance's name as the restoring login: $(grep mark.sql "$fake/psql-runs")"
[ "$(grep -cF -- "-v copy_host=$scratch_addr -v prod_address=$cloudsql_prod_addr -v neighbour_prefix=loadtest_neighbour_ -v instance_prefix=$cloudsql_prefix -f $fake/restore/work/guard.sql login=env" "$fake/psql-runs")" = 2 ] ||
  fail "the guard did not run twice with both prefixes as the restoring login: $(grep guard.sql "$fake/psql-runs")"
jq -e --arg i "$inst" --arg ms "$(sha256sum <"$mark" | cut -d' ' -f1)" --arg gs "$(sha256sum <"$guard" | cut -d' ' -f1)" '([.steps[] | {(.step): .}] | add) as $t
  | .mark == {sha256: $ms, at: .mark.at, instance: $i} and .mark.at >= $t.mark.started_at and .mark.at <= $t.mark.ended_at
  and .guard_sha256 == $gs and .guard_before == "refused" and .guard_after == "passed"' "$prep_json" >/dev/null ||
  fail "prepare.json does not record the mark's sha256, time and instance, the guard's sha256, and the guard refused before the mark and passed after it: $(jq -c '{mark, guard_sha256, guard_before, guard_after}' "$prep_json")"

# An index whose bytes or distinct indexed values at ten times are below 0.9 times the multiples'
# ratio times its count at multiple 1 is no copy at ten times: prepare stops before the freeze, runs
# down and leaves the instance, naming it and its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-refused
FAKE_HNSW=refuse run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_base[@]}" --prod-address "$cloudsql_prod_addr"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^copy-seed-finish ' "$fake/runner-starts" | grep -qE '^/work/loadgen seed-finish -pg-file "\$f" -timeout 20h( sh)?$' &&
  grep -qF -- '-only meaning_vectors -timeout 20h' "$fake/runner-starts" ||
  fail "prepare's seed-finishes do not take --graph-build-timeout's default, 20h: $(grep -A8 -- '-seed-finish ' "$fake/runner-starts")"
((RC == 1)) || fail "prepare whose 10x count was refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'index meaning_vectors_p0_hnsw holds 81234567 bytes' "$tmp/out" || fail "prepare's stop does not name the refused index and its basis: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "prepare froze a copy the count refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the refused prepare did not run down"
grep -qF -- "instance --namespace $ns --instance-prefix $cloudsql_prefix --tool-configmap $tool_configmap --tool-key $tool_key delete $inst" "$tmp/out" ||
  fail "the refused prepare does not name the instance's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create clone delete" ] && grep -qx "delete $m1inst" <(scratch_verbs) ||
  fail "the refused prepare deleted the instance a person reads, or not its 1x clone: $(scratch_verbs)"

# A fill paused for a backup stops prepare before any server starts on it, naming it; the instance
# is left with its delete command, and no clone is made.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-paused
FAKE_FILL_STATE=paused run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on a paused fill exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "meaning_vectors fill is paused" "$tmp/out" || fail "prepare's stop does not name the paused fill: $(cat "$tmp/out")"
! grep -qF 'dispatch-fill' "$fake/kubectl.log" || fail "prepare started dispatch-fill on a paused fill"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = create ] || fail "prepare on a paused fill cloned or deleted an instance: $(scratch_verbs)"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare on a paused fill does not name the instance's delete command: $(cat "$tmp/out")"

# A failed 1x reading on the clone stops prepare, naming it, deletes the clone once, runs down and
# leaves the instance; nothing is frozen.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-m1-failed
FAKE_HNSW=fail-m1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose 1x reading failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF "the 1x reading on the clone $m1inst failed" "$tmp/out" && grep -qF 'canceling statement due to statement timeout' "$tmp/out" ||
  fail "prepare's stop does not name the failed 1x reading and its error: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] && ! grep -qx "delete $inst" <(scratch_verbs) ||
  fail "the failed 1x reading did not delete its clone once, alone: $(scratch_verbs)"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" && ! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" ||
  fail "prepare went on to the 10x count or the freeze after a failed 1x reading"
[ ! -f "$fake/lock.json" ] || fail "prepare whose 1x reading failed did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare whose 1x reading failed does not name the instance's delete command: $(cat "$tmp/out")"

# A failed multiply stops prepare and deletes the 1x clone once, wherever its reading had got to.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-copy-failed
FAKE_COPY_FULL_FAIL_ONCE=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose multiply failed exited $RC, not 1: $(cat "$tmp/out")"
[ "$(grep -cx "delete $m1inst" <(scratch_verbs))" = 1 ] || fail "the failed multiply did not delete the 1x clone once: $(scratch_verbs)"
! grep -qF -- '-out /work/copy/hnsw-m10.json' "$fake/kubectl.log" || fail "prepare counted at ten times after a failed multiply"
[ ! -f "$fake/lock.json" ] || fail "prepare whose multiply failed did not run down"

# A mark refused (another database on the server) stops prepare there, naming psql's error, before
# anything else connects.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-mark-refused
FAKE_MARK_OTHER_DB=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'psql -f --mark-sql on database dispatch ended with 3, so the copy is not marked' "$tmp/out" && grep -qF 'refusing to mark' "$tmp/out"; } ||
  fail "prepare whose mark was refused exited $RC or does not name psql's error: $(cat "$tmp/out")"
! grep -q 'migrate-dispatch\|dispatch-fill\|before-multiply-1' "$fake/kubectl.log" || fail "prepare went on after its mark was refused"
grep -qF -- "delete $inst" "$tmp/out" || fail "the prepare whose mark was refused does not name the instance's delete command: $(cat "$tmp/out")"

# A guard that refuses the marked copy stops prepare there too: every check of it would refuse it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-guard-refused
FAKE_GUARD_REFUSE_MARKED=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
{ ((RC == 1)) && grep -qF 'the guard (--guard-sql) ended with 3 on the marked copy' "$tmp/out"; } ||
  fail "prepare whose guard refused the marked copy exited $RC or does not say so: $(cat "$tmp/out")"
! grep -q 'migrate-dispatch\|dispatch-fill\|before-multiply-1' "$fake/kubectl.log" || fail "prepare went on after its guard refused the marked copy"

# A failed SQL before the multiply stops prepare there, before any copy step, runs down and leaves
# the instance.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-sql-failed
FAKE_SQL_FILE_FAIL=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare whose SQL before the multiply failed exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'embeddings_missing' "$tmp/out" || fail "prepare's stop does not say why the SQL failed: $(cat "$tmp/out")"
! grep -q 'copy-rank-make\|copy-multiply' "$fake/kubectl.log" || fail "prepare went on to copy after a failed SQL"
[ ! -f "$fake/lock.json" ] || fail "the failed prepare did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed prepare does not name the instance's delete command: $(cat "$tmp/out")"

# A disk the restored database at the multiple does not fit with 30% free stops prepare after the
# restore, naming both sizes, before anything writes; the instance is left with its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-disk
FAKE_SCRATCH_DISK_GB=100 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on a disk too small exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'needs 142.9 GiB, above the instance'"'"'s disk of 100 GiB (dataDiskSizeGb), which holds at most multiple 7' "$tmp/out" ||
  fail "prepare's stop on a disk too small does not name the size it needs and the disk's: $(cat "$tmp/out")"
! grep -qF 'before-multiply-1.sql' "$fake/kubectl.log" && ! grep -q ' migrate-dispatch ' "$fake/job-events.log" || fail "prepare wrote on an instance whose disk is too small"
grep -qF -- "delete $inst" "$tmp/out" && [ ! -f "$fake/lock.json" ] || fail "prepare on a disk too small did not run down and name the instance's delete command: $(cat "$tmp/out")"

# A database whose track_io_timing is off stops prepare at its settings, naming it, before the fill.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-track
FAKE_TRACK_IO_TIMING=off run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) || fail "prepare on track_io_timing off exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'database dispatch runs with track_io_timing off, not on' "$tmp/out" || fail "prepare's stop does not name track_io_timing off: $(cat "$tmp/out")"
! grep -qF 'meaning_vectors_fill' "$fake/kubectl.log" || fail "prepare went on to the fill with track_io_timing off"
grep -qF -- "delete $inst" "$tmp/out" || fail "prepare on track_io_timing off does not name the instance's delete command: $(cat "$tmp/out")"

# No Dispatch pod's line names the largest meaning graph's build: prepare.json's largest_graph is
# null and its note says why. A write's lock that fails otherwise than by timing out is recorded
# as not known (null) with its error. The tool's create answers the instance's track_io_timing flag
# off, so the tool's set turns it on before up, and prepare.json records the read, the set and the
# flag after it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-no-build
FAKE_SCRATCH_TRACK_IO=off FAKE_GRAPH_BUILT_NONE=1 FAKE_BEFORE_LOCK_ERROR=1 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 0)) || fail "prepare whose pods logged no graph build exited $RC: $(cat "$tmp/out")"
jq -e '.largest_graph == null and (.largest_graph_note | test("names index=meaning_vectors_p1_hnsw, the largest meaning graph at the multiple"))
  and [.before_multiply[] | [.blocks_writes, .lock_error]] == [[null, "ERROR:  permission denied for table embeddings"], [false, null], [null, "ERROR:  permission denied for table embeddings"]]
  and .track_io_flag == {read: "off", set: true, after: "on"} and .instance.databaseFlags.track_io_timing == "on"' \
  "$fake/runner/work/copy/prepare.json" >/dev/null ||
  fail "prepare.json does not record a null largest graph with its note, a failed lock as not known, or the track_io_timing flag read off and set on: $(jq -c '{largest_graph, largest_graph_note, before_multiply, track_io_flag}' "$fake/runner/work/copy/prepare.json" 2>/dev/null)"
[ "$(scratch_verbs | sed -n 2p)" = "set $inst --flag track_io_timing=on" ] && [ "$(scratch_verbs | cut -d' ' -f1 | sed -n 3p)" = clone ] ||
  fail "prepare did not set the instance's track_io_timing flag on through the tool after its create and before up: $(scratch_verbs)"
# A flag the tool's set leaves off stops prepare before up, naming it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-flag-stuck
FAKE_SCRATCH_TRACK_IO=stuck run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}"
((RC == 1)) && grep -qF "the tool answers $inst's track_io_timing flag off after its set of --flag track_io_timing=on, not on" "$tmp/out" ||
  fail "prepare went on with a track_io_timing flag the tool's set left off: exit $RC: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create set" ] && [ ! -f "$fake/lock.json" ] ||
  fail "prepare with the flag left off did not stop after the set, before up: $(scratch_verbs)"
pass "prepare runs the tool's create from PART, up on the name and login Secret of its instance line (opening nothing there) with --dispatch-env set on every Dispatch it starts before it serves, the restore's guarded steps, the restored size held to the instance's disk (the largest multiple it holds the multiply's -max-multiple), the mark after the target guard and before anything else connects (the guard, given both prefixes, refused before it and passed after it; prepare.json's mark, guard_sha256, guard_before and guard_after), the head's migrate Job on dispatch, each --before-multiply-sql in the order given with whether it blocks writes, the database's settings and extensions, the meaning_vectors fill by dispatch-fill (a Dispatch with no NATS) until its row reads done, the drop of each meaning graph (in prepare.json), the 1x clone; then, at once, on the clone its guard, dispatch-m1 with no NATS and seed-finish -only meaning_vectors, the 1x HNSW count and the clone's delete, and on the instance copy with its ranking, multiply and probe and its seed-finish timed as fills-after-multiply and by its parts, joined before the 10x count with -compare; the largest meaning graph's build time from the pods' log, the instance's databases, loadgen neighbour-seed with the profile and the schemas, VACUUM (FREEZE, ANALYZE) and CHECKPOINT, then the copy server's now() as frozen_at, which copy.json's ready_at takes once (its ranking leaving it unwritten), job-files of instance.json, copy.json, the counts, prepare.json and neighbour-seed.json, then down, keeping the instance; the restore and copy take --run-start as their run start, and prepare refuses --maintenance-work-mem, --graph-wait-estimate, --graph-wait-measured, --graph-start-bound, either neighbour file without the other and a missing --mark-sql, --guard-sql or --neighbour-prefix; a disk too small and track_io_timing off stop it naming them, a refused mark stops it naming psql's error, a paused fill stops it before any server, a refused compare before the freeze naming the index, a failed 1x reading or multiply deletes the clone once, a failed SQL stops it before the copy, and each leaves the instance with its delete command; a build line missing leaves largest_graph null with its note"
}

# seed_test_parts DIR: two parts of a seed in DIR and a schema 1 replay manifest naming them in
# order, file artifacts of EXAMPLE-639, with their joined SHA-256 (seed_sha) and the dump's bytes of
# the day's seed (1,165,633,327); the manifest's path in seed_manifest.
seed_test_parts() {
  local dir=$1
  mkdir -p "$dir"
  printf 'the seed dump, its first part\n' >"$dir/linux-replay-seed-0114.dump.part00"
  printf 'and its second\n' >"$dir/linux-replay-seed-0114.dump.part01"
  seed_sha=$(cat "$dir/linux-replay-seed-0114.dump.part00" "$dir/linux-replay-seed-0114.dump.part01" | sha256sum | cut -d' ' -f1)
  seed_manifest=$tmp/replay-2026-10-26.json
  jq -n --arg sha "$seed_sha" --arg s0 "$(sha256sum <"$dir/linux-replay-seed-0114.dump.part00" | cut -d' ' -f1)" \
    --arg s1 "$(sha256sum <"$dir/linux-replay-seed-0114.dump.part01" | cut -d' ' -f1)" \
    --argjson b0 "$(wc -c <"$dir/linux-replay-seed-0114.dump.part00")" --argjson b1 "$(wc -c <"$dir/linux-replay-seed-0114.dump.part01")" \
    '{schema: 1, project: "LINUX", window: {from: "2026-10-26T22:55:00Z", to: "2026-10-26T23:34:00Z"},
      seed: {dump_sha256: $sha, bytes: 1165633327, migration: 114, check: {passed: true, version_size_mismatches: 0, anchors_outside_logged_block: 0},
        parts: [{file: "linux-replay-seed-0114.dump.part00", slug: "linux-replay-seed-0114-dump-part00", version: 1, bytes: $b0, sha256: $s0},
          {file: "linux-replay-seed-0114.dump.part01", slug: "linux-replay-seed-0114-dump-part01", version: 2, bytes: $b1, sha256: $s1}]},
      bundle: {tar_zst_sha256: "0fc9", parts: []}}' >"$seed_manifest"
}

part_prepare_seed() {
# ---- prepare --seed-manifest: the copy of a replay manifest's seed at multiple 1 -------------------

local part=seed1 inst run_dir mark=$tmp/seed-mark-0a.sql guard=$tmp/seed-guard-g1.sql da prep_json flags bad doc i parts=$tmp/seed-parts changed=$tmp/seed-parts-changed
local nomanifest=$tmp/replay-noseed.json failed=$tmp/replay-failed-check.json image job cm mountdir seed_sha seed_manifest
inst=$(scratch_full "$part")
seed_test_parts "$parts"
local manifest=$seed_manifest sha=$seed_sha
cp -r "$parts" "$changed"
printf 'another first part\n' >"$changed/linux-replay-seed-0114.dump.part00"
jq '.seed = null' "$manifest" >"$nomanifest"
jq '.seed.check.passed = false' "$manifest" >"$failed"
printf -- '-- the mark: copy_scratch.marker for :copy_instance\n' >"$mark"
printf -- '-- the guard: the marked copy alone\n' >"$guard"
da=$(delete_after 24)
local seed_args=(--instance-part "$part" --delete-after "$da" --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 7000
  --seed-manifest "$manifest" --seed-issue EXAMPLE-639 --private-projects none "${tool_args[@]}" --prod-address "$cloudsql_prod_addr"
  --mark-sql "$mark" --guard-sql "$guard" --neighbour-prefix loadtest_neighbour_)
# seed_prepare PARTS NAME=VALUE...: prepare --seed-manifest with each NAME=VALUE set, beside it the
# carrier of PARTS (seed-carry, as the campaign starts one), none where PARTS is empty; the
# carrier's output in $tmp/carry.out. The carrier's 10 s polls are real naps, so it reads the pod a
# few times while prepare runs, not in a loop.
seed_prepare() {
  local from=$1 pid=""
  shift
  : >"$tmp/carry.out"
  if [ -n "$from" ]; then
    env "$@" FAKE_FAST_SLEEP= bash "$cluster" seed-carry --namespace "$ns" --job "$part" --manifest "$manifest" --dir "$from" --wait 300s >"$tmp/carry.out" 2>&1 &
    pid=$!
  fi
  set +e
  env "$@" FAKE_MIGRATE=carries bash "$cluster" prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]}" >"$tmp/out" 2>&1
  RC=$?
  [ -z "$pid" ] || wait "$pid"
  set -e
}
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed FAKE_FAST_SLEEP='70 30 10' FAKE_COPY_MULTIPLE=1
scratch_env "$inst"
# Each refusal comes before the tool's create: the seed is in place of a dump, needs its issue, is
# copied at multiple 1 and waits for its carrier within the restore's own deadline, and a manifest
# with no seed or a failed seed check is no seed to restore.
for bad in "--dump-bucket $restore_bucket|--dump-bucket and --dump-prefix are refused beside it" \
  "--dump-prefix $restore_prefix|--dump-bucket and --dump-prefix are refused beside it" \
  "--multiple 10|--multiple 10 with --seed-manifest" "--seed-wait 2x|--seed-wait '2x' is not a whole number" \
  "--seed-wait 25h|--seed-wait '25h' is not a whole number of s, m or h below the restore's own"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "prepare --seed-manifest took '${bad%%|*}': $(cat "$tmp/out")"
done
flags=()
for ((i = 0; i < ${#seed_args[@]}; i++)); do
  if [ "${seed_args[i]}" = --seed-issue ]; then i=$((i + 1)); else flags+=("${seed_args[i]}"); fi
done
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--seed-issue <key> is required with --seed-manifest' "$tmp/out"; } || fail "prepare --seed-manifest took no --seed-issue: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]/#$manifest/$nomanifest}"
{ ((RC != 0)) && grep -qF -- 'names no seed (seed is null)' "$tmp/out"; } || fail "prepare took a manifest with no seed: $(cat "$tmp/out")"
run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${seed_args[@]/#$manifest/$failed}"
{ ((RC != 0)) && grep -qF -- 'the seed check failed: check.passed is false' "$tmp/out"; } || fail "prepare took a seed whose check failed: $(cat "$tmp/out")"
no_create || fail "a refused prepare --seed-manifest created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused prepare --seed-manifest ran the tool: $(cat "$fake/scratch-sql-calls")"

seed_prepare "$parts"
((RC == 0)) || fail "prepare --seed-manifest exited $RC: $(cat "$tmp/out") (its carrier: $(cat "$tmp/carry.out"))"
grep -qF "seed-carry: carried 2 of the seed's 2 parts into restore-q8x4m:/work/seed" "$tmp/carry.out" ||
  fail "the carrier beside prepare did not carry the seed's parts: $(cat "$tmp/carry.out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
# 3Gi is the seed's 1,165,633,327 bytes rounded up to whole GiB and 1 GiB more; 4Gi is 1 GiB beyond
# that.
doc=$(awk '/^# restore.yaml:/ { on = 1 } on { print } on && /^---$/ { exit }' "$fake/created.yaml")
for bad in gcsfuse 'bucketName:' 'mountPath: /dump'; do
  ! grep -qF -- "$bad" <<<"$doc" || fail "the seed's restore Job holds the dump's '$bad': $doc"
done
for want in 'serviceAccountName: dispatch-copy-restore' 'sizeLimit: 3Gi' 'ephemeral-storage: 4Gi'; do
  grep -qF -- "$want" <<<"$doc" || fail "the seed's restore Job lacks '$want': $doc"
done
cmp -s "$manifest" "$fake/restore/work/replay-2026-10-26.json" || fail "the manifest did not reach the restore's pod under its own name"
[ "$(sed -n 1,5p "$fake/pod-calls")" = "guard postgres restore-create
psql postgres create database dispatch
guard dispatch
restore seed replay-2026-10-26.json EXAMPLE-639 60m
psql dispatch create extension if not exists pg_stat_statements" ] ||
  fail "the seed's restore did not run behind the restore's guards: $(cat "$fake/pod-calls")"
grep -qF " sh /work/replay-2026-10-26.json EXAMPLE-639 4 60m" "$fake/restore-runs" ||
  fail "the seed's restore was not given the manifest in its pod, the issue, the jobs and the wait: $(cat "$fake/restore-runs")"
in_order "restore=$(kline 'exec restore-q8x4m -c restore')" "mark=$(kline '-f /work/mark.sql')" \
  "migration=$(kline 'select max(version) from schema_migrations')" "fixture=$(kline "-- replay fixture preparation $sha")" \
  "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")" \
  "multiply=$(kline 'copy-multiply')" "mark-ready=$(kline '/work/loadgen copy -mark-ready ')"
grep -A12 -- '^copy-multiply ' "$fake/runner-starts" | grep -qE -- '-multiple 1( |$)' && ! grep -q -- '-recovery-point' "$fake/runner-starts" ||
  fail "the seed was not copied at multiple 1 from its restored source: $(grep -A12 -- '^copy-multiply ' "$fake/runner-starts")"
jq -e --arg sha "$sha" '.restore | .kind == "seed" and .seed_manifest == "replay-2026-10-26.json" and .seed_dump_sha256 == $sha
  and .seed_issue == "EXAMPLE-639" and .snapshot == "2026-10-26T23:34:00Z" and .build_started_at == "2026-12-19T10:00:00Z" and .size_bytes == 10737418240
  and (has("seed_bucket") | not)' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the seed's restore: $(jq -c .restore "$run_dir/state.json")"
prep_json=$fake/runner/work/copy/prepare.json
jq -e --arg sha "$sha" '.snapshot == null and .build_started_at == "2026-12-19T10:00:00Z"
  and .seed == {manifest: "replay-2026-10-26.json", dump_sha256: $sha, issue: "EXAMPLE-639",
    fixture_preparation: {ran: true, seed_dump_sha256: $sha, project: "LINUX", person: "person-seed", events_changed: 1}}
  and ([.steps[].step] | index("restore") < index("mark") and index("mark") < index("seed-fixture") and index("seed-fixture") < index("migrate")
    and index("migrate") < index("multiply"))' "$prep_json" >/dev/null ||
  fail "prepare.json does not name the seed with no dump snapshot, its fixture preparation, or its steps in order: $(jq -c '{snapshot, build_started_at, seed, steps: [.steps[].step]}' "$prep_json" 2>/dev/null)"
jq -e --slurpfile p "$prep_json" '.ready_at == $p[0].frozen_at' "$fake/runner/work/copy/copy.json" >/dev/null ||
  fail "the seed's copy.json is not ready at prepare.json's frozen_at: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null)"
[ ! -e "$fake/seed-ids-moved" ] || fail "prepare moved an id map the seed keeps under the names loadgen reads"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed-old-ids
seed_prepare "$parts" FAKE_SEED_OLD_IDS=1
((RC == 0)) && [ -e "$fake/seed-ids-moved" ] || fail "prepare on a seed with the older id map exited $RC or did not move it: $(cat "$tmp/out")"
in_order "fixture=$(kline "-- replay fixture preparation $sha")" "move=$(kline 'alter table loadtest.replay_ids set schema public')" \
  "migrate=$(awk '$1 == "create" && $2 == "migrate-dispatch" { print $3; exit }' "$fake/job-events.log")"

# Each stop comes before what follows it, prepare runs down, and the instance is left with its
# delete command: loadgen replay-creator-sql refusing the seed stops before the restore; no carrier
# by the restore's wait, or a carried part whose SHA-256 is not the manifest's, stops in the restore
# before anything else runs, its refusal in the Job's log; a seed at another migration than the
# manifest's, or a fixture preparation that changed no event, stops before the migrate step.
for bad in "|FAKE_LOADGEN_FAIL=replay-creator-sql|is not the immutable fixture loadgen prepares|restore-none" \
  "|FAKE_SEED_WAIT_S=1|no carrier finished the seed's parts: /work/seed/ready was not there within the restore's -seed-wait 60m|restore" \
  "$changed|FAKE_SEED_WAIT_S=60|part linux-replay-seed-0114.dump.part00 has SHA-256 $(sha256sum <"$changed/linux-replay-seed-0114.dump.part00" | cut -d' ' -f1); the manifest says $(jq -r '.seed.parts[0].sha256' "$manifest")|restore" \
  "$parts|FAKE_SEED_MIGRATION=113|the restored seed is at migration 113, the manifest says 114|fixture" \
  "$parts|FAKE_FIXTURE=unverified|the fixture preparation returned no verified changed-event record|fixture"; do
  IFS='|' read -r -a flags <<<"$bad"
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-seed-stop-$((++i))
  seed_prepare "${flags[0]}" "${flags[1]}"
  { ((RC == 1)) && grep -qF -- "${flags[2]}" "$tmp/out"; } || fail "prepare --seed-manifest under ${flags[1]} exited $RC or does not say '${flags[2]}': $(cat "$tmp/out")"
  case ${flags[3]} in
    restore-none) [ ! -s "$fake/pod-calls" ] && [ ! -s "$fake/restore-job.log" ] || fail "prepare under ${flags[1]} ran the restore: $(cat "$fake/pod-calls" 2>/dev/null)" ;;
    restore)
      [ "$(tail -n1 "$fake/pod-calls")" = "restore seed replay-2026-10-26.json EXAMPLE-639 60m" ] && [ "$(awk '$1 == "delete"' "$fake/restore-job.log" | wc -l)" = 1 ] &&
        ! grep -qF -- '-f /work/mark.sql' "$fake/kubectl.log" || fail "prepare under ${flags[1]} went on after the seed's restore, or did not delete its Job: $(cat "$fake/pod-calls")"
      ;;
    fixture)
      ! grep -q ' migrate-dispatch ' "$fake/job-events.log" && ! grep -qF 'copy-multiply' "$fake/kubectl.log" ||
        fail "prepare under ${flags[1]} ran the migrate step or the copy after the fixture preparation stopped"
      ;;
  esac
  [ ! -f "$fake/lock.json" ] && grep -qF -- "delete $inst" "$tmp/out" || fail "prepare under ${flags[1]} did not run down and name the instance's delete command: $(cat "$tmp/out")"
done

image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  prepare --seed-manifest "$manifest" --seed-issue EXAMPLE-639
((RC == 0)) || fail "run-job -- prepare --seed-manifest exited $RC: $(cat "$tmp/out")"
doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
[ "$(jq -r '.data["seed-manifest"]' <<<"$cm")" = "$(cat "$manifest")" ] &&
  jq -e --arg p "$mountdir/seed-manifest/replay-2026-10-26.json" '.spec.template.spec.containers[0].args | index("--seed-manifest") as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
  fail "run-job did not carry --seed-manifest under its own name: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
pass "prepare --seed-manifest refuses a dump's flags beside it, no --seed-issue, a multiple other than 1, a --seed-wait that is no duration or not inside the restore's deadline and a manifest with no seed or a failed check before the tool's create; restores the seed in the restore's pod of the restore identity with no dump mount and its /work sized for the seed's parts and joined dump, behind the guard on postgres and on dispatch, its restore waiting for the parts its carrier brings into /work/seed, records it in state.json with its issue, marks it, reads its migration against the manifest's, runs loadgen replay-creator-sql's fixture preparation for its SHA-256 (moving an older id map under the names loadgen reads), runs the head's migrate Job, copies it at multiple 1 from the restored source, and names the seed and its fixture preparation in prepare.json with no dump snapshot; a seed loadgen will not prepare, no carrier by the restore's wait, a carried part that does not verify, another migration or an unverified fixture stop it before what follows, and run-job carries the manifest under its own name"
}

part_seed_fetch() {
# ---- seed-fetch: the seed's parts through the dispatch CLI in the issue pod --------------------------

local dir=$tmp/seed-fetch seed_sha seed_manifest wrong=$tmp/replay-wrong-sha.json
seed_test_parts "$tmp/seed-source"
mkdir -p "$fake/artifacts/EXAMPLE-639"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part00" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part00.v1"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part01" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
jq '.seed.dump_sha256 = ("e" * 64)' "$seed_manifest" >"$wrong"
# The issue pod holds no token file: its dispatch CLI holds its own credential.
unset DISPATCH_TOKEN_FILE
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
((RC == 0)) || fail "seed-fetch exited $RC: $(cat "$tmp/out")"
[ "$(cat "$fake/dispatch-api.log")" = "/api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part00/versions/1
/api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part01/versions/2" ] &&
  cmp -s "$dir/linux-replay-seed-0114.dump.part00" "$tmp/seed-source/linux-replay-seed-0114.dump.part00" &&
  cmp -s "$dir/linux-replay-seed-0114.dump.part01" "$tmp/seed-source/linux-replay-seed-0114.dump.part01" ||
  fail "seed-fetch did not fetch each part once, in order, through dispatch api: $(cat "$fake/dispatch-api.log" 2>/dev/null)"
: >"$fake/dispatch-api.log"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
((RC == 0)) && [ ! -s "$fake/dispatch-api.log" ] || fail "seed-fetch again exited $RC or fetched again parts it held: $(cat "$fake/dispatch-api.log")"
printf 'changed\n' >"$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
rm -f -- "$dir/linux-replay-seed-0114.dump.part01"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "part linux-replay-seed-0114.dump.part01: sha256 $(printf 'changed\n' | sha256sum | cut -d' ' -f1), the manifest says" "$tmp/out" &&
  [ ! -e "$dir/linux-replay-seed-0114.dump.part01" ]; } || fail "seed-fetch kept a changed part, or did not name it: $(cat "$tmp/out")"
cp "$tmp/seed-source/linux-replay-seed-0114.dump.part01" "$fake/artifacts/EXAMPLE-639/linux-replay-seed-0114-dump-part01.v2"
run_cluster seed-fetch --namespace "$ns" --manifest "$wrong" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "the joined seed parts' sha256 is $seed_sha, the manifest's dump_sha256 $(printf 'e%.0s' {1..64})" "$tmp/out"; } ||
  fail "seed-fetch took parts whose join is not the manifest's seed: $(cat "$tmp/out")"
rm -rf -- "$dir"
FAKE_DISPATCH_API_FAIL=1 run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue EXAMPLE-639 --dir "$dir"
{ ((RC != 0)) && grep -qF "dispatch: GET /api/v1/issues/EXAMPLE-639/artifacts/linux-replay-seed-0114-dump-part00/versions/1: 403 Forbidden" "$tmp/out"; } ||
  fail "a refused download did not stop seed-fetch with the CLI's answer: $(cat "$tmp/out")"
run_cluster seed-fetch --namespace "$ns" --manifest "$seed_manifest" --issue 'dispatch://EXAMPLE-639' --dir "$dir"
{ ((RC != 0)) && grep -qF -- "--issue 'dispatch://EXAMPLE-639' is not an issue key" "$tmp/out"; } || fail "seed-fetch took an issue of no key: $(cat "$tmp/out")"
pass "seed-fetch fetches the seed's parts one at a time through dispatch api where the pod holds no token file, keeps a part whose SHA-256 matches, refuses and deletes a changed one, refuses parts whose join is not the manifest's seed, and stops on a refused download with the CLI's answer"
}

part_seed_carry() {
# ---- seed-carry: the fetched parts into the restore's pod of a prepare Job -------------------------

local parts=$tmp/seed-carry-parts seed_sha seed_manifest pod_dir=$fake/restore/work/seed lines
reset_fake
seed_test_parts "$parts"
export FAKE_FAST_SLEEP=10
local carry=(seed-carry --namespace "$ns" --job seed1 --manifest "$seed_manifest" --dir "$parts")
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "no restore pod of the Job seed1 did not wait for the seed's parts (/work/seed/waiting) within --wait 1s" "$tmp/out"; } ||
  fail "seed-carry with no restore pod did not stop at its --wait: $(cat "$tmp/out")"
jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}},
  {metadata: {name: "restore-x2b7q", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}}]}' >"$fake/pods.role.restore.json"
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "the Job seed1 runs several restore pods (restore-q8x4m restore-x2b7q)" "$tmp/out"; } || fail "seed-carry took one of several restore pods: $(cat "$tmp/out")"
jq -n '{items: [{metadata: {name: "restore-q8x4m", labels: {"dispatch-loadtest/role": "restore"}}, status: {phase: "Running"}}]}' >"$fake/pods.role.restore.json"
run_cluster "${carry[@]}" --wait 1s
{ ((RC != 0)) && grep -qF "restore-q8x4m did not wait for the seed's parts (/work/seed/waiting) within --wait 1s" "$tmp/out" && [ ! -e "$pod_dir/ready" ]; } ||
  fail "seed-carry carried into a pod whose restore does not wait: $(cat "$tmp/out")"
mkdir -p "$pod_dir" && : >"$pod_dir/waiting"
: >"$fake/kubectl.log"
run_cluster "${carry[@]}"
((RC == 0)) || fail "seed-carry exited $RC: $(cat "$tmp/out")"
# run-job --own-names names the run's restore Job seed1-restore; its pods carry the run's own id.
grep -qF -- "get pods -l job-name=seed1-restore,dispatch-loadtest/role=restore -o json" "$fake/kubectl.log" ||
  fail "seed-carry did not look for the restore pod of the Job seed1's restore Job: $(grep -F 'get pods' "$fake/kubectl.log")"
lines=$(grep -E ' cp | mv | touch ' "$fake/kubectl.log" | sed -E 's/^.* (cp|mv|touch) /\1 /; s#'"$parts"'/##; s#restore-q8x4m:##')
[ "$lines" = "cp linux-replay-seed-0114.dump.part00 /work/seed/linux-replay-seed-0114.dump.part00.part -c restore
mv /work/seed/linux-replay-seed-0114.dump.part00.part /work/seed/linux-replay-seed-0114.dump.part00
cp linux-replay-seed-0114.dump.part01 /work/seed/linux-replay-seed-0114.dump.part01.part -c restore
mv /work/seed/linux-replay-seed-0114.dump.part01.part /work/seed/linux-replay-seed-0114.dump.part01
touch /work/seed/ready" ] || fail "seed-carry did not copy each part to .part, move it, then write ready last: $lines"
cmp -s "$parts/linux-replay-seed-0114.dump.part01" "$pod_dir/linux-replay-seed-0114.dump.part01" && [ -e "$pod_dir/ready" ] && ! ls "$pod_dir"/*.part >/dev/null 2>&1 ||
  fail "the restore's pod does not hold the parts and ready, with no half part: $(ls "$pod_dir")"
rm -f -- "$pod_dir/ready" "$pod_dir/linux-replay-seed-0114.dump.part01"
: >"$fake/kubectl.log"
run_cluster "${carry[@]}"
((RC == 0)) && [ "$(grep -c ' cp ' "$fake/kubectl.log")" = 1 ] && grep -qF 'dump.part01.part' "$fake/kubectl.log" ||
  fail "a second carrier copied again a part the pod held: $(grep ' cp ' "$fake/kubectl.log")"
rm -f -- "$pod_dir/ready" "$pod_dir/linux-replay-seed-0114.dump.part00"
FAKE_SEED_CP_FAIL=1 run_cluster "${carry[@]}"
{ ((RC != 0)) && grep -qF "seed-carry: kubectl -n $ns cp $parts/linux-replay-seed-0114.dump.part00 restore-q8x4m:/work/seed/linux-replay-seed-0114.dump.part00.part -c restore answered: error: unable to upgrade connection: Forbidden" "$tmp/out" &&
  [ ! -e "$pod_dir/ready" ]; } || fail "a refused cp did not stop seed-carry quoting kubectl's answer: $(cat "$tmp/out")"
FAKE_SEED_EXEC_FAIL=1 run_cluster "${carry[@]}"
{ ((RC != 0)) && grep -qF "(the read of /work/seed/waiting) answered: Error from server (Forbidden): pods \"restore-q8x4m\" is forbidden" "$tmp/out"; } ||
  fail "a refused exec did not stop seed-carry quoting kubectl's answer: $(cat "$tmp/out")"
pass "seed-carry refuses several restore pods of its Job, waits until --wait for the one whose restore waits for the parts, copies each part to .part and moves it to its name, then writes ready last; a second carrier copies only a part the pod lacks; a refused cp or exec stops it quoting kubectl's answer"
}

part_shape() {
# ---- shape: one shape's run on a clone of the prepared copy, as one Job ------------------------------

local part=shape1 inst prep=${cloudsql_prefix}prep1-a1b2c3 run_dir bad flags reuse=$tmp/shape-copy.json da
inst=$(scratch_full "$part")
local hot=$tmp/hot-set.txt rels=$tmp/prewarm-relations.txt k down_at delete_at verbs at nprofile=$tmp/shape-neighbour-profile.json
printf '{"schema": 1, "groups": [{"name": "broker"}, {"name": "daemons"}]}\n' >"$nprofile"
da=$(delete_after 6)
# The prepared copy's record: its dump's snapshot an hour ago, 24 hours after which is every graph
# wait's -deadline; one names no snapshot.
local reuse_nosnap=$tmp/shape-copy-nosnap.json deadline
jq -n --arg s "$(date -u -d '-1 hour' +%Y-%m-%dT%H:%M:%SZ)" --arg b "$(date -u -d '-50 min' +%Y-%m-%dT%H:%M:%SZ)" --arg r "$(date -u -d '-10 min' +%Y-%m-%dT%H:%M:%S.250Z)" \
  '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z", source: {kind: "dump", snapshot_time: $s, build_started_at: $b}, ready_at: $r}' >"$reuse"
deadline=$(date -u -d "@$(($(date -u -d "$(jq -r .source.snapshot_time "$reuse")" +%s) + 86400))" +%Y-%m-%dT%H:%M:%SZ)
jq 'del(.source)' "$reuse" >"$reuse_nosnap"
printf '# the search family'"'"'s relations\nembeddings\nissues\n' >"$hot"
printf 'embeddings\nembeddings_embedding_hnsw_idx\n' >"$rels"
# Each kind's exact-read bound as the server's build gives it (loadgen meaning-bounds), in the form
# graph-walkable's -bound takes, which the run passes through as given.
local bounds=(--graph-bound 'ask_part>10000' --graph-bound 'comment_block>10000' --graph-bound 'document_block>10000'
  --graph-bound 'issue>=5100' --graph-bound 'message_block>10000')
local bound_flags="-bound 'ask_part>10000' -bound 'comment_block>10000' -bound 'document_block>10000' -bound 'issue>=5100' -bound 'message_block>10000'"
local shape_unbound=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}")
local shape_core=("${shape_unbound[@]}" "${bounds[@]}")
local shape_base=("${shape_core[@]}" --wave 1 --run-kind first)
local shape_args=("${shape_base[@]}" --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200
  --hot-set-relations "$hot" --fault-delay 'GET /api/v1/search=2s' --headroom 1.2,1.5 --headroom-duration 1m
  --prewarm restart,restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3,stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank --prewarm-duration 1m --prewarm-at 30s --neighbour-profile "$nprofile"
  --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --dispatch-env DISPATCH_ARMS_NOTE=a=b)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# A day's webhook deliveries, which a shape with the data cache refuses: its sender runs for the
# planned warm-up and window, and the cache's warm-up ends the window at its own time.
local wrates=$tmp/shape-webhook-rates.json
printf '{"source": "a test", %s, "deliveries": [{"event": "push"}]}\n' "$mix_day" >"$wrates"
for bad in "--prewarm restart,bogus --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,bogus' is not" \
  "--data-cache --webhook-rates $wrates|--webhook-rates sends for the warm-up and the window as planned, and with --data-cache" \
  "--prewarm cold --prewarm-duration 1m --prewarm-at 30s|--prewarm 'cold' is not a list of restart, stop, restart:NAME=VALUE" \
  "--prewarm warm --prewarm-duration 1m --prewarm-at 30s|--prewarm 'warm' is not a list of restart, stop, restart:NAME=VALUE" \
  "--prewarm restart,restart --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart,restart' is not a list" \
  "--prewarm stop:ARMS=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'stop:ARMS=on' is not a list" \
  "--prewarm restart:arms=on --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:arms=on' is not a list" \
  "--prewarm restart:ARMS --prewarm-duration 1m --prewarm-at 30s|--prewarm 'restart:ARMS' is not a list" \
  "--prewarm restart:ARMS=on --prewarm-duration 1m --prewarm-at 30s|'ARMS=on' is no DISPATCH_NAME=VALUE" \
  "--prewarm restart:DISPATCH_A=1,bogus --prewarm-duration 1m --prewarm-at 30s|'bogus' is neither restart, stop, KIND:NAME=VALUE nor" \
  "--prewarm restart,DISPATCH_A=1 --prewarm-duration 1m --prewarm-at 30s|'DISPATCH_A=1' is neither restart, stop, KIND:NAME=VALUE nor" \
  "--prewarm stop:DISPATCH_A=1,DISPATCH_A=2 --prewarm-duration 1m --prewarm-at 30s|the step stop:DISPATCH_A=1,DISPATCH_A=2 names DISPATCH_A twice" \
  "--pause-after-measured|--pause-after-measured needs --pause-max D" "--pause-after-measured --pause-max soon|--pause-after-measured needs --pause-max D" \
  "--pause-max 30m|--pause-max belongs to --pause-after-measured" "--hub-claim-bytes 0|--hub-claim-bytes '0' is not a whole number of bytes above 0" \
  "--hub-claim-bytes 5GiB|--hub-claim-bytes '5GiB' is not a whole number of bytes above 0" \
  "--prewarm restart:DISPATCH_A=1,DISPATCH_A=2 --prewarm-duration 1m --prewarm-at 30s|the step restart:DISPATCH_A=1,DISPATCH_A=2 names DISPATCH_A twice" \
  "--prewarm restart:DISPATCH_A=1,DISPATCH_B=2,restart:DISPATCH_B=2,DISPATCH_A=1 --prewarm-duration 1m --prewarm-at 30s|the step restart:DISPATCH_B=2,DISPATCH_A=1 comes twice" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-relations $rels|shape takes no --prewarm-relations" \
  "--dispatch-env dispatch_arms=on|--dispatch-env 'dispatch_arms=on' is not NAME=VALUE" \
  "--dispatch-env 9ARMS=on|--dispatch-env '9ARMS=on' is not NAME=VALUE" "--dispatch-env ARMS|--dispatch-env 'ARMS' is not NAME=VALUE" \
  "--dispatch-env ARMS=on --dispatch-env ARMS=off|--dispatch-env names ARMS twice" \
  "--graph-bound issue=5100|--graph-bound 'issue=5100' is not KIND>N or KIND>=N" "--graph-bound Issue>5100|--graph-bound 'Issue>5100' is not KIND>N or KIND>=N" \
  "--graph-bound issue>-1|--graph-bound 'issue>-1' is not KIND>N or KIND>=N" "--graph-wait 1h|shape takes no --graph-wait" \
  "--prewarm-at 30s|--prewarm-at belongs to --prewarm" "--flag effective_cache_size=100GB|keeps Cloud SQL's default effective_cache_size" \
  "--tier db-custom-48-393216 --zone us-central1-a|--zone is create's alone" "--dump-bucket $restore_bucket|shape takes no --dump-bucket" \
  "--variant-sql $hot|shape takes no --variant-sql" "--headroom 1.2,0.9 --headroom-duration 1m|--headroom '1.2,0.9' is not" \
  "--headroom 1.2,1.2 --headroom-duration 1m|--headroom '1.2,1.2' is not" "--headroom 1.2|--headroom needs --headroom-duration" \
  "--headroom-duration 1m|--headroom-duration belongs to --headroom" \
  "--neighbour-profile $nprofile --drop-neighbours|--neighbour-profile (a shared run) and --drop-neighbours (an alone run) are refused together" \
  "--probe both|--neighbour-profile FILE (a shared run: loadgen neighbour-drive beside the measured replay) or --drop-neighbours" \
  "--drop-neighbours --neighbour-conns 32|--neighbour-conns belongs to --neighbour-profile" \
  "--neighbour-profile $nprofile --neighbour-conns 0|--neighbour-conns '0' is not a whole number above 0" \
  "--drop-neighbours --graph-start-bound 6h|shape takes no --graph-start-bound" \
  "--prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart-2 --prewarm-past-60-size 3m --prewarm-scope-bytes 1|--prewarm-past-60 'restart-2' names no step of --prewarm" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-scope-bytes 1|--prewarm-past-60 needs --prewarm-past-60-size D" \
  "--prewarm restart --prewarm-duration 2m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 1m --prewarm-scope-bytes 1|--prewarm-past-60-size 1m is under --prewarm-duration 2m" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m|--prewarm-past-60 needs --prewarm-scope-bytes N" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60-size 3m|--prewarm-past-60-size belongs to --prewarm-past-60" \
  "--prewarm-past-60 restart|--prewarm-past-60 belongs to --prewarm" \
  "--prewarm restart,restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m --prewarm-scope-bytes 1|--prewarm 'restart,restart' is not a list" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m --prewarm-scope-bytes 1 --webhook-rates $wrates|give --prewarm-past-60 no --webhook-rates"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
local window_flags window_duration window_error
for bad in "--neighbour-profile $nprofile --neighbour-start-minute -1|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 60|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 1.5|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute later|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 59|2m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile --neighbour-start-minute 39|22m|--neighbour-start-minute" \
  "--neighbour-profile $nprofile|61m|--duration" \
  "--neighbour-profile $nprofile|90s|--duration" \
  "--drop-neighbours --neighbour-start-minute 0|2m|--neighbour-start-minute" \
  "--drop-neighbours --neighbour-start-minute 39|2m|--neighbour-start-minute" \
  "--neighbour-start-minute 39|2m|--neighbour-start-minute"; do
  IFS='|' read -r window_flags window_duration window_error <<<"$bad"
  read -r -a flags <<<"$window_flags"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/$window_duration}" "${flags[@]}"
  ((RC != 0)) && grep -qF -- "$window_error" "$tmp/out" ||
    fail "shape took an invalid neighbour window '$bad': $(cat "$tmp/out")"
done
for bad in "--drop-neighbours|--wave N is required" "--drop-neighbours --wave 0 --run-kind first|--wave N is required" \
  "--drop-neighbours --wave 1|--run-kind '' is not" "--drop-neighbours --wave 1 --run-kind cold|--run-kind 'cold' is not" \
  "--drop-neighbours --wave 1 --run-kind control|--run-kind control is the base's control run"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
# The measured replay's warm-up is 30 minutes at the least, and a run that waits for the meaning
# graphs is given their bounds.
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#30m/29m}" --drop-neighbours
{ ((RC != 0)) && grep -qF -- "warm-up (--warmup 29m) is under 30 minutes" "$tmp/out"; } || fail "shape took a warm-up under 30 minutes: $(cat "$tmp/out")"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_unbound[@]}" --wave 1 --run-kind first --drop-neighbours
{ ((RC != 0)) && grep -qF -- "--graph-bound is required" "$tmp/out"; } || fail "shape took no --graph-bound: $(cat "$tmp/out")"
# A second run and each control run hold the warm-up, the graph wait and the measured hour alone; a
# control-delay run is the head's with a delay on the search route.
for kind in second control-delay; do
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind "$kind" --drop-neighbours \
    --fault-delay 'GET /api/v1/search=2s' --headroom 1.2 --headroom-duration 1m
  { ((RC != 0)) && grep -qF -- "--run-kind $kind takes no --headroom" "$tmp/out"; } || fail "shape --run-kind $kind took --headroom: $(cat "$tmp/out")"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind "$kind" --drop-neighbours \
    --fault-delay 'GET /api/v1/search=2s' --prewarm restart --prewarm-duration 1m --prewarm-at 30s
  { ((RC != 0)) && grep -qF -- "--run-kind $kind takes no --prewarm" "$tmp/out"; } || fail "shape --run-kind $kind took --prewarm: $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind control-delay --drop-neighbours
{ ((RC != 0)) && grep -qF -- "--run-kind control-delay is the head's run with a delay on the search route, so it needs --fault-delay" "$tmp/out"; } ||
  fail "shape --run-kind control-delay took no --fault-delay: $(cat "$tmp/out")"
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "shape took a PART that is no part of an instance's name: $(cat "$tmp/out")"
no_create || fail "a refused shape created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape ran the tool: $(cat "$fake/scratch-sql-calls")"

# The stop step's graphs are not back within the rest of its window: recorded, not fatal.
FAKE_GRAPH_COLD_PREWARM=stop run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]/#2m/15m}" \
  --neighbour-start-minute 39
((RC == 0)) || fail "shape exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
verbs="clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --edition ENTERPRISE --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200
restart $inst
restart $inst
stop $inst
start $inst
delete $inst"
[ "$(scratch_verbs)" = "$verbs" ] || fail "shape's tool calls are not the clone, the set, each prewarm step's and the delete: $(scratch_verbs)"
# Each --dispatch-env pair is set on the Dispatch Deployment before it first serves, and the run's
# state and shape.json record them.
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_ARMS_NOTE=a=b')" \
  "serves=$(kline 'scale deployment dispatch --replicas 1')"
jq -e '.dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not record the run's --dispatch-env: $(jq -c .dispatch_env "$run_dir/state.json")"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
grep -q -- '-copy-id copy-20261219T030000Z' "$fake/reuse-checks" || fail "shape did not start the prepared copy (start --reuse-copy)"
# The database's settings are read after the reuse and before the replay; instance.json is the
# set's answer.
in_order "reuse=$(kline 'copy -check-complete')" "settings=$(kline 'from pg_settings')" "replay=$(kline 'run -source mix')"
! grep -q 'variant' "$fake/pod-calls" "$fake/job-files-runs" || fail "shape ran or shipped a variant"
jq -e '.tier == "db-custom-N4-48-393216"' "$fake/runner/work/steps/shape/instance.json" >/dev/null ||
  fail "the shape step's instance.json is not the set's answer: $(cat "$fake/runner/work/steps/shape/instance.json" 2>/dev/null)"
# The measured replay takes the warm-up and the hot set; each headroom step is one more replay at
# the factor of both multiples, after it and before the prewarm steps, each one more replay too.
grep -qE '^replay-mix-shape .* -duration 15m -warmup 30m ' "$fake/runner-starts" || fail "the measured replay is not -duration 15m -warmup 30m: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -qF -- '-warmup-end-file' "$fake/runner-starts" || fail "a run with no data cache gave the warm-up an end file: $(grep -- '-warmup-end-file' "$fake/runner-starts")"
grep -qF -- '-hot-set-relations /work/steps/shape/hot-set-relations.txt' "$fake/runner-starts" || fail "pg-statements was given no -hot-set-relations"
grep -qF -- 'set env deployment/dispatch DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/search=2s' "$fake/kubectl.log" ||
  fail "shape did not hand --fault-delay to replay-mix: $(grep -F 'set env' "$fake/kubectl.log")"
# Every pg-statements of the run (the measured, two headroom and three prewarm steps) reads the
# meaning graphs' state at the window's edges, at each --graph-bound as given.
[ "$(grep -c '^pg-' "$fake/runner-starts")" = 6 ] &&
  ! grep '^pg-' "$fake/runner-starts" | grep -vqF -- ' -meaning-graphs -bound ask_part>10000 -bound comment_block>10000 -bound document_block>10000 -bound issue>=5100 -bound message_block>10000' ||
  fail "a pg-statements of the run ran without -meaning-graphs and each --graph-bound: $(grep '^pg-' "$fake/runner-starts")"
# The measured step waits, once Dispatch serves after its last roll (the hooks), until the meaning
# graphs are walkable, at most until the dump's snapshot plus 24 hours or until the prewarm log the
# Dispatch pods' lines stream into stalls for 30 min, before anything of its window starts;
# graphs-warm.json goes with the step's files.
grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/shape/prewarm-log.txt -stall-after 30m -deadline $deadline $bound_flags -out /work/steps/shape/graphs-warm.json" "$fake/graph-runs" ||
  fail "the measured step's graph wait is not loadgen graph-walkable -wait -interval 5s with the step's prewarm-log.txt as -stall-log, -stall-after 30m, the dump's snapshot plus 24 hours ($deadline) as -deadline and each --graph-bound, quoted: $(cat "$fake/graph-runs" 2>/dev/null)"
grep -qxF DSN_DBNAME=dispatch "$fake/graph-runs" || fail "graph-walkable did not run on the clone's dispatch"
in_order "hooks=$(kline 'DISPATCH_TEST_ROUTE_DELAY')" "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" \
  "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
awk '/job-files -step/ && /graphs-warm.json/ { found = 1 } END { exit !found }' "$fake/kubectl.log" || fail "the step's job-files does not ship graphs-warm.json"
! grep -q '/work/steps/prewarm-[a-z]*/graphs-warm.json' "$fake/graph-runs" || fail "a prewarm step waited for the graphs before its replay"
# While every graph wait runs, the Dispatch pods' lines of the meaning-vector prewarm stream into the
# step's prewarm log, which the wait reads as its stall log; after it, loadgen prewarm-rate of them,
# before the step's replay, shipped with its files. The measured step's are prewarm-log.txt and
# prewarm-rate.json, the step-1 prewarm's the campaign reads; each later step's carry its id, since
# job-files ships every step's files into the run's one log, where a name is one file.
local log rate
for k in shape headroom-1.2 headroom-1.5 prewarm-restart prewarm-restart-2 prewarm-stop; do
  log=prewarm-log-${k#prewarm-}.txt rate=prewarm-rate-${k#prewarm-}.json
  [ "$k" != shape ] || log=prewarm-log.txt rate=prewarm-rate.json
  grep -qxF "/work/steps/$k/$log: dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg=\"dispatch: prewarming meaning vector partitions\"" "$fake/graph-stall-logs" ||
    fail "the step $k's graph wait did not read the pods' prewarm lines streaming into its stall log $log while it ran: $(cat "$fake/graph-stall-logs" 2>/dev/null)"
  grep -qxF "/work/loadgen prewarm-rate -log /work/steps/$k/$log -out /work/steps/$k/$rate" "$fake/prewarm-runs" &&
    grep -qF 'msg="dispatch: prewarming meaning vector partitions"' "$fake/runner/work/steps/$k/$log" ||
    fail "the step $k has no $log of the pods' prewarm lines and loadgen prewarm-rate of it into $rate: $(grep prewarm-rate "$fake/prewarm-runs")"
done
in_order "graphs-warm=$(kline '-out /work/steps/shape/graphs-warm.json')" "prewarm-rate=$(kline 'prewarm-rate -log /work/steps/shape/prewarm-log.txt')" \
  "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
# Likewise the judge's files and the step's own (fleet.json, images.json, layout.json,
# stand-ins.json, hub-store.json, the two background counts and meaning-graphs.json): the measured
# step's under their names, each later step's under its id.
local own='fleet images layout stand-ins hub-store background-start background-end meaning-graphs' sfx
local plain=' (judge-input|meta|summary|graphs-warm|fleet|images|layout|stand-ins|hub-store|background-start|background-end|meaning-graphs)\.json( |$)| prewarm-(log\.txt|rate\.json)( |$)'
grep -qxE "shape [^ ]+ judge-input\.json meta\.json summary\.json prewarm-log\.txt prewarm-rate\.json graphs-warm\.json $(for f in $own; do printf '%s ' "$f\\.json"; done | sed 's/ $//')" "$fake/job-files-runs" ||
  fail "the measured step's job-files does not ship judge-input.json, meta.json, summary.json, prewarm-log.txt, prewarm-rate.json, graphs-warm.json and its own files under their names: $(cat "$fake/job-files-runs")"
for k in headroom-1.2 prewarm-restart-2; do
  sfx=${k#prewarm-} sfx=${sfx//./\\.}
  grep -qxE "$k [^ ]+ judge-input-$sfx\.json meta-$sfx\.json summary-$sfx\.json prewarm-log-$sfx\.txt prewarm-rate-$sfx\.json graphs-warm-$sfx\.json $(for f in $own; do printf '%s ' "$f-$sfx\\.json"; done | sed 's/ $//')" "$fake/job-files-runs" ||
    fail "the later step $k's job-files does not ship its judge, prewarm and graph wait files and its own files under its id: $(cat "$fake/job-files-runs")"
done
! p=$plain awk '$1 != "shape" && $0 ~ ENVIRON["p"]' "$fake/job-files-runs" | grep -q . ||
  fail "a step after the measured one ships a file of a step-1 name: $(p=$plain awk '$1 != "shape" && $0 ~ ENVIRON["p"]' "$fake/job-files-runs")"
cmp -s "$hot" "$fake/runner/work/steps/shape/hot-set-relations.txt" || fail "the hot set's relations were not staged in the runner"
grep -qE "^neighbour-shape /work/loadgen neighbour-drive -dsn-file /work/secrets/neighbour-shape\.[0-9a-f]+/pg-url -profile /work/steps/shape/neighbour-profile.json -start-minute 39 -minutes 15 -warmup 1800s -duration 2820s -conns 64 -out /work/steps/shape/neighbour.json$" "$fake/runner-starts" ||
  fail "shape did not select neighbour minutes 39 through 53 for the 15-minute window, with its warm-up and 2 min after it: $(grep '^neighbour-' "$fake/runner-starts")"
[ "$(grep -c '^neighbour-' "$fake/runner-starts")" = 1 ] || fail "a headroom or prewarm step ran a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
cmp -s "$nprofile" "$fake/runner/work/steps/shape/neighbour-profile.json" || fail "the neighbour profile was not staged in the runner"
in_order "neighbour-start=$(kline 'neighbour-drive -dsn-file')" "driving=$(kline 'grep -qF neighbour-drive: driving')" \
  "pg-statements=$(kline 'pg-statements -step /work/steps/shape ')" "replay=$(kline 'run -source mix -allow-foreign -name shape ')" \
  "neighbour-stop=$(awk '/kill -TERM/ && /neighbour-shape/ { print NR; exit }' "$fake/kubectl.log")" \
  "job-files=$(awk '/job-files -step/ && /neighbour.json/ { print NR; exit }' "$fake/kubectl.log")"
at=$(grep -n '^replay-mix-shape ' "$fake/runner-starts" | cut -d: -f1)
local f r s
for k in "1.2 12 1.2" "1.5 15 1.5"; do
  read -r f r s <<<"$k"
  grep -qE "^replay-mix-headroom-$f .* -rate-multiple $r -session-multiple $s -duration 1m " "$fake/runner-starts" ||
    fail "no headroom step $f at -rate-multiple $r and -session-multiple $s for -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  in_order "before=$at" "headroom-$f=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)"
  at=$(grep -n "^replay-mix-headroom-$f " "$fake/runner-starts" | cut -d: -f1)
  grep -qF -- "/work/loadgen graph-walkable -pg-file \"\$f\" -wait -interval 5s -stall-log /work/steps/headroom-$f/prewarm-log-headroom-$f.txt -stall-after 30m $bound_flags -out /work/steps/headroom-$f/graphs-warm-headroom-$f.json" "$fake/graph-runs" ||
    fail "the headroom step $f did not wait for the graphs on its stall log with no -deadline: $(cat "$fake/graph-runs" 2>/dev/null)"
  in_order "graphs-warm=$(kline "-out /work/steps/headroom-$f/graphs-warm-headroom-$f.json")" "replay=$(kline "run -source mix -allow-foreign -name headroom-$f ")"
done
in_order "headroom=$at" "prewarm=$(grep -n '^replay-mix-prewarm-restart ' "$fake/runner-starts" | cut -d: -f1)"
# Each prewarm step: the tool's restart, or its stop and start, the ready poll, then loadgen
# graph-walkable for the rest of the step's window, whose exit 1 (the stop step's here) the arm's
# record keeps, and prewarm-report with -walkable; job-files ships the report, the arm's record and
# the graph wait's file. The second restart is prewarm-restart-2, and its record names each of its
# settings.
local x st
for k in "restart 0 -" "restart-2 0 DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3" "stop 1 DISPATCH_MEANING_PREWARM_SCOPE=rerank"; do
  read -r k x st <<<"$k"
  grep -qE "^replay-mix-prewarm-$k .* -duration 1m " "$fake/runner-starts" || fail "no prewarm step $k of -duration 1m: $(grep '^replay-mix-' "$fake/runner-starts")"
  grep -qE -- "-wait -stall-log /work/steps/prewarm-$k/prewarm-log-$k.txt -stall-after 30m -timeout [1-9][0-9]*s $bound_flags -out /work/steps/prewarm-$k/graphs-warm-$k.json" "$fake/graph-runs" ||
    fail "the prewarm step $k did not wait for the graphs for the rest of its window: $(cat "$fake/graph-runs" 2>/dev/null)"
  grep -qxE "/work/loadgen prewarm-report -step /work/steps/prewarm-$k -name $k -restart-at [0-9T:.-]+Z -accepting-at [0-9T:.-]+Z -ready-at [0-9T:.-]+Z -walkable /work/steps/prewarm-$k/graphs-warm-$k.json -out /work/steps/prewarm-$k/prewarm-$k.json" "$fake/prewarm-runs" ||
    fail "no prewarm-report of step $k with -accepting-at and -walkable: $(grep prewarm-report "$fake/prewarm-runs")"
  grep -qxE "prewarm-$k [^ ]+ prewarm-$k.json prewarm-arm-$k.json graphs-warm-$k.json prewarm-log-$k.txt prewarm-rate-$k.json" "$fake/job-files-runs" ||
    fail "job-files did not ship prewarm-$k.json, its arm's record and graphs-warm-$k.json: $(cat "$fake/job-files-runs")"
  jq -e --arg k "$k" --argjson x "$x" --arg st "$st" '.step == $k and .kind == ($k | sub("-[0-9]+$"; ""))
    and .settings == (if $st == "-" then {} else $st | split(",") | map(split("=") | {(.[0]): .[1]}) | add end)
    and .ready_source == "first accepted connection" and (.requested_at | test("^[0-9]{4}-")) and .restart_at == .requested_at
    and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5 and .restart_to_accepting_s < 60
    and (.returned_at | test("^[0-9]{4}-")) and (.ready_at | test("^[0-9]{4}-")) and .graphs_walkable_wait_s > 0 and .graphs_walkable_exit == $x' \
    "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" >/dev/null ||
    fail "prewarm-arm-$k.json does not record the step, its kind and settings, the request, the tool's return, the ready time and the graph wait: $(cat "$fake/runner/work/steps/prewarm-$k/prewarm-arm-$k.json" 2>/dev/null)"
done
in_order "stop=$(awk -v i="$inst" '$2 == "stop" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "start=$(awk -v i="$inst" '$2 == "start" && $3 == i { print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(kline '# prewarm-ready' last)" "graphs-warm=$(kline '-out /work/steps/prewarm-stop/graphs-warm-stop.json')" \
  "report=$(kline 'prewarm-report -step /work/steps/prewarm-stop ')"
# Both settings of prewarm-restart-2 on Dispatch in one set before it starts again, Dispatch started
# with them (a roll keeps them over the run's --dispatch-env), then the tool's restart, the ready
# poll and the graph wait; the stop step, a stop and start with a setting of its own, sets the run's
# value of the one back, unsets the other, which the run gives none of, and sets its own, all in one
# set env before Dispatch starts again.
local set_at
set_at=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=off DISPATCH_MEANING_PREWARM_SESSIONS=3' || true)
[ -n "$set_at" ] ||
  fail "prewarm-restart-2 did not set both its settings in one set env on Dispatch: $(grep -F 'set env deployment/dispatch' "$fake/kubectl.log")"
in_order "setting=$set_at" \
  "roll=$(awk -v a="$set_at" 'NR > a && index($0, "scale deployment dispatch --replicas 1") { print NR; exit }' "$fake/kubectl.log")" \
  "restart=$(awk -v i="$inst" '$2 == "restart" && $3 == i { if (++n == 2) print $1 }' "$fake/scratch-sql-calls")" \
  "ready=$(awk -v a="$set_at" 'NR > a && index($0, "# prewarm-ready") { print NR; exit }' "$fake/kubectl.log")" \
  "graphs-warm=$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')" \
  "restore=$(awk '/set env deployment\/dispatch DISPATCH_MEANING_VECTOR_ARMS=on DISPATCH_MEANING_PREWARM_SESSIONS- DISPATCH_MEANING_PREWARM_SCOPE=rerank$/ { n = NR } END { print n }' "$fake/kubectl.log")" \
  "stop-replay=$(kline 'run -source mix -allow-foreign -name prewarm-stop ')"
! awk -v a="$set_at" -v b="$(kline '-out /work/steps/prewarm-restart-2/graphs-warm-restart-2.json')" \
  'NR > a && NR < b && (index($0, "DISPATCH_MEANING_VECTOR_ARMS=on") || index($0, "DISPATCH_MEANING_PREWARM_SESSIONS-")) { found = 1 } END { exit !found }' "$fake/kubectl.log" ||
  fail "a roll of the prewarm-restart-2 step set the run's DISPATCH_MEANING_VECTOR_ARMS=on over the step's setting or unset its DISPATCH_MEANING_PREWARM_SESSIONS"
jq -e 'length == 6 and all(.[]; (.requested_at | test("^[0-9]{4}-")) and (.returned_at | test("^[0-9]{4}-")) and .exit == 0)
  and map(.verb) == ["clone", "set", "restart", "restart", "stop", "start"]' "$fake/runner/work/steps/shape/verbs.json" >/dev/null ||
  fail "verbs.json does not time each verb of the run: $(cat "$fake/runner/work/steps/shape/verbs.json" 2>/dev/null)"
grep -qE "^shape [^ ]+ verbs.json shape.json run.json related-checks.json$" "$fake/job-files-runs" ||
  fail "job-files did not ship verbs.json, shape.json, run.json and related-checks.json: $(cat "$fake/job-files-runs")"
# With the clone still there, every column of the related checks created in the measured window
# (the step's meta.json, 10:00:00 to 10:01:00, its end excluded): none of its warm-up's, of its end's
# or of a later step's.
jq -e '.columns == ["id", "created_at", "project_key", "outcome", "cross_project_ms", "cross_project_dropped", "cross_project_drop_reason"]
  and [.rows[][0]] == ["5f0c-in-1", "5f0c-in-2"] and .rows[0] == ["5f0c-in-1", "2026-10-28T10:00:00+00:00", "LGA", "none", null, true, "slot_wait"]' \
  "$fake/runner/work/steps/shape/related-checks.json" >/dev/null ||
  fail "related-checks.json does not hold every column of the related checks created in the measured window, and those alone: $(cat "$fake/runner/work/steps/shape/related-checks.json" 2>/dev/null)"
in_order "related-checks=$(kline 'from related_checks r where')" "job-files=$(awk '/job-files -step/ && /related-checks.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg c "$prep" '.dump_snapshot == $snap and .copy == $c and .wave == 1 and .kind == "first"
  and (.replay_start | test("^[0-9]{4}-"))' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "run.json does not record the dump's snapshot, the copy, the wave, the kind and the measured replay's start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
jq -e --slurpfile c "$reuse" '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3", "stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank"] and .search_request_line_p95_s == 0.8 and .prewarm_skipped == false and .void_step == null
  and ([.prewarm_steps[] | {step, kind, settings}] == [{step: "prewarm-restart", kind: "restart", settings: {}},
    {step: "prewarm-restart-2", kind: "restart", settings: {DISPATCH_MEANING_VECTOR_ARMS: "off", DISPATCH_MEANING_PREWARM_SESSIONS: "3"}},
    {step: "prewarm-stop", kind: "stop", settings: {DISPATCH_MEANING_PREWARM_SCOPE: "rerank"}}])
  and .hub_claim.basis == "every_byte_sent" and .hub_claim.claim_gi >= 20 and .hub_claim.write_bytes_per_second == 1351454 and .hub_claim.rate_multiple == 10
  and .hub_claim.warmup_seconds == 1800 and .hub_claim.window_seconds > 120 and .hub_claim.past_60_size_seconds == null and .hub_claim.bytes > 0
  and .pause == null and .track_io_flag == {read: "on", set: false, after: "on"}
  and all(.prewarm_steps[]; (.restart_at | test("^[0-9]{4}-")) and (.accepting_at | test("^[0-9]{4}-")) and .restart_to_accepting_s > 5)
  and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on", DISPATCH_ARMS_NOTE: "a=b"}
  and .graph_bound == ["ask_part>10000", "comment_block>10000", "document_block>10000", "issue>=5100", "message_block>10000"] and (has("graph_start_bound") | not)
  and .neighbour_conns == 64 and .settings.track_io_timing == "on" and (.settings.show_all_sha256 | test("^[0-9a-f]{64}$"))
  and .warmup == {data_cache: false, end_file: null, min_s: 1800, max_s: 1800, replay: null}
  and ([.steps[].step] == ["graphs-warm-shape", "graphs-warm-headroom-1.2", "graphs-warm-headroom-1.5"])
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .late == false and .prewarm_rate_exit == {shape: 0, "headroom-1.2": 0, "headroom-1.5": 0, "prewarm-restart": 0, "prewarm-restart-2": 0, "prewarm-stop": 0}
  and .copy_build_started_at == $c[0].source.build_started_at and .copy_ready_at == $c[0].ready_at and .start_by == null and .run_started_at == null' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the --dispatch-env, each --graph-bound, the neighbour connections, the settings, the warm-up, each graph wait's times, no void or late step, the search p95, that the prewarm steps ran, each prewarm-rate exit, the copy's build start and ready time as its copy.json gives them and, with no --start-by and the replay having written no warm-up, no start-by and no start: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
# The judge times the run from this copy.json's ready_at (run.ready_to_start_hours), so no step may
# change it.
cmp -s "$reuse" "$fake/runner/work/copy/copy.json" ||
  fail "the run changed its copy's copy.json: $(cat "$fake/runner/work/copy/copy.json" 2>/dev/null), given $(cat "$reuse")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$fake/prewarm-runs" "$fake/graph-runs" "$fake/runner-starts" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"
# Each step writes its name into the runner's /work/steps/current as it starts, which the campaign
# reads before it touches a step's yield file; and run.json goes to the Job's log as
# run-measured.json right after the measured step's files, as their last.
[ "$(paste -sd' ' "$fake/steps-current" 2>/dev/null)" = "shape headroom-1.2 headroom-1.5 prewarm-restart prewarm-restart-2 prewarm-stop" ] ||
  fail "the steps did not each write their name into the runner's /work/steps/current as they started: $(cat "$fake/steps-current" 2>/dev/null)"
local batch
batch=$(grep -n '^shape [^ ]* judge-input\.json ' "$fake/job-files-runs" | cut -d: -f1)
[ -n "$batch" ] && sed -n "$((batch + 1))p" "$fake/job-files-runs" | grep -qxE 'shape [^ ]+ run-measured\.json' &&
  cmp -s "$fake/runner/work/steps/shape/run-measured.json" "$fake/runner/work/steps/shape/run.json" ||
  fail "run.json did not go to the Job's log as run-measured.json right after the measured step's files: $(cat "$fake/job-files-runs")"

local span start duration minutes seconds
for span in "59 1m 1 1980" "0 1h 60 5520"; do
  read -r start duration minutes seconds <<<"$span"
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-neighbour-$start
  flags=()
  [ "$start" = 0 ] || flags=(--neighbour-start-minute "$start")
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#2m/$duration}" --neighbour-profile "$nprofile" \
    "${flags[@]}"
  ((RC == 0)) || fail "shape with neighbour start $start and duration $duration exited $RC: $(cat "$tmp/out")"
  grep -qE "^neighbour-shape .* -start-minute $start -minutes $minutes -warmup 1800s -duration ${seconds}s -conns 64 " "$fake/runner-starts" ||
    fail "shape did not select neighbour start $start and $minutes minutes: $(grep '^neighbour-' "$fake/runner-starts")"
done

# The step past 60 minutes (--prewarm-past-60), here the first, a restart, before a stop step: the
# hub's claims sized for its --prewarm-past-60-size; its loadgen run's window up to the instance's
# life (--delete-after, 6 hours off, less 30 minutes and the warm-up), not to the 3m size, ended at
# the runner's window-end file. The campaign touches its yield file as the step starts here, its
# graph wait still running, so the step ends there: the wait stopped, window-end touched,
# prewarm-end-restart.json (yield, the bytes read and left of --prewarm-scope-bytes and the projected
# end) shipped with its files, prewarm-report given the step's prewarm-rate file, and shape.json
# naming how it ended; the stop step after it does not run, recorded skipped with why.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-past-60
local p60=(--prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --prewarm-past-60 restart --prewarm-past-60-size 3m
  --prewarm-scope-bytes 10000000000 --drop-neighbours) p60_start
FAKE_GRAPH_HOLD=prewarm-restart FAKE_YIELD_AT_CURRENT=prewarm-restart run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" "${p60[@]}"
((RC == 0)) || fail "shape with a step past 60 minutes exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(paste -sd' ' "$fake/steps-current")" = "shape prewarm-restart" ] ||
  fail "a step ran after the step past 60 minutes ended at its yield, or a step did not write /work/steps/current: $(cat "$fake/steps-current")"
grep -qF "each hub claim is" "$tmp/out" && grep -qF "its window of 1800 + 3960 s" "$tmp/out" ||
  fail "the hub's claims are not sized for the step past 60 minutes' --prewarm-past-60-size (2 min, 2 prewarm steps of 30 min and 1 min, 2 min more): $(grep -F 'each hub claim is' "$tmp/out")"
p60_start=$(grep '^replay-mix-prewarm-restart ' "$fake/runner-starts")
[[ $p60_start =~ \ -duration\ ([0-9]+)s\ -window-end-file\ /work/steps/prewarm-restart/window-end\ -warmup\ 30m\  ]] &&
  ((BASH_REMATCH[1] > 17000 && BASH_REMATCH[1] <= 18000)) ||
  fail "the step past 60 minutes' loadgen run does not run its window up to the instance's life (6 h less 30 min and the 30-min warm-up), ended at its window-end file: $p60_start"
! grep -q '^replay-mix-prewarm-stop ' "$fake/runner-starts" || fail "the stop step ran after the step past 60 minutes ended at its yield: $(grep '^replay-mix-prewarm-' "$fake/runner-starts")"
grep -qF -- "-wait -stall-log /work/steps/prewarm-restart/prewarm-log-restart.txt -stall-after 30m $bound_flags -out /work/steps/prewarm-restart/graphs-warm-restart.json" "$fake/runner-starts" &&
  grep -qx 'graphs-warm-prewarm-restart' "$fake/runner-stops" ||
  fail "the step past 60 minutes did not run its graph wait as a runner job bound by its stall alone, stopped at the step's end: $(grep -A3 '^graphs-warm-' "$fake/runner-starts")"
[ -e "$fake/runner/work/steps/prewarm-restart/window-end" ] && jq -e '.window.ended_by == "file"' "$run_dir/steps/prewarm-restart/summary.json" >/dev/null ||
  fail "the step past 60 minutes' window did not end at its window-end file: $(jq -c .window "$run_dir/steps/prewarm-restart/summary.json" 2>/dev/null)"
jq -e '.ended == "yield" and .bytes_read == 4000000000 and .bytes_left == 6000000000 and .projected_end == ((.at | fromdateiso8601) + 3000 | todateiso8601)' \
  "$fake/runner/work/steps/prewarm-restart/prewarm-end-restart.json" >/dev/null && jq -e '.graphs_walkable_exit == 1' "$fake/runner/work/steps/prewarm-restart/prewarm-arm-restart.json" >/dev/null ||
  fail "prewarm-end-restart.json does not record the yield, the bytes read and left of the scope and the projected end: $(cat "$fake/runner/work/steps/prewarm-restart/prewarm-end-restart.json" 2>/dev/null)"
grep -qxE '/work/loadgen prewarm-report -step /work/steps/prewarm-restart -name restart .* -walkable /work/steps/prewarm-restart/graphs-warm-restart.json -prewarm-rate /work/steps/prewarm-restart/prewarm-rate-restart.json -out /work/steps/prewarm-restart/prewarm-restart.json' "$fake/prewarm-runs" ||
  fail "prewarm-report of the step past 60 minutes was not given its prewarm-rate file: $(grep prewarm-report "$fake/prewarm-runs")"
grep -qxE 'prewarm-restart [^ ]+ prewarm-restart\.json prewarm-arm-restart\.json graphs-warm-restart\.json prewarm-log-restart\.txt prewarm-rate-restart\.json prewarm-end-restart\.json' "$fake/job-files-runs" ||
  fail "job-files did not ship prewarm-end-restart.json with the step's files: $(cat "$fake/job-files-runs")"
jq -e '[.prewarm_steps[].step] == ["prewarm-restart", "prewarm-stop"] and .prewarm_steps[0].past_60.ended == "yield" and (.prewarm_steps[0] | has("skipped") | not)
  and .prewarm_steps[1].skipped == true and (.prewarm_steps[1].skip_reason | test("ended at its yield file")) and (.prewarm_steps[1] | has("past_60") | not)' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not name how the step past 60 minutes ended and the stop step skipped with why: $(jq -c .prewarm_steps "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
[ ! -e "$run_dir/hub-store-cut-step.txt" ] && [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone restart delete" ] ||
  fail "the run with a step past 60 minutes left the store watch cutting a step that had ended, or did not end with its restart and the clone's delete: $(scratch_verbs)"

# A prewarm step that is not the step past 60 minutes, here the restart before a stop step and no
# step past 60 minutes: its loadgen run ends its window at its window-end file, and the campaign
# touches its yield file as the step starts, before its restart, so the step ends there: no restart
# and no prewarm report, window-end touched, shape.json naming when it saw the yield; the stop step
# after it does not run, recorded skipped with why. The tool's clone answers the clone's
# track_io_timing flag off, so the tool's set turns it on before up, and shape.json records it. Each
# hub claim is --hub-claim-bytes in whole GiB, not every byte sent. The run pauses after its
# measured step, once run-measured.json is in the Job's log, for its --pause-max of 30 s, no resume
# coming, and goes on.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-yield
LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_SCRATCH_TRACK_IO=off FAKE_YIELD_AT_CURRENT=prewarm-restart run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" \
  --prewarm restart,stop --prewarm-duration 1m --prewarm-at 30s --drop-neighbours --hub-claim-bytes 5000000000 --pause-after-measured --pause-max 30s
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 900
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 8100" ] ||
  fail "a shape run in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
((RC == 0)) || fail "shape whose prewarm step yielded exited $RC: $(cat "$tmp/out")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(paste -sd' ' "$fake/steps-current")" = "shape prewarm-restart" ] && ! grep -q '^replay-mix-prewarm-stop ' "$fake/runner-starts" ||
  fail "a step ran after the prewarm step restart ended at its yield: $(cat "$fake/steps-current")"
grep -qE '^replay-mix-prewarm-restart .* -duration 1m -window-end-file /work/steps/prewarm-restart/window-end -warmup 30m ' "$fake/runner-starts" &&
  [ -e "$fake/runner/work/steps/prewarm-restart/window-end" ] && jq -e '.window.ended_by == "file"' "$run_dir/steps/prewarm-restart/summary.json" >/dev/null ||
  fail "the yielded prewarm step's window did not end at its window-end file: $(grep '^replay-mix-prewarm-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] && [ "$(scratch_verbs | sed -n 2p)" = "set $inst --flag track_io_timing=on" ] &&
  ! grep -q 'prewarm-report' "$fake/prewarm-runs" ||
  fail "the run did not set the clone's track_io_timing flag on alone, or the prewarm step that yielded before its restart restarted the instance or ran prewarm-report: $(scratch_verbs)"
jq -e '[.prewarm_steps[].step] == ["prewarm-restart", "prewarm-stop"] and (.prewarm_steps[0].yield_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T"))
  and (.prewarm_steps[0] | has("restart_at") or has("skipped") | not)
  and .prewarm_steps[1].skipped == true and (.prewarm_steps[1].skip_reason | test("prewarm-restart ended at its yield file"))
  and .track_io_flag == {read: "off", set: true, after: "on"}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null && jq -e '.databaseFlags.track_io_timing == "on"' "$fake/runner/work/steps/shape/instance.json" >/dev/null ||
  fail "shape.json does not name the prewarm step's yield, the stop step skipped with why and the clone's flag set on: $(jq -c '{prewarm_steps, track_io_flag}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
jq -e '.hub_claim_gi == 5 and .hub_claim_bytes == 5000000000' "$run_dir/state.json" >/dev/null && grep -qF "each hub claim is 5Gi, --hub-claim-bytes 5000000000" "$tmp/out" &&
  [ "$(grep -c '^ *storage: 5Gi$' "$fake/applied.yaml")" = 1 ] &&
  jq -e '.hub_claim == {basis: "hub_claim_bytes", bytes: 5000000000, claim_gi: 5}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "the hub's claims are not --hub-claim-bytes 5000000000 in whole GiB, 5Gi, in state.json, the hub's render and shape.json: $(jq -c '{hub_claim_gi, hub_claim_bytes}' "$run_dir/state.json"), $(grep -n 'storage:' "$fake/applied.yaml")"
jq -e '.pause.ended_by == "max" and .pause.max_s == 30 and (.pause.start | test("^[0-9]{4}-")) and (.pause.end | test("^[0-9]{4}-"))' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  [[ $(cat "$run_dir/paused" 2>/dev/null) =~ ^shape\ [0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:]{8}Z$ ]] && [ ! -e "$fake/runner/work/steps/paused" ] ||
  fail "the pause after the measured step did not write paused, wait its --pause-max and remove paused, or shape.json does not record it: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null), $(cat "$run_dir/paused" 2>/dev/null)"
in_order "measured=$(awk '/job-files -step/ && /run-measured.json/ { print NR; exit }' "$fake/kubectl.log")" "paused=$(kline ':/work/steps/paused')" \
  "resume=$(kline 'test -e /work/steps/resume')" "unpaused=$(kline 'rm -f -- /work/steps/paused')" "prewarm=$(kline 'run -source mix -allow-foreign -name prewarm-restart ')"
[ "$(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log")" = 4 ] ||
  fail "the pause of 30 s did not look for /work/steps/resume every 10 s: $(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log") looks"

# A measured step whose meaning graphs are not walkable before its prewarm log stalls (graph-walkable's
# exit 1) is void for a cold graph, not failed: no replay of it or of any later step, graphs-warm.json,
# the Dispatch pods' lines of the meaning-vector prewarm and instance.json shipped, then verbs.json
# and shape.json, down and the clone's delete, with exit 0.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-cold
FAKE_GRAPH_COLD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 0)) || fail "shape whose measured step's graphs stayed cold exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a void step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" && grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" ||
  fail "the void step did not ship graphs-warm.json, prewarm-log.txt and instance.json, then verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
jq -e '.replay_start == null and .kind == "first"' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a void run's run.json does not say it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
[ "$(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)" = 'dispatch-5d9c: time=2026-12-22T10:00:01Z level=INFO msg="dispatch: prewarming meaning vector partitions"
dispatch-5d9c: time=2026-12-22T10:00:03Z level=INFO msg="dispatch: meaning vector prewarm session read 3 partitions"' ] ||
  fail "prewarm-log.txt does not hold the Dispatch pod's lines holding 'meaning vector', each build's, alone: $(cat "$fake/runner/work/steps/shape/prewarm-log.txt" 2>/dev/null)"
jq -e '.void_step == "shape" and [.steps[].step] == ["graphs-warm-shape"] and .walkable_at == null' \
  <(jq -s '.[0] + .[1]' "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json") >/dev/null ||
  fail "shape.json does not name the void step, or graphs-warm.json holds a walkable time: $(cat "$fake/runner/work/steps/shape/shape.json" "$fake/runner/work/steps/shape/graphs-warm.json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the void run did not end with the clone's delete alone: $(scratch_verbs)"
! grep -qF 'from related_checks' "$fake/kubectl.log" || fail "the void run, which replayed no measured window, read related checks"
[ ! -f "$fake/lock.json" ] || fail "the void run did not run down"
grep -qF 'void for a cold graph' "$tmp/out" || fail "shape did not say its step is void for a cold graph: $(cat "$tmp/out")"

# A measured step whose graph wait reached the dump's snapshot plus 24 hours (graph-walkable's exit
# 3) is late, not void: no replay, the graph wait's and prewarm files shipped, shape.json's late
# record with the snapshot, the deadline and its sentence, a line naming it for the architect, exit
# 0, down and the clone's delete. Its prewarm-rate's exit 1, no pass ended, is recorded, not fatal.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-late
FAKE_PREWARM_RATE_NONE=1 FAKE_GRAPH_LATE=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}" --pause-after-measured --pause-max 1m
((RC == 0)) || fail "a late shape exited $RC, not 0: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a late step's replay, or a later step's, ran: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" ||
  fail "the late step did not ship graphs-warm.json, prewarm-log.txt, prewarm-rate.json and instance.json: $(cat "$fake/job-files-runs")"
jq -e --arg snap "$(jq -r .source.snapshot_time "$reuse")" --arg d "$deadline" '.late == true and .late_step == "shape" and .void_step == null
  and .late_note == "the shape'"'"'s own prewarm wait would have started the run after the dump turned 24 hours old: the run is late, and the campaign'"'"'s late-run rule decides whether its shape stops or the run moves to the next dump"
  and .late_times == {dump_snapshot: $snap, replay_start_deadline: $d}
  and .prewarm_rate_exit == {shape: 1}' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the late step, the snapshot and deadline, its sentence and prewarm-rate's exit 1: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'LATE: the step shape' "$tmp/out" && grep -qF 'Tell the architect' "$tmp/out" || fail "a late shape did not say to tell the architect: $(cat "$tmp/out")"
! grep -qF 'void for a cold graph' "$tmp/out" || fail "a late shape called its step void: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the late run did not end with the clone's delete alone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the late run did not run down"
grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" &&
  jq -e --arg c "$prep" '.replay_start == null and .copy == $c and .wave == 1' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a late run did not ship run.json saying it replayed nothing: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
jq -e '.pause.skipped == true and .pause.max_s == 60 and (.pause | has("start") or has("ended_by") | not)' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  ! grep -qF ':/work/steps/paused' "$fake/kubectl.log" && ! grep -qF 'test -e /work/steps/resume' "$fake/kubectl.log" ||
  fail "a late run, which has no measured step, paused after it (/work/steps/paused written or resume looked for), or shape.json's pause does not say it skipped: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"

# A stall log graph-walkable cannot read (its exit 4) stops the run, naming the file and the error:
# no replay, then down and the clone's delete (the trap).
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-stall-log
FAKE_GRAPH_STALL_BAD=shape run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}"
((RC == 1)) || fail "a shape whose stall log graph-walkable refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'loadgen graph-walkable refused its wait (exit 4)' "$tmp/out" && grep -qF 'stall log /work/steps/shape/prewarm-log.txt' "$tmp/out" &&
  grep -qF 'a pass end line without its partitions' "$tmp/out" ||
  fail "a refused stall log did not stop the run naming the file and graph-walkable's error: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" || fail "a replay ran after a refused stall log: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "the run stopped by its stall log did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "the run stopped by its stall log did not run down"
# A kind of the catalog no --graph-bound gives: graph-walkable refuses the wait (exit 4), naming the
# kind, and the run stops before its replay with down and the clone's delete.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-unbound-kind
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_unbound[@]}" "${bounds[@]:0:8}" --wave 1 --run-kind first --drop-neighbours
((RC == 1)) || fail "a shape whose bounds miss a kind exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'loadgen graph-walkable refused its wait (exit 4)' "$tmp/out" && grep -qF 'with no -bound: message_block' "$tmp/out" ||
  fail "a kind no --graph-bound gives did not stop the run naming graph-walkable's refusal: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg)-' "$fake/runner-starts" || fail "a replay ran after graph-walkable refused a kind: $(grep -E '^(replay-mix|pg)-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "the run stopped by an unbound kind did not run down and delete its clone: $(scratch_verbs)"
# A prepared copy's record that names no snapshot is refused before the tool's clone.
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]/#$reuse/$reuse_nosnap}" --drop-neighbours
{ ((RC != 0)) && grep -qF 'names no source.snapshot_time' "$tmp/out"; } || fail "shape took a --reuse-copy that names no snapshot: $(cat "$tmp/out")"

# An alone run whose replay stops the run: each neighbour database of the clone dropped after the
# reuse's guard and before the replay, no neighbour load, then down and the clone deleted (the
# trap); --keep-instance keeps it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-failed
FAKE_JUDGE_INPUT_FAIL=1 FAKE_NEIGHBOUR_DBS='loadtest_neighbour_broker loadtest_neighbour_daemons' \
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
((RC == 1)) || fail "shape whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
in_order "reuse=$(kline 'copy -check-complete')" "drop-broker=$(kline 'drop database "loadtest_neighbour_broker" with (force)')" \
  "drop-daemons=$(kline 'drop database "loadtest_neighbour_daemons" with (force)')" "replay=$(kline 'run -source mix')"
grep -qxF 'psql dispatch drop database "loadtest_neighbour_broker" with (force)' "$fake/pod-calls" || fail "the alone run did not drop the neighbour database on its clone: $(cat "$fake/pod-calls")"
! grep -q '^neighbour-' "$fake/runner-starts" || fail "an alone run started a neighbour load: $(grep '^neighbour-' "$fake/runner-starts")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] || fail "shape whose replay stopped did not delete its clone: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape whose replay stopped did not run down"
in_order "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
# A control-delay run whose replay stops the run, with --keep-instance: the delay on the search
# route set before the replay, and the clone kept, naming its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-kept
FAKE_JUDGE_INPUT_FAIL=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_core[@]}" --wave 1 --run-kind control-delay \
  --fault-delay 'GET /api/v1/search=2s' --drop-neighbours --keep-instance
((RC == 1)) || fail "shape --keep-instance whose replay stopped exited $RC, not 1: $(cat "$tmp/out")"
in_order "delay=$(kline 'DISPATCH_TEST_ROUTE_DELAY=GET /api/v1/search=2s')" "replay=$(kline 'run -source mix -allow-foreign -name shape ')"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = clone ] || fail "shape --keep-instance deleted its clone: $(scratch_verbs)"
grep -qF -- "delete $inst" "$tmp/out" || fail "shape --keep-instance does not name the kept clone's delete command: $(cat "$tmp/out")"

# A database whose track_io_timing is off stops the run before its replay, naming it; so does a
# track_io_timing flag the tool's set leaves off, before up; and a clone whose data cache is on though
# no --data-cache of the shape turned it on.
for k in track flag cache; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-$k
  if [ "$k" = track ]; then
    FAKE_TRACK_IO_TIMING=off run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want='database dispatch runs with track_io_timing off, not on'
  elif [ "$k" = flag ]; then
    FAKE_SCRATCH_TRACK_IO=stuck run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want="the tool answers $inst's track_io_timing flag off after its set of --flag track_io_timing=on, not on"
  else
    FAKE_SCRATCH_DATA_CACHE=1 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_base[@]}" --drop-neighbours
    want="has its data cache on (instance.json's dataCacheEnabled), which no --data-cache of the shape turned on"
  fi
  ((RC == 1)) && grep -qF -- "$want" "$tmp/out" || fail "shape on $k did not stop naming it: exit $RC: $(cat "$tmp/out")"
  ! grep -qE '^(replay-mix|pg)-' "$fake/runner-starts" || fail "shape on $k ran a replay: $(grep -E '^(replay-mix|pg)-' "$fake/runner-starts")"
  [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone $([ "$k" != flag ] || echo 'set ')delete" ] && [ ! -f "$fake/lock.json" ] ||
    fail "shape on $k did not run down and delete its clone: $(scratch_verbs)"
done

# A measured replay whose search p95 already misses its limit: the headroom steps run, the prewarm
# steps are skipped, and shape.json records the p95 and the skip. The second headroom step's graphs
# stay cold here, so that step is void: its graph wait's file and the pods' prewarm lines shipped,
# no replay of it, and the run ends with exit 0. Its shape turns the data cache on, so the measured
# replay's warm-up, and the neighbour load's, ends at the runner's /work/steps/shape/warmup-done
# once --warmup has passed, or at 2 hours; the campaign touched that file already here, and
# shape.json copies the replay's record of which ended it.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-skip
mkdir -p "$fake/runner/work/steps/shape" && : >"$fake/runner/work/steps/shape/warmup-done" && : >"$fake/runner/work/steps/resume"
FAKE_SEARCH_P95=1.6 FAKE_GRAPH_COLD=headroom-1.5 run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${shape_args[@]}" --data-cache --neighbour-conns 96 \
  --pause-after-measured --pause-max 1h
((RC == 0)) || fail "shape whose search p95 misses its limit exited $RC: $(cat "$tmp/out")"
grep -q '^replay-mix-headroom-1.2 ' "$fake/runner-starts" || fail "the headroom steps did not run after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-prewarm-' "$fake/runner-starts" || fail "the prewarm steps ran after a missed search p95: $(grep '^replay-mix-' "$fake/runner-starts")"
! grep -q '^replay-mix-headroom-1.5 ' "$fake/runner-starts" || fail "the void headroom step's replay ran: $(grep '^replay-mix-' "$fake/runner-starts")"
grep -qxE "headroom-1.5 [^ ]+ graphs-warm-headroom-1.5.json prewarm-log-headroom-1.5.txt prewarm-rate-headroom-1.5.json" "$fake/job-files-runs" ||
  fail "the void headroom step did not ship its graph wait's file and its prewarm files under its id: $(cat "$fake/job-files-runs")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set delete" ] || fail "shape restarted the instance with its prewarm steps skipped: $(scratch_verbs)"
grep -qE '^replay-mix-shape .* -duration 2m -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done ' "$fake/runner-starts" &&
  grep -qE '^neighbour-shape .* -start-minute 0 -minutes 2 -warmup 7200s -warmup-min 1800s -warmup-end-file /work/steps/shape/warmup-done -duration 7440s -conns 96 ' "$fake/runner-starts" ||
  fail "the measured replay and the neighbour load do not warm up for at least --warmup and at most 2 hours, ending at the runner's warmup-done: $(grep -E '^(replay-mix|neighbour)-shape ' "$fake/runner-starts")"
grep -qE '^replay-mix-headroom-1.2 .* -warmup 30m ' "$fake/runner-starts" && [ "$(grep -c -- '-warmup-end-file' "$fake/runner-starts")" = 2 ] ||
  fail "a headroom step's warm-up ends at the cache's file: $(grep -- '-warmup' "$fake/runner-starts")"
grep -qF '/work/steps/shape/warmup-done' "$tmp/out" && grep -qF "$runner_pod" "$tmp/out" ||
  fail "shape did not name the runner pod and the file that ends the cache's warm-up: $(cat "$tmp/out")"
jq -e '.prewarm == ["restart", "restart:DISPATCH_MEANING_VECTOR_ARMS=off,DISPATCH_MEANING_PREWARM_SESSIONS=3", "stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank"] and .search_request_line_p95_s == 1.6 and .prewarm_skipped == true and .void_step == "headroom-1.5"
  and .neighbour_conns == 96
  and .warmup == {data_cache: true, end_file: "/work/steps/shape/warmup-done", min_s: 1800, max_s: 7200,
    replay: {start: "2026-12-22T10:00:00Z", end: "2026-12-22T10:41:00Z", ended_by: "file", min_s: 1800, max_s: 7200}}' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the p95, the skip, the void headroom step, the neighbour connections and the cache's warm-up: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF 'are skipped' "$tmp/out" || fail "shape did not say its prewarm steps are skipped: $(cat "$tmp/out")"
# The campaign touched /work/steps/resume already, so the pause after the measured step ends at its
# first look.
jq -e '.pause.ended_by == "resume" and .pause.max_s == 3600' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  [ "$(grep -c 'test -e /work/steps/resume' "$fake/kubectl.log")" = 1 ] ||
  fail "the pause did not end at the resume file at its first look: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
pass "shape sets each --dispatch-env on Dispatch before it serves, clones the prepared instance, sets its shape, brings the copy up on it, starts the prepared copy, reads the database's settings, waits before the measured and each headroom step's window until loadgen graph-walkable finds the meaning graphs walkable (with the Dispatch pods' prewarm lines, each build's, streaming into the step's prewarm-log.txt as its -stall-log during the wait, -stall-after 30m, for the measured step alone -deadline the dump's snapshot plus 24 hours, and each --graph-bound, quoted), replays at its warm-up of 30 minutes or more with the hot set and pg-statements -meaning-graphs at each --graph-bound beside the neighbour load on --neighbour-conns connections (a shared run) or after dropping the clone's neighbour databases (an alone run), runs each headroom step at its factor of both multiples, then each prewarm step (restart, stop) with its restart or stop and start, ready poll, graph wait on its streamed stall log for the rest of its window (an exit 1 recorded) and prewarm-report -walkable, each step writing its name into the runner's /work/steps/current as it starts, ships instance.json, run.json as run-measured.json right after the measured step's files, each later step's judge files and own files (fleet.json, images.json, layout.json, stand-ins.json, hub-store.json, the background counts, meaning-graphs.json) under its id, the related checks created in the measured window alone with every column before the clone's delete, verbs.json, shape.json and each step's records, runs down and deletes the clone, also after a replay that stopped the run, unless --keep-instance (a control-delay run with its search delay here); a step past 60 minutes (--prewarm-past-60, here the first restart) runs its window up to the instance's life with the hub's claims sized for --prewarm-past-60-size, ends at its yield file with its graph wait stopped and its window-end file touched, ships prewarm-end-<id>.json, its prewarm-report given its prewarm-rate file, and the stop step after it does not run, recorded skipped with why; a step whose graphs stay cold (exit 1) is void: its files and the pods' prewarm lines shipped, no later replay, no related checks read, exit 0; a measured step whose wait reached the deadline (exit 3) is late, not void: shape.json's late record and sentence, a line for the architect, no later replay, exit 0; graph-walkable's refusal of its stall log or of a kind no --graph-bound gives (exit 4) stops the run, naming it, as do track_io_timing off and a data cache no --data-cache turned on; on a shape with the data cache the measured replay and its neighbour load warm up until the runner's warmup-done, once --warmup has passed, or for 2 hours, a line naming the runner pod and the file, and shape.json copies the replay's record of it; a measured search p95 above 1 s skips the prewarm steps and records it; it refuses a warm-up under 30 minutes, no --graph-bound or one of another form, --headroom and --prewarm on a second or control-delay run, a control-delay run with no --fault-delay, --neighbour-conns of 0 or on an alone run, --prewarm cold, --prewarm-relations, a malformed or repeated --dispatch-env, --graph-start-bound, --variant-sql, a malformed --headroom, both or neither of --neighbour-profile and --drop-neighbours, and a --prewarm-past-60 that names no step, lacks its size or scope bytes, has a size under --prewarm-duration or comes with --webhook-rates, and its flags without it"
pass "shape's stop step may carry server settings (stop:NAME=VALUE), set with the earlier steps' restored before Dispatch starts again; a prewarm step that is not past 60 minutes ends its window at its window-end file and ends at its yield file before its restart, firing none, and the steps after it are skipped with why; the clone's track_io_timing flag the tool answers off is set on through the tool before up, a flag the set leaves off stops the run, and shape.json records the flag; --hub-claim-bytes makes each hub claim its bytes in whole GiB in state.json, the hub's render and shape.json, and without it shape.json records every byte sent as the claims' basis; --pause-after-measured writes paused once run-measured.json is shipped, waits for resume or --pause-max, removes paused and records the pause; and the pause flags and a --hub-claim-bytes that is no whole number above 0 are refused"
}

part_shape_base_build() {
# ---- shape --base-build: the base's control run on a build of main, which has no meaning graphs ----

local part=base1 inst prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/base-copy.json da bad flags
inst=$(scratch_full "$part")
da=$(delete_after 6)
jq -n '{schema: 1, copy_id: "copy-20261219T030000Z", finished_at: "2026-12-20T05:00:00Z"}' >"$reuse"
local base_args=(--prepared "$prep" --instance-part "$part" --delete-after "$da" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}" --drop-neighbours
  --base-build --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on --wave 2 --run-kind control)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-base FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# The graph waits' flags are refused on a run that has none, and the headroom and prewarm steps on a
# control run, before the tool's clone.
for bad in "--graph-bound issue>=5100|--graph-bound belongs to the graph waits, and --base-build runs none" \
  "--prewarm-log-pattern meaning|--prewarm-log-pattern belongs to the graph waits, and --base-build runs none" \
  "--graph-start-bound 6h|shape takes no --graph-start-bound" "--headroom 1.2 --headroom-duration 1m|--run-kind control takes no --headroom" \
  "--prewarm restart --prewarm-duration 1m --prewarm-at 30s|--run-kind control takes no --prewarm"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape --base-build took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]/#control/first}"
{ ((RC != 0)) && grep -qF -- "--base-build runs the control, so its --run-kind is control, not 'first'" "$tmp/out"; } ||
  fail "shape --base-build took --run-kind first: $(cat "$tmp/out")"
no_create || fail "a refused shape --base-build created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape --base-build ran the tool: $(cat "$fake/scratch-sql-calls")"

run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${base_args[@]}"
((RC == 0)) || fail "shape --base-build exited $RC: $(cat "$tmp/out")"
# The measured replay alone runs, with no graph wait before or in it.
[ "$(grep -c '^replay-mix-' "$fake/runner-starts")" = 1 ] && grep -qE '^replay-mix-shape .* -warmup 30m ' "$fake/runner-starts" ||
  fail "shape --base-build did not run the measured replay alone at its warm-up: $(grep '^replay-mix-' "$fake/runner-starts")"
[ ! -s "$fake/graph-runs" ] || fail "shape --base-build ran loadgen graph-walkable: $(cat "$fake/graph-runs")"
# No meaning graphs read at the window's edges; judge-input as the base's build.
[ "$(grep -c '^pg-' "$fake/runner-starts")" = 1 ] && ! grep '^pg-' "$fake/runner-starts" | grep -qE -- ' -(meaning-graphs|bound) ' ||
  fail "shape --base-build ran pg-statements with -meaning-graphs: $(grep '^pg-' "$fake/runner-starts")"
[ "$(grep -c -- ' -base-build' "$fake/judge-input-runs")" = 1 ] || fail "judge-input did not take -base-build: $(cat "$fake/judge-input-runs")"
# The record says it, --dispatch-env still taken.
jq -e '.base_build == true and .base_build_note == "the base'"'"'s build has no meaning-vector reach, prewarm or degraded mark"
  and .steps == [] and .void_step == null and .graph_bound == null and .dispatch_env == {DISPATCH_MEANING_VECTOR_ARMS: "on"}
  and .warmup.data_cache == false and .warmup.min_s == 1800' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the base's build and its sentence: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
jq -e --arg c "$prep" '.kind == "control" and .wave == 2 and .copy == $c and .dump_snapshot == null and (.replay_start | test("^[0-9]{4}-"))' \
  "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "the control run's run.json does not record its kind, wave, copy and replay start: $(cat "$fake/runner/work/steps/shape/run.json" 2>/dev/null)"
in_order "dispatch-env=$(kline 'set env deployment/dispatch DISPATCH_MEANING_VECTOR_ARMS=on')" "serves=$(kline 'scale deployment dispatch --replicas 1')"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] || fail "shape --base-build's tool calls are not the clone and the delete: $(scratch_verbs)"
[ ! -f "$fake/lock.json" ] || fail "shape --base-build did not run down"
pass "shape --base-build, the base's control run: its measured replay runs with no loadgen graph-walkable before or in it, pg-statements without -meaning-graphs and judge-input -base-build; shape.json records base_build true with its sentence; --dispatch-env is still set before Dispatch serves; --graph-bound and --prewarm-log-pattern are refused with it, --headroom and --prewarm with its control run, and --graph-start-bound by every shape"
}

part_shape_start_by() {
# ---- shape --start-by: a run starts within 24 hours of the ready time its copy.json gives ---------

local part=start1 inst prep=${cloudsql_prefix}prep1-a1b2c3 reuse=$tmp/start-by-copy.json unready=$tmp/start-by-copy-unready.json bad flags
inst=$(scratch_full "$part")
# reuse_at BUILT READY: the prepared copy's copy.json, as prepare writes it: its dump's snapshot 8
# hours ago, its build's start BUILT (the restore's start) and its ready time READY.
reuse_at() {
  jq -n --arg s "$(date -u -d '-8 hour' +%Y-%m-%dT%H:%M:%SZ)" --arg b "$1" --arg r "$2" '{schema: 1, copy_id: "copy-20261219T030000Z",
    finished_at: "2026-12-20T05:00:00Z", source: {kind: "dump", snapshot_time: $s, build_started_at: $b}, ready_at: $r}' >"$reuse"
}
local start_args=(--prepared "$prep" --instance-part "$part" --reuse-copy "$reuse" --prod-address "$cloudsql_prod_addr" "${tool_args[@]}"
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --warmup 30m "${embed_args[@]}"
  --graph-bound 'ask_part>10000' --graph-bound 'comment_block>10000' --graph-bound 'document_block>10000' --graph-bound 'issue>=5100'
  --graph-bound 'message_block>10000' --wave 1 --run-kind first --drop-neighbours)
# The copy built 6 hours ago and ready 4 hours ago, so --start-by, 20 hours on, is not the dump's
# snapshot plus 24 hours, 16 hours on.
local built ready by da
built=$(date -u -d '-6 hour' +%Y-%m-%dT%H:%M:%SZ) ready=$(date -u -d '-4 hour' +%Y-%m-%dT%H:%M:%S.250Z) by=$(date -u -d '+20 hour' +%Y-%m-%dT%H:%M:%SZ)
reuse_at "$built" "$ready"
jq 'del(.ready_at)' "$reuse" >"$unready"
da=$(delete_after 6)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# The copy's times are its copy.json's alone, so a run names none of its own.
for bad in "--start-by 2026-12-22T10:00:00+01:00|--start-by '2026-12-22T10:00:00+01:00' is not" \
  "--start-by $built|--start-by $built is before the copy's ready time $ready" \
  "--start-by $by --copy-ready-at $by|shape takes no --copy-ready-at" "--start-by $by --copy-build-start $built|shape takes no --copy-build-start"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "shape took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]/#$reuse/$unready}" --delete-after "$da" --start-by "$by"
{ ((RC != 0)) && grep -qF -- "--reuse-copy '$unready' names no ready_at" "$tmp/out"; } || fail "shape took --start-by on a copy.json that names no ready time: $(cat "$tmp/out")"
no_create || fail "a refused shape created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused shape ran the tool: $(cat "$fake/scratch-sql-calls")"

# --data-cache: the fake writes summary.json's warm-up start only with the data cache on.
run_cluster shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$da" --data-cache --start-by "$by"
((RC == 0)) || fail "shape on time for its --start-by exited $RC: $(cat "$tmp/out")"
jq -e --arg b "$built" --arg r "$ready" --arg s "$by" '.copy_build_started_at == $b and .copy_ready_at == $r and .copy_source_kind == "dump" and .start_by == $s
  and .run_started_at == "2026-12-22T10:00:00Z" and .late == false' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json does not record the copy's build start, ready time and source's kind as its copy.json gives them, --start-by and the replay's warm-up start: $(jq -c '{copy_build_started_at, copy_ready_at, copy_source_kind, start_by, run_started_at, late}' "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qF -- " -deadline $by " "$fake/graph-runs" && grep -q '^replay-mix-shape ' "$fake/runner-starts" ||
  fail "the measured graph wait is not bound at --start-by $by, or the replay did not run: $(cat "$fake/graph-runs" 2>/dev/null)"

local fda fbuilt fready fby
fda=$(date -u -d "@$((clock_start + 6 * 3600))" +%Y-%m-%dT%H:%M:%SZ)
fbuilt=$(date -u -d "@$((clock_start - 7200))" +%Y-%m-%dT%H:%M:%SZ) fready=$(date -u -d "@$((clock_start - 3600))" +%Y-%m-%dT%H:%M:%S.250Z)
fby=$(date -u -d "@$((clock_start - 1))" +%Y-%m-%dT%H:%M:%SZ)
reuse_at "$fbuilt" "$fready"
jq '.source.kind = "seed"' "$reuse" >"$reuse.seed" && mv -- "$reuse.seed" "$reuse"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by-passed
run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" --delete-after "$fda" \
  --start-by "$fby" --pause-after-measured --pause-max 1m
((RC == 75)) || fail "shape past its --start-by exited $RC, not 75: $(cat "$tmp/out")"
! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" && [ ! -s "$fake/graph-runs" ] && ! grep -qF 'run -source mix' "$fake/kubectl.log" ||
  fail "a run past its --start-by waited for the graphs or started its replay: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
jq -e --arg b "$fbuilt" --arg r "$fready" --arg s "$fby" --argjson lo "$clock_start" --argjson hi "$(<"$fake/clock")" \
  '.late.cause == "own_steps" and .late.start_by == $s and (.late.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
  and (.late.at | fromdateiso8601) >= $lo and (.late.at | fromdateiso8601) <= $hi
  and .copy_build_started_at == $b and .copy_ready_at == $r and .copy_source_kind == "seed" and .start_by == $s and .run_started_at == null and .void_step == null' \
  "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
  fail "shape.json of a run past its --start-by does not record it late from its own steps, when ($clock_start to $(<"$fake/clock") on the clock) and --start-by: $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
grep -qxE "shape [^ ]+ instance.json" "$fake/job-files-runs" && grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" &&
  jq -e '.replay_start == null' "$fake/runner/work/steps/shape/run.json" >/dev/null ||
  fail "a run past its --start-by did not ship instance.json, then verbs.json, shape.json and run.json with no replay start: $(cat "$fake/job-files-runs")"
jq -e '.pause.skipped == true and .pause.max_s == 60 and (.pause | has("start") or has("ended_by") | not)' "$fake/runner/work/steps/shape/shape.json" >/dev/null &&
  ! grep -qF ':/work/steps/paused' "$fake/kubectl.log" && ! grep -qF 'test -e /work/steps/resume' "$fake/kubectl.log" ||
  fail "a run past its --start-by, which has no measured step, paused after it (/work/steps/paused written or resume looked for), or shape.json's pause does not say it skipped: $(jq -c .pause "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "a run past its --start-by did not run down and delete its clone: $(scratch_verbs)"

local gby end_case graph_late
gby=$(date -u -d "@$((clock_start + 3600))" +%Y-%m-%dT%H:%M:%SZ)
for end_case in walkable deadline; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-shape-start-by-$end_case
  graph_late=""
  [ "$end_case" != deadline ] || graph_late=shape
  FAKE_GRAPH_LATE=$graph_late FAKE_GRAPH_TAKES=7200 run_cluster_fake_clock shape "${up_args[@]}" --dispatch-commit "$commit_ok" "${start_args[@]}" \
    --delete-after "$fda" --start-by "$gby"
  ((RC == 75)) || fail "shape whose graph wait ended past its --start-by ($end_case) exited $RC, not 75: $(cat "$tmp/out")"
  grep -qF -- " -deadline $gby " "$fake/graph-runs" ||
    fail "the measured graph wait ($end_case) is not bound at --start-by $gby: $(cat "$fake/graph-runs" 2>/dev/null)"
  ! grep -qE '^(replay-mix|pg|neighbour)-' "$fake/runner-starts" && ! grep -qF 'run -source mix' "$fake/kubectl.log" ||
    fail "a run whose graph wait ended past its --start-by ($end_case) started its replay: $(grep -E '^(replay-mix|pg|neighbour)-' "$fake/runner-starts")"
  jq -e --arg s "$gby" --argjson lo $((clock_start + 7200)) --argjson hi "$(<"$fake/clock")" \
    '.late.cause == "own_steps" and .late.start_by == $s and (.late.at | fromdateiso8601) >= $lo and (.late.at | fromdateiso8601) <= $hi
    and (has("late_step") | not) and .void_step == null and .run_started_at == null' "$fake/runner/work/steps/shape/shape.json" >/dev/null ||
    fail "shape.json of a run whose graph wait ended past its --start-by ($end_case) does not record it late from its own steps at the wait's end ($((clock_start + 7200)) to $(<"$fake/clock") on the clock): $(cat "$fake/runner/work/steps/shape/shape.json" 2>/dev/null)"
  grep -qxE "shape [^ ]+ graphs-warm.json prewarm-log.txt prewarm-rate.json instance.json" "$fake/job-files-runs" &&
    grep -qxE "shape [^ ]+ verbs.json shape.json run.json" "$fake/job-files-runs" ||
    fail "a run whose graph wait ended past its --start-by ($end_case) did not ship the wait's files, then verbs.json, shape.json and run.json: $(cat "$fake/job-files-runs")"
  [ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone delete" ] && [ ! -f "$fake/lock.json" ] ||
    fail "a run whose graph wait ended past its --start-by ($end_case) did not run down and delete its clone: $(scratch_verbs)"
done
pass "shape takes the copy's build start and ready time from its --reuse-copy copy.json alone (no --copy-build-start or --copy-ready-at): it refuses a malformed --start-by by name, one before the copy's ready time, and one on a copy.json that names no ready time; records both times as the copy.json gives them, --start-by and the measured replay's warm-up start in shape.json; bounds the measured graph wait at --start-by; and a run past --start-by before its replay, or whose graph wait ends past it, walkable or at its deadline, starts no replay, records late {cause: own_steps, at, start_by}, ships its records, runs down, deletes its clone and exits 75"
}

part_derive() {
# ---- derive: the tool's clone of a prepared copy, changed once and kept for shape runs --------------

local part=hyper1 inst prep=${cloudsql_prefix}prep1-a1b2c3 run_dir bad flags da
inst=$(scratch_full "$part")
da=$(delete_after 30)
local derive_core=(--prepared "$prep" --instance-part "$part" --delete-after "$da" "${tool_args[@]}")
local derive_base=("${derive_core[@]}" --shapes n4-48,n4-48-pd)
local derive_args=("${derive_base[@]}" --prod-address "$cloudsql_prod_addr" --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED
  --iops 60000 --throughput 1200)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# Each refusal comes before the tool's clone.
for bad in "|--prod-address <ip> is required" "--prod-address $cloudsql_prod_addr --db-host 10.1.1.1|derive takes no --db-host" \
  "--prod-address $cloudsql_prod_addr --variant-sql $replay_mix_file|derive takes no --variant-sql" \
  "--prod-address $cloudsql_prod_addr --flag shared_buffers=50GB|keeps Cloud SQL's default shared_buffers" \
  "--prod-address $cloudsql_prod_addr --zone us-central1-a|--zone is create's alone" \
  "--prod-address $cloudsql_prod_addr --dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on|derive takes no --dispatch-env" \
  "--prod-address $cloudsql_prod_addr --mix $replay_mix_file|derive takes no --mix"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_base[@]}" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
for bad in "--shapes|--shapes needs a value" "--shapes N4|--shapes NAME[,NAME...] is required" \
  "--shapes n4,|--shapes NAME[,NAME...] is required" "--shapes n4,n4|--shapes 'n4,n4' names a shape twice"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_core[@]}" --prod-address "$cloudsql_prod_addr" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "derive took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]/#$part/Bad_Part}"
{ ((RC != 0)) && grep -qF -- "PART 'Bad_Part' is not" "$tmp/out"; } || fail "derive took a PART that is no part of an instance's name: $(cat "$tmp/out")"
run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" --prepared "$prep" --instance-part "$part" "${tool_args[@]}" --prod-address "$cloudsql_prod_addr"
{ ((RC != 0)) && grep -qF -- '--delete-after <time> is required' "$tmp/out"; } || fail "derive took no --delete-after: $(cat "$tmp/out")"
no_create || fail "a refused derive created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused derive ran the tool: $(cat "$fake/scratch-sql-calls")"

LOADTEST_JOB_DEADLINE_SECONDS=172800 run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}"
((RC == 0)) || fail "derive exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 900
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 8100" ] ||
  fail "a derive in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(scratch_verbs)" = "clone $prep $part $da
set $inst --tier db-custom-N4-48-393216 --storage-type HYPERDISK_BALANCED --iops 60000 --throughput 1200" ] ||
  fail "derive's tool calls are not the clone and the set alone, keeping the clone: $(scratch_verbs)"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the clone by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
# Up behind its guard, then the freeze, job-files and down.
in_order "clone=$(awk '$2 == "clone" { print $1 }' "$fake/scratch-sql-calls")" "set=$(awk '$2 == "set" { print $1 }' "$fake/scratch-sql-calls")" \
  "up=$(kline 'apply --server-side')" "guard=$(kline "-c runner -- sh -c DSN_DBNAME=")" \
  "snapshot=$(kline "select record->>'snapshot_time' from loadtest_restore.source")" "vacuum=$(kline 'VACUUM (FREEZE, ANALYZE)')" \
  "checkpoint=$(kline 'CHECKPOINT')" "frozen-at=$(kline "select to_char(now() at time zone 'UTC'")" \
  "job-files=$(kline 'shift 2; exec /work/loadgen job-files')" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)"
[ "$(grep -c 'VACUUM (FREEZE, ANALYZE)\|CHECKPOINT' "$fake/pod-calls")" = 2 ] || fail "derive did not freeze and checkpoint dispatch once each: $(cat "$fake/pod-calls")"
grep -qE "^derive [^ ]+ instance.json derive.json$" "$fake/job-files-runs" || fail "derive's job-files does not ship instance.json and derive.json: $(cat "$fake/job-files-runs")"
# n4-48's move is part of its runs' start, not a copy's build: their copy.json is the prepared copy's,
# so the move writes no ready time and stages no copy.json.
[ ! -e "$fake/mark-ready-runs" ] && [ ! -e "$fake/runner/work/copy/copy.json" ] ||
  fail "derive wrote a copy's ready time: $(cat "$fake/mark-ready-runs" "$fake/runner/work/copy/copy.json" 2>/dev/null)"
jq -e --arg p "$prep" --arg i "$inst" '.prepared == $p and .instance.name == $i and .instance.tier == "db-custom-N4-48-393216"
  and .database_size_bytes == 10737418240 and [.steps[].step] == ["clone", "set", "up", "vacuum", "checkpoint"]
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")))
  and .dump_snapshot == "2026-12-19T03:00:00.123456Z" and .finished_at == ([.steps[] | select(.step == "checkpoint")][0].ended_at)
  and .disk_type == "HYPERDISK_BALANCED" and .shapes == ["n4-48", "n4-48-pd"]
  and .frozen_at >= ([.steps[] | select(.step == "checkpoint")][0].ended_at) and (.frozen_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$"))' \
  "$fake/runner/work/steps/derive/derive.json" >/dev/null ||
  fail "derive.json lacks the source, the clone, the size, a step's times, the dump's snapshot, finished_at, the disk type, --shapes, or frozen_at, the copy server's now() once the checkpoint ended: $(cat "$fake/runner/work/steps/derive/derive.json" 2>/dev/null)"
grep -qF "derive: the instance $inst holds the copy derived from $prep until $da" "$tmp/out" || fail "derive did not name the clone it keeps: $(cat "$tmp/out")"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$run_dir" ||
  fail "the clone's password is on a command line or in a recorded file"

# A refused guard stops derive before the freeze, runs down and leaves the clone with its delete command.
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-derive-failed
FAKE_GUARD=broker run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" "${derive_args[@]}"
((RC == 1)) || fail "derive whose guard refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'the copy target guard refused' "$tmp/out" || fail "derive's stop does not say the guard refused: $(cat "$tmp/out")"
! grep -q 'VACUUM\|CHECKPOINT' "$fake/pod-calls" || fail "derive froze a copy its guard refused: $(cat "$fake/pod-calls")"
[ ! -f "$fake/lock.json" ] || fail "the failed derive did not run down"
grep -qF -- "delete $inst" "$tmp/out" || fail "the failed derive does not name the clone's delete command: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "clone set" ] || fail "the failed derive deleted the clone a person reads: $(scratch_verbs)"
pass "derive clones the prepared instance, sets its shape, brings the copy up on it behind its guard, reads the dump's snapshot the clone holds, freezes and checkpoints, reads the copy server's now() as frozen_at, ships instance.json and derive.json (with dump_snapshot, finished_at, frozen_at, disk_type and --shapes) and no copy.json, writes no ready time, runs down and keeps the clone until its delete-after; it refuses a missing, malformed or repeated --shapes; a refused guard stops it before the freeze and leaves the clone with its delete command; it takes no --variant-sql"
}

part_calibrate() {
# ---- calibrate: the neighbour load alone on a scratch instance of its own, as one Job ----------------

local part=cal32 inst run_dir bad flags da cal_json i
local nprofile=$tmp/calibrate-profile.json nschema=$tmp/calibrate-schema.json remade=$tmp/calibrate-remade.json stranger=$tmp/calibrate-stranger.json
local unsized=$tmp/calibrate-unsized.json
inst=$(scratch_full "$part")
da=$(delete_after 30)
# The profile's relations hold 50 GiB, which with 30% free is 71.4 GiB: a disk of 72 GB.
printf '%s\n' '{"schema": 1, "hour": "2026-11-30T22:00:00Z", "multiple": 10, "groups": [{"name": "broker"}, {"name": "daemons"}],
  "databases": [{"name": "broker", "relations": [{"name": "secrets", "kind": "table", "bytes": 21474836480}]},
    {"name": "legion_infra", "relations": [{"name": "events", "kind": "table", "bytes": 32212254720}]}]}' >"$nprofile"
printf '{"schema": 1, "databases": [{"name": "broker", "tables": []}]}\n' >"$nschema"
jq '.databases[].relations = []' "$nprofile" >"$unsized"
# The profile the issue pod makes again with -writes-work from the writes-only run, whose
# neighbour-cpu.json names the profile that run drove; and one made from another run's.
jq --arg s "$(sha256sum <"$nprofile" | cut -d' ' -f1)" '. + {writes_work: {file: "neighbour-cpu-writes.json", sha256: "abcd", profile_sha256: $s}}' "$nprofile" >"$remade"
jq '. + {writes_work: {file: "neighbour-cpu-writes.json", sha256: "abcd", profile_sha256: "0000"}}' "$nprofile" >"$stranger"
local cal_core=(--instance-part "$part" --delete-after "$da" "${tool_args[@]}" --neighbour-profile "$nprofile" --neighbour-schema "$nschema"
  --prod-address "$cloudsql_prod_addr")
local cal_args=("${cal_core[@]}" --tier db-custom-32-212992 --profile-wait 30m)
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate FAKE_FAST_SLEEP='70 30 10'
scratch_env "$inst"
# Each refusal comes before the tool's create: a flag calibrate does not take, by name, a tier
# outside production's series, each required flag and each malformed value.
for bad in "--db-host 10.1.1.1|calibrate takes no --db-host" "--edition ENTERPRISE_PLUS|calibrate takes no --edition" \
  "--storage-gb 500|calibrate takes no --storage-gb" "--flag max_connections=1000|calibrate takes no --flag" \
  "--mix $replay_mix_file|calibrate takes no --mix" "--dispatch-env DISPATCH_MEANING_VECTOR_ARMS=on|calibrate takes no --dispatch-env" \
  "--neighbour-start-minute 39|calibrate takes no --neighbour-start-minute" \
  "--profile-wait 2x|--profile-wait '2x' is not a whole number of s, m or h" "--profile-wait 30m --warmup 1x|--warmup '1x' is not a whole number of s, m or h" \
  "--profile-wait 30m --neighbour-conns 0|--neighbour-conns '0' is not a whole number above 0"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "calibrate took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-16-106496 --profile-wait 30m
{ ((RC != 0)) && grep -qF -- "--tier 'db-custom-16-106496' is not one of production's series" "$tmp/out"; } ||
  fail "calibrate took a tier outside production's series: $(cat "$tmp/out")"
for bad in "--tier|--tier TIER is required" "--profile-wait|--profile-wait D is required" "--neighbour-profile|--neighbour-profile FILE is required" \
  "--neighbour-schema|--neighbour-profile needs --neighbour-schema FILE" "--instance-part|--instance-part PART is required" \
  "--delete-after|--delete-after <time> is required" "--prod-address|--prod-address <ip> is required"; do
  flags=()
  for ((i = 0; i < ${#cal_args[@]}; i++)); do
    if [ "${cal_args[i]}" = "${bad%%|*}" ]; then i=$((i + 1)); else flags+=("${cal_args[i]}"); fi
  done
  run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "calibrate took no ${bad%%|*}: $(cat "$tmp/out")"
done
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]/#$nprofile/$unsized}"
{ ((RC != 0)) && grep -qF -- "holds no relation's size" "$tmp/out"; } || fail "calibrate sized a disk from a profile that holds no size: $(cat "$tmp/out")"
write_lock lt-20261201t000000-beef "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC != 0)) && grep -qF 'holds the lock of run lt-20261201t000000-beef' "$tmp/out"; } || fail "calibrate created an instance while another run held the namespace: $(cat "$tmp/out")"
rm -f -- "$fake/lock.json"
no_create || fail "a refused calibrate created something"
[ ! -s "$fake/scratch-sql-calls" ] || fail "a refused calibrate ran the tool: $(cat "$fake/scratch-sql-calls")"

# The whole calibration: the tool's create at the tier, Enterprise, zonal, PD-SSD for the profile's
# sizes with 30% free and track_io_timing on; up on it, opening nothing; the target guard on the
# instance's postgres (it holds no dispatch); pg_stat_statements there; the schemas and the profile
# staged, then neighbour-seed; the writes alone for the hour, their records shipped; the pause until
# the issue pod's profile made again with their work; the whole load on it; its records shipped;
# down; the instance deleted.
LOADTEST_JOB_DEADLINE_SECONDS=172800 FAKE_CALIBRATE_PROFILE=$remade run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
((RC == 0)) || fail "calibrate exited $RC: $(cat "$tmp/out")"
[ "$(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")" = "migrate-probe.yaml 900
restore.yaml 172800
runner.yaml 172800
scratch-sql.yaml 8100" ] ||
  fail "a calibrate in a run-job Job did not give its runner and SQL pods that Job's deadline and its tool and migrate Jobs their own: $(manifest_deadlines "$fake/created.yaml" "$fake/scratch-sql.yaml" "$fake/jobs.yaml")"
run_dir=$(find "$LOADTEST_CLUSTER_ROOT" -mindepth 1 -maxdepth 1 -name 'lt-*' -type d)
[ "$(scratch_verbs)" = "create $part $da --tier db-custom-32-212992 --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb 72 --flag track_io_timing=on
delete $inst" ] || fail "calibrate's tool calls are not the create at the tier, Enterprise, zonal, PD-SSD of 72 GB with track_io_timing on, and the instance's delete: $(scratch_verbs)"
jq -e --arg h "$scratch_addr" --arg i "$inst" '.cloudsql.host == $h and .cloudsql.instance == $i and .cloudsql.login_secret == ($i + "-login")' "$run_dir/state.json" >/dev/null ||
  fail "up did not name the instance by the tool's answer: $(jq -c .cloudsql "$run_dir/state.json")"
in_order "create=$(head -n1 "$fake/scratch-sql-calls" | cut -d' ' -f1)" "up=$(kline 'apply --server-side')" "guard=$(kline '-check-target -restore-create')" \
  "statements=$(kline 'create extension if not exists pg_stat_statements')" "schema=$(kline 'calibrate/neighbour-schema.json')" \
  "seed=$(kline '/work/loadgen neighbour-seed')" "writes-only=$(kline ' -writes-only ')" \
  "writes-shipped=$(awk '/job-files/ && /neighbour-writes\.json/ { print NR; exit }' "$fake/kubectl.log")" "paused=$(kline '/work/steps/calibrate/paused')" \
  "profile-wait=$(kline 'test -e /work/steps/calibrate/profile.json')" \
  "whole=$(awk '/neighbour-drive/ && /-profile \/work\/steps\/calibrate\/profile\.json/ { print NR; exit }' "$fake/kubectl.log")" \
  "shipped=$(awk '/job-files/ && /calibrate\.json/ { print NR; exit }' "$fake/kubectl.log")" "down=$(kline 'delete jobs -l dispatch-loadtest/run=' last)" \
  "delete=$(awk '$2 == "delete" { print $1 }' "$fake/scratch-sql-calls")"
grep -A6 -- '^sh -c DSN_DBNAME=postgres$' "$fake/guard-runs" | grep -qF -- '/work/loadgen copy -check-target -restore-create -target cloudsql' ||
  fail "the target guard did not run on the instance's postgres with -restore-create: $(cat "$fake/guard-runs" 2>/dev/null)"
grep -qxF 'psql postgres create extension if not exists pg_stat_statements' "$fake/pod-calls" ||
  fail "pg_stat_statements was not made on postgres: $(cat "$fake/pod-calls")"
cmp -s "$nprofile" "$fake/runner/work/steps/calibrate/neighbour-profile.json" && cmp -s "$nschema" "$fake/runner/work/steps/calibrate/neighbour-schema.json" ||
  fail "the neighbour profile and schemas were not staged in the runner"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -qxF 'DSN_DBNAME=postgres' "$fake/neighbour-runs" &&
  grep -qF "/work/loadgen neighbour-seed -dsn-file \"\$f\" -profile /work/steps/calibrate/neighbour-profile.json -schema /work/steps/calibrate/neighbour-schema.json -instance $inst -prod-address $cloudsql_prod_addr -instance-prefix $cloudsql_prefix -out /work/steps/calibrate/neighbour-seed.json" "$fake/neighbour-runs" ||
  fail "loadgen neighbour-seed did not run on the instance's postgres with the profile, the schemas, the instance, production's address and the prefix: $(cat "$fake/neighbour-runs" 2>/dev/null)"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^calibrate-writes-only ' "$fake/runner-starts" | grep -qxF 'DSN_DBNAME=postgres' &&
  grep -A8 -- '^calibrate-writes-only ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/neighbour-profile\.json -warmup 1800s -duration 5520s -conns 64 -writes-only -out /work/steps/calibrate/neighbour-writes\.json( sh)?$' ||
  fail "the writes did not run alone on the instance's postgres with the profile for the warm-up, the hour and 2 min on 64 connections: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
# shellcheck disable=SC2016 # the runner's sh variable, as the recorded script holds it
grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qxF 'DSN_DBNAME=postgres' &&
  grep -A8 -- '^calibrate-whole ' "$fake/runner-starts" | grep -qE '^/work/loadgen neighbour-drive -dsn-file "\$f" -profile /work/steps/calibrate/profile\.json -warmup 1800s -duration 5520s -conns 64 -out /work/steps/calibrate/neighbour\.json( sh)?$' ||
  fail "the whole load did not run on the profile made again with the writes' work: $(grep -A8 -- '^calibrate-' "$fake/runner-starts")"
grep -qE "^calibrate [^ ]+ instance\.json neighbour-seed\.json neighbour-writes\.json$" "$fake/job-files-runs" &&
  grep -qE "^calibrate [^ ]+ neighbour\.json calibrate\.json$" "$fake/job-files-runs" ||
  fail "calibrate's job-files does not ship the instance, the seed and the writes' records at the pause, then the whole load's and calibrate.json: $(cat "$fake/job-files-runs")"
[ ! -e "$fake/runner/work/steps/calibrate/paused" ] || fail "calibrate left its pause file in the runner"
cal_json=$fake/runner/work/steps/calibrate/calibrate.json
jq -e --arg i "$inst" --arg ps "$(sha256sum <"$nprofile" | cut -d' ' -f1)" --arg ws "$(sha256sum <"$remade" | cut -d' ' -f1)" '.instance == $i
  and .tier == "db-custom-32-212992" and .relations_bytes == 53687091200 and .storage_gb == 72
  and [.steps[].step] == ["create", "up", "guard", "pg-stat-statements", "neighbour-seed", "drive-writes-only", "profile-wait", "drive-whole"]
  and all(.steps[]; (.started_at | test("^[0-9]{4}-")) and (.ended_at | test("^[0-9]{4}-")) and .started_at <= .ended_at)
  and .warmup_s == 1800 and .duration_s == 5520 and .conns == 64 and .profile_wait_s == 1800
  and .writes_profile_sha256 == $ps and .whole_profile_sha256 == $ws and .track_io_flag.after == "on"' "$cal_json" >/dev/null ||
  fail "calibrate.json lacks the instance, its tier, the disk sized from the profile, a step's times in order, the drives' settings, --profile-wait, each profile's sha256 or the track_io_timing flag: $(cat "$cal_json" 2>/dev/null)"
[ ! -f "$fake/lock.json" ] || fail "calibrate did not run down"
! grep -rqF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/psql-runs" "$fake/neighbour-runs" "$run_dir" ||
  fail "the instance's password is on a command line or in a recorded file"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-keep
FAKE_CALIBRATE_PROFILE=$remade run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}" --keep-instance
((RC == 0)) || fail "calibrate --keep-instance exited $RC: $(cat "$tmp/out")"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = create ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate --keep-instance deleted the instance or did not run down: $(scratch_verbs)"
grep -qF -- "instance --namespace $ns --instance-prefix $cloudsql_prefix --tool-configmap $tool_configmap --tool-key $tool_key delete $inst" "$tmp/out" ||
  fail "calibrate --keep-instance does not name the instance's delete command: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-no-profile
run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_core[@]}" --tier db-custom-32-212992 --profile-wait 30s
{ ((RC == 1)) && grep -qF 'no profile made again with the writes'"'"' work reached /work/steps/calibrate/profile.json within 30s' "$tmp/out"; } ||
  fail "calibrate with no profile by --profile-wait exited $RC or does not say so: $(cat "$tmp/out")"
! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate drove the whole load with no profile made again"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate with no profile did not run down and delete the instance: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-stranger
FAKE_CALIBRATE_PROFILE=$stranger run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF "its writes_work names the profile 0000" "$tmp/out"; } ||
  fail "calibrate took a profile made from another run's writes: exit $RC: $(cat "$tmp/out")"
! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate drove the whole load on a profile made from another run's writes"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] || fail "calibrate on a stranger's profile did not delete the instance: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-guard
FAKE_GUARD=broker run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF 'the copy target guard refused the database postgres' "$tmp/out"; } || fail "calibrate whose guard refused exited $RC or does not say so: $(cat "$tmp/out")"
[ ! -s "$fake/neighbour-runs" ] && ! grep -qF 'pg_stat_statements' "$fake/pod-calls" 2>/dev/null || fail "calibrate opened an instance its guard refused"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] && [ ! -f "$fake/lock.json" ] ||
  fail "calibrate whose guard refused did not run down and delete the instance: $(scratch_verbs)"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-calibrate-writes-failed
FAKE_CALIBRATE_PROFILE=$remade FAKE_RC_FAIL_JOB=calibrate-writes-only run_cluster calibrate "${up_args[@]}" --dispatch-commit "$commit_ok" "${cal_args[@]}"
{ ((RC == 1)) && grep -qF 'loadgen neighbour-drive -writes-only ended with 1' "$tmp/out"; } || fail "calibrate whose writes failed exited $RC or does not say so: $(cat "$tmp/out")"
[ -z "$(kline '/work/steps/calibrate/paused')" ] && ! grep -q '^calibrate-whole ' "$fake/runner-starts" || fail "calibrate paused or drove the whole load after its writes failed"
[ "$(scratch_verbs | cut -d' ' -f1 | paste -sd' ')" = "create delete" ] || fail "calibrate whose writes failed did not delete the instance: $(scratch_verbs)"
unset FAKE_FAST_SLEEP
pass "calibrate refuses each flag it does not take by name, a tier outside production's series, each missing required flag, each malformed value and a profile with no sizes, all before the tool runs; it creates the instance at the tier (Enterprise, zonal, PD-SSD for the profile's sizes with 30% free, track_io_timing on), brings up the runner on it opening nothing, runs the target guard on its postgres, makes pg_stat_statements there, stages the schemas and the profile and seeds the neighbour databases, drives the writes alone for the warm-up and the hour, ships them with the instance and the seed, pauses until the issue pod's profile made again from that run's work, drives the whole load on it, ships its records and calibrate.json, runs down and deletes the instance (kept with --keep-instance); its runner and SQL pods take a run-job Job's deadline; no profile by --profile-wait, a profile made from another run's writes, a refused guard and failed writes each stop it, deleting the instance"
}

part_embed_query_delays() {
# ---- replay-mix --embed-query-delays: the stub embedder's delays by query, and judge-input's --------

local delays=$tmp/query-delays.json name=eqd stop cp judge
printf '{"schema": 1, "delays": []}\n' >"$delays"
replay_mix_setup "$tmp/root-embed-query-delays"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$tmp/no-such-delays.json"
{ ((RC != 0)) && grep -qF -- "--embed-query-delays '$tmp/no-such-delays.json' is not a file" "$tmp/out"; } ||
  fail "replay-mix took a missing --embed-query-delays: $(cat "$tmp/out")"
[ ! -d "$run_dir/steps/$name" ] || fail "a refused replay-mix made its step directory"
run_cluster replay-mix --namespace "$ns" "$name" --mix "$replay_mix_file" "${embed_args[@]}" \
  --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-query-delays "$delays"
((RC == 0)) || fail "replay-mix --embed-query-delays exited $RC: $(cat "$tmp/out")"
cmp -s "$delays" "$fake/runner/work/stub-embed/$name/query-delays" || fail "the delays were not staged in the runner"
grep -qE "^stub-embed-$name .* -query-delays /work/stub-embed/$name/query-delays " "$fake/runner-starts" ||
  fail "the stub embedder was not started with -query-delays: $(grep '^stub-embed-' "$fake/runner-starts")"
stop=$(rline2 "stub-embed-$name" 'kill -TERM') cp=$(rline "cp /work/logs/stub-embed-$name.log /work/steps/$name/stub-embed.log") judge=$(rline 'loadgen judge-input')
in_order "embed-stop=$stop" "embed-log=$cp" "judge-input=$judge"
grep -qF -- "-mix /work/steps/$name/mix-2026-11-30.json -embed-query-delays /work/stub-embed/$name/query-delays" "$fake/judge-input-runs" ||
  fail "judge-input was not given -embed-query-delays: $(cat "$fake/judge-input-runs")"
! grep -F 'job-files' "$fake/kubectl.log" | grep -q 'stub-embed.log\|query-delays' || fail "job-files shipped the stub embedder's log or the delays"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after replay-mix exited $RC: $(cat "$tmp/out")"
pass "replay-mix --embed-query-delays stages the file in the runner, starts the stub embedder with -query-delays, copies its log into the step directory after its stop and before judge-input, gives judge-input -embed-query-delays and ships neither through job-files; a missing file is refused before the step"
}

part_run_job_shape() {
# ---- run-job carries each local file shape and prepare name in the Job's ConfigMap -----------------

local image doc cm job mountdir flag args=() before1=$tmp/rj-before-1.sql before2=$tmp/rj-before-2.sql
local -A files=([hot-set-relations]=$tmp/rj-hot.txt [reuse-copy]=$tmp/rj-copy.json [mix]=$tmp/rj-mix.json
  [embed-query-delays]=$tmp/rj-delays.json [neighbour-profile]=$tmp/rj-neighbour.json)
# run_job_doc: the printed List's ConfigMap and Job, and the Job's mount of the ConfigMap.
run_job_doc() {
  doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
  cm=$(jq -c '.items[] | select(.kind == "ConfigMap")' <<<"$doc")
  job=$(jq -c '.items[] | select(.kind == "Job")' <<<"$doc")
  mountdir=$(jq -r '.spec.template.spec.containers[0].volumeMounts[0].mountPath' <<<"$job")
}
reset_fake
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
for flag in "${!files[@]}"; do
  printf 'the %s file\n' "$flag" >"${files[$flag]}"
  args+=("--$flag" "${files[$flag]}")
done
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- shape "${args[@]}"
((RC == 0)) || fail "run-job -- shape exited $RC: $(cat "$tmp/out")"
run_job_doc
for flag in "${!files[@]}"; do
  [ "$(jq -r --arg k "$flag" '.data[$k]' <<<"$cm")" = "$(cat "${files[$flag]}")" ] || fail "the Job's ConfigMap does not carry --$flag's bytes: $(jq -c .data <<<"$cm")"
  jq -e --arg f "--$flag" --arg p "$mountdir/$flag" '.spec.template.spec.containers[0].args | index($f) as $i | .[$i + 1] == $p' <<<"$job" >/dev/null ||
    fail "the Job's --$flag arg of shape is not the mounted path: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
done
# Each --before-multiply-sql of prepare under a key of its own, in the order given, its
# --neighbour-profile and --neighbour-schema, and its --mark-sql and --guard-sql.
printf 'the first SQL\n' >"$before1"
printf 'the second SQL\n' >"$before2"
printf '{"schema":1,"databases":[]}\n' | gzip -n >"$tmp/rj-schema.json.gz"
printf 'the mark\n' >"$tmp/rj-mark.sql"
printf 'the guard\n' >"$tmp/rj-guard.sql"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  prepare --before-multiply-sql "$before1" --before-multiply-sql "$before2" --neighbour-profile "${files[neighbour-profile]}" --neighbour-schema "$tmp/rj-schema.json.gz" \
  --mark-sql "$tmp/rj-mark.sql" --guard-sql "$tmp/rj-guard.sql"
((RC == 0)) || fail "run-job -- prepare exited $RC: $(cat "$tmp/out")"
run_job_doc
jq -e '(.data["before-multiply-sql"] | rtrimstr("\n")) == "the first SQL" and (.data["before-multiply-sql-2"] | rtrimstr("\n")) == "the second SQL"
  and (.data["neighbour-profile"] | rtrimstr("\n")) == "the neighbour-profile file"
  and .data["mark-sql"] == "the mark\n" and .data["guard-sql"] == "the guard\n"' <<<"$cm" >/dev/null ||
  fail "the Job's ConfigMap does not carry each --before-multiply-sql under a key of its own, the neighbour files and the mark and guard: $(jq -c .data <<<"$cm")"
if jq -e '.binaryData | has("neighbour-schema")' <<<"$cm" >/dev/null; then
  jq -er '.binaryData["neighbour-schema"]' <<<"$cm" | base64 -d >"$tmp/rj-schema-mounted.json.gz" ||
    fail "the Job's ConfigMap could not mount --neighbour-schema"
else
  jq -ej '.data["neighbour-schema"]' <<<"$cm" >"$tmp/rj-schema-mounted.json.gz" ||
    fail "the Job's ConfigMap carries no --neighbour-schema"
fi
cmp -s "$tmp/rj-schema.json.gz" "$tmp/rj-schema-mounted.json.gz" ||
  fail "the Job's ConfigMap changed the gzip bytes of --neighbour-schema"
jq -e --arg d "$mountdir" '[.spec.template.spec.containers[0].args[] | select(startswith($d))] == [($d + "/before-multiply-sql"), ($d + "/before-multiply-sql-2"),
  ($d + "/neighbour-profile"), ($d + "/neighbour-schema"), ($d + "/mark-sql"), ($d + "/guard-sql")]' <<<"$job" >/dev/null ||
  fail "the Job's --before-multiply-sql, neighbour, mark and guard args are not each its own mounted path, in order: $(jq -c '.spec.template.spec.containers[0].args' <<<"$job")"
# recall's --instance-file under its flag's name, its --command-file and each --check-input under
# their own names in a directory of their keys, so the script finds its files beside it, and the
# Job's image as LOADTEST_IMAGE, the image recall's own Job runs by default.
printf '{"name": "example-scratch-r1"}\n' >"$tmp/rj-instance.json"
mkdir -p "$tmp/rj-check" "$tmp/rj-inputs"
printf 'echo recall\n' >"$tmp/rj-check/meaning-recall-check.sh"
printf 'select 1;\n' >"$tmp/rj-inputs/meaning-recall-check.sql"
printf 'select 2;\n' >"$tmp/rj-inputs/meaning-recall-worker.sql"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  recall --namespace dispatch-scratch --instance example-scratch-r1 --instance-file "$tmp/rj-instance.json" --command-file "$tmp/rj-check/meaning-recall-check.sh" \
  --check-input "$tmp/rj-inputs/meaning-recall-check.sql" --check-input "$tmp/rj-inputs/meaning-recall-worker.sql" --check-arg -v --check-arg sessions=4
((RC == 0)) || fail "run-job -- recall exited $RC: $(cat "$tmp/out")"
run_job_doc
jq -e '.data == {"instance-file": "{\"name\": \"example-scratch-r1\"}\n", "command-file": "echo recall\n", "check-input": "select 1;\n", "check-input-2": "select 2;\n"}' <<<"$cm" >/dev/null ||
  fail "the Job's ConfigMap does not carry recall's --instance-file, --command-file and each --check-input: $(jq -c .data <<<"$cm")"
jq -e --arg d "$mountdir" --arg i "$image" '.spec.template.spec as $p | $p.containers[0] as $c
  | [$c.args[] | select(startswith($d))] == [($d + "/instance-file"), ($d + "/command-file/meaning-recall-check.sh"),
    ($d + "/check-input/meaning-recall-check.sql"), ($d + "/check-input-2/meaning-recall-worker.sql")]
  and ([$c.args[] | select(. == "-v" or . == "sessions=4")] == ["-v", "sessions=4"])
  and $p.volumes[0].configMap.items == [{key: "instance-file", path: "instance-file"}, {key: "command-file", path: "command-file/meaning-recall-check.sh"},
    {key: "check-input", path: "check-input/meaning-recall-check.sql"}, {key: "check-input-2", path: "check-input-2/meaning-recall-worker.sql"}]
  and ([$c.env[] | select(.name == "LOADTEST_IMAGE")] == [{name: "LOADTEST_IMAGE", value: $i}])' <<<"$job" >/dev/null ||
  fail "the Job's recall args are not each its mounted path, the script and its files under their own names, or the Job does not carry its image as LOADTEST_IMAGE: $(jq -c '.spec.template.spec | {args: .containers[0].args, volumes, env: .containers[0].env}' <<<"$job")"
# A test binary goes in no ConfigMap: run-job refuses recall's --check-binary, printing no Job.
head -c 2048 /dev/zero >"$tmp/rj-recall.test"
run_cluster run-job --name lt-20261222t010101-ab12 --namespace dispatch-scratch --image "$image" --active-deadline-seconds 14400 -- \
  recall --namespace dispatch-scratch --instance example-scratch-r1 --instance-file "$tmp/rj-instance.json" --check-binary "$tmp/rj-recall.test"
{ ((RC != 0)) && grep -qF -- "--check-binary is a test binary" "$tmp/out" && ! grep -q 'kind: Job' "$tmp/out"; } ||
  fail "run-job took recall's --check-binary: $(cat "$tmp/out")"
run_cluster status --namespace "$ns"
pass "run-job carries shape's --hot-set-relations, --reuse-copy, --mix, --embed-query-delays and --neighbour-profile, each of prepare's --before-multiply-sql under a key of its own, its --neighbour-schema, --mark-sql and --guard-sql, and recall's --instance-file, --command-file and each --check-input in the Job's ConfigMap, each arg rewritten to its mounted path (the script and its files under their own names), gives the Job its image as LOADTEST_IMAGE and refuses recall's --check-binary"
}

part_catalog() {
# ---- catalog: Cloud SQL's SKU list from the Catalog API, read by a Job as the restore identity ------

local image out=$tmp/catalog/skus.json bad flags job doc created read_at deleted
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'c%.0s' {1..64})
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-catalog FAKE_FAST_SLEEP=5
mkdir -p "$tmp/catalog"
# The SKU list the Catalog answers, more than one 48 KiB chunk of the frame.
jq -n '{skus: [range(0; 600) | {skuId: "AAAA-BBBB-\(.)", description: "Cloud SQL for PostgreSQL: Zonal - vCPU in Americas \(.)",
  serviceRegions: ["us-west1"], pricingInfo: [{pricingExpression: {usageUnit: "h", tieredRates: [{unitPrice: {currencyCode: "USD", units: "0", nanos: 41300000}}]}}]}]}' \
  >"$fake/catalog-fixture.json"
(($(stat -c %s "$fake/catalog-fixture.json") > 49152)) || fail "the catalog fixture fits one chunk"
# Each refusal comes before any Job.
for bad in "--out $out|--image <ref@sha256> is required" "--image $image|--out FILE is required" \
  "--image not-a-digest --out $out|--image 'not-a-digest' is not" "--image $image --out $tmp/nowhere/skus.json|--out '$tmp/nowhere/skus.json' is in no directory" \
  "--image $image --out $out --restore-service-account Bad_SA|--restore-service-account 'Bad_SA' is not" "--image $image --out $out extra|no positional arguments"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster catalog --namespace "$ns" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "catalog took '${bad%%|*}': $(cat "$tmp/out")"
done
run_cluster catalog --image "$image" --out "$out"
{ ((RC != 0)) && grep -qF -- '--namespace is required' "$tmp/out"; } || fail "catalog took no --namespace: $(cat "$tmp/out")"
no_create || fail "a refused catalog created something"

# The Job, as the restore identity with Cloud Billing at Google's private address, frames the list;
# catalog reads its log once it has ended, deletes it, and writes --out whole.
run_cluster catalog --namespace "$ns" --image "$image" --out "$out"
((RC == 0)) || fail "catalog exited $RC: $(cat "$tmp/out")"
cmp -s "$fake/catalog-fixture.json" "$out" || fail "catalog's --out is not the SKU list the Job framed: $(head -c 200 "$out" 2>/dev/null)"
job=$(awk '$1 == "create" { print $2; exit }' "$fake/catalog-events")
[[ $job =~ ^catalog-[0-9a-f]{8}$ ]] || fail "the catalog Job's name is not catalog-<4 random bytes>: $job"
doc=$(doc_of Job "$job" "$fake/created.yaml" | PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))') ||
  fail "the catalog Job is not YAML: $(cat "$fake/created.yaml")"
jq -e --arg img "$image" --arg j "$job" '.spec.template.spec as $s | $s.containers[0] as $c
  | $c.image == $img and $s.serviceAccountName == "dispatch-copy-restore" and $s.automountServiceAccountToken == true and $s.restartPolicy == "Never"
  and $s.hostAliases == [{ip: "199.36.153.8", hostnames: ["cloudbilling.googleapis.com"]}]
  and .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 900
  and .spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"
  and .spec.template.metadata.labels["dispatch-loadtest/role"] == "catalog"
  and ($c.command | .[0:2] == ["sh", "-c"] and (.[2] | test("loadgen catalog-fetch -out /tmp/catalog/catalog.json")) and (.[2] | test("loadgen job-files -step /tmp/catalog")) and .[-1] == $j)' \
  <<<"$doc" >/dev/null ||
  fail "the catalog Job is not the image's loadgen catalog-fetch and job-files under the Job's name, as the restore identity with cloudbilling.googleapis.com at Google's private address, one pod no autoscaler evicts, backoffLimit 0 and a deadline of 900 s: $doc"
created=$(awk -v j="$job" '$1 == "create" && $2 == j { print $3 }' "$fake/catalog-events")
read_at=$(kline "logs job/$job")
deleted=$(awk -v j="$job" '$1 == "delete" && $2 == j { print $3 }' "$fake/catalog-events")
in_order "create=$created" "log=$read_at" "delete=$deleted"
grep -qF 'loadgen catalog-fetch: wrote the SKUs' "$LOADTEST_CLUSTER_ROOT/catalog/$job.log" || fail "catalog did not keep the Job's log in CLUSTER_ROOT/catalog"
[ ! -f "$fake/lock.json" ] || fail "catalog took the namespace's lock"

# Another ServiceAccount: the Catalog refuses it, the Job fails, catalog names it, deletes the Job and
# writes no --out.
rm -f -- "$out" "$fake/catalog-events"
run_cluster catalog --namespace "$ns" --image "$image" --out "$out" --restore-service-account other-account
((RC == 1)) || fail "catalog of a Job the Catalog refused exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'ended Failed, so no SKU list was written' "$tmp/out" && grep -qF '401 Unauthorized' "$tmp/out" ||
  fail "catalog's stop does not name the failed Job and its log: $(cat "$tmp/out")"
[ ! -e "$out" ] && grep -q '^delete catalog-' "$fake/catalog-events" || fail "the failed catalog wrote --out or kept its Job: $(cat "$fake/catalog-events")"

# A chunk changed on its way: the frame does not reassemble, and no --out, nor any file beside it,
# is left.
rm -f -- "$fake/catalog-events"
FAKE_CATALOG=corrupt run_cluster catalog --namespace "$ns" --image "$image" --out "$out"
((RC == 1)) || fail "catalog of a changed chunk exited $RC, not 1: $(cat "$tmp/out")"
grep -qF 'does not reassemble to its header' "$tmp/out" || fail "catalog's stop does not say the frame does not reassemble: $(cat "$tmp/out")"
[ -z "$(ls -A "$tmp/catalog")" ] && grep -q '^delete catalog-' "$fake/catalog-events" ||
  fail "the changed chunk left a file beside --out or kept its Job: $(ls -A "$tmp/catalog") $(cat "$fake/catalog-events")"
pass "catalog reads Cloud SQL's SKU list in a Job of its own (catalog-<4 random bytes>, one pod no autoscaler evicts, backoffLimit 0, 900 s) as the restore identity with cloudbilling.googleapis.com at Google's private address, reads the framed list from its log once it has ended, deletes the Job, writes --out where the frame reassembles to its header's bytes and sha256, and takes no lock; a Job the Catalog refused and a changed chunk stop it with no --out, and each flag is refused before any Job"
}

part_recall() {
# ---- recall: the recall check on one scratch instance, in a Job of its own with that instance's DSN alone

local image loadgen=$tmp/recall-loadgen run=lt-c1-d1-w1-r2-rc inst other lost code bad flags job cm doc rec want_log spec variant want dry
# The version the check's E line gives, and what its setup stop names as not ready.
local check_version=9c1b7e04d2a3 stop_what='pass_index:search_items(project_key,kind,issue_key)'
local check_sh=$tmp/recall-check/meaning-recall-check.sh check_sql=$tmp/recall-inputs/meaning-recall-check.sql
local worker_sql=$tmp/recall-inputs/meaning-recall-worker.sql dup_sql=$tmp/recall-dup/meaning-recall-check.sql binary=$tmp/recall-bin/recall-test
local inst_file=$tmp/recall-instance.json other_file=$tmp/recall-other.json lost_file=$tmp/recall-lost.json head_sha main_sha
local want_dsn="host='10.9.8.7' port='5432' user='recall' password='${cloudsql_pw//\'/\\\'}' dbname=dispatch sslmode=require"
head_sha=$(printf 'a%.0s' {1..40}) main_sha=$(printf 'b%.0s' {1..40})
image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'd%.0s' {1..64})
inst=$(scratch_full rc1) other=$(scratch_full rc2) lost=$(scratch_full rc3)
reset_fake
go build -o "$loadgen" ./loadtest
chmod +x "$loadgen"
export LOADTEST_CLUSTER_ROOT=$tmp/root-recall FAKE_FAST_SLEEP=5 LOADTEST_CLUSTER_IN_CLUSTER=1 LOADTEST_CLUSTER_LOADGEN=$loadgen
export LOADTEST_RUN_NAME=$run LOADTEST_IMAGE=$image
# The tool's instance line of each instance, as the shape run that kept it ships it (instance.json),
# and the login Secrets of the first two: the third's the fake holds none of.
for code in "$inst 10.9.8.7 $inst_file" "$other 10.9.8.12 $other_file" "$lost 10.9.8.13 $lost_file"; do
  read -r -a flags <<<"$code"
  jq -n --arg n "${flags[0]}" --arg a "${flags[1]}" '{name: $n, secret: ($n + "-login"), address: $a, tier: "db-custom-32-212992"}' >"${flags[2]}"
done
jq -n --arg p "$cloudsql_pw" '{user: "recall", password: $p}' >"$fake/secret.$inst-login.json"
jq -n --arg p "other-$other" '{user: "other", password: $p}' >"$fake/secret.$other-login.json"
# The psql reference takes its DSN as COPY_DSN, the run in its env and its options and depths as
# psql -v after the script; the Go test takes its DSN as DISPATCH_BENCH_DATABASE_URL and its flags.
local -a psql_args=(--check-dsn-env COPY_DSN --check-env COPY_HOST=10.9.8.7 --check-env PROD_ADDRESS=10.0.0.9 --check-env "HEAD_SHA=$head_sha"
  --check-env "MAIN_SHA=$main_sha" --check-env COPY_MULTIPLE=10 --check-arg -v --check-arg issue_l=64 --check-arg -vissue_d=400
  --check-arg -v --check-arg ask_one=32 --check-arg -v --check-arg sessions=4)
local -a go_args=(--check-dsn-env DISPATCH_BENCH_DATABASE_URL --check-arg '-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$' --check-arg -test.timeout=150m)
# recall_lines FORM VARIANT EXIT: what the check prints after its progress, in the psql reference's
# form (psql, the lines of its section 4) or the Go test's (go): the verdict VARIANT (pass, miss,
# no_proof or invalid, or maybe, a word that is none of them); none, an error and no verdict, as a
# psql that stops prints; refused, an input refusal, and refused-late, one after the M line; head,
# an M line naming another head; depth, a reading at a depth other than the one passed; two-pass
# and pass-miss, two verdict lines (V|pass twice, V|pass then V|miss); stopped, a setup stop (its
# STOPPED|not_ready line and the E line with the check's version), and exit4, that E line alone;
# empty, nothing.
recall_lines() {
  local verdict=$2 second="" m_head=$head_sha one=32
  case $2 in
    empty) return 0 ;;
    head) m_head=$(printf 'c%.0s' {1..40}) verdict=pass ;;
    depth) one=40 verdict=pass ;;
    two-pass) verdict=pass second=pass ;;
    pass-miss) verdict=pass second=miss ;;
  esac
  if [ "$1" = go ]; then
    # The test binary prints the psql reference's lines among its own; gopass, its own alone.
    printf '%s\n' '=== RUN   TestEachKindsMeaningWalkKeepsTheExactTopHundred'
    [ "$2" = gopass ] || recall_lines psql "$2" "$3"
    printf '%s\n' '--- PASS: TestEachKindsMeaningWalkKeepsTheExactTopHundred (812.00s)' PASS
  elif [ "$2" = none ]; then
    printf '%s\n' 'psql:/etc/recall/meaning-recall-check.sql:41: ERROR:  relation "meaning_vectors" does not exist' "E|wall_seconds|3|exit|$3"
  elif [ "$2" = refused ]; then
    printf '%s\n' 'REFUSED|input|issue_x' "E|wall_seconds|1|exit|$3"
  elif [ "$2" = refused-late ]; then
    printf '%s\n' "M|head|$head_sha|main|$main_sha|multiple|10" 'REFUSED|input|Frozen_At' "E|wall_seconds|1|exit|$3"
  elif [ "$2" = stopped ]; then
    printf '%s\n' "STOPPED|not_ready|$stop_what" "E|wall_seconds|12|exit|$3|version|$check_version"
  elif [ "$2" = exit4 ]; then
    printf '%s\n' "E|wall_seconds|12|exit|$3|version|$check_version"
  else
    printf '%s\n' 'P|0|issue:none:every,ask_part:none:one' "M|head|$m_head|main|$main_sha|multiple|10" 'N|issue|52000' \
      'K|issue|none|every|64|400|100|5000|12|3|0|0|12|0|20|20|0.9950|0.9600|halving_2|32|200|100|0.9600|0.8800|pass' \
      "K|ask_part|none|one|$one|$one|100|6590|4|1|0|0|4|0|20|20|1|0.9900|noshort|16|16|100|0.9700|0.9000|pass" \
      'D|issue|none|every|halving_2|32|200|100|20|0.9600|0.8800|missed' 'T|total|812' "V|$verdict" ${second:+"V|$second"} "E|wall_seconds|812|exit|$3"
  fi
}
# recall_fixture FILE FORM VARIANT EXIT: a check at FILE that, where its DSN env is the instance's
# DSN in the shape replay's form, no part of the DSN is beside it and its args are --check-arg's
# (and, in the psql form, its env is --check-env's and both .sql files are beside it), prints 250
# lines of progress (none for empty) and recall_lines FORM VARIANT EXIT, then exits EXIT; else it
# exits 97 naming what it missed. recall_log FORM VARIANT EXIT: that output.
recall_fixture() {
  local dsn_env=COPY_DSN args="-v issue_l=64 -vissue_d=400 -v ask_one=32 -v sessions=4" lines
  [ "$2" = psql ] || dsn_env=DISPATCH_BENCH_DATABASE_URL args='-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$ -test.timeout=150m'
  lines=$(recall_lines "$2" "$3" "$4")
  mkdir -p "${1%/*}"
  {
    printf '#!/usr/bin/env bash\n'
    printf 'want=%q dsn_env=%q args=%q env=%q\n' "$want_dsn" "$dsn_env" "$args" "10.9.8.7 10.0.0.9 $head_sha $main_sha 10"
    printf '%s\n' '[ "${!dsn_env-}" = "$want" ] || { echo "recall: $dsn_env is not the DSN of the instance"; exit 97; }' \
      '[ -z "${DSN_HOST+x}${DSN_PORT+x}${DSN_USER+x}${DSN_PASSWORD+x}" ] || { echo "recall: a part of the DSN is in the env beside $dsn_env"; exit 97; }' \
      '[ "$*" = "$args" ] || { echo "recall: the args are not those given: $*"; exit 97; }'
    [ "$2" != psql ] || printf '%s\n' \
      '[ "${COPY_HOST-} ${PROD_ADDRESS-} ${HEAD_SHA-} ${MAIN_SHA-} ${COPY_MULTIPLE-}" = "$env" ] || { echo "recall: the env is not the one given"; exit 97; }' \
      'here=$(cd "$(dirname "$0")" && pwd)' \
      '[ -f "$here/meaning-recall-check.sql" ] && [ -f "$here/meaning-recall-worker.sql" ] || { echo "recall: the .sql files are not beside the script"; exit 97; }'
    [ "$3" = empty ] || printf '%s\n' 'for i in $(seq 1 250); do echo "recall line $i"; done'
    [ -z "$lines" ] || printf "cat <<'LINES'\n%s\nLINES\n" "$lines"
    printf 'exit %s\n' "$4"
  } >"$1"
}
recall_log() { { [ "$2" = empty ] || seq -f 'recall line %g' 1 250; recall_lines "$@"; }; }
mkdir -p "${check_sql%/*}" "${dup_sql%/*}"
printf 'select 1;\n' >"$check_sql"
printf 'select 2;\n' >"$worker_sql"
printf 'select 3;\n' >"$dup_sql"
recall_fixture "$check_sh" psql pass 0
recall_fixture "$binary" go pass 0
# framed NAME: the file NAME the command's output frames under the run's name, reassembled where its
# header's byte count and sha256 hold, else nothing.
framed() {
  local head got
  head=$(awk -v r="$run" -v n="$1" '$1 == "loadtest-file" && $2 == r && $3 == n && $4 == "begin" { print $5, $6 }' "$tmp/out")
  awk -v r="$run" -v n="$1" '$1 == "loadtest-file" && $2 == r && $3 == n && $4 ~ /^[0-9]+\/[0-9]+$/ { print $5 }' "$tmp/out" | base64 -d >"$tmp/framed" || return 0
  got="$(stat -c %s "$tmp/framed") $(sha256sum <"$tmp/framed" | cut -d' ' -f1)"
  [ -z "$head" ] || [ "$head" != "$got" ] || cat -- "$tmp/framed"
}
# created_doc KIND NAME: the object of KIND and NAME the fake created, as JSON.
created_doc() {
  PATH=$real_path python3 -c 'import sys,yaml,json
for d in yaml.safe_load_all(open(sys.argv[1])):
    if d and d.get("kind") == sys.argv[2] and d["metadata"]["name"] == sys.argv[3]: print(json.dumps(d))' "$fake/created.yaml" "$1" "$2"
}

# Each refusal comes before any Job: another instance's line among them, whose DSN the Job would
# take, a binary run with no commit, and a check given no deadline.
local i_ok="--instance $inst --instance-file $inst_file" c_ok="--command-file $check_sh --check-commit $head_sha --deadline 45m"
for bad in "--instance-file $inst_file $c_ok|--instance NAME is required" \
  "--instance Bad_Name --instance-file $inst_file $c_ok|--instance 'Bad_Name' is not" \
  "--instance $inst $c_ok|--instance-file FILE is required" \
  "--instance $inst --instance-file $tmp/none.json $c_ok|--instance-file '$tmp/none.json' is not a file" \
  "--instance $inst --instance-file $other_file $c_ok|--instance-file '$other_file' is not the tool's instance line of $inst" \
  "$i_ok --check-commit $head_sha --deadline 45m|--check-binary FILE or --command-file FILE is required" \
  "$i_ok --check-binary $binary $c_ok|--check-binary and --command-file are two checks" \
  "$i_ok --check-binary $tmp/none --check-commit $head_sha --deadline 45m|--check-binary '$tmp/none' is not a file" \
  "$i_ok --check-binary $binary --check-input $check_sql --check-commit $head_sha --deadline 45m|--check-input goes with --command-file" \
  "$i_ok --check-binary $binary --deadline 45m|--check-commit SHA is required" \
  "$i_ok --command-file $check_sh --deadline 45m|--check-commit SHA is required" \
  "$i_ok --command-file $check_sh --check-commit abc --deadline 45m|--check-commit 'abc' is not" \
  "$i_ok --command-file $tmp/none.sh --check-commit $head_sha --deadline 45m|--command-file '$tmp/none.sh' is not a file" \
  "$i_ok $c_ok --check-input $tmp/none.sql|--check-input '$tmp/none.sql' is not a file" \
  "$i_ok $c_ok --check-input $check_sql --check-input $dup_sql|are named meaning-recall-check.sql" \
  "$i_ok $c_ok --check-dsn-env 9X|--check-dsn-env '9X' is not" \
  "$i_ok $c_ok --check-env NOVALUE|--check-env 'NOVALUE' is not NAME=VALUE" \
  "$i_ok $c_ok --check-dsn-env COPY_DSN --check-env COPY_DSN=x|--check-env COPY_DSN is the DSN's name" \
  "$i_ok $c_ok --check-env A=1 --check-env A=2|--check-env gives A twice" \
  "$i_ok --command-file $check_sh --check-commit $head_sha|--deadline D is required" \
  "$i_ok --command-file $check_sh --check-commit $head_sha --deadline 1h30m|--deadline '1h30m' is not" \
  "$i_ok $c_ok --dry-run --ready-max 5m|--ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips" \
  "$i_ok $c_ok --ready-max 1h30m|--ready-max '1h30m' is not" \
  "$i_ok $c_ok --image not-a-digest|--image 'not-a-digest' is not" \
  "$i_ok $c_ok extra|no positional arguments"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster recall --namespace "$ns" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "recall took '${bad%%|*}': $(cat "$tmp/out")"
done
read -r -a flags <<<"$i_ok $c_ok"
run_cluster recall --namespace "$ns" "${flags[@]}" --check-arg $'-v\nsessions=4'
{ ((RC != 0)) && grep -qF -- 'holds a line break' "$tmp/out"; } || fail "recall took a --check-arg holding a line break: $(cat "$tmp/out")"
LOADTEST_RUN_NAME='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--name RUN is required' "$tmp/out"; } || fail "recall took no run name: $(cat "$tmp/out")"
LOADTEST_IMAGE='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- '--image REF@sha256:DIGEST is required' "$tmp/out"; } || fail "recall took no image: $(cat "$tmp/out")"
LOADTEST_CLUSTER_IN_CLUSTER='' LOADTEST_CLUSTER_LOADGEN='' run_cluster recall --namespace "$ns" "${flags[@]}"
{ ((RC != 0)) && grep -qF -- 'LOADTEST_CLUSTER_LOADGEN' "$tmp/out"; } || fail "recall took no loadgen outside in-cluster mode: $(cat "$tmp/out")"
no_create || fail "a refused recall created something"

# The psql reference that passes, given a deadline over two hours: the script in a Job of its own
# with the instance's DSN alone under COPY_DSN, beside its two .sql files under their own names, its
# args after it and its env; recall reads the Job's log and its end, deletes the Job and the
# ConfigMap, and frames recall.json and recall.log under the run's name.
run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 150m "${psql_args[@]}"
((RC == 0)) || fail "recall exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
[[ $job =~ ^recall-[0-9a-f]{8}$ && $cm == "$job-command" ]] || fail "the recall Job and its ConfigMap are not recall-<4 random bytes> and its -command: $(cat "$fake/recall-events")"
grep -qxF "  name: $run-$job" "$fake/named.yaml" || fail "the recall Job does not take the run's prefix $run-"
doc=$(doc_of Job "$job" "$fake/created.yaml" | PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(sys.stdin)))') ||
  fail "the recall Job is not YAML: $(cat "$fake/created.yaml")"
jq -e --arg img "$image" --arg cm "$cm" --arg s "$inst-login" '.spec.template.spec as $p | $p.containers[0] as $c
  | .spec.backoffLimit == 0 and .spec.activeDeadlineSeconds == 10800 and $c.image == $img and $p.restartPolicy == "Never"
  and $p.automountServiceAccountToken == false and ($p | has("serviceAccountName") | not)
  and .spec.template.metadata.annotations["cluster-autoscaler.kubernetes.io/safe-to-evict"] == "false"
  and ([$c.env[] | .valueFrom.secretKeyRef.name // empty] | unique) == [$s]
  and ([$c.env[] | select(.value != null) | {(.name): .value}] | add) == {DSN_HOST: "10.9.8.7", DSN_PORT: "5432"}
  and $p.volumes == [{name: "command", configMap: {name: $cm}}, {name: "check", emptyDir: {}}]' <<<"$doc" >/dev/null ||
  fail "the recall Job is not one pod of --image, backoffLimit 0, --deadline's 9000 s and --ready-max's default 1800 s, no ServiceAccount token, the instance's address and login Secret alone, the check's ConfigMap and its /work/check: $doc"
jq -e --arg sh "$(cat "$check_sh")" --arg env "$(printf 'COPY_HOST=10.9.8.7\nPROD_ADDRESS=10.0.0.9\nHEAD_SHA=%s\nMAIN_SHA=%s\nCOPY_MULTIPLE=10' "$head_sha" "$main_sha")" \
  '(.data | del(.["recall.ready"])) == {"meaning-recall-check.sh": ($sh + "\n"), "meaning-recall-check.sql": "select 1;\n", "meaning-recall-worker.sql": "select 2;\n",
  "recall.args": "-v\nissue_l=64\n-vissue_d=400\n-v\nask_one=32\n-v\nsessions=4\n", "recall.env": ($env + "\n")}
  and (.data["recall.ready"] | startswith("max=1800\n"))' <<<"$(created_doc ConfigMap "$cm")" >/dev/null ||
  fail "the check's ConfigMap does not hold the script and each --check-input under its own name, the args and env a line each, and the readiness wait at --ready-max's default 1800 s: $(created_doc ConfigMap "$cm")"
in_order "configmap=$(awk -v c="$cm" '$1 == "create" && $3 == c { print $4 }' "$fake/recall-events")" \
  "job=$(awk -v j="$job" '$1 == "create" && $3 == j { print $4 }' "$fake/recall-events")" "log=$(kline "logs job/$run-$job")" \
  "delete=$(awk -v j="$job" '$1 == "delete" && $2 == "job" && $3 == j { print $4 }' "$fake/recall-events")"
grep -qE "^delete configmap $cm " "$fake/recall-events" || fail "recall did not delete the check's ConfigMap: $(cat "$fake/recall-events")"
want_log=$(recall_log psql pass 0)
# The waited seconds may be above 0: the first read itself may take the clock into the next second.
[ "$(framed recall.log | sed 1d)" = "$want_log" ] && [[ $(framed recall.log | head -n1) =~ ^WAIT\|ready\|[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z\|[0-9]$ ]] ||
  fail "recall did not frame the readiness wait's line and then the check's whole output as recall.log under $run: $(grep -c '^loadtest-file' "$tmp/out") framed lines, the first $(framed recall.log | head -n1)"
[ "$(cat "$fake/recall-ready-polls" 2>/dev/null)" = 1 ] && grep -qx 'order by 1, 3, 4 login=env' "$fake/psql-runs" ||
  fail "the pod did not read the copy's readiness once, with the instance's login in psql's env alone: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, $(tail -n 3 "$fake/psql-runs" 2>/dev/null)"
rec=$(framed recall.json)
jq -e --arg i "$inst" --arg sha "$(sha256sum <"$check_sh" | cut -d' ' -f1)" --arg c "$head_sha" --arg m "$main_sha" \
  --arg s1 "$(sha256sum <"$check_sql" | cut -d' ' -f1)" --arg s2 "$(sha256sum <"$worker_sql" | cut -d' ' -f1)" --arg log "$want_log" '
  .instance == $i and .command_sha256 == $sha and .exit_status == 0 and (has("passed") | not)
  and .check == {kind: "psql", sha256: $sha, server_commit: $c, inputs: [{name: "meaning-recall-check.sql", sha256: $s1}, {name: "meaning-recall-worker.sql", sha256: $s2}]}
  and .outcome == "pass" and .reason == null and .verdict == "pass" and .depths_passed == {issue_l: 64, issue_d: 400, ask_one: 32}
  and .m == {head: $c, main: $m, multiple: 10}
  and .readings[0] == {kind: "issue", case: "none", form: "every", l: 64, d: 400, ef_search: 100, crossover: 5000, slices_walked: 12, slices_exact: 3,
    walked_without_graph: 0, graphs_not_as_specified: 0, slices_reading_graph: 12, default_rows: 0, queries: 20, queries_walked: 20, mean: 0.995,
    lowest: 0.96, control: "halving_2", ctl_l: 32, ctl_d: 200, ctl_ef_search: 100, ctl_mean: 0.96, ctl_lowest: 0.88, verdict: "pass"}
  and (.readings | length) == 2 and .readings[1].kind == "ask_part" and .readings[1].walked_without_graph == 0 and .readings[1].graphs_not_as_specified == 0
  and .controls == [{kind: "issue", case: "none", form: "every", control: "halving_2", l: 32, d: 200, ef_search: 100, queries: 20, mean: 0.96, lowest: 0.88, floor: "missed"}]
  and .wrapper == {wall_seconds: 812, exit: 0} and .errors == [] and .unparsed == [] and .post == ($log | split("\n"))
  and .refused_input == null and .not_ready == null and (.ready_at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$")) and .ready_waited_s < 30
  and ([.started_at, .ended_at] | all(test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))) and .took_s >= 0
  and .took_s == ((.ended_at | fromdateiso8601) - (.started_at | fromdateiso8601))
  and (.output_tail | length) == 200 and .output_tail[-1] == "E|wall_seconds|812|exit|0"' <<<"$rec" >/dev/null ||
  fail "recall.json does not record the instance, the script, its files and commit, exit 0, outcome pass from V|pass, the depths passed, the M line, each K and D line by its fields, the E line, the whole output to post and its last 200 lines: $rec"
cmp -s <(jq -S . <<<"$rec") <(jq -S . "$LOADTEST_CLUSTER_ROOT/recall/$run-$job/recall.json") || fail "recall did not keep recall.json in CLUSTER_ROOT/recall/$run-$job"
! compgen -G "$fake/*lock.json" >/dev/null || fail "recall took a lock"
! grep -qF -- "$cloudsql_pw" "$fake/kubectl.log" "$fake/kubectl-calls.log" "$fake/created.yaml" "$fake/psql-runs" "$tmp/out" ||
  fail "the instance's password is on a command line, in a manifest or in the Job's log"

# On a counted copy the readiness wait found the copy ready, so a setup stop there is no result; only
# a dry run's is setup_stop.
for spec in "miss 0 miss" "no_proof 0 control_never_falls" "invalid 0 invalid" "none 3 no_result" "head 0 no_result" "depth 0 no_result" "empty 0 no_result" \
  "refused 3 no_result" "refused-late 3 no_result" "two-pass 0 no_result" "pass-miss 0 no_result" "maybe 0 no_result" \
  "stopped 4 setup_stop dry" "stopped 4 no_result" "exit4 4 no_result dry"; do
  read -r variant code want dry <<<"$spec"
  recall_fixture "$tmp/recall-$variant/meaning-recall-check.sh" psql "$variant" "$code"
  : >"$fake/recall-events"
  run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$tmp/recall-$variant/meaning-recall-check.sh" \
    --check-input "$check_sql" --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m ${dry:+"--dry-run"} "${psql_args[@]}"
  ((RC == 0)) || fail "recall of a check that ends $variant exited $RC: $(cat "$tmp/out")"
  rec=$(framed recall.json)
  jq -e --arg w "$want" --argjson x "$code" --arg v "$variant" --arg dry "$dry" --arg stop "$stop_what" --arg e4 "E|wall_seconds|12|exit|4|version|$check_version" \
    --arg ver "$check_version" '.outcome == $w and .exit_status == $x
    and (if $v == "none" then .reason == "the check exited 3" and .verdict == null and .readings == []
           and .post == ["psql:/etc/recall/meaning-recall-check.sql:41: ERROR:  relation \"meaning_vectors\" does not exist", "E|wall_seconds|3|exit|3"]
           and .errors == [.post[0]]
         elif $v == "head" then (.reason | test("^its M line is not the run the check was given: head c{40} where a{40} was given$"))
         elif $v == "depth" then .reason == "readings at depths other than those passed: ask_part none one at L 40, D 40"
         elif $v == "empty" then .reason == "no M line names the head, main and multiple the check ran with" and .post == []
           and (.output_tail | length) == 1 and (.output_tail[0] | startswith("WAIT|ready|"))
         elif $v == "refused" then .reason == "the check exited 3" and .refused_input == "issue_x" and .unparsed == []
         elif $v == "refused-late" then .reason == "the check exited 3" and .refused_input == "Frozen_At" and .unparsed == []
         elif $v == "two-pass" or $v == "pass-miss" then .reason == "2 verdict lines, where the check prints one" and .verdict == null and (.readings | length) == 2
         elif $v == "maybe" then .reason == "the verdict \"maybe\" is none of pass, miss, no_proof and invalid" and .verdict == "maybe" and (.readings | length) == 2
         elif $v == "stopped" and $dry != "" then .reason == null and .not_ready == $stop and .verdict == null and .post == [$e4]
           and .wrapper == {wall_seconds: 12, exit: 4, version: $ver} and .unparsed == [] and .ready_at == null and .ready_waited_s == null
         elif $v == "stopped" then .reason == ("the check stopped at setup on a copy the readiness wait found ready: STOPPED|not_ready|" + $stop)
           and .not_ready == $stop and .post == [$e4] and .unparsed == [] and .ready_waited_s < 30
         elif $v == "exit4" then .reason == "the check exited 4 with 0 STOPPED|not_ready lines, where its setup stop prints one" and .not_ready == null
           and .post == [$e4]
         else .reason == null and .verdict == $v and (.readings | length) == 2 end)' <<<"$rec" >/dev/null ||
    fail "recall.json of a check that ends $variant (exit $code${dry:+, a dry run}) does not record the outcome $want: $rec"
  grep -qE '^delete job recall-' "$fake/recall-events" || fail "recall kept the Job of a check that ends $variant"
done

# The Go test's binary: the pod waits for it, recall copies it in once the pod runs, checks its
# sha256 there and marks it ready, and the pod runs it with its flags after it and the instance's
# DSN alone under DISPATCH_BENCH_DATABASE_URL; its lines are the Go test's.
: >"$fake/recall-events"
run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$binary" --check-commit "$head_sha" \
  --deadline 31m "${go_args[@]}"
((RC == 0)) || fail "recall of a binary exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
in_order "job=$(awk -v j="$job" '$1 == "create" && $3 == j { print $4 }' "$fake/recall-events")" \
  "cp=$(kline "cp $binary $job-r8m2c:/work/check/recall.test -c recall")" \
  "ready=$(kline "exec $job-r8m2c -c recall -- /bin/sh -c echo '$(sha256sum <"$binary" | cut -d' ' -f1)  /work/check/recall.test' | sha256sum -c --status && chmod 0755 /work/check/recall.test && touch /work/check/ready")" \
  "log=$(kline "logs job/$run-$job")"
jq -e '(.data | del(.["recall.ready"])) == {"recall.args": "-test.run=^TestEachKindsMeaningWalkKeepsTheExactTopHundred$\n-test.timeout=150m\n", "recall.env": ""}
  and (.data["recall.ready"] | startswith("max=1800\n"))' <<<"$(created_doc ConfigMap "$cm")" >/dev/null ||
  fail "the binary's ConfigMap does not hold its args a line each, no env and the readiness wait: $(created_doc ConfigMap "$cm")"
[ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 3660 ] ||
  fail "the binary's Job does not take --deadline's 1860 s and --ready-max's default 1800 s"
[ "$(framed recall.log | sed 1d)" = "$(recall_log go pass 0)" ] && [[ $(framed recall.log | head -n1) == "WAIT|ready|"* ]] ||
  fail "recall did not frame the readiness wait's line and the binary's whole output as recall.log"
rec=$(framed recall.json)
jq -e --arg sha "$(sha256sum <"$binary" | cut -d' ' -f1)" --arg c "$head_sha" '.check == {kind: "binary", sha256: $sha, server_commit: $c, inputs: []}
  and .command_sha256 == null and .exit_status == 0 and .outcome == "pass" and .verdict == "pass" and .depths_passed == {}
  and (.readings | length) == 2 and .readings[0].kind == "issue" and .controls[0].floor == "missed" and .m.multiple == 10 and .unparsed == []' <<<"$rec" >/dev/null ||
  fail "recall.json of the binary does not record it, its commit and the readings, control and verdict of its section 4 lines: $rec"
# A binary that prints the Go test's own PASS and no verdict line judged nothing.
recall_fixture "$tmp/recall-gopass/recall-test" go gopass 0
run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$tmp/recall-gopass/recall-test" \
  --check-commit "$head_sha" --deadline 31m "${go_args[@]}"
{ ((RC == 0)) && jq -e '.outcome == "no_result" and .exit_status == 0 and .verdict == null' <<<"$(framed recall.json)" >/dev/null; } ||
  fail "a binary that printed --- PASS and no verdict line was not recorded as no result (exit $RC): $(framed recall.json)"
# A copy that fails stops recall before the binary runs: no check, the Job and the ConfigMap deleted.
: >"$fake/recall-events"
FAKE_RECALL_CP_FAIL=1 run_cluster_fake_clock recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --check-binary "$binary" \
  --check-commit "$head_sha" --deadline 31m "${go_args[@]}"
{ ((RC == 1)) && grep -qF "copying the check's binary $binary into the Job" "$tmp/out"; } || fail "recall whose copy failed exited $RC or did not say so: $(cat "$tmp/out")"
! grep -q '^loadtest-file ' "$tmp/out" || fail "recall framed a file of a binary it did not copy in"
grep -qE '^delete job recall-' "$fake/recall-events" && grep -qE '^delete configmap recall-' "$fake/recall-events" ||
  fail "recall kept the Job or the ConfigMap of a binary it did not copy in: $(cat "$fake/recall-events")"

# A Job cut at its deadline (its pod never started: the instance's login Secret is not there) is
# recorded as no result, with no exit status, and the Job and the ConfigMap are deleted.
: >"$fake/recall-events"
run_cluster recall --namespace "$ns" --instance "$lost" --instance-file "$lost_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m "${psql_args[@]}"
((RC == 0)) || fail "recall of a Job cut at its deadline exited $RC: $(cat "$tmp/out")"
jq -e '.outcome == "no_result" and .reason == "the Job was cut at its deadline" and .exit_status == null and .took_s == null and .post == []' <<<"$(framed recall.json)" >/dev/null ||
  fail "recall.json of a Job cut at its deadline does not record no result: $(framed recall.json)"
grep -qE '^delete job recall-' "$fake/recall-events" && grep -qE '^delete configmap recall-' "$fake/recall-events" ||
  fail "recall kept the Job or the ConfigMap of a Job cut at its deadline: $(cat "$fake/recall-events")"

# polls2: the fill done at the third read; fill: never done; same-name: an index under the name
# Postgres gives (project_key, kind, issue_key) on other columns, and no index on those columns.
local same_name=$tmp/recall-indexes-same-name
printf '%s\n' 'key|issues|issues_project_key_status_idx|1|project_key' 'key|issues|issues_project_key_status_idx|2|status' \
  'key|search_items|search_items_project_key_kind_expr_idx|1|project_key' 'key|search_items|search_items_project_key_kind_expr_idx|2|kind' \
  "key|search_items|search_items_project_key_kind_expr_idx|3|(author ->> 'id'::text)" \
  'key|search_items|search_items_project_key_kind_issue_key_idx|1|project_key' 'key|search_items|search_items_project_key_kind_issue_key_idx|2|kind' \
  'key|search_items|search_items_project_key_kind_issue_key_idx|3|status' \
  'key|search_items|search_items_project_key_kind_written_at_idx|1|project_key' 'key|search_items|search_items_project_key_kind_written_at_idx|2|kind' \
  'key|search_items|search_items_project_key_kind_written_at_idx|3|written_at' >"$same_name"
for spec in "polls2 2 pass" "fill 1000 search_items_fill" "same-name 0 $stop_what"; do
  read -r variant code want <<<"$spec"
  rm -f -- "$fake/recall-ready-polls" "$fake/recall-indexes" "$fake/naps.log"
  [ "$variant" != same-name ] || cp -- "$same_name" "$fake/recall-indexes"
  : >"$fake/recall-events"
  FAKE_RECALL_FILL_POLLS=$code run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" \
    --check-input "$check_sql" --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m --ready-max 1m "${psql_args[@]}"
  ((RC == 0)) || fail "recall whose copy is ready as $variant exited $RC: $(cat "$tmp/out")"
  job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
  [ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 2760 ] ||
    fail "the Job of a check whose copy is ready as $variant does not take --deadline's 2700 s and --ready-max's 60 s"
  [ "$(cat "$fake/recall-ready-polls" 2>/dev/null)" = 3 ] && [ "$(grep -c ' 30$' "$fake/naps.log" 2>/dev/null)" = 2 ] ||
    fail "the pod did not read the copy's readiness three times, 30 s apart, as $variant: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, naps $(cat "$fake/naps.log" 2>/dev/null)"
  rec=$(framed recall.json)
  if [ "$variant" = polls2 ]; then
    [ "$(framed recall.log | sed 1d)" = "$want_log" ] && [[ $(framed recall.log | head -n1) == "WAIT|ready|"*"|60" ]] &&
      jq -e '.outcome == "pass" and .not_ready == null and (.ready_at | type) == "string" and .ready_waited_s == 60' <<<"$rec" >/dev/null ||
      fail "the check did not run once its copy was ready at the third read, 60 s in: $(framed recall.log | head -n1) $rec"
  else
    [ "$(framed recall.log)" = "WAIT|not_ready|$want|60" ] &&
      jq -e --arg w "$want" '.outcome == "no_result" and .reason == "not ready after 1m" and .not_ready == $w and .ready_at == null
        and .ready_waited_s == 60 and .exit_status == 124 and .verdict == null and .post == []' <<<"$rec" >/dev/null ||
      fail "a copy not ready as $variant within --ready-max did not end with no check run, not ready after 1m, naming $want: $(framed recall.log) $rec"
  fi
done

# A dry run skips the wait: its setup stop is the reading.
rm -f -- "$fake/recall-ready-polls" "$fake/recall-indexes"
: >"$fake/recall-events"
run_cluster recall --namespace "$ns" --instance "$inst" --instance-file "$inst_file" --command-file "$check_sh" --check-input "$check_sql" \
  --check-input "$worker_sql" --check-commit "$head_sha" --deadline 45m --dry-run "${psql_args[@]}"
((RC == 0)) || fail "recall --dry-run exited $RC: $(cat "$tmp/out")"
job=$(awk '$1 == "create" && $2 == "job" { print $3; exit }' "$fake/recall-events")
cm=$(awk '$1 == "create" && $2 == "configmap" { print $3; exit }' "$fake/recall-events")
[ "$(doc_of Job "$job" "$fake/created.yaml" | awk '$1 == "activeDeadlineSeconds:" { print $2 }')" = 2700 ] &&
  jq -e '.data | has("recall.ready") | not' <<<"$(created_doc ConfigMap "$cm")" >/dev/null && [ ! -e "$fake/recall-ready-polls" ] &&
  [ "$(framed recall.log)" = "$want_log" ] &&
  jq -e '.outcome == "pass" and .ready_at == null and .ready_waited_s == null and .not_ready == null' <<<"$(framed recall.json)" >/dev/null ||
  fail "recall --dry-run waited for the copy, or its Job is not bound by --deadline's 2700 s alone: $(cat "$fake/recall-ready-polls" 2>/dev/null) reads, $(framed recall.json)"
pass "recall runs the recall check in a Job of its own (the run's prefix, recall-<4 random bytes>, one pod of --image, backoffLimit 0, --deadline over two hours and --ready-max) with no ServiceAccount token and the instance's DSN alone under --check-dsn-env: the psql reference beside its --check-input files under their own names with its args and env, or a test binary the pod waits for until recall has copied it in and checked its sha256; a counted check starts only once the pod, with the instance's login in psql's env, reads every 30 s the fill done and each pass index by its key columns, never its name, and a copy not ready within --ready-max runs no check; a --dry-run skips the wait; it frames recall.json (the check's kind, sha256, commit and files, the depths passed, the outcome from the one verdict line, setup_stop for a dry run's setup stop, no result with its reason for a non-zero exit, a counted copy's setup stop, another head, another depth, no verdict, two verdict lines, a verdict word other than the four, a copy not ready or a cut Job, not_ready, ready_at and ready_waited_s, each M, K, D and E line by its fields, the error lines and what to post) and recall.log under the run's name, takes no lock and puts the password on no command line; each flag, another instance's line, a binary with no commit, a check with no deadline and a dry run given --ready-max among them, is refused before any Job"
}

part_shape_window() {
# ---- the timing that follows a shape's measured window: the window loadgen run opened, not the plan

# A shape with the data cache on replays with -warmup 7200s, -warmup-min 1800s and the runner's
# warmup-done as its -warmup-end-file, so its window opens at the first look that finds the file,
# 1800 s in at the earliest; loadgen run writes meta.json's window as it opens, and before that
# meta.json's window_start is the zero time. On a fake clock that each nap moves, the measured
# replay's timed arm 60 s past --warmup (--kill-at 31m) fires 60 s into the window that opened: the
# file there at the least warm-up opens it early, at 1800 s, and a file that comes later at 2460 s;
# and the window's end, which bounds a prewarm step's graph wait, is that window's.
local open got
for open in 1800 2460; do
  reset_fake
  rm -f -- "$tmp/window-kills" "$tmp/window-naps"
  mkdir -p "$fake/runner/work/steps/shape"
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod
    printf '%s\n' "$clock_start" >"$fake/clock"
    # window_meta: the runner's meta.json as loadgen run writes it: the zero window until the clock
    # reaches the open, then the window that opened then, an hour long.
    window_meta() {
      local s=0001-01-01T00:00:00Z e=0001-01-01T00:00:00Z
      if (($(<"$fake/clock") >= clock_start + open)); then
        s=$(date -u -d "@$((clock_start + open))" +%Y-%m-%dT%H:%M:%S.123456789Z) e=$(date -u -d "@$((clock_start + open + 3600))" +%Y-%m-%dT%H:%M:%S.123456789Z)
      fi
      jq -n --arg st "$(date -u -d "@$clock_start" +%Y-%m-%dT%H:%M:%SZ)" --arg s "$s" --arg e "$e" '{start: $st, window_start: $s, window_end: $e}' \
        >"$fake/runner/work/steps/shape/meta.json"
    }
    now() { printf %s "$(<"$fake/clock")"; }
    sleep() {
      printf '%s\n' "$1" >>"$tmp/window-naps"
      printf '%s\n' "$(($(<"$fake/clock") + $1))" >"$fake/clock"
      window_meta
    }
    replay_arm_kill() { printf '%s\n' "$(now)" >>"$tmp/window-kills"; }
    replay_logs_follow() { :; }
    window_meta
    RUN_DIR=$tmp/root-window/lt-20261222t101010-beef
    OPT=([kill-at]=31m [kill]=dispatch-pod [warmup]=7200s)
    REPLAY_WARMUP_MIN=1800s REPLAY_WARMUP_END_FILE=/work/steps/shape/warmup-done PREWARM_STEP=""
    REPLAY_START_S=$clock_start REPLAY_WINDOW_START_S=$((clock_start + 7200)) REPLAY_WINDOW_END_S=$((clock_start + 7200 + 3600))
    replay_mix_arms_fire shape
    printf '%s %s\n' "$((REPLAY_WINDOW_START_S - clock_start))" "$((REPLAY_WINDOW_END_S - clock_start))"
  ) || fail "the measured replay's timed arms on a window that opened at $open s failed"
  [ "$got" = "$open $((open + 3600))" ] ||
    fail "after the arms the window is '$got' s from the replay's start, not the one that opened, $open to $((open + 3600)), as meta.json gives it"
  [ "$(cat "$tmp/window-kills" 2>/dev/null)" = "$((clock_start + open + 60))" ] ||
    fail "the arm 60 s past --warmup did not fire once, 60 s into the window that opened at $open s: it fired at $(paste -sd' ' "$tmp/window-kills" 2>/dev/null) (the replay started at $clock_start), its naps $(paste -sd' ' "$tmp/window-naps" 2>/dev/null)"
done
pass "with a warm-up that ends at a file, the measured replay's timed arm past --warmup fires that far into the window loadgen run opened, as its meta.json gives it once written, early (the file there at the least warm-up) or later, not into the planned window, and the window's end that bounds a prewarm step's graph wait is that window's"
}

part_shape_past_60() {
# ---- shape's step past 60 minutes: how it ends, on a fake clock --------------------------------------

# The step past 60 minutes may be any prewarm step: the stop step, or a restart other steps follow.
local p60_id p60_out
for p60_id in stop restart; do
  p60_out=$({
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    OPT=([prewarm]=restart,stop,restart:DISPATCH_MEANING_PREWARM_SCOPE=graphs [prewarm-duration]=1m [prewarm-at]=30s [prewarm-past-60]=$p60_id
      [prewarm-past-60-size]=3m [prewarm-scope-bytes]=1 [warmup]=1800s)
    shape_prewarm_opts && echo "taken $SHAPE_PAST_60"
  } 2>&1) || true
  [ "$(tail -n1 <<<"$p60_out")" = "taken $p60_id" ] || fail "shape refused the prewarm step $p60_id as the step past 60 minutes: $p60_out"
done

# The step prewarm-restart-3 past 60 minutes, its replay started at clock_start and its window opened
# 1800 s later (ws), its restart ready 100 s into the window, its graph wait held until the case says
# and each look for its end 120 s apart: the prewarm ends 80 minutes into the window (prewarm-late),
# past --prewarm-duration's hour, and the step ends with it; it ends 20 minutes in (prewarm-early), and
# the step runs on to the hour; its yield file comes 40 minutes in (yield); its fix-room file, where a
# named fix to the recall check would no longer fit after step 5, comes 40 minutes in (fix_room); the
# instance's life, --delete-after less 1800 s, ends 2 hours in (life); or the hub's store watch reads
# a claim past its stop line 50 minutes in (store), which cuts the step and stops nothing of the run.
# Each case gives how the step ended, when (seconds into the window), the graph wait's exit, the
# window's longest length, when it saw a yield and a fix-room file, and its prewarm_steps entry and
# the later steps' skip reason; then its window's end file and its end record.
local kind got rec run_dir want lo want_wrc life entry why step=prewarm-restart-3 job=graphs-warm-prewarm-restart-3 ws=$((clock_start + 1800))
for kind in prewarm-late prewarm-early yield fix_room life store; do
  reset_fake
  run_dir=$tmp/root-past-60/$kind
  rm -rf -- "$run_dir"
  mkdir -p "$run_dir/steps/$step" "$fake/runner/work/steps/$step"
  : >"$fake/runner/work/steps/$step/window-end"
  life=30000
  [ "$kind" != life ] || life=7200
  got=$(
    export FAKE_GRAPH_HOLD=$step
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-past-60 RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    copy_is_ours() { :; }
    printf '%s\n' "$clock_start" >"$fake/clock"
    now() { printf %s "$(<"$fake/clock")"; }
    # Each nap moves the clock, and the case's event comes at the first look at or past its time.
    # The nap runs inside cluster.sh's functions, whose own step and job would hide the part's.
    p60_step=$step p60_job=$job
    sleep() {
      local t=$(($(<"$fake/clock") + $1)) at=$((ws + 4800))
      printf '%s\n' "$t" >"$fake/clock"
      case $kind in
        prewarm-late | prewarm-early)
          [ "$kind" = prewarm-late ] || at=$((ws + 1200))
          if ((t >= at)) && [ -e "$fake/graph-jobs/$p60_job.held" ]; then
            rm -f -- "$fake/graph-jobs/$p60_job.held"
            echo 0 >"$fake/graph-jobs/$p60_job.rc"
          fi
          ;;
        yield) ((t < ws + 2400)) || : >"$fake/runner/work/steps/$p60_step/yield" ;;
        fix_room) ((t < ws + 2400)) || : >"$fake/runner/work/steps/$p60_step/fix-room" ;;
        store) ((t < ws + 3000)) || hub_store_stop nats-0 107374182400 96636764160 ;;
      esac
    }
    GRAPH_BOUNDS=('ask_part>10000' 'comment_block>10000' 'document_block>10000' 'issue>=5100' 'message_block>10000')
    OPT=([warmup]=1800s) PREWARM_STEP=restart-3 SHAPE_PAST_60=restart-3 SHAPE_PREWARM_SECONDS=3600 SHAPE_SCOPE_BYTES=10000000000
    SHAPE_PREWARM_POLL_SECONDS=120 SHAPE_DELETE_AFTER=$(date -u -d "@$((ws + life + 1800))" +%Y-%m-%dT%H:%M:%SZ)
    shape_past_60_plan "$step"
    printf '%s\n' "$((ws + 100))" >"$fake/clock"
    REPLAY_WINDOW_START_S=$ws
    shape_past_60_watch "$step"
    replay_prewarm_rate "$step"
    shape_past_60_end "$step"
    PREWARM_STEPS_JSON='[{"step": "prewarm-restart-3"}]'
    prewarm_cut_record restart-3
    printf '%s\n' "$PREWARM_STEPS_JSON" "${PREWARM_CUT_WHY:-none}"
    printf '%s %s %s %s %s %s\n' "$SHAPE_PAST_60_ENDED" "$(($(<"$fake/clock") - ws))" "$SHAPE_PAST_60_WRC" "$SHAPE_PAST_60_DURATION" \
      "${PREWARM_YIELD_AT:-none}" "${PREWARM_FIX_ROOM_AT:-none}"
  ) || fail "the step past 60 minutes ($kind) failed: $got"
  read -r -a rec <<<"$(tail -n1 <<<"$got")"
  case $kind in
    prewarm-late) want=prewarm_end lo=4800 want_wrc=0 ;;
    prewarm-early) want=prewarm_end lo=3600 want_wrc=0 ;;
    yield | fix_room) want=$kind lo=2400 want_wrc=1 ;;
    life) want=instance_life lo=7200 want_wrc=1 ;;
    store) want=hub_store lo=3000 want_wrc=1 ;;
  esac
  [ "${rec[0]:-}" = "$want" ] && ((${rec[1]:-0} >= lo && ${rec[1]:-0} < lo + 240)) && [ "${rec[2]:-}" = "$want_wrc" ] && [ "${rec[3]:-}" = "${life}s" ] ||
    fail "the step past 60 minutes ($kind) did not end $want within one look of $lo s into its window, its graph wait's exit $want_wrc and its window at most ${life}s: ended, seconds, exit and window '$got'"
  # A fix-room end is its own cut: no yield_at, its fix_room_at, and the later steps skipped naming it.
  entry=$(tail -n3 <<<"$got" | head -n1) why=$(tail -n2 <<<"$got" | head -n1)
  case $kind in
    yield) [[ ${rec[4]:-} == 20* && ${rec[5]:-} == none && $why == *"ended at its yield file: a run waits for this run's place" ]] &&
      jq -e 'length == 1 and (.[0].yield_at | test("^20")) and (.[0] | has("fix_room_at") | not)' <<<"$entry" >/dev/null ;;
    fix_room) [[ ${rec[4]:-} == none && ${rec[5]:-} == 20* && $why == *"ended at its fix-room file: a named fix to the recall check would no longer fit after step 5" ]] &&
      jq -e 'length == 1 and (.[0].fix_room_at | test("^20")) and (.[0] | has("yield_at") | not)' <<<"$entry" >/dev/null ;;
    *) [[ ${rec[4]:-} == none && ${rec[5]:-} == none && $why == none ]] ;;
  esac || fail "the step past 60 minutes ($kind) did not record its cut as its own (yield_at or fix_room_at, and the later steps' skip reason): $got"
  in_order "stale=$(kline "rm -f -- /work/steps/$step/window-end")" "graph-wait=$(kline "$job sh -c")" \
    "window-end=$(kline "touch /work/steps/$step/window-end")"
  [ -e "$fake/runner/work/steps/$step/window-end" ] || fail "the step past 60 minutes ($kind) did not touch its window's end file"
  # shellcheck disable=SC2016 # $e is jq's variable
  jq -e --arg e "$want" '.ended == $e and (.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$"))
    and .bytes_read == 4000000000 and .bytes_left == 6000000000
    and .projected_end == (if $e == "prewarm_end" then null else (.at | fromdateiso8601) + 3000 | todateiso8601 end)' \
    "$fake/runner/work/steps/$step/prewarm-end-restart-3.json" >/dev/null ||
    fail "prewarm-end-restart-3.json ($kind) does not record how the step ended, when, the bytes read and left of the scope and, for a cut, the projected end at the prewarm's rate: $(cat "$fake/runner/work/steps/$step/prewarm-end-restart-3.json" 2>/dev/null)"
  if [ "$want_wrc" = 1 ]; then
    [ "$(cat "$fake/runner-stops" 2>/dev/null)" = "$job" ] || fail "the cut step past 60 minutes ($kind) did not stop its graph wait alone: $(cat "$fake/runner-stops" 2>/dev/null)"
  fi
  if [ "$kind" = store ]; then
    [ ! -e "$run_dir/hub-store-stop.txt" ] && grep -qF "the hub's store watch cut the step $step of run lt-past-60: nats-0's claim holds" "$run_dir/hub-store-cut.txt" ||
      fail "the store watch past its stop line stopped the run, or recorded no cut of the step past 60 minutes: $(cat "$run_dir/hub-store-stop.txt" "$run_dir/hub-store-cut.txt" 2>/dev/null)"
  fi
done

# A prewarm step that is not the step past 60 minutes, prewarm-restart: its replay started at
# clock_start, its restart at --prewarm-at 1800 s, its window ending at 5400 s, each look for its
# yield 120 s apart. The campaign touches its yield file 600 s in, before its restart (before); 2400 s
# in, while its graph wait after the restart runs (graph, the wait from 1900 s); or 2400 s in, while
# its replay runs on after the restart and the graph wait (replay). The step ends within one look:
# its window-end file touched, no restart where none had fired, a graph wait still running stopped.
local ustep=prewarm-restart ujob=graphs-warm-prewarm-restart uat
for kind in before graph replay; do
  reset_fake
  run_dir=$tmp/root-unjudged/$kind
  rm -rf -- "$run_dir" "$tmp/unjudged-arms"
  mkdir -p "$run_dir/steps/$ustep" "$fake/runner/work/steps/$ustep"
  uat=2400
  [ "$kind" != before ] || uat=600
  got=$(
    export FAKE_GRAPH_HOLD=$ustep FAKE_RC_UNTIL_STOP=1
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-unjudged RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    copy_is_ours() { :; }
    printf '%s\n' "$clock_start" >"$fake/clock"
    now() { printf %s "$(<"$fake/clock")"; }
    u_step=$ustep u_at=$((clock_start + uat))
    sleep() {
      local t=$(($(<"$fake/clock") + $1))
      printf '%s\n' "$t" >"$fake/clock"
      ((t < u_at)) || : >"$fake/runner/work/steps/$u_step/yield"
    }
    replay_arm_prewarm() { printf '%s\n' "$(($(now) - clock_start))" >>"$tmp/unjudged-arms"; }
    replay_logs_follow() { :; }
    GRAPH_BOUNDS=('ask_part>10000' 'comment_block>10000' 'document_block>10000' 'issue>=5100' 'message_block>10000')
    OPT=([warmup]=1800s) PREWARM_STEP=restart PREWARM_AT=1800 SHAPE_PAST_60="" SHAPE_PREWARM_POLL_SECONDS=120
    REPLAY_START_S=$clock_start REPLAY_WINDOW_START_S=$((clock_start + 1800)) REPLAY_WINDOW_END_S=$((clock_start + 5400))
    if [ "$kind" = graph ]; then
      printf '%s\n' "$((clock_start + 1900))" >"$fake/clock"
      prewarm_graph_wait "$ustep" 3500
      printf '%s %s\n' "$(($(<"$fake/clock") - clock_start))" "$PREWARM_WRC"
    else
      replay_mix_arms_fire "$ustep"
      printf '%s %s\n' "$(($(<"$fake/clock") - clock_start))" "${PREWARM_YIELD_AT:+yield}"
    fi
  ) || fail "the unjudged prewarm step ($kind) failed: $got"
  got=$(tail -n1 <<<"$got")
  read -r -a rec <<<"$got"
  ((${rec[0]:-0} >= uat && ${rec[0]:-0} < uat + 120)) && [ -e "$fake/runner/work/steps/$ustep/window-end" ] ||
    fail "the unjudged prewarm step ($kind) did not end within one look of its yield at $uat s, touching its window-end file: seconds and end '$got'"
  case $kind in
    before)
      [ "${rec[1]:-}" = yield ] && [ ! -e "$tmp/unjudged-arms" ] ||
        fail "the unjudged prewarm step whose yield came before its restart fired the restart: '$got', arms at $(paste -sd' ' "$tmp/unjudged-arms" 2>/dev/null)"
      ;;
    graph)
      [ "${rec[1]:-}" = 1 ] && [ "$(cat "$fake/runner-stops" 2>/dev/null)" = "$ujob" ] && grep -qF -- " -timeout 3500s " "$fake/runner-starts" ||
        fail "the unjudged prewarm step's graph wait, bound by the rest of its window, was not stopped at the yield with exit 1: '$got', stops $(cat "$fake/runner-stops" 2>/dev/null)"
      ;;
    replay) [ "${rec[1]:-}" = yield ] && [ "$(cat "$tmp/unjudged-arms" 2>/dev/null)" = 1800 ] || fail "the unjudged prewarm step did not fire its restart once at 1800 s and end at its yield: '$got'" ;;
  esac
done

# After the step past 60 minutes, prewarm-restart, ends at the store watch's cut, the stop step after
# it does not run: it is recorded skipped with the cut's sentence.
reset_fake
run_dir=$tmp/root-prewarm-cut
rm -rf -- "$run_dir" "$tmp/prewarm-cut-runs"
mkdir -p "$run_dir"
got=$(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns RUNNER_POD=$runner_pod RUN=lt-prewarm-cut RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
  printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
  shape_prewarm_setting() { :; }
  dispatch_start() { :; }
  shape_past_60_plan() { printf '%s\n' "$1" >"$RUN_DIR/$HUB_STORE_CUT_STEP"; }
  prewarm_window_end() { :; }
  shape_prewarm_report() { :; }
  replay_mix_run() {
    printf '%s\n' "$1" >>"$tmp/prewarm-cut-runs"
    PREWARM_REQUESTED_AT=2026-12-22T10:30:00.000Z SHAPE_PAST_60_ENDED=hub_store
    printf "the hub's store watch cut the step %s of run %s: nats-0's claim holds 91 GiB\n" "$1" "$RUN" >"$RUN_DIR/$HUB_STORE_CUT"
  }
  OPT=([mix]=mix.json [rate-multiple]=10 [session-multiple]=1 [mix-hour]=peak)
  PREWARM_LIST=(restart stop) SHAPE_PAST_60=restart SHAPE_PREWARM_DURATION=1m SHAPE_PAST_60_SIZE_SECONDS=180
  PREWARM_STEPS_JSON='[{"step": "prewarm-restart"}, {"step": "prewarm-stop"}]'
  shape_prewarm
  printf '%s\n' "$PREWARM_STEPS_JSON"
) || fail "the prewarm steps after a cut of the step past 60 minutes failed: $got"
[ "$(cat "$tmp/prewarm-cut-runs" 2>/dev/null)" = prewarm-restart ] &&
  jq -e '.[1].skipped == true and (.[1].skip_reason | test("store watch cut the step prewarm-restart")) and (.[0] | has("skipped") | not)' <<<"$(tail -n1 <<<"$got")" >/dev/null ||
  fail "a prewarm step ran after the store watch cut the step past 60 minutes, or is not recorded skipped with the cut: runs $(paste -sd' ' "$tmp/prewarm-cut-runs" 2>/dev/null), $(tail -n1 <<<"$got")"

# A stop step carries server settings as a restart step does, and the step past 60 minutes may be it;
# with --hub-claim-bytes, which sizes the claims, it takes no --prewarm-past-60-size and holds its
# replay-mix check at --prewarm-duration.
p60_out=$({
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  OPT=([prewarm]=stop:DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3,restart:DISPATCH_MEANING_PREWARM_SCOPE=rerank,restart
    [prewarm-duration]=1m [prewarm-at]=30s [prewarm-past-60]=stop [prewarm-scope-bytes]=1 [warmup]=1800s)
  HUB_CLAIM_BYTES=5000000000
  shape_prewarm_opts && printf '%s|%s|%s|%s|%s\n' "${PREWARM_LIST[*]}" "${PREWARM_KIND[stop]}" "${PREWARM_SETTING[stop]}" "$SHAPE_PAST_60_SIZE_SECONDS" \
    "$(jq -c '.[0]' <<<"$PREWARM_STEPS_JSON")"
} 2>&1) || true
[ "$(tail -n1 <<<"$p60_out")" = 'stop restart restart-2|stop|DISPATCH_MEANING_PREWARM_SCOPE=rerank,DISPATCH_MEANING_PREWARM_SESSIONS=3|60|{"step":"prewarm-stop","kind":"stop","settings":{"DISPATCH_MEANING_PREWARM_SCOPE":"rerank","DISPATCH_MEANING_PREWARM_SESSIONS":"3"}}' ] ||
  fail "shape did not take a stop step with its settings as the step past 60 minutes, or asked --hub-claim-bytes for --prewarm-past-60-size: $p60_out"

# Before a prewarm step that is not the step past 60 minutes, the hub's store left: nats-1 grew from
# 10 GiB to 40 GiB over the hour so far, of a 100 GiB claim whose stop line is 80 GiB. The step's 30
# minutes of warm-up and 60 of window would write 45 GiB more, past the 40 GiB left, so it and the
# step after it are skipped, naming the store (short); at 20 GiB an hour, 30 GiB, they run (room).
local gib=1073741824 store_case
for store_case in short room; do
  reset_fake
  run_dir=$tmp/root-prewarm-store-$store_case
  rm -rf -- "$run_dir" "$tmp/prewarm-store-runs"
  mkdir -p "$run_dir"
  for got in "nats-1 $clock_start 10" "nats-0 $clock_start 1" "nats-1 $((clock_start + 3600)) $([ "$store_case" = short ] && echo 40 || echo 30)" \
    "nats-0 $((clock_start + 3600)) 1"; do
    read -r -a rec <<<"$got"
    jq -nc --arg at "$(date -u -d "@${rec[1]}" +%Y-%m-%dT%H:%M:%SZ)" --arg p "${rec[0]}" --argjson s $((100 * gib)) --argjson u $((rec[2] * gib)) \
      '{at: $at, pod: $p, size_bytes: $s, used_bytes: $u}' >>"$run_dir/hub-store.jsonl"
  done
  got=$(
    # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
    source "$cluster"
    NS=$ns RUNNER_POD=$runner_pod RUN=lt-prewarm-store RUN_DIR=$run_dir CMD=shape STATE=$run_dir/state.json
    printf '{"runner_pod": "%s"}\n' "$runner_pod" >"$STATE"
    shape_prewarm_setting() { :; }
    dispatch_start() { :; }
    shape_past_60_plan() { :; }
    prewarm_window_end() { :; }
    shape_prewarm_report() { :; }
    replay_mix_run() {
      printf '%s\n' "$1" >>"$tmp/prewarm-store-runs"
      PREWARM_REQUESTED_AT=2026-12-22T10:30:00.000Z SHAPE_PAST_60_ENDED=prewarm_end
    }
    OPT=([mix]=mix.json [rate-multiple]=10 [session-multiple]=1 [mix-hour]=peak [warmup]=1800s)
    PREWARM_LIST=(stop restart restart-2) SHAPE_PAST_60=stop SHAPE_PREWARM_DURATION=1h SHAPE_PREWARM_SECONDS=3600 SHAPE_PAST_60_SIZE_SECONDS=3600
    PREWARM_STEPS_JSON='[{"step": "prewarm-stop"}, {"step": "prewarm-restart"}, {"step": "prewarm-restart-2"}]'
    shape_prewarm
    printf '%s\n' "$PREWARM_STEPS_JSON"
  ) || fail "the prewarm steps after the store's reading ($store_case) failed: $got"
  if [ "$store_case" = short ]; then
    [ "$(cat "$tmp/prewarm-store-runs" 2>/dev/null)" = prewarm-stop ] &&
      jq -e --argjson need $((45 * gib)) --argjson room $((40 * gib)) '.[1].skipped == true and .[2].skipped == true
        and (.[1].skip_reason | contains("store left cannot hold the step prewarm-restart: nats-1") and contains("writes \($need) bytes over its 5400 s, and \($room) bytes are left"))
        and .[2].skip_reason == .[1].skip_reason' <<<"$(tail -n1 <<<"$got")" >/dev/null ||
      fail "a prewarm step the hub's store left cannot hold started, or its skip does not name the store: runs $(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null), $(tail -n1 <<<"$got")"
  else
    [ "$(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null)" = "prewarm-stop prewarm-restart prewarm-restart-2" ] ||
      fail "a prewarm step the hub's store left holds was skipped: runs $(paste -sd' ' "$tmp/prewarm-store-runs" 2>/dev/null), $(tail -n1 <<<"$got")"
  fi
done
pass "shape's step past 60 minutes may be any prewarm step (the stop step, or a restart others follow) and ends at the prewarm's end (its graph wait's) once its window has run --prewarm-duration, at its yield file, at the instance's life (--delete-after less 1800 s, its window's longest length) and at the hub's store watch past its stop line, which cuts it and stops nothing of the run; each time it touches its window's end file (a stale one removed before the step), stops a graph wait still running and records how it ended, when, the bytes the prewarm read and left of the scope and, for a cut, the projected end at the prewarm's rate; no prewarm step runs after that cut; and any other prewarm step ends within one look of its yield file, before its restart (which it then never fires), in its graph wait (stopped, exit 1) or while its replay runs on, touching its window-end file"
}

# shellcheck source=packages/envoy/loadtest/cluster/test-standins.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-standins.sh"
# shellcheck source=packages/envoy/loadtest/cluster/test-prewindow.sh disable=SC1091 # followed under shellcheck -x
source "$here/test-prewindow.sh"

"part_${cluster_test_part//-/_}"
part_end_check "$cluster_test_part" "$CLUSTER_TEST_MARK" "$fake"
