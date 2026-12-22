#!/usr/bin/env bash
# The live proof of the backlog freeze (v-backlog-freeze of INFRA-3570's Verification): after a
# person moves an issue to backlog through the real `dispatch` CLI, no line with a time more than
# 10 seconds after the move is in either writer's file, the issue's sessions end, the store holds
# no save of its work, and the task's pull request stays in the merge queue at its place.
# scripts/e2e/docs/backlog-freeze-kind.md says
# what each run drives and reads, and what stands in.
#
#   bash scripts/e2e/backlog-freeze-kind.sh [--candidate <rev>] [--control | --positive | --queue-fault merge|head]
#
# On one private kind cluster with Agent Sandbox and gVisor (lib/kind-sandbox.sh), it runs the
# driver (TestBacklogFreezeInIssuePod, packages/daemon/internal/daemon/
# backlog_freeze_kind_live_test.go, with its model and merge-queue stand-ins in
# backlog_freeze_model_live_test.go and backlog_freeze_queue_live_test.go, -tags e2e) three times,
# each through lib/live-rig.sh's live_rig_proof in a container of the candidate's worker image on
# the kind network, as first-message-pod-kind.sh runs its driver:
#   control            the candidate with the freeze taken out (testdata/backlog-freeze-kind-no-
#                      freeze.patch, so only the end of each session stops its writers): its
#                      verdict line must say background-writer=FAIL, and a verdict of INCONCLUSIVE
#                      is no valid control
#   positive           the candidate itself: its verdict line must say verdict=PASS, and
#                      INCONCLUSIVE is no pass
#   queue-fault-merge  the candidate itself, with the merge-queue stand-in merging the task's pull
#                      request right after the move (BACKLOG_FREEZE_QUEUE_FAULT=merge): its verdict
#                      line must say verdict=INCONCLUSIVE and queue-place=INCONCLUSIVE
# in that order, and passes only where all three end as each must; it prints the three verdict
# lines. --control, --positive or --queue-fault merge|head runs that one alone, the head fault
# moving the pull request to another head instead.
#
# A run is INCONCLUSIVE when the task's pull request merged, left the merge queue or stood at
# another head by the read 30 seconds after the move, as a queue whose minimum is one entry merges
# it once its required check passes: the queue then shows nothing of the move. The queue-fault
# run drives that branch end to end.
#
# The candidate is <rev> (HEAD by default): its tree, taken with `git archive`, with this
# checkout's driver files (driver_files below) laid over it, so a candidate from before the driver
# runs the same check; a candidate whose test helpers the driver no longer compiles against fails
# at its run's `driver` check. Its pods run ghcr.io/cybermonklabs/legion-worker:sha-<the first 12
# hex of rev> by digest, or LEGION_E2E_IMAGE (<image>@sha256:<64 hex>). worker-image.yaml publishes
# the tag for a branch's head; e2e.yaml's head-worker-image job builds it before a dispatch of this
# row.
#
# Needs an amd64 Linux host with docker, git, tar, bun, patch, kubectl, curl, jq, openssl, zstd and
# a tar that supports --zstd. The daemon is on dispatch_token_broker, and its
# runtime.kubernetes.agent_secrets is lib/kind-broker.sh's fake broker in the cluster, as
# first-message-pod-kind.sh's is: each role's session registers there for its pod, and each run
# must write at least one registration. BACKLOG_FREEZE_KIND_EVIDENCE_DIR (default a fresh
# directory, kept and printed) holds a directory of each run's name, each a live_rig_proof evidence
# directory with the driver's backlog-freeze-verdict.txt, its readings and the daemon's log, and
# the broker's log; on a failure the cluster state is in cluster-at-failure.txt.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

check=arguments
note() { printf '  %s\n' "$*"; }
fail() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 1
}
refuse() {
  printf 'FAIL %s: %s\n' "$check" "$*" >&2
  exit 2
}
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

candidate=HEAD
runs=(control positive queue-fault-merge)
while [ "$#" -gt 0 ]; do
  case "$1" in
    --candidate)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "--candidate takes the commit the candidate daemon is built from"
      candidate=$2
      shift 2
      ;;
    --candidate=*)
      candidate=${1#--candidate=}
      [ -n "$candidate" ] || refuse "--candidate takes the commit the candidate daemon is built from"
      shift
      ;;
    --control)
      runs=(control)
      shift
      ;;
    --positive)
      runs=(positive)
      shift
      ;;
    --queue-fault)
      case "${2:-}" in
        merge | head) ;;
        *) refuse "--queue-fault takes merge or head" ;;
      esac
      runs=("queue-fault-$2")
      shift 2
      ;;
    *)
      refuse "unknown argument '$1': this script takes --candidate <rev>, and --control, --positive or --queue-fault merge|head"
      ;;
  esac
