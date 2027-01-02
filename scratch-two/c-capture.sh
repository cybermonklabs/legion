#!/usr/bin/env bash
# What a capture stores for each old document address, with the code of before and the new code, at one cut of one server. Needs ROOT.
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
project=C$stamp agent=ses-capture-$stamp
person POST /api/v2/projects "{\"key\":\"$project\",\"name\":\"Capture\"}" >/dev/null
issue=$(create Root "$project" '# Spec

The first rule.

:::ask{#q1}
Ship it?
:::
' | jq -r .key)
bare=$(create Bare "$project" '# Spec of the other' | jq -r .key)
spec=$(person GET "/api/v2/issues/$issue" | jq -r .primary_artifact_id)
person POST "/api/v2/artifacts/$spec/reviews" '{"state":"approved","version":1}' >/dev/null
plan=$(upload "issues/$issue" plan.md "# Plan

The first plan.
")
notes=$(upload "projects/$project" notes.md "# Notes

The first text.
")
base64 -d >"$state/dot.png" <<<iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==
send "$out/put.json" -H "X-Dispatch-User: $person" -F name=dot.png -F "file=@$state/dot.png;type=image/png" "$server/api/v2/issues/$issue/artifacts"; dot=$(jq -r .artifact.id "$out/put.json")
send "$out/put.json" -H "Authorization: Bearer $DISPATCH_TOKEN" -F name=dot.png -F "actor={\"kind\":\"session\",\"id\":\"$agent\"}" -F "file=@$state/dot.png;type=image/png" "$server/api/v2/agents/$agent/artifacts"; picture=$(jq -r .artifact.id "$out/put.json")
again() { # <owner> <name> <id> <text>
  local token; token=$(person GET "/api/v2/artifacts/$3?include=text" | jq -r .token)
  person POST "/api/v2/$1/artifacts" "$(jq -n --arg t "$token" --arg n "$2" --arg c "$4" '{name:$n,content:$c,precondition:{document:$t}}')" | jq -c '{version:.version.number}'
}
again "issues/$issue" plan.md "$plan" "# Plan

The second plan.
"
sleep 2; at=$(date -u +%Y-%m-%dT%H:%M:%S.%6NZ); sleep 2
again "issues/$issue" plan.md "$plan" "# Plan

The plan after the cut.
"
again "projects/$project" notes.md "$notes" "# Notes

The text after the cut.
"
late=$(upload "issues/$issue" late.md "# Late
")
gone=00000000-0000-4000-8000-000000000000
routes() {
  local i=/api/v1/issues p=/api/v1/projects a=/api/v1/artifacts g=/api/v1/agents
  printf '%s\n' $i/$issue/artifacts "$i/$issue/artifacts?versions=latest" "$i/$issue/artifacts?include_deleted=true" $i/$bare/artifacts $i/$project-999/artifacts \
    $p/$project/artifacts "$p/$project/artifacts?unlinked=true" \
    $a/$spec $a/$plan $a/$dot $a/$late $a/$gone $a/$picture \
    $a/$spec/text "$a/$spec/text?blocks=true" $a/$plan/text "$a/$plan/text?blocks=true" $a/$late/text $a/$gone/text $a/$dot/text $a/$plan/blocks \
    $a/$plan/versions/1 "$a/$plan/versions/1?blocks=true" $a/$plan/versions/2 $a/$plan/versions/3 $a/$plan/versions/9 $a/$dot/versions/1 \
    $i/$issue/artifacts/plan-md $i/$issue/artifacts/plan.md $i/$issue/artifacts/none $i/$issue/artifacts/late-md $i/$issue/artifacts/plan-md/text "$i/$issue/artifacts/spec/text?blocks=true" $i/$issue/artifacts/spec/text \
    $i/$issue/artifacts/plan-md/versions/1 $i/$issue/artifacts/plan-md/versions/3 $i/$issue/artifacts/dot-png/versions/1 \
    $p/$project/artifacts/notes-md $p/$project/artifacts/notes-md/text $p/$project/artifacts/plan-md $p/$project/artifacts/notes-md/versions/1 \
    $g/$agent/artifacts/dot-png $g/$agent/artifacts/dot-png/versions/1 $g/$agent/artifacts/none $g/$agent/artifacts \
    "$a/$plan?versions=latest" "$a/$spec/versions/1?blocks=true&task-identities=true" $a/$picture/versions/1 $a/$picture/versions/2 $i/$issue/artifacts/dot-png
}
SERVER=$server TOKEN=$DISPATCH_TOKEN AT=$at HOME=$state ROUTES=$(routes) \
  PRESENT="/api/v1/issues/$issue/artifacts/plan-md/versions/3
/api/v1/issues/$issue/artifacts/plan-md/versions/9
/api/v1/issues/$issue/artifacts/none/versions/1
/api/v1/issues/$project-999/artifacts/plan-md/versions/1
/api/v2/issues/$issue/artifacts?slug=plan-md" \
  bun "$ROOT/packages/pi-legion/scripts/skill-scenarios/capture-compare.ts" >"$out/compare.txt" 2>&1; code=$?
sed "s/$spec/SPEC/g;s/$plan/PLAN/g;s/$dot/DOT/g;s/$notes/NOTES/g;s/$late/LATE/g;s/$gone/GONE/g;s/$picture/PICTURE/g;s/$project/PROJECT/g;s/$agent/AGENT/g;s/^/      /" "$out/compare.txt" | cut -c1-420
[ $code = 0 ] && ok "both codes captured" || bad "the comparison ended with $code"
echo "same: $(grep -c '^SAME' "$out/compare.txt"), other: $(grep -c '^DIFFERS' "$out/compare.txt"), cut $at"
finish
