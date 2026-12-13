#!/usr/bin/env bash
# Reusable real-process check for Dispatch lone-CR identifier refusals.
# Drives TestIdentifierRefusalsLive (packages/envoy/cmd/dispatch/identifier_refusals_e2e_test.go,
# build tag e2e) over real W (warning release), B (incorporated main control) and H (head) or
# unmodified P (production) envoy-dispatch processes, each with its own native envoy-listener,
# real NATS server, isolated Postgres database, dev-oidc-issuer sign-in and verified Dispatch
# listener identity.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<path>] [DISPATCH_COMMIT=<40-hex>] [DISPATCH_CLI=<bin/dispatch.ts>] \
#     [BASE_BIN=<path>] [BASE_COMMIT=<40-hex>] [BASE_CLI=<bin/dispatch.ts>] \
#     [WARNING_BIN=<path>] [WARNING_COMMIT=<40-hex>] [WARNING_CLI=<bin/dispatch.ts>] \
#     [LISTENER_BIN=<path>] [BASE_LISTENER_BIN=<path>] [WARNING_LISTENER_BIN=<path>] \
#     [ISSUER_BIN=<dev-oidc-issuer>] \
#     [WARNING_ONLY=1 | PRODUCTION_MODE=1] \
#     [IDENTIFIER_REFUSALS_GO_TEST_RUN=<anchored non-proof dev selector>] \
#     [IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT=<positive Go duration>] \
#     [IDENTIFIER_REFUSALS_EVIDENCE_DIR=<dir>] \
#     bash scripts/e2e/dispatch-identifier-refusals.sh
#
# Modes:
#   - Complete before-merge (default): requires W, B and H Dispatch/listener/CLI inputs.
#   - WARNING_ONLY=1: warning-prerequisite mode on W alone.
#   - PRODUCTION_MODE=1: runs unmodified current P labelled P.
#
# Missing required inputs fail before any test runs; no variable silently substitutes one mode
# or build role for another. Uses lib/loopback-dsn.sh, lib/go-tests-passed.sh and
# lib/run-verdict.sh; refuses any FAIL or SKIP line.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
tests=(TestIdentifierRefusalsLive)
compat_list_version="w-to-b-compatibility-list-md@v1"
default_warning_commit="6cece6d2631cdcae657df24b08c873a9acc6e08d"

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# Read all caller inputs before clearing inherited DISPATCH_*/ENVOY_*/NATS_* variables.
dispatch_bin=${DISPATCH_BIN:-}
dispatch_commit=${DISPATCH_COMMIT:-}
dispatch_cli=${DISPATCH_CLI:-}
base_bin=${BASE_BIN:-}
base_commit=${BASE_COMMIT:-}
base_cli=${BASE_CLI:-}
warning_bin=${WARNING_BIN:-}
warning_commit=${WARNING_COMMIT:-$default_warning_commit}
warning_cli=${WARNING_CLI:-}
listener_bin=${LISTENER_BIN:-}
base_listener_bin=${BASE_LISTENER_BIN:-}
warning_listener_bin=${WARNING_LISTENER_BIN:-}
issuer_bin=${ISSUER_BIN:-}
warning_only=${WARNING_ONLY:-0}
production_mode=${PRODUCTION_MODE:-0}
dev_selector=${IDENTIFIER_REFUSALS_GO_TEST_RUN:-}
go_test_timeout=${IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT:-}
evidence_dir=${IDENTIFIER_REFUSALS_EVIDENCE_DIR:-}
rt_second_root=${RT_SECOND_ROOT:-}

mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | IDENTIFIER_REFUSALS_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE)
      unset "$name"
      ;;
  esac
done

work=''
failed=''
skipped=''
passed_count=0
build_seconds=0
test_seconds=0

cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  if [ -n "$work" ]; then
    if [ -n "$evidence_dir" ] && [ -f "$work/manifest.json" ]; then
      mkdir -p "$evidence_dir"
      cp -f "$work/manifest.json" "$evidence_dir/manifest.json"
      [ -f "$work/go-test.log" ] && cp -f "$work/go-test.log" "$evidence_dir/go-test.log"
    fi
    if run_passed "$rc"; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin" "${work:?}/trees"
    fi
  fi
  run_verdict "$rc" \
    "dispatch identifier refusals e2e: PASS in $((SECONDS - started))s (build=${build_seconds}s test=${test_seconds}s): $passed_count subtests passed" \
    "dispatch identifier refusals e2e: FAIL at $check after $((SECONDS - started))s (build=${build_seconds}s test=${test_seconds}s)${failed:+, failing: $failed}${skipped:+, skipped: $skipped}${work:+ (logs: $work)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

