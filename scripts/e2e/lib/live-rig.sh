# shellcheck shell=bash disable=SC2154 # root is the caller's (see the header)
# The run a live proof on the daemon's rig makes around its driver
# (packages/daemon/internal/daemon/RIG.md): what lib/live-daemon-proof.sh's run makes, but with the
# Envoy listener release production pins, built from its own commit, the NATS grants production
# renders, and the panes' model the proof asks for. Sourced by the entry script, never run. The
# entry script sets `set -euo pipefail` and root, the checkout it sources this file from, and calls
# live_rig_proof as its last command (lib/run-verdict.sh says why it must be the last).
#
# live_rig_proof LABEL SLUG PATTERN EVIDENCE [EXPECT [MODEL]] runs five checks, each printing
# `== <check>`, what it observed and `ok <check> (<s>s)`. The first that fails prints
# `FAIL <check>: <why>` and ends the run non-zero: exit 2 for an input of the caller's, exit 1 for
# every other failure. A failed proof is printed and kept while teardown still runs, so a driver
# that failed is read for the processes it left too; the run then exits 1. A failed final process
# sweep also makes an otherwise successful run fail, at process-sweep.
#
#   prerequisites   go, git, bun, awk, python3 and loopback test PostgreSQL (LEGION_TEST_PG_DSN);
#                   the named nats-server (LEGION_E2E_NATS_BIN), or the pinned build. Proofs
#                   that start daemon panes also need node_modules, Oh My Pi and model inputs.
#   pinned-listener the two pins of packages/daemon/internal/testenvoy/pinned.go: the listener
#                   production runs (PinnedRelease, PinnedRevision, PinnedImage) and the
#                   envoy-infra release whose grants production's NATS users hold
#                   (PinnedGrantsRelease, PinnedGrantsRevision). Each commit is fetched into a git
#                   repository of the run's own under its work directory (live_rig_fetch) and
#                   checked out there detached, in a directory of its own. The listener is built as
#                   its image's Dockerfile builds it (testenvoy.PinnedBuild): `bun install` and
#                   `bun run gen:go`, which must leave its tracked files as they are, then
#                   `CGO_ENABLED=0 go build` of ./cmd/listener in packages/envoy, stamped with its
#                   commit, whose build information must then name that commit and an unmodified
#                   tree (vcs.revision, vcs.modified), as testenvoy.CheckPinned holds the driver's
#                   listener to. The grants are lib/live-rig-grants.go run in the grants tree's
#                   packages/envoy/infra, which the evidence keeps as grants.json, its `revision`
#                   set to PinnedGrantsRevision. A caller that sets live_rig_render_grants=no before
#                   it calls live_rig_proof (live-rig-smoke.sh's `--leave-out grants`) writes no
#                   grants.json and still names its path to the driver, which then refuses it.
#                   Any grants.json an earlier run left in the evidence is removed before the
#                   build, so the driver reads this run's own or none. Where LIVE_RIG_PREBUILT
#                   names a directory built at the same pins (envoy-listener, grants.json and
#                   driver), the run takes those files without fetching or building them.
#   driver          the daemon package's `-tags e2e` test binary. For a Dispatch case this check
#                   also prepares engine-tap. LIVE_RIG_PREBUILT supplies both binaries when set.
#                   LEGION_E2E_RACE=1 requires a driver built with -race.
#   proof           the driver with PATTERN as -test.run and LIVE_RIG_TEST_TIMEOUT (90m when unset)
#                   as -test.timeout, its environment holding none of the caller's own Envoy,
#                   Dispatch, NATS or Oh My Pi session variables, since this may run inside an
#                   agent's session, and LEGION_E2E_RIG_LEAVE_OUT as the caller set it (empty
#                   runs every part). EXPECT `pass` requires the selected test to pass. A
#                   Dispatch case must also report a passing subtest, unless its entry script
#                   permits an explicit SKIP. EXPECT `fail` requires that the test ran.
#   teardown        after the driver exits, whatever its status: no process of the run is left
#                   (marked_processes, lib/process-tree.sh). It waits up to 10 s for a process the
#                   driver's own cleanup has just signalled to end; one still there then fails the
#                   check, each named (proc_describe), and is ended (stop_marked_processes).
#
# MODEL is the model the proof's panes take their turns from (live_rig_model): `standin`, the
# driver's own scripted stand-in, which needs no key and no base URL; `gateway`, the model gateway
# at LEGION_E2E_MODEL_BASE_URL (an issue pod's ANTHROPIC_BASE_URL when unset), its key named by
# LEGION_E2E_MODEL_KEY_COMMAND (an Oh My Pi `!command` that prints it) or LEGION_E2E_MODEL_KEY_FILE
# (a file that holds it), and the model LEGION_E2E_MODEL (the driver's default when unset); or
# `either` (the default), the gateway when a key is named and the stand-in when none is. The run
# names its choice to the driver in LEGION_E2E_RIG_MODEL, which the driver holds the proof's own
# model to (rigModelFor), so no run passes on a model it did not mean.
#
# Once the transcript runs the run exports LEGION_E2E_RUN, its work directory, so every program it
# execs after carries the run's mark: the driver, and through it the listener, the nats-server and
# every pane (run_marks, lib/process-tree.sh). teardown reads the processes by that mark, and the
# EXIT trap ends every one still alive (stop_marked_processes) before it removes the work directory.
# A failed final sweep is no clean teardown: it makes an otherwise successful run fail.
#
# SLUG names the run's files: the work directory legion-e2e-SLUG.<pid>.* under TMPDIR (or /tmp),
# which holds the run's own git repository and the two trees checked out of it, the listener
# binary, the driver and the driver's own TMPDIR, and is removed on any exit; and the evidence
# directory EVIDENCE, or a fresh legion-e2e-SLUG-evidence.* beside it, which is kept and printed:
# the transcript (transcript.log), the driver's output (proof.log), model.txt (the model the run
# took, and on the gateway its base URL, its model id and whether its key came from a file or a
# command, never the key), listener.txt (both pins, the image, where each commit was fetched from
# and the binary's build information), listener-build.log (every fetch and build of this check),
# grants.json, and what the driver writes beside daemon.log: the daemon's log, the nats-server's
# and each pane's.
#
# Nothing here writes to the checkout's git. A commit the checkout's git holds is fetched from it
# by its path, a fetch that only reads the checkout; every other is fetched from the public
# repository with no credential, since a hosted checkout is one commit deep. Both land in the run's
# own repository, which goes with the work directory.

