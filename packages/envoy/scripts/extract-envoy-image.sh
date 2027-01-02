#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'Usage: %s --image <ref@sha256:64-hex-digest> --out <dir> [--platform <os>/<arch>]\n' "$0" >&2
  exit 2
}

fail() {
  printf 'extract-envoy-image: %s\n' "$*" >&2
  exit 1
}

image=
out=
platform=()
platform_name=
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
    --platform)
      (($# >= 2)) || usage
      platform=(--platform "$2")
      platform_name=$2
      shift 2
      ;;
    *) usage ;;
  esac
done
[[ -n "$image" && -n "$out" ]] || usage
[[ "$image" =~ ^[^[:space:]@]+@sha256:[[:xdigit:]]{64}$ ]] ||
  fail '--image must be an immutable reference ending in @sha256:<64 hex digits>.'
digest=${image##*@}

executables() {
  local part
  for part in "$@"; do
    [[ -f "$out/$part" && -s "$out/$part" && -x "$out/$part" && ! -L "$out/$part" ]] || return 1
  done
}

if [[ -e "$out" || -L "$out" ]]; then
  [[ -d "$out" && ! -L "$out" ]] || fail "$out is not a directory, or is a symbolic link."
  if [[ -f "$out/DIGEST" && ! -L "$out/DIGEST" && "$(<"$out/DIGEST")" == "$digest" &&
        -f "$out/COMMIT" && ! -L "$out/COMMIT" && "$(<"$out/COMMIT")" =~ ^[[:xdigit:]]{40}$ &&
        -f "$out/web/index.html" && -s "$out/web/index.html" && ! -L "$out/web" && ! -L "$out/web/index.html" ]]; then
    if [[ -f "$out/PLATFORM" && ! -L "$out/PLATFORM" ]]; then
      if [[ "$(<"$out/PLATFORM")" == "$platform_name" ]] && executables envoy-dispatch envoy-broker envoy-listener; then
        exit 0
      fi
    elif [[ -z "$platform_name" && ! -e "$out/PLATFORM" && ! -L "$out/PLATFORM" ]] && executables envoy-dispatch envoy-broker; then
      exit 0
    fi
  fi
  shopt -s nullglob dotglob
  entries=("$out"/*)
  ((${#entries[@]} == 0)) || fail "$out is not empty and holds no complete extraction of $digest for the platform '$platform_name'."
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
    crane config ${platform[@]+"${platform[@]}"} "$image" >"$scratch/config.json"
    commit=$(jq -er '.config.Labels["org.opencontainers.image.revision"] | select(type == "string")' "$scratch/config.json") ||
      fail 'The image has no OCI revision label.'
    [[ "$commit" =~ ^[[:xdigit:]]{40}$ ]] || fail 'The OCI revision label must be a 40-hex commit.'
    mkdir -- "$scratch/rootfs"
    set +e
    crane export ${platform[@]+"${platform[@]}"} "$image" - | tar -xf - -C "$scratch/rootfs" -- \
      usr/local/bin/envoy-dispatch usr/local/bin/envoy-broker usr/local/bin/envoy-listener srv/dispatch-web
    exported=("${PIPESTATUS[@]}")
    set -e
    ((exported[0] == 0)) || fail "crane could not export $image (exit ${exported[0]})."
    for part in envoy-dispatch envoy-broker envoy-listener; do
      [[ -f "$scratch/rootfs/usr/local/bin/$part" ]] || fail "The image lacks /usr/local/bin/$part."
    done
    [[ -d "$scratch/rootfs/srv/dispatch-web" ]] || fail 'The image lacks /srv/dispatch-web.'
    ((exported[1] == 0)) || fail "tar could not read the export of $image (exit ${exported[1]})."
    for part in envoy-dispatch envoy-broker envoy-listener; do
      mv -- "$scratch/rootfs/usr/local/bin/$part" "$stage/"
    done
    mv -- "$scratch/rootfs/srv/dispatch-web" "$stage/web"
    ;;
  docker)
    container=$(docker create ${platform[@]+"${platform[@]}"} --entrypoint /bin/false "$image")
    commit=$(docker inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' "$container")
    [[ "$commit" =~ ^[[:xdigit:]]{40}$ ]] || fail 'The OCI revision label must be a 40-hex commit.'
    for part in envoy-dispatch envoy-broker envoy-listener; do
      docker cp "$container:/usr/local/bin/$part" "$stage/$part" || fail "The image lacks /usr/local/bin/$part."
    done
    mkdir -- "$stage/web"
    docker cp "$container:/srv/dispatch-web/." "$stage/web/"
    ;;
esac

for part in envoy-dispatch envoy-broker envoy-listener web/index.html; do
  [[ -f "$stage/$part" && -s "$stage/$part" && ! -L "$stage/$part" ]] ||
    fail "The image lacks a nonempty regular $part."
done
[[ -d "$stage/web" && ! -L "$stage/web" ]] || fail 'The image web app is not a directory.'
printf '%s\n' "$digest" >"$stage/DIGEST"
printf '%s\n' "$commit" >"$stage/COMMIT"
printf '%s\n' "$platform_name" >"$stage/PLATFORM"
mkdir -p -- "$out"
cp -- "$stage/envoy-dispatch" "$stage/envoy-broker" "$stage/envoy-listener" "$out/"
chmod 0755 "$out/envoy-dispatch" "$out/envoy-broker" "$out/envoy-listener"
cp -R -- "$stage/web" "$out/web"
cp -- "$stage/DIGEST" "$out/DIGEST"
cp -- "$stage/COMMIT" "$out/COMMIT"
cp -- "$stage/PLATFORM" "$out/PLATFORM"
printf 'extract-envoy-image: extracted %s (%s) for the platform %s into %s\n' "$digest" "$commit" "'$platform_name'" "$out"
