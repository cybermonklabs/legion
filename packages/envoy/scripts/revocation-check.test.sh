#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo_root=$(cd -- "$here/../../.." && pwd -P)

# shellcheck source=bazel/sh/test-lib.sh
source "$repo_root/bazel/sh/test-lib.sh"
# shellcheck source=bazel/sh/load-function.sh
source "$repo_root/bazel/sh/load-function.sh"
# shellcheck source=scripts/e2e/lib/target-go.sh
source "$repo_root/scripts/e2e/lib/target-go.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/revocation-check-test.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'rm -rf -- "$work"' EXIT
export TMPDIR="$work/tmp"
mkdir -p "$TMPDIR"

unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME='Revocation check fixture' GIT_AUTHOR_EMAIL='revocation-check@example.invalid'
export GIT_COMMITTER_NAME='Revocation check fixture' GIT_COMMITTER_EMAIL='revocation-check@example.invalid'
export GOWORK=off GOENV=off GOFLAGS='' GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off' CGO_ENABLED=0

nonzero() { [ "$1" -ne 0 ] && echo true || echo false; }

load_function "$here/revocation-check.sh" commit_cipherd_path
load_function "$here/revocation-check.sh" identity_of
load_function "$here/revocation-check.sh" candidate_sources_clean

git_commit_all() {
  local root=$1 message=$2
  git -C "$root" add -A
  git -C "$root" -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -qm "$message"
  git -C "$root" rev-parse HEAD
}

git_init_commit() {
  local root=$1 rev
  git -C "$root" init -q -b main
  rev=$(git_commit_all "$root" fixture)
  git -C "$root" update-ref refs/remotes/origin/main "$rev"
  printf '%s\n' "$rev"
}

echo "case: old-layout and root-layout checkouts resolve their Envoy import prefix and check only their owning module pins"
for layout in old root; do
  root="$work/layout-$layout"
  mkdir -p "$root/packages/envoy/cipheraddr" "$root/packages/envoy/internal/cipherclient" "$root/packages/envoy/cipherclient"
  root=$(cd -- "$root" && pwd -P)
  : >"$root/go.sum"
  if [ "$layout" = old ]; then
    expected_prefix="github.com/sjawhar/envoy"
    printf 'module example.test/outer\n\ngo 1.24.0\n' >"$root/go.mod"
    printf 'module github.com/sjawhar/envoy\n\ngo 1.24.0\n' >"$root/packages/envoy/go.mod"
  else
    expected_prefix="github.com/cybermonklabs/legion/packages/envoy"
    printf 'module github.com/cybermonklabs/legion\n\ngo 1.24.0\n' >"$root/go.mod"
  fi
  printf 'package cipheraddr\nconst Address = "fixture-address"\n' >"$root/packages/envoy/cipheraddr/addr.go"
  printf 'package cipherclient\nconst Implementation = "selected-tree"\n' >"$root/packages/envoy/internal/cipherclient/client.go"
  printf 'package cipherclient\nimport (\n  "%s/cipheraddr"\n  "%s/internal/cipherclient"\n)\nconst Client = cipheraddr.Address + cipherclient.Implementation\n' \
    "$expected_prefix" "$expected_prefix" >"$root/packages/envoy/cipherclient/client.go"
  git_init_commit "$root" >/dev/null

  status=0
  prefix=$(target_go_prefix "$root" packages/envoy) || status=$?
  check "$layout layout: target_go_prefix exits 0" "$(is "$status" 0)"
  check "$layout layout: target_go_prefix prints $expected_prefix" "$(is "$prefix" "$expected_prefix")"

  export REPO_ROOT="$root" ENVOY_DIR="$root/packages/envoy"
  status=0
  candidate_sources_clean || status=$?
  check "$layout layout: candidate_sources_clean passes on clean commit" "$(is "$status" 0)"

  for pin in go.sum go.mod; do
    cp "$root/$pin" "$work/pin.orig"
    printf '\n' >>"$root/$pin"
    status=0
    candidate_sources_clean || status=$?
    if [ "$layout" = root ]; then
      check "$layout layout: candidate_sources_clean refuses dirty root $pin" "$(is "$status" 1)"
    else
      check "$layout layout: candidate_sources_clean ignores dirty unrelated root $pin" "$(is "$status" 0)"
    fi
    cp "$work/pin.orig" "$root/$pin"
  done

  printf 'package cipheraddr\nconst Address = "dirty"\n' >"$root/packages/envoy/cipheraddr/addr.go"
  status=0
  candidate_sources_clean || status=$?
  check "$layout layout: candidate_sources_clean refuses tracked edit under packages/envoy" "$(is "$status" 1)"
