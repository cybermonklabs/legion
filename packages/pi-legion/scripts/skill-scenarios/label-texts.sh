#!/usr/bin/env bash
# label-texts.sh: the one entry the skill-scenario rig calls for a label's own texts. Every Legion
# text an agent of the rig gets comes from the label's own code, built in the label's own tree:
# five tests of the label's daemon module. Three of them each read a request and write an answer,
# and one runs the label's whole daemon for a scored run. The fifth, TestRigDaemon, runs that
# daemon in its own case; it is a check of its own (//packages/daemon/internal/daemon:daemon_test,
# in ci.yaml's test-x86_64 leg), and no verb runs it. This script lives in the label's checkout and
# runs that checkout's tests. Its request and answer files are the shapes of
# scored-runs-contracts.ts.
#
#   label-texts.sh build [--compile]
#       Uses the supplied prebuilt binaries for their named checkout and tree, otherwise compiles
#       with `go test -c -tags e2e` once per tree state into $RIG_TEXTS_BIN/<commit>[-<digest>]/.
#       The e2e tag puts TestRigDaemonLive into the daemon binary. Then it runs the own case of
#       TestRigWorld, TestRigLaunch and TestRigPlanCheck, with no request, and prints the three
#       `--- PASS:` lines. With --compile it prepares the binaries and runs no test.
#   label-texts.sh world <request> <answer>        runs TestRigWorld      (internal/workflow)
#   label-texts.sh launch <request> <answer>       runs TestRigLaunch     (internal/daemon)
#   label-texts.sh plan-check <request> <answer>   runs TestRigPlanCheck  (internal/api)
#       Each runs the built binary of its test with -test.run '^<test>$' and -test.v, with the
#       request's and the answer's absolute paths in RIG_TEXTS_REQUEST and RIG_TEXTS_ANSWER. A test
#       binary exits 0 when -test.run selects no test, so the run passes only with the test's own
#       `--- PASS: <test>` line and an answer file the run wrote. Each test refuses a request field
#       it does not handle, naming the field.
#   label-texts.sh key <checkout>
#       Prints the key tree_key gives the label checkout <checkout>, any label tree, which build
#       keys a tree's binaries by: the rig's feature reader keys its records with its own
#       checkout's script (label-features.ts labelTree), so a label whose own script has no such
#       verb still gets the same key. It needs neither the test files nor RIG_TEXTS_BIN.
#   label-texts.sh daemon <request> <ready> <status> <record>
#       Runs TestRigDaemonLive (internal/daemon) the same way, with the four absolute paths in
#       RIG_TEXTS_REQUEST, RIG_TEXTS_READY, RIG_TEXTS_STATUS and RIG_TEXTS_RECORD. It needs the
#       run's NATS URL in RIG_TEXTS_NATS_URL and its Postgres URL in RIG_TEXTS_POSTGRES_URL, its
#       own environment, and the request names neither: either can carry a credential, and the
#       rig keeps the request with the run. The binary inherits RIG_TEXTS_NATS_URL, and gets the
#       Postgres URL as LEGION_TEST_PG_DSN, because it makes its template database on that server
#       before the test reads the request. The test serves until it gets SIGTERM, which this script
#       passes on to it. The run passes only with the test's own `--- PASS: TestRigDaemonLive` line
#       and the three files.
#
# RIG_TEXTS_BIN, which every other verb needs, is the directory the binaries are built in: an
# absolute path outside the label's checkout, so that the build leaves the checkout as it was (git
# lists nothing new, and jj snapshots nothing). The rig gives each checkout a directory of its own
# under its work directory, or one that every label shares, SKILL_SCENARIOS_TEXTS_BIN (rig.sh
# load_label), as it builds every other output there: each state of a tree has a directory of its
# own under it, so the labels that share one compile each tree once.
# RIG_TEXTS_PREBUILT_CHECKOUT, RIG_TEXTS_PREBUILT_KEY and RIG_TEXTS_PREBUILT_DIR together select
# e2e-tagged workflow.test, daemon.test and api.test for that checkout and tree state alone. Other
# labels and changed trees still build their own binaries.
# RIG_TEXTS_REQUIRE_PREBUILT=1 refuses to compile that checkout when its directory is missing or
# its tree changed. Other checkouts still compile their own binaries.
#
#
# Exit codes:
#   0  the verb did what it says.
#   1  a run failed: a tree whose state has no key (a git step or a hash of tree_key that failed),
#      the compile, a test that failed, a binary that printed no `--- PASS: <test>` line, a run
#      that wrote no answer file or one of the daemon's three files, or a binary that build has
#      not made.
#   2  a usage error, a label that lacks one of the five test files (each is named), a
#      RIG_TEXTS_BIN that is unset, not absolute, or inside the label's checkout, a key verb's
#      checkout that is no directory, or a daemon verb with RIG_TEXTS_NATS_URL or
#      RIG_TEXTS_POSTGRES_URL unset (each is named).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
label=$(cd "$here/../../../.." && pwd)
daemon="$label/packages/daemon"

