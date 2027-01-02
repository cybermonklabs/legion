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
      *:/srv/dispatch-web/.) printf '<html>%s</html>\n' "$platform" >"$3/index.html" ;;
      *) exit 64 ;;
    esac
    ;;
  rm) ;;
  *) exit 64 ;;
esac
STUB
chmod +x "$work/bin/docker"

image="ghcr.io/example/envoy@sha256:$(printf 'a%.0s' {1..64})"
commit=$(printf 'c%.0s' {1..40})

extract() {
  : >"$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" EXTRACT_TOOL=docker DOCKER_CALLS="$work/calls" STUB_STATE="$work/state" \
    STUB_COMMIT="$commit" bash "$script" --image "$image" "$@" 2>&1)
  status=$?
  set -e
  calls=$(<"$work/calls")
}

read_file() { if [[ -f $1 ]]; then cat -- "$1"; else echo missing; fi; }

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

summary "extract-envoy-image.sh keys a reused extraction on its digest and platform"