done

echo "case: control bytes in decoded selected module paths are refused"
tree="$work/control-bytes"
mkdir -p "$tree/packages/envoy"
tree=$(cd -- "$tree" && pwd -P)
printf 'module example.test/root\n\ngo 1.24.0\n' >"$tree/go.mod"
rev=$(git_init_commit "$tree")
export REPO_ROOT="$tree"

status=0
out=$(commit_cipherd_path "$rev") || status=$?
check "valid root go.mod: commit_cipherd_path exits 0" "$(is "$status" 0)"
check "valid root go.mod: commit_cipherd_path prints expected path" "$(is "$out" "example.test/root/packages/envoy/cmd/cipherd")"

status=0
out=$(target_go_prefix "$tree" packages/envoy) || status=$?
check "valid root go.mod: target_go_prefix exits 0" "$(is "$status" 0)"
check "valid root go.mod: target_go_prefix prints expected prefix" "$(is "$out" "example.test/root/packages/envoy")"

status=0
out=$(GOTOOLCHAIN=auto target_go_prefix "$tree" packages/envoy) || status=$?
check "valid root go.mod: GOTOOLCHAIN=auto target_go_prefix exits 0" "$(is "$status" 0)"
check "valid root go.mod: GOTOOLCHAIN=auto target_go_prefix prints expected prefix" "$(is "$out" "example.test/root/packages/envoy")"

for control in '\n' '\u0085'; do
  printf 'module "example.test/unsafe%spath"\n\ngo 1.24.0\n' "$control" >"$tree/go.mod"
  rev=$(git_commit_all "$tree" "unsafe-module")

  status=0
  out=$(commit_cipherd_path "$rev" 2>"$work/stderr") || status=$?
  check "control $control: commit_cipherd_path exits nonzero" "$(nonzero "$status")"
  check "control $control: commit_cipherd_path prints empty stdout" "$(is "$out" "")"

  status=0
  out=$(target_go_prefix "$tree" packages/envoy 2>"$work/stderr") || status=$?
  check "control $control: target_go_prefix exits nonzero" "$(nonzero "$status")"
  check "control $control: target_go_prefix prints empty stdout" "$(is "$out" "")"
  check "control $control: target_go_prefix explains control bytes on stderr" "$(contains "$(cat "$work/stderr")" "control bytes")"

  status=0
  out=$(GOTOOLCHAIN=auto target_go_prefix "$tree" packages/envoy 2>"$work/stderr") || status=$?
  check "control $control: GOTOOLCHAIN=auto target_go_prefix exits nonzero" "$(nonzero "$status")"
  check "control $control: GOTOOLCHAIN=auto target_go_prefix prints empty stdout" "$(is "$out" "")"
  check "control $control: GOTOOLCHAIN=auto target_go_prefix explains control bytes on stderr" "$(contains "$(cat "$work/stderr")" "control bytes")"
done

echo "case: unsupported binary module paths are shell-quoted in diagnostics"
id_tree="$work/identity"
mkdir -p "$id_tree"
printf 'module example.test/unsupported\n\ngo 1.24.0\n' >"$id_tree/go.mod"
printf 'package main\nfunc main() {}\n' >"$id_tree/main.go"
go -C "$id_tree" build -o "$id_tree/broker" .
python3 - "$id_tree/broker" <<'PY'
import pathlib
import sys

