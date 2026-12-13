#!/usr/bin/env bash
# The live caller matrix of `dispatch artifact --content`, the inline upload and its stored-spelling
# guard (packages/envoy-client/src/dispatch-commands/stored-spelling.ts): four real `dispatch`
# clients against four real `envoy-dispatch` servers, every cell's stored effects read back from
# the server, and each cell placed in class 1, 2, 3 or "unchanged accepted" against the serving
# predecessor. scripts/e2e/docs/dispatch-inline-clients.md says what each build is and what each
# class means.
#
#   DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     INLINE_CLIENTS_EVIDENCE_DIR=<dir> bash scripts/e2e/dispatch-inline-clients.sh
#
# It runs on a build runner, never in an issue pod. Before it runs, the checkout holds main's
# history and the release tags (.github/scripts/fetch-main-history.sh), which
# build-dispatch-build.sh reads, and the producer candidate's commit. DATABASE_URL names a
# loopback database holding the vector extension: lib/two-builds.sh empties its public schema
# before each server, and one server runs on it at a time. Go needs the pinned LLVM for the
# switch's engine (README.md, "Development"). RELEASED_CLI_TGZ may supply the released archive.
# The ports are INLINE_CLIENTS_SERVER_PORT (19181), INLINE_CLIENTS_UNUSED_PORT (19182, which
# lib/two-builds.sh checks as its head port) and INLINE_CLIENTS_ENVOY_PORT (19183).
#
# Its exit says the matrix was collected and both negative controls held, not that the callers
# are compatible: a class 2 cell is a compatibility failure, which the summary line names.
set -euo pipefail
umask 077

root=$(cd "$(dirname "$0")/../.." && pwd -P)
started=$SECONDS
check=setup
note() { echo "   $*"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
evidence=''
timeout_hook=''
# shellcheck source-path=SCRIPTDIR source=lib/two-builds.sh
. "$root/scripts/e2e/lib/two-builds.sh"
# shellcheck source-path=SCRIPTDIR source=lib/released-cli.sh
. "$root/scripts/e2e/lib/released-cli.sh"

mode=matrix
case "${1:-}" in
  '') ;;
  --continuation) mode=continuation; shift ;;
  --normalized31) mode=normalized31; shift ;;
  *) fail "the only arguments are --continuation and --normalized31" ;;
