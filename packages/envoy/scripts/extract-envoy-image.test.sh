#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/extract-envoy-image.sh"

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/extract-envoy-image-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/state"

cat >"$work/bin/docker" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$DOCKER_CALLS"
case $1 in
  create)
    shift
    platform=default
    while (($#)); do
      case $1 in
        --platform) platform=$2; shift 2 ;;
        --entrypoint) shift 2 ;;
        *) shift ;;
      esac
    done
    printf '%s\n' "$platform" >"$STUB_STATE/platform"
    echo stub-container
    ;;
  inspect) echo "$STUB_COMMIT" ;;
  cp)
    platform=$(<"$STUB_STATE/platform")
    case $2 in
      *:/usr/local/bin/envoy-dispatch) printf '%s dispatch\n' "$platform" >"$3" ;;
      *:/usr/local/bin/envoy-broker) printf '%s broker\n' "$platform" >"$3" ;;
      *:/usr/local/bin/envoy-listener)
        [[ -z "${STUB_NO_LISTENER:-}" ]] || exit 1
        printf '%s listener\n' "$platform" >"$3" ;;
      *:/srv/dispatch-web/.) printf '<html>%s</html>\n' "$platform" >"$3/index.html" ;;
      *) exit 64 ;;
    esac
    ;;
  rm) ;;
  *) exit 64 ;;
esac
STUB
chmod +x "$work/bin/docker"

cat >"$work/bin/crane" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$DOCKER_CALLS"
case $1 in
  config) printf '{"config":{"Labels":{"org.opencontainers.image.revision":"%s"}}}\n' "$STUB_COMMIT" ;;
  export)
    [[ -z "${STUB_EXPORT_FAILS:-}" ]] || { echo 'stub crane: the registry refused the export' >&2; exit 1; }
    root=$(mktemp -d)
    mkdir -p "$root/usr/local/bin" "$root/srv/dispatch-web"
    for part in envoy-dispatch envoy-broker envoy-listener; do
      [[ $part == envoy-listener && -n "${STUB_NO_LISTENER:-}" ]] || printf 'crane %s\n' "$part" >"$root/usr/local/bin/$part"
    done
    printf '<html>crane</html>\n' >"$root/srv/dispatch-web/index.html"
    if [[ -n "${STUB_TRUNCATED:-}" ]]; then
      head -c 102400 /dev/zero | tr '\0' 'j' >"$root/srv/dispatch-web/dispatch.js"
      tar -cf "$root.tar" -C "$root" usr srv/dispatch-web/index.html srv/dispatch-web/dispatch.js
      head -c "$(($(stat -c %s "$root.tar") - 60000))" "$root.tar"
      rm -f -- "$root.tar"
    else
      tar -cf - -C "$root" usr srv
    fi
    rm -rf -- "$root"
    ;;
  *) exit 64 ;;
esac
STUB
cat >"$work/bin/jq" <<'STUB'
#!/usr/bin/env bash
echo "$STUB_COMMIT"
STUB
chmod +x "$work/bin/crane" "$work/bin/jq"

image="ghcr.io/example/envoy@sha256:$(printf 'a%.0s' {1..64})"
commit=$(printf 'c%.0s' {1..40})

extract() {
  : >"$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" EXTRACT_TOOL=docker DOCKER_CALLS="$work/calls" STUB_STATE="$work/state" \
    STUB_COMMIT="$commit" STUB_NO_LISTENER="${STUB_NO_LISTENER:-}" bash "$script" --image "$image" "$@" 2>&1)
  status=$?
  set -e
  calls=$(<"$work/calls")
}

read_file() { if [[ -f $1 ]]; then cat -- "$1"; else echo missing; fi; }

