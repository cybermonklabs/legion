#!/usr/bin/env bash
# The warm wake proof under gVisor: an issue whose pod an idle release deleted wakes on a volume
# made from its repository's warm snapshot, and its workspace-init adopts the warm workspace there
# rather than writing every file. On one throwaway kind cluster with Agent Sandbox, gVisor, the CSI
# snapshot API and the CSI hostpath driver (lib/kind-csi-hostpath.sh), whose StorageClass the issue
# volumes are on, Legion's own runtime, built from the driver's legion.yaml with warm_volumes on,
# starts one issue of rust-lang/crates.io-index three times over (TestWarmWakeLive,
# internal/daemon's warm_wake_live_test.go):
#   cold  its launch through the runtime's Spawn, which finds no warm snapshot and starts on an
#         empty volume, and whose launch makes the repository cache;
#         its release through the runtime's ReleaseIssue, the idle release's path, once the cache
#         is Ready; then WARM_WAKE_COLDS (default 0) more cold starts of the issue, cold2, cold3
#         and on, each released before the next, which find the cache Ready as a production
#         pod's cold start does;
#   fill  a warm fill of the repository through the runtime's own builder (NewWarmFill): a claim
#         of the issue volume's class and size, filled by a pod whose init container is the issue
#         pod's workspace-init run for LEGIONWARM-0, then a VolumeSnapshot of that claim,
#         labelled legion.dev/warm-repository=rust-lang.crates.io-index, awaited ready;
#   wake  a launch of the same issue, whose claim the runtime makes from that snapshot;
#         WARM_WAKE_WAKES (default 1) wakes in turn, each but the last released before the next,
#         so the wake's spread shows on one cluster and one snapshot.
# For each start the run prints the time from the pod's creation to its roles container's start,
# the run of its workspace-init (finishedAt less startedAt) and every step line of its log, and for
# each wake it requires the warm-adoption step and a claim made from the fill's snapshot, and for
# the last the adoption's line and a whole, clean workspace at the issue's start, read as the
# launched architect sees it. The cold start's log holding no warm-adoption step is the control:
# it is the log that line check would pass over. Each check prints `== <name>`, what it observed
# and `ok <name> (<s>s)`;
# the first that fails ends the run non-zero, naming it.
# For each start it also prints, from the pod's creation, the moments the logs stamp:
# workspace-init's last line, the architect's launcher connected to the daemon, its shim spawned
# its agent, and, with WARM_WAKE_SETUP_SLEEP=<seconds>, the end of a runtime.kubernetes.setup
# command that sleeps that long, a stand-in for a deployment's skills setup.
# WARM_WAKE_ROLES_DURING_FILL=1 turns runtime.kubernetes.roles_during_fill on, so each pod starts
# its roles container beside workspace-init; the driver holds every pod to that shape.
#
# Run it from a checkout on an amd64 (x86_64) Linux host, as
#   bash scripts/e2e/warm-wake-kind.sh
# with docker, go, git, kubectl, curl, jq, zstd and a tar that supports --zstd installed. It installs
# kind v0.33.0 by sha256 and its node image as lib/kind-sandbox.sh does, unless LEGION_E2E_KIND
# names a kind binary. The pods run LEGION_E2E_IMAGE, a worker image by digest, where it is set;
# with WARM_WAKE_LOCAL_IMAGE=1, an image built on this host (local_worker_image): the worker image
# of HEAD's merge base with main, with /opt/legion/bin/legion replaced by this checkout's legion,
# linked as worker-image.yaml links it; and otherwise the worker image of the checkout's HEAD,
# ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>, which
# `gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>` publishes; the
# run fails naming the tag where the registry has none. The pods run workspace-init and the
# launcher from the image, and the runtime runs in the driver, built from this checkout. The node's
# volumes — the cache's clone, each start's and the fill's clone and checkout, and the snapshot's
# tarball — go to a host directory with at least 40 GB free: /mnt/legion-e2e, made with sudo, on a
# GitHub-hosted runner, and a directory of the run's work directory elsewhere; below 40 GB the run
# ends void, exit 2. The CSI driver's images come from registry.k8s.io, which
# .github/ci-images.yaml does not copy, so no CI job runs this proof: .github/e2e-scripts.json lists
# it under `elsewhere`. Every kubectl call names the cluster's kubeconfig and context, so the
# caller's kubeconfig is never read, and the cluster is deleted on any exit, its volumes' directory
# with it. WARM_WAKE_EVIDENCE_DIR (default a fresh /tmp directory, kept and printed) keeps the
# transcript, the legion.yaml, the driver's result, the wake pod's manifest and the three
# workspace-init logs.
# WARM_WAKE_CLUSTER_PREFIX (default legion-warm-wake) names the cluster, <prefix>-<pid>, so runs
# beside another of this script's are told apart, and WARM_WAKE_WORK_PARENT (default /tmp) is where
# the run's work directory, and so its volumes, go. WARM_WAKE_REPOSITORY (default
# rust-lang/crates.io-index) and WARM_WAKE_DEFAULT_BRANCH (default master) name another public
# repository and its default branch: a smaller one gives a start whose fill is short, which the
# overlap measurement (WARM_WAKE_ROLES_DURING_FILL) needs where the box cannot check out
# crates.io-index's 389,000 files within the driver's bound.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
repository=${WARM_WAKE_REPOSITORY:-rust-lang/crates.io-index} default_branch=${WARM_WAKE_DEFAULT_BRANCH:-master}
proof="warm wake kind e2e"
if [ "$#" -gt 0 ]; then
  echo "usage: bash scripts/e2e/warm-wake-kind.sh" >&2
  exit 2
