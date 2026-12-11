#!/usr/bin/env bash
# Run the real-process OpenAPI proof on a loopback PostgreSQL server with pgvector:
#   LEGION_TEST_PG_DSN=... bash scripts/e2e/dispatch-openapi-document.sh
# DISPATCH_BIN and ISSUER_BIN replace this checkout's builds. BASE_BIN replaces the base
# build; otherwise BASE_COMMIT overrides the merge base GitHub's anonymous compare reports.
# Needs Go, Python 3 and libpq; to build the base, also Git and tar, and for the default
# base, curl and jq. No container or credential is needed. The last line is the verdict.
set -eu

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
stage=prerequisites
work=''

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# fail names the step and its refusal before the trap writes the final verdict.
fail() { printf 'FAIL %s: %s\n' "$stage" "$*" >&2; exit 1; }

# finish removes the builds and keeps the test and compare logs on a failure.
finish() {
  local status=$1
  trap - EXIT
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work" || status=1
      [ "$status" -ne 0 ] || work=''
    else
      rm -rf -- "${work:?}/bin" "$work/base" "$work/tmp" || true
    fi
  fi
  run_verdict "$status" \
    "dispatch openapi document e2e: PASS in $((SECONDS - started))s: TestOpenAPIDocumentLive passed" \
    "dispatch openapi document e2e: FAIL at $stage after $((SECONDS - started))s${work:+ (logs: $work)}"
}
trap 'finish "$?"' EXIT

dsn=${LEGION_TEST_PG_DSN:-}
dispatch_bin=${DISPATCH_BIN:-}
base_bin=${BASE_BIN:-}
base_commit=${BASE_COMMIT:-}
issuer_bin=${ISSUER_BIN:-}

# The child tests get only their own Dispatch, Envoy and NATS settings. The loopback
# check must also see the same libpq host inputs as the test that connects to it.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | SERVED_ADDRESSES_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

for input in DISPATCH_BIN:"$dispatch_bin" BASE_BIN:"$base_bin" ISSUER_BIN:"$issuer_bin"; do
  value=${input#*:}
  if [ -n "$value" ] && { [ ! -f "$value" ] || [ ! -x "$value" ]; }; then
    fail "${input%%:*}=$value is not an executable file"
  fi
done
[ -n "$dsn" ] || fail 'LEGION_TEST_PG_DSN must name a loopback PostgreSQL server with pgvector'
tools=(go python3)
if [ -z "$base_bin" ]; then
  tools+=(git tar)
  [ -n "$base_commit" ] || tools+=(curl jq)
fi
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
db_host=''
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$dsn" 'the tests make and drop databases there' || fail "$db_host"

# absolute_bin resolves a validated override before go -C changes the tests' directory.
absolute_bin() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

# fetch_base_commit leaves a checkout that already has the commit untouched and preserves full history.
fetch_base_commit() {
  local sha=$1
  git -C "$root" cat-file -e "$sha^{commit}" 2>/dev/null || {
    if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
      git -C "$root" fetch --depth=1 origin "$sha"
    else
      git -C "$root" fetch origin "$sha"
    fi
  }
}

work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-openapi-document.XXXXXXXX")
work=$(cd "$work" && pwd)
mkdir -p "$work/bin" "$work/tmp"
if [ -z "$base_bin" ]; then
  stage='merge base'
  if [ -z "$base_commit" ]; then
    head=$(git -C "$root" rev-parse HEAD) || fail 'could not read HEAD'
    status=$(curl -sS --max-time 60 -o "$work/compare.json" -w '%{http_code}' \
      -H 'Accept: application/vnd.github+json' "https://api.github.com/repos/cybermonklabs/legion/compare/main...$head") ||
      fail "could not read GitHub's compare of main...$head"
    base_sha=$(merge_base_sha "$status" "$work/compare.json") || fail "GitHub's compare of main...$head gave no usable merge base"
    [ "$base_sha" != "$head" ] || fail "$head is its own merge base with main; use a branch head or set BASE_COMMIT or BASE_BIN"
    fetch_base_commit "$base_sha" || fail "could not fetch $base_sha from origin"
  else
    if ! base_sha=$(git -C "$root" rev-parse --verify --end-of-options "$base_commit^{commit}" 2>/dev/null); then
      [[ $base_commit =~ ^[0-9a-f]{40}$ ]] || fail "BASE_COMMIT '$base_commit' does not name a local commit or a full SHA"
      fetch_base_commit "$base_commit" || fail "could not fetch BASE_COMMIT $base_commit from origin"
      base_sha=$base_commit
    fi
  fi
  printf 'Base commit: %s\n' "$base_sha"
fi

stage=build
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/dispatchd-test
  go -C "$root/packages/envoy" build -tags testhooks -o "$dispatch_bin" ./cmd/dispatch || fail "the head's dispatchd-test did not build"
else
  dispatch_bin=$(absolute_bin "$dispatch_bin")
fi
if [ -z "$issuer_bin" ]; then
  issuer_bin=$work/bin/dev-oidc-issuer
  go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer || fail './cmd/dev-oidc-issuer did not build'
else
  issuer_bin=$(absolute_bin "$issuer_bin")
fi
if [ -z "$base_bin" ]; then
  mkdir -p "$work/base"
  (set -o pipefail; git -C "$root" archive "$base_sha" | tar -x -C "$work/base") || fail "could not take the tree of $base_sha"
  base_bin=$work/bin/envoy-dispatch-base
  # A base whose tree holds the testhooks tag is built with it, as dispatchd-test, and one from
  # before the tag with none (packages/envoy/scripts/build-dispatch-build.sh applies the same rule).
  base_tags=()
  if grep -qE '^//go:build (.*[^[:alnum:]_.])?testhooks([^[:alnum:]_.]|$)' "$work/base/packages/envoy/cmd/dispatch/"*.go; then
    base_tags=(-tags testhooks)
  fi
  go -C "$work/base/packages/envoy" build "${base_tags[@]}" -o "$base_bin" ./cmd/dispatch || fail "the base commit's ./cmd/dispatch did not build"
else
  base_bin=$(absolute_bin "$base_bin")
fi

stage=tests
log=$work/go-test.log
(set -o pipefail
  DISPATCH_TEST_DATABASE_URL="$dsn" \
    SERVED_ADDRESSES_E2E_DISPATCH_BIN="$dispatch_bin" \
    SERVED_ADDRESSES_E2E_BASE_BIN="$base_bin" \
    SERVED_ADDRESSES_E2E_ISSUER_BIN="$issuer_bin" \
    TMPDIR="$work/tmp" \
    go -C "$root/packages/envoy" test -tags e2e,testhooks -count=1 -v -run '^TestOpenAPIDocumentLive$' ./cmd/dispatch 2>&1 | tee "$log"
) || fail "go test or its log writer exited $?"
missing=$(go_tests_passed "$log" TestOpenAPIDocumentLive) || fail "$missing printed no --- PASS line"
run_end
