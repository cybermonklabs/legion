#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
load_image_archive() {
  local repo=${image%@*} digest=${image##*@} loaded
  loaded=$(docker load -i "$1" | awk '$1 == "Loaded" && $3 == "ID:" {print $4}')
  [ "$loaded" = "$digest" ] || fail "the archive $1 holds image ${loaded:-with no ID}, not $image"
  docker tag "$digest" "$repo:local-${digest#sha256:}"
  docker image inspect "$image" >/dev/null || fail "Docker does not resolve $image after the load"
  docker exec -i "$kind_node" ctr -n k8s.io images import --digests --base-name "$repo" - <"$1" >/dev/null
  docker exec "$kind_node" crictl inspecti "$image" >/dev/null || fail "the node does not resolve $image after the import"
  note "Docker and the node's containerd hold $image from $1"
}
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: project-release-kind.sh' >&2
  exit 2
fi
image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$(git -C "$root" rev-parse HEAD)")}
[[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
archive=${LEGION_E2E_IMAGE_ARCHIVE:-}
[ -z "$archive" ] || [ -f "$archive" ] || { echo "LEGION_E2E_IMAGE_ARCHIVE names no file: $archive" >&2; exit 2; }
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/project-release.XXXXXXXX")
evidence=${PROJECT_RELEASE_EVIDENCE_DIR:-$(mktemp -d "$base/project-release-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage"
pg="project-release-pg-$$"
cleanup() {
  local status=$?
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    kind_k -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project \
      >"$evidence/pod-logs.txt" 2>&1 || echo "could not read all pod logs" >&2
  fi
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$status" "$evidence" || status=1
  if docker inspect "$pg" >/dev/null 2>&1; then
    docker rm -f "$pg" >/dev/null || status=1
  fi
  if docker run --rm --network none --user 0:0 -v "$work:$work" "$kind_busybox" \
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
kind_sandbox_install_kind "$work"
kind_sandbox_create "project-release-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [ -n "$archive" ]; then
  load_image_archive "$archive"
else
  kind_sandbox_load_image "$image"
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
kind_broker_start "$root" "$work" "$image"
docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind -e POSTGRES_PASSWORD=pw \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 90s"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }
kubectl_bin=$(command -v kubectl)
note "the worker image $image; the proof's evidence goes to $evidence"
# The driver container builds the pinned Envoy listener and renders the rig's grants, each at its pinned
# revision, then runs the check's exact go test command.
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 12g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" \
  -e HOME="$work" -e TMPDIR="$work/tmp" -e LEGION_OMP_PATH=/opt/omp/bin/omp \
  -e LEGION_TEST_PG_DSN='postgres://postgres:pw@127.0.0.1:5432/postgres?sslmode=disable' \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" -e LEGION_E2E_RIG_MODEL=standin \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$image" -c '
set -euo pipefail
root=$1
. "$root/scripts/e2e/lib/live-rig.sh"
# live-rig.sh sets evidence to empty, so the driver takes its argument after it.
evidence=$2
work=$(mktemp -d "$TMPDIR/project-release-driver.XXXXXXXX")
export LEGION_E2E_RUN=$work
require_nats_server
live_rig_pinned_listener "$work" "$evidence/listener-build.log" >/dev/null ||
  fail "the pinned Envoy listener did not build; see $evidence/listener-build.log"
grants_revision=$(live_rig_pin PinnedGrantsRevision)
live_rig_fetch "$work/pinned" "$root" "$grants_revision" "$work/grants-src" >/dev/null
cp "$root/scripts/e2e/lib/live-rig-grants.go.txt" "$work/grants-src/packages/envoy/infra/live-rig-grants.go"
# shellcheck disable=SC2046 # nats_server_stamp prints separate go flags
(cd "$work/grants-src/packages/envoy/infra" && env -u GOWORK go run $(nats_server_stamp ..) ./live-rig-grants.go "$rig_machine") >"$work/grants.raw.json"
python3 -I -c "import json,sys; g=json.load(open(sys.argv[1])); g[\"revision\"]=sys.argv[2]; json.dump(g, open(sys.argv[3], \"w\"), indent=2)" \
  "$work/grants.raw.json" "$grants_revision" "$evidence/grants.json"
set +e
LEGION_E2E_NATS_BIN="$nats_bin" LEGION_E2E_RIG_GRANTS="$evidence/grants.json" LEGION_E2E_ENVOY_LISTENER="$work/envoy-listener" \
  go test -C packages/daemon -tags=e2e -count=1 -parallel=1 -timeout=12m -v \
  -run "^TestInstalledProjectReleaseAuthority\$/^(waiting|between-turn|eligible|r36)\$" ./internal/daemon 2>&1 | tee "$evidence/proof.log"
status=${PIPESTATUS[0]}
set -e
for name in waiting between-turn eligible r36; do
  grep -q -- "^    --- PASS: TestInstalledProjectReleaseAuthority/$name " "$evidence/proof.log" ||
    { echo "the proof printed no PASS line for $name; see $evidence/proof.log" >&2; status=1; }
done
exit "$status"
' project-release "$root" "$evidence"
