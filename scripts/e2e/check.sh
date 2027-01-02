#!/bin/bash
# The checks of the joined deletion that no Bazel test makes, for a build Job. Each part runs whatever the one before gave.
# The checkout of the commit is the current directory, with its history.
set -u
root=$PWD
base=${BASE:?the commit of main under the deletion}
last() { tail -n "$1"; }
say() { printf '\nCHECK %s: %s\n' "$1" "$2"; }

bun install --frozen-lockfile --ignore-scripts >/tmp/install.log 2>&1
code=$?; say frozen-install "$code"; [ $code = 0 ] || last 20 </tmp/install.log

for p in claude-envoy pi-envoy pi-legion pi-shared envoy-client; do
  (cd "packages/$p" && bun ../contracts/scripts/gen-api.ts >/dev/null 2>&1; bun x --no-install tsgo --noEmit >"/tmp/types-$p" 2>&1; say "types-$p" "$? $(grep -c 'error TS' "/tmp/types-$p")"; head -n 30 "/tmp/types-$p")
done
(cd scripts && bun x --no-install tsgo --noEmit >/tmp/types-scripts 2>&1; say types-scripts "$? $(grep -c 'error TS' /tmp/types-scripts)"; head -n 30 /tmp/types-scripts)

git diff --name-only --diff-filter=AM "$base" HEAD | grep -E '\.(ts|tsx|json|jsonc)$' | grep -v -e testdata -e bun-timeout -e changes.json >/tmp/changed
xargs bunx biome check --no-errors-on-unmatched </tmp/changed >/tmp/biome.log 2>&1
code=$?; say biome "$code"; last 60 </tmp/biome.log

bunx knip --no-progress >/tmp/knip.log 2>&1; say knip "$?"; last 5 </tmp/knip.log
git worktree add -q --detach /tmp/base "$base" && (cd /tmp/base && bun install --frozen-lockfile --ignore-scripts >/tmp/install-base.log 2>&1; bunx knip --no-progress >/tmp/knip-base.log 2>&1)
strip() { sed -E 's/:[0-9]+:[0-9]+//; s/ +/ /g' "$1" | sort -u; }
comm -13 <(strip /tmp/knip-base.log) <(strip /tmp/knip.log) >/tmp/knip-new
say knip-new "$(wc -l </tmp/knip-new) lines that main does not have"; head -n 80 /tmp/knip-new

# The task agents of each role for Claude Code are those of main's role plugins, byte for byte.
(cd /tmp/base/packages/claude-envoy && bun ../contracts/scripts/gen-api.ts >/dev/null; bun scripts/build.ts --out /tmp/base-build) >/tmp/base-build.log 2>&1; say main-build "$?"; last 5 </tmp/base-build.log
scripts/stage-role-files.sh /tmp/role-files >/tmp/stage.log 2>&1; say stage-role-files "$?"; last 5 </tmp/stage.log
bad=0 seen=0
for role in /tmp/role-files/*/; do
  role=$(basename "$role")
  theirs=/tmp/base-build/legion/roles/$role/agents
  [ -d "$theirs" ] || { echo "no agents of main for $role"; bad=1; continue; }
  seen=$((seen + $(ls "$theirs" | wc -l)))
  diff -r "$theirs" "/tmp/role-files/$role/claude/agents" >/tmp/agents.diff || { bad=1; echo "$role:"; head -n 20 /tmp/agents.diff; }
done
say agents-equal "$bad, $seen agents of main compared"
find /tmp/role-files -name SKILL.md | sed -E 's#/tmp/role-files/([^/]+)/([^/]+)/.*#\1 \2#' | sort | uniq -c

python3 -I scripts/e2e/old-way-gone.py --help >/tmp/gone-help.log 2>&1; last 30 </tmp/gone-help.log
python3 -I scripts/e2e/old-way-gone.py --control a0aafce3ca9a --rev HEAD >/tmp/gone.log 2>&1
say old-way-gone "$?"; grep -vc '^PASS' /tmp/gone.log; grep -v '^PASS' /tmp/gone.log | grep -vE 'packages/(daemon|dispatch|envoy)/' | head -n 120 | cut -c1-400; last 3 </tmp/gone.log
echo CHECKS-END
