#!/usr/bin/env bash
# shellcheck disable=SC2317,SC2329 # cleanup and stop_child are invoked by the traps
# packages/envoy/scripts/revocation-check.sh
#
# Runtime scenarios against isolated cipherd processes on a test Postgres, and a client-only
# production check:
#
#   bash scripts/revocation-check.sh tokens
#   bash scripts/revocation-check.sh airlock
#   bash scripts/revocation-check.sh tenfold
#   bash scripts/revocation-check.sh production
#   bash scripts/revocation-check.sh production-proof
#
# Run it from packages/envoy on CI or an authorized build machine, never in a shared issue pod: it
# builds Go, and tenfold mode runs 2,712.5 validations a second for over two minutes.
#
# The scenarios are scripts/testdata/revocation-probe, a compiled probe this script builds from this
# checkout; it lives under testdata so that no Go-package inventory lists it. The probe serves the
# stand-ins: the module's test stand-ins for the cluster's and the sign-in's OIDC issuer, the GitHub
# App and the airlock's upstream, and its own Dispatch for the hold gate. It drives the brokers over
# HTTP with ciphertoken's Verifier, the module's production holder, and with its own renewer of
# POST /v1/oauth/introspect/batch on oauthwire's types. It re-implements no token verification and
# runs no package test. Tokens mode also runs two scalar holders, cmd/cipherd/testdata/
# released-scalar-client built from this checkout and from the baseline's own source.
#
# Before it builds the probe, in every mode, the script runs the probe's own unit tests from
# packages/envoy: go test -count=1 ./scripts/testdata/revocation-probe, which starts no broker and
# opens no database. A failure ends the run with exit 1 and a line that names each failed test.
#
# A run: refuse any input that is wrong, before anything is created; run the probe's own tests;
# build; create one database per broker role; start the probe, which writes each role's settings
# (broker-<role>.env) and a ready mark into its directory; start each role's broker with those
# settings, on loopback ports of the kernel's choice, and name them to the probe in brokers.json;
# wait for the probe, bounded; then stop every process, drop every database and remove the builds.
# The work directory is removed after a run that passed and kept, with every process's log, after
# one that did not.
#
# Tokens mode also gives its candidate broker the broker's edge (BROKER_EDGE_LISTEN_ADDR on a
# loopback port of the kernel's choice, BROKER_EDGE_URL http://edge.broker.example and
# BROKER_EDGE_MACHINE_LOGIN_URL http://dispatch.edge.broker.example/credentials/machine), reads its
# address from the broker's "broker edge listening" line and names it in brokers.json. The probe
# drives the edge's POST /v1/oauth/device_authorization with compact request objects signed for
# BROKER_EDGE_URL, each with a jti of its own, every request carrying X-Forwarded-For
# "<client>, 10.0.0.1" as the edge's load balancer writes it: tokens.edge.workspace-corrupt (11
# requests for a person of the Workspace, each signature corrupted, all 400 EDGE_WORKSPACE_LOGIN),
# tokens.edge.workspace-valid (11 valid ones refused the same way, then 10 outside-Workspace logins
# from the same client all served), tokens.edge.outside-forged (an outside-Workspace request with
# its signature corrupted, 400 REQUEST_INVALID from full verification) and
# tokens.edge.outside-valid (a valid one, 200 and one row more in each of credential_requests and
# oauth_device_codes). Each refusal must change no table of the candidate's database, which the
# probe reads in full right before and right after it (broker_serving, the serving clock's beat,
# by its row count alone).
#
# Inputs, all variables:
#   CIPHER_BINARY              the candidate cipherd: a Go build of cmd/cipherd that records its
#                              commit (-ldflags "-X main.buildCommit=<sha>", else vcs.revision) and
#                              was built from no changed tree. A stub, a file that is no such build,
#                              or one that records no commit, is refused.
#   CIPHER_COMMIT              the commit the caller says CIPHER_BINARY is. The binary's recorded
#                              commit and this checkout's HEAD must both be it, and packages/envoy
#                              must hold no change, since the probe and holders are built from here.
#   CIPHER_BASELINE_BINARY     the baseline cipherd, and the commit the caller says it is, held to
#   CIPHER_BASELINE_COMMIT     the same rules (tokens mode, and airlock's baseline control). It may
#                              not be CIPHER_COMMIT; tokens mode builds its holder from that commit,
#                              which this checkout's history must hold.
#   BROKER_TEST_DATABASE_URL   a dedicated test Postgres server,
#                              postgres://<user>[:<password>]@<host>:<port>/<database>, whose login
#                              may create and drop databases. It is never passed as an argument.
#   REVOCATION_CHECK_SUMMARY   the JSON-lines summary: a path that does not exist yet, or is empty.
#   REVOCATION_CHECK_CONTROL   optional: the negative control to run instead of the check (below).
#   REVOCATION_CHECK_RUN_SECONDS
#                              optional: the bound on the probe's run; tokens 2400, airlock 1500,
#                              tenfold 3600, production 900 and production-proof 1200 by default.
#   TMPDIR                     where the work directory is made.
#
# Production requires CIPHER_CHECK_API_URL, CIPHER_CHECK_PROXY_URL (the proxy's http:// origin,
# with its port), CIPHER_CHECK_SESSION_DIR (key.pem and enrollment of a dedicated, empty test
# enrollment), CIPHER_CHECK_SECRET (an automatically permitted GitHub-read profile),
# CIPHER_MONITORING_PROJECT and CIPHER_MONITORING_FILTER (the deployed resource selectors). Each
# missing input, and a proxy URL that names no port, is refused with exit 2 and its name. It also
# requires REVOCATION_CHECK_SUMMARY and TMPDIR, but no broker binary or database login. It starts
# no server and opens no database.
# CIPHER_CHECK_TARGET optionally narrows the profile to a GitHub account or repositories.
# CIPHER_CHECK_GITHUB_HOST and CIPHER_CHECK_GITHUB_PATH default to api.github.com and /rate_limit.
# Cloud Monitoring uses Google application default credentials. CIPHER_MONITORING_API_URL is an
# explicit stand-in override, with no private default; it receives no Google credential.
#
# Before merge, run production-proof in an isolated build Job with the same inputs as airlock
# mode. It starts that stack, then invokes this script's production mode with all inputs explicit
# and a local paginated Monitoring stand-in that reads the isolated broker's actual numeric
# samples. It also checks every missing-input refusal, and copies the production run's rows into
# its own summary. Expected exit: 0. With the baseline control and its binary inputs, expected
# exit: 1. See scripts/README.md for exact commands.
#
# The controls, each a run that must fail the rows named:
#   tokens   receipt-validity  the probe built with controls/receipt-validity.patch over
#                              internal/ciphertoken and -X main.renewerValidity=receipt: validity is
#                              counted from the answer's arrival; tokens.validity.delay-3s,
#                              tokens.validity.delay-4.9s and tokens.validity.exhausted.
#            json-jws          the candidate's broker, and the cipherd the probe runs issuer-keys
#                              with, built from this checkout with controls/json-jws.patch over
#                              internal/cipher/jws: the shared routine takes either JSON
#                              serialization (jose.ParseSigned); tokens.proof.json-refused, while
#                              tokens.proof.compact-accepted still passes.
#            edge-gate-verify  the candidate's broker and issuer-keys built as json-jws is, with
#                              controls/edge-gate-verify.patch over internal/cipher/record: the
#                              edge's gate reads the login hint only of a request object whose
#                              signature verifies (ClaimedLoginHint through verifiedRequest), so a
#                              corrupted Workspace request passes it and spends the address's
#                              bucket; tokens.edge.workspace-corrupt (and the burst
#                              tokens.edge.workspace-valid sends after it).
#            edge-trust-hint   the same, with controls/edge-trust-hint.patch over
#                              internal/cipher/api: the device handler opens a device authorization
#                              for any hint the gate reads, without verifying the request object;
#                              tokens.edge.outside-forged (and tokens.edge.outside-valid, whose
#                              login then writes no credential request).
#            bucket-moves-back  the candidate's broker and issuer-keys built as json-jws is, with
#                              controls/bucket-moves-back.patch over internal/ratelimit: a take or
#                              a change of rate stamped before a bucket's last update moves that
#                              update back to its own stamp, so the next take refills the time
#                              between the two a second time; tokens.bucket.bounded.
#   airlock  baseline          CIPHER_BASELINE_BINARY in the candidate's place; the airlock.mint.*,
#                              airlock.evict.* or airlock.etag.grant-isolation rows.
#            header-shim       the probe adds Cipher-Proxy-Values-Removed to every 407 that carries
#                              none, deleting nothing; airlock.evict.http1 and airlock.evict.http2
#                              (a removal header the value-entries gauge did not fall by) and
#                              airlock.evict.unknown-placeholder (a removal header on its 407).
#            watch-16s         the candidate's broker built from this checkout with
#                              controls/watch-16s.patch over internal/cipher/proxy, so its watch
#                              reads a carried call's grant every 16 s: phased the same way, the
#                              read after the revocation comes more than 15 s after its send;
#                              airlock.ws.revoked-closes.
#   tenfold  receipt-validity  as above; tenfold.*.revocation.scalar and tenfold.*.revocation.batch.
#            shared-bucket     both brokers built from this checkout with controls/shared-bucket.patch
#                              over internal/cipher/api, so token reads spend the shared 50/s
#                              account bucket; tenfold.*.scalar.completed and tenfold.*.no-capacity-429.
#            undercounted-peak  the probe built with controls/undercounted-peak.patch over
#                              internal/ciphertoken: each verifier's LivePeak counts half the
#                              tokens it holds live at once, below the probe's own floor;
#                              tenfold.capacity.
#            short-steady      the probe built with controls/short-steady.patch over its own
#                              tenfold.go: each steady phase is scheduled for 56 s, not 64;
#                              tenfold.report.
#            introspect-503    after the warm-up the probe answers every hundredth unaffected
#            introspect-timeout  introspection 503, or holds it past its deadline, with the offered
#                              schedule kept; tenfold.*.scalar.completed.
#
# Airlock mode's WebSocket rows phase each revocation on the candidate role's watch interval: the
# script reads watchInterval from internal/cipher/proxy/proxy.go in the source that role's broker
# is built from (this checkout's, which is CIPHER_COMMIT's, or the watch-16s patch's copy) and
# passes it to the probe as --watch-interval. The baseline control phases on this checkout's
# interval. Two of those rows hold or cancel a watch read with a lock in the run's own database,
# which the probe reaches through REVOCATION_PROBE_DATABASE_URL and checks by name first.
#
# Output: each row is one JSON object on a line of REVOCATION_CHECK_SUMMARY, {mode, row, pass,
# expected, observed, control (when one runs), at, detail (when there is any)}, and one PASS or FAIL
# line on standard output. In tokens, airlock, tenfold and production-proof mode this script writes
# <mode>.probe-tests, <mode>.identity, <mode>.run-bound, <mode>.brokers-lived and <mode>.verdict,
# and <mode>.stack when the stack cannot be set up; the probe writes the rest, and a FAIL for each of
# its rows it never reached. Production-proof's summary also holds the rows of the production run
# it starts, whose mode is production. In production mode this script writes no row: the probe
# writes every one (its production.* rows, production.setup when it stops early, and a FAIL for
# each row it never reached), and the work directory is removed after every run. It exits 0 when
# every row passed, 1 when one did not or the probe's own tests failed, and 2 when an input is
# refused; production mode exits 124 when its bound runs out. No line it or the probe writes holds
# a credential: tokens, proofs and stand-in secrets stay in files under the work directory,
# readable by their owner alone, and in the probe's memory.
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

