#!/usr/bin/env bash
# The gateway-class mark's live proof on a throwaway kind cluster: check c-kind-mark. Legion's
# daemon labels the pod template of its project controller's pod, and of each issue pod whose issue
# its record resolves to P0, `legion.dev/gateway-class: high`, keeps it in step with the record and
# writes it nowhere else. The driver
# (packages/daemon/internal/daemon/gateway_class_live_test.go, built with -tags e2e) boots the whole
# daemon as `legion start` does, from the `controller: daemon` legion.yaml its own loader reads,
# with `runtime: kubernetes` on this cluster, so the daemon's own Sandbox runtime makes every pod
# through Agent Sandbox v1.0.3's controller under gVisor, and Dispatch's issue.updated events reach
# its real intake over a JetStream of the run's own. Its eight cases each print what they read:
# (1) the controller's Sandbox and its pod's first watch event carry the label; (2) a P0 root
# whose record committed while the P0 bound held it, and whose own row then found no Sandbox, is
# launched with the label on its pod's first watch event, and a P1 root's pod carries none;
# (3) a running pod follows its issue's own priority, with and without resolved_priority, within
# 30 seconds of each commit; (4) an issue with no priority of its own, under a Dispatch parent
# never handed to Legion, follows the two events of
# internal/intake/testdata/dispatch-resolved/resolved-only.json, rewritten to the run's issues;
# (5) a launch held at either of its two holds while its record changes ends with the changed
# mark; (6) a Sandbox Suspended between its launch's template and its passes takes a promotion and
# starts no pod; (7) after the proof removes both label and counter from the P0 and controller
# templates and adds a stale high label to a P1 template, a same-store restart repairs all three
# within 2 minutes of its first /readyz 200; (8) a ValidatingAdmissionPolicy
# that refuses the write leaves the pod unlabelled until it goes. The driver then reads the end:
# no pod, Sandbox, container or volume claim replaced, no update round, the label on no other
# object, and one line of the daemon's for each write of the mark.
#
# Each check prints `== <name>`, what it observed and `ok <name> (<s>s)`; the first that fails
# ends the run non-zero, naming it. The driver's check holds only when its output carries the
# `--- PASS` line of its own test, which lib/go-tests-passed.sh reads: a driver that skipped, or
# whose -test.run matched no test, exits 0 too.
#
# Run it from a checkout on an amd64 (x86_64) Linux host — the gVisor release, kind's binary and
# the static driver it builds are amd64 only — as
#   bash scripts/e2e/gateway-class-kind.sh
# with docker, go, bun, openssl, kubectl, curl, jq, zstd, sha256sum, sha512sum and a tar that
# supports --zstd installed. It installs kind v0.33.0 by sha256 and makes the cluster on that
# release's node image as .github/ci-images.yaml copies it by digest (lib/kind-sandbox.sh's
# kind_sandbox_install_kind), unless LEGION_E2E_KIND names a kind binary, which then makes it on
# that kind's own default. The pods run the worker image of the checkout's own commit:
# LEGION_E2E_IMAGE names it by digest, and where it is unset the run reads the digest of
# `ghcr.io/cybermonklabs/legion-worker:sha-<the first 12 hex of HEAD>`, which a dispatch of
# `.github/workflows/worker-image.yaml` on the branch publishes (e2e.yaml's head-worker-image job
# makes it before the proof starts), and fails naming the tag when the registry has none; so
# .github/e2e-scripts.json marks the proof dispatch_only, with head_worker_image. The cluster, the
# Postgres and the NATS server are the run's own, every kubectl call names the cluster's
# kubeconfig and context, and all of them go on any exit.
# GATEWAY_CLASS_EVIDENCE_DIR (default a fresh /tmp directory, kept and printed) keeps the
# transcript, the driver's build log and output, legion.yaml, daemon log, pod and Sandbox watch
# events, observations and gateway_class rows, the cluster's objects after the driver, and, on a
# failure, what the legion namespace held (cluster-at-failure.txt).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${GATEWAY_CLASS_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-gateway-class-evidence.XXXXXXXX)}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-image.sh
. "$root/scripts/e2e/lib/nats-image.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"

# The store's image: the pinned Postgres the repository's CI tests against, as
# .github/ci-images.yaml copies it.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
test_name=TestTheGatewayClassMarkLive

