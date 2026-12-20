#!/usr/bin/env bash
# Real wall-clock pod-update scheduling proof. Run on an amd64 Linux host with Docker privilege,
# never in an issue pod. See docs/pod-update-scheduling-kind.md. All arms/cases are collected even
# when the checkout is expected red; a setup error is never accepted as a negative control.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export TMPDIR=${TMPDIR:-${RUNNER_TEMP:?set TMPDIR to a scratch directory}}
evidence=${POD_UPDATE_SCHEDULING_EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/pod-update-scheduling-evidence.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

work=$(mktemp -d "$TMPDIR/pod-update-scheduling.XXXXXXXX")
cluster=legion-pod-update-$$
pg=$cluster-pg
nats=$cluster-nats
driver=$cluster-driver
base=b7563a8277b6f7c0f422231635dc920d5f053ce0
# standing is this change before its finish of standing replacement records left the walk's turn:
# the control of the standing-records case, which needs no seam laid over it.
standing=9b6ba5cb924b896dee803de008261bf209a4629a
head_revision=$(git -C "$root" rev-parse HEAD)
image=${LEGION_E2E_IMAGE:-}
failed=0
check=prerequisites
started=$SECONDS
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037
export GOCACHE=$work/cache/go-build GOMODCACHE=$work/cache/go-mod
# The EXIT trap removes $work; Go otherwise makes its module cache read-only.
export GOFLAGS=-modcacherw
mkdir -p "$GOCACHE" "$GOMODCACHE"
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
begin() { check=$1; printf '== %s\n' "$check"; }
# cleanup tears the run down and prints its last line through lib/run-verdict.sh: PASS only for a
# run that reached run_end, the script's last statement, which the failed accumulator's exit stands
# before. A run a signal ended reads FAIL, and the teardown keeps the cluster's evidence for it.
cleanup() {
  local status=$?
  docker rm -f -v "$driver" "$nats" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf -- "$work"
  run_verdict "$status" \
    "pod update scheduling kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "pod update scheduling kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail 'amd64 Linux is required for kind and gVisor'
for tool in docker go git kubectl curl jq bun tar zstd sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not installed"
done
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head_revision") ||
    fail "no worker image for $head_revision; dispatch worker-image.yaml at this exact head"
fi
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail 'LEGION_E2E_IMAGE must be <worker image>@sha256:<64 hex>'
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail 'GNU tar with --zstd is required'
if [ -n "${LEGION_E2E_KIND:-}" ]; then command -v "$kind_bin" >/dev/null || fail "$kind_bin is not installed"; fi
docker pull "$image" >/dev/null
image_version=$(docker run --rm --entrypoint /opt/legion/bin/legion "$image" version)
IFS= read -r image_build <<<"$image_version"
[[ $image_build == "legion "*" commit $head_revision" ]] ||
  fail "the worker image must be built from $head_revision; it reports: $image_build"
printf '%s\n' "$image_version" >"$evidence/worker-image-version.txt"

begin drivers
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon

begin cluster
if [ -z "${LEGION_E2E_KIND:-}" ]; then kind_sandbox_install_kind "$work"; fi
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_broker_start "$root" "$work" "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
docker run -d --name "$pg" --network kind --cpus 2 --memory 2g --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
docker run -d --name "$nats" --network kind --cpus 1 --memory 512m "$nats_image" -js -m 8222 >/dev/null
for _ in $(seq 1 60); do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -U postgres >/dev/null || fail 'Postgres did not become ready'

run_case() {
  local arm=$1 variant=$2 test=$3 db=${1}_${2} status=0 dir=$evidence/$1-$2 missing
  local revision=$base
  case $arm in
    head | holdgate) revision=$head_revision ;;
    standing) revision=$standing ;;
  esac
  begin "$arm-$variant"
  mkdir -p "$dir/home" "$dir/tmp"
  docker exec "$pg" createdb -U postgres "$db"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "$db" >"$work/driver.env")
  # The worker image has the real git/jj the whole daemon's boot needs; busybox alone does not.
  # It has no `ip` (no iproute2, and its busybox installs no applet links), so the driver reads
  # its IPv4 address on the kind network from the /etc/hosts entry Docker writes for its hostname,
  # through getent, which the essential libc-bin package installs.
  # shellcheck disable=SC2016
  docker run --rm --name "$driver" --network kind --cpus 2 --memory 3g --user "$(id -u):$(id -g)" \
    --entrypoint /bin/bash -v "$work:$work" -v "$evidence:$evidence" \
    -e HOME="$dir/home" -e TMPDIR="$dir/tmp" -e XDG_CACHE_HOME="$dir/tmp/cache" \
    -e LEGION_E2E_WORK="$dir" -e LEGION_E2E_CASE="$variant" \
    -e LEGION_E2E_REVISION="$revision" -e LEGION_E2E_IMAGE="$image" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_TEST_NATS_URL="nats://$nats:4222" -e LEGION_TEST_NATS_MONITOR_URL="http://$nats:8222" \
    --env-file "$work/driver.env" "$image" -c \
    'LEGION_E2E_STREAM_HOST=$(getent ahostsv4 "$(cat /etc/hostname)" | awk "NR==1{print \$1}"); [ -n "$LEGION_E2E_STREAM_HOST" ] || { echo "the driver container has no IPv4 address for its hostname $(cat /etc/hostname)" >&2; exit 1; }; export LEGION_E2E_STREAM_HOST; exec "$1" -test.v -test.count=1 -test.timeout=60m -test.run "^$2$"' \
    scheduling-driver "$work/$arm.test" "$test" 2>&1 | tee "$dir/driver.log" || status=$?
  # Every arm's daemon boots past the image probe only through the driver's stand-in, which prints
  # this marker to the driver log the moment it runs, even when the case fails afterwards.
  grep -Fq 'IMAGE-PROBE-STAND-IN runtime=*sandbox.Runtime' "$dir/driver.log" ||
    { note "$arm-$variant: the driver log shows no run of the image-probe stand-in"; failed=1; }
  if [ "$arm" = head ]; then
    if [ "$status" -ne 0 ]; then
      note "the head driver exited $status"; failed=1
    elif ! missing=$(go_tests_passed "$dir/driver.log" "$test"); then
      note "the head driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"; failed=1
    fi
  else
    if [ "$status" -eq 0 ] || ! grep -Fq 'OBSERVATIONS-COMPLETE' "$dir/driver.log"; then
      note "$arm control failed to reach its assertion boundary (status $status)"; failed=1
    fi
    # A control is judged on the times it reached: a committed ask row, a runtime replacement
    # call or a decision line against its deadline, never a log line an old build does not write.
    case $arm in
      holdgate)
        grep -Fq 'FAIL hold-crossed/holding:' "$dir/driver.log" || { note 'hold control did not reject crossing H'; failed=1; }
        ;;
      standing)
        grep -Eq 'FAIL within-30s/ask/.*sched-40-tester:' "$dir/driver.log" || { note "standing control did not miss C's ask deadline by 30 s"; failed=1; }
        grep -Fq 'FAIL within-30s/call/SCHED-40:' "$dir/driver.log" || { note "standing control did not miss Q's decision deadline by 30 s"; failed=1; }
        ;;
      *)
        grep -Fq 'Q-BOUND-OBSERVED' "$dir/driver.log" || { note 'control omitted Q bound observation'; failed=1; }
        grep -Eq 'FAIL ask-(row|deadline)/.*sched-2-tester:' "$dir/driver.log" || { note 'control did not reject missing or late Q C enqueue'; failed=1; }
        grep -Fq 'FAIL decided-by-deadline/SCHED-2:' "$dir/driver.log" || { note 'control did not reject Q decision deadline'; failed=1; }
        if [ "$arm" = base ]; then
          grep -Eq 'FAIL ask-(row|deadline)/.*sched-1-tester:' "$dir/driver.log" || { note 'base did not reject missing or late P C enqueue'; failed=1; }
          grep -Fq 'FAIL decided-before-bound/SCHED-1:' "$dir/driver.log" || { note 'base did not reject missing or late P decision'; failed=1; }
        fi
        ;;
    esac
  fi
  # Each next case starts with its own database, NATS reset and no Sandbox from the previous case.
  kind_k -n legion delete sandboxes --all --wait=true --timeout=300s
  kind_k -n legion delete persistentvolumeclaims --all --wait=true --timeout=300s
}

# Tester scratch run (INFRA-8862 third testing round): only the tester's added head cases.
run_case head q2late TestPodUpdateSchedulingTesterLateRolesLive
run_case head tnearbound TestPodUpdateSchedulingTesterNearBoundLive
run_case head slowrecovery TestPodUpdateSchedulingTesterSlowRecoveryLive
begin verdict
[ "$failed" -eq 0 ] || exit 1
run_end