fi
wakes=${WARM_WAKE_WAKES:-1}
if ! [[ $wakes =~ ^[1-9][0-9]*$ ]]; then
  echo "WARM_WAKE_WAKES must be a count of wakes, at least 1; it is $wakes" >&2
  exit 2
fi
colds=${WARM_WAKE_COLDS:-0}
if ! [[ $colds =~ ^[0-9]+$ ]]; then
  echo "WARM_WAKE_COLDS must be a count of cold starts after the first, 0 or more; it is $colds" >&2
  exit 2
fi
setup_sleep=${WARM_WAKE_SETUP_SLEEP:-0}
if ! [[ $setup_sleep =~ ^[0-9]+$ ]]; then
  echo "WARM_WAKE_SETUP_SLEEP must be a count of seconds, 0 or more; it is $setup_sleep" >&2
  exit 2
fi
roles_during_fill=${WARM_WAKE_ROLES_DURING_FILL:-0}
if [ "$roles_during_fill" != 0 ] && [ "$roles_during_fill" != 1 ]; then
  echo "WARM_WAKE_ROLES_DURING_FILL must be 0 or 1; it is $roles_during_fill" >&2
  exit 2
fi
evidence=${WARM_WAKE_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-warm-wake-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-csi-hostpath.sh
. "$root/scripts/e2e/lib/kind-csi-hostpath.sh"
# shellcheck source-path=SCRIPTDIR source=lib/role-namespaces.sh
. "$root/scripts/e2e/lib/role-namespaces.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

cluster=${WARM_WAKE_CLUSTER_PREFIX:-legion-warm-wake}-$$
work=$(mktemp -d "${WARM_WAKE_WORK_PARENT:-/tmp}/legion-e2e-warm-wake.$$.XXXXXXXX")
# The free space the run needs on the volumes' host directory: the repository cache's clone, the
# clone and checkout of two volumes at once (about 8 GB each for rust-lang/crates.io-index), and
# the snapshot's tarball, with room.
volume_bytes=40000000000
check=setup
started=$SECONDS
check_started=$SECONDS
void_reason=
cluster_volumes=
result=$work/result
local_tag=

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
# void ends the run with exit 2: what it would measure cannot be measured on this runner now.
void() { void_reason=$*; echo "VOID $check: $*" >&2; exit 2; }

# remove_cluster_volumes removes the cluster's own subdirectory of the volumes' host directory, by
# its exact path, once the cluster is gone. kind's node, the CSI driver and the pods wrote it as
# their own users, so a busybox container removes it.
remove_cluster_volumes() {
  [ -n "$cluster_volumes" ] || return 0
  docker run --rm --cpus 1 --memory 256m -v "$volumes:$volumes" "$kind_busybox" rm -rf -- "$cluster_volumes" ||
    echo "could not remove $cluster_volumes, which the cluster's volumes are in; remove it by hand" >&2
  cluster_volumes=
}

# cleanup tears the cluster down and prints the run's last line through lib/run-verdict.sh: PASS
# only for a run that reached run_end, the script's last statement.
cleanup() {
  local status=$? ended failed
  ended=$(run_status "$status")
  docker rm -f "$cluster-driver" >/dev/null 2>&1 || true
  [ -z "$local_tag" ] || docker rmi "$local_tag" >/dev/null 2>&1 || true
  kind_sandbox_teardown "$ended" "$evidence"
  remove_cluster_volumes
  rm -rf "$work" || echo "could not remove the work directory $work" >&2
  failed="$proof: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
  [ -z "$void_reason" ] || failed="$proof: VOID at $check after $((SECONDS - started))s: $void_reason (evidence: $evidence)"
  run_verdict "$status" "$proof: PASS in $((SECONDS - started))s (evidence: $evidence)" "$failed"
}
trap cleanup EXIT

result_value() {
  awk -v key="$1" '$1 == key { print $2; found = 1 } END { exit !found }' "$result" ||
    fail "the driver's result names no $1: $(tr '\n' ' ' <"$result")"
}

# steps prints a workspace-init log's step lines and its steps took line.
steps() { grep -E '^workspace-init: steps? ' "$1" || true; }

# in_workspace COMMAND… runs COMMAND in the wake's workspace as the launched architect's agent runs
# it (role_enter_sh): inside its role-init's namespaces, as its shim's user. Its stdout is the
# function's, and its stderr goes to $work/stderr, which read_in_workspace reports.
in_workspace() {
  # shellcheck disable=SC2016 # expanded by the role's shell
  kind_k -n legion exec "$pod" -c roles -- sh -c "$role_enter_sh" role-enter "$role" \
    sh -c 'cd "$1" && shift && exec "$@"' in-workspace "$workspace" "$@" 2>"$work/stderr"
}

read_in_workspace() {
  local out
  out=$(in_workspace "$@") || fail "$* in $workspace, as role $role: $(cat "$work/stderr")"
  [ ! -s "$work/stderr" ] || note "$* wrote on stderr: $(tr '\n' ' ' <"$work/stderr")" >&2
  printf '%s' "$out"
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
note "the cluster's volumes go under $volumes; the proof runs $repository ($default_branch)"
pass

# local_worker_image builds the pods' image on this host, for a checkout whose HEAD has no worker
# image yet: the worker image of HEAD's merge base with main (lib/merge-base.sh), with
# /opt/legion/bin/legion replaced by this checkout's legion, linked as worker-image.yaml links it
# (main.revision HEAD, the contract order scripts/daemon-contract-order.sh prints for HEAD, and the
# plugin pair the base image's legion names). It sets local_tag, which load_local_worker_image loads
# into the node once the cluster is made.
local_worker_image() {
  local base base_image plugins pi_legion pi_envoy order
  base=$(merge_base_with_main "$root" "$head" "$work") || fail "git could not read the merge base of main and $head from origin"
  base_image=$(kind_sandbox_worker_image "$base") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${base:0:12}, the worker image of the merge base $base"
  docker pull -q "$base_image" >/dev/null
  plugins=$(docker run --rm --entrypoint /opt/legion/bin/legion "$base_image" version | sed -n 2p)
  read -r _ _ pi_legion _ pi_envoy <<<"$plugins"
  [[ $plugins == 'plugins @sjawhar/pi-legion '*' @sjawhar/pi-envoy '* ]] && [ -n "$pi_envoy" ] ||
    fail "the base image's legion version names no plugin pair: $plugins"
  order=$(bash "$root/scripts/daemon-contract-order.sh" --stamp "$head") || fail "scripts/daemon-contract-order.sh --stamp $head"
  mkdir -p "$work/image"
  CGO_ENABLED=0 go -C "$root/packages/daemon" build -o "$work/image/legion" -ldflags "-X main.revision=$head \
-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$order -X main.piLegionVersion=$pi_legion -X main.piEnvoyVersion=$pi_envoy" ./cmd/legion
  printf 'FROM %s\nCOPY --chmod=0755 legion /opt/legion/bin/legion\n' "$base_image" >"$work/image/Dockerfile"
  local_tag=legion-worker-local:${head:0:12}-$$
  docker build -q -t "$local_tag" "$work/image" >/dev/null
  note "built $local_tag: $base_image (the merge base $base) with this checkout's legion: $(docker run --rm --entrypoint /opt/legion/bin/legion "$local_tag" version | tr '\n' ' ')"
}

# load_local_worker_image loads local_tag into the node's containerd and names it there by the
# digest containerd gave it, so the image, named by digest as the loader requires, resolves with no
# pull; it sets image to that reference.
load_local_worker_image() {
  local digest
  "$kind_bin" load docker-image "$local_tag" --name "$kind_cluster"
  digest=$(docker exec "$kind_node" ctr -n k8s.io images ls | awk -v name="docker.io/library/$local_tag" '$1 == name { print $3 }')
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the node's containerd holds no docker.io/library/$local_tag after kind load: $digest"
  image=docker.io/library/${local_tag%%:*}@$digest
  docker exec "$kind_node" ctr -n k8s.io images tag "docker.io/library/$local_tag" "$image" >/dev/null
  docker exec "$kind_node" crictl inspecti -o json "$image" >/dev/null || fail "crictl cannot resolve $image in the node"
  docker rmi "$local_tag" >/dev/null || true
}

begin image
head=$(git -C "$root" rev-parse HEAD)
image=''
if [ -n "${LEGION_E2E_IMAGE:-}" ]; then
  image=$LEGION_E2E_IMAGE
  [[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name an image by digest (<image>@sha256:<64 hex>), got $image"
  note "LEGION_E2E_IMAGE names the pods' image, $image"
elif [ "${WARM_WAKE_LOCAL_IMAGE:-}" = 1 ]; then
  local_worker_image
else
  image=$(kind_sandbox_worker_image "$head") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}, the worker image of HEAD $head; run worker-image.yaml on a branch at that commit (gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>), name a worker image by digest in LEGION_E2E_IMAGE, or build one here with WARM_WAKE_LOCAL_IMAGE=1"
  note "the pods run the worker image of HEAD $head, $image"
fi
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/warm-wake.test" ./internal/daemon
pass

begin disk
have=$(df -B1 --output=avail "$volumes" | tail -n 1 | tr -d ' ')
[[ $have =~ ^[0-9]+$ ]] || fail "df gives no free space of $volumes: $have"
[ "$have" -ge "$volume_bytes" ] || void "the cluster's volumes need $volume_bytes bytes free in $volumes, and it has $have"
cluster_volumes=$volumes/$cluster
mkdir -p "$cluster_volumes/local-path" "$cluster_volumes/csi-hostpath"
note "$volumes has $have bytes free; the cluster's volumes go to $cluster_volumes"
pass

begin cluster
kind_sandbox_create "$cluster" "$work" "$cluster_volumes/local-path" "$cluster_volumes/csi-hostpath"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin csi-hostpath
kind_csi_hostpath_install "$work"
pass

begin images
if [ -n "$local_tag" ]; then
  load_local_worker_image
  note "the node's containerd holds $image"
else
  kind_sandbox_load_image "$image"
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin launch
# shellcheck disable=SC2016 # expanded by the driver container's shell
kind_sandbox_on_kind driver "$work" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work" -e LEGION_E2E_RESULT="$result" \
  -e LEGION_E2E_REPOSITORY="$repository" -e LEGION_E2E_DEFAULT_BRANCH="$default_branch" -e LEGION_E2E_WAKES="$wakes" \
  -e LEGION_E2E_COLDS="$colds" -e LEGION_E2E_SETUP_SLEEP="$setup_sleep" -e LEGION_E2E_ROLES_DURING_FILL="$roles_during_fill" -- \
  sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout="$1" -test.v -test.run "^TestWarmWakeLive\$"' \
  "$work/warm-wake.test" "$((30 * (4 + wakes + colds) + 20))m" ||
  fail "the launch driver failed"
cp "$work/warm-wake/legion.yaml" "$evidence/legion.yaml"
cp "$result" "$evidence/result"
[ "$(result_value wakes)" = "$wakes" ] || fail "the driver made $(result_value wakes) wakes, want $wakes"
[ "$(result_value colds)" = "$colds" ] || fail "the driver made $(result_value colds) cold starts after the first, want $colds"
# Each wake's name in the driver's result: wake<n> for each wake but the last, whose pod the checks
# below read, and wake for the last.
wake_names=()
for ((n = 1; n < wakes; n++)); do
  wake_names+=("wake$n")
done
wake_names+=(wake)
IFS=, read -r -a start_names <<<"$(result_value starts)"
for start in fill "${start_names[@]}"; do
  cp "$work/$start-workspace-init.log" "$evidence/$start-workspace-init.log"
done
for start in "${start_names[@]}"; do
  cp "$work/$start-roles.log" "$evidence/$start-roles.log"
done
issue=$(result_value issue)
pod=$(result_value wake-pod)
snapshot=$(result_value fill-snapshot)
kind_k -n legion get pod "$pod" -o yaml >"$evidence/wake-pod.yaml"
note "issue $issue: cold pod $(result_value cold-pod), warm fill $(result_value fill-pod), $wakes wakes, the last's pod $pod"
pass

begin cold-start
cold_log=$evidence/cold-workspace-init.log
[ "$(result_value cold-data-source)" = none ] || fail "the cold start's claim was made from $(result_value cold-data-source)"
! grep -q '^workspace-init: step warm-adoption ' "$cold_log" || fail "the cold start's workspace-init adopted a warm workspace, though no warm snapshot existed"
note "claim $(result_value cold-claim) made empty; workspace-init ran $(result_value cold-run)s; $(result_value cold-create-to-roles)s from the pod's creation to its roles container's start"
steps "$cold_log" | while IFS= read -r line; do note "$line"; done
pass

begin fill
fill_log=$evidence/fill-workspace-init.log
grep -q '^workspace-init: step warm-stamp took ' "$fill_log" || fail "the warm fill's workspace-init log has no warm-stamp step"
note "pod $(result_value fill-pod): workspace-init ran $(result_value fill-run)s; snapshot $snapshot ready $(result_value fill-snapshot-ready)s after its creation, restore size $(result_value fill-restore-size)"
steps "$fill_log" | while IFS= read -r line; do note "$line"; done
pass

begin earlier-wakes
# Each wake but the last, whose pod a release ended before the next: its claim was made from the
# fill's snapshot, and its workspace-init adopted the warm workspace.
for name in "${wake_names[@]}"; do
  [ "$name" != wake ] || continue
  [ "$(result_value "$name-data-source")" = "$snapshot" ] ||
    fail "the $name's claim $(result_value "$name-claim") was made from $(result_value "$name-data-source"), want the warm snapshot $snapshot"
  grep -q '^workspace-init: step warm-adoption took ' "$evidence/$name-workspace-init.log" ||
    fail "the $name's workspace-init took the cold path: its log has no warm-adoption step"
  note "$name: pod $(result_value "$name-pod"), claim made from $snapshot in $(result_value "$name-claim-to-volume")s; workspace-init ran $(result_value "$name-run")s; roles started $(result_value "$name-create-to-roles")s after the pod's creation"
done
note "$((wakes - 1)) earlier wakes"
pass

begin wake-claim
[ "$(result_value wake-data-source)" = "$snapshot" ] ||
  fail "the wake's claim $(result_value wake-claim) was made from $(result_value wake-data-source), want the warm snapshot $snapshot"
held=$(kind_k -n legion get pvc "$(result_value wake-claim)" -o jsonpath='{.spec.dataSourceRef.apiGroup}/{.spec.dataSourceRef.kind}/{.spec.dataSourceRef.name}')
[ "$held" = "snapshot.storage.k8s.io/VolumeSnapshot/$snapshot" ] || fail "the API server holds the wake's claim's data source as $held"
note "claim $(result_value wake-claim) made from VolumeSnapshot $snapshot; its volume was there $(result_value wake-claim-to-volume)s after the claim (the CSI hostpath driver's restore)"
pass

begin wake-log
wake_log=$evidence/wake-workspace-init.log
adoption=$(grep '^workspace-init: step warm-adoption took ' "$wake_log") ||
  fail "the wake's workspace-init took the cold path: its log has no warm-adoption step: $(tail -n 5 "$wake_log" | tr '\n' ' ')"
adopted=$(grep -E 'Workspace .+ holds the files of the warm workspace the volume held at .+ \([0-9a-f]{40}\), moved onto [0-9a-f]{40}$' "$wake_log") ||
  fail "the wake's workspace-init log has no adoption line"
warm_base=$(sed -E 's/.*\(([0-9a-f]{40})\), moved onto [0-9a-f]{40}$/\1/' <<<"$adopted")
start_commit=$(sed -E 's/.*, moved onto ([0-9a-f]{40})$/\1/' <<<"$adopted")
workspace=$(sed -n 's|^workspace-init: \(/[^ ]*\) on [^ ]* from [^ ]*$|\1|p' "$wake_log" | tail -n 1)
[ -n "$workspace" ] || fail "the wake's workspace-init log ends with no workspace line: $(tail -n 3 "$wake_log" | tr '\n' ' ')"
note "$adoption"
note "${adopted#workspace-init: }"
note "workspace-init ran $(result_value wake-run)s; $(result_value wake-create-to-roles)s from the pod's creation to its roles container's start"
steps "$wake_log" | while IFS= read -r line; do note "$line"; done
pass

begin wake-workspace
role=architect
for _ in $(seq 1 90); do
  in_workspace true >/dev/null && break
  sleep 2
done
# jj diff --summary is the one jj command here that snapshots the working copy, reading every file
# of it, as the issue-pod start proof's workspace check reads it.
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

begin wake-start-commit
clone=/legion/repos/github.com/$repository
# shellcheck disable=SC2016 # a jj template, not the shell's
parent=$(read_in_workspace jj log --ignore-working-copy --no-graph --color=never -r @- -T 'commit_id ++ "\n"')
# shellcheck disable=SC2016 # a jj template, not the shell's
working=$(read_in_workspace jj log --ignore-working-copy --no-graph --color=never -r @ -T 'commit_id ++ "\n"')
# shellcheck disable=SC2016 # a jj template, not the shell's
bookmarked=$(read_in_workspace jj log --ignore-working-copy --no-graph --color=never -r "bookmarks(exact:\"legion/$issue\")" -T 'commit_id ++ "\n"')
origin=$(kind_k -n legion exec "$pod" -c roles -- git -C "$clone" rev-parse "refs/remotes/origin/$default_branch") ||
  fail "git rev-parse refs/remotes/origin/$default_branch in pod $pod's $clone: $origin"
[ "$parent" = "$start_commit" ] || fail "@- is $parent, and the adoption moved the workspace onto $start_commit"
[ "$parent" = "$origin" ] || fail "@- is $parent, and the clone's origin/$default_branch is $origin: the issue has no branch of its own on GitHub, so it starts at the default branch"
[ "$bookmarked" = "$working" ] || fail "the issue's bookmark legion/$issue is at $(printf %q "$bookmarked"), want the working-copy commit $working"
kind_k -n legion exec "$pod" -c roles -- git -C "$clone" merge-base --is-ancestor "$warm_base" "$parent" ||
  fail "the warm fill's commit $warm_base is no ancestor of the wake's start $parent"
# shellcheck disable=SC2016 # expanded by the pod's shell
differ=$(kind_k -n legion exec "$pod" -c roles -- sh -c 'git -C "$1" diff --name-only "$2" "$3" | wc -l' differ "$clone" "$warm_base" "$parent" | tr -d ' ')
note "@- $parent is the clone's origin/$default_branch, the issue's start; legion/$issue is at @ $working"
note "the warm fill's commit $warm_base is an ancestor of it, and $differ files differ between the two, the files the adoption wrote"
pass

begin verdict
for start in "${start_names[@]}"; do
  echo "START $start pod=$(result_value "$start-pod") data-source=$(result_value "$start-data-source") create-to-roles=$(result_value "$start-create-to-roles")s create-to-init=$(result_value "$start-create-to-init")s workspace-init=$(result_value "$start-run")s claim-to-volume=$(result_value "$start-claim-to-volume")s"
  steps "$evidence/$start-workspace-init.log"
done
# The moments each start's logs stamp, in ms from its pod's creation (whole seconds), -1 for one
# not read: workspace-init's last line, the architect's launcher connected, its shim spawned its
# agent, its setup command done.
for start in "${start_names[@]}"; do
  echo "TIMES roles-during-fill=$roles_during_fill setup-sleep=$setup_sleep start=$start create-to-roles-s=$(result_value "$start-create-to-roles") fill-end-ms=$(result_value "$start-ms-fill-end") connected-ms=$(result_value "$start-ms-connected") spawned-ms=$(result_value "$start-ms-spawned") setup-done-ms=$(result_value "$start-ms-setup-done") workspace-init-s=$(result_value "$start-run")"
done
echo "FILL pod=$(result_value fill-pod) workspace-init=$(result_value fill-run)s snapshot=$snapshot snapshot-ready=$(result_value fill-snapshot-ready)s restore-size=$(result_value fill-restore-size)"
steps "$evidence/fill-workspace-init.log"
runs=$(for start in "${wake_names[@]}"; do printf '%ss ' "$(result_value "$start-run")"; done)
echo "the wakes' workspace-init ran ${runs% } against the cold start's $(result_value cold-run)s; the last wake's roles started $(result_value wake-create-to-roles)s after its pod's creation against $(result_value cold-create-to-roles)s"
pass

begin teardown
kind_sandbox_teardown 0 "$evidence"
remove_cluster_volumes
note "deleted kind cluster $cluster and its volumes"
pass
run_end