# shellcheck source-path=SCRIPTDIR source=live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# lib/process-tree.sh holds marked_processes, stop_marked_processes and proc_describe, which
# teardown and the EXIT trap read and end the run's processes with.
# shellcheck source-path=SCRIPTDIR source=process-tree.sh
. "$root/scripts/e2e/lib/process-tree.sh"

# The machine the rig's listener says it serves, which the listener's grant is scoped to.
rig_machine=legion-rig

# The public repository a pinned commit is fetched from when the checkout's git does not hold it.
live_rig_repository=https://github.com/cybermonklabs/legion.git

# Whether pinned-listener renders the grants: `no` leaves grants.json unwritten, for the grants
# control (live-rig-smoke.sh's `--leave-out grants`), which the entry script sets after sourcing
# this file.
live_rig_render_grants=yes

# A Dispatch proof names one subtest and needs no panes. Its entry script can permit that
# subtest to report SKIP when the Dispatch feature it exercises is absent.
live_rig_dispatch_case=''
live_rig_allow_case_skip=no

# live_rig_model MODEL prints the model a run of a proof that asks for MODEL takes, `standin` or
# `gateway`, and refuses with exit 2, the reason on stderr, a MODEL the inputs cannot give: a
# gateway run that names no base URL (LEGION_E2E_MODEL_BASE_URL, else ANTHROPIC_BASE_URL) or no
# key (LEGION_E2E_MODEL_KEY_FILE or LEGION_E2E_MODEL_KEY_COMMAND), a stand-in run that names a key,
# which would be read by nothing, and any MODEL but standin, gateway and either. `either` is the
# gateway when a key is named, and then holds the gateway's inputs, else the stand-in.
live_rig_model() {
  local model=$1 key=${LEGION_E2E_MODEL_KEY_FILE:-}${LEGION_E2E_MODEL_KEY_COMMAND:-}
  if [ "$model" = either ]; then
    model=standin
    [ -z "$key" ] || model=gateway
  fi
  case $model in
    standin)
      if [ -n "$key" ]; then
        echo "the proof runs on the driver's stand-in model, which reads no key: unset LEGION_E2E_MODEL_KEY_FILE and LEGION_E2E_MODEL_KEY_COMMAND" >&2
        return 2
      fi
      ;;
    gateway)
      if [ -z "${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}" ]; then
        echo "the run takes the model gateway and names no base URL: set LEGION_E2E_MODEL_BASE_URL (an issue pod's ANTHROPIC_BASE_URL is taken when it is unset)" >&2
        return 2
      fi
      if [ -z "$key" ]; then
        echo "the run takes the model gateway and names no key: set LEGION_E2E_MODEL_KEY_COMMAND (a command that prints it, which Oh My Pi runs) or LEGION_E2E_MODEL_KEY_FILE (a file that holds it)" >&2
        return 2
      fi
      ;;
    *)
      echo "the proof asks for the model '$1': it is standin, gateway or either" >&2
      return 2
      ;;
  esac
  echo "$model"
}

