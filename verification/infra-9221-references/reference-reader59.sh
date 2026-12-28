#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}"
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == 5aceb73bc8d377b0256ef7cd1bc32d6431463f4e && -z $(git status --porcelain) ]]
mkdir -p "$RT_ARTIFACTS"
git apply --index "$RT_INPUTS/server.patch"
[[ $(git write-tree) == 22be4577b673d05e4f3f3523fb61035f847ef439 ]]
git apply --index "$RT_INPUTS/reader.patch"
combined=$(git write-tree)
[[ $combined == 58e8205912c543d95ade36fddc3723736e565eb9 ]]
printf '%s\n' "$combined" > "$RT_ARTIFACTS/tree.txt"
[[ $(bun --version) == $(tr -d '\r\n' < .bun-version) ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts 2>&1 | tee "$RT_ARTIFACTS/gen-api.log"
sha256sum packages/contracts/schemas/dispatch-openapi{,-v2}.json | tee "$RT_ARTIFACTS/aggregate-digests.txt"

focused() {
    (cd packages/envoy-client && bun run test:main src/__tests__/dispatch-execute.test.ts --test-name-pattern 'the refused read bounds its single filtered fallback') 2>&1 | tee "$RT_ARTIFACTS/$1.log"
}

renderer=packages/envoy-client/src/dispatch-commands/render-issue.ts
controls=0
for arm in missing-kind-filter unbounded-output; do
    python3 - "$renderer" "$arm" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
mutation = {
    'missing-kind-filter': ('{ to: dispatchIssueRef(issue), kind: SET_ON_PURPOSE_EDGES_IN }', '{ to: dispatchIssueRef(issue) }'),
    'unbounded-output': ('pageBacklinks(issue.key, backlinks, DEFAULT_ISSUE_BACKLINKS_LIMIT, 0)',
                         'pageBacklinks(issue.key, backlinks, graph.purposefulOnly ? backlinks.length : DEFAULT_ISSUE_BACKLINKS_LIMIT, 0)'),
}[sys.argv[2]]
source = path.read_text()
assert source.count(mutation[0]) == 1
path.write_text(source.replace(*mutation))
PY
    if focused "$arm"; then
        echo "Control $arm passed unexpectedly" >&2
        controls=1
    elif ! grep -Eq '^\(fail\).*the refused read bounds its single filtered fallback' "$RT_ARTIFACTS/$arm.log"; then
        echo "Control $arm did not run its test" >&2
        controls=1
    fi
    git restore --worktree -- "$renderer"
done

client=0
types=0
generator=0
(cd packages/envoy-client && bun run test:main src/__tests__/dispatch-execute.test.ts src/__tests__/dispatch-cli.test.ts src/__tests__/dispatch-command-surface.test.ts src/__tests__/dispatch-as-of.test.ts) 2>&1 | tee "$RT_ARTIFACTS/client.log" || client=$?
(cd packages/envoy-client && bun run typecheck) 2>&1 | tee "$RT_ARTIFACTS/typecheck.log" || types=$?
(cd packages/contracts && bun run check:go) 2>&1 | tee "$RT_ARTIFACTS/generated-go.log" || generator=$?
printf 'controls %s\nclient %s\ntypecheck %s\ngenerated Go %s\n' "$controls" "$client" "$types" "$generator" | tee "$RT_ARTIFACTS/status.txt"
git diff --exit-code
[[ $(git write-tree) == "$combined" ]]
grep -Eq '^\(pass\).*the refused read bounds its single filtered fallback' "$RT_ARTIFACTS/client.log"
grep -Eq '^\(pass\).*a fallback with no purposeful links' "$RT_ARTIFACTS/client.log"
grep -Eq 'Ran [1-9][0-9]* tests across 4 files' "$RT_ARTIFACTS/client.log"
(( controls == 0 && client == 0 && types == 0 && generator == 0 ))