is_full_sha() {
  [[ $1 =~ ^[0-9a-f]{40}$ ]]
}

abs_path() {
  printf '%s/%s' "$(cd "$(dirname "$1")" && pwd)" "$(basename "$1")"
}

file_sha256() {
  sha256sum "$1" | awk '{print $1}'
}

begin prerequisites
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "LEGION_TEST_PG_DSN is required (loopback PostgreSQL server)"

if [ "$warning_only" = "1" ] && [ "$production_mode" = "1" ]; then
  fail "WARNING_ONLY=1 and PRODUCTION_MODE=1 cannot be set together"
fi
mode="complete"
if [ "$warning_only" = "1" ]; then
  mode="warning-only"
elif [ "$production_mode" = "1" ]; then
  mode="production"
fi

if [ -z "$go_test_timeout" ]; then
  case "$mode" in
    warning-only) go_test_timeout="2h" ;;
    complete)     go_test_timeout="9h" ;;
    production)   go_test_timeout="4h" ;;
    *)            fail "unknown mode $mode" ;;
  esac
fi
if ! [[ $go_test_timeout =~ ^([0-9]+(h|m|s|ms))+$ ]] || ! [[ $go_test_timeout =~ [1-9] ]]; then
  fail "IDENTIFIER_REFUSALS_GO_TEST_TIMEOUT '$go_test_timeout' must be a positive Go duration (e.g. 2h, 90m, 7200s)"
fi

if [ -n "$dev_selector" ]; then
  note "NON-PROOF development selector active: IDENTIFIER_REFUSALS_GO_TEST_RUN=$dev_selector"
fi

for tool in go bun python3 git tar sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done

db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the tests create and drop isolated databases there" ||
  fail "$db_host"