extract_crane() {
  : >"$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" EXTRACT_TOOL=crane DOCKER_CALLS="$work/calls" STUB_COMMIT="$commit" \
    STUB_NO_LISTENER="${STUB_NO_LISTENER:-}" STUB_EXPORT_FAILS="${STUB_EXPORT_FAILS:-}" STUB_TRUNCATED="${STUB_TRUNCATED:-}" \
    bash "$script" --image "$image" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a fresh directory gets the requested platform's files and records that platform"
extract --platform linux/arm64 --out "$work/arm64"
check "it exits 0" "$(is "$status" 0)"
check "it asks docker for that platform" "$(contains "$calls" '^create --platform linux/arm64 ')"
check "it copies that platform's server" "$(is "$(read_file "$work/arm64/envoy-dispatch")" 'linux/arm64 dispatch')"
check "it records the platform" "$(is "$(read_file "$work/arm64/PLATFORM")" linux/arm64)"
check "it records the digest it was given" "$(is "$(read_file "$work/arm64/DIGEST")" "${image##*@}")"

echo "case: the same digest and platform reuse the extraction"
extract --platform linux/arm64 --out "$work/arm64"
check "it exits 0" "$(is "$status" 0)"
check "it calls docker no time" "$(is "$calls" '')"

echo "case: the same digest for another platform does not reuse the extraction"
extract --platform linux/amd64 --out "$work/arm64"
check "it fails" "$(is "$status" 1)"
check "it names the platform it was asked for" "$(contains "$out" "for the platform 'linux/amd64'")"
check "it calls docker no time" "$(is "$calls" '')"
check "it leaves the other platform's server" "$(is "$(read_file "$work/arm64/envoy-dispatch")" 'linux/arm64 dispatch')"

echo "case: the same digest with no platform does not reuse an extraction made for a platform"
extract --out "$work/arm64"
check "it fails" "$(is "$status" 1)"
check "it calls docker no time" "$(is "$calls" '')"

echo "case: a fresh directory for the other platform gets that platform's files"
extract --platform linux/amd64 --out "$work/amd64"
check "it exits 0" "$(is "$status" 0)"
check "it copies the amd64 server" "$(is "$(read_file "$work/amd64/envoy-dispatch")" 'linux/amd64 dispatch')"
check "it copies the amd64 broker" "$(is "$(read_file "$work/amd64/envoy-broker")" 'linux/amd64 broker')"
check "it copies the amd64 listener" "$(is "$(read_file "$work/amd64/envoy-listener")" 'linux/amd64 listener')"
check "it records linux/amd64" "$(is "$(read_file "$work/amd64/PLATFORM")" linux/amd64)"

echo "case: an extraction made with no platform is reused only with no platform"
extract --out "$work/default"
check "it exits 0" "$(is "$status" 0)"
check "it asks docker for no platform" "$(is "$(head -n 1 <<<"$calls")" "create --entrypoint /bin/false $image")"
check "it records no platform" "$(is "$(read_file "$work/default/PLATFORM")" '')"
extract --out "$work/default"
check "it is reused with no platform" "$(is "$status $calls" '0 ')"
extract --platform linux/amd64 --out "$work/default"
check "it is not reused for linux/amd64" "$(is "$status $calls" '1 ')"

echo "case: an extraction that records no platform is not reused"
rm -f -- "$work/amd64/PLATFORM"
extract --platform linux/amd64 --out "$work/amd64"
check "it fails" "$(is "$status" 1)"
check "it calls docker no time" "$(is "$calls" '')"

base_layout() {
  mkdir -p -- "$1/web"
  printf '%s\n' "${image##*@}" >"$1/DIGEST"
  printf '%s\n' "$commit" >"$1/COMMIT"
  printf 'base dispatch\n' >"$1/envoy-dispatch"
  printf 'base broker\n' >"$1/envoy-broker"
  chmod 0755 "$1/envoy-dispatch" "$1/envoy-broker"
  printf '<html>base</html>\n' >"$1/web/index.html"
}

echo "case: an extraction in the layout from before the platform, which has no PLATFORM and no listener, is reused with no platform"
base_layout "$work/base"
extract --out "$work/base"
check "it exits 0" "$(is "$status" 0)"
check "it calls docker no time" "$(is "$calls" '')"
check "it leaves the server" "$(is "$(read_file "$work/base/envoy-dispatch")" 'base dispatch')"
check "it writes no PLATFORM" "$(is "$(read_file "$work/base/PLATFORM")" missing)"

echo "case: the same extraction from before the platform is not reused for linux/amd64"
extract --platform linux/amd64 --out "$work/base"
check "it fails" "$(is "$status" 1)"
check "it names the platform it was asked for" "$(contains "$out" "for the platform 'linux/amd64'")"
check "it calls docker no time" "$(is "$calls" '')"
check "it leaves the server" "$(is "$(read_file "$work/base/envoy-dispatch")" 'base dispatch')"

echo "case: an extraction from before the platform that lacks its broker is not reused with no platform"
base_layout "$work/base-nobroker"
rm -f -- "$work/base-nobroker/envoy-broker"
extract --out "$work/base-nobroker"
check "it fails" "$(is "$status" 1)"
check "it calls docker no time" "$(is "$calls" '')"

echo "case: an extraction that records no platform in an empty PLATFORM but lacks the listener is not reused with no platform"
base_layout "$work/empty-platform-nolistener"
: >"$work/empty-platform-nolistener/PLATFORM"
extract --out "$work/empty-platform-nolistener"
check "it fails" "$(is "$status" 1)"
check "it calls docker no time" "$(is "$calls" '')"

echo "case: an image without the listener fails, and its extraction is not reused"
STUB_NO_LISTENER=1 extract --platform linux/amd64 --out "$work/nolistener"
check "it fails" "$(is "$status" 1)"
check "it names the missing part" "$(contains "$out" 'The image lacks /usr/local/bin/envoy-listener')"
check "it writes no extraction" "$(is "$(read_file "$work/nolistener/envoy-dispatch")" missing)"

echo "case: an extraction that lacks the listener is not reused"
extract --platform linux/amd64 --out "$work/listener-gone"
check "it exits 0 first" "$(is "$status" 0)"
rm -f -- "$work/listener-gone/envoy-listener"
extract --platform linux/amd64 --out "$work/listener-gone"
check "it fails" "$(is "$status" 1)"
check "it names the incomplete extraction" "$(contains "$out" 'holds no complete extraction')"
check "it calls docker no time" "$(is "$calls" '')"

echo "case: crane extracts the three binaries and the web app"
extract_crane --platform linux/amd64 --out "$work/crane"
check "it exits 0" "$(is "$status" 0)"
check "it copies the listener" "$(is "$(read_file "$work/crane/envoy-listener")" 'crane envoy-listener')"
check "it makes the listener executable" "$(is "$([[ -x "$work/crane/envoy-listener" ]] && echo yes)" yes)"
check "it records the image's commit" "$(is "$(read_file "$work/crane/COMMIT")" "$commit")"

echo "case: crane fails on an image without the listener"
STUB_NO_LISTENER=1 extract_crane --platform linux/amd64 --out "$work/crane-nolistener"
check "it fails" "$(is "$status" 1)"
check "it names the missing part" "$(contains "$out" 'The image lacks /usr/local/bin/envoy-listener')"
check "it writes no extraction" "$(is "$(read_file "$work/crane-nolistener/envoy-dispatch")" missing)"

echo "case: a crane export that fails is not reported as a missing part"
STUB_EXPORT_FAILS=1 extract_crane --platform linux/amd64 --out "$work/crane-refused"
check "it fails" "$(is "$status" 1)"
check "it names crane's export" "$(contains "$out" 'crane could not export')"
check "it names no missing part" "$(is "$(contains "$out" 'The image lacks')" false)"

echo "case: an export that holds every checked path but ends inside a web asset publishes nothing"
STUB_TRUNCATED=1 extract_crane --platform linux/amd64 --out "$work/crane-truncated"
check "it fails" "$(is "$status" 1)"
check "it names tar's read of the export" "$(contains "$out" 'tar could not read the export')"
check "it names no missing part" "$(is "$(contains "$out" 'The image lacks')" false)"
check "it publishes no DIGEST" "$(is "$(read_file "$work/crane-truncated/DIGEST")" missing)"
check "it publishes no web app" "$(is "$(read_file "$work/crane-truncated/web/index.html")" missing)"

summary "extract-envoy-image.sh keys a reused extraction on its digest and platform"
