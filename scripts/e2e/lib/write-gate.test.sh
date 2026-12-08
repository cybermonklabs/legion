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
recorded() {
  jq -se --argjson before "$1" --arg result "$2" '
    length == ($before + 1) and
    (.[$before] |
      type == "object" and
      (keys | sort) == (["at","profile","target","command","method","url","resolved","journaled","result"] | sort) and
      all(.at,.profile,.target,.command,.method,.url,.resolved; type == "string") and
      (.at | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T")) and
      (.journaled | type == "boolean") and
      (.command | IN("unresolved", "agent-secrets", "legion gh-journal curl")) and
      (.method | IN("unresolved", "LOCAL", "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE")) and
      .result == $result and
      all(.[] | strings; contains("must-not-be-logged") | not))
  ' "$FORK_ROUTE_GATE_LOG" >/dev/null
}
forwarded() {
  local before records
  before=$(wc -l <"$CALLS")
  records=$(wc -l <"$FORK_ROUTE_GATE_LOG")
  "${gate[@]}" "$@" || return "$?"
  [ "$(wc -l <"$CALLS")" -eq "$((before + 1))" ] || return 1
  recorded "$records" forwarded
}
blocked() {
  local before records status=0
  before=$(wc -l <"$CALLS")
  records=$(wc -l <"$FORK_ROUTE_GATE_LOG")
  "${gate[@]}" "$@" 2>"$work/refusal" || status=$?
  [ "$status" -ne 0 ] || return 1
  [ "$(wc -l <"$CALLS")" -eq "$before" ] || return 1
  recorded "$records" blocked
}
: >"$FORK_ROUTE_GATE_LOG"
forwarded legion gh-journal curl --unit test -- -sS -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
jq -e 'select(.result == "forwarded" and .resolved == "pr:42" and .journaled)' "$FORK_ROUTE_GATE_LOG" >/dev/null
printf '{"body":"must-not-be-logged"}\n' >"$work/comment.json"
forwarded sh -c 'legion gh-journal curl --unit "$1" -- -X POST --json "@$2" -H @/dev/fd/3 "$3"' gate-test test "$work/comment.json" https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
forwarded sh -c 'token=$GITHUB_WRITE
case $token in
'"'"'{'"'"'*) token=$(printf %s "$token" | jq -er '"'"'.installations["cybermonklabs"].token'"'"' 2>/dev/null) || { echo "GITHUB_WRITE holds no installation of cybermonklabs" >&2; exit 1; } ;;
esac
legion gh-journal curl --unit "$1" -- -X POST --json "@$2" -H @/dev/fd/3 "$3" 3<<EOF
Authorization: Bearer $token
EOF' gate-test test "$work/comment.json" https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
forwarded legion gh-journal curl --unit test -- --include -X POST https://api.github.com/repos/cybermonklabs/legion/actions/runs/7/approve
jq -se 'last | .resolved == "run:7" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
forwarded sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
forwarded bash -c 'exec legion gh-journal curl --unit "${1}" -- -X POST \
  -H '"'"'X-Literal: ; && | < > $not_expanded `not_executed` {,/extra}'"'"' -H "X-Double: {,/extra}" -H X-Escaped:\{,/extra\} "${2}">"${3}"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stdout"
forwarded sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2" > "$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stdout"
echo 'WG1 PASS: owned live comments forwarded once per direct or granted-shell call'
blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
blocked legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/actions/runs/99/approve
blocked curl -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"; curl -X POST "$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments https://api.github.com/repos/cybermonklabs/legion/issues/99/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/99/comments https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked legion gh-journal curl --unit test -- -X POST --next https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
# Every operator is outside quotes and must be detected even without spaces.
for operator in ';' '&&' '||' '|' '&'; do
  blocked sh -c "legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments${operator}printf extra"
done
blocked sh -c 'legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments>/dev/null;printf extra'
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2" >"$3";printf extra' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stdout"
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2">"$3"&&printf extra' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stdout"
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2" 2>"$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stderr"
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2" >>"$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/stdout"
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"<"$3"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments "$work/comment.json"
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"
printf extra' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2$(printf extra)"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2`printf extra`"' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST '"'"'$2'"'" gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST $2' gate-test test 'https://api.github.com/repos/cybermonklabs/legion/issues/42/comments extra'
blocked sh -c 'legion gh-journal curl --unit "$1" -- -X POST "$2' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
# Brace expansion would turn one literal URL word into several curl arguments.
blocked bash -c 'legion gh-journal curl --unit test -- -X POST https://api.github.com/repos/cybermonklabs/legion/issues/42/comments{,/extra}'
blocked bash -c 'legion gh-journal curl --unit "$1" -- -X POST "$2"{,/extra}' gate-test test https://api.github.com/repos/cybermonklabs/legion/issues/42/comments
# A previous blocked record must not conceal a missing, duplicate or bad record.
jq -sc 'last' "$FORK_ROUTE_GATE_LOG" >"$work/previous-record.json"
real_gate=("${gate[@]}")
broken_gate() {
  case $defect in
    missing) : ;;
    duplicate) cat "$work/previous-record.json" "$work/previous-record.json" >>"$FORK_ROUTE_GATE_LOG" ;;
    malformed) printf '{}\n' >>"$FORK_ROUTE_GATE_LOG" ;;
    leaked) jq -c '.resolved = "must-not-be-logged"' "$work/previous-record.json" >>"$FORK_ROUTE_GATE_LOG" ;;
  esac
  return 1
}
gate=(broken_gate)
for defect in missing duplicate malformed leaked; do
  cat "$work/previous-record.json" >"$work/broken-log.jsonl"
  if FORK_ROUTE_GATE_LOG="$work/broken-log.jsonl" blocked ignored; then
    echo "blocked accepted $defect per-call metadata" >&2
    exit 1
  fi
