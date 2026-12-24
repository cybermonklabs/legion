#!/usr/bin/env bash
# Dispatch-only proof of the exact kubelet stop and final-writer journal on direct NATS and
# the actual edge WebSocket. Builds checked-in sources on a disposable GitHub Actions VM;
# no inputs other than the checked-out branch, public dependency pins and local Docker.
# The workflow uploads this script's progress and result.tsv, never fixture logs or secrets.
set -Eeuo pipefail
umask 077

fail() { printf 'listener-terminal-fence: %s\n' "$*" >&2; exit 1; }
note() { printf '%s\n' "$*"; }
[ "$#" -eq 0 ] || fail 'no fixture or transport overrides are accepted'
mode=${LISTENER_FENCE_HOSTED_MODE:-terminal}
case "$mode" in terminal|recipient-ack-red) ;; *) fail 'unknown checked-in selector';; esac
[ "${GITHUB_ACTIONS:-}" = true ] && [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] &&
  [ "${RUNNER_OS:-}" = Linux ] && [ "${RUNNER_ARCH:-}" = X64 ] ||
  fail 'use the existing workflow_dispatch proof on its disposable Linux x64 runner'
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
head=$(git -C "$root" rev-parse HEAD)
tree=$(git -C "$root" rev-parse 'HEAD^{tree}')
[ "$head" = "${GITHUB_SHA:-}" ] || fail 'checkout is not the dispatched commit'
[ -z "$(git -C "$root" status --porcelain --untracked-files=no)" ] || fail 'tracked source differs from the checked-out tree'
work=$(mktemp -d "${RUNNER_TEMP:?}/listener-terminal-fence.XXXXXXXX")
evidence=${LISTENER_TERMINAL_FENCE_EVIDENCE_DIR:?workflow did not assign an evidence directory}
mkdir -p -- "$evidence"
evidence=$(realpath -- "$evidence")
case "$evidence/" in "$work/"*) fail 'fixture state cannot be written to the evidence directory';; esac