done

started=$SECONDS
label="backlog freeze kind e2e (${runs[*]})"
driver_files=(
  packages/daemon/internal/daemon/backlog_freeze_kind_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_model_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_queue_live_test.go
  packages/daemon/internal/daemon/backlog_freeze_judge_test.go
)
control_patch=$root/scripts/e2e/testdata/backlog-freeze-kind-no-freeze.patch
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
work=''
evidence=''
pg="backlog-freeze-pg-$$"

cleanup() {
  local status=$?
  if [ -n "$evidence" ]; then
    if [ "$(run_status "$status")" -ne 0 ] && [ -n "$kind_cluster" ]; then
      kind_k -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
        >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
    fi
    kind_broker_logs "$evidence/fake-broker.log"
    kind_sandbox_teardown "$(run_status "$status")" "$evidence" || status=1
  fi
  if docker inspect "$pg" >/dev/null 2>&1; then
    docker rm -f -v "$pg" >/dev/null || status=1
  fi
  # The kind volumes and the Go module cache hold root-owned or read-only entries.
  if [ -n "$work" ]; then
    if docker run --rm --network none --cpus 1 --memory 512m --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" && chmod -R u+rwX "$work" && rm -rf "$work"; then
      :
    else
      echo "could not remove the run's work directory $work" >&2
      status=1
    fi
  fi
  run_verdict "$status" \
    "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL at $check after $((SECONDS - started))s (evidence: ${evidence:-none})"
}
trap cleanup EXIT

