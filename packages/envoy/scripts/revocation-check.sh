#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup and stop_child are invoked by the traps
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ENVOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
REPO_ROOT="$(cd "$ENVOY_DIR/../.." && pwd)"
PROBE_SOURCE="$SCRIPT_DIR/testdata/revocation-probe"
HOLDER_SOURCE="$ENVOY_DIR/cmd/cipherd/testdata/released-scalar-client/main.go"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-overlay.sh
. "$SCRIPT_DIR/lib/go-overlay.sh"
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/target-go.sh
. "$REPO_ROOT/scripts/e2e/lib/target-go.sh"

usage() {
  echo "usage: bash scripts/revocation-check.sh tokens|airlock|tenfold|loss|production|production-proof, with its inputs in variables (see scripts/README.md)" >&2
  exit 2
}
refuse() {
  echo "revocation-check: refused: $*" >&2
  exit 2
}

probe_tests() {
  local status=0
  FAILED_TESTS=""
  (cd "$ENVOY_DIR" && go test -tags testhooks -count=1 ./scripts/testdata/revocation-probe) >"$1" 2>&1 || status=$?
  [ "$status" -ne 0 ] || return 0
  FAILED_TESTS="$(sed -n 's/^[[:space:]]*--- FAIL: \([^[:space:]]*\).*/\1/p' "$1" | paste -sd, -)"
  [ -n "$FAILED_TESTS" ] || FAILED_TESTS="none named: go test exited $status, so the package did not build or its test binary did not finish"
  return 1
}

production() {
  local name work status=0 bound="${REVOCATION_CHECK_RUN_SECONDS:-900}"
  for name in CIPHER_CHECK_API_URL CIPHER_CHECK_PROXY_URL CIPHER_CHECK_SESSION_DIR CIPHER_CHECK_SECRET \
    CIPHER_MONITORING_PROJECT CIPHER_MONITORING_FILTER; do
    [ -n "${!name:-}" ] || refuse "set $name for production mode"
  done
  [ -z "${REVOCATION_CHECK_CONTROL:-}" ] || refuse "production mode takes no negative control"
  [ -z "${REVOCATION_CHECK_SCALAR_SECONDS:-}" ] || refuse "REVOCATION_CHECK_SCALAR_SECONDS is an input of tenfold mode alone"
  [ -z "${REVOCATION_CHECK_TOKENS:-}" ] || refuse "REVOCATION_CHECK_TOKENS is an input of loss mode alone"
  [ -z "${REVOCATION_CHECK_ENDED_ROWS:-}" ] || refuse "REVOCATION_CHECK_ENDED_ROWS is an input of tenfold mode alone"
  [ -n "${REVOCATION_CHECK_SUMMARY:-}" ] || refuse "set REVOCATION_CHECK_SUMMARY"
  [ ! -s "$REVOCATION_CHECK_SUMMARY" ] || refuse "REVOCATION_CHECK_SUMMARY already holds rows"
  [ -n "${TMPDIR:-}" ] && [ -d "$TMPDIR" ] || refuse "set TMPDIR to a directory for the build"
  [[ "$bound" =~ ^[1-9][0-9]*$ ]] || refuse "REVOCATION_CHECK_RUN_SECONDS must be a whole number of seconds"
  for name in go timeout; do
    command -v "$name" >/dev/null || refuse "$name is required on PATH"
  done
  work="$(mktemp -d "$TMPDIR/revocation-production.XXXXXX")"
  chmod 700 "$work"
  trap 'rm -rf -- "$work"' EXIT
  echo "revocation-check: running the probe's own tests..." >&2
  if ! probe_tests "$work/probe-tests.log"; then
    cat -- "$work/probe-tests.log" >&2
    echo "revocation-check: the probe's own tests failed: $FAILED_TESTS" >&2
    exit 1
  fi
  (cd "$ENVOY_DIR" && go build -p=1 -o "$work/revocation-probe" ./scripts/testdata/revocation-probe) || exit 1
  timeout --signal=TERM --kill-after=30s "$bound" "$work/revocation-probe" production \
    --dir "$work" --summary "$REVOCATION_CHECK_SUMMARY" || status=$?
  rm -rf -- "$work"
  trap - EXIT
  exit "$status"
}

[ "$#" -eq 1 ] || usage
MODE="$1"
CONTROL="${REVOCATION_CHECK_CONTROL:-}"
if [ "$MODE" = production ]; then
  production
fi
case "$MODE" in
tokens)
  CONTROLS="receipt-validity json-jws edge-gate-verify edge-trust-hint bucket-moves-back"
  ROLES=(candidate baseline)
  EDGE_ROLE=candidate
  RUN_DEFAULT=2400
  ;;
airlock)
  CONTROLS="baseline header-shim watch-16s"
  ROLES=(candidate)
  EDGE_ROLE=""
  RUN_DEFAULT=1500
  ;;
tenfold)
  CONTROLS="receipt-validity shared-bucket undercounted-peak short-steady introspect-503 introspect-timeout ends-without-index"
  ROLES=(candidate-a candidate-b)
  EDGE_ROLE=""
  RUN_DEFAULT=3600
  ;;
loss)
  CONTROLS=""
  ROLES=(candidate-a candidate-b)
  EDGE_ROLE=""
  RUN_DEFAULT=3600
  ;;
production-proof)
  CONTROLS="baseline"
  ROLES=(candidate)
  EDGE_ROLE=""
  RUN_DEFAULT=1200
  ;;
