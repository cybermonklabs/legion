#!/usr/bin/env bash
# Run a single checked-out hosted proof cell. The caller creates and deletes the kind cluster.
set -Eeuo pipefail
umask 077
[ "$#" -eq 10 ] || exit 2
root=$1 bins=$2 kind=$3 cluster=$4 config=$5 context=$6 row=$7 tree=$8 transport=$9 scenario=${10}
kit=$root/scripts/e2e/listener-terminal-fence
ns=fence-proof-${cluster#listener-fence-}
stage() { printf '%s\n' "$1" >"$row/proof-stage"; }
trap 'printf "%s %s\n" "$LINENO" "$?" >"$row/proof-preparation-error"' ERR
stage fixture-identity
fail() { printf 'fixture: %s\n' "$*" >&2; exit 1; }
[ "${GITHUB_ACTIONS:-}" = true ] && [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] || fail 'not the isolated workflow runner'
[[ $row == "${RUNNER_TEMP:?}"/listener-terminal-fence.*/row.* && $config == "$row/kubeconfig" && $context == "kind-$cluster" && $cluster == listener-fence-* ]] ||
  fail 'refuse a kubeconfig or directory outside the current isolated row'
case $transport in nats|socket) ;; *) fail 'unknown transport';; esac
case $scenario in graceful|restart|force|expired|phase-only) ;; recipient-ack-red) [ "$transport" = socket ] || fail 'recipient acknowledgement red needs socket';; *) fail 'unknown case';; esac
k() { kubectl --kubeconfig "$config" --context "$context" "$@"; }
kf() { k --namespace "$ns" "$@"; }
api=$(k config view --minify -o 'jsonpath={.clusters[0].cluster.server}')
[[ $api =~ ^https://127\.0\.0\.1:[0-9]+$ ]] || fail 'refuse a non-loopback API'
[ "$("$kind" get kubeconfig --name "$cluster")" = "$(cat "$config")" ] || fail 'kubeconfig is not the one kind created for this row'

# These checked-in functions start the real authenticated backends and provision actor credentials.
# They must use k/kf and forward below and keep state in row. Never source a runner-supplied file.
[ -r "$kit/backends.sh" ] || fail 'checked-in broker, Dispatch and actor provisioning is missing'
# shellcheck source=/dev/null
source "$kit/backends.sh"

pids=()
cleanup() {
  local rc=$? pid
  trap - EXIT
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy

forward() {
  local name=$1 host_port=$2 pod_port=$3 pid log i
  [[ $name == */* ]] || name=service/$name
  log=$row/forward-${name##*/}-$host_port.log
  kubectl --kubeconfig "$config" --context "$context" --namespace "$ns" \
    port-forward --address 127.0.0.1 "$name" "$host_port:$pod_port" >"$log" 2>&1 &
  pid=$!
  pids+=("$pid")
  for ((i=0; i<100; i++)); do
    kill -0 "$pid" 2>/dev/null || fail "$name port-forward exited"
    if grep -Fq "Forwarding from 127.0.0.1:$host_port -> " "$log"; then return; fi
    sleep .1
  done
  fail "$name port-forward did not bind loopback"
}

# No inherited database locator or credentials. Both owners read the same fresh local
# server, in separate freshly created databases; the CI Postgres sidecar is not their database.
unset PGHOST PGPORT PGDATABASE PGUSER PGPASSWORD PGPASSFILE PGSERVICE PGSERVICEFILE PGOPTIONS DATABASE_URL LEGION_TEST_PG_DSN LEGION_E2E_PG_DSN
pg() { PGPASSWORD=$(<"$row/pg-password") psql -X -Atq -v ON_ERROR_STOP=1 -w -h 127.0.0.1 -p 15432 -U postgres "$@"; }

stage namespace
python3 "$kit/workloads.py" identity "$ns" "$tree" "$transport" | k create -f - >/dev/null
k config view --minify --raw --flatten -o jsonpath='{.clusters[0].cluster.certificate-authority-data}' | base64 -d >"$row/kube-ca.pem"
openssl x509 -in "$row/kube-ca.pem" -noout
stage load-fixture-images
"$kind" load docker-image "listener-fence-fixture:$tree" --name "$cluster"
"$kind" load docker-image "listener-fence-proxy:$tree" --name "$cluster"
"$kind" load docker-image "listener-fence-postgres:$tree" --name "$cluster"
stage render-hub
"$bins/listenerfence-hub" render "$row/nats"
openssl rand -hex 32 >"$row/pg-password"
kf create configmap fence-proof-nats --from-file="$row/nats/nats.conf" >/dev/null
python3 "$kit/workloads.py" data "$ns" "$tree" "$transport" | k create -f - >/dev/null
stage hub-ready
kf wait --for=condition=Ready pod/fence-proof-hub --timeout=120s
forward fence-proof-hub 14222 4222
stage hub-provision
"$bins/listenerfence-hub" provision nats://127.0.0.1:14222 "$row/nats/observer.seed"

# Provision the checked-in TLS frontends, real binaries and credential authorities before publishers start.
stage issuer-discovery
k get --raw /.well-known/openid-configuration >"$row/discovery.json"
python3 "$kit/backend-config.py" "$ns" "$transport" "$row/discovery.json" >"$row/backend-env.json"
# The backend publishes no discovery substitute: both validators need the real service-account
# issuer under the fixture trust bundle. The renderer matches Dispatch accounts by issuer name.
stage backends
start_fence_backends
stage publisher-create
python3 "$kit/workloads.py" publishers "$ns" "$tree" "$transport" | k create -f - >/dev/null
for role in target survivor; do
  stage "publisher-$role-ready"
  if ! kf rollout status --timeout=120s "deploy/fence-proof-$role"; then
    if kf logs -l "app=fence-proof-$role" -c listener >"$row/publisher-startup.log" 2>/dev/null; then
      if grep -Fq 'is not loopback' "$row/publisher-startup.log"; then
        printf '%s\n' 'nonloopback-auth' >"$row/publisher-startup-reason"
      elif grep -Fq 'the broker did not admit this listener' "$row/publisher-startup.log"; then
        printf '%s\n' 'broker-admission' >"$row/publisher-startup-reason"
      fi
      grep -Eo 'fixture publisher admission: (started|HTTP credential read failed|NATS credential read failed|request constructed|DNS (failed|succeeded)|connect (failed|succeeded)|TLS (started|failed|succeeded)|write (failed|succeeded)|request returned no response|HTTP response [1-5][0-9]{2})$' \
        "$row/publisher-startup.log" >"$row/publisher-request-status" || true
    fi
    if [ "$role" = target ]; then
      # Retain only the proxy's fixed operation and result lines.
      kf logs fence-proof-proxy -c proxy 2>/dev/null |
        grep -E '^fixture (proxy connection: (accept started|TLS failed|TLS accepted)|admission (open: http=(present|missing) nats=(present|missing)|response: [1-5][0-9]{2} (accepted|DELIVERY_PUBLISHER_REFUSED|PUBLISHER_POD_UNAVAILABLE|DATABASE_UNAVAILABLE|DELIVERY_ADMISSION_CLOSED|INVALID_REQUEST|INVALID_TOKEN|UNAUTHORIZED|FORBIDDEN|IDENTITY_UNAVAILABLE|UNAUTHENTICATED|AUTH_REQUIRED|upstream-transport|other)))$' \
        >"$row/publisher-proxy-status" || true
    fi
    fail 'publisher Deployment did not become ready'
  fi
done
stage publisher-fencer-ready
kf wait --for=condition=Ready --timeout=60s pod/fence-proof-fencer
stage publisher-forward
forward fence-proof-target 18081 8080
forward fence-proof-survivor 18082 8080
for port in 18081 18082; do
  curl --max-time 3 --retry 25 --retry-delay 1 --retry-connrefused --fail --silent \
    "http://127.0.0.1:$port/healthz" | jq -e '.status == "healthy"' >/dev/null
done

# Real token flow, prep inputs and authenticated refusal controls are all required. No op populates
# a delivery registration or sends a frame in place of the real HTTP/listener endpoints.
stage actors
create_fence_case_config
stage front-door
check_fence_dispatch_front
[ -s "$row/fixture.json" ] || fail 'actor provisioning did not create the fixture config'
jq -e --arg kube "$config" --arg ctx "$context" --arg ns "$ns" --arg wire "$transport" --arg row "$scenario" '
  .Kubeconfig == $kube and .Context == $ctx and .Namespace == $ns and .Transport == $wire and
  .Case == (if $row == "restart" or $row == "recipient-ack-red" then "graceful" else $row end) and .RestartBeforeFence == ($row == "restart") and
  .FencerPod == "fence-proof-fencer" and .FencerContainer == "fencer" and .FencerToken == "/fixture-auth/broker" and
  .Target.Listener == "http://127.0.0.1:18081" and .Survivor.Listener == "http://127.0.0.1:18082" and
  .Target.Hub == "nats://127.0.0.1:14222" and .Survivor.Hub == .Target.Hub
' "$row/fixture.json" >/dev/null

stage preflight
fencer_uid=$(kf get pod fence-proof-fencer -o jsonpath='{.metadata.uid}')
kf exec fence-proof-fencer -c fencer -- cat /var/run/secrets/kubernetes.io/serviceaccount/token >"$row/fencer-api.token"
python3 "$kit/preflight.py" "$row/fixture.json" "$row/fixture-ca.pem" "$api" "$row/kube-ca.pem" \
  "$row/fencer-api.token" "$fencer_uid" "$row/wrong-dispatch-audience.token"
test_name=TestTheVisibilitySwitchWaitsForAFencedPublisher
if [ "$scenario" = recipient-ack-red ]; then test_name=TestMountedSocketRetriesAfterMissingRecipientReceipt; fi
stage mounted-test
SSL_CERT_FILE="$row/fixture-ca.pem" LISTENER_FENCE_FIXTURE="$row/fixture.json" \
  "$bins/mounted" -test.count=1 -test.timeout=5m -test.v -test.run "^$test_name$"
