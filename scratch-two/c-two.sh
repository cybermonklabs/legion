#!/usr/bin/env bash
# The goal context and the pictures of a message, each with the code of before and the new code, on one
# server. Needs ROOT, the checkout.
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
project=R$stamp agent=ses-pictures-$stamp
person POST /api/v2/projects "{\"key\":\"$project\",\"name\":\"Two\"}" >/dev/null
spec_text='# Spec

## Summary

Keep the reader informed.

## Requirements

:::requirement{#r1}
**R1. Keep the result readable.**
:::

:::requirement{#r2}
**R2. Name what is missing.**
:::
'
issue=$(create Root "$project" "$spec_text" | jq -r .key)
spec=$(person GET "/api/v2/issues/$issue" | jq -r .primary_artifact_id)
person POST "/api/v2/artifacts/$spec/reviews" '{"state":"approved","version":1}' | jq -c '{version,state,kind}'
plan=$(upload "issues/$issue" plan.md "# Plan

:::plan_task{#one role=\"implementer\" serves=\"dispatch://$issue/spec#b-r1\"}
Do it.
:::
")
echo "issue=$issue spec=$spec plan=$plan"
goal() { # <name> <root>
  (cd "$ROOT/packages/pi-shared" && SERVER=$server TOKEN=$DISPATCH_TOKEN GOAL_ROOT=$2 PLAN=$plan bun src/goal-compare.ts) >"$out/goal-$1.txt" 2>&1; local code=$?
  sed 's/^/      /' "$out/goal-$1.txt"; [ $code = 0 ] && ok "goal context, $1: the old and the new code agree" || bad "goal context, $1"
}
tell() { if grep -qF -- "$2" "$out/goal-$1.txt"; then ok "$1 says: $2"; else bad "$1 does not say: $2"; fi; }
goal no-goal-check "$issue"; tell no-goal-check "No goal check yet."; tell no-goal-check "Approved spec version: 1"; tell no-goal-check "2 requirements; 1 unlinked; 1 open tasks"
check=$(upload "issues/$issue" goal-check.md "# Goal check

## Outcome

The first outcome.
")
goal first-check "$issue"; tell first-check "The first outcome."
token=$(person GET "/api/v2/artifacts/$check?include=text" | jq -r .token)
person POST "/api/v2/issues/$issue/artifacts" "$(jq -n --arg t "$token" '{name:"goal-check.md",content:"# Goal check\n\n## Outcome\n\nThe second outcome.\n",precondition:{document:$t}}')" | jq -c '.version.number'
goal second-check "$issue"; tell second-check "The second outcome."
person POST "/api/v2/artifacts/$check/edits" '{"ops":[{"op":"replace","find":"second outcome","with":"unsaved outcome"}]}' >/dev/null
person GET "/api/v2/artifacts/$check?include=text" | jq -c '{version,unsettled,latest_version}'
goal unsettled "$issue"
token=$(person GET "/api/v2/artifacts/$spec?include=text" | jq -r .token)
person POST "/api/v2/issues/$issue/artifacts" "$(jq -n --arg t "$token" --arg c "${spec_text/informed/informed of a draft}" '{name:"spec.md",content:$c,precondition:{document:$t}}')" | jq -c '.version.number'
for _ in $(seq 1 201); do person POST "/api/v2/artifacts/$spec/reviews" '{"state":"changes_requested","version":2,"reason":"Not yet."}' >/dev/null; done
echo "reviews: $(person GET "/api/v2/artifacts/$spec/reviews?limit=1" | jq -c '{total}')"
goal two-pages-of-reviews "$issue"; tell two-pages-of-reviews "Approved spec version: 1"
named=$(upload "issues/$issue" beside.md "# Beside
")
curl -sS -o "$out/rename.json" -w 'rename %{http_code}\n' -X PATCH -H "X-Dispatch-User: $person" -H 'Content-Type: application/json' --data-binary '{"name":"goal-check-md"}' "$server/api/v2/artifacts/$named"
person GET "/api/v2/issues/$issue/artifacts?slug=goal-check-md" | jq -c '[.items[] | {slug,name}]'
goal beside-a-document-of-that-name "$issue"
deleted "$check"
goal deleted-check "$issue"; tell deleted-check '"kind":"failed"'
goal no-such-issue "$project-999"; tell no-such-issue '"kind":"failed"'

base64 -d >"$state/dot.png" <<<iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==
for to in "issues/$issue" "projects/$project"; do
  send "$out/put.json" -H "X-Dispatch-User: $person" -F name=dot.png -F "file=@$state/dot.png;type=image/png" "$server/api/v2/$to/artifacts"; jq -c '{slug:.artifact.slug,v:.version.number}' "$out/put.json"
done
send "$out/put.json" -H "Authorization: Bearer $DISPATCH_TOKEN" -F name=dot.png -F "actor={\"kind\":\"session\",\"id\":\"$agent\"}" -F "file=@$state/dot.png;type=image/png" "$server/api/v2/agents/$agent/artifacts"
jq -c '{slug:.artifact.slug,v:.version.number}' "$out/put.json"
twin=$(upload "projects/$project" twin.md "# Twin
")
curl -sS -o "$out/rename2.json" -w 'rename %{http_code}\n' -X PATCH -H "X-Dispatch-User: $person" -H 'Content-Type: application/json' --data-binary '{"name":"dot-png"}' "$server/api/v2/artifacts/$twin"
person GET "/api/v2/projects/$project/artifacts?issue=none&slug=dot-png" | jq -c '[.items[] | {slug,name,kind}]'
cat >"$state/body.md" <<BODY
![issue](dispatch://$issue/artifact/dot-png@v1) ![project](dispatch://$project/artifact/dot-png@v1)
![agent](dispatch://agent/$agent/artifact/dot-png@v1) ![no version](dispatch://$issue/artifact/dot-png@v9)
![no picture](dispatch://$project/artifact/none-png@v1) ![no issue](dispatch://$project-999/artifact/dot-png@v1)
![a document](dispatch://$issue/artifact/plan-md@v1) ![file name](dispatch://$issue/artifact/dot.png@v1)
BODY
(cd "$ROOT/packages/envoy" && LIVE_URL=$server LIVE_TOKEN=$DISPATCH_TOKEN LIVE_BODY=$state/body.md go test -count=1 -run '^TestLiveOldAndNewPictures$' -v ./internal/beside) >"$out/pictures.txt" 2>&1; code=$?
grep -vE 'downloading' "$out/pictures.txt" | sed 's/^/      /' | cut -c1-300
if [ $code = 0 ] && grep -q -- '--- PASS: TestLiveOldAndNewPictures' "$out/pictures.txt"; then ok "pictures: the old and the new code agree"; else bad "pictures"; fi
finish
