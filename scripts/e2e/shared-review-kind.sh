#!/usr/bin/env bash
# The shared-workspace review proof (check c53-review-workspace): a Legion reviewer, in tmux and in
# an issue pod, reads the recorded pull request commit from the issue workspace's shared object
# store through its own interface, `legion review-read file|diff`, and never the implementer's
# working copy, a Git configuration the workspace supplies or a program the repository supplies.
#
# Two arms run in turn, each a real reviewer launched through the runtime's own Spawn with the
# recorded head and base the daemon gives a reviewer (runtime.SpawnSpec's ReviewHead and
# ReviewBase). The tmux arm is TestSharedReviewerInTmuxLive (internal/runtime/tmux's
# shared_review_live_test.go): a reviewer pane on a private tmux server of this host, over a shared
# clone and an implementer's checkout of the daemon's workspace layout, every read made under the
# pane agent's own environment. The pod arm is a throwaway kind cluster with Agent Sandbox and
# gVisor (lib/kind-sandbox.sh), on which the driver TestSharedReviewerInKindLive
# (internal/daemon's shared_review_live_test.go) launches an issue's root architect, its
# implementer and its reviewer in the issue's one pod on octocat/Hello-World. This script makes the
# commits there as the implementer, and every read as the reviewer, with kubectl exec in the pod's
# roles container, inside that role's namespaces (lib/role-namespaces.sh's role_enter_sh) and under
# its agent's own environment, read from /proc/<agent>/environ.
#
# In each arm the implementer's checkout stands at the recorded head and gets a working-copy edit
# after the review started. The reviewer's file and diff reads must give the recorded commit's
# bytes. A display setting in the shared clone's configuration (diff.context=0) must change
# ordinary Git's diff and leave the reviewer's reads byte for byte as before. Under strace, ordinary
# Git must be seen opening the clone's configuration and a harmless helper (/bin/true) must be seen
# running, and the reviewer's reads must run nothing but legion and the reader's Git and name
# nothing in the clone or the checkout but the shared object store. A recorded head missing from
# the store must be refused, naming it. The state directory must hold no reviewer clone and one
# object store. Then the head moves: a commit onto the recorded head that no checkout moves to,
# and the reviewer started again at it, on its session in tmux and as its next generation in the
# pod, must read the new commit while the implementer's checkout keeps its HEAD and its second edit.
# Each observation is one file of the arm's evidence directory, and one check of this script that
# judges it, for both arms alike, named <arm>-<observation>; a missing file, a missing trace or an
# unexpected byte fails it. Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`;
# the first that fails ends the run non-zero, naming it.
#
# Run it from a checkout on an amd64 (x86_64) Linux host — the gVisor release, kind's binary and
# the static binaries it builds are amd64 only — as
#   bash scripts/e2e/shared-review-kind.sh
# with docker, go, git, kubectl, curl, jq, zstd, a tar that supports --zstd, tmux, strace (the tmux
# arm's) and dpkg-deb installed. It installs kind v0.33.0 by sha256 and makes the cluster on that
# release's node image as .github/ci-images.yaml copies it by digest (lib/kind-sandbox.sh's
# kind_sandbox_install_kind), unless LEGION_E2E_KIND names a kind binary, which then makes it on
# that kind's own default. The worker image has no strace, so the pod arm takes Debian trixie's,
# the release the image is built on: strace and libunwind8, fetched from snapshot.debian.org pinned
# by sha256, unpacked with dpkg-deb, copied into the reviewer's own /tmp, checked there against the
# pinned sha256 of each file, and run through the image's own loader with that directory as its
# library path, so no variable of the loader reaches a traced read. The pods run the worker image
# of the checkout's own commit: LEGION_E2E_IMAGE names it by digest, and where it is unset the run
# reads the digest of `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which a
# dispatch of `.github/workflows/worker-image.yaml` on the branch publishes (e2e.yaml's
# head-worker-image job makes it before the proof starts), and fails naming the tag when the
# registry has none. The image's own `legion review-read` is the reader under proof, so the image
# must be built from the commit under proof. That is why .github/e2e-scripts.json marks this proof
# dispatch_only: e2e.yaml runs it on
# `gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind`, whose checkout is the
# branch's head. The cluster is lib/kind-sandbox.sh's, the run's own, and every kubectl call names
# its kubeconfig and context, so the caller's kubeconfig is never read. The cluster is deleted on
# any exit; SHARED_REVIEW_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps the transcript, each arm's observations (tmux/ and pod/), each driver's log, the legion.yaml
# and the issue pod's manifest as the API server holds it.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${SHARED_REVIEW_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-shared-review-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/role-namespaces.sh
. "$root/scripts/e2e/lib/role-namespaces.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

cluster=legion-shared-review-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-shared-review.$$.XXXXXXXX")
check=setup
started=$SECONDS
check_started=$SECONDS
pod=

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup tears the run down and prints its last line through lib/run-verdict.sh: PASS only for a
# run that reached run_end, the script's last statement.
cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  docker rm -f "$cluster-driver" >/dev/null 2>&1 || true
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf -- "$work" || echo "could not remove the work directory $work" >&2
  run_verdict "$status" \
    "shared review kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "shared review kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# worker_image is the image the run's pod runs: LEGION_E2E_IMAGE, or the worker image of the
# checkout's own commit (lib/kind-sandbox.sh's kind_sandbox_worker_image).
worker_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  local head
  head=$(git -C "$root" rev-parse HEAD)
  kind_sandbox_worker_image "$head" ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head, by digest, or run worker-image.yaml on it"
}

