#!/usr/bin/env bash
set -euo pipefail
if [ -n "${TEST_SRCDIR:-}" ]; then
  gate_script="$TEST_SRCDIR/_main/scripts/e2e/lib/write-gate.sh"
else
  gate_script="$(cd "$(dirname "$0")" && pwd)/write-gate.sh"
fi
[ -f "$gate_script" ] || { echo "write gate not found: $gate_script" >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/write-gate.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export FORK_ROUTE_GATE_REAL="$work/client" FORK_ROUTE_GATE_MODE="$work/mode.json"
export FORK_ROUTE_GATE_OWNED="$work/owned.json" FORK_ROUTE_GATE_LOG="$work/write-calls.jsonl"
export FORK_ROUTE_GATE_ACTOR=controller XDG_STATE_HOME="$work/state" CALLS="$work/calls"
cat >"$FORK_ROUTE_GATE_REAL" <<'SH'
#!/usr/bin/env bash
printf 'called\n' >>"$CALLS"
SH
chmod +x "$FORK_ROUTE_GATE_REAL"
printf '{"state_home":"%s","credential_state_homes":null,"pull_requests":[{"number":42,"node_id":"PR_owned","author":"legion-implementer[bot]","head_repository":"theorem-labs/legion","base":"drill/infra-8112-test","runs":[7]}]}\n' "$XDG_STATE_HOME" >"$FORK_ROUTE_GATE_OWNED"
printf '{"mode":"live"}\n' >"$FORK_ROUTE_GATE_MODE"
: >"$CALLS"
gate=(bash "$gate_script" GITHUB_WRITE --target cybermonklabs/legion --)
"${gate[@]}" legion gh-journal curl --unit test -- -sS -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
[ "$(wc -l <"$CALLS")" -eq 1 ]
jq -e 'select(.result == "forwarded" and .resolved == "pr:42" and .journaled)' "$FORK_ROUTE_GATE_LOG" >/dev/null
printf '{"body":"must-not-be-logged"}\n' >"$work/comment.json"
"${gate[@]}" sh -c 'legion gh-journal curl --unit "$1" -- -X POST --json "@$2" -H @/dev/fd/3 "$3"' gate-test test "$work/comment.json" https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
[ "$(wc -l <"$CALLS")" -eq 2 ]
"${gate[@]}" sh -c 'token=$GITHUB_WRITE
case $token in
'"'"'{'"'"'*) token=$(printf %s "$token" | jq -er '"'"'.installations["cybermonklabs"].token'"'"' 2>/dev/null) || { echo "GITHUB_WRITE holds no installation of cybermonklabs" >&2; exit 1; } ;;
esac
legion gh-journal curl --unit "$1" -- -X POST --json "@$2" -H @/dev/fd/3 "$3" 3<<EOF
Authorization: Bearer $token
EOF' gate-test test "$work/comment.json" https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
[ "$(wc -l <"$CALLS")" -eq 3 ]
"${gate[@]}" legion gh-journal curl --unit test -- --include -X POST https://api.github.com/repos/cybermonklabs/legion/actions/runs/7/approve
[ "$(wc -l <"$CALLS")" -eq 4 ]
jq -se 'last | .resolved == "run:7" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
"${gate[@]}" sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
[ "$(wc -l <"$CALLS")" -eq 5 ]
echo 'WG1 PASS: owned live comments forwarded once per direct or granted-shell call'
blocked() {
  local before status=0
  before=$(wc -l <"$CALLS")
  "${gate[@]}" "$@" 2>"$work/refusal" || status=$?
  [ "$status" -ne 0 ]
  [ "$(wc -l <"$CALLS")" -eq "$before" ]
  jq -se 'last | .result == "blocked"' "$FORK_ROUTE_GATE_LOG" >/dev/null
}
blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/actions/runs/99/approve
blocked curl -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"; curl -X POST "$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/99/comments https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked legion gh-journal curl --unit test -- -X POST --next https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
echo 'WG2 PASS: outside PR and unmapped run blocked before client'
for mode in read-only captured history; do
  printf '{"mode":"%s"}\n' "$mode" >"$FORK_ROUTE_GATE_MODE"
  blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
done
printf '{"mode":"live"}\n' >"$FORK_ROUTE_GATE_MODE"
FORK_ROUTE_GATE_ACTOR=other blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
XDG_STATE_HOME="$work/other-state" blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
echo 'WG3 PASS: read-only, history and wrong actor blocked'
# Write JSON through jq so the mutation's escaped quotes reach the file unchanged.
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_outside"}) { mergeQueueEntry { id } } }' --arg body must-not-be-logged '{query:$query,body:$body}' >"$work/request.json"
blocked legion gh-journal curl --unit test -- -X POST --data-binary "@$work/request.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_outside"' "$FORK_ROUTE_GATE_LOG" >/dev/null
blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/graphql
jq -se 'last | .resolved == "unresolved"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_owned", expectedHeadOid: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/owned-request.json"
before=$(wc -l <"$CALLS")
"${gate[@]}" legion gh-journal curl --unit test -- -X POST --json "@$work/owned-request.json" https://api.github.com/graphql
[ "$(wc -l <"$CALLS")" -eq "$((before + 1))" ]
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($pr: ID!) { enqueuePullRequest(input: {pullRequestId: $pr}) { mergeQueueEntry { id } } }' '{query:$query,variables:{pr:"PR_owned"}}' >"$work/variables.json"
"${gate[@]}" sh -c 'legion gh-journal curl --unit "$1" -- -X POST --data-binary "@$2" "$3"' gate-test test "$work/variables.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($input: EnqueuePullRequestInput!) { enqueuePullRequest(input: $input) { mergeQueueEntry { id } } }' '{query:$query,variables:{input:{pullRequestId:"PR_owned",expectedHeadOid:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}' >"$work/input.json"
"${gate[@]}" legion gh-journal curl --unit test -- -X POST --json "@$work/input.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation { a: enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } b: dequeuePullRequest(input: {id: "PR_outside"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/multiple.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/multiple.json" https://api.github.com/graphql
jq -se 'all(.[]; (keys | sort) == (["at","profile","target","command","method","url","resolved","journaled","result"] | sort))' "$FORK_ROUTE_GATE_LOG" >/dev/null
! grep -q 'must-not-be-logged' "$FORK_ROUTE_GATE_LOG"
echo 'WG4 PASS: outside GraphQL node and unresolved mutation blocked without body'