usage() {
  echo "usage: bash scripts/revocation-check.sh tokens|airlock|tenfold|production|production-proof, with its inputs in variables (see the header)" >&2
  exit 2
}
refuse() {
  echo "revocation-check: refused: $*" >&2
  exit 2
}

# probe_tests LOG runs the probe's own unit tests from packages/envoy, which start no broker and
# open no database, with their output in LOG. When they fail it answers 1 and sets FAILED_TESTS to
# the names of the tests that failed, or to why it names none.
probe_tests() {
  local status=0
  FAILED_TESTS=""
  (cd "$ENVOY_DIR" && go test -count=1 ./scripts/testdata/revocation-probe) >"$1" 2>&1 || status=$?
  [ "$status" -ne 0 ] || return 0
  FAILED_TESTS="$(sed -n 's/^[[:space:]]*--- FAIL: \([^[:space:]]*\).*/\1/p' "$1" | paste -sd, -)"
  [ -n "$FAILED_TESTS" ] || FAILED_TESTS="none named: go test exited $status, so the package did not build or its test binary did not finish"
  return 1
}

# Production is a client-only path, separate from local database and server setup.
production() {
  local name work status=0 bound="${REVOCATION_CHECK_RUN_SECONDS:-900}"
  for name in CIPHER_CHECK_API_URL CIPHER_CHECK_PROXY_URL CIPHER_CHECK_SESSION_DIR CIPHER_CHECK_SECRET \
    CIPHER_MONITORING_PROJECT CIPHER_MONITORING_FILTER; do
    [ -n "${!name:-}" ] || refuse "set $name for production mode"
  done
  [ -z "${REVOCATION_CHECK_CONTROL:-}" ] || refuse "production mode takes no negative control"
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

# --- The mode, its control and its broker roles. ---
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
  CONTROLS="receipt-validity shared-bucket undercounted-peak short-steady introspect-503 introspect-timeout"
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
# The broker's edge, which tokens mode gives its candidate role alone for the edge rows, on a
# loopback port of the kernel's choice: BROKER_EDGE_URL is the address the rows' request objects
# name, on an origin other than BROKER_PUBLIC_URL's as config.Load requires, and
# BROKER_EDGE_MACHINE_LOGIN_URL the page its device authorizations name. Neither host is ever
# resolved: the probe sends to the edge listener's own address.
EDGE_URL=http://edge.broker.example
EDGE_MACHINE_LOGIN_URL=http://dispatch.edge.broker.example/credentials/machine
if [ -n "$CONTROL" ] && [[ " $CONTROLS " != *" $CONTROL "* ]]; then
  refuse "REVOCATION_CHECK_CONTROL=$CONTROL is no control of $MODE mode; its controls are: $CONTROLS"
fi
RUN_SECONDS="${REVOCATION_CHECK_RUN_SECONDS:-$RUN_DEFAULT}"
[[ "$RUN_SECONDS" =~ ^[1-9][0-9]*$ ]] || refuse "REVOCATION_CHECK_RUN_SECONDS must be a whole number of seconds, not '$RUN_SECONDS'"
NEEDS_BASELINE=false
if [ "$MODE" = tokens ] || [ "$CONTROL" = baseline ]; then
  NEEDS_BASELINE=true
fi

tools=(go git jq psql curl)
[ "$MODE" != tokens ] || tools+=(tar)
case "$CONTROL" in receipt-validity | shared-bucket | undercounted-peak | short-steady | watch-16s | json-jws | edge-gate-verify | edge-trust-hint | bucket-moves-back) tools+=(patch) ;; esac
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || refuse "$tool is required on PATH"
done
if [ -z "${TMPDIR:-}" ] || [ ! -d "$TMPDIR" ]; then
  refuse "set TMPDIR to a directory for the work directory"
