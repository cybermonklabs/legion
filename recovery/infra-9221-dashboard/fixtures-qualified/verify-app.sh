#!/usr/bin/env bash
set -euo pipefail
base=da6ecc53074ad65a5073bf09e5de37475cdd27d4
head=ec98e9ad619793b2b8668600a03a1bb328e064e2
tree=210998f11d442870afc3bd0a2b5fb3b7546371b2
mkdir -p /work/out
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code
[[ $(git write-tree) == 5f5b3a6e982ef80c8693d2af4d1dfea566951d4f ]]
git apply --index "$RT_INPUTS/candidate.patch"
[[ $(git write-tree) == "$tree" ]]
printf 'base=%s\nhead=%s\ntree=%s\n' "$base" "$head" "$tree" | tee /work/out/source.txt
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
status=0
(
  cd packages/dispatch
  bun run test:web --reporter=junit --reporter-outfile=/work/out/event-components.xml \
    web/src/api/event-compatibility.test.ts web/src/features/issue/useIssueComponents.test.tsx
) || status=$?
printf '%s\n' "$status" > /work/out/event-components.status
[[ $(cat .bazelversion) == 8.9.0 ]]
curl --fail --silent --show-error --location https://releases.bazel.build/8.9.0/release/bazel-8.9.0-linux-x86_64 -o /work/tmp/bazel
printf '%s  /work/tmp/bazel\n' bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa | sha256sum -c -
chmod +x /work/tmp/bazel
result=0
env LEGION_BASE_SHA="$base" CI=true GITHUB_ACTIONS=true /work/tmp/bazel --host_jvm_args=-Xmx2048m test --config=ci --nocache_test_results --local_resources=cpu=4 --test_output=errors --build_event_json_file=/work/out/typecheck-app.bep.json --nobuild_event_json_file_path_conversion //packages/dispatch:typecheck_app || result=$?
printf '%s\n' "$result" > /work/out/typecheck-app.status
[[ $status == 0 && $result == 0 ]]
