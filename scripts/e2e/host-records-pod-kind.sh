#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd -P)
fail() { printf 'host-records-pod-kind: %s\n' "$*" >&2; exit 1; }
refuse() { printf 'host-records-pod-kind: %s\n' "$*" >&2; exit 2; }
note() { printf '%s\n' "$*"; }
remove_container() {
  local name=$1 said
  kind_sandbox_capture --stderr 60 docker rm -f -v "$name" || kind_sandbox_captured="docker rm -f -v $name exited $?: $kind_sandbox_captured"
  said=$kind_sandbox_captured
  if ! kind_sandbox_capture 60 docker ps -aq --no-trunc --filter "name=^/$name\$"; then
    printf 'host-records-pod-kind: could not list containers, so container %s may remain; %s\n' "$name" "${said:-docker rm -f -v $name exited 0}" >&2
    return 1
  fi
  if [ -n "$kind_sandbox_captured" ]; then
    printf 'host-records-pod-kind: container %s is still present; %s\n' "$name" "${said:-docker rm -f -v $name exited 0}" >&2
    return 1
  fi
}
cluster_gone() {
  [ -n "$kind_cluster" ] || return 0
  if ! kind_sandbox_capture --both 60 "$kind_bin" get clusters; then
    printf 'host-records-pod-kind: could not list kind clusters (%s), so kind cluster %s may remain; delete it with: %s delete cluster --name %s\n' "$kind_sandbox_captured" "$kind_cluster" "$kind_bin" "$kind_cluster" >&2
    return 1
  fi
  if grep -qx -- "$kind_cluster" <<<"$kind_sandbox_captured"; then
    printf 'host-records-pod-kind: kind cluster %s is still present; delete it with: %s delete cluster --name %s\n' "$kind_cluster" "$kind_bin" "$kind_cluster" >&2
    return 1
  fi
}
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
  image=${LEGION_E2E_IMAGE:-}
  [ -n "$image" ] || { kind_sandbox_worker_image "$head" >/dev/null && image=$kind_sandbox_image; } || refuse "no exact-head image; use release.yaml or supply a source-bound local image"
  [[ $image =~ @sha256:[0-9a-f]{64}$ ]] || refuse 'LEGION_E2E_IMAGE must be an immutable image digest'
  kind_sandbox_deadline 1800 docker pull "$image" >"$evidence/images/pull.log" 2>&1 || fail "pull the candidate image; its log is $evidence/images/pull.log"
fi
kind_sandbox_deadline 60 docker image inspect "$image" >"$evidence/images/inspect.json" || fail "inspect the candidate image $image"
image_id=$(jq -er 'if length == 1 then .[0].Id | select(test("^sha256:[0-9a-f]{64}$")) else empty end' "$evidence/images/inspect.json") ||
  refuse "the inspection of $image names no single image ID"