path = pathlib.Path(sys.argv[1])
data = path.read_bytes()
needle = b"example.test/unsupported"
replacement = b"example.test/uns\x1bpported"
if len(needle) != len(replacement):
    sys.exit("replacement length mismatch")
if needle not in data:
    sys.exit("module path not found in binary")
path.write_bytes(data.replace(needle, replacement))
PY

WHY=""
status=0
identity_of "$id_tree/broker" || status=$?
check "identity_of exits nonzero for patched unsupported binary" "$(nonzero "$status")"
check "identity_of diagnostic names unsupported Go build metadata" "$(contains "$WHY" "has unsupported Go build metadata")"
check "identity_of diagnostic quotes control bytes with ANSI-C syntax" "$(contains "$WHY" "\\\$'")"
check "identity_of diagnostic emits no raw ESC byte" "$(is "$(contains "$WHY" $'\033')" false)"

echo "case: the tool check of a non-production mode refuses a PATH without python3 3.9 or later"
tool_bin="$work/tool-bin"
mkdir -p "$tool_bin"
for tool in go git jq psql curl; do
  printf '#!/bin/sh\nexit 0\n' >"$tool_bin/$tool"
  chmod +x "$tool_bin/$tool"
done
ln -s -- "$(command -v dirname)" "$tool_bin/dirname"
real_python=$(command -v python3)

run_tool_check() {
  status=0
  out=$(
    unset CIPHER_BINARY REVOCATION_CHECK_CONTROL REVOCATION_CHECK_RUN_SECONDS REVOCATION_CHECK_SCALAR_SECONDS
    PATH="$tool_bin" "$BASH" "$here/revocation-check.sh" airlock 2>&1
  ) || status=$?
}

python_reporting() {
  cat >"$tool_bin/python3" <<EOF
#!/bin/sh
exec "$real_python" -c 'import sys; sys.version_info = ($1, 0, "final", 0); exec(sys.argv[1])' "\$2"
EOF
  chmod +x "$tool_bin/python3"
}

run_tool_check
check "no python3: revocation-check.sh exits 2" "$(is "$status" 2)"
check "no python3: the refusal names python3" "$(contains "$out" "refused: python3 is required on PATH")"

python_reporting "3, 8"
run_tool_check
check "python3 3.8: revocation-check.sh exits 2" "$(is "$status" 2)"
check "python3 3.8: the refusal asks for python3 3.9 or later" "$(contains "$out" "refused: python3 3.9 or later is required on PATH")"

python_reporting "3, 9"
run_tool_check
check "python3 3.9: the tool check passes to the next input's refusal" "$(contains "$out" "refused: set CIPHER_BINARY")"
check "python3 3.9: the refusal does not name python3" "$(is "$(contains "$out" python3)" false)"

echo "case: the interval of the single validations is 8 or 6 seconds, in tenfold mode alone"
run_with_interval() {
  status=0
  out=$(
    unset CIPHER_BINARY REVOCATION_CHECK_CONTROL REVOCATION_CHECK_RUN_SECONDS
    REVOCATION_CHECK_SCALAR_SECONDS="$2" PATH="$tool_bin" "$BASH" "$here/revocation-check.sh" "$1" 2>&1
  ) || status=$?
}
run_with_interval tenfold 7
check "7 seconds: revocation-check.sh exits 2" "$(is "$status" 2)"
check "7 seconds: the refusal names the two intervals" "$(contains "$out" "refused: REVOCATION_CHECK_SCALAR_SECONDS must be 8 or 6, not '7'")"
run_with_interval airlock 6
check "airlock mode: the interval is refused" "$(contains "$out" "refused: REVOCATION_CHECK_SCALAR_SECONDS is an input of tenfold mode alone")"
production_inputs=(CIPHER_CHECK_API_URL CIPHER_CHECK_PROXY_URL CIPHER_CHECK_SESSION_DIR CIPHER_CHECK_SECRET CIPHER_MONITORING_PROJECT CIPHER_MONITORING_FILTER)
for input in "${production_inputs[@]}"; do export "$input=example"; done
run_with_interval production 6
unset "${production_inputs[@]}"
check "production mode: the interval is refused" "$(contains "$out" "refused: REVOCATION_CHECK_SCALAR_SECONDS is an input of tenfold mode alone")"
for interval in 6 8 ""; do
  run_with_interval tenfold "$interval"
  check "interval '$interval': the check passes to the next input's refusal" "$(contains "$out" "refused: set CIPHER_BINARY")"
