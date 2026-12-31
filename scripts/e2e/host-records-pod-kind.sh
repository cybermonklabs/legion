#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
fail() { printf 'host-records-pod-kind: %s\n' "$*" >&2; exit 1; }
refuse() { printf 'host-records-pod-kind: %s\n' "$*" >&2; exit 2; }
note() { printf '%s\n' "$*"; }
case ${1:-} in --help|-h) printf '%s\n' 'usage: host-records-pod-kind.sh [--host pi|claude] --case conformance|handled|upgrade|lost-record|follows|stop|rollback|receipt-time|all [--schedule name] [--base-image image@sha256:digest] --evidence-dir directory'; exit 0 ;; esac
command -v bun >/dev/null 2>&1 || refuse 'required executable bun is not on PATH'
selection=$(HOST_RECORDS_PLACEMENT=pod HOST_RECORDS_VALIDATE_ONLY=1 bun "$root/scripts/e2e/host-records-relay.ts" "$@")
if [ "${HOST_RECORDS_VALIDATE_ONLY:-}" = 1 ]; then printf '%s\n' "$selection"; exit 0; fi
[ "$(uname -s)" = Linux ] && [ "$(uname -m)" = x86_64 ] || refuse 'this proof requires native amd64 Linux with privileged Docker; no gVisor issue pod or ordinary build Job'
for tool in docker go bun npm psql jq curl python3 socat setsid sha256sum sha512sum tar git kubectl zstd timeout; do command -v "$tool" >/dev/null 2>&1 || refuse "required executable $tool is not on PATH"; done
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
args=("$@")
evidence=
base_image=
for ((i=0;i<${#args[@]};i++)); do
  case ${args[$i]} in
    --evidence-dir) i=$((i+1)); evidence=${args[$i]:-} ;;
    --base-image) i=$((i+1)); base_image=${args[$i]:-} ;;
  esac
done
[ -n "$evidence" ] || refuse '--evidence-dir is required'
evidence=$(realpath -m "$evidence")
case "$evidence/" in "$root/"*) refuse 'the evidence directory must be outside the checkout' ;; esac
if [ -e "$evidence" ]; then [ -d "$evidence" ] && [ -z "$(find "$evidence" -mindepth 1 -print -quit)" ] || refuse 'the evidence directory must be new or empty'; fi
mkdir -p "$evidence/images"
head=$(git -C "$root" rev-parse HEAD)
local_image=${LEGION_E2E_LOCAL_IMAGE:-}
if [ -n "$local_image" ]; then
  [ -z "${LEGION_E2E_IMAGE:-}" ] || refuse 'set only LEGION_E2E_LOCAL_IMAGE or LEGION_E2E_IMAGE'
  [[ $local_image == *":$head" ]] || refuse 'LEGION_E2E_LOCAL_IMAGE must use the full source commit as its tag'
  image=$local_image
else
  image=${LEGION_E2E_IMAGE:-$(kind_sandbox_worker_image "$head")} || refuse "no exact-head image; use release.yaml or supply a source-bound local image"
  [[ $image =~ @sha256:[0-9a-f]{64}$ ]] || refuse 'LEGION_E2E_IMAGE must be an immutable image digest'
  docker pull "$image" >"$evidence/images/pull.log" 2>&1 || fail 'pull the candidate image'
fi
docker image inspect "$image" >"$evidence/images/inspect.json"
image_id=$(docker image inspect -f '{{.Id}}' "$image")
revision=$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")
[ "$revision" = "$head" ] || refuse 'the candidate OCI source revision does not equal the checkout commit'
printf '%s\n' "$image_id" >"$evidence/images/image-id.txt"
docker run --rm --cpus 1 --memory 512m --entrypoint /opt/legion/bin/legion "$image" version >"$evidence/images/version.txt"
[[ $(cat "$evidence/images/version.txt") == *"$head"* ]] || refuse 'the candidate image version does not name the selected source commit'
selected_hosts=$(jq -er '[.schedules[].host] | unique | join(",")' <<<"$selection")
if [[ ,$selected_hosts, == *,claude,* ]]; then
  for file in claude-code/package.json claude-code/package-lock.json claude-envoy/dist/build-commit; do
    docker run --rm --cpus 1 --memory 512m --entrypoint cat "$image" "/opt/legion/$file" >"$evidence/images/${file//\//-}"
  done
  [ "$(jq -r '.dependencies["@anthropic-ai/claude-code"]' "$evidence/images/claude-code-package.json")" = "$(<"$root/.claude-code-pin")" ] || refuse 'the Claude Code that the candidate worker pins differs from .claude-code-pin'
  [ "$(cat "$evidence/images/claude-envoy-dist-build-commit")" = "$head" ] || refuse 'the Claude plugin was built from another commit'
