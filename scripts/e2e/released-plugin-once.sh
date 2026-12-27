#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
fail() {
  echo "FAIL $*" >&2
  exit 1
}
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/released-plugins.sh
. "$root/scripts/e2e/lib/released-plugins.sh"

released_arguments "$@"
words='shows "FROM-A-PERSON-[0-9a-f]+"'
case "$released_control" in
  '') ;;
  as-stored) released_control_fails 1,2 "$words 2 times, want 1" ;;
  as-stored-at-the-edge) released_control_fails 2 "$words 2 times, want 1" ;;
  retry-as-the-event) released_control_fails 6 "$words 1 times, want 2" ;;
  topic-under-its-own-id) released_control_fails 7 "$words 2 times, want 1" ;;
  edit-as-the-creation) released_control_fails 8 'shows "EDITED-BY-A-PERSON-[0-9a-f]+" 0 times, want 1' ;;
  *) fail "no control $released_control" ;;
esac
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in AGENT_SECRETS_* | ANTHROPIC_* | CLAUDE_* | CODEX_* | DISPATCH_* | ENVOY_* | NATS_* | OPENAI_*) unset "$name" ;; esac
done
work=$(mktemp -d "${TMPDIR:-/tmp}/released-plugin-once.XXXXXXXX")
evidence=${RELEASED_PLUGINS_EVIDENCE_DIR:-$work.evidence}
mkdir -p "$evidence"
what="released plugins, a comment once${released_control:+, control $released_control}"
trap 'status=$?; rm -rf -- "$work"; run_verdict "$status" "$what: PASS" "$what: FAIL (see $evidence)"' EXIT

released_packages
released_programs
released_builds
released_rows TestReleasedPluginsShowACommentOnce \
  1-stopped-before-the-listener-hears-steer \
  2-steer-at-the-edge-then-the-first-listener \
  3-a-role-moves-and-its-former-holder-has-a-copy \
  6-a-retry-in-aside \
  7-the-claimant-follows-the-topic \
  8-an-edit-behind-the-comment
run_end
