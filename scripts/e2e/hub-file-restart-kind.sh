#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${HUB_FILE_RESTART_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then
  echo "FAIL setup: HUB_FILE_RESTART_EVIDENCE_DIR is unset; set it to the directory the transcript goes to" >&2
  exit 1
fi
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

nats_image=${HUB_FILE_RESTART_NATS_IMAGE:-docker.io/library/nats@sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523}
nats_layout=${HUB_FILE_RESTART_NATS_LAYOUT:-}
reloader_image=docker.io/natsio/nats-server-config-reloader@sha256:d758a82a9c20337e46c2f7356a413faa52cf4d6b02497c3ad81f72f1ba106464
exporter_image=docker.io/natsio/prometheus-nats-exporter@sha256:c623b608e148e31e1c1c878673a197f1828e58ce90de4f01d22f1baa84c8fee9

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-hub-file.$$.XXXXXXXX")
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
fetch_pinned() {
  # shellcheck disable=SC2016 # The nested shell expands $0, $1 and $2.
  bash -euo pipefail -c '. "$0" && ci_tools_fetch "$1" "$2"' "$root/.github/scripts/ci-tools.sh" "$1" "$2"
}

load_nats_layout() {
  local digest node nodes
  digest=$(jq -er '.manifests[0].digest' "$nats_layout/index.json") || fail "$nats_layout/index.json names no manifest"
  nats_image=example.invalid/nats-hub@$digest
  tar -C "$nats_layout" --dereference -cf "$work/nats.tar" .
  nodes=$("$kind_bin" get nodes --name "$kind_cluster") || fail "kind could not list the nodes of $kind_cluster"
  [ -n "$nodes" ] || fail "kind lists no node of $kind_cluster"
  for node in $nodes; do
    docker exec -i "$node" ctr -n k8s.io images import --base-name "${nats_image%@*}" --digests - <"$work/nats.tar" >/dev/null ||
      fail "$node could not import the image of $nats_layout"
    kind_sandbox_await_image "$node" "$nats_image" || fail "$node does not resolve $nats_image after 30 tries"
  done
}

cleanup() {
  local status=$?
  trap '' INT TERM
  if [ -n "$kind_cluster" ] && [ "$(run_status "$status")" -ne 0 ]; then
    for namespace in envoy envoy-flat; do
      kind_k_within 120 -n "$namespace" get pods,statefulsets,configmaps,persistentvolumeclaims,events -o wide
      kind_k_within 120 -n "$namespace" describe pods
      kind_k_within 120 -n "$namespace" logs --all-containers --prefix --tail=200 -l app.kubernetes.io/component=nats
    done >"$evidence/hub-at-failure.txt" 2>&1 || true
  fi
  if ! kind_sandbox_teardown "$(run_status "$status")" "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  chmod -R u+w "$work" 2>/dev/null || true
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "hub file restart kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "hub file restart kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
if [ -n "${HUB_FILE_RESTART_NATS_IMAGE:-}" ] && [ -n "$nats_layout" ]; then
  fail "HUB_FILE_RESTART_NATS_IMAGE and HUB_FILE_RESTART_NATS_LAYOUT each name the image of nats-server; set one of them"
fi
[ "$(uname -m)" = x86_64 ] || fail "the pinned kind and Pulumi are amd64 (x86_64) builds; this host is $(uname -m)"
for tool in docker kubectl go curl tar sha256sum ${nats_layout:+jq}; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
kind_sandbox_install_kind "$work"
mkdir "$work/pulumi" "$work/plugin"
fetch_pinned pulumi-cli "$work/pulumi.tar.gz"
tar -xzf "$work/pulumi.tar.gz" -C "$work/pulumi" --strip-components=1
fetch_pinned pulumi-kubernetes "$work/plugin.tar.gz"
tar -xzf "$work/plugin.tar.gz" -C "$work/plugin"
export PATH="$work/pulumi:$PATH"
note "kind $("$kind_bin" version), pulumi $(pulumi version), kubectl $(kubectl version --client -o yaml | sed -n 's/^ *gitVersion: //p')"
(cd "$root/packages/envoy/infra" && GOWORK=off CGO_ENABLED=0 go test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags gcpautomation,hubkind -o "$work/hub.test" ./gcp)
pass

begin cluster
kind_cluster=legion-hub-file-$$
kind_context=kind-$kind_cluster
kind_kubeconfig=$work/kubeconfig
kind_node=$kind_cluster-control-plane
cat >"$work/kind-config.yaml" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
    labels: {topology.kubernetes.io/zone: example-a}
  - role: worker
    labels: {topology.kubernetes.io/zone: example-b}
  - role: worker
    labels: {topology.kubernetes.io/zone: example-c}
EOF
"$kind_bin" create cluster --name "$kind_cluster" --kubeconfig "$kind_kubeconfig" --wait 180s --image "$kind_node_image" --config "$work/kind-config.yaml"
kind_k create namespace envoy
kind_k apply -f - <<'EOF'
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: podmonitorings.monitoring.googleapis.com
spec:
  group: monitoring.googleapis.com
  names: {kind: PodMonitoring, listKind: PodMonitoringList, plural: podmonitorings, singular: podmonitoring}
  scope: Namespaced
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema: {type: object, x-kubernetes-preserve-unknown-fields: true}
EOF
kind_k wait --for=condition=Established crd/podmonitorings.monitoring.googleapis.com --timeout=60s
if [ -n "$nats_layout" ]; then load_nats_layout; fi
note "nats-server's image $nats_image"
note "API server $(kind_k version -o yaml | sed -n '/serverVersion/,$s/^ *gitVersion: //p')"
pass

begin hub
plugin=$(find "$work/plugin" -name pulumi-resource-kubernetes -type f)
[ -n "$plugin" ] || fail "the plugin's archive holds no pulumi-resource-kubernetes"
(
  cd "$root/packages/envoy/infra/gcp"
  ENVOY_INFRA_KUBERNETES_PLUGIN=$plugin HUB_KIND_KUBECONFIG=$kind_kubeconfig HUB_KIND_NATS_IMAGE=$nats_image \
    HUB_KIND_RELOADER_IMAGE=$reloader_image HUB_KIND_EXPORTER_IMAGE=$exporter_image \
    "$work/hub.test" -test.run '^TestHubFileOnKubernetes$' -test.v -test.timeout 60m
)
pass

run_end