# live_rig_fetch_source ROOT SHA prints where the run fetches the commit SHA from: `checkout` when
# the git of ROOT, the checkout, holds it, else the public repository (live_rig_repository).
live_rig_fetch_source() {
  if git -C "$1" cat-file -e "$2^{commit}" 2>/dev/null; then
    echo checkout
  else
    echo "$live_rig_repository"
  fi
}

# live_rig_fetch REPO ROOT SHA DIR fetches the commit SHA, one commit deep, into REPO, a git
# repository of the run's own, from where live_rig_fetch_source says, checks it out detached at DIR
# (a worktree of REPO), and prints that source. git's own output goes to stderr. A fetch from the
# checkout names its git directory by path, so git runs upload-pack there, which only reads it; the
# fetch asks protocol v2, whose upload-pack hands over a commit that no ref names, which a caller's
# protocol.version=0 would refuse. Each commit fetched is kept under a ref of REPO's own
# (refs/live-rig/<sha>), so a later fetch offers it and is sent only what it lacks. No credential
# helper runs and no prompt is shown, since the public repository needs none, and REPO runs no
# background gc or maintenance after the fetch, so no process of the run outlives it.
live_rig_fetch() {
  local repo=$1 root=$2 sha=$3 dir=$4 source from
  source=$(live_rig_fetch_source "$root" "$sha")
  from=$source
  if [ "$source" = checkout ]; then
    from=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir) || return 1
  fi
  GIT_TERMINAL_PROMPT=0 git -C "$repo" -c credential.helper= -c protocol.version=2 -c gc.auto=0 \
    -c maintenance.auto=false fetch --quiet --depth 1 --no-tags "$from" "+$sha:refs/live-rig/$sha" >&2 || return 1
  git -C "$repo" worktree add --quiet --detach "$dir" "$sha" >&2 || return 1
  printf '%s\n' "$source"
}

# live_rig_leftovers DIR prints one line for each process of the run under DIR still alive
# (marked_processes): its pid, parent, group, session, start and command line (proc_describe). It
# prints nothing when none is, and fails with 2, saying why on stderr, when the machine's processes
# could not be read, which is never the same as none.
live_rig_leftovers() {
  local pairs pid start
  local -a pids=()
  pairs=$(marked_processes "$1") || return 2
  while read -r pid start; do
    [ -n "$pid" ] && [ "$(proc_start "$pid")" = "$start" ] || continue
    pids+=("$pid")
  done <<<"$pairs"
  [ "${#pids[@]}" -eq 0 ] || proc_describe "${pids[@]}"
}

# live_rig_pin NAME prints the value packages/daemon/internal/testenvoy/pinned.go gives the
# constant NAME, read from its line in a const block (`<tab>NAME = "<value>"`).
live_rig_pin() {
  awk -F'"' -v name="$1" '$0 ~ "^\t" name " +=" {print $2; exit}' "$root/packages/daemon/internal/testenvoy/pinned.go"
}

live_rig_engine_verdict() {
  local driver_status=$1 subtest=$2 omission=$3 line proved=no failed=no passed=no
  while IFS= read -r line; do
    if [[ $line =~ ^[[:space:]]+[^[:space:]]+:[0-9]+:\ UNKNOWN: ]]; then
      return 3
    fi
    if [[ -n $omission && $line =~ ^[[:space:]]+[^[:space:]]+:[0-9]+:\ (.*)$ &&
        ${BASH_REMATCH[1]} = "$omission"* ]]; then
      proved=yes
    fi
    if [[ $line = "    --- FAIL: $subtest ("* ]]; then
      failed=yes
    fi
    if [[ $line = "    --- PASS: $subtest ("* ]]; then
      passed=yes
    fi
  done
  if [[ -z $omission ]]; then
    [[ $passed = yes || $failed = yes ]] && return 0
    return 3
  fi
  if [[ $driver_status = 1 && $proved = yes && $failed = yes ]]; then
    return 1
  fi
  return 3
}

