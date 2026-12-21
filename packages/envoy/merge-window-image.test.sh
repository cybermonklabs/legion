#!/usr/bin/env bash
# packages/envoy/merge-window-image.test.sh
#
# Tests merge-window-image.sh, the harness //packages/envoy:merge_window_image runs. Each case runs
# a copy of the script at its repository path in a scratch tree of this test's own, beside a
# stand-in bazel/images/build-offline.sh that records its arguments, marks the tag it was given as
# an image Docker holds where BUILD_MAKES_IMAGE is 1, and exits with BUILD_STATUS, and a stand-in
# `docker` first on PATH that answers `image inspect` from those marks and records `image rm`
# (failing it where RM_STATUS is set), so no image is built:
#
#   1. it runs build-offline.sh with --tag legion-merge-window:test-<random> and then its own
#      arguments, exits 0, and removes that image;
#   2. two runs build under two tags;
#   3. the build's failure is its failure, and an image the failed build left is removed;
#   4. a failed build that left no image removes nothing;
#   5. a passed build whose image cannot be removed exits 1, naming the tag;
#   6. with no argument it exits 2, and no build runs.
#
# It prints a PASS: or FAIL: line per property and then `merge-window-image.test.sh: passed` or
# `merge-window-image.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/merge-window-image.test.sh
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
script="$root/packages/envoy/merge-window-image.sh"
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/merge-window-image-test.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

tree="$work/tree"
mkdir -p "$work/bin" "$tree/packages/envoy" "$tree/bazel/images"
cp "$script" "$tree/packages/envoy/merge-window-image.sh"
cat >"$tree/bazel/images/build-offline.sh" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$BUILD_LOG"
if [ "${BUILD_MAKES_IMAGE:-1}" = 1 ]; then
  printf '%s\n' "$2" >>"$IMAGES"
fi
exit "${BUILD_STATUS:-0}"
EOF
cat >"$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
  "image inspect") grep -Fxq -- "$3" "$IMAGES" 2>/dev/null ;;
  "image rm")
    printf '%s\n' "$3" >>"$RM_LOG"
    exit "${RM_STATUS:-0}"
    ;;
  *) exit 64 ;;
esac
EOF
chmod +x "$work/bin/docker"

# run <case> [<VAR=value>...] -- [<argument>...]: the tree's script, from the tree's root.
run() {
  local case=$1
  shift
  local -a env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  rm -f "$work/$case".*
  set +e
  (cd "$tree" && env PATH="$work/bin:$PATH" TEST_TMPDIR="$work" BUILD_LOG="$work/$case.build" \
    IMAGES="$work/$case.images" RM_LOG="$work/$case.rm" "${env[@]}" \
    bash packages/envoy/merge-window-image.sh "$@") >"$work/$case.out" 2>"$work/$case.err"
  status=$?
  set -e
  out=$(<"$work/$case.out")
  err=$(<"$work/$case.err")
  build=$(cat "$work/$case.build" 2>/dev/null || true)
  removed=$(cat "$work/$case.rm" 2>/dev/null || true)
}

args=(--file packages/envoy/docker/merge-window.Dockerfile --build-arg GOPROXY=off .)

echo "case 1: a passed build, under a tag of its own, whose image is removed"
run passed -- "${args[@]}"
tag=$(sed -n 2p <<<"$build")
check "exits 0" "$(is "$status" 0)" "exit $status, stderr $err"
check "runs build-offline.sh with --tag and a legion-merge-window:test-<random> tag" \
  "$(case $tag in legion-merge-window:test-?*) echo true ;; *) echo false ;; esac)" "tag $tag"
check "then its own arguments, in order" \
  "$(is "$build" "$(printf '%s\n' --tag "$tag" "${args[@]}")")" "build-offline.sh got $(tr '\n' ' ' <<<"$build")"
check "removes that image" "$(is "$removed" "$tag")" "removed '$removed'"
check "prints the tag" "$(holds "$out" "building under $tag")" "stdout $out"
first=$tag

echo "case 2: two runs, two tags"
run again -- "${args[@]}"
check "the second run's tag is another" "$(is "$([ "$(sed -n 2p <<<"$build")" != "$first" ] && echo yes)" yes)" \
  "both $first"

echo "case 3: a failed build that left an image"
run failed BUILD_STATUS=3 -- "${args[@]}"
check "exits with the build's status" "$(is "$status" 3)" "exit $status"
check "removes the image it left" "$(is "$removed" "$(sed -n 2p <<<"$build")")" "removed '$removed'"

echo "case 4: a failed build that left no image"
run bare BUILD_STATUS=3 BUILD_MAKES_IMAGE=0 -- "${args[@]}"
check "exits with the build's status" "$(is "$status" 3)" "exit $status"
check "removes nothing" "$(is "$removed" "")" "removed '$removed'"

echo "case 5: a passed build whose image cannot be removed"
run stuck RM_STATUS=1 -- "${args[@]}"
check "exits 1" "$(is "$status" 1)" "exit $status"
check "names the tag" "$(holds "$err" "the image $(sed -n 2p <<<"$build") could not be removed")" "stderr $err"

echo "case 6: no argument"
run usage --
check "exits 2" "$(is "$status" 2)" "exit $status"
check "runs no build" "$(is "$build" "")" "build-offline.sh got $build"

total=$((passed + failed))
if [ "$failed" -ne 0 ]; then
  echo "merge-window-image.test.sh: failed ($failed of $total)"
  exit 1
fi
echo "merge-window-image.test.sh: passed"
