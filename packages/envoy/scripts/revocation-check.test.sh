#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
repo_root=$(cd -- "$here/../../.." && pwd -P)

# shellcheck source=bazel/sh/test-lib.sh
source "$repo_root/bazel/sh/test-lib.sh"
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

load_function() {
  local body
  body=$(sed -n "/^$1() {\$/,/^}\$/p" "$here/revocation-check.sh")
  if [ -z "$body" ]; then
    echo "FAIL: could not extract $1 from $here/revocation-check.sh" >&2
    exit 1
  fi
  eval "$body"
}

load_function envoy_import_prefix
load_function commit_cipherd_path
load_function identity_of
load_function candidate_sources_clean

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
  prefix=$(envoy_import_prefix "$root/packages/envoy") || status=$?
  check "$layout layout: envoy_import_prefix exits 0" "$(is "$status" 0)"
  check "$layout layout: envoy_import_prefix prints $expected_prefix" "$(is "$prefix" "$expected_prefix")"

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
out=$(envoy_import_prefix "$tree/packages/envoy") || status=$?
check "valid root go.mod: envoy_import_prefix exits 0" "$(is "$status" 0)"
check "valid root go.mod: envoy_import_prefix prints expected prefix" "$(is "$out" "example.test/root/packages/envoy")"

status=0
out=$(GOTOOLCHAIN=auto envoy_import_prefix "$tree/packages/envoy") || status=$?
check "valid root go.mod: GOTOOLCHAIN=auto envoy_import_prefix exits 0" "$(is "$status" 0)"
check "valid root go.mod: GOTOOLCHAIN=auto envoy_import_prefix prints expected prefix" "$(is "$out" "example.test/root/packages/envoy")"

for control in '\n' '\u0085'; do
  printf 'module "example.test/unsafe%spath"\n\ngo 1.24.0\n' "$control" >"$tree/go.mod"
  rev=$(git_commit_all "$tree" "unsafe-module")

  status=0
  out=$(commit_cipherd_path "$rev" 2>"$work/stderr") || status=$?
  check "control $control: commit_cipherd_path exits nonzero" "$(nonzero "$status")"
  check "control $control: commit_cipherd_path prints empty stdout" "$(is "$out" "")"

  status=0
  out=$(envoy_import_prefix "$tree/packages/envoy" 2>"$work/stderr") || status=$?
  check "control $control: envoy_import_prefix exits nonzero" "$(nonzero "$status")"
  check "control $control: envoy_import_prefix prints empty stdout" "$(is "$out" "")"
  check "control $control: envoy_import_prefix explains control bytes on stderr" "$(contains "$(cat "$work/stderr")" "control bytes")"

  status=0
  out=$(GOTOOLCHAIN=auto envoy_import_prefix "$tree/packages/envoy" 2>"$work/stderr") || status=$?
  check "control $control: GOTOOLCHAIN=auto envoy_import_prefix exits nonzero" "$(nonzero "$status")"
  check "control $control: GOTOOLCHAIN=auto envoy_import_prefix prints empty stdout" "$(is "$out" "")"
  check "control $control: GOTOOLCHAIN=auto envoy_import_prefix explains control bytes on stderr" "$(contains "$(cat "$work/stderr")" "control bytes")"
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

summary "revocation-check.sh selected module inputs and diagnostics"
