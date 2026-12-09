#!/usr/bin/env bash
# Copies a published image's Dispatch and broker binaries, web app and source revision without
# starting its code. The output can supply the forward-repair test's four build directories.
# Usage: packages/envoy/scripts/extract-envoy-image.sh --image <ref@sha256:...> --out <dir>
# EXTRACT_TOOL=crane or EXTRACT_TOOL=docker selects a backend; otherwise crane takes precedence.
# A complete output of the same digest is left untouched. All other nonempty outputs are refused.
set -euo pipefail

usage() {
  printf 'Usage: %s --image <ref@sha256:64-hex-digest> --out <dir>\n' "$0" >&2
  exit 2
}

fail() {
  printf 'extract-envoy-image: %s\n' "$*" >&2
  exit 1
}

image=
out=
while (($# > 0)); do
  case "$1" in
    --image)
      (($# >= 2)) || usage
      image=$2
      shift 2
      ;;
    --out)
      (($# >= 2)) || usage
      out=$2
      shift 2
      ;;
    *) usage ;;
  esac
done
[[ -n "$image" && -n "$out" ]] || usage
[[ "$image" =~ ^[^[:space:]@]+@sha256:[[:xdigit:]]{64}$ ]] ||
  fail '--image must be an immutable reference ending in @sha256:<64 hex digits>.'
digest=${image##*@}

# Check the cache before requiring either extraction tool. COMMIT is written last, so an
# interrupted copy is never accepted as complete on a later invocation.
if [[ -e "$out" || -L "$out" ]]; then
  [[ -d "$out" && ! -L "$out" ]] || fail "$out is not a directory, or is a symbolic link."
  if [[ -f "$out/DIGEST" && ! -L "$out/DIGEST" && "$(<"$out/DIGEST")" == "$digest" &&
        -f "$out/COMMIT" && ! -L "$out/COMMIT" && "$(<"$out/COMMIT")" =~ ^[[:xdigit:]]{40}$ &&
        -f "$out/envoy-dispatch" && -s "$out/envoy-dispatch" && -x "$out/envoy-dispatch" && ! -L "$out/envoy-dispatch" &&
        -f "$out/envoy-broker" && -s "$out/envoy-broker" && -x "$out/envoy-broker" && ! -L "$out/envoy-broker" &&
        -f "$out/web/index.html" && -s "$out/web/index.html" && ! -L "$out/web" && ! -L "$out/web/index.html" ]]; then
    exit 0
  fi
  shopt -s nullglob dotglob
  entries=("$out"/*)
  ((${#entries[@]} == 0)) || fail "$out is not empty and holds no complete extraction of $digest."
  shopt -u nullglob dotglob
fi

tool=${EXTRACT_TOOL:-}
if [[ -z "$tool" ]]; then
  if command -v crane >/dev/null 2>&1; then
    tool=crane
  else
    tool=docker
  fi
fi
case "$tool" in
  crane|docker) command -v "$tool" >/dev/null 2>&1 || fail "Install $tool, or choose an installed EXTRACT_TOOL (crane or docker)." ;;
  *) fail 'EXTRACT_TOOL must be crane or docker.' ;;
esac

scratch=$(mktemp -d)
container=
cleanup() {
  if [[ -n "$container" ]]; then
    docker rm -f "$container" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
mkdir -- "$scratch/build"
stage=$scratch/build

case "$tool" in
  crane)
    command -v jq >/dev/null 2>&1 || fail 'The crane backend needs jq to read the OCI revision label.'
    crane config "$image" >"$scratch/config.json"
    commit=$(jq -er '.config.Labels["org.opencontainers.image.revision"] | select(type == "string")' "$scratch/config.json") ||
      fail 'The image has no OCI revision label.'
    [[ "$commit" =~ ^[[:xdigit:]]{40}$ ]] || fail 'The OCI revision label must be a 40-hex commit.'
    crane export "$image" "$scratch/rootfs.tar"
    mkdir -- "$scratch/rootfs"
    tar -xf "$scratch/rootfs.tar" -C "$scratch/rootfs" -- \
      usr/local/bin/envoy-dispatch usr/local/bin/envoy-broker srv/dispatch-web
    cp -- "$scratch/rootfs/usr/local/bin/envoy-dispatch" "$stage/envoy-dispatch"
    cp -- "$scratch/rootfs/usr/local/bin/envoy-broker" "$stage/envoy-broker"
    cp -R -- "$scratch/rootfs/srv/dispatch-web" "$stage/web"
    ;;
  docker)
    # create, inspect and cp never start the container; no image entrypoint or command runs.
    container=$(docker create --entrypoint /bin/false "$image")
    commit=$(docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$container")
    [[ "$commit" =~ ^[[:xdigit:]]{40}$ ]] || fail 'The OCI revision label must be a 40-hex commit.'
    docker cp "$container:/usr/local/bin/envoy-dispatch" "$stage/envoy-dispatch"
    docker cp "$container:/usr/local/bin/envoy-broker" "$stage/envoy-broker"
    mkdir -- "$stage/web"
    docker cp "$container:/srv/dispatch-web/." "$stage/web/"
    ;;
esac

for part in envoy-dispatch envoy-broker web/index.html; do
  [[ -f "$stage/$part" && -s "$stage/$part" && ! -L "$stage/$part" ]] ||
    fail "The image lacks a nonempty regular $part."
done
[[ -d "$stage/web" && ! -L "$stage/web" ]] || fail 'The image web app is not a directory.'
printf '%s\n' "$digest" >"$stage/DIGEST"
printf '%s\n' "$commit" >"$stage/COMMIT"
mkdir -p -- "$out"
cp -- "$stage/envoy-dispatch" "$stage/envoy-broker" "$out/"
chmod 0755 "$out/envoy-dispatch" "$out/envoy-broker"
cp -R -- "$stage/web" "$out/web"
cp -- "$stage/DIGEST" "$out/DIGEST"
cp -- "$stage/COMMIT" "$out/COMMIT"
printf 'extract-envoy-image: extracted %s (%s) into %s\n' "$digest" "$commit" "$out"
