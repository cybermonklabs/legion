#!/usr/bin/env bash
# fetch-spec-sources.ts with the code of before and the new code, on one server. Needs ROOT, the checkout.
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
project=S$stamp
person POST /api/v2/projects "{\"key\":\"$project\",\"name\":\"Sources\"}" >/dev/null
issue=$(create Root "$project" '# Spec

The first rule.

:::ask{#q1 kind=decision}
Ship it?
:::
' | jq -r .key)
person POST "/api/v2/issues/$issue/messages" '{"body":"Please write the spec."}' | jq -c 'keys[:4]'
notes=$(upload "projects/$project" notes.md "# Notes

The first text.
")
token=$(person GET "/api/v2/artifacts/$notes?include=text" | jq -r .token)
sleep 2
person POST "/api/v2/projects/$project/artifacts" "$(jq -n --arg t "$token" '{name:"notes.md",content:"# Notes\n\nThe second text.\n",precondition:{document:$t}}')" | jq -c '.version.number'
upload "issues/$issue" notes.md "# Notes of the issue
" >/dev/null
base64 -d >"$state/dot.png" <<<iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==
send "$out/put.json" -H "X-Dispatch-User: $person" -F name=dot.png -F "file=@$state/dot.png;type=image/png" "$server/api/v2/projects/$project/artifacts"; jq -c '{slug:.artifact.slug}' "$out/put.json"
sources() { # <old|new> <name> <reference>...
  local which=$1 name=$2 script=fetch-spec-sources.ts; shift 2
  [ "$which" = new ] || script=fetch-spec-sources-old.ts
  wc -l <"$ACCESS_LOG" >"$out/$name.$which.from"
  env -i PATH="$PATH" HOME="$state" DISPATCH_URL="$server" DISPATCH_TOKEN="$DISPATCH_TOKEN" \
    bun "$ROOT/packages/pi-legion/scripts/skill-scenarios/$script" --out "$out/files-$name-$which" "$@" >"$out/$name.$which" 2>&1
  echo $? >"$out/$name.$which.status"
  sed -i "s#files-$name-$which#FILES#" "$out/$name.$which"
  sed "s/^/      $which: /;s#$out/##" "$out/$name.$which"
}
both() { sources old "$@"; sources new "$@"; }
both found "$issue" "dispatch://$project/artifact/notes-md"
for which in old new; do status_is "$out/found.$which" 0 "$which reads an issue and a project document"; done
if diff -r "$out/files-found-old" "$out/files-found-new" && diff "$out/found.old" "$out/found.new"; then ok "the old and the new code write the same files and lines"; else bad "the files differ"; fi
(cd "$out/files-found-new" && find . -type f -size +0 | sort | xargs tail -n +1) | sed 's/^/      /'
holds "$out/files-found-new/$(tr A-Z a-z <<<"$project")-notes-md/messages.md" "The second text." "the newest text of the project document"
holds "$out/files-found-new/$(tr A-Z a-z <<<"$issue")/old-spec.md" "The first rule." "the text of the spec"
both missing "dispatch://$project/artifact/none"
both picture "dispatch://$project/artifact/dot-png"
both no-issue "$project-999"
for name in missing picture no-issue; do for which in old new; do status_is "$out/$name.$which" 1 "$which refuses: $name"; done; done
holds "$out/missing.new" "$project has no project document with the slug none" "the refusal of a slug that is not there"
grep -oE '"(GET|POST) /api/v[12][^"]*"|/api/v[12]/[a-z]+/[^" ]*artifacts[^" ]*|/api/v[12]/artifacts/[^" ]*' "$ACCESS_LOG" | sed 's/[0-9a-f-]\{36\}/ID/g' | sort | uniq -c | grep -E 'artifacts' | sed 's/^/      /' | cut -c1-200
if grep -q -- '"v1"' "$ROOT/packages/pi-legion/scripts/skill-scenarios/production-dispatch.ts" && grep -nE '"v1", "(artifacts|projects)"' "$ROOT/packages/pi-legion/scripts/skill-scenarios/production-dispatch.ts"; then bad "an old document address is left"; else ok "no old document address is left"; fi
finish