fi

# --- Every input, checked before anything is created. ---
for name in CIPHER_BINARY CIPHER_COMMIT BROKER_TEST_DATABASE_URL REVOCATION_CHECK_SUMMARY; do
  [ -n "${!name:-}" ] || refuse "set $name (see the header)"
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

MODULE="$(sed -n 's/^module[[:space:]]\{1,\}\([^[:space:]]*\).*/\1/p' "$ENVOY_DIR/go.mod")"
# identity_of BINARY sets RECORDED to the commit BINARY's build records and answers 0, or sets WHY to
# why BINARY is refused and answers 1. The build must be MODULE's cmd/cipherd, from no changed tree,
# and name one commit: main.buildCommit, which the image build and dev-broker.sh stamp, else the
# vcs.revision Go records in a build from a checkout, and never two that differ.
identity_of() {
  local info stamped revision
  RECORDED=""
  WHY=""
  if [ ! -f "$1" ] || [ ! -x "$1" ]; then
    WHY="is not an executable file"
    return 1
  fi
  if ! info="$(go version -m "$1" 2>/dev/null)"; then
    WHY="holds no Go build information (go version -m reads none), so it is a stub and no build of cmd/cipherd"
    return 1
  fi
  if ! grep -Eq "^[[:space:]]+path[[:space:]]+$MODULE/cmd/cipherd[[:space:]]*\$" <<<"$info"; then
    WHY="is a Go build of another command, not $MODULE/cmd/cipherd"
    return 1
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

[[ "$CIPHER_COMMIT" =~ ^[0-9a-f]{40}$ ]] || refuse "CIPHER_COMMIT must be a full 40-character commit sha, not '$CIPHER_COMMIT'"
identity_of "$CIPHER_BINARY" || refuse "CIPHER_BINARY $CIPHER_BINARY $WHY"
[ "$RECORDED" = "$CIPHER_COMMIT" ] || refuse "CIPHER_BINARY records commit $RECORDED, not CIPHER_COMMIT $CIPHER_COMMIT"
CANDIDATE_BINARY="$(absolute "$CIPHER_BINARY")"
checkout="$(git -C "$REPO_ROOT" rev-parse HEAD)"
[ "$checkout" = "$CIPHER_COMMIT" ] || refuse "this checkout is at $checkout, not CIPHER_COMMIT $CIPHER_COMMIT: the probe and the candidate's holder are built from it"
if [ -n "$(git -C "$REPO_ROOT" status --porcelain --untracked-files=no -- packages/envoy)" ]; then
  refuse "this checkout has changes under packages/envoy, so a probe built from it is not $CIPHER_COMMIT's; commit or set them aside"
fi
BASELINE_BINARY=""
CIPHER_BASELINE_COMMIT="${CIPHER_BASELINE_COMMIT:-}"
if [ "$NEEDS_BASELINE" = true ]; then
  for name in CIPHER_BASELINE_BINARY CIPHER_BASELINE_COMMIT; do
    [ -n "${!name:-}" ] || refuse "set $name: $MODE mode (control ${CONTROL:-none}) runs the baseline broker"
  done
  [[ "$CIPHER_BASELINE_COMMIT" =~ ^[0-9a-f]{40}$ ]] || refuse "CIPHER_BASELINE_COMMIT must be a full 40-character commit sha, not '$CIPHER_BASELINE_COMMIT'"
  [ "$CIPHER_BASELINE_COMMIT" != "$CIPHER_COMMIT" ] || refuse "CIPHER_BASELINE_COMMIT is the candidate's commit $CIPHER_COMMIT, so every baseline row would compare the candidate with itself"
  identity_of "$CIPHER_BASELINE_BINARY" || refuse "CIPHER_BASELINE_BINARY $CIPHER_BASELINE_BINARY $WHY"
  [ "$RECORDED" = "$CIPHER_BASELINE_COMMIT" ] || refuse "CIPHER_BASELINE_BINARY records commit $RECORDED, not CIPHER_BASELINE_COMMIT $CIPHER_BASELINE_COMMIT"
  BASELINE_BINARY="$(absolute "$CIPHER_BASELINE_BINARY")"
  if [ "$MODE" = tokens ] && ! git -C "$REPO_ROOT" cat-file -e "$CIPHER_BASELINE_COMMIT^{commit}" 2>/dev/null; then
    refuse "this checkout's history has no commit $CIPHER_BASELINE_COMMIT, which the baseline's holder is built from; fetch it"
  fi
fi
echo "revocation-check: $MODE mode${CONTROL:+, control $CONTROL}: candidate $CIPHER_COMMIT ($CANDIDATE_BINARY)${BASELINE_BINARY:+, baseline $CIPHER_BASELINE_COMMIT ($BASELINE_BINARY)}" >&2

# --- The work directory, and the teardown every exit runs. ---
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

# stop_child NAME PID GRACE stops one process this script started: SIGTERM, up to GRACE seconds for
# it to exit, then SIGKILL.
stop_child() {
  local waited=0
  [ -n "$2" ] || return 0
  # Each kill and the wait may fail (the process already gone, or its exit status nonzero); under
  # set -e that would end the run before the rows after a timeout are written, so none may.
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

# cleanup stops the probe first, so that it writes its rows, then each broker, drops each database
# this run created, and exits with rc. A repeated signal does not cut it short.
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

# row ID PASS EXPECTED OBSERVED [DETAIL] appends one row to the summary, in the probe's form, and
# prints its line.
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
# stack_failed OBSERVED records that the stack could not be set up, and ends the run.
stack_failed() {
  row "$MODE.stack" false "the builds, databases and brokers of the mode are in place" "$1"
  exit 1
}

# --- The probe's own tests, then the builds: the probe, the holders and a control's broker. ---
# The probe's tests run on this checkout as it is, with no control's patch: they hold the probe's
# own predicates, which a control's run relies on as much as the check does.
echo "revocation-check: running the probe's own tests..." >&2
probe_tests_expected="the probe's own unit tests pass: go test -count=1 ./scripts/testdata/revocation-probe, from packages/envoy"
if probe_tests "$WORK/probe-tests.log"; then
  row "$MODE.probe-tests" true "$probe_tests_expected" "$(tail -n 1 "$WORK/probe-tests.log")"
else
  row "$MODE.probe-tests" false "$probe_tests_expected" "failed: $FAILED_TESTS; their output is in $WORK/probe-tests.log"
  exit 1
fi

# control_overlay NAME writes controls/NAME.patch's overlay under SRC/NAME (patch_overlay, as
# approve-check.sh builds its controls), so the checkout is never written, and answers non-zero
# when the patch does not apply or names no file, which would leave the control's build unchanged.
control_overlay() {
  patch_overlay "$REPO_ROOT" "$PROBE_SOURCE/controls/$1.patch" "$SRC/$1" &&
    jq -e '.Replace != {}' "$SRC/$1/overlay.json" >/dev/null
}

echo "revocation-check: building the probe from this checkout..." >&2
# The probe records the commit it is built from, this checkout's HEAD, which tenfold.report holds
# to the head and to each broker's own build.
probe_flags=()
probe_ldflags="-X main.buildCommit=$checkout"
# A control built into the probe: receipt-validity and undercounted-peak patch internal/ciphertoken,
# which the probe links, and short-steady the probe's own tenfold.go.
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

if [ "$MODE" = tokens ]; then
  echo "revocation-check: building the candidate's holder from this checkout and the baseline's from $CIPHER_BASELINE_COMMIT..." >&2
  (cd "$ENVOY_DIR" && go build -trimpath -ldflags "-X main.releaseCommit=$CIPHER_COMMIT -X main.releaseVersion=candidate" \
    -o "$BIN/candidate-holder" ./cmd/cipherd/testdata/released-scalar-client) ||
    stack_failed "the candidate's holder did not build from this checkout"
  # The baseline's holder is this checkout's driver of cmd/cipherd/testdata/released-scalar-client
  # on the baseline's own module, as build-released-scalar-client.sh builds a release's: the
  # Verifier it links is the baseline's. GOWORK=off keeps a workspace from substituting this
  # checkout's packages.
  mkdir "$SRC/baseline"
  git -C "$REPO_ROOT" archive "$CIPHER_BASELINE_COMMIT" packages/envoy | tar -x -C "$SRC/baseline" ||
    stack_failed "the baseline's source did not extract from $CIPHER_BASELINE_COMMIT"
  baseline_module="$SRC/baseline/packages/envoy"
  [ ! -e "$baseline_module/cmd/released-scalar-client-probe" ] ||
    stack_failed "the baseline already has cmd/released-scalar-client-probe, where its holder is built"
  mkdir "$baseline_module/cmd/released-scalar-client-probe"
  cp "$HOLDER_SOURCE" "$baseline_module/cmd/released-scalar-client-probe/main.go"
  (cd "$baseline_module" && GOWORK=off GOTOOLCHAIN=auto go build -trimpath \
    -ldflags "-X main.releaseCommit=$CIPHER_BASELINE_COMMIT -X main.releaseVersion=baseline" \
    -o "$BIN/baseline-holder" ./cmd/released-scalar-client-probe) ||
    stack_failed "the baseline's holder did not build on $CIPHER_BASELINE_COMMIT's module"
fi

CANDIDATE_ROLE_BINARY="$CANDIDATE_BINARY"
CANDIDATE_ROLE_IDENTITY="$CIPHER_COMMIT"
# The source of the candidate role's broker, whose watchInterval the airlock rows phase on.
WATCH_SOURCE="$ENVOY_DIR/internal/cipher/proxy/proxy.go"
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
  WATCH_SOURCE="$SRC/watch-16s/tree/packages/envoy/internal/cipher/proxy/proxy.go"
  ;;
json-jws | edge-gate-verify | edge-trust-hint | bucket-moves-back)
  # The candidate role's broker runs this build in CIPHER_BINARY's place, and so does the probe's
  # issuer-keys on its database (--cipher-binary below); the baseline broker and both holders are
  # the check's own. json-jws patches internal/cipher/jws, edge-gate-verify internal/cipher/record,
  # edge-trust-hint internal/cipher/api and bucket-moves-back internal/ratelimit.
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

# --- Each role's binary, database and clock. The candidate's introspection clock is the offset
# file the probe moves (BROKER_INTROSPECTION_TEST_CLOCK_OFFSET_FILE); a baseline broker has none. ---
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
    # Tenfold's two candidate processes share one database, as two replicas do.
    ROLE_DATABASE[$role]="revocation_${MODE//-/_}_${RUN_SUFFIX}_candidate"
    ROLE_CLOCK[$role]="$CLOCK_FILE"
    ;;
  esac
done

# create_database NAME creates NAME on the server, and sets DATABASE_URL_OF to its URL once a
# connection through that URL reaches it: a dbname= in the server URL's query would point the
# broker at a database this run neither created nor drops.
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

# --- The probe, then the brokers it wrote the settings of. ---
echo "revocation-check: starting the probe..." >&2
probe_args=("$MODE" --dir "$PROBE_DIR" --summary "$SUMMARY" --head "$CIPHER_COMMIT")
[ -z "$CONTROL" ] || probe_args+=(--control "$CONTROL")
[ "$NEEDS_BASELINE" = false ] || probe_args+=(--baseline "$CIPHER_BASELINE_COMMIT")
[ "$MODE" != airlock ] || probe_args+=(--watch-interval "$WATCH_INTERVAL")
if [ "$MODE" = tokens ]; then
  probe_args+=(--cipher-binary "$CANDIDATE_ROLE_BINARY" --candidate-holder "$BIN/candidate-holder" --baseline-holder "$BIN/baseline-holder")
fi
# The database settings reach the probe through its environment alone, never its arguments.
REVOCATION_PROBE_DATABASE_URL="${ROLE_DATABASE_URL[$PROBE_ROLE]}" REVOCATION_PROBE_ADMIN_DATABASE_URL="$ADMIN_URL" \
  REVOCATION_PROBE_DATABASE="${ROLE_DATABASE[$PROBE_ROLE]}" REVOCATION_PROBE_SCRIPT="$SCRIPT_DIR/revocation-check.sh" \
  "$BIN/revocation-probe" "${probe_args[@]}" 2>"$WORK/probe.log" &
PROBE_PID=$!
waited=0
until [ -e "$PROBE_DIR/ready" ]; do
  kill -0 "$PROBE_PID" 2>/dev/null || stack_failed "the probe exited before it wrote its brokers' settings; see $WORK/probe.log"
  [ "$waited" -lt 1200 ] || stack_failed "the probe wrote no ready mark within 120 s; see $WORK/probe.log"
  sleep 0.1
  waited=$((waited + 1))
done

# settings_of ROLE answers whether the probe wrote ROLE's settings, each line NAME=value of a
# BROKER_ setting and nothing else.
settings_of() {
  local line
  [ -f "$PROBE_DIR/broker-$1.env" ] || return 1
  while IFS= read -r line || [ -n "$line" ]; do
    [ -z "$line" ] || [[ "$line" =~ ^BROKER_[A-Z0-9_]+= ]] || return 1
  done <"$PROBE_DIR/broker-$1.env"
}
# start_broker ROLE starts ROLE's broker on loopback ports of the kernel's choice, in an
# environment of the probe's settings and this script's alone: no BROKER_, KUBERNETES_, CIPHER_ or
# REVOCATION_ variable of the caller's reaches it, so it starts as the local process it is.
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
# await_logged ROLE MESSAGE SECONDS sets LOGGED to the addr of ROLE's broker's first log line whose
# message is MESSAGE: the broker logs one only once its bind succeeded. It answers 1, with WHY,
# when the broker exits first or SECONDS pass.
await_logged() {
  local log="${BROKER_LOG[$1]}" waited=0
  LOGGED=""
  while :; do
    LOGGED="$(jq -Rnr --arg message "$2" '[inputs | fromjson? | select(.message == $message) | .addr][0] // empty' "$log" 2>/dev/null || true)"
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
# await_health ROLE URL waits, at most 30 s, for ROLE's broker to answer 200 on /healthz.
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
# One broker at a time, so that two on one database never migrate it at once.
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

# --- The run, bounded, watching that no broker exits under it. ---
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

# --- The verdict. ---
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