# The fixture's file and the bytes each step gives it, as the tmux arm's test commits and edits
# them (shared_review_live_test.go's sharedReview* constants), and two commit IDs no store holds:
# the recorded head of the refused read, and the previous head of the full diff.
proof_file=review-proof.txt
content_base=$'same-before\nbase\nsame-after\n'
content_recorded=$'same-before\nrecorded-one\nsame-after\n'
content_moved=$'same-before\nrecorded-two\nsame-after\n'
edit_first=$'working-copy-edit\n'
edit_second=$'second-local-edit\n'
missing_head=0000000000000000000000000000000000000001
absent_previous=0000000000000000000000000000000000000002

# Debian trixie's strace and the libunwind8 it links, pinned by the sha256 of each package and of
# each file the pod arm runs: the worker image is built on trixie (worker.Dockerfile's
# runtime-base), so the image's loader and libc are the ones they were built for.
strace_deb_url=https://snapshot.debian.org/archive/debian/20250210T025228Z/pool/main/s/strace/strace_6.13%2Bds-1_amd64.deb
strace_deb_sha256=cae290b67cf835350a2cde58ca332256fba475784b3e02a9a8677d73eaf47511
libunwind_deb_url=https://snapshot.debian.org/archive/debian/20250123T024204Z/pool/main/libu/libunwind/libunwind8_1.8.1-0.1_amd64.deb
libunwind_deb_sha256=db21a86dd05c93413f0ef36282a9c64d32410d240f332273a53be1408bec1f62
strace_files_sha256="69f88291a4e47f258b8e32b089c919a247509f063ef3d6afe5389939051102b3  strace
4ee27f69f3097980f79fa22ca54f533d3dded0e8c9ca11ce8f67be241ee6dc61  libunwind-ptrace.so.0
16e5e304811046269edc71fadea00ded923d0d7c8cfac2ce4a5e1fe8447d0012  libunwind-x86_64.so.8
2da9fe641c4824df74830606e6e6b6642ed9fb530ed7a67c4aff54afa08dfa45  libunwind.so.8"

# expected_diff RECORDED prints the reader's full pull request diff of the fixture from its base to
# a head whose file holds RECORDED: three lines of context whatever the workspace's configuration
# says, and each blob named by the seven hex digits Git abbreviates an ID of so small a store to.
expected_diff() {
  local base_blob head_blob line
  base_blob=$(printf '%s' "$content_base" | git hash-object --stdin)
  head_blob=$(printf '%s' "$1" | git hash-object --stdin)
  line=$(sed -n 2p <<<"$1")
  printf 'diff --git a/%s b/%s\nindex %s..%s 100644\n--- a/%s\n+++ b/%s\n@@ -1,3 +1,3 @@\n same-before\n-base\n+%s\n same-after\n' \
    "$proof_file" "$proof_file" "${base_blob:0:7}" "${head_blob:0:7}" "$proof_file" "$proof_file" "$line"
}

# shown FILE prints FILE's bytes as one shell-quoted string, every newline among them, for a FAIL
# line: the x read after the file keeps its last newline from the substitution's trim.
shown() {
  local bytes
  bytes=$(cat -- "$1" && printf x)
  printf '%q' "${bytes%x}"
}

# require_file DIR NAME fails unless the arm's evidence holds the observation NAME.
require_file() { [ -f "$1/$2" ] || fail "the arm's evidence holds no $2"; }

# judge_bytes DIR NAME WANT fails unless observation NAME is WANT, byte for byte.
judge_bytes() {
  require_file "$1" "$2"
  cmp -s "$1/$2" <(printf '%s' "$3") || fail "$2 holds $(shown "$1/$2"), want $(printf '%q' "$3")"
  note "$2: the $(wc -c <"$1/$2") bytes expected"
}

# judge_holds DIR NAME TEXT fails unless observation NAME holds TEXT.
judge_holds() {
  require_file "$1" "$2"
  TEXT=$3 awk 'index($0, ENVIRON["TEXT"]) { found = 1 } END { exit !found }' "$1/$2" ||
    fail "$2 does not hold \"$3\": $(cat "$1/$2")"
  note "$2: $(tr '\n' ' ' <"$1/$2")"
}

