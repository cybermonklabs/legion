#!/usr/bin/env bash
# The real exchanges require a cluster issuer and a bound token from each launched pod.
# Run on amd64 with Docker, Go, Git, kubectl, curl, jq, Bun, openssl, zstd and the head worker image.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
scope=false
case "${1:-}" in
  '') ;;
  --scope) scope=true; shift ;;
  *) echo 'usage: issue-create-production-kind.sh [--scope]' >&2; exit 2 ;;
esac
[ "$#" -eq 0 ] || exit 2
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq bun openssl zstd tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
# The negative control's Dispatch: the parent of the commit that added DISPATCH_ISSUE_CREATE_SCOPE
# (git log -S DISPATCH_ISSUE_CREATE_SCOPE -- packages/envoy/cmd/dispatch), the last build before the
# setting, whose broker-token reads, proof origins and routes this daemon calls are those the
# candidate's are.
control_commit=54ed7d627a989ab343bead5a5b2dc527861b2267
project=ICPROBE
person=kind-proof-operator@example.com
control_namespace=legion-control
controller_pod=legion-$(tr '[:upper:]' '[:lower:]' <<<"$project" | tr -cd 'a-z0-9')-controller
kind_broker_pod_namespaces="legion $control_namespace"
if [ "$scope" = true ]; then kind_broker_pod_namespaces+=" legion-other"; fi
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/issue-create-production.XXXXXXXX")
evidence=${ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR:-$(mktemp -d "$base/issue-create-production-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage" "$work/bin"
pg="issue-create-production-pg-$$"
cleanup() {
  local status=$?
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    for ns in $kind_broker_pod_namespaces; do
      kind_k -n "$ns" logs --all-containers --prefix --tail=-1 -l legion.dev/project \
        >"$evidence/pod-logs-$ns.txt" 2>&1 || echo "could not read all pod logs of $ns" >&2
    done
  fi
  kind_broker_logs "$evidence/broker.log"
  kind_sandbox_teardown "$status" "$evidence" || status=1
  if docker inspect "$pg" >/dev/null 2>&1; then
    docker rm -f -v "$pg" >/dev/null || status=1
  fi
  # The kind volume and Go module cache contain root-owned or read-only entries.
  if docker run --rm --network none --cpus 1 --memory 256m --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" &&
      chmod -R u+rwX "$work" && rm -rf "$work"; then
    :
  else
    echo "could not remove the run's work directory $work" >&2
    status=1
  fi
  exit "$status"
}
trap cleanup EXIT

# Static binaries run in the worker image's broker pod and driver container.
# The candidate Dispatch builds from this checkout; the production control builds from the archive.
# Both use -tags testhooks for DISPATCH_IDENTITY_HEADER_TRUSTED, which lets the driver's
# person calls prepare and inspect issues without an agent credential.
CGO_ENABLED=0 go -C "$root/packages/envoy" build -buildvcs=false -trimpath -ldflags='-s -w' -o "$work/bin/cipherd" ./cmd/cipherd ||
  fail 'the broker did not build'
CGO_ENABLED=0 go -C "$root/packages/envoy" build -buildvcs=false -tags testhooks -o "$work/bin/dispatch-candidate" ./cmd/dispatch ||
  fail "this checkout's Dispatch did not build"
scope_control='' scope_bundle=''
test=TestIssueCreateProductionKind
if [ "$scope" = true ]; then
  test=TestIssueCreateScopeKind
  scope_bundle=$work/bin/scope.js
  bun build "$root/scripts/e2e/lib/issue-create-scope-pod.ts" --target=bun --minify --outfile="$scope_bundle"
  fixture="$root/scripts/e2e/controls/composed-workflows/apply-caller-create-scope.patch"
  if [ -f "$fixture" ]; then
    mkdir "$work/control"
    (set -o pipefail; git -C "$root" archive HEAD | tar -x -C "$work/control")
    patch --batch --forward --fuzz=0 -p1 -d "$work/control" <"$fixture" || fail 'view control patch did not apply'
    scope_control=$work/bin/dispatch-inline-control
    CGO_ENABLED=0 go -C "$work/control/packages/envoy" build -buildvcs=false -tags testhooks -o "$scope_control" ./cmd/dispatch ||
      fail 'view control did not build; no behavioral result'
  fi
else
  fetch_base_commit "$root" "$control_commit" || fail "cannot fetch the control's commit $control_commit"
  mkdir "$work/control"
  (set -o pipefail; git -C "$root" archive "$control_commit" | tar -x -C "$work/control") ||
    fail "cannot archive the control's commit $control_commit"
  CGO_ENABLED=0 go -C "$work/control/packages/envoy" build -buildvcs=false -tags testhooks -o "$work/bin/dispatch-control" ./cmd/dispatch ||
    fail "the control's Dispatch did not build"
  ! grep -rq DISPATCH_ISSUE_CREATE_SCOPE "$work/control/packages/envoy/cmd/dispatch" "$work/control/packages/envoy/internal/dispatch" ||
    fail "the control's tree at $control_commit already reads DISPATCH_ISSUE_CREATE_SCOPE"
  grep -q DISPATCH_ISSUE_CREATE_SCOPE "$root/packages/envoy/cmd/dispatch/boot_config_features.go" ||
    fail "this checkout's Dispatch reads no DISPATCH_ISSUE_CREATE_SCOPE"
  note "built the broker and Dispatch from this checkout, and the control's Dispatch from $control_commit, which reads no DISPATCH_ISSUE_CREATE_SCOPE"
fi

kind_sandbox_install_kind "$work"
kind_sandbox_create "issue-create-production-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"

# The run's PostgreSQL, on the kind network so the broker's pod reaches it: the daemon's store, each
# arm's Dispatch and the broker's own database. Its password is the run's own and reaches each
# reader through a file only this user reads.
(
  umask 077
  printf 'POSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)" >"$work/pg.env"
)
pg_password=$(sed -n 's/^POSTGRES_PASSWORD=//p' "$work/pg.env")
docker run -d --init --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql --env-file "$work/pg.env" \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -U postgres >/dev/null
docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'create database broker' >/dev/null ||
  fail "could not create the broker's database"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }

accounts='' pods=''
for ns in $kind_broker_pod_namespaces; do
  account_project=$project
  account_controller=$controller_pod
  if [ "$ns" = legion-other ]; then
    account_project=ICOTHER
    account_controller=legion-icother-controller
  fi
  accounts="$accounts system:serviceaccount:$ns:legion-worker=$account_project=$person"
  pods="${pods:+$pods }system:serviceaccount:$ns:legion-worker=$account_controller"
done
other_daemon_token=''
if [ "$scope" = true ]; then
  accounts+=" system:serviceaccount:legion-other:legion-daemon-other=ICOTHER=$person=legion-daemon:ICOTHER"
  other_daemon_token=$work/other-daemon-exchange
fi
(
  umask 077
  {
    printf 'BROKER_DATABASE_URL=postgres://postgres:%s@%s:5432/broker?sslmode=disable\n' "$pg_password" "$host"
    printf 'BROKER_EXCHANGE_ACCOUNTS=%s=%s=%s=legion-daemon:%s%s\n' "$kind_broker_registrar" "$project" "$person" "$project" "$accounts"
    printf 'BROKER_EXCHANGE_ISSUE_CREATE_PODS=%s\n' "$pods"
  } >"$work/broker-settings.env"
)
kind_broker_start_cipherd "$root" "$work" "$image" "$work/bin/cipherd" "$work/broker-settings.env"
if [ "$scope" = true ]; then
  kind_k -n legion-other create serviceaccount legion-daemon-other
  kind_k -n legion-other run daemon-identity --image "$image" --restart=Never \
    --overrides='{"spec":{"serviceAccountName":"legion-daemon-other"}}' --command -- sleep infinity
  other_uid=$(kind_k -n legion-other get pod daemon-identity -o jsonpath='{.metadata.uid}')
  (
    umask 077
    kind_k -n legion-other create token legion-daemon-other --audience "$kind_broker_exchange_audience" --duration 1h \
      --bound-object-kind Pod --bound-object-name daemon-identity --bound-object-uid "$other_uid" >"$other_daemon_token"
  )
fi
note "broker controller grants: $pods"
(
  umask 077
  printf 'LEGION_TEST_PG_DSN=postgres://postgres:%s@127.0.0.1:5432/postgres?sslmode=disable\n' "$pg_password" >"$work/driver.env"
)
kubectl_bin=$(command -v kubectl)
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 8g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" --env-file "$work/driver.env" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp -e LIVE_RIG_TEST_TIMEOUT=150m \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE="$kind_broker_exchange_token_file" -e LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE="$kind_broker_dispatch_token_file" \
  -e LEGION_E2E_ISSUE_CREATE_PROJECT="$project" -e LEGION_E2E_ISSUE_CREATE_PERSON="$person" \
  -e LEGION_E2E_ISSUE_CREATE_CONTROLLER_POD="$controller_pod" -e LEGION_E2E_ISSUE_CREATE_CONTROL_NAMESPACE="$control_namespace" \
  -e LEGION_E2E_ISSUE_CREATE_CONTROL_DISPATCH="$work/bin/dispatch-control" -e LEGION_E2E_ISSUE_CREATE_CANDIDATE_DISPATCH="$work/bin/dispatch-candidate" \
  -e LEGION_E2E_SCOPE_OTHER_DAEMON_TOKEN_FILE="$other_daemon_token" -e LEGION_E2E_ISSUE_CREATE_SCOPE_BUNDLE="$scope_bundle" \
  -e LEGION_E2E_ISSUE_CREATE_SCOPE_CONTROL="$scope_control" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c \
  'set -euo pipefail; root=$1; test=$2; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "issue-create production" issue-create-production "^$test\$" "$ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR" pass standin' \
  issue-create-production "$root" "$test"
proof=$evidence/proof.log
if [ "$scope" = false ]; then
  grep -q '^ISSUE-CREATE control architect-create-refused FAIL: ' "$proof" || fail "the control did not fail architect-create-refused; see $proof"
  grep -q '^ISSUE-CREATE control closed .* with --status done (done): ' "$proof" || fail "the control did not close its probe issue; see $proof"
  for check in architect-create-refused architect-list-holds-no-probe controller-issue-created controller-issue-actor architect-whoami controller-whoami; do
    grep -q "^ISSUE-CREATE candidate $check PASS: " "$proof" || fail "the candidate did not pass $check; see $proof"
  done
  grep -qx 'CHECK v-issue-create-production candidate: PASS' "$proof" || fail "the candidate's check did not pass; see $proof"
fi
# The proof went through the real broker: the daemon registered roles' sessions there.
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