check=prerequisites
for tool in docker git tar bun patch kubectl curl jq openssl; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
sha=$(git -C "$root" rev-parse --verify "$candidate^{commit}" 2>/dev/null) ||
  refuse "--candidate '$candidate' names no commit of this checkout"
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$sha") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${sha:0:12}, the worker image of $sha; run worker-image.yaml on a branch at that commit (gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>), or name an image in LEGION_E2E_IMAGE"
fi
[[ $image == *@sha256:* ]] || refuse "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
mkdir -p "$base"
work=$(mktemp -d "$base/backlog-freeze.XXXXXXXX")
evidence=${BACKLOG_FREEZE_KIND_EVIDENCE_DIR:-$(mktemp -d "$base/backlog-freeze-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
note "the candidate $sha ($candidate); its pods run $image; runs: ${runs[*]}"

# make_tree NAME [PATCH]: the candidate's tree in $work/NAME, with this checkout's driver files laid
# over it, PATCH applied as the control patches' drivers apply theirs (patch --fuzz=0), and
# node_modules of its own, which the driver packs the plugins and runs the dispatch CLI through.
make_tree() {
  local tree=$work/$1 file
  mkdir -p "$tree"
  git -C "$root" archive "$sha" | tar -x -C "$tree" || fail "could not take the tree of $sha"
  for file in "${driver_files[@]}"; do
    cp "$root/$file" "$tree/$file" || fail "could not lay $file over the tree of $sha"
  done
  if [ -n "${2:-}" ]; then
    (cd "$tree" && patch --batch --forward --fuzz=0 -p1 <"$2") >"$evidence/$1-patch.log" 2>&1 ||
      fail "the control patch $(basename "$2") does not apply to the tree of $sha; see $evidence/$1-patch.log"
  fi
  (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/$1-bun-install.log" 2>&1 ||
    fail "bun install in the $1 tree failed; see $evidence/$1-bun-install.log"
  note "the $1 tree: $sha${2:+ with $(basename "$2")}, this checkout's driver laid over it"
}

check=trees
for run in "${runs[@]}"; do
  case "$run" in
    control) make_tree control "$control_patch" ;;
    *) [ -d "$work/positive" ] || make_tree positive ;;
  esac
done

check=cluster
kind_sandbox_install_kind "$work"
kind_sandbox_create "backlog-freeze-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --network kind --cpus 2 --memory 2g -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -U postgres >/dev/null || fail "the run's PostgreSQL did not come up"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || fail "the run's PostgreSQL container has no kind-network address"
kubectl_bin=$(command -v kubectl)

# run_driver RUN TREE FAULT EXPECT: one run of the driver, named RUN, over TREE's tree, with the
# queue stand-in's FAULT (empty for none), into RUN's evidence; EXPECT is live_rig_proof's (pass,
# or fail, which holds only that the test ran). The legion namespace is emptied of what an
# earlier run left first.
run_driver() {
  local run=$1 tree=$work/$2 fault=$3 expect=$4 out=$evidence/$1
  mkdir -p "$out"
  rm -f "$out/backlog-freeze-verdict.txt"
  kind_k -n legion delete sandboxes --all --wait=true --timeout=300s >/dev/null ||
    fail "could not empty the legion namespace of an earlier run's Sandboxes"
  kind_k -n legion delete pods,persistentvolumeclaims --all --wait=true --timeout=300s >/dev/null ||
    fail "could not empty the legion namespace of an earlier run's pods and volume claims"
  docker run --rm --name "$kind_cluster-driver-$run" --network "container:$pg" --user "$(id -u):$(id -g)" \
    --cpus 4 --memory 8g -v "$work:$work" -v "$out:$out" \
    -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$tree" \
    -e HOME="$work" -e TMPDIR="$work/tmp" -e BACKLOG_FREEZE_RUN="$run" -e BACKLOG_FREEZE_QUEUE_FAULT="$fault" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
    -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
    -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 \
    --entrypoint /bin/bash "$image" -c \
    'set -euo pipefail; root=$1; export LEGION_E2E_REPO_ROOT=$root; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "$2" "$3" "^TestBacklogFreezeInIssuePod\$" "$4" "$5" standin' \
    backlog-freeze "$tree" "backlog freeze $run" "backlog-freeze-$run" "$out" "$expect"
}

# verdict_of RUN: the driver's verdict line of RUN, or nothing where it wrote none.
verdict_of() {
  local file=$evidence/$1/backlog-freeze-verdict.txt
  [ -s "$file" ] || return 0
  head -n 1 "$file"
}

# Each run's verdict line, printed together once every run has ended as it must.
verdicts=()
for run in "${runs[@]}"; do
  check=$run
  registered=$(kind_broker_registrations)
  case "$run" in
    control)
      run_driver control control '' fail || fail "the control run did not run its test; see $evidence/control"
      line=$(verdict_of control)
      [ -n "$line" ] || fail "the control run wrote no verdict line: its driver ended before its reads; see $evidence/control/proof.log"
      note "$line"
      case " $line " in
        *" verdict=INCONCLUSIVE "*) fail "the control is INCONCLUSIVE, so it is no valid control: the task's pull request merged, left the queue or moved to another head before the read; $line" ;;
        *" background-writer=FAIL "*) note "the control fails at the background writer, as the check says it must" ;;
        *) fail "the control's verdict does not fail at the background writer, so this run cannot show the freeze: $line" ;;
      esac
      ;;
    queue-fault-*)
      run_driver "$run" positive "${run#queue-fault-}" fail || fail "the $run run did not run its test; see $evidence/$run"
      line=$(verdict_of "$run")
      [ -n "$line" ] || fail "the $run run wrote no verdict line: its driver ended before its reads; see $evidence/$run/proof.log"
      note "$line"
      case " $line " in
        *" verdict=INCONCLUSIVE "*" queue-place=INCONCLUSIVE "*) note "the queue fault ${run#queue-fault-} makes the run INCONCLUSIVE, and no pass" ;;
        *) fail "the queue fault ${run#queue-fault-} did not make the run INCONCLUSIVE at queue-place: $line" ;;
      esac
      ;;
    positive)
      if ! run_driver positive positive '' pass; then
        line=$(verdict_of positive)
        case " $line " in
          *" verdict=INCONCLUSIVE "*) fail "the positive run is INCONCLUSIVE, which is no freeze pass: the task's pull request merged, left the queue or moved to another head before the read; $line" ;;
          *) fail "the positive run failed; its verdict: ${line:-none}; see $evidence/positive" ;;
        esac
      fi
      line=$(verdict_of positive)
      note "$line"
      case " $line " in
        *" verdict=PASS "*) ;;
        *) fail "the positive run passed its driver but its verdict line does not say PASS: ${line:-none}" ;;
      esac
      ;;
  esac
  # The run went through the broker: the daemon registered at least one role's session there.
  now_registered=$(kind_broker_registrations)
  [ "${now_registered:-0}" -gt "${registered:-0}" ] ||
    fail "the broker wrote no registration of a pod's session during the $run run ($registered before it, ${now_registered:-0} after); its log is $evidence/fake-broker.log"
  note "the broker wrote $((now_registered - registered)) registrations of pods' sessions during the $run run"
  verdicts+=("$line")
done
check=verdicts
printf 'the verdict lines of the %d runs, each as it must end:\n' "${#verdicts[@]}"
printf '%s\n' "${verdicts[@]}"
run_end