done

echo "case: the number of tokens is a whole number, in loss mode alone"
run_with_tokens() {
  status=0
  out=$(
    unset CIPHER_BINARY REVOCATION_CHECK_CONTROL REVOCATION_CHECK_RUN_SECONDS REVOCATION_CHECK_SCALAR_SECONDS
    REVOCATION_CHECK_TOKENS="$2" PATH="$tool_bin" "$BASH" "$here/revocation-check.sh" "$1" 2>&1
  ) || status=$?
}
for tokens in 0 many; do
  run_with_tokens loss "$tokens"
  check "$tokens tokens: revocation-check.sh exits 2" "$(is "$status" 2)"
  check "$tokens tokens: the refusal names the input" "$(contains "$out" "refused: REVOCATION_CHECK_TOKENS must be a whole number of tokens, not '$tokens'")"
done
run_with_tokens tenfold 200
check "tenfold mode: the number of tokens is refused" "$(contains "$out" "refused: REVOCATION_CHECK_TOKENS is an input of loss mode alone")"
for tokens in 200 ""; do
  run_with_tokens loss "$tokens"
  check "tokens '$tokens': the check passes to the next input's refusal" "$(contains "$out" "refused: set CIPHER_BINARY")"
done

echo "case: the number of ended pods and accounts is at most 200000, in tenfold mode alone, and its control needs one"
printf '#!/bin/sh\nexit 0\n' >"$tool_bin/patch"
chmod +x "$tool_bin/patch"
run_with_ended_rows() {
  status=0
  out=$(
    unset CIPHER_BINARY REVOCATION_CHECK_RUN_SECONDS REVOCATION_CHECK_SCALAR_SECONDS REVOCATION_CHECK_TOKENS
    REVOCATION_CHECK_ENDED_ROWS="$2" REVOCATION_CHECK_CONTROL="${3:-}" PATH="$tool_bin" "$BASH" "$here/revocation-check.sh" "$1" 2>&1
  ) || status=$?
}
for rows in 200001 1000000 007 many; do
  run_with_ended_rows tenfold "$rows"
  check "$rows ended rows: revocation-check.sh exits 2" "$(is "$status" 2)"
  check "$rows ended rows: the refusal names the input" "$(contains "$out" "refused: REVOCATION_CHECK_ENDED_ROWS must be a whole number from 0 to 200000, not '$rows'")"
done
run_with_ended_rows loss 1000
check "loss mode: the number of ended rows is refused" "$(contains "$out" "refused: REVOCATION_CHECK_ENDED_ROWS is an input of tenfold mode alone")"
for input in "${production_inputs[@]}"; do export "$input=example"; done
run_with_ended_rows production 1000
unset "${production_inputs[@]}"
check "production mode: the number of ended rows is refused" "$(contains "$out" "refused: REVOCATION_CHECK_ENDED_ROWS is an input of tenfold mode alone")"
for rows in "" 0; do
  run_with_ended_rows tenfold "$rows" ends-without-index
  check "ends-without-index with '$rows' ended rows: the refusal names the input" "$(contains "$out" "refused: the control ends-without-index needs REVOCATION_CHECK_ENDED_ROWS")"
done
for rows in "" 0 2000 200000; do
  run_with_ended_rows tenfold "$rows"
  check "ended rows '$rows': the check passes to the next input's refusal" "$(contains "$out" "refused: set CIPHER_BINARY")"
done
run_with_ended_rows tenfold 2000 ends-without-index
check "ends-without-index with ended rows: the check passes to the next input's refusal" "$(contains "$out" "refused: set CIPHER_BINARY")"

summary "revocation-check.sh selected module inputs and diagnostics"
