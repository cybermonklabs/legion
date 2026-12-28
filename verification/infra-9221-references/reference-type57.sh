#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}"
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == f6f9f2445ef59e8f56881764b338ae3681342d00 && -z $(git status --porcelain) ]]
mkdir -p "$RT_ARTIFACTS"
git apply --index "$RT_INPUTS/reader.patch"
[[ $(git write-tree) == bd1e850c4f3a667926491b4356dea4b12b4dabcb ]]
git write-tree | tee "$RT_ARTIFACTS/reader-tree.txt"
git apply --index "$RT_INPUTS/graph-schema.patch"
schema=packages/contracts/schemas/dispatch-openapi/components/schemas
[[ $(git rev-parse ":$schema/IssueReferences.json") == 8aeaf891caf2e73d04cde413664f47e6d171d4e1 ]]
[[ $(git rev-parse ":$schema/IssueReferenceGraphRead.json") == f0f6636def98a26190886048e8dc963bb0447e1f ]]
combined=$(git write-tree)
printf '%s\n' "$combined" | tee "$RT_ARTIFACTS/tree.txt"
git diff --name-only bd1e850c4f3a667926491b4356dea4b12b4dabcb "$combined" | tee "$RT_ARTIFACTS/schema-paths.txt"
[[ $(wc -l < "$RT_ARTIFACTS/schema-paths.txt") == 2 ]]
[[ $(bun --version) == $(tr -d '\r\n' < .bun-version) ]]
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts 2>&1 | tee "$RT_ARTIFACTS/gen-api.log"
sha256sum packages/contracts/schemas/dispatch-openapi{,-v2}.json | tee "$RT_ARTIFACTS/aggregate-digests.txt"
client=0
types=0
(cd packages/envoy-client && bun run test:main src/__tests__/dispatch-execute.test.ts src/__tests__/dispatch-cli.test.ts) 2>&1 | tee "$RT_ARTIFACTS/client.log" || client=$?
(cd packages/envoy-client && bun run typecheck) 2>&1 | tee "$RT_ARTIFACTS/typecheck.log" || types=$?
printf 'client %s\ntypecheck %s\n' "$client" "$types" | tee "$RT_ARTIFACTS/status.txt"
[[ $client == 0 && $types == 0 ]]
grep -Eq '^[[:space:]]+950 pass$' "$RT_ARTIFACTS/client.log"
git diff --exit-code
[[ $(git write-tree) == "$combined" ]]