usage() {
  echo "usage: label-texts.sh build [--compile] | world|launch|plan-check <request> <answer> | key <checkout> | daemon <request> <ready> <status> <record>" >&2
  exit 2
}

# Each test of the label: its package under packages/daemon/internal, its file and its name.
tests=(
  "workflow rig_world_test.go TestRigWorld"
  "daemon rig_launch_test.go TestRigLaunch"
  "api rig_plan_test.go TestRigPlanCheck"
  "daemon rig_daemon_test.go TestRigDaemon"
  "daemon rig_daemon_live_test.go TestRigDaemonLive"
)

# require_tests exits 2 naming each test file the label lacks.
require_tests() {
  local entry pkg file name missing=0
  for entry in "${tests[@]}"; do
    read -r pkg file name <<<"$entry"
    if [ ! -f "$daemon/internal/$pkg/$file" ]; then
      echo "label-texts: this label lacks packages/daemon/internal/$pkg/$file, which holds $name" >&2
      missing=1
    fi
  done
  [ "$missing" -eq 0 ] || exit 2
}

# require_bin sets bin_root to RIG_TEXTS_BIN, and exits 2 unless it names an absolute path outside
# the label's checkout.
require_bin() {
  local given=${RIG_TEXTS_BIN:-} real top
  if [ -z "$given" ]; then
    echo "label-texts: RIG_TEXTS_BIN is unset: name the directory, outside this label's checkout, that the three test binaries are built in" >&2
    exit 2
  fi
  case $given in
    /*) ;;
    *)
      echo "label-texts: RIG_TEXTS_BIN $given is not an absolute path" >&2
      exit 2
      ;;
  esac
  real=$(realpath -m -- "$given")
  top=$(cd "$label" && pwd -P)
  case "$real/" in
    "$top"/*)
      echo "label-texts: RIG_TEXTS_BIN $given is inside the label's checkout $label, where git would list the binaries and jj would snapshot them" >&2
      exit 2
      ;;
  esac
  bin_root=$real
}

# tree_key prints the state of the label's tree that its binaries are built from: its commit, and
# when the tree has changes (a control's label tree has), a digest of them, untracked files
# included. It checks each step and exits 1 with no key when one fails: bash runs a command
# substitution without set -e, and build and each verb but key run tree_key in one, so a git
# status, a git diff, an untracked listing or a hash that failed unchecked would give the clean
# commit's key or a partial one, which names another tree's binaries.
tree_key() {
  local commit changes digest
  if ! commit=$(git -C "$label" rev-parse --verify -q HEAD); then
    echo "label-texts: $label is not a git checkout with a commit" >&2
    exit 1
  fi
  if ! changes=$(git -C "$label" status --porcelain --untracked-files=all); then
    echo "label-texts: git status of $label failed, so its tree has no key" >&2
    exit 1
  fi
  if [ -z "$changes" ]; then
    echo "$commit"
    return
  fi
  if ! digest=$(
    cd "$label" || exit 1
    git diff HEAD --binary || exit 1
    git ls-files -z --others --exclude-standard | xargs -0 -r sha256sum -- || exit 1
  ) || ! digest=$(printf '%s' "$digest" | sha256sum); then
    echo "label-texts: the digest of $label's changes failed, so its tree has no key" >&2
    exit 1
  fi
  echo "$commit-${digest:0:12}"
}

# The caller binds the binaries to one checkout; a historical label must compile its own code.
use_prebuilt() {
  [ -n "${RIG_TEXTS_PREBUILT_CHECKOUT:-}" ] &&
    [ -n "${RIG_TEXTS_PREBUILT_DIR:-}" ] &&
    [ -n "${RIG_TEXTS_PREBUILT_KEY:-}" ] &&
    [ "$key" = "$RIG_TEXTS_PREBUILT_KEY" ] &&
    [ "$(cd "$label" && pwd -P)" = "$(cd "$RIG_TEXTS_PREBUILT_CHECKOUT" && pwd -P)" ]
}

# require_binary prints the built binary of package pkg for this label's tree, and exits 1 when
# build has not made it.
require_binary() {
  local binary="$out/$1.test"
  if use_prebuilt; then binary="$RIG_TEXTS_PREBUILT_DIR/$1.test"; fi
  if [ ! -x "$binary" ]; then
    echo "label-texts: there is no $binary for this label's tree: run label-texts.sh build first" >&2
    exit 1
  fi
  echo "$binary"
}

# require_pass reads a binary's output from stdin and exits 1 unless it holds the test's PASS line.
require_pass() {
  local name=$1 binary=$2
  if ! grep -qE "^--- PASS: $name \("; then
    echo "label-texts: $binary printed no '--- PASS: $name' line, so it ran no $name" >&2
    exit 1
  fi
}

# test_binary_env [NAME...] sets test_env to an `env` command that runs a built test binary as go
# test runs one: without the rules_go wrapper (GO_TEST_WRAP=0), which otherwise writes its report
# over the outer test's (XML_OUTPUT_FILE) and interposes a process on the daemon's signal path, and
# without what a Bazel test action sets for its own test, which a rules_go test main reads:
# TEST_TIMEOUT (its -test.timeout, with a SIGTERM handler that does nothing), TESTBRIDGE_*
# (TESTBRIDGE_TEST_ONLY replaces -test.run), and TEST_SRCDIR, TEST_WORKSPACE and TEST_TARGET,
# from which envoy's testcheckout.Find would take the outer action's tree for the checkout. Each
# NAME is unset too.
test_binary_env() {
  local name
  test_env=(env)
  for name in $(compgen -e); do
    case $name in
      TEST_TIMEOUT | TEST_SRCDIR | TEST_WORKSPACE | TEST_TARGET | TESTBRIDGE_*) test_env+=(-u "$name") ;;
    esac
  done
  for name; do test_env+=(-u "$name"); done
  # The Bun action supplies these to this launcher, not to the label's Go programs.
  test_env+=(-u LEGION_GO_RIG_CASE_CAP_TARGET -u LEGION_GO_RIG_CASE_CAPS
    -u LEGION_GO_RIG_CASE_CAP_CHECK -u LEGION_GO_RIG_ADAPTER)
  test_env+=(GO_TEST_WRAP=0)
}

run_go_case() {
  local binary=$1 pattern=$2
  if [[ -z ${LEGION_GO_RIG_CASE_CAP_TARGET:-} ]]; then
    "${test_env[@]}" "$binary" -test.run "$pattern" -test.v
    return
  fi
  # The enclosing Bun action owns XML. The Go wrapper reads its own declared runfiles;
  # the test process still sees the label checkout, not the enclosing Bazel action.
  env -u XML_OUTPUT_FILE "${test_env[@]}" \
    LEGION_GO_CASE_RUNFILES="$rig_runfiles" \
    LEGION_CASE_CAP_TARGET="$LEGION_GO_RIG_CASE_CAP_TARGET" \
    LEGION_CASE_CAPS="${LEGION_GO_RIG_CASE_CAPS:?missing Go caps declaration}" \
    LEGION_CASE_CAP_CHECK="${LEGION_GO_RIG_CASE_CAP_CHECK:?missing Go checker declaration}" \
    "$rig_runfiles/_main/bazel/go/wrapper.sh" --native "${LEGION_GO_RIG_ADAPTER:?missing Go adapter}" \
    "$binary" -test.run "$pattern"
}

# run_test <package> <test> [<request> <answer>] runs one built binary in its package's directory,
# as go test runs a test binary (test_binary_env), and exits 1 unless the test ran and passed.
run_test() {
  local pkg=$1 name=$2 request=${3:-} answer=${4:-}
  local binary output status=0
  local rig_runfiles=${TEST_SRCDIR:-}
  local -a test_env
  binary=$(require_binary "$pkg")
  if [ -n "$request" ]; then
    rm -f -- "$answer"
    test_binary_env
    output=$(cd "$daemon/internal/$pkg" &&
      export RIG_TEXTS_REQUEST=$request RIG_TEXTS_ANSWER=$answer &&
      run_go_case "$binary" "^$name\$" 2>&1) || status=$?
  else
    test_binary_env RIG_TEXTS_REQUEST RIG_TEXTS_ANSWER
    output=$(cd "$daemon/internal/$pkg" && run_go_case "$binary" "^$name\$" 2>&1) || status=$?
  fi
  printf '%s\n' "$output" >&2
  output=${output//$'\026'/}
  if [ "$status" -ne 0 ]; then
    echo "label-texts: $name failed: $binary exited $status" >&2
    exit 1
  fi
  require_pass "$name" "$binary" <<<"$output"
  if [ -n "$answer" ] && [ ! -s "$answer" ]; then
    echo "label-texts: $name passed and wrote no answer file $answer" >&2
    exit 1
  fi
  grep -E "^--- PASS: $name \(" <<<"$output"
}

# run_daemon <request> <ready> <status> <record> runs the built daemon binary's TestRigDaemonLive
# in its package's directory until it ends, passing SIGTERM and SIGINT on to it and its output on to
# stderr as it prints it, and exits 1 unless it passed and wrote the three files. It exits 2 naming
# RIG_TEXTS_NATS_URL or RIG_TEXTS_POSTGRES_URL when either is unset; no message names their values.
run_daemon() {
  local request=$1 ready=$2 status_file=$3 record=$4
  local binary entry name server log stream tee_pid pid status=0
  binary=$(require_binary daemon)
  for entry in "RIG_TEXTS_NATS_URL NATS" "RIG_TEXTS_POSTGRES_URL Postgres"; do
    read -r name server <<<"$entry"
    if [ -z "${!name:-}" ]; then
      echo "label-texts: $name is unset: the daemon verb takes the run's $server URL there, and the request names none" >&2
      exit 2
    fi
  done
  rm -f -- "$ready" "$status_file" "$record"
  # The binary's output goes to stderr as the binary prints it, not once it has ended. The rig's
  # bounded stops (forward_ready, forward_wait and forward_end in rig.sh) end this script's whole
  # tree with SIGKILL, and each of their messages names the rig's log of this script's stderr
  # ($R/logs/entry.log), which must then hold what the binary printed before the kill. tee also
  # writes the output to a temporary file beside the status. A hard stop keeps that file with
  # the run's other evidence.
  # tee ignores SIGTERM and SIGINT, which this script passes on to the binary: a tee that they
  # ended would leave the binary writing its last lines to a closed pipe.
  log=$(mktemp "$(dirname -- "$status_file")/.daemon-output.XXXXXXXX")
  trap 'rm -f -- "$log"' EXIT
  exec {stream}> >(trap '' TERM INT; exec tee "$log" >&2)
  tee_pid=$!
  # The binary gets the pipe as its stdout and stderr, and no other descriptor this script holds,
  # so tee ends once the binary, and each process it gave its stdout or stderr, has ended.
  local -a test_env
  test_binary_env
  (exec {stream}>&-
    cd "$daemon/internal/daemon" &&
    exec "${test_env[@]}" RIG_TEXTS_REQUEST=$request RIG_TEXTS_READY=$ready RIG_TEXTS_STATUS=$status_file \
      RIG_TEXTS_RECORD=$record LEGION_TEST_PG_DSN=$RIG_TEXTS_POSTGRES_URL "$binary" -test.run '^TestRigDaemonLive$' -test.v) >&"$stream" 2>&1 &
  # $! is the binary's pid, not tee's: the subshell execs env, which execs the binary in the same
  # process, so the status the waits below read is the binary's own.
  pid=$!
  exec {stream}>&-
  # A wait that a trapped signal cuts short returns at once, and the next wait still returns the
  # binary's own status, once it has ended.
  trap 'kill -TERM "$pid" 2>/dev/null || true' TERM INT
  while kill -0 "$pid" 2>/dev/null; do
    wait "$pid" || true
  done
  wait "$pid" || status=$?
  trap - TERM INT
  # tee may still hold the binary's last lines; the file has them once tee has ended.
  wait "$tee_pid" || true
  if [ "$status" -ne 0 ]; then
    echo "label-texts: TestRigDaemonLive failed: $binary exited $status" >&2
    exit 1
  fi
  require_pass TestRigDaemonLive "$binary" <"$log"
  local kind file
  for kind in ready status record; do
    case $kind in
      ready) file=$ready ;;
      status) file=$status_file ;;
      record) file=$record ;;
    esac
    if [ ! -s "$file" ]; then
      echo "label-texts: TestRigDaemonLive passed and wrote no $kind file $file" >&2
      exit 1
    fi
  done
  grep -E "^--- PASS: TestRigDaemonLive \(" "$log" || status=$?
  rm -f -- "$log"
  trap - EXIT
  return "$status"
}

# compile <dir> compiles the three test binaries into <dir>, in the label's daemon module.
# The e2e tag includes TestRigDaemonLive.
compile() {
  local bin=$1
  cd "$daemon" || return 1
  go test -c -tags e2e -o "$bin/" ./internal/workflow ./internal/daemon ./internal/api
}

# build [--compile] makes the binaries of this label's tree once, then runs each own case unless
# it is told to compile alone.
build() {
  local key
  key=$(tree_key) || exit 1
  local only_compile=$1
  mkdir -p "$bin_root"
  out="$bin_root/$key"
  if [ "${RIG_TEXTS_REQUIRE_PREBUILT:-}" = 1 ]; then
    [ -n "${RIG_TEXTS_PREBUILT_CHECKOUT:-}" ] || {
      echo "label-texts: RIG_TEXTS_PREBUILT_CHECKOUT is missing" >&2
      exit 1
    }
    if [ "$(cd "$label" && pwd -P)" = "$(cd "$RIG_TEXTS_PREBUILT_CHECKOUT" && pwd -P)" ]; then
      [ "$key" = "${RIG_TEXTS_PREBUILT_KEY:-}" ] || {
        echo "label-texts: current tree differs from RIG_TEXTS_PREBUILT_KEY" >&2
        exit 1
      }
      [ -n "${RIG_TEXTS_PREBUILT_DIR:-}" ] || {
        echo "label-texts: RIG_TEXTS_PREBUILT_DIR is missing for the current tree" >&2
        exit 1
      }
    fi
  fi
  if use_prebuilt; then
    local pkg
    for pkg in workflow daemon api; do require_binary "$pkg" >/dev/null; done
  elif [ ! -f "$out/built" ]; then
    local bin
    bin=$(mktemp -d "$bin_root/build.XXXXXX")
    if ! (compile "$bin"); then
      rm -rf -- "$bin"
      echo "label-texts: go test -c of the three packages failed in $daemon" >&2
      exit 1
    fi
    touch "$bin/built"
    # Two builds of one tree at one time: the first to finish keeps its directory.
    mv -T -- "$bin" "$out" 2>/dev/null || rm -rf -- "$bin"
  fi
  [ "$only_compile" = no ] || return 0
  local entry pkg name
  for entry in "${tests[@]}"; do
    read -r pkg _ name <<<"$entry"
    # TestRigDaemonLive has no own case: with no request it fails, naming RIG_TEXTS_REQUEST.
    [ "$name" = TestRigDaemonLive ] || [ "$name" = TestRigDaemon ] || run_test "$pkg" "$name"
  done
}

# require_request exits 2 unless the request file exists.
require_request() {
  if [ ! -f "$1" ]; then
    echo "label-texts: no request file $1" >&2
    exit 2
  fi
}

# existing_parent exits 2 unless the directory that would hold file, one of the verb's outputs,
# exists.
existing_parent() {
  if [ ! -d "$(dirname -- "$1")" ]; then
    echo "label-texts: no directory for the $2 file $1" >&2
    exit 2
  fi
}

[ "$#" -ge 1 ] || usage
verb=$1
shift
case $verb in
  build)
    case "$#:${1:-}" in
      0:) only_compile=no ;;
      1:--compile) only_compile=yes ;;
      *) usage ;;
    esac
    require_tests
    require_bin
    build "$only_compile"
    ;;
  world | launch | plan-check)
    [ "$#" -eq 2 ] || usage
    require_tests
    require_bin
    require_request "$1"
    existing_parent "$2" answer
    request=$(realpath -- "$1")
    answer=$(realpath -m -- "$2")
    key=$(tree_key) || exit 1
    out="$bin_root/$key"
    case $verb in
      world) run_test workflow TestRigWorld "$request" "$answer" ;;
      launch) run_test daemon TestRigLaunch "$request" "$answer" ;;
      plan-check) run_test api TestRigPlanCheck "$request" "$answer" ;;
    esac
    ;;
  key)
    [ "$#" -eq 1 ] || usage
    if [ ! -d "$1" ]; then
      echo "label-texts: no checkout $1" >&2
      exit 2
    fi
    label=$(cd -- "$1" && pwd)
    tree_key
    ;;
  daemon)
    [ "$#" -eq 4 ] || usage
    require_tests
    require_bin
    require_request "$1"
    existing_parent "$2" ready
    existing_parent "$3" status
    existing_parent "$4" record
    key=$(tree_key) || exit 1
    out="$bin_root/$key"
    run_daemon "$(realpath -- "$1")" "$(realpath -m -- "$2")" "$(realpath -m -- "$3")" "$(realpath -m -- "$4")"
    ;;
  *) usage ;;
esac