for pair in \
  "DISPATCH_BIN:$dispatch_bin" \
  "BASE_BIN:$base_bin" \
  "WARNING_BIN:$warning_bin" \
  "LISTENER_BIN:$listener_bin" \
  "BASE_LISTENER_BIN:$base_listener_bin" \
  "WARNING_LISTENER_BIN:$warning_listener_bin" \
  "ISSUER_BIN:$issuer_bin"; do
  val=${pair#*:}
  if [ -n "$val" ]; then
    [ -x "$val" ] || fail "${pair%%:*}=$val is not an executable file"
  fi
done

for pair in "DISPATCH_CLI:$dispatch_cli" "BASE_CLI:$base_cli" "WARNING_CLI:$warning_cli"; do
  val=${pair#*:}
  if [ -n "$val" ]; then
    [ -r "$val" ] || fail "${pair%%:*}=$val is not a readable file"
  fi
done

checkout_head=$(git -C "$root" rev-parse HEAD 2>/dev/null) || fail "cannot read HEAD commit of $root"
is_full_sha "$checkout_head" || fail "checkout HEAD '$checkout_head' is not a 40-char commit SHA"

# Resolve commits strictly for the active mode without silent fallback.
if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  if [ -z "$dispatch_commit" ]; then
    [ -z "$dispatch_bin" ] || fail "DISPATCH_COMMIT is required when DISPATCH_BIN is supplied"
    dispatch_commit=$checkout_head
  fi
  is_full_sha "$dispatch_commit" || fail "DISPATCH_COMMIT '$dispatch_commit' is not a 40-char commit SHA"
fi

if [ "$mode" = "complete" ] || [ "$mode" = "warning-only" ]; then
  is_full_sha "$warning_commit" || fail "WARNING_COMMIT '$warning_commit' is not a 40-char commit SHA"
fi

base_equals_head_dev_mode=false
incorporated_main=""
if [ "$mode" = "complete" ]; then
  if [ -z "$base_commit" ]; then
    [ -z "$base_bin" ] || fail "BASE_COMMIT is required when BASE_BIN is supplied"
    if git -C "$root" rev-parse --verify "HEAD^2" >/dev/null 2>&1; then
      base_commit=$(git -C "$root" rev-parse "HEAD^1")
      incorporated_main=$base_commit
    elif mb=$(git -C "$root" merge-base origin/main HEAD 2>/dev/null) && [ "$mb" != "$checkout_head" ]; then
      base_commit=$mb
      incorporated_main=$mb
    elif [ -n "$dev_selector" ]; then
      base_commit=$checkout_head
      base_equals_head_dev_mode=true
      note "development selector mode with shallow single-parent checkout: setting BASE_COMMIT=HEAD ($base_commit)"
    else
      fail "BASE_COMMIT (H's exact incorporated main) or BASE_BIN+BASE_COMMIT is required in complete before-merge mode"
    fi
  else
    incorporated_main=$base_commit
  fi
  is_full_sha "$base_commit" || fail "BASE_COMMIT '$base_commit' is not a 40-char commit SHA"
fi

note "mode=$mode database_host=$db_host checkout_head=$checkout_head compat_list=$compat_list_version go_test_timeout=$go_test_timeout"
pass

begin build
build_start=$SECONDS
work=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-identifier-refusals.XXXXXXXX")
mkdir -p "$work/bin" "$work/trees" "$work/tmp"
note "work directory $work"

# resolve_tree ROLE COMMIT DEST sets resolved_tree and resolved_archive_sha.
resolved_tree=""
resolved_archive_sha=""
resolve_tree() {
  local role=$1 commit=$2 dest=$3
  resolved_tree=""
  resolved_archive_sha=""
  if [ "$commit" = "$checkout_head" ]; then
    resolved_tree=$root
    resolved_archive_sha="checkout:$commit"
    return 0
  fi
  if [ -n "$rt_second_root" ] && [ -d "$rt_second_root/.git" ]; then
    local second_head
    second_head=$(git -C "$rt_second_root" rev-parse HEAD 2>/dev/null || true)
    if [ "$second_head" = "$commit" ]; then
      resolved_tree=$rt_second_root
      resolved_archive_sha="rt-second-root:$commit"
      return 0
    fi
  fi
  if git -C "$root" cat-file -e "$commit^{commit}" 2>/dev/null; then
    mkdir -p "$dest"
    local archive="$work/trees/$role-$commit.tar"
    git -C "$root" archive --format=tar "$commit" -o "$archive" || fail "git archive failed for $role ($commit)"
    resolved_archive_sha=$(file_sha256 "$archive")
    tar -xf "$archive" -C "$dest" || fail "tar extract failed for $role ($commit)"
    rm -f "$archive"
    resolved_tree=$dest
    return 0
  fi
  fail "cannot locate commit $commit for role $role (not HEAD, not RT_SECOND_ROOT, not in local git history)"
}

build_dispatch_bin() {
  local tree=$1 commit=$2 out=$3
  local ldflags="-X main.buildCommit=$commit -X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
  go -C "$tree/packages/envoy" build -ldflags "$ldflags" -o "$out" ./cmd/dispatch ||
    fail "building ./cmd/dispatch from $commit failed"
}

build_listener_bin() {
  local tree=$1 commit=$2 out=$3
  local ldflags="-X github.com/sjawhar/envoy/internal/buildversion.commit=$commit"
  go -C "$tree/packages/envoy" build -ldflags "$ldflags" -o "$out" ./cmd/listener ||
    fail "building ./cmd/listener from $commit failed"
}

if [ -z "$issuer_bin" ]; then
  issuer_bin="$work/bin/dev-oidc-issuer"
  go -C "$root/packages/envoy" build -o "$issuer_bin" ./cmd/dev-oidc-issuer ||
    fail "building ./cmd/dev-oidc-issuer failed"
else
  issuer_bin=$(abs_path "$issuer_bin")
fi

w_archive_sha="" b_archive_sha="" h_archive_sha=""
w_tree="" b_tree="" h_tree=""

if [ "$mode" = "complete" ] || [ "$mode" = "production" ]; then
  if [ -z "$dispatch_bin" ] || [ -z "$listener_bin" ] || [ -z "$dispatch_cli" ]; then
    resolve_tree "head" "$dispatch_commit" "$work/trees/head"
    h_tree=$resolved_tree
    h_archive_sha=$resolved_archive_sha
  fi
  if [ -z "$dispatch_bin" ]; then
    dispatch_bin="$work/bin/envoy-dispatch-head"
    build_dispatch_bin "$h_tree" "$dispatch_commit" "$dispatch_bin"
  else
    dispatch_bin=$(abs_path "$dispatch_bin")
  fi
  if [ -z "$listener_bin" ]; then
    listener_bin="$work/bin/envoy-listener-head"
    build_listener_bin "$h_tree" "$dispatch_commit" "$listener_bin"
  else
    listener_bin=$(abs_path "$listener_bin")
  fi
  if [ -z "$dispatch_cli" ]; then
    dispatch_cli="$h_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$dispatch_cli" ] || fail "DISPATCH_CLI=$dispatch_cli is not readable"
  dispatch_cli=$(abs_path "$dispatch_cli")
fi

if [ "$mode" = "complete" ]; then
  if [ "$base_commit" = "$dispatch_commit" ] && [ -z "$base_bin" ] && [ -z "$base_listener_bin" ]; then
    b_tree=$h_tree
    b_archive_sha=$h_archive_sha
    base_bin="$work/bin/envoy-dispatch-base"
    base_listener_bin="$work/bin/envoy-listener-base"
    cp "$dispatch_bin" "$base_bin"
    cp "$listener_bin" "$base_listener_bin"
    [ -n "$base_cli" ] || base_cli=$dispatch_cli
  else
    if [ -z "$base_bin" ] || [ -z "$base_listener_bin" ] || [ -z "$base_cli" ]; then
      resolve_tree "base" "$base_commit" "$work/trees/base"
      b_tree=$resolved_tree
      b_archive_sha=$resolved_archive_sha
    fi
    if [ -z "$base_bin" ]; then
      base_bin="$work/bin/envoy-dispatch-base"
      build_dispatch_bin "$b_tree" "$base_commit" "$base_bin"
    else
      base_bin=$(abs_path "$base_bin")
    fi
    if [ -z "$base_listener_bin" ]; then
      base_listener_bin="$work/bin/envoy-listener-base"
      build_listener_bin "$b_tree" "$base_commit" "$base_listener_bin"
    else
      base_listener_bin=$(abs_path "$base_listener_bin")
    fi
    if [ -z "$base_cli" ]; then
      base_cli="$b_tree/packages/envoy-client/bin/dispatch.ts"
    fi
  fi
  [ -r "$base_cli" ] || fail "BASE_CLI=$base_cli is not readable"
  base_cli=$(abs_path "$base_cli")
fi

if [ "$mode" = "complete" ] || [ "$mode" = "warning-only" ]; then
  if [ -z "$warning_bin" ] || [ -z "$warning_listener_bin" ] || [ -z "$warning_cli" ]; then
    resolve_tree "warning" "$warning_commit" "$work/trees/warning"
    w_tree=$resolved_tree
    w_archive_sha=$resolved_archive_sha
  fi
  if [ -z "$warning_bin" ]; then
    warning_bin="$work/bin/envoy-dispatch-warning"
    build_dispatch_bin "$w_tree" "$warning_commit" "$warning_bin"
  else
    warning_bin=$(abs_path "$warning_bin")
  fi
  if [ -z "$warning_listener_bin" ]; then
    warning_listener_bin="$work/bin/envoy-listener-warning"
    build_listener_bin "$w_tree" "$warning_commit" "$warning_listener_bin"
  else
    warning_listener_bin=$(abs_path "$warning_listener_bin")
  fi
  if [ -z "$warning_cli" ]; then
    warning_cli="$w_tree/packages/envoy-client/bin/dispatch.ts"
  fi
  [ -r "$warning_cli" ] || fail "WARNING_CLI=$warning_cli is not readable"
  warning_cli=$(abs_path "$warning_cli")
fi

build_seconds=$((SECONDS - build_start))

# Write immutable build & input manifest.
manifest="$work/manifest.json"
python3 - "$manifest" \
  "$mode" "$compat_list_version" "$checkout_head" "$incorporated_main" "$dev_selector" "$base_equals_head_dev_mode" \
  "$warning_commit" "$warning_bin" "$warning_listener_bin" "$warning_cli" "$w_archive_sha" \
  "$base_commit" "$base_bin" "$base_listener_bin" "$base_cli" "$b_archive_sha" \
  "$dispatch_commit" "$dispatch_bin" "$listener_bin" "$dispatch_cli" "$h_archive_sha" \
  "$issuer_bin" "$build_seconds" "$go_test_timeout" <<'PY'
import hashlib, json, os, sys

def sha(path):
    if not path or not os.path.isfile(path):
        return ""
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 16), b""):
            h.update(chunk)
    return h.hexdigest()