done
gate=("${real_gate[@]}")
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
forwarded legion gh-journal curl --unit test -- -X POST --json "@$work/owned-request.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($pr: ID!) { enqueuePullRequest(input: {pullRequestId: $pr}) { mergeQueueEntry { id } } }' '{query:$query,variables:{pr:"PR_owned"}}' >"$work/variables.json"
forwarded sh -c 'legion gh-journal curl --unit "$1" -- -X POST --data-binary "@$2" "$3"' gate-test test "$work/variables.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($input: EnqueuePullRequestInput!) { enqueuePullRequest(input: $input) { mergeQueueEntry { id } } }' '{query:$query,variables:{input:{pullRequestId:"PR_owned",expectedHeadOid:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}' >"$work/input.json"
forwarded legion gh-journal curl --unit test -- -X POST --json "@$work/input.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned" and .result == "forwarded"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation { a: enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } b: dequeuePullRequest(input: {id: "PR_outside"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/multiple.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/multiple.json" https://api.github.com/graphql
# Comments, string contents and unused variable objects supply no authority.
jq -n --arg query 'mutation {
  # pullRequestId: "PR_owned"
  enqueuePullRequest(input: {pullRequestId: "PR_\u006futside"}) { mergeQueueEntry { id } }
}' '{query:$query}' >"$work/comment-confusion.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/comment-confusion.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_outside"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_\u006futside"}) { mergeQueueEntry { id } } }' '{query:$query,variables:{unused:{pullRequestId:"PR_owned"}}}' >"$work/unused.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/unused.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_outside"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($input: EnqueuePullRequestInput!) { enqueuePullRequest(input: $input) { mergeQueueEntry { id } } }' '{query:$query,variables:{unused:{pullRequestId:"PR_owned"}}}' >"$work/missing-variable.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/missing-variable.json" https://api.github.com/graphql
jq -se 'last | .resolved == "unresolved"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation($input: EnqueuePullRequestInput!) {
  # input: { pullRequestId: "PR_outside" }
  enqueuePullRequest(input: $input) { mergeQueueEntry { id } }
}' '{query:$query,variables:{input:{pullRequestId:"PR_owned"},unused:{id:"PR_outside"}}}' >"$work/referenced.json"
forwarded legion gh-journal curl --unit test -- -X POST --json "@$work/referenced.json" https://api.github.com/graphql
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_\u006futside", clientMutationId: """pullRequestId: "PR_owned" """}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/string-confusion.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/string-confusion.json" https://api.github.com/graphql
# Decode GraphQL string escapes before comparing the actual target.
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_\u006fwned"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/escaped-owned.json"
forwarded legion gh-journal curl --unit test -- -X POST --json "@$work/escaped-owned.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_owned"' "$FORK_ROUTE_GATE_LOG" >/dev/null
cp "$work/escaped-owned.json" "$work/body ; \$literal [file].json"
forwarded sh -c 'legion gh-journal curl --unit "${1}" -- -X POST --json "@${2}" "${3}"' gate-test test "$work/body ; \$literal [file].json" https://api.github.com/graphql
jq -n --arg query 'mutation { enqueuePullRequest(input: {pullRequestId: "PR_\u006futside"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/escaped-outside.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/escaped-outside.json" https://api.github.com/graphql
jq -se 'last | .resolved == "node:PR_outside"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation Owned { enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } }
mutation Outside { enqueuePullRequest(input: {pullRequestId: "PR_outside"}) { mergeQueueEntry { id } } }' '{query:$query,operationName:"Outside"}' >"$work/operations.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/operations.json" https://api.github.com/graphql
jq -se 'last | .resolved == "unresolved"' "$FORK_ROUTE_GATE_LOG" >/dev/null
jq -n --arg query 'mutation Owned { enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } }
query Other { viewer { login } }' '{query:$query,operationName:"Owned"}' >"$work/selected.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/selected.json" https://api.github.com/graphql
jq -n --arg query 'mutation { a: enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } b: enqueuePullRequest(input: {pullRequestId: "PR_owned"}) { mergeQueueEntry { id } } }' '{query:$query}' >"$work/repeated.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/repeated.json" https://api.github.com/graphql
jq -n --arg query 'mutation Queue($pr: ID!) { action: dequeuePullRequest(input: {id: $pr}) { mergeQueueEntry { id } } }' '{query:$query,variables:{pr:"PR_owned"},operationName:"Queue"}' >"$work/named.json"
forwarded legion gh-journal curl --unit test -- -X POST --json "@$work/named.json" https://api.github.com/graphql
jq '.operationName = "Other"' "$work/named.json" >"$work/wrong-operation.json"
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/wrong-operation.json" https://api.github.com/graphql
blocked legion gh-journal curl --unit test -- -X POST --data-raw "@$work/owned-request.json" https://api.github.com/graphql
blocked legion gh-journal curl --unit test -- -X POST --json "@$work/owned-request.json" --data-raw '{"query":"must-not-be-logged"}' https://api.github.com/graphql
jq -se 'all(.[]; (keys | sort) == (["at","profile","target","command","method","url","resolved","journaled","result"] | sort))' "$FORK_ROUTE_GATE_LOG" >/dev/null
if grep -q 'must-not-be-logged' "$FORK_ROUTE_GATE_LOG"; then
  echo 'write gate logged a synthetic body canary' >&2
  exit 1
fi
echo 'WG4 PASS: outside GraphQL node and unresolved mutation blocked without body'
