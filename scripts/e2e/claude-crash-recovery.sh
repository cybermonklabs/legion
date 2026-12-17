#!/usr/bin/env bash
# Live proof that a restart of the Claude Code bridge decides a Send lost in a kill only from what
# survives it, on real Claude Code 2.1.310 and 2.1.311. Needs Linux on x86-64, go, git, bun,
# sha256sum, curl, HTTPS to registry.npmjs.org, an absolute, writable TMPDIR of 36
# characters at most, and the PostgreSQL and NATS servers a build Job's sidecars serve
# (LEGION_TEST_PG_DSN, LEGION_TEST_NATS_URL); run it from a checkout, as a legion-remote-test --sh
# command runs at the repository root. It builds `legion`, the daemon's internal/claudebridge test
# binary with the fixture's bridge helper, the internal/launcher test binary with its keeper helper,
# each helper copied into its package for the build alone, the Envoy listener and the claude-envoy
# plugin; fetches both Claude Code builds and holds each to its SHA-256; starts the listener on the
# NATS server; and runs the fixture's rows under each Claude Code. It starts no daemon and no
# Dispatch.
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/claude-crash-recovery.sh --out <dir> [--rows <row>[,<row>...]]\n'; }
refuse() { printf 'claude-crash-recovery: %s\n' "$1" >&2; exit 2; }