cluster=legion-gateway-class-$$
work=$(mktemp -d "/tmp/legion-e2e-gateway-class.$$.XXXXXXXX")
pg=$cluster-pg
# The driver is a container (<cluster>-head), a NATS server (<cluster>-nats-head) and a database
# (head).
build_pid=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup tears the run down and prints its last line through lib/run-verdict.sh: PASS only for a
# run that reached run_end, the script's last statement. A run a signal ended reads FAIL, and the
# teardown keeps the cluster's evidence for it as it does for a failure.
cleanup() {
  local status=$? ended
  ended=$(run_status "$status")
  [ -z "$build_pid" ] || kill "$build_pid" 2>/dev/null || true
  docker rm -f -v "$cluster-head" "$cluster-nats-head" "$pg" >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$ended" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "gateway class kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "gateway class kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

# worker_image is the image the run's pods run: LEGION_E2E_IMAGE, or the worker image of the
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

# build_driver builds the checkout's driver into $work/driver-head.test, static, so it runs in the
# busybox container.
build_driver() {
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go -C "$root/packages/daemon" test -c -trimpath -tags e2e -o "$work/driver-head.test" ./internal/daemon
  note "built $work/driver-head.test from $root"
}

# drive NAME NAMESPACE runs the driver NAME against the namespace NAMESPACE, a database of its own
# on the run's Postgres and a NATS server of its own, in a container on the kind network beside the
# node: the pods dial the worker stream and the driver's Dispatch and Envoy stand-ins at that
# container's own address, and it reads the cluster through kind's internal kubeconfig. The store's
# URL, for its own database, reaches the container through a file of the run's own,
# $work/driver-NAME.env, that only its user reads (--env-file), not through docker's arguments,
# which every user of the machine can read while the container runs. The driver writes its evidence
# under $evidence/NAME. The test's name reaches the container's script as its first argument, after
# the binary, so the pattern and the check read one name.
drive() {
  local name=$1 namespace=$2 nats=$cluster-nats-$1 logs="" _
  mkdir -p "$evidence/$name" "$work/run-$name"
  (umask 077 && printf 'LEGION_E2E_STORE_DSN=postgres://postgres:p@%s:5432/%s?sslmode=disable\n' "$pg" "${name//-/_}" >"$work/driver-$name.env")
  docker run -d --name "$nats" --cpus 1 --memory 512m --network kind "$nats_image" -js >/dev/null
  for _ in $(seq 1 30); do
    logs=$(docker logs "$nats" 2>&1) || true
    [[ $logs != *"Server is ready"* ]] || break
    sleep 1
  done
  [[ $logs == *"Server is ready"* ]] || fail "the NATS server $nats did not say it is ready within 30s: $logs"
  # shellcheck disable=SC2016 # expanded by the driver container's shell
  kind_sandbox_on_kind "$name" "$work" -v "$evidence:$evidence" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$work/run-$name" -e LEGION_E2E_EVIDENCE="$evidence/$name" \
    -e LEGION_E2E_NAMESPACE="$namespace" -e LEGION_E2E_RESOLVED_ONLY="$work/resolved-only.json" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    --env-file "$work/driver-$name.env" \
    -e LEGION_E2E_NATS_URL="nats://$nats:4222" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=40m -test.v -test.run "^$1\$"' \
    "$work/driver-$name.test" "$test_name"
}

# cluster_state NAME NAMESPACE writes what NAMESPACE holds once the driver NAME has run — its pods,
# Sandboxes and volume claims, the Sandboxes whole, its events and its containers' last logs — to
# $evidence/cluster-NAME.txt.
cluster_state() {
  {
    kind_k -n "$2" get pods,sandboxes,persistentvolumeclaims -o wide
    kind_k -n "$2" get sandboxes -o yaml
    kind_k -n "$2" get events --sort-by=.lastTimestamp
    kind_k -n "$2" logs --all-containers --prefix --tail=100 -l legion.dev/project
  } >"$evidence/cluster-$1.txt" 2>&1 || true
}

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the driver it builds are amd64; this host is $(uname -m)"
for tool in docker go kubectl curl jq zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
image=$(worker_image)
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "worker image $image, for $(git -C "$root" rev-parse HEAD)"
note "NATS image $nats_image"
cp "$root/packages/daemon/internal/intake/testdata/dispatch-resolved/resolved-only.json" "$work/resolved-only.json"
[ -z "${GITHUB_RUN_ID:-}" ] || echo "${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:-cybermonklabs/legion}/actions/runs/$GITHUB_RUN_ID" >"$evidence/run.txt"
pass

begin drivers
build_driver >"$evidence/build.log" 2>&1 &
build_pid=$!
note "building the checkout's driver in the background, while the cluster comes up: $evidence/build.log"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin image
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

# The daemon is on dispatch_token_broker: it trades its own Dispatch token at the driver's
# in-process scratch broker (the Dispatch stand-in answers its whoami), and its
# runtime.kubernetes.agent_secrets is lib/kind-broker.sh's fake broker, where every pod it
# launches, in the legion namespace, trades its exchange identity.
begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" -c max_connections=300 >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c "create database head" >/dev/null
note "Postgres $pg on the kind network: $(docker exec "$pg" postgres --version), a database for the driver"
pass

begin drivers-built
if ! wait "$build_pid"; then
  build_pid=
  cat "$evidence/build.log"
  fail "the driver did not build; the build's log is above and in $evidence/build.log"
fi
build_pid=
cat "$evidence/build.log"
pass

begin head
drive head legion 2>&1 | tee "$evidence/driver-head.log" ||
  fail "the checkout's driver failed: its output is above and in $evidence/driver-head.log"
missing=$(go_tests_passed "$evidence/driver-head.log" "$test_name") ||
  fail "the checkout's driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test"
grep -F '   observe ' "$evidence/driver-head.log" >"$evidence/observed.txt" || true
cluster_state head legion
note "$(wc -l <"$evidence/observed.txt") observations in $evidence/observed.txt"
pass

# The proof went through the broker: the daemon registered at least one pod's session there, so the
# pods trade their identity at it rather than carrying a shared token.
begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