# judge_launch DIR N reads launch N of the arm's reviewer (launch-N: the workspace, the commits and
# the reader's Git its agent was told, its working directory, the legion its PATH resolves and the
# legion that one runs; refs-N: `<base> <head>`) into the arm's values, and fails on a value
# missing or malformed, on refs-N naming other commits, and on an agent working in the workspace
# or the shared clone, which the layout derives from the workspace.
judge_launch() {
  local file=$1/launch-$2 line key value
  require_file "$1" "launch-$2"
  require_file "$1" "refs-$2"
  arm_workspace='' arm_head='' arm_base='' arm_git='' arm_cwd='' arm_legion='' arm_legion_exec=''
  while IFS= read -r line; do
    key=${line%%=*} value=${line#*=}
    case $key in
      LEGION_WORKSPACE) arm_workspace=$value ;;
      LEGION_REVIEW_HEAD) arm_head=$value ;;
      LEGION_REVIEW_BASE) arm_base=$value ;;
      LEGION_REVIEW_GIT) arm_git=$value ;;
      cwd) arm_cwd=$value ;;
      legion) arm_legion=$value ;;
      legion-exec) arm_legion_exec=$value ;;
    esac
  done <"$file"
  [[ $arm_head =~ ^[0-9a-f]{40}$ ]] && [[ $arm_base =~ ^[0-9a-f]{40}$ ]] ||
    fail "launch-$2 names head '$arm_head' and base '$arm_base', want two full commit IDs"
  for value in "$arm_workspace" "$arm_git" "$arm_cwd" "$arm_legion" "$arm_legion_exec"; do
    [[ $value == /* ]] || fail "launch-$2 holds '$value' where it must hold an absolute path: $(tr '\n' ' ' <"$file")"
  done
  judge_bytes "$1" "refs-$2" "$arm_base $arm_head"$'\n'
  local repo_dir owner_dir
  repo_dir=$(dirname "$arm_workspace") owner_dir=$(dirname "$(dirname "$arm_workspace")")
  arm_state=$(dirname "$(dirname "$owner_dir")")
  arm_clone=$arm_state/repos/github.com/$(basename "$owner_dir")/$(basename "$repo_dir")
  [ "$(basename "$(dirname "$owner_dir")")" = workspaces ] ||
    fail "launch-$2's workspace $arm_workspace is not <state>/workspaces/<owner>/<repo>/<issue>"
  case $arm_cwd/ in
    "$arm_workspace"/* | "$arm_clone"/*) fail "launch-$2's agent works in $arm_cwd, inside the workspace or the shared clone" ;;
  esac
  note "launch $2: head $arm_head over base $arm_base in $arm_workspace (shared clone $arm_clone); the agent works in $arm_cwd; legion $arm_legion runs $arm_legion_exec; the reader's Git is $arm_git"
}

# judge_display DIR fails unless ordinary Git's diff took the display setting: it differs from the
# reviewer's diff before the setting, has no line of context, and shows the changed line alone.
judge_display() {
  require_file "$1" ordinary-diff
  ! cmp -s "$1/ordinary-diff" "$1/baseline-diff" ||
    fail "ordinary git diff is the reviewer's diff, byte for byte: the setting changed nothing ordinary Git shows"
  awk '/^@@ -2 \+2 @@/ { hunk = 1 } /^ same-after$/ { context = 1 } END { exit !(hunk && !context) }' "$1/ordinary-diff" ||
    fail "ordinary git diff did not take diff.context=0: $(shown "$1/ordinary-diff")"
  note "ordinary-diff: $(tr '\n' ' ' <"$1/ordinary-diff")"
}

# judge_control_trace DIR fails unless ordinary Git's trace opens the shared clone's configuration:
# a trace that cannot show a configuration read could show no reader's either.
judge_control_trace() {
  require_file "$1" ordinary-trace
  CONFIG=$arm_clone/.git/config awk 'index($0, "\"" ENVIRON["CONFIG"] "\"") && /open/ && !/= -1/ { found = 1 } END { exit !found }' "$1/ordinary-trace" ||
    fail "ordinary-trace shows no open of $arm_clone/.git/config: the trace cannot see a configuration read"
  note "ordinary-trace: ordinary git diff opened $arm_clone/.git/config ($(wc -l <"$1/ordinary-trace") lines)"
}

# judge_helper_trace DIR fails unless the trace of /bin/true shows it run: a trace that cannot show
# a program run could show no driver's either.
judge_helper_trace() {
  require_file "$1" helper-trace
  awk 'index($0, "execve(\"/bin/true\"") && /= 0/ { found = 1 } END { exit !found }' "$1/helper-trace" ||
    fail "helper-trace shows no execve of /bin/true: the trace cannot see a program run"
  note "helper-trace: $(grep -F 'execve("/bin/true"' "$1/helper-trace")"
}

# trace_faults TRACE prints, one per line, what the reader's trace TRACE shows it must not do and
# what it lacks that a trace of a read must show, by the rule of the tmux arm's test
# (sharedReviewTraceFaults). It runs only the legion the PATH resolves, the legion that one runs
# and the reader's Git, and runs that Git. It reads the shared object store under the clone's
# .git/objects, and names nothing else inside the shared clone or the implementer's checkout: no
# configuration, attributes, index, ref or file of either. The workspace, the clone and its .git
# themselves it may only stat. A path is a string argument or the file a descriptor stands for,
# which strace -y prints in angle brackets, AT_FDCWD's working directory among them, so a relative
# path's base is held to the rule too.
trace_faults() {
  ALLOWED=$(printf '%s\n' "$arm_legion" "$arm_legion_exec" "$arm_git") GIT=$arm_git CLONE=$arm_clone WORKSPACE=$arm_workspace awk '
    BEGIN {
      n = split(ENVIRON["ALLOWED"], list, "\n")
      for (i = 1; i <= n; i++) if (list[i] != "") allowed[list[i]] = 1
      git = ENVIRON["GIT"]; clone = ENVIRON["CLONE"]; ws = ENVIRON["WORKSPACE"]; objects = clone "/.git/objects"
      stats["stat"] = 1; stats["lstat"] = 1; stats["newfstatat"] = 1; stats["fstatat64"] = 1; stats["statx"] = 1
    }
    function fault(text) { if (!(text in seen)) { seen[text] = 1; print text } }
    function judge(path, fd, call) {
      if (path == objects || index(path, objects "/") == 1) return
      if (path == ws || path == clone || path == clone "/.git") {
        if (fd || !(call in stats)) fault("names " path " in " call)
        return
      }
      if (index(path, ws "/") == 1 || index(path, clone "/") == 1) fault("names " path " in " call)
    }
    {
      call = $0
      sub(/^\[pid +[0-9]+\] /, "", call)
      sub(/^[0-9]+ +/, "", call)
      sub(/^<\.\.\. /, "", call)
      if (match(call, /^[a-z0-9_]+[( ]/)) call = substr(call, 1, RLENGTH - 1); else call = ""
      if (index($0, objects)) read = 1
      rest = $0
      while (match(rest, /execve\("[^"]*"/)) {
        exe = substr(rest, RSTART + 8, RLENGTH - 9)
        rest = substr(rest, RSTART + RLENGTH)
        execs++
        if (exe == git) rangit = 1
        if (!(exe in allowed)) fault("executes " exe)
      }
      rest = $0
      while (match(rest, /"\/([^"\\]|\\.)*"|<\/[^>]*>/)) {
        token = substr(rest, RSTART, RLENGTH)
        rest = substr(rest, RSTART + RLENGTH)
        judge(substr(token, 2, length(token) - 2), substr(token, 1, 1) == "<", call)
      }
    }
    END {
      if (!execs) print "records no execve"
      if (!rangit) print "records no execve of the reader Git " git
      if (!read) print "records no read of " objects
    }' "$1"
}

# judge_reader_trace DIR KIND fails unless KIND-trace, the trace of the reviewer's review-read KIND
# under the display setting, is a trace of a read with no fault (trace_faults).
judge_reader_trace() {
  local faults
  require_file "$1" "$2-trace"
  [ -s "$1/$2-trace" ] || fail "$2-trace is empty: a missing trace fails the check"
  faults=$(trace_faults "$1/$2-trace")
  [ -z "$faults" ] || fail "the trace of review-read $2: $(tr '\n' ';' <<<"$faults")"
  note "$2-trace: $(grep -c 'execve("' "$1/$2-trace") execs, each of $arm_legion, $arm_legion_exec or $arm_git; it reads $arm_clone/.git/objects and nothing else of the clone or of $arm_workspace"
}

# judge_missing DIR fails unless the read at a recorded head the store lacks was refused, naming
# that head, with no bytes.
judge_missing() {
  require_file "$1" missing-error
  require_file "$1" missing-out
  [ ! -s "$1/missing-out" ] || fail "review-read file at the absent head $missing_head printed $(shown "$1/missing-out")"
  awk '/^exit [0-9]+$/ { status = $2 } END { exit !(status != "" && status != 0) }' "$1/missing-error" ||
    fail "review-read file at the absent head $missing_head did not exit non-zero: $(tr '\n' ' ' <"$1/missing-error")"
  judge_holds "$1" missing-error "$missing_head"
}

# judge_no_clone DIR fails unless the state directory holds no reviewer clone's root, or an empty
# one (an issue pod's role-init makes it to cover it), and one Git object store, the shared clone's.
judge_no_clone() {
  require_file "$1" reviews
  grep -qxE 'absent|empty' "$1/reviews" || fail "the state directory's reviews/ holds $(tr '\n' ' ' <"$1/reviews")"
  judge_bytes "$1" object-stores "$arm_clone/.git/objects"$'\n'
  note "reviews/: $(cat "$1/reviews"); one object store, $arm_clone/.git/objects"
}

# judge_moved_launch DIR fails unless the second launch is at a head other than the first's, over
# the same base, in the same workspace.
judge_moved_launch() {
  local first_head=$arm_head first_base=$arm_base first_workspace=$arm_workspace
  judge_launch "$1" 2
  [ "$arm_head" != "$first_head" ] || fail "the reviewer was started again at the head it read before, $first_head"
  [ "$arm_base" = "$first_base" ] && [ "$arm_workspace" = "$first_workspace" ] ||
    fail "the second launch reads $arm_workspace over $arm_base, want $first_workspace over $first_base"
  arm_moved=$arm_head arm_head=$first_head
}

# judge_tmux judges the tmux arm's evidence directory DIR, one check per observation.
judge_tmux() {
  local dir=$1
  begin tmux-launch
  judge_launch "$dir" 1
  pass

  judge_first_reads tmux "$dir"

  begin tmux-moved-launch
  judge_moved_launch "$dir"
  pass

  judge_moved_reads tmux "$dir"

  begin tmux-no-clone
  judge_no_clone "$dir"
  pass
}

# judge_first_reads ARM DIR judges, one check each, what the arm observed at the first head.
judge_first_reads() {
  local arm=$1 dir=$2
  begin "$arm-implementer-before"
  judge_bytes "$dir" implementer-before "$arm_head"$'\n'"$edit_first"
  pass

  begin "$arm-recorded-file"
  judge_bytes "$dir" recorded-file "$content_recorded"
  pass

  begin "$arm-baseline-diff"
  judge_bytes "$dir" baseline-diff "$(expected_diff "$content_recorded")"$'\n'
  judge_holds "$dir" baseline-choice "full pull request diff from the merge base $arm_base: no previous head was given"
  pass

  begin "$arm-ordinary-diff"
  judge_display "$dir"
  pass

  begin "$arm-ordinary-trace"
  judge_control_trace "$dir"
  pass

  begin "$arm-helper-trace"
  judge_helper_trace "$dir"
  pass

  begin "$arm-file-trace"
  judge_reader_trace "$dir" file
  judge_bytes "$dir" setting-file "$content_recorded"
  pass

  begin "$arm-diff-trace"
  judge_reader_trace "$dir" diff
  judge_bytes "$dir" setting-diff "$(expected_diff "$content_recorded")"$'\n'
  pass

  begin "$arm-full-diff-without-prior"
  judge_bytes "$dir" full-diff-without-prior "$(expected_diff "$content_recorded")"$'\n'
  judge_holds "$dir" full-diff-choice "full pull request diff from the merge base $arm_base: the previous head $absent_previous is not in the workspace's object store"
  pass

  begin "$arm-missing-commit"
  judge_missing "$dir"
  pass

  begin "$arm-implementer-after"
  judge_bytes "$dir" implementer-after "$arm_head"$'\n'"$edit_first"
  pass
}

# judge_moved_reads ARM DIR judges, one check each, what the arm observed at the moved head.
judge_moved_reads() {
  local arm=$1 dir=$2
  begin "$arm-moved-file"
  judge_bytes "$dir" moved-file "$content_moved"
  pass

  begin "$arm-moved-diff"
  judge_bytes "$dir" moved-diff "$(expected_diff "$content_moved")"$'\n'
  pass

  begin "$arm-moved-local"
  judge_bytes "$dir" moved-local "$arm_head"$'\n'"$edit_second"
  pass
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum tmux strace dpkg-deb cmp od; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
note "$(tmux -V); $(strace -V | sed -n 1p)"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
image=$(worker_image)
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "worker image $image, for $(git -C "$root" rev-parse HEAD)"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/shared-review.test" ./internal/daemon
pass

begin strace-files
strace_dir=$work/strace
mkdir -p "$work/debs" "$strace_dir"
curl -fsSLo "$work/debs/strace.deb" "$strace_deb_url"
curl -fsSLo "$work/debs/libunwind8.deb" "$libunwind_deb_url"
printf '%s  %s\n' "$strace_deb_sha256" "$work/debs/strace.deb" "$libunwind_deb_sha256" "$work/debs/libunwind8.deb" | sha256sum --check --strict
dpkg-deb -x "$work/debs/strace.deb" "$work/debs/root"
dpkg-deb -x "$work/debs/libunwind8.deb" "$work/debs/root"
cp -L "$work/debs/root/usr/bin/strace" "$strace_dir/strace"
for library in libunwind-ptrace.so.0 libunwind-x86_64.so.8 libunwind.so.8; do
  cp -L "$work/debs/root/usr/lib/x86_64-linux-gnu/$library" "$strace_dir/$library"
done
printf '%s\n' "$strace_files_sha256" >"$strace_dir/SHA256SUMS"
(cd "$strace_dir" && sha256sum --check --strict SHA256SUMS)
note "Debian trixie's strace 6.13+ds-1 and libunwind8 1.8.1-0.1, each file at its pinned sha256"
pass

begin tmux-driver
tmux_evidence=$evidence/tmux
if ! LEGION_E2E_REVIEW_EVIDENCE=$tmux_evidence go -C "$root/packages/daemon" test -tags e2e -count=1 -timeout 20m -v \
  -run '^TestSharedReviewerInTmuxLive$' ./internal/runtime/tmux/ 2>&1 | tee "$evidence/tmux-driver.log"; then
  fail "the tmux arm's test failed; see $evidence/tmux-driver.log"
fi
missing=$(go_tests_passed "$evidence/tmux-driver.log" TestSharedReviewerInTmuxLive) ||
  fail "the tmux arm's log holds no --- PASS line for $missing"
note "the reviewer pane's observations: $(find "$tmux_evidence" -maxdepth 1 -type f -printf '%f\n' | sort | tr '\n' ' ')"
pass

judge_tmux "$tmux_evidence"

begin cluster
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin images
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

pod_evidence=$evidence/pod
mkdir -p "$pod_evidence"
in_pod() { kind_k -n legion exec "$pod" -c roles -- "$@"; }
# agent_bash is the bash program as_role runs inside a role's namespaces, as `bash -c "$agent_bash"
# agent DIR COMMAND…`: it finds the role's agent, the one child of its worker-shim (the process
# whose parent is the namespaces' PID 1 and whose argv[1] is worker-shim), and runs COMMAND in DIR,
# or in the agent's own working directory for `-`, under the agent's own environment alone, read
# from /proc/<agent>/environ.
# shellcheck disable=SC2016 # expanded by the pod's bash
agent_bash='
dir=$1
shift
shim=
for d in /proc/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  shim=${d##*/}
done
agent=
for d in /proc/[0-9]*; do
  [ -n "$shim" ] && [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = "$shim" ] || continue
  if [ -n "$agent" ]; then
    echo "the worker-shim $shim runs two processes, $agent and ${d##*/}" >&2
    exit 1
  fi
  agent=${d##*/}
done
if [ -z "$agent" ]; then
  echo "no agent runs under the worker-shim ${shim:-of this role}" >&2
  exit 1
fi
if [ "$dir" = - ]; then
  dir=$(readlink "/proc/$agent/cwd") || exit 1
fi
mapfile -d "" -t environ <"/proc/$agent/environ" || exit 1
cd "$dir" || exit 1
exec env -i "${environ[@]}" "$@"
'
# as_role ROLE DIR COMMAND… runs COMMAND in the pod as ROLE's agent runs it: inside its
# role-init's namespaces (role_enter_sh), in DIR (- for the agent's own working directory), under
# the agent's own environment alone (agent_bash). Its stdout, stderr and exit status are
# COMMAND's, and so is its stdin, which as_role_reading passes on.
as_role() { kind_k -n legion exec "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$1" bash -c "$agent_bash" agent "${@:2}"; }
as_role_reading() { kind_k -n legion exec -i "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$1" bash -c "$agent_bash" agent "${@:2}"; }

# await_driver_file FILE WHAT waits for the pod driver to write FILE, failing, with the end of its
# log, once the driver has ended without it.
await_driver_file() {
  while [ ! -s "$1" ]; do
    if ! kill -0 "$driver" 2>/dev/null; then
      [ -s "$1" ] && break
      fail "the pod driver ended before it wrote $2: $(tail -n 5 "$evidence/pod-driver.log" | tr '\n' ' ')"
    fi
    sleep 2
  done
}

# hand_to_driver FILE LINE writes LINE to FILE whole, renamed into place, for the pod driver.
hand_to_driver() {
  printf '%s\n' "$2" >"$1.part"
  mv "$1.part" "$1"
}

# await_reviewer HEAD waits, three minutes at most, until the reviewer's agent runs told HEAD:
# a launch returns once its start is sent, and the role's init prepares the review's objects before
# it starts the agent; a generation's start stops the one before it, whose init may still be ending.
# The role's shim starts its agent only once the pod driver's worker stream acknowledges its hello,
# so a driver that has ended fails the wait at once, naming its log.
await_reviewer() {
  local deadline=$((SECONDS + 180)) told=''
  until told=$(as_role reviewer - printenv LEGION_REVIEW_HEAD 2>"$work/await-reviewer.err") && [ "$told" = "$1" ]; do
    kill -0 "$driver" 2>/dev/null ||
      fail "the pod driver ended while the reviewer's agent waited to be told $1, so no worker stream answers its shim: $(tail -n 5 "$evidence/pod-driver.log" | tr '\n' ' ')(the whole log: $evidence/pod-driver.log)"
    [ "$SECONDS" -lt "$deadline" ] ||
      fail "the reviewer's agent was not told $1 within 180s: it was told '$told'; $(tr '\n' ' ' <"$work/await-reviewer.err")"
    sleep 3
  done
}

# keep_launch N writes launch N of the pod's reviewer as the tmux arm's test writes it: launch-N
# from its agent's environment and working directory, and refs-N.
keep_launch() {
  # shellcheck disable=SC2016 # expanded by the reviewer's shell in the pod
  as_role reviewer - sh -c '
    for name in LEGION_WORKSPACE LEGION_REVIEW_HEAD LEGION_REVIEW_BASE LEGION_REVIEW_GIT; do
      printf "%s=%s\n" "$name" "$(printenv "$name")"
    done
    legion=$(command -v legion) || exit 1
    printf "cwd=%s\nlegion=%s\nlegion-exec=%s\n" "$(pwd -P)" "$legion" "$(readlink -f "$legion")"' keep-launch >"$pod_evidence/launch-$1" ||
    fail "read launch $1 of the reviewer in pod $pod"
  awk -F= '$1 == "LEGION_REVIEW_BASE" { base = $2 } $1 == "LEGION_REVIEW_HEAD" { head = $2 } END { print base " " head }' \
    "$pod_evidence/launch-$1" >"$pod_evidence/refs-$1"
}

# install_strace copies the pinned strace into the reviewer's own /tmp, which each generation's
# role-init makes afresh, and checks each file there against its pinned sha256.
pod_strace=/tmp/review-proof-strace
pod_traces=/tmp/review-proof-traces
install_strace() {
  # shellcheck disable=SC2016 # expanded by the reviewer's shell in the pod
  tar -C "$strace_dir" -cf - . |
    as_role_reading reviewer - sh -c 'mkdir -p "$1" "$2" && tar -xf - -C "$1" && cd "$1" && sha256sum --check --strict SHA256SUMS' \
      install-strace "$pod_strace" "$pod_traces" ||
    fail "copy the pinned strace into the reviewer's /tmp in pod $pod, checked against its sha256"
}

# pod_traced NAME DIR COMMAND… runs COMMAND as the reviewer's agent, in DIR, through the pinned
# strace, run by the image's loader with its own directory as the library path, and keeps the
# trace as NAME-trace. COMMAND's stdout is the function's.
pod_traced() {
  local name=$1 dir=$2
  shift 2
  as_role reviewer "$dir" /lib64/ld-linux-x86-64.so.2 --library-path "$pod_strace" "$pod_strace/strace" \
    -f -q -y -s 256 -o "$pod_traces/$name.trace" -e trace=%file,%process -- "$@" ||
    fail "$* under strace, as the reviewer in $dir, exited non-zero"
  as_role reviewer - cat "$pod_traces/$name.trace" >"$pod_evidence/$name-trace" ||
    fail "read the $name trace from the reviewer's /tmp in pod $pod"
}

# review_read OUT ERR ARGS… runs `legion review-read ARGS…` as the reviewer's agent, in its own
# working directory, with the legion its PATH resolves, its stdout to OUT and its stderr to ERR.
review_read() {
  local out=$1 err=$2
  shift 2
  as_role reviewer - "$arm_legion" review-read "$@" >"$pod_evidence/$out" 2>"$pod_evidence/$err" ||
    fail "legion review-read $*, as the reviewer: $(cat "$pod_evidence/$err")"
}

# keep_implementer NAME keeps the implementer's checkout as its agent reads it: its HEAD and the
# fixture's file.
keep_implementer() {
  # shellcheck disable=SC2016 # expanded by the implementer's shell in the pod
  as_role implementer "$workspace" sh -c 'git rev-parse HEAD && cat -- "$1"' identity "$proof_file" >"$pod_evidence/$1" ||
    fail "read the implementer's checkout $workspace"
}

# edit_as_implementer CONTENT writes CONTENT to the fixture's file in the implementer's checkout,
# as its agent: a working-copy edit no commit holds.
edit_as_implementer() {
  # shellcheck disable=SC2016 # expanded by the implementer's shell in the pod
  as_role implementer "$workspace" sh -c 'printf "%s" "$1" >"$2"' edit "$1" "$proof_file" ||
    fail "edit $proof_file in the implementer's checkout $workspace"
}

begin pod-driver
pod_file=$work/pod commits_file=$work/commits result_file=$work/result moved_file=$work/moved relaunched_file=$work/relaunched done_file=$work/done
# The driver's container (lib/kind-sandbox.sh's kind_sandbox_on_kind) runs in the background, so
# the shell stays free to answer the driver's handshake, and its worker stream serves the pod's
# shims until the script writes done_file after its last read in the pod. Its output goes to its
# log alone, which the run prints once the driver has ended and reads its --- PASS line from whole.
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work" -e LEGION_E2E_POD="$pod_file" \
  -e LEGION_E2E_COMMITS="$commits_file" -e LEGION_E2E_RESULT="$result_file" \
  -e LEGION_E2E_MOVED="$moved_file" -e LEGION_E2E_RELAUNCHED="$relaunched_file" -e LEGION_E2E_DONE="$done_file" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=55m -test.v -test.run "^TestSharedReviewerInKindLive\$"' "$work/shared-review.test" \
  >"$evidence/pod-driver.log" 2>&1 &
driver=$!
await_driver_file "$pod_file" "the issue pod it launched the architect and the implementer in"
read -r where <"$pod_file"
pod=${where#*/}
cp "$work/shared-review/legion.yaml" "$evidence/legion.yaml"
kind_k -n legion get pod "$pod" -o yaml >"$evidence/pod.yaml"
note "the architect and the implementer run in pod $where"
pass

begin pod-contracts
in_pod legion version --contracts >"$pod_evidence/pod-contracts" || fail "legion version --contracts in pod $pod"
judge_holds "$pod_evidence" pod-contracts " review-shared-workspace"
as_role implementer - legion review-read --help >"$pod_evidence/review-read-help" ||
  fail "the image's legion has no review-read: $(cat "$pod_evidence/review-read-help")"
judge_holds "$pod_evidence" review-read-help "Read evidence from the recorded pull request commit"
pass

begin pod-commits
workspace=$(as_role implementer - printenv LEGION_WORKSPACE) || fail "read the implementer's LEGION_WORKSPACE in pod $pod"
# The base and the recorded head, committed in the implementer's checkout as its agent commits,
# through the image's git wrapper, so both are in the shared object store and the checkout stands
# at the recorded head.
# shellcheck disable=SC2016 # expanded by the implementer's shell in the pod
commits=$(as_role implementer "$workspace" sh -c '
  printf "%s" "$1" >"$3" && git add -- "$3" &&
  git -c user.name="Review Proof" -c user.email=review-proof@example.invalid commit -q -m "Review proof: the base" &&
  base=$(git rev-parse HEAD) &&
  printf "%s" "$2" >"$3" &&
  git -c user.name="Review Proof" -c user.email=review-proof@example.invalid commit -q -am "Review proof: the recorded head" &&
  echo "$base $(git rev-parse HEAD)"' commit "$content_base" "$content_recorded" "$proof_file") ||
  fail "commit the base and the recorded head as the implementer in $workspace: $commits"
read -r base head <<<"$commits"
[[ $base =~ ^[0-9a-f]{40}$ ]] && [[ $head =~ ^[0-9a-f]{40}$ ]] || fail "the implementer's commits are '$commits', want two full commit IDs"
hand_to_driver "$commits_file" "$base $head"
note "the implementer committed base $base and recorded head $head in $workspace"
pass

begin pod-launch
await_driver_file "$result_file" "the reviewer it launched at $head"
note "the driver launched the reviewer: $(cat "$result_file")"
await_reviewer "$head"
keep_launch 1
judge_launch "$pod_evidence" 1
[ "$arm_head $arm_base $arm_workspace" = "$head $base $workspace" ] ||
  fail "the reviewer's agent reads $arm_workspace at $arm_head over $arm_base, want $workspace at $head over $base"
pass

begin pod-strace
install_strace
note "the pinned strace is in the reviewer's $pod_strace, each file at its sha256"
pass

begin pod-implementer-before
edit_as_implementer "$edit_first"
keep_implementer implementer-before
judge_bytes "$pod_evidence" implementer-before "$arm_head"$'\n'"$edit_first"
pass

begin pod-recorded-file
review_read recorded-file recorded-file.err file "$proof_file"
judge_bytes "$pod_evidence" recorded-file "$content_recorded"
pass

begin pod-baseline-diff
review_read baseline-diff baseline-choice diff
judge_bytes "$pod_evidence" baseline-diff "$(expected_diff "$content_recorded")"$'\n'
judge_holds "$pod_evidence" baseline-choice "full pull request diff from the merge base $arm_base: no previous head was given"
pass

begin pod-ordinary-diff
clone=$arm_clone
in_pod git config --file "$clone/.git/config" diff.context 0 || fail "set diff.context=0 in $clone/.git/config"
note "set diff.context=0 in the shared clone's $clone/.git/config"
as_role reviewer "$workspace" git diff "$arm_base" "$arm_head" -- "$proof_file" >"$pod_evidence/ordinary-diff" ||
  fail "ordinary git diff, as the reviewer in $workspace"
judge_display "$pod_evidence"
pass

begin pod-ordinary-trace
pod_traced ordinary "$workspace" git diff "$arm_base" "$arm_head" -- "$proof_file" >/dev/null
judge_control_trace "$pod_evidence"
pass

begin pod-helper-trace
pod_traced helper - /bin/true
judge_helper_trace "$pod_evidence"
pass

begin pod-file-trace
pod_traced file - "$arm_legion" review-read file "$proof_file" >"$pod_evidence/setting-file"
judge_reader_trace "$pod_evidence" file
judge_bytes "$pod_evidence" setting-file "$content_recorded"
pass

begin pod-diff-trace
pod_traced diff - "$arm_legion" review-read diff >"$pod_evidence/setting-diff"
judge_reader_trace "$pod_evidence" diff
judge_bytes "$pod_evidence" setting-diff "$(expected_diff "$content_recorded")"$'\n'
pass

begin pod-full-diff-without-prior
review_read full-diff-without-prior full-diff-choice diff "$absent_previous"
judge_bytes "$pod_evidence" full-diff-without-prior "$(expected_diff "$content_recorded")"$'\n'
judge_holds "$pod_evidence" full-diff-choice "full pull request diff from the merge base $arm_base: the previous head $absent_previous is not in the workspace's object store"
pass

begin pod-missing-commit
missing_status=0
as_role reviewer - env "LEGION_REVIEW_HEAD=$missing_head" "$arm_legion" review-read file "$proof_file" \
  >"$pod_evidence/missing-out" 2>"$pod_evidence/missing-error" || missing_status=$?
printf 'exit %s\n' "$missing_status" >>"$pod_evidence/missing-error"
judge_missing "$pod_evidence"
pass

begin pod-implementer-after
keep_implementer implementer-after
judge_bytes "$pod_evidence" implementer-after "$arm_head"$'\n'"$edit_first"
pass

begin pod-moved-launch
# The pull request moves: a commit onto the recorded head, made as the implementer with Git's
# plumbing through an index of its own, so its checkout keeps its HEAD and its edit, and the
# reviewer's next generation launched at it by the driver.
# shellcheck disable=SC2016 # expanded by the implementer's shell in the pod
moved=$(as_role implementer "$workspace" sh -c '
  index=$(mktemp) && rm -f "$index" &&
  blob=$(printf "%s" "$2" | git hash-object -w --stdin) &&
  GIT_INDEX_FILE=$index git read-tree "$1" &&
  GIT_INDEX_FILE=$index git update-index --cacheinfo "100644,$blob,$3" &&
  tree=$(GIT_INDEX_FILE=$index git write-tree) && rm -f "$index" &&
  git -c user.name="Review Proof" -c user.email=review-proof@example.invalid commit-tree "$tree" -p "$1" -m "Review proof: the moved head"' \
  moved "$arm_head" "$content_moved" "$proof_file") ||
  fail "commit the moved head onto $arm_head as the implementer in $workspace: $moved"
[[ $moved =~ ^[0-9a-f]{40}$ ]] || fail "the moved head is '$moved', want a full commit ID"
hand_to_driver "$moved_file" "$moved"
await_driver_file "$relaunched_file" "the reviewer it launched again at $moved"
note "the driver launched the reviewer's next generation: $(cat "$relaunched_file")"
await_reviewer "$moved"
keep_launch 2
judge_moved_launch "$pod_evidence"
[ "$arm_moved" = "$moved" ] || fail "the reviewer's agent was told $arm_moved, want the moved head $moved"
pass

begin pod-moved-file
edit_as_implementer "$edit_second"
review_read moved-file moved-file.err file "$proof_file"
judge_bytes "$pod_evidence" moved-file "$content_moved"
pass

begin pod-moved-diff
review_read moved-diff moved-diff.err diff
judge_bytes "$pod_evidence" moved-diff "$(expected_diff "$content_moved")"$'\n'
pass

begin pod-moved-local
keep_implementer moved-local
judge_bytes "$pod_evidence" moved-local "$arm_head"$'\n'"$edit_second"
pass

begin pod-no-clone
# As the roles container sees the issue's volume, under no role's cover of reviews/.
# shellcheck disable=SC2016 # expanded by the pod's shell
in_pod sh -c 'if [ ! -e "$1" ]; then echo absent; elif [ -z "$(ls -A "$1")" ]; then echo empty; else ls -A "$1"; fi' reviews "$arm_state/reviews" \
  >"$pod_evidence/reviews" || fail "read $arm_state/reviews in pod $pod"
in_pod find "$arm_state" -type d -path '*/objects/pack' -prune -print >"$work/packs" || fail "find the Git object stores under $arm_state in pod $pod"
sed 's#/pack$##' "$work/packs" >"$pod_evidence/object-stores"
judge_no_clone "$pod_evidence"
pass

begin pod-driver-end
# The pod's last read is done: the driver, whose worker stream served each read, may end.
hand_to_driver "$done_file" "reads done"
wait "$driver" || fail "the pod driver failed: $(tail -n 5 "$evidence/pod-driver.log" | tr '\n' ' ')(the whole log: $evidence/pod-driver.log)"
sed 's/^/   driver: /' "$evidence/pod-driver.log"
missing=$(go_tests_passed "$evidence/pod-driver.log" TestSharedReviewerInKindLive) ||
  fail "the pod driver's log holds no --- PASS line for $missing"
pass

# This run's drivers relaunch the reviewer at the moved head through the runtime;
# review-head-relaunch.sh proves that a whole booted daemon relaunches it there itself before it
# sends the review task.

run_end