# live_rig_cleanup prints the run's last line through lib/run-verdict.sh, which
# live-daemon-proof.sh sources: PASS only for a run that reached run_end, live_rig_proof's last
# statement, so a run a signal ended reads FAIL. It first ends every process of the run still
# alive, a driver a signal stopped among them, and only for a run that marked its processes.
# A failed sweep is diagnosed before the remaining cleanup runs, then makes a status-0 run fail
# at process-sweep; an existing non-zero status is kept.
# It ignores SIGHUP before that sweep, and nothing restores it, since the run is exiting. A run
# that leads a session of its own, as an agent's bash tool starts it, has an orphaned process
# group, which holds this shell, the driver, and the nats-server, listener and scratch Dispatch
# the driver starts. In an issue pod the kernel (gVisor) sends SIGHUP and then SIGCONT to an
# orphaned group that has a stopped member whenever another member exits (lib/own-group.ts says
# so). The sweep stops each process before it ends it (freeze_if), and the member that then exits
# is this shell's own next read: freeze_if reads `$(proc_start "$pid")` in a subshell right after
# its `kill -STOP`. The SIGHUP would end this shell inside its sweep, before the last line, and the
# SIGCONT means such a process is killed running, not stopped.
live_rig_cleanup() {
  local status=$?
  trap '' HUP
  if [ -n "$work" ] && [ "${LEGION_E2E_RUN:-}" = "$work" ]; then
    stop_marked_processes "$work" || {
      echo "the run's sweep of its own processes failed (stop_marked_processes exited $?), so a process of the run may still be running" >&2
      [ "$status" -ne 0 ] || { status=1 check=process-sweep; }
    }
  fi
  if [ -n "$work" ]; then
    rm -rf -- "$work" || echo "the run could not remove its work directory $work" >&2
  fi
  if [[ -n ${live_rig_engine_omission:-} && $status = 1 &&
      ( $check != proof || ${live_rig_engine_status:-0} != 1 ) ]]; then
    status=3
  fi
  local failure="$proof_label e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
  if [[ $status = 3 ]]; then
    failure="$proof_label e2e: UNKNOWN at $check after $((SECONDS - started))s (evidence: $evidence)"
  fi
  run_verdict "$status" \
    "$proof_label e2e: ${live_rig_verdict:-PASS} in $((SECONDS - started))s (evidence: $evidence)" \
    "$failure"
}

live_rig_prepare_driver() {
  local driver=$1 evidence=$2 build_info
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    cp "$LIVE_RIG_PREBUILT/driver" "$driver" || fail "could not take the prebuilt driver"
    chmod 0755 "$driver" || fail "could not make the prebuilt driver executable"
  else
    build_daemon_driver "$driver" || fail "the driver did not build"
  fi
  if [ "${LEGION_E2E_RACE:-}" = 1 ]; then
    go version -m "$driver" >"$evidence/driver-buildinfo.txt" || fail "could not read the driver's build information"
    build_info=$(<"$evidence/driver-buildinfo.txt")
    [[ $build_info == *'-race=true'* ]] || fail "the requested race detector is absent from the driver's build information"
  fi
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    note "took the driver a build Job built with -tags e2e from $LIVE_RIG_PREBUILT"
  elif [ "${LEGION_E2E_RACE:-}" = 1 ]; then
    note "built $(basename "$driver") from $root/packages/daemon with -tags e2e -race"
  else
    note "built $(basename "$driver") from $root/packages/daemon with -tags e2e"
  fi
}

# live_rig_subtest_pattern SCRIPT TEST NAME... -- ARG... prints the go test -run pattern an entry
# script hands live_rig_proof: TEST with no ARG, or with one ARG that is one of the NAMEs, the
# subtest of TEST it names (TEST/^ARG$). Any other ARG, or more than one, prints SCRIPT's usage,
# the NAMEs as its one optional argument, and returns 2, the exit of an input of the caller's.
live_rig_subtest_pattern() {
  local script=$1 test=$2 name
  local -a names=()
  shift 2
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    names+=("$1")
    shift
  done
  [ "$#" -eq 0 ] || shift
  local usage
  usage="usage: $script [$(IFS='|'; printf '%s' "${names[*]}")]"
  if [ "$#" -eq 0 ]; then
    printf '%s\n' "$test"
    return 0
  fi
  if [ "$#" -eq 1 ]; then
    for name in "${names[@]}"; do
      if [ "$1" = "$name" ]; then
        printf '%s/^%s$\n' "$test" "$1"
        return 0
      fi
    done
  fi
  echo "$usage" >&2
  return 2
}

