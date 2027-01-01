#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
repository=rust-lang/crates.io-index default_branch=master verdict=no-slower proof="issue pod start kind e2e"
evidence=${ISSUE_POD_START_EVIDENCE_DIR:-}
if [ "$#" -gt 0 ]; then
  if [ "$#" -ne 1 ] || [ "$1" != --small ]; then
    echo "usage: bash scripts/e2e/issue-pod-start-kind.sh [--small]" >&2
    exit 2
  fi
  repository=tmux/tmux default_branch=master verdict=base-plus-10 proof="issue pod start small kind e2e"
  evidence=${ISSUE_POD_START_SMALL_EVIDENCE_DIR:-}
fi
evidence=${evidence:-$(mktemp -d /tmp/legion-e2e-issue-pod-start-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/role-namespaces.sh
. "$root/scripts/e2e/lib/role-namespaces.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

run_id=legion-issue-pod-start-$$
work=$(mktemp -d "/tmp/legion-e2e-issue-pod-start.$$.XXXXXXXX")
volume_bytes=30000000000
check=setup
started=$SECONDS
check_started=$SECONDS
void_reason=
cluster=
arm_evidence=$evidence
arm_volumes=

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
void() { void_reason=$*; echo "VOID $check: $*" >&2; exit 2; }

remove_arm_volumes() {
  [ -n "$arm_volumes" ] || return 0
  if ! kind_sandbox_deadline 600 docker run --rm --name "issue-pod-start-volumes-$$" --cpus 1 --memory 256m -v "$volumes:$volumes" "$kind_busybox" rm -rf -- "$arm_volumes"; then
    kind_sandbox_remove_container "issue-pod-start-volumes-$$" || true
    echo "could not remove $arm_volumes, which the arm's volumes are in; remove it by hand" >&2
    return 1
  fi
  if [ -e "$arm_volumes" ]; then
    echo "$arm_volumes, which the arm's volumes are in, is still present; remove it by hand" >&2
    return 1
  fi
  arm_volumes=
}

cleanup() {
  local status=$? ended failed
  trap '' INT TERM
  ended=$(run_status "$status")
  if [ -n "$cluster" ] && ! kind_sandbox_remove_container "$cluster-driver" && run_passed "$status"; then
    check="the removal of container $cluster-driver"
    status=1
  fi
  if ! kind_sandbox_teardown "$ended" "$arm_evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  if ! remove_arm_volumes && run_passed "$status"; then
    check="the removal of the arm's volumes in $arm_volumes"
    status=1
  fi
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  failed="$proof: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
  [ -z "$void_reason" ] || failed="$proof: VOID at $check after $((SECONDS - started))s: $void_reason (evidence: $evidence)"
  run_verdict "$status" "$proof: PASS in $((SECONDS - started))s (evidence: $evidence)" "$failed"
}
trap cleanup EXIT

worker_image() {
  kind_sandbox_worker_image "$1" >/dev/null ||
    fail "No worker image for $1. Run gh workflow run release.yaml --ref main -f source_commit=$1 and wait for its test image publisher."
}

github_tip() {
  local answer
  answer=$(GIT_TERMINAL_PROMPT=0 git ls-remote "https://github.com/$repository" "refs/heads/$default_branch") ||
    fail "git ls-remote https://github.com/$repository refs/heads/$default_branch failed"
  answer=${answer%%[[:space:]]*}
  [[ $answer =~ ^[0-9a-f]{40}$ ]] || fail "git ls-remote names no $default_branch of https://github.com/$repository: $answer"
  echo "$answer"
}

result_value() {
  awk -v key="$1" '$1 == key { print $2; found = 1 } END { exit !found }' "$result" ||
    fail "the launch driver's result names no $1: $(tr '\n' ' ' <"$result")"
}

in_workspace() {
  # shellcheck disable=SC2016 # expanded by the role's shell
  kind_k -n legion exec "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$role" \
    sh -c 'cd "$1" && shift && exec "$@"' in-workspace "$workspace" "$@" 2>"$arm_work/stderr"
}

read_in_workspace() {
  local out
  out=$(in_workspace "$@") || fail "$* in $workspace, as role $role: $(cat "$arm_work/stderr")"
  [ ! -s "$arm_work/stderr" ] || note "$* wrote on stderr: $(tr '\n' ' ' <"$arm_work/stderr")" >&2
  printf '%s' "$out"
}

run_arm() {
  arm=$1
  local commit=$2 image=$3
  cluster=$run_id-$arm arm_evidence=$evidence/$arm arm_work=$work/$arm
  mkdir -p "$arm_evidence" "$arm_work"

  begin "$arm-disk"
  local have
  have=$(df -B1 --output=avail "$volumes" | tail -n 1 | tr -d ' ')
  [[ $have =~ ^[0-9]+$ ]] || fail "df gives no free space of $volumes: $have"
  [ "$have" -ge "$volume_bytes" ] ||
    void "the arm's volumes need $volume_bytes bytes free in $volumes, and it has $have"
  arm_volumes=$volumes/$cluster
  mkdir -p "$arm_volumes"
  note "$volumes has $have bytes free; the arm's volumes go to $arm_volumes"
  pass

  begin "$arm-cluster"
  kind_sandbox_create "$cluster" "$arm_work" "$arm_volumes"
  pass

  begin "$arm-agent-sandbox"
  kind_sandbox_install_agent_sandbox "$arm_work"
  pass

  begin "$arm-gvisor"
  kind_sandbox_install_gvisor "$arm_work"
  pass

  begin "$arm-images"
  kind_sandbox_load_image "$image"
  kind_sandbox_internal_kubeconfig "$arm_work/kubeconfig-internal"
  note "the arm of $commit runs $image"
  pass

  begin "$arm-launch"
  result=$arm_work/result
  local first_ended=$arm_work/first-ended tip_before=$arm_work/tip-before driver tip_t0='' tip_t1
  # shellcheck disable=SC2016 # expanded by the driver container's shell
  kind_sandbox_on_kind driver "$work" \
    -e LEGION_E2E_KUBECONFIG="$arm_work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$arm_work" -e LEGION_E2E_RESULT="$result" \
    -e LEGION_E2E_REPOSITORY="$repository" -e LEGION_E2E_DEFAULT_BRANCH="$default_branch" \
    -e LEGION_E2E_FIRST_ENDED="$first_ended" -e LEGION_E2E_TIP_BEFORE="$tip_before" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=110m -test.v -test.run "^TestTwoIssuePodsStartLive\$"' "$work/issue-pod-start.test" &
  driver=$!
  while [ ! -s "$first_ended" ] && kill -0 "$driver" 2>/dev/null; do
    sleep 2
  done
  if [ -s "$first_ended" ]; then
    tip_t0=$(github_tip)
    printf '%s\n' "$tip_t0" >"$tip_before.part"
    mv "$tip_before.part" "$tip_before"
  fi
  wait "$driver" || fail "the launch driver failed"
  tip_t1=$(github_tip)
  [ -n "$tip_t0" ] || fail "the launch driver returned without ending the first pod"
  first_pod=$(result_value first-pod)
  second_pod=$(result_value second-pod)
  second_issue=$(result_value second-issue)
  pod=${second_pod#*/}
  cp "$arm_work/issue-pod-start/legion.yaml" "$arm_evidence/legion.yaml"
  cp "$result" "$arm_evidence/result"
  kind_k -n legion get pod "$pod" -o yaml >"$arm_evidence/second-pod.yaml"
  note "first pod $first_pod, ended before the second; second pod $second_pod for $second_issue on $repository"
  note "GitHub's tip of $default_branch: $tip_t0 before the second launch (T0), $tip_t1 once it returned (T1)"
  pass

  begin "$arm-provision"
  local ends
  # shellcheck disable=SC2016 # a kubectl JSONPath, not the shell's
  ends=$(kind_k -n legion get pod "$pod" -o jsonpath='{range .status.initContainerStatuses[*]}{.name}={.state.terminated.exitCode} {end}')
  [ "$ends" = "workspace-init=0 " ] || fail "pod $pod's init containers ended $ends, want workspace-init=0 alone"
  note "pod $pod init containers: $ends"
  pass

  begin "$arm-times"
  local run create_to_roles
  run=$(result_value run)
  create_to_roles=$(result_value create-to-roles)
  [[ $run =~ ^[0-9]+$ ]] && [[ $create_to_roles =~ ^[0-9]+$ ]] ||
    fail "the driver's run $run and create-to-roles $create_to_roles are no whole seconds"
  arm_run=$run arm_create_to_roles=$create_to_roles
  note "pod $pod: workspace-init ran ${run}s (its finishedAt less its startedAt); ${create_to_roles}s from its creation to its roles container's start"
  pass

  begin "$arm-log"
  local log
  log=$(kind_k -n legion logs "$pod" -c workspace-init) || fail "kubectl logs $pod -c workspace-init: $log"
  printf '%s\n' "$log" >"$arm_evidence/workspace-init.log"
  workspace=$(sed -n 's|^workspace-init: \(/[^ ]*\) on [^ ]* from [^ ]*$|\1|p' <<<"$log" | tail -n 1)
  [ -n "$workspace" ] || fail "pod $pod's workspace-init log ends with no workspace line: $(tail -n 3 <<<"$log")"
  if [ "$arm" = head ]; then
    local steps bad sum total
    steps=$(grep '^workspace-init: step ' <<<"$log") || fail "pod $pod's workspace-init log has no step line"
    bad=$(grep -Ev '^workspace-init: step [a-z]+(-[a-z]+)* took [0-9]+\.[0-9]s$' <<<"$steps") || true
    [ -z "$bad" ] || fail "step lines with no duration: $(tr '\n' ' ' <<<"$bad")"
    total=$(sed -n 's/^workspace-init: steps took \([0-9]*\.[0-9]\)s$/\1/p' <<<"$log")
    [ -n "$total" ] || fail "pod $pod's workspace-init log has no steps took line"
    sum=$(awk '{ sub(/s$/, "", $5); sum += $5 } END { printf "%.1f", sum }' <<<"$steps")
    awk -v run="$run" -v sum="$sum" 'BEGIN { d = run - sum; if (d < 0) d = -d; exit !(d <= 10) }' ||
      fail "the step durations add up to ${sum}s, and pod $pod's workspace-init ran ${run}s: more than 10 s apart"
    note "$(wc -l <<<"$steps") step lines, each with a duration, adding up to ${sum}s (steps took ${total}s) against a run of ${run}s"
  else
    local summary
    summary=$(grep -E '^workspace-init: [0-9,]+ bytes from the repository cache .+ in [^ ]+, its history verified in [^;]+; [0-9,]+ bytes from GitHub for the delta \([0-9]+ refs?\)$' <<<"$log" | tail -n 1) ||
      fail "pod $pod's workspace-init log has no summary line of the repository cache: $(tail -n 3 <<<"$log")"
    note "the summary line's durations: the transfer $(sed -E 's/.* in ([^ ]+), its history verified in .*/\1/' <<<"$summary"), the history check $(sed -E 's/.*, its history verified in ([^;]+);.*/\1/' <<<"$summary")"
    note "$summary"
  fi
  note "the workspace: $workspace"
  pass

  begin "$arm-workspace"
  role=architect
  for _ in $(seq 1 90); do
    in_workspace true >/dev/null && break
    sleep 2
  done
  local sparse summary_diff stat status files tree found
  sparse=$(read_in_workspace jj sparse list --ignore-working-copy)
  [ "$sparse" = . ] || fail "jj sparse list printed $(printf %q "$sparse"), want ."
  summary_diff=$(read_in_workspace jj diff --summary)
  [ -z "$summary_diff" ] || fail "jj diff --summary printed $(printf %q "$summary_diff"), want nothing"
  stat=$(read_in_workspace jj diff --stat --ignore-working-copy)
  [ "$stat" = '0 files changed, 0 insertions(+), 0 deletions(-)' ] ||
    fail "jj diff --stat printed $(printf %q "$stat"), want only 0 files changed, 0 insertions(+), 0 deletions(-)"
  status=$(read_in_workspace git status --porcelain --untracked-files=no)
  [ -z "$status" ] || fail "git status --porcelain --untracked-files=no printed $(printf %q "$status"), want nothing"
  files=$(read_in_workspace sh -c 'git ls-files | wc -l' | tr -d ' ')
  tree=$(read_in_workspace sh -c 'git ls-tree -r --name-only HEAD | wc -l' | tr -d ' ')
  found=$(read_in_workspace sh -c 'find . \( -path ./.git -o -path ./.jj \) -prune -o \( -type f -o -type l \) -print | wc -l' | tr -d ' ')
  [[ $files =~ ^[1-9][0-9]*$ ]] && [ "$files" = "$tree" ] && [ "$files" = "$found" ] ||
    fail "git ls-files counts $files, git ls-tree -r HEAD $tree and find $found files and links outside .git and .jj, want three equal counts"
  note "jj sparse list: $sparse; jj diff --summary: nothing; jj diff --stat: $stat; git status --porcelain --untracked-files=no: nothing"
  note "git ls-files, git ls-tree -r --name-only HEAD and find outside .git and .jj each count $files"
  pass

  begin "$arm-start-commit"
  local parent origin scratch
  clone=/legion/repos/github.com/$repository
  # shellcheck disable=SC2016 # a jj template, not the shell's
  parent=$(read_in_workspace jj log --ignore-working-copy --no-graph --color=never -r @- -T 'commit_id ++ "\n"')
  origin=$(kind_k -n legion exec "$pod" -c roles -- git -C "$clone" rev-parse "refs/remotes/origin/$default_branch") ||
    fail "git rev-parse refs/remotes/origin/$default_branch in pod $pod's $clone: $origin"
  [ "$parent" = "$origin" ] || fail "@- is $parent, and the clone's origin/$default_branch is $origin"
  if [ "$parent" = "$tip_t1" ]; then
    note "@- $parent is the clone's origin/$default_branch and GitHub's tip once the second pod started (T1)"
  else
    scratch=$arm_work/tips.git
    git init -q --bare "$scratch"
    git -C "$scratch" remote add origin "https://github.com/$repository"
    GIT_TERMINAL_PROMPT=0 git -C "$scratch" fetch -q --no-tags --filter=tree:0 origin "$tip_t1" ||
      fail "git fetch --filter=tree:0 of $tip_t1 from https://github.com/$repository"
    git -C "$scratch" merge-base --is-ancestor "$tip_t0" "$parent" ||
      fail "GitHub's tip before the second launch, $tip_t0 (T0), is no ancestor of @- $parent"
    git -C "$scratch" merge-base --is-ancestor "$parent" "$tip_t1" ||
      fail "@- $parent is no ancestor of GitHub's tip once the second pod started, $tip_t1 (T1)"
    note "@- $parent is the clone's origin/$default_branch, between T0 $tip_t0 and T1 $tip_t1 by git ancestry"
  fi
  pass

  begin "$arm-refs"
  local refs want
  refs=$(kind_k -n legion exec "$pod" -c roles -- git -C "$clone" for-each-ref --format='%(refname)') ||
    fail "list refs in pod $pod's $clone: $refs"
  refs=$(grep -v '^refs/jj/' <<<"$refs") || true
  want=$(printf 'refs/heads/legion/%s\nrefs/heads/%s\nrefs/remotes/origin/HEAD\nrefs/remotes/origin/%s\n' "$second_issue" "$default_branch" "$default_branch" | LC_ALL=C sort)
  [ "$refs" = "$want" ] || fail "pod $pod's clone refs outside refs/jj/ are $(printf %q "$refs"), want $(printf %q "$want")"
  note "git -C $clone for-each-ref outside refs/jj/: $(tr '\n' ' ' <<<"$refs")"
  pass

  begin "$arm-volumes"
  local first_claim first_volume second_claim second_volume
  first_claim=$(result_value first-claim)
  first_volume=$(result_value first-volume)
  second_claim=$(result_value second-claim)
  second_volume=$(result_value second-volume)
  [ "$first_claim" != "$second_claim" ] && [ "$first_volume" != "$second_volume" ] ||
    fail "pod $first_pod's claim $first_claim is bound to $first_volume, and pod $second_pod's claim $second_claim to $second_volume: want two claims on two volumes"
  note "claim $first_claim of $first_pod on volume $first_volume (read before that pod ended); claim $second_claim of $second_pod on volume $second_volume"
  pass

  begin "$arm-teardown"
  kind_sandbox_teardown 0 "$arm_evidence" || fail "the teardown of kind cluster $cluster failed"
  remove_arm_volumes || fail "the arm's volumes in $arm_volumes are not removed; the cleanup at exit tries again"
  note "deleted kind cluster $cluster and the arm's volumes"
  pass
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum df; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
if [ "${RUNNER_ENVIRONMENT:-}" = github-hosted ]; then
  volumes=/mnt/legion-e2e
  sudo mkdir -p "$volumes"
  sudo chown "$(id -u):$(id -g)" "$volumes"
else
  volumes=$work/volumes
  mkdir -p "$volumes"
fi
note "the arms' local-path volumes go under $volumes; the proof runs $repository ($default_branch)"
pass

begin arms
head=$(git -C "$root" rev-parse HEAD)
base=$(merge_base_with_main "$root" "$head" "$work") || fail "git could not read the merge base of main and $head from origin"
[ "$base" != "$head" ] || fail "$head is its own merge base with main, so the base arm and the head arm would run one commit"
worker_image "$base"
base_image=$kind_sandbox_image
worker_image "$head"
head_image=$kind_sandbox_image
note "head $head runs $head_image"
note "base $base, the merge base of main and the head, runs $base_image"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$work/issue-pod-start.test" ./internal/daemon
pass

run_arm base "$base" "$base_image"
base_run=$arm_run base_create_to_roles=$arm_create_to_roles
run_arm head "$head" "$head_image"
head_run=$arm_run head_create_to_roles=$arm_create_to_roles

begin verdict
echo "ARM base commit=$base image=$base_image run=${base_run}s create-to-roles=${base_create_to_roles}s"
cat "$evidence/base/workspace-init.log"
echo "ARM head commit=$head image=$head_image run=${head_run}s create-to-roles=${head_create_to_roles}s"
cat "$evidence/head/workspace-init.log"
[ "$base_run" -gt 0 ] || fail "the base arm's workspace-init ran ${base_run}s, which no ratio can divide"
ratio=$(awk -v head="$head_run" -v base="$base_run" 'BEGIN { printf "%.2f", head / base }')
echo "ratio: the head's run is $ratio of the base's (${head_run}s / ${base_run}s)"
if [ "$verdict" = no-slower ]; then
  [ "$head_run" -le "$base_run" ] ||
    fail "the head's workspace-init ran ${head_run}s, more than the base's ${base_run}s (ratio $ratio)"
else
  [ "$head_run" -le $((base_run + 10)) ] ||
    fail "the head's workspace-init ran ${head_run}s, more than the base's ${base_run}s plus 10 s"
fi
pass
run_end
