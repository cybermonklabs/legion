#!/usr/bin/env bash
# C53: ordinary writable review work in real tmux and gVisor issue-pod launches, fresh at A and
# resumed at B. Both arms execute testdata/shared-review/proof.sh in the actual agent cwd/env and
# use its one verify.py. The tmux arm also runs all four isolated failure controls.
# Both arms then resume reviewer sessions recorded in directories that still exist with the real
# pinned Oh My Pi, which must run in LEGION_WORKSPACE at the recorded commit, beside negative
# controls without --resume-in-cwd; a second issue pod shows the unsupported route once.
#
# Run on the existing amd64 GitHub-hosted surface:
#   gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind
# Requires docker, go, git, python3, kubectl, curl, jq, zstd, tar --zstd and tmux, and
# LEGION_OMP_PATH naming the pinned Oh My Pi, which e2e.yaml installs for this row. The head
# worker image is mandatory, by digest. No strace download, native debugger privilege or new CI job.
# SHARED_REVIEW_EVIDENCE_DIR retains commands, outputs, pdb input/output, provenance, launch and
# session records, actual pod image metadata, source revision and the drivers' PASS lines.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
fixture=$root/scripts/e2e/testdata/shared-review
evidence=${SHARED_REVIEW_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-shared-review-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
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

worker_image() {
  if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
    echo "$LEGION_E2E_IMAGE"
    return
  fi
  kind_sandbox_worker_image "$source" ||
    fail "no worker image sha-${source:0:12}; run worker-image.yaml for $source or set LEGION_E2E_IMAGE by digest"
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail 'this kind/gVisor proof requires amd64'
for tool in docker go git python3 kubectl curl jq zstd tar sha256sum sha512sum tmux; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail 'tar needs --zstd'
[ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$LEGION_OMP_PATH" ] ||
  fail 'LEGION_OMP_PATH must name the pinned Oh My Pi, an executable, which the tmux arm runs in its panes'
[[ $("$LEGION_OMP_PATH" --help 2>&1) == *--resume-in-cwd* ]] ||
  fail "the Oh My Pi at $LEGION_OMP_PATH does not take --resume-in-cwd, which every resume the runtime makes carries"
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names unavailable $kind_bin"
else
  kind_sandbox_install_kind "$work"
fi
source=$(git -C "$root" rev-parse HEAD)
printf '%s\n' "$source" >"$evidence/source-revision"
image=$(worker_image)
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail 'the head worker image must be named by digest'
printf '%s\n' "$image" >"$evidence/worker-image"
note "source $source; worker image $image; kind $("$kind_bin" version); $(tmux -V)"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/shared-review.test" ./internal/daemon
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/review-launcher.test" ./internal/launcher
pass

begin tmux-driver
# The tmux arm's resume-directory subtests run the pinned Oh My Pi LEGION_OMP_PATH names in their
# panes (testbin.OMP reads it as LEGION_TEST_OMP).
if ! LEGION_E2E_REVIEW_SOURCE=$source LEGION_E2E_REVIEW_EVIDENCE=$evidence/tmux LEGION_TEST_OMP=$LEGION_OMP_PATH \
  go -C "$root/packages/daemon" test -tags e2e -count=1 -timeout 20m -v \
    -run '^TestSharedReviewerInTmuxLive$' ./internal/runtime/tmux/ 2>&1 | tee "$evidence/tmux-driver.log"; then
  fail "tmux driver or an intended-diagnostic control failed; see $evidence/tmux-driver.log"
fi
missing=$(go_tests_passed "$evidence/tmux-driver.log" TestSharedReviewerInTmuxLive) ||
  fail "no actual --- PASS line for $missing"
for diagnostic in C53_CWD C53_EXTERNAL_DIFF C53_HEAD C53_PROVENANCE; do
  grep -Fq "PASS control $diagnostic: intended invariant rejected, all other observations passed" "$evidence/tmux-driver.log" ||
    fail "no executed intended-diagnostic control for $diagnostic"
done
for recorded in retired-review-clone former-workspace; do
  for stage in control-without-resume-in-cwd resumed-by-file resumed-by-id; do
    grep -Fq "PASS resume-directory $recorded $stage: " "$evidence/tmux-driver.log" ||
      fail "no real Oh My Pi resume-directory result for $recorded $stage"
  done
done
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
docker exec "$kind_node" crictl inspecti -o json "$image" >"$evidence/worker-image.json"
image_source=$(jq -r '.info.imageSpec.config.Labels["org.opencontainers.image.revision"]' "$evidence/worker-image.json")
[ "$image_source" = "$source" ] || fail "worker image source is $image_source, not checkout $source"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

pod_evidence=$evidence/pod
mkdir -p "$pod_evidence"
in_pod() { kind_k -n legion exec "$pod" -c roles -- "$@"; }
# The agent under the role's worker-shim, found in the role's own /proc as $agent: the one child
# of the one worker-shim whose parent is the namespaces' PID 1.
# shellcheck disable=SC2016 # expanded inside the role's namespaces
find_agent='
shim=
for d in /proc/[0-9]*; do
  [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = 1 ] || continue
  [ "$(tr "\0" "\n" 2>/dev/null <"$d/cmdline" | sed -n 2p)" = worker-shim ] || continue
  [ -z "$shim" ] || { echo "two worker-shims: $shim and ${d##*/}" >&2; exit 1; }
  shim=${d##*/}
done
agent=
for d in /proc/[0-9]*; do
  [ -n "$shim" ] && [ "$(sed -n "s/^PPid:[[:space:]]*//p" "$d/status" 2>/dev/null)" = "$shim" ] || continue
  [ -z "$agent" ] || { echo "two agents: $agent and ${d##*/}" >&2; exit 1; }
  agent=${d##*/}
done
[ -n "$agent" ] || { echo "no agent under worker-shim ${shim:-missing}" >&2; exit 1; }
'
# Read the actual agent under the shim, not the harness's ambient cwd or environment.
# shellcheck disable=SC2016 # expanded inside the role's namespaces
agent_bash='
dir=$1
shift
'"$find_agent"'
if [ "$dir" = - ]; then dir=$(readlink "/proc/$agent/cwd") || exit 1; fi
mapfile -d "" -t environ <"/proc/$agent/environ" || exit 1
cd "$dir" || exit 1
exec env -i "${environ[@]}" "$@"
'
# What the role's own /proc says of its agent: pid=, cwd=, generation= (its LEGION_GENERATION)
# and one argv= line for each word of its command line.
# shellcheck disable=SC2016 # expanded inside the role's namespaces
agent_proc_bash="$find_agent"'
printf "pid=%s\n" "$agent"
printf "cwd=%s\n" "$(readlink "/proc/$agent/cwd")"
tr "\0" "\n" <"/proc/$agent/environ" | sed -n "s/^LEGION_GENERATION=/generation=/p"
tr "\0" "\n" <"/proc/$agent/cmdline" | sed "s/^/argv=/"
'
# as_role_in POD ROLE DIR COMMAND...: COMMAND as ROLE's agent in POD, in DIR (- for the agent's
# cwd), under that agent's environment alone; as_role_reading_in passes stdin through as well.
as_role_in() { kind_k -n legion exec "$1" -c roles -- sh -c "$role_enter_sh" role-enter "$2" bash -c "$agent_bash" agent "${@:3}"; }
as_role_reading_in() { kind_k -n legion exec -i "$1" -c roles -- sh -c "$role_enter_sh" role-enter "$2" bash -c "$agent_bash" agent "${@:3}"; }
as_role() { as_role_in "$pod" "$@"; }
as_role_reading() { as_role_reading_in "$pod" "$@"; }
agent_proc_in() { kind_k -n legion exec "$1" -c roles -- sh -c "$role_enter_sh" role-enter "$2" bash -c "$agent_proc_bash" agent-proc; }

await_driver_file() {
  while [ ! -s "$1" ]; do
    if ! kill -0 "$driver" 2>/dev/null; then
      [ -s "$1" ] && break
      fail "pod driver ended before $2; see $evidence/pod-driver.log"
    fi
    sleep 2
  done
}
hand_to_driver() { printf '%s\n' "$2" >"$1.part"; mv "$1.part" "$1"; }
await_reviewer() {
  local deadline=$((SECONDS + 180)) told=''
  # shellcheck disable=SC2016 # evaluated under the captured reviewer environment
  until told=$(as_role reviewer - sh -c 'grep -qx "head=$LEGION_REVIEW_HEAD" "$LEGION_WORKSPACE/.c53-reviewer-agent" && printenv LEGION_REVIEW_HEAD' 2>"$work/await-reviewer.err") && [ "$told" = "$1" ]; do
    kill -0 "$driver" 2>/dev/null || fail "pod driver's worker stream ended; see $evidence/pod-driver.log"
    [ "$SECONDS" -lt "$deadline" ] || fail "reviewer was told '$told', not $1: $(cat "$work/await-reviewer.err")"
    sleep 3
  done
}

# Both arms execute this exact observation program, then this exact verifier. Files are copied
# only after the role command has finished; no test-only shell in the host substitutes for it.
pod_observe() {
  local stage=$1 recorded=$2 session=$3
  as_role reviewer - bash "$pod_fixture/proof.sh" observe "$pod_fixture/evidence/$stage" \
    "$workspace" "$recorded" "$base" "$source" "$actual_image" pod "$stage" "$session" ||
    fail "reviewer observation setup failed at $stage (not negative-control evidence)"
  as_role reviewer - tar -C "$pod_fixture/evidence" -cf - "$stage" | tar -C "$pod_evidence" -xf - ||
    fail "copy $stage reviewer evidence"
  as_role reviewer - cat "$workspace/.c53-reviewer-agent" >"$pod_evidence/$stage-agent"
  as_role reviewer - cat "$workspace/.c53-reviewer-agent.argv" >"$pod_evidence/$stage-agent.argv"
  sed -n 's/^session=//p' "$pod_evidence/$stage-agent" >"$pod_evidence/$stage/agent-session"
  sed -n 's/^mode=//p' "$pod_evidence/$stage-agent" >"$pod_evidence/$stage/agent-mode"
  if [ "$stage" = resumed ]; then
    python3 "$fixture/verify.py" relaunch "$pod_evidence/$stage" "$pod_evidence/fresh" | tee "$pod_evidence/$stage-verifier.log"
  else
    python3 "$fixture/verify.py" round "$pod_evidence/$stage" | tee "$pod_evidence/$stage-verifier.log"
  fi
}

# make_former_workspace POD ROLE WORKSPACE FORMER HEAD OUT: ROLE makes FORMER, the ordinary
# workspace path of another owner and repository for the issue, as a detached worktree of
# WORKSPACE's clone at HEAD, with ordinary git. OUT/former-workspace-make records whether the role
# could; a refusal fails the stage.
make_former_workspace() {
  local status=0
  as_role_in "$1" "$2" "$3" git worktree add --detach "$4" "$5" >"$6/former-workspace-make.out" 2>"$6/former-workspace-make.err" || status=$?
  printf 'role=%s status=%s path=%s head=%s\n' "$2" "$status" "$4" "$5" >"$6/former-workspace-make"
  [ "$status" = 0 ] || fail "the $2 role could not make the former workspace $4 (status $status); see $6/former-workspace-make.err"
  [ "$(as_role_in "$1" reviewer "$4" git rev-parse HEAD)" = "$5" ] || fail "the former workspace $4 is not at $5"
}

# record_session POD WRAPPER DIR SESSION OUT: setup, not evidence. The reviewer's role shell runs
# WRAPPER's record in DIR, which starts SESSION there with the image's Oh My Pi, under the home and
# environment its agent mode uses, and saves it. OUT is its answer, which must name DIR.
record_session() {
  as_role_in "$1" reviewer "$3" sh "$2" record "$4" >"$5" 2>"$5.err" ||
    fail "setup: recording the session $4 in $3 failed; see $5.err"
  [ "$(jq -r .workingDir "$5")" = "$3" ] && [ "$(jq -r .sessionId "$5")" = "$4" ] ||
    fail "setup: the session recorded in $3 is $(cat "$5")"
}

# await_agent POD ROLE GENERATION OUT: waits up to 180 s for ROLE's agent in POD to be the one of
# GENERATION, and writes what its /proc says (agent_proc_in) to OUT. While a generation ends as
# the next starts, two role-inits run, and role_enter_sh enters neither.
await_agent() {
  local deadline=$((SECONDS + 180))
  until agent_proc_in "$1" "$2" >"$4" 2>"$4.err" && grep -qx "generation=$3" "$4"; do
    kill -0 "$driver" 2>/dev/null || fail "pod driver's worker stream ended; see $evidence/pod-driver.log"
    [ "$SECONDS" -lt "$deadline" ] || fail "no $2 agent of generation $3 runs in $1: $(cat "$4.err" "$4")"
    sleep 3
  done
}

# follows FILE WORD NEXT: FILE's argv= lines hold WORD with NEXT right after it.
follows() {
  awk -v word="argv=$2" -v after="argv=$3" 'before == word && $0 == after { found = 1 } { before = $0 } END { exit !found }' "$1"
}

# observe_resume STAGE DIR HEAD FLAGGED SESSION: once the driver has resumed SESSION for STAGE of
# pod-resume-directory, the reviewer's agent of that generation must run in DIR at HEAD. Its
# command line must follow --resume=SESSION with --resume-in-cwd where FLAGGED is yes and hold no
# --resume-in-cwd where it is no, and the runtime's argv, as the wrapper kept it, must hold the
# option after the session either way. The former workspace must still be there at A, and a
# resume of the retired review clone's session must not see that clone.
observe_resume() {
  local stage=$1 want=$2 want_head=$3 flagged=$4 session=$5 out generation
  out=$resume_evidence/$stage
  mkdir -p "$out"
  await_driver_file "$resume_dir/$stage" "the $stage resume"
  cp "$resume_dir/$stage" "$out/driver-launch"
  generation=$(sed -n 's/.* generation=\([0-9]*\) .*/\1/p' "$out/driver-launch")
  await_agent "$pod" reviewer "$generation" "$out/proc"
  sed -n 's/^cwd=//p' "$out/proc" >"$out/cwd"
  as_role reviewer - git rev-parse HEAD >"$out/head" 2>"$out/head.err" ||
    fail "$stage: git rev-parse HEAD in the agent's directory failed; see $out/head.err"
  as_role reviewer - cat "$pod_fixture/argv-reviewer-$generation" >"$out/runtime-argv.lines" ||
    fail "$stage: the wrapper kept no runtime argv for generation $generation"
  sed 's/^/argv=/' "$out/runtime-argv.lines" >"$out/runtime-argv"
  as_role reviewer "$former_workspace" git rev-parse HEAD >"$out/former-workspace-head" 2>"$out/former-workspace-head.err" ||
    fail "$stage: the former workspace $former_workspace is gone; see $out/former-workspace-head.err"
  # shellcheck disable=SC2016 # expanded by the reviewer's shell
  as_role reviewer - sh -c 'if [ -e "$1" ]; then echo present; else echo absent; fi' seen "$retired_clone" >"$out/retired-review-clone-seen"
  [ "$(cat "$out/cwd")" = "$want" ] && [ "$(cat "$out/head")" = "$want_head" ] ||
    fail "$stage: the resumed agent runs in $(cat "$out/cwd") at $(cat "$out/head"), want $want at $want_head"
  [ "$(cat "$out/former-workspace-head")" = "$head" ] ||
    fail "$stage: the former workspace is at $(cat "$out/former-workspace-head"), not $head"
  case $stage in
  retired-review-clone*)
    [ "$(cat "$out/retired-review-clone-seen")" = absent ] ||
      fail "$stage: the resumed reviewer sees $retired_clone, which its role-init covers"
    ;;
  esac
  follows "$out/runtime-argv" "--resume=$session" --resume-in-cwd ||
    fail "$stage: the runtime's argv does not follow --resume=$session with --resume-in-cwd; see $out/runtime-argv"
  if [ "$flagged" = yes ]; then
    follows "$out/proc" "--resume=$session" --resume-in-cwd ||
      fail "$stage: the agent's command line does not follow --resume=$session with --resume-in-cwd; see $out/proc"
  else
    grep -qxF -- "argv=--resume=$session" "$out/proc" && ! grep -qxF -- 'argv=--resume-in-cwd' "$out/proc" ||
      fail "$stage: the control's agent command line must name --resume=$session and no --resume-in-cwd; see $out/proc"
  fi
  echo "PASS resume-directory pod $stage: session $session runs in $want at $want_head" | tee "$out/verdict"
  hand_to_driver "$resume_dir/$stage.done" observed
}

begin pod-driver
pod_file=$work/pod commits_file=$work/commits result_file=$work/result moved_file=$work/moved relaunched_file=$work/relaunched done_file=$work/done
# The resume-directory and unsupported-route stages' handshakes with the driver, one file each.
resume_dir=$work/resume-directory
mkdir -p "$resume_dir"
# Keep the driver's worker stream alive THROUGH the final role observation. A shim starts its
# agent only after that stream acknowledges hello; ending the driver earlier breaks Resume.
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work" -e LEGION_E2E_POD="$pod_file" \
  -e LEGION_E2E_COMMITS="$commits_file" -e LEGION_E2E_RESULT="$result_file" \
  -e LEGION_E2E_MOVED="$moved_file" -e LEGION_E2E_RELAUNCHED="$relaunched_file" -e LEGION_E2E_DONE="$done_file" \
  -e LEGION_E2E_RESUME_DIRECTORY="$resume_dir" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=65m -test.v -test.run "^TestSharedReviewerInKindLive\$"' "$work/shared-review.test" \
  >"$evidence/pod-driver.log" 2>&1 &
driver=$!
await_driver_file "$pod_file" 'the architect/implementer pod'
read -r where <"$pod_file"
pod=${where#*/}
cp "$work/shared-review/legion.yaml" "$evidence/legion.yaml"
kind_k -n legion get pod "$pod" -o json >"$evidence/pod.json"
kind_k -n legion get pod "$pod" -o yaml >"$evidence/pod.yaml"
actual_image=$(jq -r '.status.containerStatuses[] | select(.name == "roles") | .imageID' "$evidence/pod.json")
requested_image=$(jq -r '.spec.containers[] | select(.name == "roles") | .image' "$evidence/pod.json")
[ "$requested_image" = "$image" ] && [[ $actual_image == *"@${image#*@}" ]] ||
  fail "pod roles image is $requested_image / $actual_image, expected $image"
printf '%s\n' "$actual_image" >"$pod_evidence/actual-image-id"
in_pod legion version >"$pod_evidence/legion-version"
in_pod legion version --contracts >"$pod_evidence/pod-contracts"
pass

begin launcher-namespace-regressions
# Run in the throwaway kind issue pod, never the Legion development pod or a builds Job. No
# privilege is added. A skipped namespace test is NOT verification: every named row must print --- PASS.
namespace_dir=/legion/scratch/tmp/c53-launcher-$cluster
in_pod mkdir -p "$namespace_dir"
tar -C "$work" -cf - review-launcher.test |
  kind_k -n legion exec -i "$pod" -c roles -- tar -C "$namespace_dir" -xf -
namespace_tests=(
  TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace
  TestTheReviewersLaunchCommitGitRunsInTheRolesOwnUserNamespace
  TestAReviewerFirstOnANewVolumeReachesItsLaunchCommitGitWithNoScratch
  TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns
)
namespace_pattern=$(IFS='|'; echo "${namespace_tests[*]}")
if ! in_pod env TMPDIR="$namespace_dir" XDG_CACHE_HOME="$namespace_dir/cache" GITHUB_ACTIONS=true \
  "$namespace_dir/review-launcher.test" -test.count=1 -test.timeout=10m -test.v -test.run "^($namespace_pattern)$" \
  2>&1 | tee "$evidence/launcher-namespace.log"; then
  fail "launcher namespace regressions failed; see $evidence/launcher-namespace.log"
fi
missing=$(go_tests_passed "$evidence/launcher-namespace.log" "${namespace_tests[@]}") ||
  fail "namespace regression has no actual --- PASS line: $missing"
in_pod rm -rf -- "$namespace_dir"
pass

begin pod-commits
workspace=$(as_role implementer - printenv LEGION_WORKSPACE)
# shellcheck disable=SC2016 # evaluated under the implementer's captured environment
pod_fixture=$(as_role implementer - bash -c 'mktemp -d "${TMPDIR:?}/c53-fixture.XXXXXXXX"')
tar -C "$fixture" -cf - . | as_role_reading implementer - tar -C "$pod_fixture" -xf -
as_role implementer - mkdir -p "$pod_fixture/commits"
as_role implementer "$workspace" bash "$pod_fixture/proof.sh" init "$pod_fixture/commits"
base=$(as_role implementer - cat "$pod_fixture/commits/base")
head=$(as_role implementer - cat "$pod_fixture/commits/head")
[[ $base =~ ^[0-9a-f]{40}$ ]] && [[ $head =~ ^[0-9a-f]{40}$ ]] || fail 'fixture did not commit base and A'
hand_to_driver "$commits_file" "$base $head"
pass

begin pod-fresh
await_driver_file "$result_file" "fresh reviewer at $head"
cp "$result_file" "$pod_evidence/driver-result"
await_reviewer "$head"
# The agent stand-in records the actual runtime's chosen session and resume arguments. It never
# opens the placeholder session database or invokes a model; shell/tool behavior is real.
as_role reviewer - cat "$workspace/.c53-reviewer-agent" >"$pod_evidence/fresh-agent"
session=$(sed -n 's/^session=//p' "$pod_evidence/fresh-agent")
grep -qx 'mode=fresh' "$pod_evidence/fresh-agent" && [ -n "$session" ] || fail 'no fresh agent session observation'
pod_observe fresh "$head" "$session"
pass

begin pod-resumed
# Normal test-owned workflow moves the actual checkout to B. No private index/commit-tree trick,
# fetch-as-checkout claim, reset, clean, or change to unrelated files.
moved=$(as_role implementer "$workspace" bash "$pod_fixture/proof.sh" advance)
[[ $moved =~ ^[0-9a-f]{40}$ ]] && [ "$moved" != "$head" ] || fail 'fixture did not advance to B'
hand_to_driver "$moved_file" "$moved $session"
await_driver_file "$relaunched_file" "resumed reviewer at $moved"
cp "$relaunched_file" "$pod_evidence/driver-relaunched"
await_reviewer "$moved"
as_role reviewer - cat "$workspace/.c53-reviewer-agent" >"$pod_evidence/resumed-agent"
grep -qx 'mode=resumed' "$pod_evidence/resumed-agent" && grep -qx "session=$session" "$pod_evidence/resumed-agent" ||
  fail 'resumed agent did not retain its recorded session'
pod_observe resumed "$moved" "$session"
pass

begin pod-resume-directory
# The image's own Oh My Pi, run by testdata's real-omp.sh under a file-storage home in the
# fixture's directory under the reviewer's TMPDIR, resumes reviewer sessions recorded outside the
# workspace. Setup, which is no evidence: the implementer makes the former ordinary workspace of
# another owner and repository for this issue, a detached worktree at A that stays on the volume;
# the reviewer makes the retired review clone's path under its own generation's cover of the
# reviews directory; and the reviewer's role shell records one session in each with the same
# wrapper. The driver then resumes each by its id, and the script reads the agent's /proc and HEAD.
resume_evidence=$pod_evidence/resume-directory
mkdir -p "$resume_evidence"
wrapper=$pod_fixture/real-omp.sh
retired_clone=${workspace%/workspaces/*}/reviews/${workspace#*/workspaces/}
former_workspace=${workspace%/workspaces/*}/workspaces/acme-former/gadgets/${workspace##*/}
printf 'workspace=%s\nrecorded-head=%s\nretired-review-clone=%s\nformer-workspace=%s\nformer-workspace-head=%s\n' \
  "$workspace" "$moved" "$retired_clone" "$former_workspace" "$head" >"$resume_evidence/directories"
make_former_workspace "$pod" implementer "$workspace" "$former_workspace" "$head" "$resume_evidence"
as_role reviewer - mkdir -p "$retired_clone" || fail "the reviewer could not make $retired_clone under its cover"
# Whether the reviewer's mkdir reached the volume, read in the container's own view of it.
# shellcheck disable=SC2016 # expanded by the pod's shell
in_pod sh -c 'if [ -e "$1" ]; then echo present; else echo absent; fi' on-volume "$retired_clone" >"$resume_evidence/retired-review-clone-on-volume"
session_retired=$(python3 -c 'import uuid; print(uuid.uuid4())')
session_former=$(python3 -c 'import uuid; print(uuid.uuid4())')
record_session "$pod" "$wrapper" "$retired_clone" "$session_retired" "$resume_evidence/setup-retired-review-clone.json"
record_session "$pod" "$wrapper" "$former_workspace" "$session_former" "$resume_evidence/setup-former-workspace.json"
hand_to_driver "$resume_dir/sessions" "$wrapper $session_retired $session_former"
observe_resume former-workspace-control "$former_workspace" "$head" no "$session_former"
observe_resume former-workspace "$workspace" "$moved" yes "$session_former"
observe_resume retired-review-clone "$workspace" "$moved" yes "$session_retired"
observe_resume retired-review-clone-without-option "$workspace" "$moved" no "$session_retired"
pass

begin pod-missing-commit
# The tester's stage (never merged): a real reviewer launch told a recorded head the shared store
# lacks. The head is that of a closed octocat/Hello-World pull request whose fork is deleted; its
# parent is the master tip the workspace stands on. The reviewer's role-init must fetch it from
# GitHub before the agent starts. Then a launch told an id GitHub does not hold must stop in
# role-init with its cause, and no agent of that generation may start.
missing_evidence=$pod_evidence/missing-commit
mkdir -p "$missing_evidence"
missing_head=58160206eef3b206f4ac14f4fa47d3c6de93a9e2
missing_base=7fd1a60b01f91b314f59955a4e4d4e80d8edf11d
absent_head=1234567890123456789012345678901234567890
if as_role implementer "$workspace" git cat-file -e "$missing_head" 2>/dev/null; then
  fail "the shared store already holds $missing_head, so the launch would fetch nothing"
fi
echo absent >"$missing_evidence/missing-head-before"
as_role implementer "$workspace" git cat-file -t "$missing_base" >"$missing_evidence/base-before" ||
  fail "the shared store lacks the base $missing_base"
hand_to_driver "$resume_dir/missing-commit-ready" ready
await_driver_file "$resume_dir/missing-commit" 'the reviewer launch at a head the store lacks'
cp "$resume_dir/missing-commit" "$missing_evidence/driver-launch"
await_agent "$pod" reviewer 7 "$missing_evidence/proc"
sed -n 's/^cwd=//p' "$missing_evidence/proc" >"$missing_evidence/cwd"
as_role reviewer - git rev-parse HEAD >"$missing_evidence/head" 2>"$missing_evidence/head.err" ||
  fail "git rev-parse HEAD in the reviewer's directory failed; see $missing_evidence/head.err"
# shellcheck disable=SC2016 # expanded by the reviewer's shell
as_role reviewer - sh -c 'printf "LEGION_REVIEW_HEAD=%s\nLEGION_REVIEW_BASE=%s\n" "$LEGION_REVIEW_HEAD" "$LEGION_REVIEW_BASE"' >"$missing_evidence/told"
as_role reviewer - git cat-file -t "$missing_head" >"$missing_evidence/fetched-type" 2>"$missing_evidence/fetched-type.err" ||
  fail "the reviewer's store lacks $missing_head after its launch; see $missing_evidence/fetched-type.err"
as_role reviewer - git show --stat --format='commit %H%nparents %P%nauthor %an%nsubject %s' "$missing_head" >"$missing_evidence/fetched-show" ||
  fail "git show $missing_head as the reviewer failed"
as_role reviewer - cat "$workspace/.c53-reviewer-agent" >"$missing_evidence/agent-record"
kind_k -n legion logs "$pod" -c roles >"$missing_evidence/roles.log" 2>&1 || true
grep -F "recorded review commits verified in $workspace: head $missing_head, base $missing_base" "$missing_evidence/roles.log" >"$missing_evidence/verified-line" || true
[ "$(cat "$missing_evidence/cwd")" = "$workspace" ] ||
  fail "the reviewer launched at the missing head runs in $(cat "$missing_evidence/cwd"), not $workspace"
grep -qx "LEGION_REVIEW_HEAD=$missing_head" "$missing_evidence/told" && grep -qx "head=$missing_head" "$missing_evidence/agent-record" ||
  fail "the reviewer was not told $missing_head; see $missing_evidence/told and agent-record"
[ "$(cat "$missing_evidence/fetched-type")" = commit ] || fail "$missing_head is a $(cat "$missing_evidence/fetched-type") in the reviewer's store"
grep -qx "parents $missing_base" "$missing_evidence/fetched-show" || fail "$missing_head's parent is not $missing_base; see $missing_evidence/fetched-show"
echo "PASS missing-commit: generation 7 told $missing_head, absent from the store before its launch, runs in $workspace, and the store holds the commit" |
  tee "$missing_evidence/verdict"
hand_to_driver "$resume_dir/missing-commit.done" observed
await_driver_file "$resume_dir/missing-commit-absent" 'the reviewer launch at an id GitHub does not hold'
cp "$resume_dir/missing-commit-absent" "$missing_evidence/absent-driver-launch"
absent_deadline=$((SECONDS + 90))
while [ "$SECONDS" -lt "$absent_deadline" ]; do
  if agent_proc_in "$pod" reviewer >"$missing_evidence/absent-proc" 2>"$missing_evidence/absent-proc.err" &&
    grep -qx generation=8 "$missing_evidence/absent-proc"; then
    fail "an agent of generation 8 runs although its recorded head $absent_head is absent; see $missing_evidence/absent-proc"
  fi
  sleep 5
done
kind_k -n legion logs "$pod" -c roles >"$missing_evidence/absent-roles.log" 2>&1 || true
grep -F "$absent_head" "$missing_evidence/absent-roles.log" >"$missing_evidence/absent-cause" || true
[ -s "$missing_evidence/absent-cause" ] || grep -q 'resume=refused' "$missing_evidence/absent-driver-launch" ||
  fail "neither the roles log nor the driver's Resume names why generation 8 stopped; see $missing_evidence/absent-roles.log"
echo "PASS missing-commit-absent: generation 8 told $absent_head started no agent in 90 s; cause: $(head -c 400 "$missing_evidence/absent-cause") $(sed -n 's/.*\(resume=.*\)/\1/p' "$missing_evidence/absent-driver-launch" | head -c 400)" |
  tee "$missing_evidence/absent-verdict"
hand_to_driver "$resume_dir/missing-commit-absent.done" observed
pass

begin pod-unsupported-route
# A second issue pod, made by a runtime whose contract is one below the task-branch-adoption
# entry, is resumed by a restarted runtime with the daemon's own contracts configured on the same
# image under another reference. Each reviewer launch runs real-omp.sh as an Oh My Pi that lacks
# --resume-in-cwd. The Resume of a session recorded in the launch directory, and of one recorded
# in that issue's former workspace, must start nothing; the fresh Spawn in its place must run in
# the workspace, with no resume and no --resume-in-cwd.
unsupported_evidence=$pod_evidence/unsupported-route
mkdir -p "$unsupported_evidence"
await_driver_file "$resume_dir/unsupported-pod" 'the issue pod a runtime below the task-branch-adoption entry made'
cp "$resume_dir/unsupported-pod" "$unsupported_evidence/driver-pod"
read -r where_unsupported _ <"$resume_dir/unsupported-pod"
pod_unsupported=${where_unsupported#*/}
kind_k -n legion get pod "$pod_unsupported" -o json >"$unsupported_evidence/pod.json"
workspace_unsupported=$(as_role_in "$pod_unsupported" reviewer - printenv LEGION_WORKSPACE)
# shellcheck disable=SC2016 # evaluated under the reviewer's captured environment
fixture_unsupported=$(as_role_in "$pod_unsupported" reviewer - bash -c 'mktemp -d "${TMPDIR:?}/c53-fixture.XXXXXXXX"')
tar -C "$fixture" -cf - . | as_role_reading_in "$pod_unsupported" reviewer - tar -C "$fixture_unsupported" -xf -
wrapper_unsupported=$fixture_unsupported/real-omp.sh
head_unsupported=$(as_role_in "$pod_unsupported" reviewer "$workspace_unsupported" git rev-parse HEAD)
former_unsupported=${workspace_unsupported%/workspaces/*}/workspaces/acme-former/gadgets/${workspace_unsupported##*/}
printf 'workspace=%s\nhead=%s\nformer-workspace=%s\n' "$workspace_unsupported" "$head_unsupported" "$former_unsupported" \
  >"$unsupported_evidence/directories"
make_former_workspace "$pod_unsupported" reviewer "$workspace_unsupported" "$former_unsupported" "$head_unsupported" "$unsupported_evidence"
session_launch=$(python3 -c 'import uuid; print(uuid.uuid4())')
session_former_unsupported=$(python3 -c 'import uuid; print(uuid.uuid4())')
record_session "$pod_unsupported" "$wrapper_unsupported" "$workspace_unsupported" "$session_launch" "$unsupported_evidence/setup-launch-directory.json"
record_session "$pod_unsupported" "$wrapper_unsupported" "$former_unsupported" "$session_former_unsupported" "$unsupported_evidence/setup-former-workspace.json"
before=$unsupported_evidence/before-proc
await_agent "$pod_unsupported" reviewer 1 "$before"
hand_to_driver "$resume_dir/unsupported-sessions" "$wrapper_unsupported $session_launch $session_former_unsupported"
for recorded_in in launch-directory former-workspace; do
  out=$unsupported_evidence/$recorded_in
  mkdir -p "$out"
  await_driver_file "$resume_dir/refused-$recorded_in" "the refused resume of the session recorded in the $recorded_in"
  cp "$resume_dir/refused-$recorded_in" "$out/refused"
  grep -q ' cause=resume-directory-unknown error=.*cannot show that its Oh My Pi takes --resume-in-cwd' "$out/refused" ||
    fail "$recorded_in: the driver's refusal is not the resume-directory-unknown cause: $(cat "$out/refused")"
  running=$(sed -n 's/.* running=\([0-9]*\) .*/\1/p' "$out/refused")
  await_agent "$pod_unsupported" reviewer "$running" "$out/after-refusal-proc"
  [ "$(sed -n 's/^pid=//p' "$out/after-refusal-proc")" = "$(sed -n 's/^pid=//p' "$before")" ] ||
    fail "$recorded_in: the refused resume left another reviewer agent than generation $running's"
  hand_to_driver "$resume_dir/refused-$recorded_in.done" observed
  await_driver_file "$resume_dir/fresh-$recorded_in" "the fresh agent in place of the $recorded_in resume"
  cp "$resume_dir/fresh-$recorded_in" "$out/fresh"
  generation=$(sed -n 's/.* generation=\([0-9]*\).*/\1/p' "$out/fresh")
  await_agent "$pod_unsupported" reviewer "$generation" "$out/fresh-proc"
  as_role_in "$pod_unsupported" reviewer - git rev-parse HEAD >"$out/fresh-head" 2>"$out/fresh-head.err" ||
    fail "$recorded_in: git rev-parse HEAD in the fresh agent's directory failed; see $out/fresh-head.err"
  as_role_in "$pod_unsupported" reviewer - cat "$fixture_unsupported/argv-reviewer-$generation" >"$out/runtime-argv.lines" ||
    fail "$recorded_in: the wrapper kept no runtime argv for generation $generation"
  sed 's/^/argv=/' "$out/runtime-argv.lines" >"$out/runtime-argv"
  [ "$(sed -n 's/^cwd=//p' "$out/fresh-proc")" = "$workspace_unsupported" ] && [ "$(cat "$out/fresh-head")" = "$head_unsupported" ] ||
    fail "$recorded_in: the fresh agent runs in $(sed -n 's/^cwd=//p' "$out/fresh-proc") at $(cat "$out/fresh-head"), want $workspace_unsupported at $head_unsupported"
  ! grep -q '^argv=--resume' "$out/fresh-proc" "$out/runtime-argv" ||
    fail "$recorded_in: the fresh agent's command names a resume or --resume-in-cwd; see $out"
  echo "PASS unsupported-route $recorded_in: resume refused with nothing started; the fresh agent runs in $workspace_unsupported at $head_unsupported" |
    tee "$out/verdict"
  before=$out/fresh-proc
  hand_to_driver "$resume_dir/fresh-$recorded_in.done" observed
done
pass

begin pod-driver-end
# Last observation is now complete: release the worker stream only at this final handshake.
hand_to_driver "$done_file" 'observations done'
wait "$driver" || fail "pod driver failed; see $evidence/pod-driver.log"
cat "$evidence/pod-driver.log"
missing=$(go_tests_passed "$evidence/pod-driver.log" TestSharedReviewerInKindLive) ||
  fail "pod driver has no actual --- PASS line: $missing"
pass

# This script proves real runtime Spawn/Resume at A/B. Keep the separate whole-daemon delivery
# and stale-head fencing proof: dispatch e2e.yaml script=review-head-relaunch at the same head.
run_end
