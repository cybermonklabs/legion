#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
fail() {
  echo "FAIL $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/released-plugins.sh
. "$root/scripts/e2e/lib/released-plugins.sh"

released_arguments "$@"
words='shows "ASKED-BY-THE-WAY-[0-9a-f]+"'
unmarked='the attempt does not read as shown as a comment'
case "$released_control" in
  '') ;;
  btw-as-asked)
    released_control_fails 1/claude-envoy,1/codex-envoy,2/claude-envoy,2/codex-envoy,3/claude-envoy,3/codex-envoy,4b/pi-envoy \
      "$words 0 times, want 1"
    ;;
  no-report) released_control_fails 1,2,3,4,4b,5,6,7 "$unmarked" ;;
  report-only-a-shown-card) released_control_fails 7 "$unmarked" ;;
  retry-as-the-event) released_control_fails 5 "$words 1 times, want 2" ;;
  *) fail "no control $released_control" ;;
esac
host=''
require_loopback_env host LEGION_TEST_PG_DSN 'the rows make and drop databases there' || fail "$host"
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in AGENT_SECRETS_* | ANTHROPIC_* | CLAUDE_* | CODEX_* | DISPATCH_* | ENVOY_* | NATS_* | OPENAI_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;; esac
done
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
work=$(mktemp -d "${TMPDIR:-/tmp}/released-plugin-late-btw.XXXXXXXX")
evidence=${RELEASED_PLUGINS_EVIDENCE_DIR:-$work.evidence}
mkdir -p "$evidence"
what="released plugins, a late side question${released_control:+, control $released_control}"
trap 'status=$?; rm -rf -- "$work"; run_verdict "$status" "$what: PASS" "$what: FAIL (see $evidence)"' EXIT

released_packages
released_programs
released_builds
released_dispatch_builds
export RELEASED_PLUGINS_ROW_TIMEOUT=${RELEASED_PLUGINS_ROW_TIMEOUT:-6m}
released_rows TestReleasedPluginsShowALateSideQuestionAsAComment \
  1-stored-while-the-session-is-away \
  2-given-back-once \
  3-given-back-once-and-the-listener-starts-again \
  4-in-time-with-no-topic \
  4b-in-time-with-the-topics-frame-behind \
  5-a-retry-in-steer \
  6-a-new-comment-as-the-line-says \
  7-the-topics-frame-first
run_end