(out, mode, compat, head, inc_main, dev_sel, base_eq_head,
 w_c, w_d, w_l, w_cli, w_arch,
 b_c, b_d, b_l, b_cli, b_arch,
 h_c, h_d, h_l, h_cli, h_arch,
 issuer, build_s, go_timeout) = sys.argv[1:]

def role_obj(commit, dbin, lbin, cli, arch):
    if not commit:
        return None
    return {
        "commit": commit,
        "archive_source": arch,
        "dispatch_bin": dbin,
        "dispatch_sha256": sha(dbin),
        "listener_bin": lbin,
        "listener_sha256": sha(lbin),
        "cli_path": cli,
        "cli_sha256": sha(cli),
    }

doc = {
    "mode": mode,
    "non_proof_dev_selector": dev_sel,
    "base_equals_head_dev_mode": base_eq_head == "true",
    "w_to_b_compatibility_list": compat,
    "checkout_head": head,
    "incorporated_main": inc_main,
    "build_seconds": int(build_s),
    "go_test_timeout": go_timeout,
    "issuer_sha256": sha(issuer),
    "roles": {
        "W": role_obj(w_c, w_d, w_l, w_cli, w_arch),
        "B": role_obj(b_c, b_d, b_l, b_cli, b_arch),
        "H_or_P": role_obj(h_c, h_d, h_l, h_cli, h_arch),
    },
}
with open(out, "w", encoding="utf-8") as f:
    json.dump(doc, f, indent=2, sort_keys=True)
    f.write("\n")
