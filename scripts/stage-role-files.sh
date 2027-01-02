#!/usr/bin/env bash
# stage-role-files writes what each role of the worker image starts with: its skills, for each program, in
# <out>/<role>/<host>/skills, and its task agents in <out>/<role>/<host>/agents. activate-role links both.
set -euo pipefail

[ $# -eq 1 ] || { echo "usage: stage-role-files.sh <out>" >&2; exit 2; }
out=$1
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)
community=$root/packages/pi-legion/node_modules

# Every role works with the dispatch and envoy commands and may need a key from the broker. The installer
# gives the two review rubrics to the reviewer alone.
shared=$(mktemp -d)
trap 'rm -rf "$shared"' EXIT
"$root/scripts/pi-plugin-prepack.sh" --stage-skills @sjawhar/pi-dispatch "$shared"
cp -R "$root/skills/agent-secrets" "$root/skills/envoy" "$root/skills/thermonuclear-code-quality" \
  "$root/skills/thermonuclear-deep-review" "$shared/"

roles=$(jq -r 'del(."//") | keys[]' "$root/packages/pi-shared/src/role-skills.json")
for role in $roles; do
  for host in omp claude codex; do
    "$root/scripts/install-role-files.sh" \
      --role "$role" --host "$host" \
      --target-dir "$out/$role/$host/skills" \
      --roles-source /nonexistent \
      --shared-skills "$shared" \
      --community-root "superpowers=$community/superpowers/skills" \
      --community-root "compound-engineering=$community/compound-engineering/skills"
    for skill in using-dispatch asking-well dispatch-writing-specs plain-words envoy agent-secrets; do
      test -s "$out/$role/$host/skills/$skill/SKILL.md" ||
        { echo "stage-role-files: $role has no skill $skill for $host" >&2; exit 1; }
    done
  done
done
bun "$root/scripts/role-agents.ts" --out "$out"