# shellcheck source=scripts/e2e/lib/kind-sandbox.sh
source "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source=scripts/e2e/lib/nats-server.sh
source "$root/scripts/e2e/lib/nats-server.sh"
cleanup() {
  local rc=$?
  trap - EXIT
  if [ -n "$kind_cluster" ]; then
    kind_sandbox_teardown 0 "$work" >"$work/cleanup.log" 2>&1
    local clusters
    if ! clusters=$("$kind_bin" get clusters 2>>"$work/cleanup.log") ||
      [[ $'\n'$clusters$'\n' == *$'\n'"$kind_cluster"$'\n'* ]]; then
      printf 'listener-terminal-fence: could not confirm deletion of %s\n' "$kind_cluster" >&2
      rc=1
    fi
  fi
  rm -rf -- "$work"
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

unset KUBECONFIG DOCKER_HOST DOCKER_CONTEXT KIND_EXPERIMENTAL_PROVIDER
# Do not let inherited build flags, local modules or a caller's kubeconfig change the proof.
export KUBECONFIG="$work/no-default-kubeconfig" GOWORK=off GOENV=off GOFLAGS=-mod=readonly CGO_ENABLED=0
unset GOOS GOARCH GOTOOLCHAIN GOPRIVATE GONOPROXY GONOSUMDB GOINSECURE
export GOSUMDB=sum.golang.org DOCKER_CONFIG="$work/docker-config"
[ "${LEGION_E2E_RACE:-0}" = 0 ] || fail 'this proof requires race=false for its static fixture binaries'

code=$root/packages/envoy
kit=$root/scripts/e2e/listener-terminal-fence
for source_file in \
  packages/envoy/cmd/listener-fence/watch.go \
  packages/envoy/internal/cipher/store/migrations/0075_oauth_delivery_promise_identity.up.sql \
  packages/envoy/e2e/listenerfence/mounted_fence_test.go \
  packages/envoy/e2e/listenerfence/probe.go \
  packages/envoy/e2e/listenerfence/mounted_recipient_ack_retry_test.go \
  packages/envoy/e2e/listenerfence-fixture/main.go \
  packages/envoy/e2e/listenerfence-fixture/actors.go \
  packages/envoy/e2e/listenerfence-hub/main.go \
  packages/envoy/e2e/listenerfence-watchfault/main.go \
  packages/envoy/e2e/listenerfence-watchfault/watch_fault.go \
  packages/envoy/e2e/listenerfence-watchfault/watch.go \
  scripts/e2e/listener-terminal-fence/backends.sh \
  scripts/e2e/listener-terminal-fence/backend-config.py \
  scripts/e2e/listener-terminal-fence/backend-workloads.py \
  scripts/e2e/listener-terminal-fence/broker_fault_proxy.py \
  scripts/e2e/listener-terminal-fence/Dockerfile.proxy \
  scripts/e2e/listener-terminal-fence/prepare-case.sh \
  scripts/e2e/listener-terminal-fence/preflight.py \
  scripts/e2e/listener-terminal-fence/workloads.py \
  scripts/e2e/listener-terminal-fence/Dockerfile; do
  git -C "$root" cat-file -e "HEAD:$source_file" 2>/dev/null || fail "dispatched branch is missing $source_file"
done
cmp "$code/cmd/listener-fence/watch.go" "$code/e2e/listenerfence-watchfault/watch.go" >/dev/null ||
  fail 'fault-only watch copy does not match the checked-in real fencer'
[ "$(diff -u "$code/cmd/listener-fence/main.go" "$code/e2e/listenerfence-watchfault/main.go" |
  grep -E '^[+-][^+-]' || true)" = $'+\tkube.client.Transport = fixtureWatchFault(kube.client.Transport)' ] ||
  fail 'fault-only fencer must differ from the real fencer only at the injected watch transport'
branch_fork=github.com/sjawhar/nats-server/v2@v2.0.0-20261221025907-9e6ca93e0c1f
fork=$(go -C "$code" list -m -f '{{with .Replace}}{{.Path}}@{{.Version}}{{end}}' github.com/nats-io/nats-server/v2)
[ "$fork" = "$branch_fork" ] || fail 'expected the pinned NATS broker fork, not upstream NATS or another replacement'
grep -Fxq 'github.com/sjawhar/nats-server/v2 v2.0.0-20261221025907-9e6ca93e0c1f h1:CyymJmY1dH/TWuw6DlttwQeULgcvUHcWr+FR1n/ZfxU=' "$code/go.sum" ||
  fail 'pinned broker fork module content checksum is missing'
for setting in ENVOY_DELIVERY_BROKER_URL ENVOY_DELIVERY_BROKER_ACCOUNT_TOKEN_FILE; do
  git -C "$root" grep -q -F "$setting" HEAD -- packages/envoy/cmd/listener ':!**/*_test.go' || fail "edge production source has no $setting"
done

result=$evidence/result.tsv
printf 'commit\ttree\ttransport\tcase\tresult\n' >"$result"
status() { printf '%s\t%s\t%s\t%s\t%s\n' "$head" "$tree" "$1" "$2" "$3" >>"$result"; }
run_private() {
  local step=$1
  shift
  printf 'Starting %s\n' "$step"
  "$@" >"$work/$step.log" 2>&1
}

create_fence_kind() {
  local name=$1 row=$2
  kind_cluster=$name kind_context=kind-$name kind_kubeconfig=$row/kubeconfig kind_node=$name-control-plane
  # Kubeadm's default discovery uses the API server's external address for
  # JWKS. The two backends must read the real keys over the in-cluster DNS name.
  cat >"$row/kind-config.yaml" <<'YAML'
apiVersion: kind.x-k8s.io/v1alpha4
kind: Cluster
networking:
  apiServerAddress: "127.0.0.1"
kubeadmConfigPatchesJSON6902:
  - group: kubeadm.k8s.io
    version: v1beta4
    kind: ClusterConfiguration
    patch: |
      - op: add
        path: /apiServer/extraArgs/-
        value:
          name: service-account-jwks-uri
          value: https://kubernetes.default.svc.cluster.local/openid/v1/jwks
YAML
  "$kind_bin" create cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" \
    --config "$row/kind-config.yaml" --image "$kind_node_image" --wait 180s
  kind_k get node "$kind_node" -o name
}

mkdir -- "$work/bin"
for binary in cipherd dispatch listener listener-fence; do
  run_private "build-$binary" go -C "$code" build -o "$work/bin/$binary" "./cmd/$binary"
done
run_private build-watch-fault go -C "$code" build -o "$work/bin/listener-fence-fixture" ./e2e/listenerfence-watchfault
run_private build-hub-fixture go -C "$code" build -o "$work/bin/listenerfence-hub" ./e2e/listenerfence-hub
run_private build-services-fixture go -C "$code" build -o "$work/bin/listenerfence-fixture" ./e2e/listenerfence-fixture
run_private build-nats build_nats_server "$code" v2.15.4 "$work/bin/nats-server"
# The audited test package is checked in beside the Go module, not overlaid in this run.
run_private build-mounted go -C "$code" test -c -o "$work/bin/mounted" ./e2e/listenerfence
run_private install-kind kind_sandbox_install_kind "$work"
if ! go -C "$code" test -count=1 -timeout=2m -run '^TestTheFenceNeedsTheWatchedPublisherTransition$' -v ./cmd/listener-fence >"$work/wire-control.log" 2>&1; then
  if grep -Eq '^[[:blank:]]+watch_test.go:[0-9]+: podgc-phase-only produced stop receipt:' "$work/wire-control.log" &&
    grep -Eq '^[[:blank:]]+--- PASS: TestTheFenceNeedsTheWatchedPublisherTransition/graceful ' "$work/wire-control.log"; then
    status control wire matched-phase-only-fault
  else
    status control wire incomplete
  fi
  fail 'terminal watch HTTP control failed'
fi
if ! grep -q '^--- PASS: TestTheFenceNeedsTheWatchedPublisherTransition (' "$work/wire-control.log"; then
  fail 'terminal-watch positive and negative HTTP controls did not run'
fi
run_private fixture-image docker build --tag "listener-fence-fixture:$tree" --build-arg "BASE_IMAGE=$kind_busybox" \
  -f "$kit/Dockerfile" "$work/bin"
run_private proxy-image docker build --tag "listener-fence-proxy:$tree" -f "$kit/Dockerfile.proxy" "$kit"
fixture_postgres=ghcr.io:443/cybermonklabs/legion/ci@sha256:6f31c588b6e2967c443496f3f42d1dbdf62404963e0749e0bf52a12afc88b8c6
if ! docker image inspect "$fixture_postgres" >/dev/null 2>&1; then
  run_private postgres-image docker pull "$fixture_postgres"
fi
run_private postgres-tag docker tag "$fixture_postgres" "listener-fence-postgres:$tree"
(cd -- "$work/bin" && sha256sum cipherd dispatch listener listener-fence listener-fence-fixture listenerfence-hub listenerfence-fixture nats-server mounted) >"$evidence/binaries.sha256"
docker image inspect --format '{{.Id}}' "listener-fence-fixture:$tree" "listener-fence-proxy:$tree" >"$evidence/fixture-image-id.txt"
status control wire pass

failed=0
transports=(nats socket)
scenarios=(graceful restart force expired phase-only)
if [ "$mode" = recipient-ack-red ]; then
  transports=(socket)
  scenarios=(recipient-ack-red)
fi
for transport in "${transports[@]}"; do
  # Fresh workloads, database names and JetStream lifetime for every destructive row.
  for scenario in "${scenarios[@]}"; do
    set +e
    (
      set -e
      kind_cluster= kind_context= kind_kubeconfig= kind_node=
      row=$(mktemp -d "$work/row.XXXXXXXX")
      cluster=listener-fence-${row##*.}
      cluster=${cluster,,}
      case_log=$work/case-$transport-$scenario.log
      row_result=incomplete
      printf '%s\n' kind-create >"$row/proof-stage"
      cleanup_row() {
        local rc=$? clusters
        trap - EXIT
        if [ -n "$kind_cluster" ]; then
          kind_sandbox_teardown 0 "$row" >"$row/cleanup.log" 2>&1
          if ! clusters=$("$kind_bin" get clusters 2>>"$row/cleanup.log") ||
            [[ $'\n'$clusters$'\n' == *$'\n'"$kind_cluster"$'\n'* ]]; then
            rc=1
            row_result=cleanup-unconfirmed
          fi
        fi
        if [ "$rc" -ne 0 ]; then
          local stage=unknown
          if [ -r "$row/proof-stage" ]; then stage=$(<"$row/proof-stage"); fi
          case "$stage" in
            kind-create|kind-api|fixture-identity|namespace|load-fixture-images|render-hub|hub-ready|hub-provision|issuer-discovery|backends|backend-trust|backend-secrets|backend-config|backend-issuer-access|backend-pods|backend-readiness|backend-forwards|backend-health|backend-seed|backend-front-door|publisher-create|publisher-target-ready|publisher-survivor-ready|publisher-fencer-ready|publisher-forward|actors|front-door|preflight|mounted-test) ;;
            *) stage=unknown ;;
          esac
          printf 'Hosted fixture stopped: stage=%s exit=%s\n' "$stage" "$rc" >&2
          if [ -r "$row/proof-preparation-error" ]; then
            local origin
            origin=$(<"$row/proof-preparation-error")
            if [[ $origin =~ ^[1-9][0-9]*\ [1-9][0-9]*$ ]]; then
              printf 'Preparation line and exit: %s\n' "$origin" >&2
            fi
          fi
          if [[ "$stage" == backend-* || "$stage" == publisher-* ]] && [ -r "$case_log" ]; then
            if grep -Fq 'timed out waiting for the condition' "$case_log"; then
              printf 'Backend Kubernetes command: readiness timeout\n' >&2
            elif grep -Fq 'Error from server (Invalid)' "$case_log"; then
              printf 'Backend Kubernetes command: invalid object\n' >&2
            elif grep -Fq 'Error from server (Forbidden)' "$case_log"; then
              printf 'Backend Kubernetes command: forbidden\n' >&2
            elif grep -Fq 'Error from server (NotFound)' "$case_log"; then
              printf 'Backend Kubernetes command: not found\n' >&2
            fi
          fi
          if [ -r "$row/publisher-startup-reason" ]; then
            case "$(<"$row/publisher-startup-reason")" in
              nonloopback-auth) printf 'Publisher startup: inbound authentication requires loopback\n' >&2 ;;
              broker-admission) printf 'Publisher startup: broker admission failed\n' >&2 ;;
            esac
          fi
          if [ -s "$row/publisher-request-status" ]; then
            grep -E '^fixture publisher admission: (started|HTTP credential read failed|NATS credential read failed|request constructed|DNS (failed|succeeded)|connect (failed|succeeded)|TLS (started|failed|succeeded)|write (failed|succeeded)|request returned no response|HTTP response [1-5][0-9]{2})$' \
              "$row/publisher-request-status" >&2 || true
          fi
          if [ -s "$row/publisher-proxy-status" ]; then
            grep -E '^fixture (proxy connection: (accept started|TLS failed|TLS accepted)|admission (open: http=(present|missing) nats=(present|missing)|response: [1-5][0-9]{2} (accepted|DELIVERY_PUBLISHER_REFUSED|PUBLISHER_POD_UNAVAILABLE|DATABASE_UNAVAILABLE|DELIVERY_ADMISSION_CLOSED|INVALID_REQUEST|INVALID_TOKEN|UNAUTHORIZED|FORBIDDEN|IDENTITY_UNAVAILABLE|UNAUTHENTICATED|AUTH_REQUIRED|upstream-transport|other)))$' \
              "$row/publisher-proxy-status" >&2 || true
          fi
          if [ -s "$row/backend-status.tsv" ]; then
            while IFS=$'\t' read -r container state detail; do
              case "$container" in postgres|cipherd|dispatch|tls-broker|tls-dispatch|proxy) ;; *) continue ;; esac
              case "$state" in ready|unready|waiting|terminated|missing) ;; *) continue ;; esac
              case "$detail" in -|ImagePullBackOff|ErrImagePull|ErrImageNeverPull|CreateContainerConfigError|CreateContainerError|CrashLoopBackOff|ContainerCreating|PodInitializing|Error|Completed|OOMKilled|other) ;; *) continue ;; esac
              printf 'Backend container: %s %s %s\n' "$container" "$state" "$detail" >&2
            done <"$row/backend-status.tsv"
          fi
          if [ "$stage" = kind-create ]; then
            local kind_log=$work/kind-$transport-$scenario.log
            if grep -Fq 'Waiting ≤' "$kind_log"; then
              printf 'Kind reached control-plane readiness wait\n' >&2
            elif grep -Fq 'Starting control-plane' "$kind_log"; then
              printf 'Kind reached control-plane startup\n' >&2
            elif grep -Fq 'Preparing nodes' "$kind_log"; then
              printf 'Kind reached node preparation\n' >&2
            fi
          fi
          status "$transport" "$scenario" "$row_result"
        fi
        exit "$rc"
      }
      trap cleanup_row EXIT
      run_private "kind-$transport-$scenario" create_fence_kind "$cluster" "$row"
      printf '%s\n' kind-api >"$row/proof-stage"
      api=$(kind_k config view --minify -o 'jsonpath={.clusters[0].cluster.server}')
      [[ $api =~ ^https://127\.0\.0\.1:[0-9]+$ ]] || fail 'kind API is not loopback HTTPS'
      # This case process owns its forwards and keeps them alive through setup, preflight and the
      # mounted binary. It must fail on preparation error; it never exits zero with a skipped test.
      if ! timeout --kill-after=15s 420s bash "$kit/prepare-case.sh" \
        "$root" "$work/bin" "$kind_bin" "$kind_cluster" "$kind_kubeconfig" "$kind_context" "$row" "$tree" "$transport" "$scenario" >"$case_log" 2>&1; then
        if [ "$scenario" = recipient-ack-red ] &&
          grep -Eq '^[[:blank:]]+mounted_recipient_ack_retry_test.go:[0-9]+: MOUNTED_SOCKET_ACCEPTED_WITHOUT_RECIPIENT_ACK_DISCARDED registration=[^ ]+ lifetime=[^ ]+ sequence=[1-9][0-9]* event=[^ ]+ delivery=2 attempt=[^ ]+$' "$case_log" &&
          grep -q '^--- FAIL: TestMountedSocketRetriesAfterMissingRecipientReceipt (' "$case_log" &&
          grep -q 'INDEPENDENT_PUBLIC_WIRE_RECEIPT_AFTER_EXACT_REDELIVERY' "$case_log"; then
          row_result=matched-recipient-ack-red
        fi
        if grep -Eq '^[[:blank:]]+mounted_fence_test.go:[0-9]+: listener-fence matched control: second write of the original lost-settlement event$' "$case_log"; then
          row_result=matched-duplicate-write-fault
        fi
        fail "$transport/$scenario failed: $row_result"
      fi
      if [ "$scenario" = recipient-ack-red ]; then
        grep -q '^--- PASS: TestMountedSocketRetriesAfterMissingRecipientReceipt (' "$case_log" || fail 'recipient-ack test did not report a result'
        row_result=recipient-retry-present
        fail 'expected red, but the original registered frame was retried and acknowledged'
      fi
      grep -q '^--- PASS: TestTheVisibilitySwitchWaitsForAFencedPublisher (' "$case_log" || fail 'mounted transport test did not report PASS'
    )
    row_status=$?
    set -e
    if [ "$row_status" -eq 0 ]; then
      status "$transport" "$scenario" pass
      note "PASS $transport/$scenario"
    else
      failed=1
    fi
  done
done
[ "$failed" -eq 0 ] || fail 'one or more mounted rows failed or did not reach the instrumented case'
note 'Result covers the terminal fence and exact-source retry on two fixture transports only.'