live_rig_proof() {
  local slug=$2 pattern=$3 expect=${5:-pass} wanted=${6:-either} test_name nats_bin choice
  local engine_tap=''
  local base model_id key_from name repo listener_from grants_from changed missing leftovers removed
  local line waited release revision image grants_release grants_revision ldflags live_rig_status=0 live_rig_proof_failed=''
  local -A pins=()
  proof_label=$1
  live_rig_verdict=PASS
  live_rig_engine_status=0
  evidence=${4:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  if [ -n "$live_rig_dispatch_case" ]; then
    rm -f -- "$evidence/tap.jsonl" "$evidence/tap-wrapper.jsonl"
  fi
  transcript_to "$evidence/transcript.log"
  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug.$$.XXXXXXXX")
  # Every program the run execs from here on carries its mark, and teardown and the EXIT trap read
  # the run's processes by it (marked_processes). The transcript's tee, started above, carries
  # none, so it outlives the trap's sweep and writes the run's last line.
  export LEGION_E2E_RUN="$work"
  driver=$work/$slug.test
  started=$SECONDS
  trap live_rig_cleanup EXIT
  test_name=${pattern%%/*}
  test_name=${test_name#^}
  test_name=${test_name%\$}

  begin prerequisites
  require_test_pg_dsn go git bun awk python3
  note "go $(go version | awk '{print $3}'), store LEGION_TEST_PG_DSN (set; not printed)"
  if [ -z "$live_rig_dispatch_case" ]; then
    [ -d "$root/node_modules" ] ||
      fail "$root/node_modules is missing; run \`bun install --frozen-lockfile\` at the checkout's root first: the driver packs the panes' two plugins from this checkout, and their bundles import through it"
    [ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$LEGION_OMP_PATH" ] ||
      refuse "LEGION_OMP_PATH must name an executable Oh My Pi: every pane of the rig runs it"
    note "Oh My Pi $("$LEGION_OMP_PATH" --version 2>&1)"
  fi
  case $expect in
    pass | fail) ;;
    *) refuse "the proof expects '$expect' of its driver: it expects pass or fail" ;;
  esac
  if [ -n "$live_rig_dispatch_case" ]; then
    choice=none
    note 'Dispatch-only proof: no daemon, panes or model'
  else
    if ! choice=$(live_rig_model "$wanted" 2>&1); then
      refuse "$choice"
    fi
    export LEGION_E2E_RIG_MODEL="$choice"
  fi
  if [ "$choice" = standin ]; then
    unset LEGION_E2E_MODEL_KEY_FILE LEGION_E2E_MODEL_KEY_COMMAND
    {
      printf 'model: standin (the proof asks for %s)\n' "$wanted"
      printf "turns: the driver's scripted stand-in answers every pane; the run names no base URL and no key\n"
    } >"$evidence/model.txt"
    note "the panes' model: the driver's scripted stand-in (the proof asks for $wanted; LEGION_E2E_RIG_MODEL=standin)"
  elif [ "$choice" = gateway ]; then
    # The driver takes the command where both are named, so the file is read only where it is
    # the key, and is refused here before anything is built.
    key_from="a command (LEGION_E2E_MODEL_KEY_COMMAND), which Oh My Pi runs at each call"
    if [ -z "${LEGION_E2E_MODEL_KEY_COMMAND:-}" ]; then
      [ -f "$LEGION_E2E_MODEL_KEY_FILE" ] && [ -r "$LEGION_E2E_MODEL_KEY_FILE" ] ||
        refuse "LEGION_E2E_MODEL_KEY_FILE names $LEGION_E2E_MODEL_KEY_FILE, which is no file this run can read"
      key_from="a file (LEGION_E2E_MODEL_KEY_FILE), which Oh My Pi reads at each call"
    fi
    base=${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}
    model_id=${LEGION_E2E_MODEL:-}
    [ -n "$model_id" ] || model_id="the driver's default"
    printf 'model: gateway (the proof asks for %s)\nbase url: %s\nmodel id: %s\nkey: %s\n' \
      "$wanted" "$base" "$model_id" "$key_from" >"$evidence/model.txt"
    note "the panes' model: the gateway at $base, model $model_id, its key from $key_from (the proof asks for $wanted; LEGION_E2E_RIG_MODEL=gateway)"
  fi
  require_nats_server
  pass

  begin pinned-listener
  for name in PinnedRelease PinnedRevision PinnedImage PinnedGrantsRelease PinnedGrantsRevision; do
    pins[$name]=$(live_rig_pin "$name") || fail "could not read packages/daemon/internal/testenvoy/pinned.go"
    [ -n "${pins[$name]}" ] || fail "packages/daemon/internal/testenvoy/pinned.go names no $name"
  done
  for name in PinnedRevision PinnedGrantsRevision; do
    [[ ${pins[$name]} =~ ^[0-9a-f]{40}$ ]] ||
      fail "packages/daemon/internal/testenvoy/pinned.go's $name is '${pins[$name]}', which is not a full commit"
  done
  release=${pins[PinnedRelease]} revision=${pins[PinnedRevision]} image=${pins[PinnedImage]}
  grants_release=${pins[PinnedGrantsRelease]} grants_revision=${pins[PinnedGrantsRevision]}
  note "the listener: $release ($revision), production's image $image; the grants: $grants_release ($grants_revision)"
  : >"$evidence/listener-build.log"
  # A grants.json an earlier run left in a reused evidence directory goes before anything is
  # built, so the driver reads only the one this run writes, and in the grants control none.
  if ! removed=$(rm -f -- "$evidence/grants.json" 2>&1); then
    fail "the grants.json an earlier run left in $evidence is still there, and the driver would read it: $removed"
  fi
  ldflags="-X github.com/sjawhar/envoy/internal/buildversion.commit=$revision"
  if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    # A box whose rules keep it from building these (an issue pod, whose memory rules send every Go
    # build of the daemon's size to a build Job) takes the listener, the grants and the driver that
    # a build Job made at the same pins with the same commands (LIVE_RIG_PREBUILT, a directory of
    # envoy-listener, grants.json and driver). The checks below hold the listener to the pinned
    # commit and an unmodified tree by its own build information, and the grants to the pinned
    # grants commit by their `revision`, as for a listener and grants built here.
    for name in envoy-listener grants.json driver; do
      [ -s "$LIVE_RIG_PREBUILT/$name" ] || refuse "LIVE_RIG_PREBUILT names $LIVE_RIG_PREBUILT, which holds no $name"
    done
    cp "$LIVE_RIG_PREBUILT/envoy-listener" "$work/envoy-listener" ||
      fail "could not take the prebuilt listener from $LIVE_RIG_PREBUILT"
    chmod 0755 "$work/envoy-listener" || fail "could not make the prebuilt listener executable"
    listener_from="prebuilt in $LIVE_RIG_PREBUILT" grants_from="prebuilt in $LIVE_RIG_PREBUILT"
  else
    repo=$work/pinned
    git init -q "$repo" >>"$evidence/listener-build.log" 2>&1 || fail "could not make the run's own git repository $repo"
    listener_from=$(live_rig_fetch "$repo" "$root" "$revision" "$work/listener-src" 2>>"$evidence/listener-build.log") ||
      fail "could not fetch $revision from $(live_rig_fetch_source "$root" "$revision"); see $evidence/listener-build.log"
    grants_from=$(live_rig_fetch "$repo" "$root" "$grants_revision" "$work/grants-src" 2>>"$evidence/listener-build.log") ||
      fail "could not fetch $grants_revision from $(live_rig_fetch_source "$root" "$grants_revision"); see $evidence/listener-build.log"
    note "fetched $revision (from: $listener_from) and $grants_revision (from: $grants_from) into the run's own repository $repo, each checked out detached in a directory of its own"
    # The image's order (packages/envoy/docker/Dockerfile at PinnedRevision): the root's and the
    # contracts' packages, then the Go contracts written again from their schemas. A caller's GOWORK
    # names another tree's workspace, so each go command of a pinned tree finds that tree's own.
    (cd "$work/listener-src" && bun install --frozen-lockfile --ignore-scripts --filter './' --filter './packages/contracts') \
      >>"$evidence/listener-build.log" 2>&1 || fail "bun install at $revision failed; see $evidence/listener-build.log"
    (cd "$work/listener-src/packages/contracts" && env -u GOWORK bun run gen:go) >>"$evidence/listener-build.log" 2>&1 ||
      fail "regenerating the Go contracts at $revision failed; see $evidence/listener-build.log"
    changed=$(git -C "$work/listener-src" status --porcelain --untracked-files=no) ||
      fail "could not read the status of the tree of $revision"
    [ -z "$changed" ] ||
      fail "regenerating the Go contracts at $revision changed its tracked files, so a listener built there is not that commit's: ${changed//$'\n'/; }"
    (cd "$work/listener-src/packages/envoy" &&
      env -u GOWORK CGO_ENABLED=0 go build -ldflags "$ldflags" -o "$work/envoy-listener" ./cmd/listener) \
      >>"$evidence/listener-build.log" 2>&1 ||
      fail "the listener at $revision did not build; see $evidence/listener-build.log"
  fi
  build_info=$(go version -m "$work/envoy-listener" |
    awk '$1 == "path" {printf "path=%s ", $2} $1 == "build" && $2 ~ /^vcs\.(revision|modified)=/ {printf "%s ", $2}') ||
    fail "could not read the build information of $work/envoy-listener"
  build_info=${build_info% }
  note "the listener $work/envoy-listener of packages/envoy at $revision ($listener_from), as testenvoy.PinnedBuild says: $build_info"
  {
    printf 'listener: %s %s\n' "$release" "$revision"
    printf 'image: %s\n' "$image"
    printf 'listener fetched from: %s\n' "$listener_from"
    printf 'grants: %s %s\n' "$grants_release" "$grants_revision"
    printf 'grants fetched from: %s\n' "$grants_from"
    printf 'build: CGO_ENABLED=0 go build -ldflags "%s" -o envoy-listener ./cmd/listener\n' "$ldflags"
    printf 'binary: %s\n' "$build_info"
  } >"$evidence/listener.txt"
  # Go stamps vcs.modified from the tree's whole status, its untracked files among them, which the
  # check of the tracked files above leaves out, and testenvoy.CheckPinned refuses a binary that
  # names another commit or a modified tree. So the binary is held to both here, where the cause
  # is, rather than refused in proof by startRig.
  [[ " $build_info " == *" vcs.revision=$revision "* && " $build_info " == *" vcs.modified=false "* ]] ||
    fail "the listener built at $revision names $build_info, and testenvoy.CheckPinned takes only vcs.revision=$revision vcs.modified=false: Go reads vcs.modified from the tree's status, its untracked files among them"
  if [ "$live_rig_render_grants" = no ]; then
    note "the grants are left out: any $evidence/grants.json an earlier run left was removed before the build, none is written, and the driver is told that path all the same"
  elif [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
    python3 - "$LIVE_RIG_PREBUILT/grants.json" "$grants_revision" >"$evidence/grants.json" <<'EOF' || fail "the prebuilt grants are not the grants of $grants_revision"
import json, sys
grants = json.load(open(sys.argv[1]))
if grants.get("revision") != sys.argv[2]:
    sys.exit("the prebuilt grants name revision %r" % grants.get("revision"))
json.dump(grants, sys.stdout, indent=2)
EOF
    note "the grants of $grants_release in $evidence/grants.json, prebuilt, their revision $grants_revision"
  else
    cp "$root/scripts/e2e/lib/live-rig-grants.go" "$work/grants-src/packages/envoy/infra/live-rig-grants.go" ||
      fail "could not lay live-rig-grants.go into the tree of $grants_revision"
    (cd "$work/grants-src/packages/envoy/infra" && env -u GOWORK go run ./live-rig-grants.go "$rig_machine") \
      >"$work/grants.raw.json" 2>>"$evidence/listener-build.log" ||
      fail "the grants of $grants_revision could not be read; see $evidence/listener-build.log"
    python3 - "$work/grants.raw.json" "$grants_revision" >"$evidence/grants.json" <<'EOF' || fail "could not record the grants"
import json, sys
grants = json.load(open(sys.argv[1]))
grants["revision"] = sys.argv[2]
json.dump(grants, sys.stdout, indent=2)
EOF
    note "the grants of $grants_release in $evidence/grants.json: the listener's user core.ListenerHostPermissions($rig_machine), the sessions' core.SessionPermissions, Dispatch's core.DispatchPermissions($rig_machine)"
  fi
  note "recorded in $evidence/listener.txt"
  pass

  begin driver
  live_rig_prepare_driver "$driver" "$evidence"
  if [ -n "$live_rig_dispatch_case" ]; then
    engine_tap=$work/engine-tap
    if [ -n "${LIVE_RIG_PREBUILT:-}" ]; then
      [ -x "$LIVE_RIG_PREBUILT/engine-tap" ] ||
        refuse "LIVE_RIG_PREBUILT must supply an executable engine-tap for a Dispatch case"
      cp "$LIVE_RIG_PREBUILT/engine-tap" "$engine_tap" || fail "could not take the prebuilt engine tap"
    else
      go -C "$root/packages/envoy" build -o "$engine_tap" "$root/scripts/e2e/lib/engine-tap.go" ||
        fail "the engine tap did not build"
    fi
  fi
  pass

  begin proof
  # The driver's steps print their own `== <name>` / `ok <name>` pair between this check's, so the
  # run's checks and the proof's read alike. The daemon's own log goes to the evidence directory
  # rather than into them. The variables unset are those an agent's session carries that name the
  # Envoy, Dispatch and NATS it reaches, who it is there and its credentials, and where its Oh My Pi
  # session is kept: the names the plugins and the daemon read. The rig names its own.
  : >"$evidence/daemon.log"
  rm -f "$evidence/proof.log"
  env -u ENVOY_CONFIG_FILE -u ENVOY_MACHINE_ID -u ENVOY_URL -u ENVOY_TOKEN -u ENVOY_TOKEN_FILE \
    -u ENVOY_NATS_URL -u ENVOY_SESSION_ID -u ENVOY_ROLE_TOPICS -u ENVOY_INBOUND \
    -u DISPATCH_URL -u DISPATCH_PUBLIC_URL -u DISPATCH_HOST -u DISPATCH_PROXY_SOCKET -u DISPATCH_TOKEN \
    -u DISPATCH_TOKEN_FILE -u DISPATCH_TOKEN_BROKER -u DISPATCH_TOKEN_BROKER_READ -u DISPATCH_TOKEN_BROKER_AS_OF \
    -u DISPATCH_BROKER_TOKEN_FILE -u DISPATCH_BROKER_DPOP_KEY_FILE -u DISPATCH_RESULTS_TOKEN \
    -u DISPATCH_SESSION_ID -u DISPATCH_SESSION_TITLE -u DISPATCH_STATE_DIR \
    -u NATS_URLS -u NATS_AUTH -u NATS_NKEY_SEED -u NATS_NKEY_SEED_FILE -u NATS_DAEMON_NKEY_SEED \
    -u NATS_DAEMON_NKEY_SEED_FILE -u NATS_DAEMON_SERVICE_TOKEN_FILE -u LEGION_E2E_NATS_URL \
    -u OMP_SESSION_ID -u OMP_SESSION_STORAGE -u OMP_SESSION_SQL_DSN -u OMP_SESSION_SQL_DSN_FILE \
    -u OMP_CONFIG_ROOT -u OMP_PROFILE -u PI_PROFILE -u PI_SESSION_FILE -u PI_SESSION_ID -u PI_CONFIG_FILES \
    -u PI_CONFIG_DIR -u PI_CODING_AGENT_DIR -u PI_SHELL_PREFIX -u PI_TOOL_CALL_ID \
    LEGION_E2E_NATS_BIN="$nats_bin" \
    LEGION_E2E_ENVOY_LISTENER="$work/envoy-listener" \
    LEGION_E2E_RIG_GRANTS="$evidence/grants.json" \
    LEGION_E2E_ENGINE_TAP="$engine_tap" \
    LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" \
    LEGION_E2E_RIG_MODEL="$choice" \
    LEGION_E2E_RIG_LEAVE_OUT="${LEGION_E2E_RIG_LEAVE_OUT:-}" \
    TMPDIR="$work" \
    "$driver" -test.count=1 -test.timeout="${LIVE_RIG_TEST_TIMEOUT:-90m}" -test.v -test.run "$pattern" 2>&1 |
    tee "$evidence/proof.log" || live_rig_status=${PIPESTATUS[0]}
  note "the driver exited $live_rig_status"
  # A driver that skipped, or whose -test.run matched nothing, exits 0 having proved nothing.
  if ! grep -qxF "=== RUN   $test_name" "$evidence/proof.log"; then
    live_rig_proof_failed="the driver ran no $test_name: -test.run matched nothing; see $evidence/proof.log"
  elif grep -q -- "^--- SKIP: $test_name (" "$evidence/proof.log"; then
    live_rig_proof_failed="the driver skipped $test_name, so it proved nothing; its skip line is in $evidence/proof.log"
  elif [ "$expect" = pass ] && [ "$live_rig_status" -ne 0 ]; then
    live_rig_proof_failed="$test_name did not pass: the driver exited $live_rig_status; see $evidence/proof.log and $evidence/daemon.log"
  elif [ "$expect" = pass ] && ! missing=$(go_tests_passed "$evidence/proof.log" "$test_name"); then
    live_rig_proof_failed="the driver printed no --- PASS line for $missing; see $evidence/proof.log"
  elif [ -n "$live_rig_dispatch_case" ]; then
    if grep -qF "    --- PASS: $test_name/$live_rig_dispatch_case (" "$evidence/proof.log"; then
      :
    elif [ "$live_rig_allow_case_skip" = yes ] &&
        grep -qF "    --- SKIP: $test_name/$live_rig_dispatch_case (" "$evidence/proof.log"; then
      live_rig_verdict=SKIP
    else
      live_rig_proof_failed="the driver did not pass $test_name/$live_rig_dispatch_case; see $evidence/proof.log"
    fi
  fi
  if [[ ${live_rig_engine_case:-no} = yes ]]; then
    live_rig_engine_verdict "$live_rig_status" "$test_name/$live_rig_dispatch_case" \
      "${live_rig_engine_omission:-}" <"$evidence/proof.log" || live_rig_engine_status=$?
    if [[ $live_rig_engine_status = 3 ]]; then
      live_rig_proof_failed="no verdict for $test_name/$live_rig_dispatch_case; see $evidence/proof.log"
    fi
  fi
  # teardown runs whatever the driver did, so a failed proof is printed here and ends the run
  # only after it.
  if [ -n "$live_rig_proof_failed" ]; then
    if [[ $live_rig_engine_status = 3 ]]; then
      echo "UNKNOWN: $live_rig_proof_failed" >&2
    else
      echo "FAIL $check: $live_rig_proof_failed" >&2
    fi
  else
    pass
  fi

  begin teardown
  # The driver's cleanup signals what it started and may return before the last of those has
  # ended, so a process still there is read again, every half second, for up to 10 s.
  waited=0
  while :; do
    leftovers=$(live_rig_leftovers "$work") ||
      fail "the machine's processes could not be read, so whether the run left any is not known"
    [ -n "$leftovers" ] && [ "$waited" -lt 20 ] || break
    sleep 0.5
    waited=$((waited + 1))
  done
  if [ -n "$leftovers" ]; then
    while IFS= read -r line; do
      note "left: $line"
    done <<<"$leftovers"
    # From this sweep on the run ignores SIGHUP, for the reason live_rig_cleanup's comment gives,
    # so the check reaches its FAIL line.
    trap '' HUP
    stop_marked_processes "$work" || note "stop_marked_processes could not end every one of them, and said why above"
    fail "$(wc -l <<<"$leftovers") processes of the run (LEGION_E2E_RUN=$work) were still running 10 s after the driver exited, each named above; the run ended them"
  fi
  note "no process carries the run's mark (marked_processes $work names none)"
  pass
  if [ -n "$live_rig_proof_failed" ]; then
    check=proof
    exit "$((live_rig_engine_status == 3 ? 3 : 1))"
  fi
  run_end
}
