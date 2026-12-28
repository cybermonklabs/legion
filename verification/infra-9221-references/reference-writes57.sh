#!/usr/bin/env bash
set -euo pipefail
: "${RT_ROOT:?}" "${RT_INPUTS:?}" "${RT_ARTIFACTS:?}" "${DISPATCH_TEST_DATABASE_URL:?}"
cd "$RT_ROOT"
[[ $(git rev-parse HEAD) == 5aceb73bc8d377b0256ef7cd1bc32d6431463f4e && -z $(git status --porcelain) ]]
python3 -c 'import os, urllib.parse; assert urllib.parse.urlsplit(os.environ["DISPATCH_TEST_DATABASE_URL"]).hostname in ("127.0.0.1", "localhost")'
mkdir -p "$RT_ARTIFACTS"
cp "$RT_INPUTS/write-guards.go" packages/envoy/internal/dispatch/api/task64_supported_anchor_writers_test.go
cp "$RT_INPUTS/write-guards.go" "$RT_ARTIFACTS/write-guards.go"
(cd packages/envoy && go test -parallel 1 -count=1 -timeout 8m -json -run '^(TestTask64SupportedAnchorWriters|TestNoItemOfAnIssueIsAnchoredToAnotherIssuesDocument|TestRestoreAnswersRestoreNotAvailable|TestARestoreIsAnsweredWhileTheDocumentsOwnerLockIsHeld|TestADocumentOfAnIssueStandsInTheIssuesProject)$' ./internal/dispatch/api) | tee "$RT_ARTIFACTS/api.jsonl"
python3 - "$RT_ARTIFACTS/api.jsonl" <<'PY'
import json, pathlib, sys
records = [json.loads(line) for line in pathlib.Path(sys.argv[1]).read_text().splitlines()]
assert not any(event.get('Action') in {'skip', 'fail'} for event in records)
passed = {event['Test'] for event in records if event['Action'] == 'pass' and 'Test' in event}
required = {
    'TestTask64SupportedAnchorWriters',
    'TestNoItemOfAnIssueIsAnchoredToAnotherIssuesDocument',
    'TestRestoreAnswersRestoreNotAvailable',
    'TestARestoreIsAnsweredWhileTheDocumentsOwnerLockIsHeld',
    'TestADocumentOfAnIssueStandsInTheIssuesProject',
}
assert required <= passed, required - passed
leaves = {name for name in passed if name.startswith('TestTask64SupportedAnchorWriters/') and name.count('/') == 2}
assert leaves == {f'TestTask64SupportedAnchorWriters/{version}/{kind}' for version in ('v1', 'v2') for kind in ('asks', 'comments')}, leaves
for name in sorted(passed):
    print(name)
PY
git diff --exit-code
