#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/release-image-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/run"

index=sha256:$(printf '1%.0s' {1..64})
manifest=sha256:$(printf '2%.0s' {1..64})
commit=$(printf 'c%.0s' {1..40})
repository=ghcr.io/example/envoy

cat >"$work/bin/crane" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >>"$CRANE_CALLS"
case "$*" in
  "digest $STUB_REPOSITORY:$STUB_COMMIT") echo "${STUB_INDEX_ANSWER:-$STUB_INDEX}" ;;
  "digest --platform linux/amd64 $STUB_REPOSITORY@$STUB_INDEX")
    [[ -z "${STUB_NO_PLATFORM:-}" ]] || { echo 'stub crane: no linux/amd64 image' >&2; exit 1; }
    echo "$STUB_MANIFEST"
    ;;
  "config --platform linux/amd64 $STUB_REPOSITORY@$STUB_MANIFEST" | "config --platform linux/amd64 $STUB_REPOSITORY@$STUB_INDEX") echo '{}' ;;
  "export --platform linux/amd64 $STUB_REPOSITORY@$STUB_MANIFEST -" | "export --platform linux/amd64 $STUB_REPOSITORY@$STUB_INDEX -")
    root=$(mktemp -d)
    mkdir -p "$root/usr/local/bin" "$root/srv/dispatch-web"
    for part in envoy-dispatch envoy-broker envoy-listener; do
      printf 'amd64 manifest %s\n' "$part" >"$root/usr/local/bin/$part"
    done
    printf '<html>amd64 manifest</html>\n' >"$root/srv/dispatch-web/index.html"
    tar -cf - -C "$root" usr srv
    rm -rf -- "$root"
    ;;
  *) echo "stub crane: unexpected call: $*" >&2; exit 64 ;;
esac
STUB
cat >"$work/bin/jq" <<'STUB'
#!/usr/bin/env bash
echo "$STUB_LABEL"
STUB
cat >"$work/bin/sleep" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
chmod +x "$work/bin/crane" "$work/bin/jq" "$work/bin/sleep"
ln -s -- "$script_dir/release-image.sh" "$work/run/release-image.sh"
ln -s -- "$script_dir/extract-envoy-image.sh" "$work/run/extract-envoy-image.sh"
ln -s -- "$work/bin/crane" "$work/run/crane"
ln -s -- "$work/bin/jq" "$work/run/jq"

release() {
  local name=$1 setting
  shift
  mkdir -p -- "$work/run/$name"
  : >"$work/calls"
  set +e
  out=$(
    cd "$work/run" || exit 70
    export PATH="$work/bin:$PATH" CRANE_CALLS="$work/calls" STUB_REPOSITORY="$repository" STUB_COMMIT="$commit" \
      STUB_INDEX="$index" STUB_MANIFEST="$manifest" STUB_LABEL="${STUB_LABEL:-$commit}"
    for setting in "$@"; do
      export "${setting?}"
    done
    bash release-image.sh extract-envoy-image.sh crane jq "$repository" "$commit" "$name" 2>&1
  )
  status=$?
  set -e
  calls=$(<"$work/calls")
  dir=$work/run/$name
}

read_file() { if [[ -f $1 ]]; then cat -- "$1"; else echo missing; fi; }

echo "case: an index whose linux/amd64 image has another digest is extracted from that image, and both digests are recorded"
release distinct
check "it exits 0" "$(is "$status" 0)"
check "it asks crane for the linux/amd64 image of the index" "$(contains "$calls" "^digest --platform linux/amd64 $repository@$index$")"
check "it exports the linux/amd64 image by its own digest" "$(contains "$calls" "^export --platform linux/amd64 $repository@$manifest -$")"
check "it exports nothing by the index digest" "$(is "$(contains "$calls" "^export .*@$index")" false)"
check "it records the linux/amd64 image's digest as DIGEST" "$(is "$(read_file "$dir/DIGEST")" "$manifest")"
check "it records the index digest as INDEX_DIGEST" "$(is "$(read_file "$dir/INDEX_DIGEST")" "$index")"
check "it records linux/amd64" "$(is "$(read_file "$dir/PLATFORM")" linux/amd64)"
check "it copies the linux/amd64 image's listener" "$(is "$(read_file "$dir/envoy-listener")" 'amd64 manifest envoy-listener')"
check "it names both digests" "$(contains "$out" "is $repository@$index, whose linux/amd64 image is $repository@$manifest")"

echo "case: a linux/amd64 image whose revision label names another commit publishes nothing"
STUB_LABEL=$(printf 'd%.0s' {1..40}) release mislabelled
check "it exits 1" "$(is "$status" 1)"
check "it names the label" "$(contains "$out" "has the revision label $(printf 'd%.0s' {1..40}), not $commit")"
check "it publishes no DIGEST" "$(is "$(read_file "$dir/DIGEST")" missing)"

echo "case: an index with no linux/amd64 image publishes nothing"
release noplatform STUB_NO_PLATFORM=1
check "it exits 1" "$(is "$status" 1)"
check "it names the missing platform" "$(contains "$out" "holds no linux/amd64 image that this machine can read")"
check "it tries three times" "$(is "$(grep -c -- '^digest --platform' <<<"$calls")" 3)"
check "it extracts nothing" "$(is "$(contains "$calls" '^export ')" false)"
check "it publishes no DIGEST" "$(is "$(read_file "$dir/DIGEST")" missing)"

echo "case: a digest that is not sha256 stops at once and names the answer"
release malformed STUB_INDEX_ANSWER=latest
check "it exits 1" "$(is "$status" 1)"
check "it names the answer" "$(contains "$out" "gave 'latest', not sha256")"
check "it does not blame a missing tag" "$(is "$(contains "$out" 'has no image tagged')" false)"
check "it asks once" "$(is "$(grep -c -- '^digest ' <<<"$calls")" 1)"

summary "release-image.sh extracts the linux/amd64 image of a release and records its digest and the index's"
