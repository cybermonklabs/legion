#!/usr/bin/env bash
# This proof needs a published support tag and real agent hosts; run it through the remote-test route.
set +x
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
support_ref='' backend=omp
test_name=TestStepRunRollbackAndReapplyWithTheNewPaneLive
while [ "$#" -gt 0 ]; do
  case $1 in
    --support-ref|--pairings)
      [ "$#" -ge 2 ] && [ -n "$2" ] || {
        echo "FAIL setup: $1 requires a value" >&2
        exit 2
      }
      case $1 in
        --support-ref) support_ref=$2 ;;
        --pairings) export LATE_COMPLETION_PAIRINGS=$2 ;;
      esac
      shift 2 ;;
    --claude)
      backend=claude
      test_name=TestStepRunRollbackAndReapplyWithTheNewClaudePaneLive
      shift ;;
    *)
      echo 'usage: bash scripts/e2e/completion-rollback.sh --support-ref R [--claude] [--pairings FILE]' >&2
      exit 2 ;;
  esac
done
[ -n "$support_ref" ] || { echo 'FAIL support-ref: --support-ref requires the published canonical support tag' >&2; exit 2; }
case ${COMPLETION_ROLLBACK_CONTROL:-} in
  ''|omit-step-runs|restart-pane-at-support) ;;
  *) echo 'FAIL setup: unknown COMPLETION_ROLLBACK_CONTROL' >&2; exit 2 ;;
esac
: "${TMPDIR:?TMPDIR must name the writable scratch directory of this run}"
for tool in go bun jj git tmux psql jq awk tar python3; do
  command -v "$tool" >/dev/null || { echo "FAIL setup: $tool is not on PATH" >&2; exit 1; }
done
[ -d "$root/node_modules" ] || { echo 'FAIL setup: install the checkout dependencies before this run' >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/two-tree-completion.sh
. "$root/scripts/e2e/lib/two-tree-completion.sh"
git -C "$root" check-ref-format "refs/tags/$support_ref" >/dev/null || {
  echo 'FAIL support-ref: name a published support tag, not a revision expression' >&2
  exit 2
}
resolved=$(two_tree_resolve "$root" "$support_ref") || exit $?
tag_commit=$(git -C "$root" rev-parse --verify "refs/tags/$support_ref^{commit}") || exit 2
[ "$resolved" = "$tag_commit" ] || { echo 'FAIL support-ref: the selected ref differs from the fetched support tag' >&2; exit 2; }
[ -n "${LATE_COMPLETION_PAIRINGS:-}" ] && [ -r "$LATE_COMPLETION_PAIRINGS" ] || {
  echo 'FAIL required-pairings: --pairings or LATE_COMPLETION_PAIRINGS must name the recorded rollback-promise inventory' >&2
  exit 2
}
jq -e --arg ref "$support_ref" --arg commit "$resolved" '
  .support.tag == $ref and .support.commit == $commit and
  (.support.contract_stamp | type == "string" and length > 0) and
  (.support.images["legion-worker"] | type == "string" and length > 0) and
  (.support.archives["legion-linux-amd64.tar.gz"] | type == "string" and length > 0)
' "$LATE_COMPLETION_PAIRINGS" >/dev/null || {
  echo 'FAIL support-ref: the inventory must bind this canonical tag, commit, entry stamp and published image/archive digests' >&2
  exit 2
}
[ "$(git -C "$root" rev-parse "$resolved^{tree}")" != "$(git -C "$root" rev-parse 'HEAD^{tree}')" ] || {
  echo 'FAIL tree-identities: support and client must be different release trees; no host started' >&2
  exit 2
}
export LEGION_OMP_PATH=${LEGION_OMP_PATH:-${LEGION_TEST_OMP:-}}
[ -n "$LEGION_OMP_PATH" ] && [ -x "$LEGION_OMP_PATH" ] || {
  echo 'FAIL setup: LEGION_OMP_PATH must name the pinned executable Oh My Pi host' >&2
  exit 1
}
if [ "$backend" = claude ]; then
  [ -n "${LEGION_TEST_CLAUDE:-}" ] && [ -x "$LEGION_TEST_CLAUDE" ] || {
    echo 'FAIL setup: --claude requires the pinned executable LEGION_TEST_CLAUDE host' >&2
    exit 1
  }
fi
export LEGION_E2E_REPO_ROOT="$root"
export LEGION_E2E_TWO_TREE_MODE=rollback
export COMPLETION_ROLLBACK_EVIDENCE_DIR=${COMPLETION_ROLLBACK_EVIDENCE_DIR:-${LATE_COMPLETION_EVIDENCE_DIR:-$(mktemp -d "$TMPDIR/legion-completion-rollback-evidence.XXXXXXXX")}}
export LATE_COMPLETION_EVIDENCE_DIR=$COMPLETION_ROLLBACK_EVIDENCE_DIR
mkdir -p "$COMPLETION_ROLLBACK_EVIDENCE_DIR"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# A broker below 2.15.3 can race the stream delete/create between isolated traces.
nats_version=v2.15.3
require_test_pg_dsn go awk python3
input=$(two_tree_prepare "$root" "$support_ref" '' "$backend" "$COMPLETION_ROLLBACK_EVIDENCE_DIR") || exit $?
export LEGION_E2E_TWO_TREE_INPUT="$COMPLETION_ROLLBACK_EVIDENCE_DIR/rollback-input.json"
jq --arg row "rollback:$support_ref:$backend" '.row = $row' "$input" >"$LEGION_E2E_TWO_TREE_INPUT"
stamp=$(jq -er '.client.stamp' "$LEGION_E2E_TWO_TREE_INPUT")
jq -e --slurpfile promises "$LATE_COMPLETION_PAIRINGS" \
  '.server.stamp == $promises[0].support.contract_stamp' "$LEGION_E2E_TWO_TREE_INPUT" >/dev/null || {
  echo 'FAIL tree-identities: the rebuilt support stamp differs from the recorded canonical release' >&2
  exit 2
}
live_daemon_proof 'completion rollback and reapply' completion-rollback \
  "$test_name" "$COMPLETION_ROLLBACK_EVIDENCE_DIR" 60m '' "$stamp"
