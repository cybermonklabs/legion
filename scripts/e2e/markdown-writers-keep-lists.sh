#!/usr/bin/env bash
# Build Dispatch locally and run one spec in Chromium, Firefox and WebKit.
# The repository's Playwright hooks own the harness and its isolated PostgreSQL.
set -eu

root=$(cd -- "$(dirname -- "$0")/../.." && pwd -P)
app_root=$root
spec=e2e/markdown-writers-keep-lists.e2e.ts
output_dir=''

usage() {
  cat <<'USAGE'
Usage: bash scripts/e2e/markdown-writers-keep-lists.sh [options]

Build Dispatch and run one local browser spec with Chromium, Firefox and WebKit.
The existing Playwright projects select their rows, with one worker and no retries.

  --app-root <checkout>  Build the server and web app from this checkout instead.
                         Defaults to the repository containing this script.
  --spec <file>          One existing *.e2e.ts file under this script checkout's
                         packages/dispatch/e2e directory. Relative paths start
                         at packages/dispatch, not at --app-root.
                         Default: e2e/markdown-writers-keep-lists.e2e.ts
  --output-dir <dir>     Create this new directory for logs, report.json and
                         test-results. Defaults to a new directory under TMPDIR.
  --help                Print this help without installing, building or starting.

Set TMPDIR to a writable absolute scratch directory and run as a non-root user.
Set exactly one of DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_IMAGE for the existing
harness's disposable PostgreSQL. A supplied database or server is not accepted.
PLAYWRIGHT_BROWSERS_PATH, when set, supplies the matching installed browsers.
Otherwise the driver downloads all three engines under its own scratch directory.
Bun, bunx, Node, Go, Python 3, OpenSSL, psql and browser runtime libraries must
already be installed. The driver installs frozen checkout dependencies, not OS
packages. See scripts/e2e/docs/markdown-writers-keep-lists.md for the full contract.
USAGE
}

refuse() { printf 'markdown writers keep lists: %s\n' "$*" >&2; exit 2; }

while [ "$#" -gt 0 ]; do
  case "$1" in
    --help) usage; exit 0 ;;
    --app-root | --spec | --output-dir)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse "$1 requires a value"
      case "$1" in
        --app-root) app_root=$2 ;;
        --spec) spec=$2 ;;
        --output-dir) output_dir=$2 ;;
      esac
      shift 2
      ;;
    *) refuse "unknown argument '$1': use --help" ;;
  esac
done

# Refuse rather than silently change the caller's target. Only the Postgres
# provider may enter through DISPATCH_E2E_*; the server paths are assigned below.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_E2E_PG_BIN | DISPATCH_E2E_PG_IMAGE) ;;
    PLAYWRIGHT_JSON_OUTPUT_*) refuse "unset $name: --output-dir owns the JSON report" ;;
    DATABASE_URL | PLAYWRIGHT_BASE_URL | PLAYWRIGHT_DATABASE_URL | DISPATCH_E2E_* | \
      FAKE_*_PORT | PLAIN_HTTP_PORT | DISPATCH_REWRITE_DEFINE_MODEL_* | \
      DISPATCH_TEST_* | DISPATCH_SERVED_ORIGINS | DISPATCH_FORMER_ORIGINS | DISPATCH_PARENT_STATUS_RULE)
      refuse "unset $name: this driver runs only its own isolated local stack"
      ;;
  esac
done

for tool in bun bunx node go python3 openssl psql tee mktemp id; do
  command -v "$tool" >/dev/null || refuse "$tool is not on PATH"