fi
if [[ ,$selected_hosts, == *,pi,* ]]; then
  docker run --rm --cpus 1 --memory 512m --entrypoint /opt/omp/bin/omp "$image" --version >"$evidence/images/omp-version.txt"
  omp_build=$(<"$root/.omp-pin")
  omp_build=${omp_build##*@}
  omp_label=$(jq -r '.[0].Config.Labels["dev.legion.omp-version"] // ""' "$evidence/images/inspect.json")
  [ "$omp_label" = "$omp_build" ] || refuse "the candidate image's dev.legion.omp-version label is '$omp_label', not the Oh My Pi build .omp-pin pins, $omp_build"
  omp_release=${omp_build%%-*}
  tr ' /@' '\n' <"$evidence/images/omp-version.txt" | grep -Fqx -e "$omp_release" -e "v$omp_release" || refuse "the actual worker omp executable is not Oh My Pi $omp_release, the release .omp-pin pins"
  docker run --rm --cpus 1 --memory 512m --entrypoint cat "$image" /opt/legion/pi-envoy/dist/build-commit >"$evidence/images/pi-envoy-dist-build-commit"
  [ "$(cat "$evidence/images/pi-envoy-dist-build-commit")" = "$head" ] || refuse 'the Pi plugin was built from another commit'
fi
if [ -n "$base_image" ]; then [[ $base_image =~ @sha256:[0-9a-f]{64}$ ]] || refuse '--base-image must be an exact immutable digest'; fi
work=$(mktemp -d "${TMPDIR:-/tmp}/host-records-kind.XXXXXXXX")
pg=host-records-pg-$$
cleanup() {
  local status=$?
  trap - EXIT
  if [ -n "$kind_cluster" ]; then
    kind_k -n legion get pods -o json | jq '[.items[]|{name:.metadata.name,uid:.metadata.uid,status}]' >"$evidence/pods-at-exit.json" 2>"$evidence/pods-at-exit.error.txt" || status=1
  fi
  kind_sandbox_teardown 0 "$evidence" || status=1
  if [ -s "$evidence/postgres-container.txt" ]; then docker logs "$pg" >"$evidence/postgres.log" 2>&1 || true; fi
  docker rm -f "$pg" >/dev/null 2>&1 || true
  rm -rf -- "$work"
  printf 'Evidence: %s\n' "$evidence"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
kind_sandbox_install_kind "$work"
kind_sandbox_create "host-records-$$" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [ -n "$local_image" ]; then
  "$kind_bin" load docker-image "$image" --name "$kind_cluster"
  docker exec "$kind_node" crictl inspecti "$image" >"$evidence/images/node-image.json"
  [ "$(jq -r .status.id "$evidence/images/node-image.json")" = "$image_id" ] || refuse 'kind loaded a different local image ID'
  export HOST_RECORDS_VERIFIED_LOCAL_IMAGE="$image"
else
  kind_sandbox_load_image "$image"
fi
printf '%s\n' "cluster=$kind_cluster" "image=$image" "image_id=$image_id" "commit=$head" >"$evidence/cluster-image-preflight.txt"
if [ -n "$base_image" ]; then kind_sandbox_load_image "$base_image"; fi
docker run -d --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g -p 127.0.0.1::5432 \
  -e POSTGRES_PASSWORD=host-records-private \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >"$evidence/postgres-container.txt"
for ((i=0;i<90;i++)); do if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi; sleep 1; done
if ! docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null; then
  docker inspect --format 'postgres container: {{json .State}}' "$pg" >&2 || true
  docker logs --tail 100 "$pg" >&2 || true
  fail 'isolated PostgreSQL did not become ready'
fi
docker network inspect kind >"$evidence/kind-network.json"
docker inspect --format '{{json (index .NetworkSettings.Networks "kind")}}' "$pg" >"$evidence/postgres-endpoint.json"
pg_ip=$(jq -er '.IPAddress | select(type == "string" and length > 0)' "$evidence/postgres-endpoint.json") || fail 'the isolated PostgreSQL container has no kind-network address'
host_ip=$(jq -er '.Gateway | select(type == "string" and length > 0)' "$evidence/postgres-endpoint.json") || fail 'the kind endpoint has no host gateway'
pg_port=$(docker port "$pg" 5432/tcp)
pg_port=${pg_port##*:}
export HOST_RECORDS_PLACEMENT=pod HOST_RECORDS_IMAGE="$image" HOST_RECORDS_ADVERTISE_HOST="$host_ip"
export HOST_RECORDS_KUBECONFIG="$kind_kubeconfig" HOST_RECORDS_KUBE_CONTEXT="$kind_context"
export HOST_RECORDS_SESSION_PG_HOST="$pg_ip" HOST_RECORDS_SESSION_PG_PORT=5432
export LEGION_TEST_PG_DSN="postgres://postgres:host-records-private@127.0.0.1:$pg_port/postgres?sslmode=disable"
exec_status=0
bun "$root/scripts/e2e/host-records-relay.ts" "${args[@]}" || exec_status=$?
exit "$exec_status"
