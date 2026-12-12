#!/usr/bin/env bash
# packages/envoy/scripts/capture-release-records.test.sh
#
# Proves capture-release-records.sh's argument rules, with no build: a stand-in go on PATH records
# each call, and every case runs the script on arguments it refuses before it extracts or builds
# anything. It asserts, one PASS line each: that a missing --tag or --out, a flag given twice or
# with no value, and an unknown argument are refused with the usage and exit 2; that a tag of
# neither release family, legion-envoy-vX.Y.Z or envoy-infra-vX.Y.Z, is refused with exit 2 and a
# message naming both; that an --out that holds a file or is a file is refused with exit 1; that a
# tag the checkout does not hold is refused with exit 1 and a message saying to fetch it; and that
# no case ran go or wrote into --out.
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly project_root
readonly script="${project_root}/packages/envoy/scripts/capture-release-records.sh"
temporary_dir="$(mktemp -d)"
readonly temporary_dir
trap 'rm -rf "$temporary_dir"' EXIT
readonly fake_bin_dir="${temporary_dir}/bin"
readonly go_calls="${temporary_dir}/go-calls"
readonly err="${temporary_dir}/err"
mkdir -p "$fake_bin_dir"
: >"$go_calls"

# --- A stand-in go: it records its arguments to CAPTURE_TEST_GO_CALLS and fails, so a case that
# reaches a build shows in the record and stops there. ---
cat >"${fake_bin_dir}/go" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$CAPTURE_TEST_GO_CALLS"
exit 1
EOF
chmod +x "${fake_bin_dir}/go"

fail() {
  printf 'FAIL: %s\n' "$1"
  printf -- '--- stderr ---\n%s\n' "$(<"$err")"
  exit 1
}

# run_capture ARG... runs the script with ARG..., the stand-in go first on PATH, and sets status to
# its exit status.
status=0
run_capture() {
  status=0
  PATH="${fake_bin_dir}:${PATH}" CAPTURE_TEST_GO_CALLS="$go_calls" bash "$script" "$@" 2>"$err" || status=$?
}

# expect_usage NAME ARG... runs the script with ARG... and requires exit 2 with the usage line.
expect_usage() {
  local name=$1
  shift
  run_capture "$@"
  if [[ "$status" -ne 2 ]] || ! grep -q '^usage: .*--tag <legion-envoy-vX.Y.Z | envoy-infra-vX.Y.Z> --out <dir>$' "$err"; then
    fail "$name: exit ${status}, want 2 with the usage"
  fi
  printf 'PASS: %s is refused with the usage and exit 2\n' "$name"
}

readonly empty_out="${temporary_dir}/out"
expect_usage 'no argument'
expect_usage 'a missing --out' --tag legion-envoy-v36.9.0
expect_usage 'a missing --tag' --out "$empty_out"
expect_usage 'a --tag with no value' --out "$empty_out" --tag
expect_usage 'an empty --tag' --tag '' --out "$empty_out"
expect_usage 'a --tag given twice' --tag legion-envoy-v36.9.0 --tag legion-envoy-v36.7.0 --out "$empty_out"
expect_usage 'an --out given twice' --tag legion-envoy-v36.9.0 --out "$empty_out" --out "$empty_out"
expect_usage 'an unknown argument' --tag legion-envoy-v36.9.0 --out "$empty_out" --previous-release

# --- A tag of neither family: an image's own version tag, a release tag cut short, and another
# product's release tag. ---
for tag in v36.9.0 legion-envoy-v36.9 envoy-cluster-v1.2.3 legion-envoy-v36.9.0-rc1; do
  run_capture --tag "$tag" --out "$empty_out"
  if [[ "$status" -ne 2 ]] || ! grep -qF "${tag} is no release tag: give a legion-envoy-vX.Y.Z or an envoy-infra-vX.Y.Z tag" "$err"; then
    fail "the tag ${tag}: exit ${status}, want 2 naming both release families"
  fi
  printf 'PASS: the tag %s, of neither release family, is refused with exit 2 naming both\n' "$tag"
done

# --- An --out that holds a file, and one that is a file: refused before the tag is read. ---
readonly full_out="${temporary_dir}/full"
mkdir -p "$full_out"
: >"${full_out}/kept"
run_capture --tag legion-envoy-v36.9.0 --out "$full_out"
if [[ "$status" -ne 1 ]] || ! grep -qF "${full_out} is not empty" "$err" || [[ "$(ls -A "$full_out")" != kept ]]; then
  fail "an --out that holds a file: exit ${status}, want 1 with the directory left as it was"
fi
printf 'PASS: an --out that holds a file is refused with exit 1 and left as it was\n'

readonly file_out="${temporary_dir}/file"
: >"$file_out"
run_capture --tag envoy-infra-v11.14.0 --out "$file_out"
if [[ "$status" -ne 1 ]] || ! grep -qF "${file_out} is not a directory" "$err"; then
  fail "an --out that is a file: exit ${status}, want 1"
fi
printf 'PASS: an --out that is a file is refused with exit 1\n'

# --- A tag of the right shape that the checkout does not hold. ---
run_capture --tag legion-envoy-v0.0.0 --out "$empty_out"
if [[ "$status" -ne 1 ]] || ! grep -qF 'legion-envoy-v0.0.0 is no tag of' "$err" || ! grep -qF 'Fetch it' "$err"; then
  fail "a tag the checkout does not hold: exit ${status}, want 1 saying to fetch it"
fi
printf 'PASS: a tag the checkout does not hold is refused with exit 1 and a message saying to fetch it\n'

if [[ -s "$go_calls" || -e "$empty_out" ]]; then
  fail "a refused case ran go ($(<"$go_calls")) or made --out"
fi
printf 'PASS: no refused case ran go or made --out\n'