*) usage ;;
esac
EDGE_URL=http://edge.broker.example
EDGE_MACHINE_LOGIN_URL=http://dispatch.edge.broker.example/credentials/machine
if [ -n "$CONTROL" ] && [[ " $CONTROLS " != *" $CONTROL "* ]]; then
  refuse "REVOCATION_CHECK_CONTROL=$CONTROL is no control of $MODE mode; its controls are: $CONTROLS"
fi
RUN_SECONDS="${REVOCATION_CHECK_RUN_SECONDS:-$RUN_DEFAULT}"
[[ "$RUN_SECONDS" =~ ^[1-9][0-9]*$ ]] || refuse "REVOCATION_CHECK_RUN_SECONDS must be a whole number of seconds, not '$RUN_SECONDS'"
SCALAR_SECONDS="${REVOCATION_CHECK_SCALAR_SECONDS:-}"
[ -z "$SCALAR_SECONDS" ] || [ "$MODE" = tenfold ] || refuse "REVOCATION_CHECK_SCALAR_SECONDS is an input of tenfold mode alone"
[[ "$SCALAR_SECONDS" =~ ^[68]?$ ]] || refuse "REVOCATION_CHECK_SCALAR_SECONDS must be 8 or 6, not '$SCALAR_SECONDS'"
TOKENS="${REVOCATION_CHECK_TOKENS:-}"
[ -z "$TOKENS" ] || [ "$MODE" = loss ] || refuse "REVOCATION_CHECK_TOKENS is an input of loss mode alone"
[[ "$TOKENS" =~ ^([1-9][0-9]*)?$ ]] || refuse "REVOCATION_CHECK_TOKENS must be a whole number of tokens, not '$TOKENS'"
ENDED_ROWS="${REVOCATION_CHECK_ENDED_ROWS:-}"
[ -z "$ENDED_ROWS" ] || [ "$MODE" = tenfold ] || refuse "REVOCATION_CHECK_ENDED_ROWS is an input of tenfold mode alone"
[[ "$ENDED_ROWS" =~ ^(0|[1-9][0-9]{0,5})?$ ]] && [ "${ENDED_ROWS:-0}" -le 200000 ] ||
  refuse "REVOCATION_CHECK_ENDED_ROWS must be a whole number from 0 to 200000, not '$ENDED_ROWS'"
[ "$CONTROL" != ends-without-index ] || [ "${ENDED_ROWS:-0}" -gt 0 ] ||
  refuse "the control ends-without-index needs REVOCATION_CHECK_ENDED_ROWS: a search of an empty table costs nothing"
NEEDS_BASELINE=false
if [ "$MODE" = tokens ] || [ "$CONTROL" = baseline ]; then
  NEEDS_BASELINE=true
fi

tools=(go git jq psql curl python3)
[ "$MODE" != tokens ] || tools+=(tar)
case "$CONTROL" in receipt-validity | shared-bucket | undercounted-peak | short-steady | watch-16s | json-jws | edge-gate-verify | edge-trust-hint | bucket-moves-back | ends-without-index) tools+=(patch) ;; esac
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || refuse "$tool is required on PATH"
done
python3 -c 'import sys; sys.exit(sys.version_info < (3, 9))' || refuse "python3 3.9 or later is required on PATH"
if [ -z "${TMPDIR:-}" ] || [ ! -d "$TMPDIR" ]; then
  refuse "set TMPDIR to a directory for the work directory"
fi

for name in CIPHER_BINARY CIPHER_COMMIT BROKER_TEST_DATABASE_URL REVOCATION_CHECK_SUMMARY; do
  [ -n "${!name:-}" ] || refuse "set $name (see scripts/README.md)"
done
ADMIN_URL="$BROKER_TEST_DATABASE_URL"
if ! [[ "$ADMIN_URL" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]; then
  refuse "BROKER_TEST_DATABASE_URL must be postgres://<user>@<host>:<port>/<database>"
fi
POSTGRES_SERVER="${BASH_REMATCH[1]}"
POSTGRES_QUERY="${BASH_REMATCH[3]:-}"

SUMMARY="$REVOCATION_CHECK_SUMMARY"
[ ! -s "$SUMMARY" ] || refuse "REVOCATION_CHECK_SUMMARY $SUMMARY already holds rows; give each run a path of its own"
summary_dir="$(dirname -- "$SUMMARY")"
[ -d "$summary_dir" ] && [ -w "$summary_dir" ] || refuse "REVOCATION_CHECK_SUMMARY's directory $summary_dir is not a writable directory"
SUMMARY="$(cd -- "$summary_dir" && pwd)/$(basename -- "$SUMMARY")"

commit_cipherd_path() {
  local commit="$1" tmp mod_rel mod_path
  if git -C "$REPO_ROOT" cat-file -e "$commit:packages/envoy/go.mod" 2>/dev/null; then
    mod_rel="packages/envoy/go.mod"
  elif git -C "$REPO_ROOT" cat-file -e "$commit:go.mod" 2>/dev/null; then
    mod_rel="go.mod"
  else
    return 1
  fi
  tmp="$(mktemp -d "$TMPDIR/revocation-mod.XXXXXX")" || return 1
  if ! git -C "$REPO_ROOT" show "$commit:$mod_rel" >"$tmp/go.mod" 2>/dev/null ||
    ! mod_path="$(GOWORK=off go mod edit -json "$tmp/go.mod" 2>/dev/null |
      jq -er '.Module.Path | select(type == "string" and length > 0) | select(explode | all(. >= 32 and (. < 127 or . > 159)))')"; then
    rm -rf -- "$tmp"
    return 1
  fi
  rm -rf -- "$tmp"
  if [ "$mod_rel" = "packages/envoy/go.mod" ]; then
    printf '%s/cmd/cipherd\n' "$mod_path"
  else
    printf '%s/packages/envoy/cmd/cipherd\n' "$mod_path"
  fi
}
CANDIDATE_IMPORT_PREFIX="$(target_go_prefix "$REPO_ROOT" packages/envoy)" ||
  refuse "Go could not determine this checkout's packages/envoy module path"
