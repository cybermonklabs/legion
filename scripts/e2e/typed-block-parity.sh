#!/usr/bin/env bash
# The live proof that Dispatch's Go reader and the Proof editor's strict reader agree on every row
# of pmdoc's typed-block parity table
# (packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json). It builds the real
# envoy-dispatch from this checkout, runs it with dev sign-in against a PostgreSQL the caller names,
# and runs the driver beside this script (typed-block-parity.ts), which signs one person in through
# the dev sign-in route, uploads each row as one document with that person's session cookie, reads
# back the text the server stored, and reads the same markdown with the strict reader of this
# checkout (createHeadlessProof in packages/proof-editor/src/lib-headless.ts). A row agrees when
# the server stores it and the strict reader reads the row and the stored text as one tree, when
# both refuse it and the server's refusal holds the strict reader's reason, or when both refuse it
# at the typed-block nesting bound naming the same line. An `R1:` or `Mixed:` row, a typed block's
# opening that spaces or a tab end, agrees when the server answers it as the row's own Go answer
# (goRefusal) says: Dispatch reads that opening as no opening, as every build serving its database
# does, where the strict reader reads it as the same opening with nothing after it. The driver
# prints one line for each row and a count of each; any row that disagrees fails the run.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [DISPATCH_BIN=<envoy-dispatch>] \
#     [TYPED_BLOCK_PARITY_EVIDENCE_DIR=<directory>] \
#     bash scripts/e2e/typed-block-parity.sh
#
# DATABASE_URL is required, and the run refuses to start without it: it names a loopback PostgreSQL
# (127.0.0.1, localhost or ::1, as scripts/e2e/lib/loopback-dsn.py reads the DSN with libpq's own
# parser) whose `public` schema this run empties before the server migrates it, keeping the
# extensions that schema holds, and it leaves what the run wrote there for inspection.
# DISPATCH_BIN is optional and names a prebuilt envoy-dispatch; unset, the script builds
# ./cmd/dispatch from this checkout's packages/envoy. TYPED_BLOCK_PARITY_EVIDENCE_DIR is optional
# and names the directory that keeps the driver's record of every row (record.json) and the
# server's log (logs/dispatch.log), as .github/workflows/e2e.yaml sets it for its upload; unset,
# the run's work directory keeps them.
#
# The negative control is DISPATCH_BIN built from the commit this change starts from
# (17616270ea62af8d6fc3891802362c65b048f57e), whose server reads such an opening as the same
# opening with nothing after it. All 135 `R1:` rows and the one `Mixed:` row, 136 in all, print
# DISAGREE, and no other row does: that server stores the 128 R1 rows within the nesting bound
# whose opening opens a typed block, refuses the four R1 rows inside 32 typed blocks at that bound,
# refuses the three R1 rows whose opening continues a paragraph four columns in as an opening that
# continues a paragraph, and refuses the Mixed row with the footnote definition's reason, where
# each row's Go answer refuses it as a malformed directive ("typed block directives use
# :::name{...}; ..."), except the R1 row in a quote, which it stores. The run then exits 1
# (scripts/e2e/docs/typed-block-parity.md gives the commands).
#
# The server serves on a port the kernel chose, held from that choice until it serves on it
# (start_held, lib/rig.sh). The work directory, under TMPDIR, holds the binary, the port file and,
# with no evidence directory named, the record and the log: removed when the run passes or an
# evidence directory is named, kept (without the binary) and printed when it fails. The server is
# stopped on every exit.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup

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
# What lib/rig.sh reads of its caller: start_process and await_start log under $evidence/logs, the
# evidence directory's once the build step makes it.
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# DISPATCH_BIN is this script's input, read before the sweep below drops every DISPATCH_* variable.
dispatch_bin=${DISPATCH_BIN:-}
database_url=${DATABASE_URL:-}
evidence_dir=${TYPED_BLOCK_PARITY_EVIDENCE_DIR:-}

# A Legion pane exports the real listener (ENVOY_URL), the real Dispatch (DISPATCH_URL,
# DISPATCH_TOKEN_FILE) and an nkey for the real NATS; nothing this run starts inherits any of it.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them: require_loopback_dsn in
# scripts/e2e/lib/loopback-dsn.sh says why a caller of the loopback guard clears the three.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

# The work directory is made once the prerequisites hold, so a refused run leaves nothing behind.
work=''
dispatch_pid=''
dispatch_port=''

# cleanup stops the server and prints the run's last line through lib/run-verdict.sh, which exits
# with rc: the script's own status for EXIT, 128 plus the signal's number for INT and TERM. PASS
# needs rc 0 and run_end, the script's last statement, so a run that a HUP ended, whose EXIT trap
# reads 0, reads FAIL as an interrupted run does. The work directory goes with a pass, and with any
# run whose evidence directory is another.
cleanup() {
  local rc=$1
  trap - EXIT INT TERM
  set +e
  stop_pid "$dispatch_pid"
  if [ -n "$work" ]; then
    if run_passed "$rc" || [ "$evidence" != "$work" ]; then
      rm -rf "$work"
    else
      rm -rf "${work:?}/bin"
    fi
  fi
  run_verdict "$rc" \
    "typed block parity e2e: PASS in $((SECONDS - started))s" \
    "typed block parity e2e: FAIL at $check after $((SECONDS - started))s${evidence:+ (logs: $evidence)}"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

begin prerequisites
[ -n "$database_url" ] ||
  fail "DATABASE_URL is required: it names a loopback PostgreSQL database this run resets (postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable)"
for tool in bun curl psql python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
case "$database_url" in
  postgres://* | postgresql://*) ;;
  *) fail "DATABASE_URL must be a postgres:// or postgresql:// URL" ;;