PY
note "build completed in ${build_seconds}s; manifest sha256=$(file_sha256 "$manifest")"
pass

begin tests
test_start=$SECONDS
log=$work/go-test.log
status=0
if [ -n "$dev_selector" ]; then
  run=$dev_selector
else
  run="^TestIdentifierRefusalsLive\$"
fi

(
  export_test_database_url() {
    local -
    set +x
    export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
  }
  export_test_database_url
  IDENTIFIER_REFUSALS_E2E_MODE="$mode" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_BIN="$dispatch_bin" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT="$dispatch_commit" \
    IDENTIFIER_REFUSALS_E2E_DISPATCH_CLI="$dispatch_cli" \
    IDENTIFIER_REFUSALS_E2E_BASE_BIN="$base_bin" \
    IDENTIFIER_REFUSALS_E2E_BASE_COMMIT="$base_commit" \
    IDENTIFIER_REFUSALS_E2E_BASE_CLI="$base_cli" \
    IDENTIFIER_REFUSALS_E2E_WARNING_BIN="$warning_bin" \
    IDENTIFIER_REFUSALS_E2E_WARNING_COMMIT="$warning_commit" \
    IDENTIFIER_REFUSALS_E2E_WARNING_CLI="$warning_cli" \
    IDENTIFIER_REFUSALS_E2E_LISTENER_BIN="$listener_bin" \
    IDENTIFIER_REFUSALS_E2E_BASE_LISTENER_BIN="$base_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_WARNING_LISTENER_BIN="$warning_listener_bin" \
    IDENTIFIER_REFUSALS_E2E_ISSUER_BIN="$issuer_bin" \
    IDENTIFIER_REFUSALS_E2E_EVIDENCE_DIR="${evidence_dir:-$work/evidence}" \
    IDENTIFIER_REFUSALS_E2E_MANIFEST="$manifest" \
    IDENTIFIER_REFUSALS_E2E_DEV_SELECTOR="$dev_selector" \
    TMPDIR="$work/tmp" \
    go -C "$root/packages/envoy" test -tags e2e -count=1 -v -timeout "$go_test_timeout" -run "$run" ./cmd/dispatch
) 2>&1 | tee "$log" || status=$?

test_seconds=$((SECONDS - test_start))
failed=$(sed -n 's/^ *--- FAIL: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
skipped=$(sed -n 's/^ *--- SKIP: \([^ ]*\) .*/\1/p' "$log" | paste -sd ' ' -)
passed_count=$(grep -c '^  *--- PASS: ' "$log" || true)

[ -z "$failed" ] || fail "tests failed (go test exited $status)"
[ -z "$skipped" ] || fail "subtests were skipped, so their steps were not proved"
missing=$(go_tests_passed "$log" "${tests[@]}") ||
  fail "$missing printed no --- PASS line (go test exited $status)"
[ "$status" -eq 0 ] || fail "go test exited $status with no subtest failed"
pass
run_end