CANDIDATE_CMD_PATH="$CANDIDATE_IMPORT_PREFIX/cmd/cipherd"
identity_of() {
  local binary="$1" expected_path="${2:-}" info cmd_path mod_path stamped revision quoted_cmd quoted_mod quoted_expected
  RECORDED=""
  WHY=""
  if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
    WHY="is not an executable file"
    return 1
  fi
  if ! info="$(go version -m "$binary" 2>/dev/null)"; then
    WHY="holds no Go build information (go version -m reads none), so it is a stub and no build of cmd/cipherd"
    return 1
  fi
  cmd_path="$(awk 'NR > 1 && $1 == "path" { print $2; exit }' <<<"$info")"
  mod_path="$(awk 'NR > 1 && $1 == "mod" { print $2; exit }' <<<"$info")"
  printf -v quoted_cmd '%q' "${cmd_path:-another command}"
  printf -v quoted_mod '%q' "${mod_path:-none}"
  if [ -n "$expected_path" ]; then
    if [ "$cmd_path" != "$expected_path" ]; then
      printf -v quoted_expected '%q' "$expected_path"
      WHY="is a Go build of $quoted_cmd, not $quoted_expected"
      return 1
    fi
  else
    case "$mod_path:$cmd_path" in
      "github.com/sjawhar/envoy:github.com/sjawhar/envoy/cmd/cipherd" | \
      "github.com/cybermonklabs/legion:github.com/cybermonklabs/legion/packages/envoy/cmd/cipherd") ;;
      *)
        WHY="has unsupported Go build metadata (mod $quoted_mod, path $quoted_cmd), not a supported cmd/cipherd module layout"
        return 1
        ;;
    esac
  fi
  if grep -q 'vcs\.modified=true' <<<"$info"; then
    WHY="was built from a tree with changes (vcs.modified=true), so it is no build of the commit it names"
    return 1
  fi
  stamped="$(sed -n 's/.*main\.buildCommit=\([0-9a-f]\{40\}\).*/\1/p' <<<"$info")"
  revision="$(sed -n 's/^[[:space:]]*build[[:space:]]\{1,\}vcs\.revision=\([0-9a-f]\{40\}\)[[:space:]]*$/\1/p' <<<"$info")"
  stamped="${stamped%%$'\n'*}"
  revision="${revision%%$'\n'*}"
  if [ -n "$stamped" ] && [ -n "$revision" ] && [ "$stamped" != "$revision" ]; then
    WHY="records two commits, main.buildCommit $stamped and vcs.revision $revision"
    return 1
  fi
  RECORDED="${stamped:-$revision}"
  if [ -z "$RECORDED" ]; then
    WHY="records no commit (neither -X main.buildCommit nor vcs.revision), so nothing says which build it is"
    return 1
  fi
}
absolute() { printf '%s/%s\n' "$(cd -- "$(dirname -- "$1")" && pwd)" "$(basename -- "$1")"; }

