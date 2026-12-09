#!/usr/bin/env bash
# C53: ordinary writable review work in real tmux and gVisor issue-pod launches, fresh at A and
# resumed at B. Both arms execute testdata/shared-review/proof.sh in the actual agent cwd/env and
# use its one verify.py. The tmux arm also runs all four isolated failure controls.
#
# Run on the existing amd64 GitHub-hosted surface:
#   gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind
# Requires docker, go, git, python3, kubectl, curl, jq, zstd, tar --zstd and tmux. The head worker
# image is mandatory, by digest. No strace download, native debugger privilege or new CI job.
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
if ! LEGION_E2E_REVIEW_SOURCE=$source LEGION_E2E_REVIEW_EVIDENCE=$evidence/tmux \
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
# Read the actual agent under the shim, not the harness's ambient cwd or environment.
# shellcheck disable=SC2016 # expanded inside the role's namespaces
agent_bash='
dir=$1
shift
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
if [ "$dir" = - ]; then dir=$(readlink "/proc/$agent/cwd") || exit 1; fi
mapfile -d "" -t environ <"/proc/$agent/environ" || exit 1
cd "$dir" || exit 1
exec env -i "${environ[@]}" "$@"
'
as_role() { kind_k -n legion exec "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$1" bash -c "$agent_bash" agent "${@:2}"; }
as_role_reading() { kind_k -n legion exec -i "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$1" bash -c "$agent_bash" agent "${@:2}"; }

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

begin pod-driver
pod_file=$work/pod commits_file=$work/commits result_file=$work/result moved_file=$work/moved relaunched_file=$work/relaunched done_file=$work/done
# Keep the driver's worker stream alive THROUGH the final role observation. A shim starts its
# agent only after that stream acknowledges hello; ending the driver earlier breaks Resume.
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work" -e LEGION_E2E_POD="$pod_file" \
  -e LEGION_E2E_COMMITS="$commits_file" -e LEGION_E2E_RESULT="$result_file" \
  -e LEGION_E2E_MOVED="$moved_file" -e LEGION_E2E_RELAUNCHED="$relaunched_file" -e LEGION_E2E_DONE="$done_file" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=55m -test.v -test.run "^TestSharedReviewerInKindLive\$"' "$work/shared-review.test" \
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