done
[ "$(id -u)" -ne 0 ] || refuse 'run as a non-root user: the harness must not run initdb as root'
[ -n "${TMPDIR:-}" ] && [[ "$TMPDIR" == /* ]] && [ -d "$TMPDIR" ] && [ -w "$TMPDIR" ] ||
  refuse 'TMPDIR must name a writable absolute scratch directory'
TMPDIR=$(cd -- "$TMPDIR" && pwd -P)
export TMPDIR

pg_bin=${DISPATCH_E2E_PG_BIN:-}
pg_image=${DISPATCH_E2E_PG_IMAGE:-}
if [ -n "$pg_bin" ] && [ -n "$pg_image" ]; then
  refuse 'set only one of DISPATCH_E2E_PG_BIN and DISPATCH_E2E_PG_IMAGE'
fi
[ -n "$pg_bin$pg_image" ] || refuse 'set DISPATCH_E2E_PG_BIN or DISPATCH_E2E_PG_IMAGE for disposable PostgreSQL'
if [ -n "$pg_bin" ]; then
  pg_bin=$(cd -- "$pg_bin" && pwd -P) || refuse 'DISPATCH_E2E_PG_BIN is not a directory'
  for tool in initdb pg_ctl; do
    [ -x "$pg_bin/$tool" ] || refuse "DISPATCH_E2E_PG_BIN must hold executable $tool"
  done
  export DISPATCH_E2E_PG_BIN=$pg_bin
else
  command -v docker >/dev/null || refuse 'DISPATCH_E2E_PG_IMAGE requires Docker on this machine'
fi

app_root=$(cd -- "$app_root" && pwd -P) || refuse '--app-root is not a directory'
for checkout in "$root" "$app_root"; do
  for file in bun.lock package.json packages/dispatch/package.json packages/envoy/go.mod; do
    [ -f "$checkout/$file" ] || refuse "checkout lacks $file: $checkout"
  done
done
dispatch_dir=$root/packages/dispatch

# Resolve the file before any install or build. Resolving symlinks also prevents
# a probe under e2e from selecting a file outside this checkout's e2e directory.
spec_file=$(python3 -c '
from pathlib import Path
import sys
try:
    package = Path(sys.argv[1])
    file = (package / sys.argv[2]).resolve(strict=True)
    if not file.is_file() or not file.name.endswith(".e2e.ts") or not file.is_relative_to(package / "e2e"):
        raise ValueError("--spec must name one *.e2e.ts file inside this checkout\x27s packages/dispatch/e2e directory")
    print(file)
except (OSError, ValueError) as error:
    print(f"markdown writers keep lists: invalid --spec: {error}", file=sys.stderr)
    sys.exit(2)
' "$dispatch_dir" "$spec") || exit "$?"
# Playwright treats each positional file argument as a regex over full paths.
# Escape and anchor this path so similarly named specs cannot join the run.
spec_filter=$(python3 -c 'import re, sys; print("^" + re.escape(sys.argv[1]) + "$")' "$spec_file")

install_browsers=0
if [ "${PLAYWRIGHT_BROWSERS_PATH+set}" = set ]; then
  [ -n "$PLAYWRIGHT_BROWSERS_PATH" ] || refuse 'PLAYWRIGHT_BROWSERS_PATH is set but empty: unset it to download browsers'
  # Playwright reserves 0 for its package-local browser directory.
  if [ "$PLAYWRIGHT_BROWSERS_PATH" != 0 ] && [[ "$PLAYWRIGHT_BROWSERS_PATH" != /* ]]; then
    PLAYWRIGHT_BROWSERS_PATH=$PWD/$PLAYWRIGHT_BROWSERS_PATH
  fi
else
  install_browsers=1
fi

# The caller owns output_dir. Never reuse it: Playwright clears its output before
# a run, and a failed earlier run's evidence must not disappear on the next one.
umask 077
if [ -n "$output_dir" ]; then
  mkdir -- "$output_dir" || refuse '--output-dir must name a new directory with an existing parent'
else
  output_dir=$(mktemp -d "$TMPDIR/markdown-writers-keep-lists.XXXXXXXX")
fi
output_dir=$(cd -- "$output_dir" && pwd -P)
started=$SECONDS
stage=scratch
work=''
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

finish() {
  local status
  trap - EXIT
  status=$(run_status "$1")
  if [ -n "$work" ] && run_passed "$status"; then
    if rm -rf -- "$work"; then
      work=''
    else
      status=1
    fi
  fi
  if ! printf '%s\n' "$status" > "$output_dir/exit-code"; then
    [ "$status" -ne 0 ] || status=1
  fi
  run_verdict "$status" \
    "markdown writers keep lists e2e: PASS in $((SECONDS - started))s (evidence: $output_dir)" \
    "markdown writers keep lists e2e: FAIL at $stage after $((SECONDS - started))s (evidence: $output_dir)${work:+ (scratch: $work)}"
}
trap 'finish "$?"' EXIT

# Keep scratch short enough for the harness's Unix sockets, independently of the
# report directory's name. The harness still owns all database/process teardown.
work=$(mktemp -d "$TMPDIR/mwkl.XXXXXXXX")
mkdir -p -- "$work/bin" "$work/tmp"
export TMPDIR=$work/tmp
export GOTMPDIR=$TMPDIR

# Explicit cache locations are caller-owned. Every unspecified cache belongs to
# this run, so a standalone invocation writes no large cache to the user's home.
# Each cache is set by its literal name, so the start-settings scan
# (scripts/e2e/lib/start-settings.test.ts) can read every setting.
BUN_INSTALL_CACHE_DIR=${BUN_INSTALL_CACHE_DIR:-$work/cache/bun}
[[ "$BUN_INSTALL_CACHE_DIR" == /* ]] || BUN_INSTALL_CACHE_DIR=$PWD/$BUN_INSTALL_CACHE_DIR
mkdir -p -- "$BUN_INSTALL_CACHE_DIR"
export BUN_INSTALL_CACHE_DIR
GOCACHE=${GOCACHE:-$work/cache/go-build}
[[ "$GOCACHE" == /* ]] || GOCACHE=$PWD/$GOCACHE
mkdir -p -- "$GOCACHE"
export GOCACHE
GOMODCACHE=${GOMODCACHE:-$work/cache/go-mod}
[[ "$GOMODCACHE" == /* ]] || GOMODCACHE=$PWD/$GOMODCACHE
mkdir -p -- "$GOMODCACHE"
export GOMODCACHE
# Go makes downloaded modules read-only unless asked otherwise, and a non-root
# cleanup could not remove a driver-owned cache. Keep any caller GOFLAGS.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw"
XDG_CACHE_HOME=${XDG_CACHE_HOME:-$work/cache/xdg}
[[ "$XDG_CACHE_HOME" == /* ]] || XDG_CACHE_HOME=$PWD/$XDG_CACHE_HOME
mkdir -p -- "$XDG_CACHE_HOME"
export XDG_CACHE_HOME
npm_config_cache=${npm_config_cache:-$work/cache/npm}
[[ "$npm_config_cache" == /* ]] || npm_config_cache=$PWD/$npm_config_cache
mkdir -p -- "$npm_config_cache"
export npm_config_cache
if [ "$install_browsers" -eq 1 ]; then
  PLAYWRIGHT_BROWSERS_PATH=$work/browsers
fi
export PLAYWRIGHT_BROWSERS_PATH

printf 'Script checkout: %s\nApplication checkout: %s\nSpec: %s\nBrowsers: %s\nProjects: chromium firefox webkit\nWorkers: 1\nRetries: 0\nScratch: %s\n' \
  "$root" "$app_root" "$spec_file" "$PLAYWRIGHT_BROWSERS_PATH" "$work" > "$output_dir/inputs.txt"
printf 'Evidence: %s\nScratch: %s\n' "$output_dir" "$work"

# These commands stay in the foreground. Capture both pipeline statuses before
# another command runs, preserving the command's failure over a log-writer error.
run_logged() {
  local log=$1
  local -a statuses
  shift
  "$@" 2>&1 | tee "$output_dir/$log"
  statuses=("${PIPESTATUS[@]}")
  [ "${statuses[0]}" -eq 0 ] || return "${statuses[0]}"
  return "${statuses[1]}"
}
in_checkout() (
  cd -- "$1" || exit "$?"
  shift
  "$@"
)

# run-server.sh gives the prebuilt server DISPATCH_TEST_* settings. A tree that holds the
# testhooks tag takes them only in dispatchd-test, while an older tree takes them without a tag
# (packages/envoy/scripts/build-dispatch-build.sh's rule). It prints flags, one per line, or none.
dispatch_tags() {
  if grep -qE '^//go:build (.*[^[:alnum:]_.])?testhooks([^[:alnum:]_.]|$)' "$1"/packages/envoy/cmd/dispatch/*.go; then
    printf '%s\n' -tags testhooks
  fi
}

stage='install script dependencies'
run_logged install-script.log in_checkout "$root" bun install --frozen-lockfile || exit "$?"
if [ "$app_root" != "$root" ]; then
  stage='install application dependencies'
  run_logged install-app.log in_checkout "$app_root" bun install --frozen-lockfile || exit "$?"
fi

# Node loads contracts while loading the config, before globalSetup can run.
stage='build script contracts'
run_logged contracts-script.log in_checkout "$dispatch_dir" bun run build:contracts || exit "$?"
if [ "$app_root" != "$root" ]; then
  stage='build application contracts'
  run_logged contracts-app.log in_checkout "$app_root/packages/dispatch" bun run build:contracts || exit "$?"
fi
stage='build application web'
run_logged web.log in_checkout "$app_root/packages/dispatch" bun run build:web || exit "$?"
stage='build application server'
mapfile -t app_tags < <(dispatch_tags "$app_root")
run_logged server.log in_checkout "$app_root/packages/envoy" go build ${app_tags[@]+"${app_tags[@]}"} -o "$work/bin/envoy-dispatch" ./cmd/dispatch || exit "$?"

if [ "$install_browsers" -eq 1 ]; then
  stage='download browsers'
  run_logged browsers.log in_checkout "$dispatch_dir" bunx playwright install chromium firefox webkit || exit "$?"
fi

export DISPATCH_E2E_SERVER_BIN=$work/bin/envoy-dispatch
export DISPATCH_E2E_SERVER_WEB_DIST=$app_root/packages/dispatch/web/dist
export PLAYWRIGHT_JSON_OUTPUT_NAME=$output_dir/report.json
stage='three-engine browser check'
run_logged playwright.log in_checkout "$dispatch_dir" bunx playwright test \
  --config e2e/playwright.config.ts --project=chromium --project=firefox --project=webkit \
  --workers=1 --retries=0 --reporter=line,json,./e2e/failure-reporter.ts \
  --output="$output_dir/test-results" "$spec_filter" || exit "$?"
run_end