candidate_sources_clean() {
  local mod_file directory changes
  local -a paths=(packages/envoy)
  mod_file="$(GOWORK=off go -C "$ENVOY_DIR" env GOMOD)" || return 1
  directory=${mod_file%/*}
  case "$directory" in
    "$REPO_ROOT") paths+=(go.mod go.sum) ;;
    "$ENVOY_DIR") ;;
    *) return 1 ;;
  esac
  changes="$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no -- "${paths[@]}")" || return 1
  [ -z "$changes" ]
}

[[ "$CIPHER_COMMIT" =~ ^[0-9a-f]{40}$ ]] || refuse "CIPHER_COMMIT must be a full 40-character commit sha, not '$CIPHER_COMMIT'"
identity_of "$CIPHER_BINARY" "$CANDIDATE_CMD_PATH" || refuse "CIPHER_BINARY $CIPHER_BINARY $WHY"
[ "$RECORDED" = "$CIPHER_COMMIT" ] || refuse "CIPHER_BINARY records commit $RECORDED, not CIPHER_COMMIT $CIPHER_COMMIT"
CANDIDATE_BINARY="$(absolute "$CIPHER_BINARY")"
checkout="$(git -C "$REPO_ROOT" rev-parse HEAD)"
[ "$checkout" = "$CIPHER_COMMIT" ] || refuse "this checkout is at $checkout, not CIPHER_COMMIT $CIPHER_COMMIT: the probe and the candidate's holder are built from it"
if ! candidate_sources_clean; then
  refuse "this checkout has changes in packages/envoy or its owning module pins, so a probe built from it is not $CIPHER_COMMIT's; commit or set them aside"
fi
BASELINE_BINARY=""
CIPHER_BASELINE_COMMIT="${CIPHER_BASELINE_COMMIT:-}"
if [ "$NEEDS_BASELINE" = true ]; then
  for name in CIPHER_BASELINE_BINARY CIPHER_BASELINE_COMMIT; do
    [ -n "${!name:-}" ] || refuse "set $name: $MODE mode (control ${CONTROL:-none}) runs the baseline broker"
  done
  [[ "$CIPHER_BASELINE_COMMIT" =~ ^[0-9a-f]{40}$ ]] || refuse "CIPHER_BASELINE_COMMIT must be a full 40-character commit sha, not '$CIPHER_BASELINE_COMMIT'"
  [ "$CIPHER_BASELINE_COMMIT" != "$CIPHER_COMMIT" ] || refuse "CIPHER_BASELINE_COMMIT is the candidate's commit $CIPHER_COMMIT, so every baseline row would compare the candidate with itself"
  BASELINE_CMD_PATH=""
  if [ "$MODE" = tokens ]; then
    git -C "$REPO_ROOT" cat-file -e "$CIPHER_BASELINE_COMMIT^{commit}" 2>/dev/null ||
      refuse "this checkout's history has no commit $CIPHER_BASELINE_COMMIT, which the baseline's holder is built from; fetch it"
    BASELINE_CMD_PATH="$(commit_cipherd_path "$CIPHER_BASELINE_COMMIT")" ||
      refuse "could not derive cmd/cipherd package path from baseline commit $CIPHER_BASELINE_COMMIT"
  fi
  identity_of "$CIPHER_BASELINE_BINARY" "$BASELINE_CMD_PATH" || refuse "CIPHER_BASELINE_BINARY $CIPHER_BASELINE_BINARY $WHY"
  [ "$RECORDED" = "$CIPHER_BASELINE_COMMIT" ] || refuse "CIPHER_BASELINE_BINARY records commit $RECORDED, not CIPHER_BASELINE_COMMIT $CIPHER_BASELINE_COMMIT"
  BASELINE_BINARY="$(absolute "$CIPHER_BASELINE_BINARY")"
fi
echo "revocation-check: $MODE mode${CONTROL:+, control $CONTROL}: candidate $CIPHER_COMMIT ($CANDIDATE_BINARY)${BASELINE_BINARY:+, baseline $CIPHER_BASELINE_COMMIT ($BASELINE_BINARY)}" >&2

WORK="$(mktemp -d "$TMPDIR/revocation-check.XXXXXX")"
chmod 700 "$WORK"
BIN="$WORK/bin"
SRC="$WORK/src"
PROBE_DIR="$WORK/probe"
mkdir -m 700 "$BIN" "$SRC" "$PROBE_DIR"
RUN_SUFFIX="$(printf '%s' "${WORK##*.}" | tr '[:upper:]' '[:lower:]')"
PROBE_PID=""
declare -A ROLE_BINARY ROLE_IDENTITY ROLE_DATABASE ROLE_DATABASE_URL ROLE_CLOCK BROKER_PID BROKER_LOG DIED
CREATED_DATABASES=()
PASSED=false

server_psql() { pg_url_run "$1" psql "${@:2}"; }
admin_psql() { server_psql "$ADMIN_URL" -v ON_ERROR_STOP=1 -q "$@"; }

stop_child() {
  local waited=0
  [ -n "$2" ] || return 0
  if kill -0 "$2" 2>/dev/null; then
    kill -TERM "$2" 2>/dev/null || true
    while kill -0 "$2" 2>/dev/null && [ "$waited" -lt $(($3 * 10)) ]; do
      sleep 0.1
      waited=$((waited + 1))
    done
    if kill -0 "$2" 2>/dev/null; then
      echo "revocation-check: $1 (pid $2) did not stop within $3 s of its SIGTERM; killing it" >&2
      kill -KILL "$2" 2>/dev/null || true
    fi
  fi
  wait "$2" 2>/dev/null || true
  return 0
}

cleanup_running=false
cleanup() {
  local rc="$1" role database
  if [ "$cleanup_running" = true ]; then
    return 0
  fi
  cleanup_running=true
  trap - EXIT
  trap '' HUP INT TERM PIPE
  set +e
  stop_child probe "$PROBE_PID" 30
  for role in "${!BROKER_PID[@]}"; do
    stop_child "the $role broker" "${BROKER_PID[$role]}" 15
  done
  for database in "${CREATED_DATABASES[@]}"; do
    if ! admin_psql -c "drop database if exists $database with (force);" >/dev/null 2>&1; then
      echo "revocation-check: could not drop this run's database $database; drop it by hand" >&2
    fi
  done
  rm -rf -- "$BIN" "$SRC"
  if [ "$PASSED" = true ]; then
    rm -rf -- "$WORK"
  else
    echo "revocation-check: logs kept in $WORK" >&2
  fi
  exit "$rc"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

row() {
  jq -nc --arg mode "$MODE" --arg row "$1" --argjson pass "$2" --arg expected "$3" --arg observed "$4" \
    --arg control "$CONTROL" --arg at "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" --argjson detail "${5:-null}" \
    '{mode: $mode, row: $row, pass: $pass, expected: $expected, observed: $observed, control: $control, at: $at, detail: $detail}
      | if .control == "" then del(.control) else . end | if .detail == null then del(.detail) else . end' >>"$SUMMARY"
  if [ "$2" = true ]; then
    echo "PASS $1: $4"
  else
    echo "FAIL $1: $4 (expected: $3)"
  fi
}
stack_failed() {
  row "$MODE.stack" false "the builds, databases and brokers of the mode are in place" "$1"
  exit 1
}

echo "revocation-check: running the probe's own tests..." >&2
probe_tests_expected="the probe's own unit tests pass: go test -tags testhooks -count=1 ./scripts/testdata/revocation-probe, from packages/envoy"
if probe_tests "$WORK/probe-tests.log"; then
  row "$MODE.probe-tests" true "$probe_tests_expected" "$(tail -n 1 "$WORK/probe-tests.log")"
else
  row "$MODE.probe-tests" false "$probe_tests_expected" "failed: $FAILED_TESTS; their output is in $WORK/probe-tests.log"
  exit 1
fi

control_overlay() {
  patch_overlay "$REPO_ROOT" "$PROBE_SOURCE/controls/$1.patch" "$SRC/$1" &&
    jq -e '.Replace != {}' "$SRC/$1/overlay.json" >/dev/null
}

echo "revocation-check: building the probe from this checkout..." >&2
probe_flags=()
probe_ldflags="-X main.buildCommit=$checkout"
case "$CONTROL" in
receipt-validity | undercounted-peak | short-steady)
  control_overlay "$CONTROL" ||
    stack_failed "controls/$CONTROL.patch does not apply to this checkout"
  probe_flags=(-overlay "$SRC/$CONTROL/overlay.json")
  ;;
esac
if [ "$CONTROL" = receipt-validity ]; then
  probe_ldflags+=" -X main.renewerValidity=receipt"
fi
(cd "$ENVOY_DIR" && go build "${probe_flags[@]}" -ldflags "$probe_ldflags" -o "$BIN/revocation-probe" ./scripts/testdata/revocation-probe) ||
  stack_failed "the probe did not build from this checkout"

if [ "$MODE" = loss ]; then
  echo "revocation-check: building dispatch, the listener and the program of the losses from this checkout..." >&2
  (cd "$ENVOY_DIR" && go build -o "$BIN/" ./cmd/dispatchd ./cmd/listener ./cmd/dispatch-loss-test) ||
    stack_failed "dispatch, the listener and the program of the losses did not build from this checkout"
fi

if [ "$MODE" = tokens ]; then
  echo "revocation-check: building the candidate's holder from this checkout and the baseline's from $CIPHER_BASELINE_COMMIT..." >&2
  (cd "$ENVOY_DIR" && go build -trimpath -ldflags "-X main.releaseCommit=$CIPHER_COMMIT -X main.releaseVersion=candidate" \
    -o "$BIN/candidate-holder" ./cmd/cipherd/testdata/released-scalar-client) ||
    stack_failed "the candidate's holder did not build from this checkout"
  mkdir "$SRC/baseline"
  baseline_paths=(packages/envoy)
  baseline_metadata=$(git -C "$REPO_ROOT" ls-tree --name-only "$CIPHER_BASELINE_COMMIT" -- go.mod go.sum) ||
    stack_failed "could not read the baseline's module metadata paths"
  while IFS= read -r path; do
    [ -z "$path" ] || baseline_paths+=("$path")
  done <<<"$baseline_metadata"
  git -C "$REPO_ROOT" archive "$CIPHER_BASELINE_COMMIT" "${baseline_paths[@]}" | tar -x -C "$SRC/baseline" ||
    stack_failed "the baseline's source and module metadata did not extract from $CIPHER_BASELINE_COMMIT"
  baseline_module="$SRC/baseline/packages/envoy"
  [ ! -e "$baseline_module/cmd/released-scalar-client-probe" ] ||
    stack_failed "the baseline already has cmd/released-scalar-client-probe, where its holder is built"
  mkdir "$baseline_module/cmd/released-scalar-client-probe"
  source_import="$CANDIDATE_IMPORT_PREFIX"
  target_import="$(GOTOOLCHAIN=auto target_go_prefix "$SRC/baseline" packages/envoy)" ||
    stack_failed "Go could not read the holder's baseline module identity"
  if [ "$source_import" = "$target_import" ]; then
    cp "$HOLDER_SOURCE" "$baseline_module/cmd/released-scalar-client-probe/main.go"
  else
    target_go_dir=$BIN
    target_go_rewrite "$source_import" "$target_import" "$HOLDER_SOURCE" "$baseline_module/cmd/released-scalar-client-probe/main.go" ||
      stack_failed "the baseline holder's imports could not be materialized"
  fi
  (cd "$baseline_module" && GOWORK=off GOTOOLCHAIN=auto go build -trimpath \
    -ldflags "-X main.releaseCommit=$CIPHER_BASELINE_COMMIT -X main.releaseVersion=baseline" \
    -o "$BIN/baseline-holder" ./cmd/released-scalar-client-probe) ||
    stack_failed "the baseline's holder did not build on $CIPHER_BASELINE_COMMIT's module"
fi

CANDIDATE_ROLE_BINARY="$CANDIDATE_BINARY"
CANDIDATE_ROLE_IDENTITY="$CIPHER_COMMIT"
WATCH_SOURCE="$ENVOY_DIR/internal/cipher/proxy/carried.go"
case "$CONTROL" in
shared-bucket)
  echo "revocation-check: building the shared-bucket control's broker from this checkout..." >&2
  control_overlay shared-bucket ||
    stack_failed "controls/shared-bucket.patch does not apply to this checkout's internal/cipher/api"
  (cd "$ENVOY_DIR" && go build -overlay "$SRC/shared-bucket/overlay.json" -ldflags "-X main.buildCommit=$CIPHER_COMMIT" \
    -o "$BIN/cipherd-shared-bucket" ./cmd/cipherd) ||
    stack_failed "the shared-bucket control's broker did not build from this checkout"
  CANDIDATE_ROLE_BINARY="$BIN/cipherd-shared-bucket"
  CANDIDATE_ROLE_IDENTITY="$CIPHER_COMMIT with controls/shared-bucket.patch"
  ;;
watch-16s)
  echo "revocation-check: building the watch-16s control's broker from this checkout..." >&2
  control_overlay watch-16s ||
    stack_failed "controls/watch-16s.patch does not apply to this checkout's internal/cipher/proxy"
  (cd "$ENVOY_DIR" && go build -overlay "$SRC/watch-16s/overlay.json" -ldflags "-X main.buildCommit=$CIPHER_COMMIT" \
    -o "$BIN/cipherd-watch-16s" ./cmd/cipherd) ||
    stack_failed "the watch-16s control's broker did not build from this checkout"
  CANDIDATE_ROLE_BINARY="$BIN/cipherd-watch-16s"
  CANDIDATE_ROLE_IDENTITY="$CIPHER_COMMIT with controls/watch-16s.patch"
  WATCH_SOURCE="$SRC/watch-16s/tree/packages/envoy/internal/cipher/proxy/carried.go"
  ;;
json-jws | edge-gate-verify | edge-trust-hint | bucket-moves-back | ends-without-index)
  echo "revocation-check: building the $CONTROL control's broker from this checkout..." >&2
  control_overlay "$CONTROL" ||
    stack_failed "controls/$CONTROL.patch does not apply to this checkout"
  (cd "$ENVOY_DIR" && go build -overlay "$SRC/$CONTROL/overlay.json" -ldflags "-X main.buildCommit=$CIPHER_COMMIT" \
    -o "$BIN/cipherd-$CONTROL" ./cmd/cipherd) ||
    stack_failed "the $CONTROL control's broker did not build from this checkout"
  CANDIDATE_ROLE_BINARY="$BIN/cipherd-$CONTROL"
  CANDIDATE_ROLE_IDENTITY="$CIPHER_COMMIT with controls/$CONTROL.patch"
  ;;
baseline)
  CANDIDATE_ROLE_BINARY="$BASELINE_BINARY"
  CANDIDATE_ROLE_IDENTITY="the baseline $CIPHER_BASELINE_COMMIT, in the candidate's place"
  ;;
esac
WATCH_INTERVAL=""
if [ "$MODE" = airlock ]; then
  WATCH_INTERVAL="$(sed -n 's/^const watchInterval = \([1-9][0-9]*\) \* time\.Second$/\1s/p' "$WATCH_SOURCE")"
  [[ "$WATCH_INTERVAL" =~ ^[1-9][0-9]*s$ ]] ||
    stack_failed "$WATCH_SOURCE states no 'const watchInterval = <n> * time.Second' for the airlock rows to phase on"
fi

CLOCK_FILE=""
if [ "$MODE" != airlock ] && [ "$MODE" != production-proof ]; then
  CLOCK_FILE="$WORK/introspection-clock-offset"
  printf '0s\n' >"$CLOCK_FILE"
fi
for role in "${ROLES[@]}"; do
  case "$role" in
  baseline)
    ROLE_BINARY[$role]="$BASELINE_BINARY"
    ROLE_IDENTITY[$role]="$CIPHER_BASELINE_COMMIT"
    ROLE_DATABASE[$role]="revocation_${MODE//-/_}_${RUN_SUFFIX}_baseline"
    ROLE_CLOCK[$role]=""
    ;;
  *)
    ROLE_BINARY[$role]="$CANDIDATE_ROLE_BINARY"
    ROLE_IDENTITY[$role]="$CANDIDATE_ROLE_IDENTITY"
    ROLE_DATABASE[$role]="revocation_${MODE//-/_}_${RUN_SUFFIX}_candidate"
    ROLE_CLOCK[$role]="$CLOCK_FILE"
    ;;
  esac
done

create_database() {
  local connected
  admin_psql -c "create database $1;" >/dev/null || return 1
  CREATED_DATABASES+=("$1")
  DATABASE_URL_OF="$POSTGRES_SERVER/$1$POSTGRES_QUERY"
  connected="$(server_psql "$DATABASE_URL_OF" -v ON_ERROR_STOP=1 -Atqc 'select current_database()')" || return 1
  [ "$connected" = "$1" ]
}
for role in "${ROLES[@]}"; do
  database="${ROLE_DATABASE[$role]}"
  for other in "${!ROLE_DATABASE_URL[@]}"; do
    if [ "${ROLE_DATABASE[$other]}" = "$database" ]; then
      ROLE_DATABASE_URL[$role]="${ROLE_DATABASE_URL[$other]}"
    fi
  done
  if [ -z "${ROLE_DATABASE_URL[$role]:-}" ]; then
    create_database "$database" ||
      stack_failed "the database $database was not created on $(pg_url_without_password "$POSTGRES_SERVER"), or its URL reaches another database (drop any dbname= from the server URL's query)"
    ROLE_DATABASE_URL[$role]="$DATABASE_URL_OF"
  fi
done
PROBE_ROLE="${ROLES[0]}"
DISPATCH_DATABASE_URL=""
if [ "$MODE" = loss ]; then
  create_database "revocation_loss_${RUN_SUFFIX}_dispatch" ||
    stack_failed "Dispatch's database was not created on $(pg_url_without_password "$POSTGRES_SERVER")"
  DISPATCH_DATABASE_URL="$DATABASE_URL_OF"
fi

roles_json="$(for role in "${ROLES[@]}"; do
  jq -nc --arg role "$role" --arg identity "${ROLE_IDENTITY[$role]}" --arg binary "${ROLE_BINARY[$role]}" \
    --arg database "${ROLE_DATABASE[$role]}" --arg clock "${ROLE_CLOCK[$role]}" \
    '{($role): {commit: $identity, binary: $binary, database: $database, introspection_clock_file: $clock}}'
done | jq -sc 'add')"
row "$MODE.identity" true \
  "the run names the candidate, the baseline and the control it is, each binary recording the commit the caller gave" \
  "candidate $CIPHER_COMMIT (CIPHER_BINARY's recorded commit and this checkout's HEAD)${BASELINE_BINARY:+; baseline $CIPHER_BASELINE_COMMIT (the recorded commit of CIPHER_BASELINE_BINARY)}; control ${CONTROL:-none}; roles $(jq -r 'to_entries | map("\(.key): \(.value.commit)") | join(", ")' <<<"$roles_json")" \
  "$(jq -nc --arg head "$CIPHER_COMMIT" --arg baseline "$CIPHER_BASELINE_COMMIT" --arg control "$CONTROL" --argjson roles "$roles_json" \
    --arg go "$(go env GOVERSION)" '{head: $head, baseline: $baseline, control: $control, roles: $roles, go: $go}')"

echo "revocation-check: starting the probe..." >&2
probe_args=("$MODE" --dir "$PROBE_DIR" --summary "$SUMMARY" --head "$CIPHER_COMMIT")
[ -z "$CONTROL" ] || probe_args+=(--control "$CONTROL")
[ "$NEEDS_BASELINE" = false ] || probe_args+=(--baseline "$CIPHER_BASELINE_COMMIT")
[ "$MODE" != airlock ] || probe_args+=(--watch-interval "$WATCH_INTERVAL")
[ -z "$SCALAR_SECONDS" ] || probe_args+=(--scalar-cycle "${SCALAR_SECONDS}s")
[ -z "$TOKENS" ] || probe_args+=(--tokens "$TOKENS")
[ -z "$ENDED_ROWS" ] || probe_args+=(--ended-rows "$ENDED_ROWS")
[ "$MODE" != loss ] || probe_args+=(--dispatch-binary "$BIN/dispatchd" --listener-binary "$BIN/listener" --loss-binary "$BIN/dispatch-loss-test")
if [ "$MODE" = tokens ]; then
  probe_args+=(--cipher-binary "$CANDIDATE_ROLE_BINARY" --candidate-holder "$BIN/candidate-holder" --baseline-holder "$BIN/baseline-holder")
fi
REVOCATION_PROBE_DATABASE_URL="${ROLE_DATABASE_URL[$PROBE_ROLE]}" REVOCATION_PROBE_ADMIN_DATABASE_URL="$ADMIN_URL" \
  REVOCATION_PROBE_DATABASE="${ROLE_DATABASE[$PROBE_ROLE]}" REVOCATION_PROBE_SCRIPT="$SCRIPT_DIR/revocation-check.sh" \
  REVOCATION_PROBE_DISPATCH_DATABASE_URL="$DISPATCH_DATABASE_URL" \
  "$BIN/revocation-probe" "${probe_args[@]}" 2>"$WORK/probe.log" &
PROBE_PID=$!
waited=0
until [ -e "$PROBE_DIR/ready" ]; do
  kill -0 "$PROBE_PID" 2>/dev/null || stack_failed "the probe exited before it wrote its brokers' settings; see $WORK/probe.log"
  [ "$waited" -lt 1200 ] || stack_failed "the probe wrote no ready mark within 120 s; see $WORK/probe.log"
  sleep 0.1
  waited=$((waited + 1))
done

settings_of() {
  local line
  [ -f "$PROBE_DIR/broker-$1.env" ] || return 1
  while IFS= read -r line || [ -n "$line" ]; do
    [ -z "$line" ] || [[ "$line" =~ ^BROKER_[A-Z0-9_]+= ]] || return 1
  done <"$PROBE_DIR/broker-$1.env"
}
start_broker() {
  local role="$1" dir="$WORK/broker-$1" name setting
  mkdir -m 700 "$dir" "$dir/home"
  BROKER_LOG[$role]="$dir/broker.log"
  (
    for name in $(compgen -e); do
      case "$name" in BROKER_* | KUBERNETES_* | CIPHER_* | REVOCATION_*) unset "$name" ;; esac
    done
    while IFS= read -r setting || [ -n "$setting" ]; do
      [ -z "$setting" ] || export "${setting?}"
    done <"$PROBE_DIR/broker-$role.env"
    export BROKER_DATABASE_URL="${ROLE_DATABASE_URL[$role]}" BROKER_LISTEN_ADDR=127.0.0.1:0 \
      BROKER_PUBLIC_URL=http://127.0.0.1:0 BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0 BROKER_DRAIN_SECONDS=0 \
      HOME="$dir/home"
    if [ -n "${ROLE_CLOCK[$role]}" ]; then
      export BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE="${ROLE_CLOCK[$role]}"
    fi
    if [ "$role" = "$EDGE_ROLE" ]; then
      export BROKER_EDGE_LISTEN_ADDR=127.0.0.1:0 BROKER_EDGE_URL="$EDGE_URL" BROKER_EDGE_MACHINE_LOGIN_URL="$EDGE_MACHINE_LOGIN_URL"
    fi
    exec "${ROLE_BINARY[$role]}"
  ) >"${BROKER_LOG[$role]}" 2>&1 &
  BROKER_PID[$role]=$!
}
await_logged() {
  local log="${BROKER_LOG[$1]}" waited=0
  LOGGED=""
  while :; do
    LOGGED="$(jq -Rnr --arg message "$2" '[inputs | fromjson? | objects | select(.message == $message) | .addr][0] // empty' "$log" 2>/dev/null || true)"
    [ -z "$LOGGED" ] || return 0
    if ! kill -0 "${BROKER_PID[$1]}" 2>/dev/null; then
      WHY="the $1 broker exited before it logged \"$2\"; see $log"
      return 1
    fi
    if [ "$waited" -ge $(($3 * 10)) ]; then
      WHY="the $1 broker logged no \"$2\" within $3 s; see $log"
      return 1
    fi
    sleep 0.1
    waited=$((waited + 1))
  done
}
await_health() {
  local waited=0
  until curl -sf --max-time 5 -o /dev/null "$2/healthz"; do
    if ! kill -0 "${BROKER_PID[$1]}" 2>/dev/null; then
      WHY="the $1 broker exited before /healthz answered 200; see ${BROKER_LOG[$1]}"
      return 1
    fi
    if [ "$waited" -ge 60 ]; then
      WHY="the $1 broker's /healthz did not answer 200 within 30 s; see ${BROKER_LOG[$1]}"
      return 1
    fi
    sleep 0.5
    waited=$((waited + 1))
  done
}

[ "$(find "$PROBE_DIR" -maxdepth 1 -name 'broker-*.env' | wc -l)" -eq "${#ROLES[@]}" ] ||
  stack_failed "the probe wrote settings for other roles than ${ROLES[*]}"
brokers_json="{}"
for role in "${ROLES[@]}"; do
  settings_of "$role" || stack_failed "the probe wrote no settings for the $role broker, or a line of them is no BROKER_ setting"
  echo "revocation-check: starting the $role broker (${ROLE_IDENTITY[$role]})..." >&2
  start_broker "$role"
  await_logged "$role" "broker listening" 180 || stack_failed "$WHY"
  url="http://$LOGGED"
  await_logged "$role" "broker metrics listening" 30 || stack_failed "$WHY"
  metrics="http://$LOGGED/metrics"
  proxy=""
  if [ "$MODE" = airlock ] || [ "$MODE" = production-proof ]; then
    await_logged "$role" "airlock proxy listening" 30 || stack_failed "$WHY"
    proxy="$LOGGED"
  fi
  edge="" edge_url="" edge_login_url=""
  if [ "$role" = "$EDGE_ROLE" ]; then
    await_logged "$role" "broker edge listening" 30 || stack_failed "$WHY"
    edge="http://$LOGGED" edge_url="$EDGE_URL" edge_login_url="$EDGE_MACHINE_LOGIN_URL"
  fi
  await_health "$role" "$url" || stack_failed "$WHY"
  brokers_json="$(jq -c --arg role "$role" --arg url "$url" --arg metrics "$metrics" --arg proxy "$proxy" \
    --arg edge "$edge" --arg edge_url "$edge_url" --arg edge_login_url "$edge_login_url" --argjson pid "${BROKER_PID[$role]}" \
    '. + {($role): {url: $url, metrics: $metrics, proxy: $proxy, pid: $pid, edge: $edge, edge_url: $edge_url, edge_machine_login_url: $edge_login_url}}' <<<"$brokers_json")"
done
jq -n --argjson brokers "$brokers_json" --arg clock "$CLOCK_FILE" '{brokers: $brokers, clock_offset_file: $clock}' \
  >"$PROBE_DIR/brokers.json.next"
mv "$PROBE_DIR/brokers.json.next" "$PROBE_DIR/brokers.json"
echo "revocation-check: the brokers are up; the probe runs the $MODE rows (at most $RUN_SECONDS s)..." >&2

started=$SECONDS
timed_out=false
note_exits() {
  local role
  for role in "${ROLES[@]}"; do
    if [ -z "${DIED[$role]:-}" ] && ! kill -0 "${BROKER_PID[$role]}" 2>/dev/null; then
      DIED[$role]=$((SECONDS - started))
      echo "revocation-check: the $role broker exited ${DIED[$role]} s into the run; see ${BROKER_LOG[$role]}" >&2
    fi
  done
}
while kill -0 "$PROBE_PID" 2>/dev/null; do
  note_exits
  if [ $((SECONDS - started)) -ge "$RUN_SECONDS" ]; then
    timed_out=true
    echo "revocation-check: the probe still runs after $RUN_SECONDS s; stopping it" >&2
    stop_child probe "$PROBE_PID" 30
    break
  fi
  sleep 1
done
probe_status=0
if [ "$timed_out" = true ]; then
  probe_status=124
else
  wait "$PROBE_PID" || probe_status=$?
fi
PROBE_PID=""
took=$((SECONDS - started))
note_exits
if [ "$timed_out" = true ]; then
  row "$MODE.run-bound" false "the probe's run ends within $RUN_SECONDS s" "the probe still ran after $RUN_SECONDS s and was stopped" \
    "$(jq -nc --argjson bound "$RUN_SECONDS" '{bound_seconds: $bound}')"
else
  row "$MODE.run-bound" true "the probe's run ends within $RUN_SECONDS s" "the probe ended after $took s, exit status $probe_status" \
    "$(jq -nc --argjson took "$took" --argjson status "$probe_status" '{seconds: $took, exit_status: $status}')"
fi
exited=""
for role in "${ROLES[@]}"; do
  [ -z "${DIED[$role]:-}" ] || exited="${exited:+$exited, }$role after ${DIED[$role]} s"
done
if [ -z "$exited" ]; then
  row "$MODE.brokers-lived" true "every broker process runs from its start to the probe's end" "${ROLES[*]} ran through the whole run"
else
  row "$MODE.brokers-lived" false "every broker process runs from its start to the probe's end" "exited during the run: $exited"
fi

failed_rows="$(jq -r 'select(.pass != true) | .row' "$SUMMARY" | sort -u | paste -sd, -)"
rows="$(jq -s 'length' "$SUMMARY")"
failed="$(jq -s 'map(select(.pass != true)) | length' "$SUMMARY")"
if [ "$probe_status" -eq 0 ] && [ "$failed" -eq 0 ]; then
  row "$MODE.verdict" true "every row passes" "$rows rows, none failed; the probe exited 0"
  PASSED=true
  echo "revocation-check $MODE: passed: $rows rows; summary $SUMMARY" >&2
  exit 0
fi
row "$MODE.verdict" false "every row passes" "$failed of $rows rows failed (${failed_rows:-none}); the probe exited $probe_status"
echo "revocation-check $MODE${CONTROL:+ (control $CONTROL)}: failed: ${failed_rows:-the probe exited $probe_status}; summary $SUMMARY" >&2
exit 1