label() { jq -r --arg name "$1" '.[0].Config.Labels[$name] // ""' "$evidence/images/inspect.json"; }
[ "$(label org.opencontainers.image.revision)" = "$head" ] || refuse 'the candidate OCI source revision does not equal the checkout commit'
printf '%s\n' "$image_id" >"$evidence/images/image-id.txt"
selected_hosts=$(jq -er '[.schedules[].host] | unique | join(",")' <<<"$selection")
reads=(version.txt)
if [[ ,$selected_hosts, == *,claude,* ]]; then reads+=(claude-code-package.json claude-code-package-lock.json claude-envoy-dist-build-commit); fi
if [[ ,$selected_hosts, == *,pi,* ]]; then reads+=(omp-version.txt pi-envoy-dist-build-commit); fi
made=()
compared=()
reader=host-records-read-$$
reading=
preflight_stop() {
  local status=$1
  trap '' INT TERM
  kind_sandbox_stop
  if [ -n "$reading" ]; then remove_container "$reading" || status=1; fi
  exit "$status"
}
image_read() {
  local out=$1 entrypoint=$2
  shift 2
  reading=$reader
  if ! kind_sandbox_deadline 120 docker run --rm --name "$reader" --cpus 1 --memory 512m --entrypoint "$entrypoint" "$image_id" "$@" >"$evidence/images/$out"; then
    remove_container "$reader" || true
    reading=
    fail "the candidate image $image_id did not answer $entrypoint $*"
  fi
  reading=
  made+=("$out")
}
built_from_head() { [ "$(<"$evidence/images/$1")" = "$head" ] || refuse "$2 was built from another commit than $head"; }
trap 'preflight_stop 130' INT
trap 'preflight_stop 143' TERM
image_read version.txt /opt/legion/bin/legion version
mapfile -t version_lines <"$evidence/images/version.txt"
[[ ${#version_lines[@]} -ge 1 && ${#version_lines[@]} -le 2 && ${version_lines[0]} =~ ^legion\ [^[:space:]]+\ commit\ $head$ ]] &&
  [[ ${#version_lines[@]} == 1 || ${version_lines[1]} =~ ^plugins\ @sjawhar/pi-legion\ [^[:space:]]+\ @sjawhar/pi-envoy\ [^[:space:]]+$ ]] ||
  refuse "the candidate image's legion version is not 'legion <version> commit $head'"
compared+=(version.txt)
if [[ ,$selected_hosts, == *,claude,* ]]; then
  claude_pin=$(<"$root/.claude-code-pin")
  [[ -n $claude_pin && $claude_pin != *[[:space:]]* ]] || refuse '.claude-code-pin names no Claude Code version'
  for file in claude-code/package.json claude-code/package-lock.json claude-envoy/dist/build-commit; do
    image_read "${file//\//-}" cat "/opt/legion/$file"
  done
  jq -e --arg pin "$claude_pin" '.dependencies["@anthropic-ai/claude-code"] == $pin' "$evidence/images/claude-code-package.json" >/dev/null ||
    refuse "the candidate worker's claude-code/package.json does not pin Claude Code $claude_pin, the version .claude-code-pin names"
  compared+=(claude-code-package.json)
  jq -e --arg pin "$claude_pin" '.packages[""].dependencies["@anthropic-ai/claude-code"] == $pin and .packages["node_modules/@anthropic-ai/claude-code"].version == $pin' \
    "$evidence/images/claude-code-package-lock.json" >/dev/null ||
    refuse "the candidate worker's claude-code/package-lock.json does not install Claude Code $claude_pin, the version .claude-code-pin names"
  compared+=(claude-code-package-lock.json)
  built_from_head claude-envoy-dist-build-commit 'the Claude plugin'
  compared+=(claude-envoy-dist-build-commit)
fi
if [[ ,$selected_hosts, == *,pi,* ]]; then
  omp_build=$(<"$root/.omp-pin")
  omp_build=${omp_build##*@}
  omp_release=${omp_build%%-*}
  [[ $omp_release =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse ".omp-pin names no Oh My Pi build: $omp_build"
  [ "$(label dev.legion.omp-version)" = "$omp_build" ] ||
    refuse "the candidate image's dev.legion.omp-version label is '$(label dev.legion.omp-version)', not the Oh My Pi build .omp-pin pins, $omp_build"
  image_read omp-version.txt /opt/omp/bin/omp --version
  [ "$(<"$evidence/images/omp-version.txt")" = "omp/$omp_release" ] ||
    refuse "the candidate image's /opt/omp/bin/omp --version is not omp/$omp_release, the release of the build .omp-pin pins"
  compared+=(omp-version.txt)
  image_read pi-envoy-dist-build-commit cat /opt/legion/pi-envoy/dist/build-commit
  built_from_head pi-envoy-dist-build-commit 'the Pi plugin'
  compared+=(pi-envoy-dist-build-commit)
fi
[ "${made[*]}" = "${reads[*]}" ] && [ "${compared[*]}" = "${reads[*]}" ] ||
  refuse "the image preflight read (${made[*]}) and compared (${compared[*]}), want each of (${reads[*]})"
printf '%s\n' "image=$image" "image_id=$image_id" "commit=$head" "hosts=$selected_hosts" "compared=${compared[*]}" >"$evidence/images/preflight.txt"
note "image preflight: ${#compared[@]} reads of $image_id each match $head and the checkout's pins"
if [ -n "$base_image" ]; then [[ $base_image =~ @sha256:[0-9a-f]{64}$ ]] || refuse '--base-image must be an exact immutable digest'; fi
if [ "${HOST_RECORDS_PREFLIGHT_ONLY:-}" = 1 ]; then exit 0; fi
work=$(mktemp -d "${TMPDIR:-/tmp}/host-records-kind.XXXXXXXX")
pg=host-records-pg-$$
cleanup() {
  local status=$?
  trap - EXIT
  trap '' INT TERM
  kind_sandbox_stop
  rm -f -- "$work/postgres.env" || { printf 'host-records-pod-kind: could not remove %s\n' "$work/postgres.env" >&2; status=1; }
  if [ -n "$kind_cluster" ]; then
    kind_k_capture 120 -n legion get pods -o json &&
      jq '[.items[]|{name:.metadata.name,uid:.metadata.uid,status}]' <<<"$kind_sandbox_captured" >"$evidence/pods-at-exit.json" 2>"$evidence/pods-at-exit.error.txt" || status=1
  fi
  kind_sandbox_teardown 0 "$evidence" || status=1
  cluster_gone || status=1
  if [ -s "$evidence/postgres-container.txt" ]; then kind_sandbox_deadline 60 docker logs "$pg" >"$evidence/postgres.log" 2>&1 || true; fi
  remove_container "$pg" || status=1
  rm -rf -- "$work" || { printf 'host-records-pod-kind: could not remove the work directory %s\n' "$work" >&2; status=1; }
  printf 'Evidence: %s\n' "$evidence"
  exit "$status"
}
trap cleanup EXIT
trap "trap '' INT TERM; exit 130" INT
trap "trap '' INT TERM; exit 143" TERM
kind_sandbox_install_kind "$work"
kind_sandbox_create "host-records-$$" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [ -n "$local_image" ]; then
  kind_sandbox_deadline 1800 "$kind_bin" load docker-image "$image" --name "$kind_cluster"
  export HOST_RECORDS_VERIFIED_LOCAL_IMAGE="$image"
else
  kind_sandbox_load_image "$image"
fi
kind_sandbox_deadline 120 docker exec "$kind_node" crictl inspecti "$image" >"$evidence/images/node-image.json" || fail "read $image on the kind node $kind_node"
jq -e --arg id "$image_id" --slurpfile inspected "$evidence/images/inspect.json" \
  '$inspected[0][0] as $docker | .info.imageSpec as $spec |
    ([.status.id] + [.status.repoDigests[]? | sub("^.*@"; "")] | any(. == $id)) or
    ($spec.rootfs.diff_ids == $docker.RootFS.Layers and $spec.created == $docker.Created and $spec.config == $docker.Config)' \
  "$evidence/images/node-image.json" >/dev/null ||
  refuse "kind holds $image as another image than $image_id, the one the image preflight read"
printf '%s\n' "cluster=$kind_cluster" "image=$image" "image_id=$image_id" "commit=$head" >"$evidence/cluster-image-preflight.txt"
if [ -n "$base_image" ]; then kind_sandbox_load_image "$base_image"; fi
pg_password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
(umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$pg_password" >"$work/postgres.env")
kind_sandbox_deadline 600 docker run -d --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql -p 127.0.0.1::5432 \
  --env-file "$work/postgres.env" \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >"$evidence/postgres-container.txt" || fail 'start the isolated PostgreSQL container'
rm -f -- "$work/postgres.env"
ready_by=$((SECONDS + 90))
while :; do
  left=$((ready_by - SECONDS))
  if [ "$left" -le 0 ]; then
    kind_sandbox_deadline 60 docker inspect --format 'postgres container: {{json .State}}' "$pg" >&2 || true
    kind_sandbox_deadline 60 docker logs --tail 100 "$pg" >&2 || true
    fail 'isolated PostgreSQL did not become ready within 90 seconds'
  fi
  if kind_sandbox_deadline "$((left < 10 ? left : 10))" docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
kind_sandbox_deadline 60 docker network inspect kind >"$evidence/kind-network.json" || fail 'inspect the kind network'
kind_sandbox_deadline 60 docker inspect --format '{{json (index .NetworkSettings.Networks "kind")}}' "$pg" >"$evidence/postgres-endpoint.json" ||
  fail "read the kind-network endpoint of $pg"
pg_ip=$(jq -er '.IPAddress | select(type == "string" and length > 0)' "$evidence/postgres-endpoint.json") || fail 'the isolated PostgreSQL container has no kind-network address'
host_ip=$(jq -er '.Gateway | select(type == "string" and length > 0)' "$evidence/postgres-endpoint.json") || fail 'the kind endpoint has no host gateway'
kind_sandbox_capture 60 docker port "$pg" 5432/tcp || fail "read the host port of $pg"
pg_port=${kind_sandbox_captured##*:}
export HOST_RECORDS_PLACEMENT=pod HOST_RECORDS_IMAGE="$image" HOST_RECORDS_ADVERTISE_HOST="$host_ip"
export HOST_RECORDS_KUBECONFIG="$kind_kubeconfig" HOST_RECORDS_KUBE_CONTEXT="$kind_context"
export HOST_RECORDS_SESSION_PG_HOST="$pg_ip" HOST_RECORDS_SESSION_PG_PORT=5432
printf -v LEGION_TEST_PG_DSN 'postgres://postgres:%s@127.0.0.1:%s/postgres?sslmode=disable' "$pg_password" "$pg_port"
export LEGION_TEST_PG_DSN
exec_status=0
bun "$root/scripts/e2e/host-records-relay.ts" "${args[@]}" || exec_status=$?
exit "$exec_status"