esac
[ $# -eq 0 ] || fail "the only arguments are --continuation and --normalized31"
predecessor=6cece6d2631cdcae657df24b08c873a9acc6e08d
comparison=9e78cb990a2efe948a5a6f99921e11fcb0d1f243
producer=c77946ca9f96311f1aa8a8563257c6586ae4c682
results=${INLINE_CLIENTS_EVIDENCE_DIR:-}
released_cli_tgz=${RELEASED_CLI_TGZ:-}
base_port=${INLINE_CLIENTS_SERVER_PORT:-19181}
head_port=${INLINE_CLIENTS_UNUSED_PORT:-19182}
envoy_port=${INLINE_CLIENTS_ENVOY_PORT:-19183}
base=$producer
[ "$mode" = matrix ] || base=$predecessor
two_builds_setup 'dispatch inline clients' --base-commit "$base"

check=prerequisites
[ -n "$results" ] || fail "INLINE_CLIENTS_EVIDENCE_DIR is required: it keeps every input, stored byte and answer"
two_builds_prerequisites "the producer candidate's commit is required"
mkdir -p "$results"
results=$(cd "$results" && pwd -P)
[ -z "$(ls -A "$results")" ] || fail "INLINE_CLIENTS_EVIDENCE_DIR must be empty: $results"

# serve LABEL BINARY MODE empties the database, starts BINARY alone on it, seeds the project the
# cells write in as a signed-in person (every project names one), runs the driver's MODE against
# it and stops it. Each server is the harness's `base` service, which cleanup stops; its log is
# $work/logs/base.log, each server's part after a line naming it.
serve() {
  local label=$1 binary=$2 mode=$3
  check="$mode $label"
  two_builds_reset_database
  echo "==== $label ($mode)" >>"$work/logs/base.log"
  start_server base "$binary" "$base_port"
  await_start base "$base_pid" 180 "$label to answer /healthz" curl -fsS --max-time 2 "$base_url/healthz"
  target_url=$base_url
  sign_in inline-owner@example.com || fail "$label did not sign the project's owner in"
  call_person POST /api/v1/projects '{"key":"INLN","name":"Inline callers"}' >/dev/null ||
    fail "$label refused the project"
  INLINE_CLIENTS_URL=$base_url bun "$root/scripts/e2e/dispatch-inline-clients.ts" "$mode" "$label"
  stop_pid "$base_pid"
  base_pid=''
}
# The unmerged producer candidate is no ancestor of this checkout, which build-dispatch-build.sh
# refuses, so it is the shared harness's base build, beside this checkout's own server.
check=build-candidate-and-switch
two_builds_build dispatch-inline-clients
check=fake-envoy
two_builds_fake_envoy
two_builds_identity
printf '%s\n' "$agent_token" >"$work/agent-token"
export INLINE_CLIENTS_EVIDENCE_DIR=$results INLINE_CLIENTS_PRIVATE=$work/homes INLINE_CLIENTS_TOKEN_FILE=$work/agent-token
export INLINE_CLIENTS_HEAD
INLINE_CLIENTS_HEAD=$(git -C "$root" rev-parse HEAD)
if [ "$mode" != matrix ]; then
  {
    printf 'P0=%s\nH=%s\n' "$predecessor" "$INLINE_CLIENTS_HEAD"
    sha256sum "$work/bin/dispatch-base" "$work/bin/dispatch-head"
  } >"$results/$mode-builds.txt"
fi
if [ "$mode" = continuation ]; then
  serve serving-predecessor "$work/bin/dispatch-base" continuation
  serve switch "$work/bin/dispatch-head" continuation
  cp "$work/logs/base.log" "$results/continuation-servers.log"
  run_end
  exit 0
fi
# P0 writes the text, then stops, and this checkout's server starts on the same database with no
# reset, migrates it forward and reads, edits and saves what P0 wrote: one server at a time, the
# upgrade order of a deployment.
if [ "$mode" = normalized31 ]; then
  check="normalized31 write on P0"
  two_builds_reset_database
  start_server base "$work/bin/dispatch-base" "$base_port"
  await_start base "$base_pid" 180 "P0 to answer /healthz" curl -fsS --max-time 2 "$base_url/healthz"
  target_url=$base_url
  sign_in inline-owner@example.com || fail "P0 did not sign the project's owner in"
  call_person POST /api/v1/projects '{"key":"INLN","name":"Inline callers"}' >/dev/null ||
    fail "P0 refused the project"
  INLINE_CLIENTS_URL=$base_url bun "$root/scripts/e2e/dispatch-inline-clients.ts" normalized31-p0
  stop_pid "$base_pid"
  base_pid=''
  check="normalized31 read, edit and save on H"
  start_server head "$work/bin/dispatch-head" "$head_port"
  await_start head "$head_pid" 180 "H to answer /healthz" curl -fsS --max-time 2 "$head_url/healthz"
  INLINE_CLIENTS_URL=$head_url bun "$root/scripts/e2e/dispatch-inline-clients.ts" normalized31-h
  stop_pid "$head_pid"
  head_pid=''
  cp "$work/logs/base.log" "$results/normalized31-p0.log"
  cp "$work/logs/head.log" "$results/normalized31-h.log"
  run_end
  exit 0
fi
check=build-serving-predecessor
bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$predecessor" --out "$work/predecessor" ||
  fail "build-dispatch-build.sh did not build $predecessor"
check=build-comparison-main
bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$comparison" --out "$work/comparison" ||
  fail "build-dispatch-build.sh did not build $comparison"
check=build-switch-client
mkdir -p "$work/switch-client" "$work/released" "$work/homes"
bash "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" "$work/switch-client" ||
  fail "build-dispatch-cli.sh did not bundle this checkout's dispatch command"
check=released-client
released_cli "$work/released" "$released_cli_tgz"

export INLINE_CLIENTS_RELEASED=$old_cli INLINE_CLIENTS_RELEASE_INTEGRITY=$integrity
export INLINE_CLIENTS_PREDECESSOR_CLI=$work/predecessor/dispatch.js INLINE_CLIENTS_COMPARISON_CLI=$work/comparison/dispatch.js
export INLINE_CLIENTS_SWITCH_CLI=$work/switch-client/dispatch.js
export INLINE_CLIENTS_PREDECESSOR_BIN=$work/predecessor/envoy-dispatch INLINE_CLIENTS_COMPARISON_BIN=$work/comparison/envoy-dispatch
export INLINE_CLIENTS_CANDIDATE_BIN=$work/bin/dispatch-base INLINE_CLIENTS_SWITCH_BIN=$work/bin/dispatch-head
check=record-builds
bun "$root/scripts/e2e/dispatch-inline-clients.ts" builds

serve serving-predecessor "$work/predecessor/envoy-dispatch" generate
serve comparison-main "$work/comparison/envoy-dispatch" generate
serve unmerged-producer-candidate "$work/bin/dispatch-base" generate
serve switch "$work/bin/dispatch-head" generate
check=inputs
bun "$root/scripts/e2e/dispatch-inline-clients.ts" inputs
serve serving-predecessor "$work/predecessor/envoy-dispatch" cells
serve comparison-main "$work/comparison/envoy-dispatch" cells
serve unmerged-producer-candidate "$work/bin/dispatch-base" cells
serve switch "$work/bin/dispatch-head" cells
serve control-predecessor-as-switch "$work/predecessor/envoy-dispatch" cells
check=report
bun "$root/scripts/e2e/dispatch-inline-clients.ts" report
cp "$work/logs/base.log" "$results/servers.log"
# The predecessor in the switch's place must give no class 2 or class 3 cell (exit 0), and the
# same rows with one stored digest altered must fail the comparison at that cell alone (exit 3):
# the comparison reads behaviour, and every stored byte of it.
check=negative-control-self-pairing
bun "$root/scripts/e2e/dispatch-inline-clients.ts" check-control rows-control-predecessor-as-switch.json ||
  fail "the predecessor in the switch's place gave class 2 or class 3 cells, or could not be compared"
check=negative-control-altered-storage
altered=0
bun "$root/scripts/e2e/dispatch-inline-clients.ts" check-control rows-control-altered-storage.json \
  'predecessor missing-final-lf class 3' || altered=$?
[ "$altered" = 3 ] || fail "the altered stored digest gave exit $altered from the comparison, where 3 is its designed failure"
note "negative controls: the self-pairing found no class 2 or 3 cell; the altered stored digest failed the comparison at that cell alone"
run_end