out=
rows=
while [[ $# -gt 0 ]]; do
  case $1 in
    --help) usage; exit 0 ;;
    --out) [[ $# -ge 2 && -n $2 ]] || { usage >&2; exit 2; }; out=$2; shift 2 ;;
    --rows) [[ $# -ge 2 && -n $2 ]] || { usage >&2; exit 2; }; rows=$2; shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ -n $out ]] || { usage >&2; exit 2; }
command -v bun >/dev/null || refuse 'bun is required'
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
fixture=$root/scripts/e2e/claude-crash-recovery
all_rows=$(bun "$fixture/fixture.ts" --list-rows)
rows=${rows:-$all_rows}
IFS=, read -r -a wanted <<<"$rows"
for row in "${wanted[@]}"; do
  [[ ,$all_rows, == *",$row,"* ]] || refuse "no row $row; the rows are $all_rows"
done
# Each line is a control a row given starts and the bridge it is a change of: `<name> seam` for the
# test binary with the helper, `<name> release` for `legion`.
controls=$(bun "$fixture/fixture.ts" --controls-for "$rows") || refuse "the controls of $rows are unknown"

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'Linux on x86-64 is required'
# The bridge's inbox socket lies up to 71 bytes below TMPDIR (the work, case, generation and inbox
# directories), and a Unix socket path holds 107 bytes at most.
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
((${#TMPDIR} <= 36)) || refuse "TMPDIR $TMPDIR is longer than 36 characters, too long for the bridge's inbox socket below it"
for tool in go git bun sha256sum curl; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done
[[ -n ${LEGION_TEST_PG_DSN:-} ]] || refuse 'LEGION_TEST_PG_DSN names no PostgreSQL server for the session table'
[[ -n ${LEGION_TEST_NATS_URL:-} ]] || refuse 'LEGION_TEST_NATS_URL names no NATS server for the Envoy listener'
if [[ -e $out ]]; then
  [[ -d $out && -z $(find "$out" -mindepth 1 -print -quit) ]] || refuse "$out exists and is not an empty directory"
fi
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

package=$root/packages/daemon/internal/claudebridge
helper=$package/crashfixture_test.go
keeper_package=$root/packages/daemon/internal/launcher
keeper_helper=$keeper_package/crashkeeper_test.go
for copy in "$helper" "$keeper_helper"; do
  [[ ! -e $copy ]] || refuse "$copy exists; this script copies its helper there and removes it, and overwrites nothing"
done
work=$(mktemp -d "${TMPDIR%/}/crash.XXXXXX")
tools=$work/tools
mkdir -p "$tools" "$work/tmp"
printf 'claude-crash-recovery: work directory %s, evidence %s\n' "$work" "$out"

applied=
listener_pid=
# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
cleanup() {
  rm -f -- "$helper" "$keeper_helper"
  if [[ -n $applied ]]; then
    git -C "$root" apply -R -- "$applied" || printf 'claude-crash-recovery: could not revert %s; the package keeps the control\n' "$applied" >&2
  fi
  if [[ -n $listener_pid ]]; then
    # The listener writes its log in the evidence directory until it exits, which is packed next.
    kill "$listener_pid" 2>/dev/null || true
    wait "$listener_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT

printf '== build: legion, the bridge test binary with its helper, the launcher test binary with its keeper helper\n'
(cd "$root/packages/daemon" && go build -o "$tools/legion" ./cmd/legion) || refuse 'legion did not build'
cp -- "$fixture/crashfixture_test.go.txt" "$helper"
(cd "$root/packages/daemon" && go test -c -vet=off -o "$tools/bridge.test" ./internal/claudebridge) ||
  refuse 'the bridge test binary did not build'
cp -- "$fixture/crashkeeper_test.go.txt" "$keeper_helper"
(cd "$root/packages/daemon" && go test -c -vet=off -o "$tools/keeper.test" ./internal/launcher) ||
  refuse 'the launcher test binary did not build'
rm -f -- "$keeper_helper"

# Each control is a change of the bridge that removes one rule a row tests, built only where a row
# given starts it, as the bridge that row runs on; the package's files are checked to be as they
# were once it is reverted.
control_args=()
while read -r name mode; do
  [[ -n $name ]] || continue
  patch=$fixture/controls/$name.patch
  printf '== build: the %s control, %s\n' "$name" "$mode"
  before=$(cat "$package"/*.go | sha256sum)
  git -C "$root" apply --check -- "$patch" || refuse "$patch does not apply to this checkout"
  git -C "$root" apply -- "$patch"
  applied=$patch
  if [[ $mode == seam ]]; then
    (cd "$root/packages/daemon" && go test -c -vet=off -o "$tools/control-$name.test" ./internal/claudebridge) ||
      refuse "the $name control test binary did not build"
    control_args+=(--control "$name@seam=$tools/control-$name.test")
  else
    (cd "$root/packages/daemon" && go build -o "$tools/legion-$name" ./cmd/legion) ||
      refuse "the $name control's legion did not build"
    control_args+=(--control "$name@release=$tools/legion-$name")
  fi
  git -C "$root" apply -R -- "$patch"
  applied=
  [[ $(cat "$package"/*.go | sha256sum) == "$before" ]] || refuse "the package differs after the $name control was reverted"
done <<<"$controls"
rm -f -- "$helper"

printf '== build: the Envoy listener and the claude-envoy plugin\n'
(cd "$root/packages/envoy" && go build -o "$tools/envoy-listener" ./cmd/listener &&
  go build -o "$tools/fixturebuckets" ./internal/testnats/cmd/fixturebuckets) || refuse 'the Envoy listener did not build'
(cd "$root" && bun install --frozen-lockfile --ignore-scripts >"$work/bun-install.log" 2>&1) ||
  refuse "bun install failed; see $work/bun-install.log"
# A checkout carries no built dist/ or legion/ of the plugin (packages/claude-envoy/scripts/build.ts --out).
bun "$root/packages/claude-envoy/scripts/build.ts" --out "$work/claude-envoy" >"$work/claude-envoy-build.log" 2>&1 ||
  refuse "the claude-envoy build failed; see $work/claude-envoy-build.log"

printf '== services: the session table and the Envoy listener\n'
printf '%s\n' "$LEGION_TEST_PG_DSN" >"$work/session-dsn"
head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/envoy-token"
printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header"
# The listener copies buckets it never creates, so the server holds them before it starts.
FIXTUREBUCKETS_URL=$LEGION_TEST_NATS_URL "$tools/fixturebuckets" >"$work/fixturebuckets.log" 2>&1 ||
  refuse "fixturebuckets could not provision the NATS server; see $work/fixturebuckets.log"
port=$(bun -e 'const s = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } }); console.log(s.port); s.stop(true)')
ENVOY_API_TOKEN=$(cat "$work/envoy-token") ENVOY_LISTEN_HOST=127.0.0.1 PORT=$port ENVOY_MACHINE_ID="crash-recovery-$$" \
  NATS_URLS=$LEGION_TEST_NATS_URL "$tools/envoy-listener" >"$out/envoy-listener.log" 2>&1 &
listener_pid=$!
envoy_url=http://127.0.0.1:$port
for _ in $(seq 1 120); do
  curl -fsS -o /dev/null -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions" 2>/dev/null && break
  kill -0 "$listener_pid" 2>/dev/null || refuse "the Envoy listener exited; see $out/envoy-listener.log"
  sleep 0.5
done
curl -fsS -o /dev/null -H "@$work/envoy-auth-header" "$envoy_url/v1/sessions" ||
  refuse "the Envoy listener did not answer /v1/sessions in 60 s; see $out/envoy-listener.log"

printf '== fetch: Claude Code 2.1.310 and 2.1.311\n'
bun "$fixture/fetch-claude.ts" "$tools" || refuse 'fetching Claude Code failed'
strace_args=()
if [[ $(bun "$fixture/fixture.ts" --traced "$rows") == yes ]]; then
  printf '== fetch: strace, the witness of the transcript writes a traced row fails\n'
  bash "$fixture/fetch-strace.sh" "$work/strace" >"$work/strace-fetch.log" 2>&1 ||
    refuse "fetching strace failed; see $work/strace-fetch.log"
  cp -- "$work/strace-fetch.log" "$out/strace-fetch.log"
  strace_args=(--strace "$work/strace/strace")
fi
head=$(git -C "$root" rev-parse HEAD 2>/dev/null || printf 'unknown')
printf '%s\n' "$head" >"$out/head.txt"
sha256sum "$tools"/* "$fixture"/*.ts "$fixture"/*.txt "$fixture"/controls/*.patch "$work/claude-envoy/dist/envoy-channel.js" | tee "$out/tools.sha256"
"$tools/claude-2.1.310" --version
"$tools/claude-2.1.311" --version
bun --version
uname -a

status=0
for version in 2.1.310 2.1.311; do
  printf '== rows: Claude Code %s\n' "$version"
  code=0
  TMPDIR=$work/tmp bun "$fixture/fixture.ts" --head "$head" --native "$tools/claude-$version" \
    --bridge "$tools/bridge.test" --legion "$tools/legion" --keeper "$tools/keeper.test" "${control_args[@]}" "${strace_args[@]}" \
    --plugin-root "$work/claude-envoy" --bun "$(command -v bun)" --session-dsn-file "$work/session-dsn" \
    --envoy-url "$envoy_url" --envoy-token-file "$work/envoy-token" --nats-url "$LEGION_TEST_NATS_URL" \
    --out "$out/native-$version" --rows "$rows" || code=$?
  printf 'claude-crash-recovery: Claude Code %s exit %s\n' "$version" "$code"
  [[ $code == 0 ]] || status=1
done
bun "$fixture/summarize.ts" "$out" >"$out/summary.txt" ||
  printf 'claude-crash-recovery: summarize.ts failed; the rows results stand\n' >&2
for result in "$out"/native-*/*/result.json; do
  [[ -e $result ]] || continue
  bun -e '
    const r = await Bun.file(process.argv[1]).json();
    for (const key of ["outcome", "native", "name", "bridge"]) {
      if (!Object.hasOwn(r, key)) throw new Error("no " + key + " in " + process.argv[1]);
    }
    console.log(r.outcome === "pass" ? "PASS" : "FAIL", r.native, r.name, r.bridge);
  ' "$result"
done
printf 'claude-crash-recovery: done, status %s\n' "$status"
exit "$status"