esac
require_loopback_dsn db_host DATABASE_URL "$database_url" "this run resets the database" || fail "$db_host"
if [ -n "$dispatch_bin" ]; then
  [ -x "$dispatch_bin" ] || fail "DISPATCH_BIN=$dispatch_bin is not an executable file"
else
  command -v go >/dev/null || fail "go is not on PATH, and DISPATCH_BIN names no prebuilt envoy-dispatch"
fi
note "database host $db_host (URL not printed)"
pass

begin build
work=$(mktemp -d "${TMPDIR:-/tmp}/typed-block-parity.XXXXXXXX")
evidence=${evidence_dir:-$work}
note "work directory $work, evidence directory $evidence"
mkdir -p "$work/bin" "$work/web-dist" "$evidence/logs"
if [ -z "$dispatch_bin" ]; then
  dispatch_bin=$work/bin/envoy-dispatch
  go -C "$root/packages/envoy" build -o "$dispatch_bin" ./cmd/dispatch || fail "./cmd/dispatch did not build"
  note "built envoy-dispatch from $root/packages/envoy"
else
  note "envoy-dispatch is DISPATCH_BIN=$dispatch_bin"
fi
pass

begin reset-database
# Empty, migrations included: the server migrates the new schema at boot, so a base binary and this
# checkout's each start from a database of their own migrations. empty_public_schema
# (lib/loopback-dsn.sh) says what goes and why the schema's extensions stay.
empty_public_schema "$database_url" || fail "could not empty the database's public schema"
pass

begin dispatch
# The server gets these settings and nothing else (start_held's --setting), so the database
# password is in no process's arguments, which every user of the machine reads while it runs.
# Identity is the production cookie, minted at the dev sign-in route (DISPATCH_DEV_SIGNIN=1) with a
# signing key the process generates for itself; the driver sends that cookie and no bearer, so the
# server is given no agent token. With dev sign-in the server's boot reads DATABASE_URL again with
# pgx and refuses a host that is not loopback (loopbackDatabase,
# packages/envoy/cmd/dispatch/boot_config_features.go). The dashboard origin, DISPATCH_SERVER_URL,
# holds the port held-port.py chose, which it puts in for {port}: the one --env, which names no
# secret, since an --env is on held-port.py's command line. The server runs with no NATS. HOME and
# the XDG directories name nothing, so no envoy.json, data directory or AWS profile of the
# caller's is read. A fresh database migrates before the server answers, which takes a few
# minutes on a loaded host.
start_held dispatch dispatch_port DISPATCH_LISTEN_FD \
  --setting PATH="$PATH" \
  --setting TMPDIR="$work" \
  --setting HOME=/nonexistent \
  --setting XDG_CACHE_HOME=/nonexistent \
  --setting XDG_CONFIG_HOME=/nonexistent \
  --setting XDG_DATA_HOME=/nonexistent \
  --setting DATABASE_URL="$database_url" \
  --setting DISPATCH_DEV_SIGNIN=1 \
  --setting DISPATCH_IDENTITY=cookie \
  --setting DISPATCH_INSECURE_COOKIE=1 \
  --setting DISPATCH_LISTEN_HOST=127.0.0.1 \
  --setting DISPATCH_NATS_DISABLED=1 \
  --setting DISPATCH_WEB_DIST="$work/web-dist" \
  --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' \
  -- "$dispatch_bin"
dispatch_url=http://127.0.0.1:$dispatch_port
await_start dispatch "$dispatch_pid" 300 "envoy-dispatch to answer /healthz" \
  curl -fsS --max-time 2 "$dispatch_url/healthz"
note "envoy-dispatch on $dispatch_url, dev sign-in, NATS off"
pass

begin rows
# The driver writes the record only once it has read every row, so a status of 1 with no record
# is a driver that stopped (a module it could not load, say), never a row that disagrees.
record=$evidence/record.json
rm -f "$record"
status=0
bun "$root/scripts/e2e/typed-block-parity.ts" "$dispatch_url" --out "$record" || status=$?
kill -0 "$dispatch_pid" 2>/dev/null || fail "envoy-dispatch exited during the run; see $evidence/logs/dispatch.log"
case "$status" in
  0) ;;
  1)
    [ -f "$record" ] || fail "the driver stopped with status 1 before it read every row"
    fail "a row disagrees (above, and in $record)"
    ;;
  *) fail "the driver stopped before it read every row (status $status)" ;;
esac
pass
run_end
