#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-queries-retry.XXXXXXXX")
out=/work/heading-queries-retry-results
api=packages/envoy/internal/dispatch/api
fixture="$api/v1_member_bytes_test.go"
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --
env GIT_INDEX_FILE="$stage/candidate.index" git read-tree "$base"
env GIT_INDEX_FILE="$stage/candidate.index" git apply --cached "$stage/heading-visible.patch"
tree=$(env GIT_INDEX_FILE="$stage/candidate.index" git write-tree)
[[ $tree == "$(<"$stage/heading-visible.tree")" ]]
cp "$fixture" "$stage/v1_member_bytes_test.go"
[[ ! -e $api/w19_query_receipt_test.go ]]
cp "$stage/w19-query-retry.go" "$api/w19_query_receipt_test.go"
python3 - "$fixture" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
text = path.read_text()
changes = (
    ('envoyURL: listener.URL, settle: time.Hour}', 'envoyURL: listener.URL, settle: time.Hour, tracer: w19RequestTracer{}}'),
    ('handler http.Handler, target string, trees bool)', 'handler http.Handler, database *store.Store, target string, trees bool)'),
    ('\tresponse := httptest.NewRecorder()\n\thandler.ServeHTTP(response, request)\n\treturn response\n}', '\trequest, finish := w19MeasureRequest(t, request, database, trees)\n\tdefer finish()\n\tresponse := httptest.NewRecorder()\n\thandler.ServeHTTP(response, request)\n\treturn response\n}'),
    ('v1MemberRead(t, f.handler, read.target, trees)', 'v1MemberRead(t, f.handler, f.database, read.target, trees)'),
)
for before, after in changes:
    assert text.count(before) == 1, before
    text = text.replace(before, after)
path.write_text(text)
PY
measure() (
  local arm=$1 fault=$2
  cd packages/envoy
  env W19_QUERY_FAULT="$fault" DISPATCH_V1_MEMBER_BYTES_CAPTURE_DIR="$out/$arm" \
    go test ./internal/dispatch/api -run '^TestTheV1AnswersKeepEveryOtherByte$' -v -count=1 2>&1 | tee "$out/$arm.log"
  grep -q '^--- PASS: TestTheV1AnswersKeepEveryOtherByte ' "$out/$arm.log"
)
measure baseline 0
measure extra-read 1
git read-tree -m -u "$base" "$tree"
[[ $(git write-tree) == "$tree" ]]
[[ $(git diff --name-only) == "$fixture" ]]
measure heading 0
python3 - "$out/baseline.log" "$out/extra-read.log" "$out/heading.log" <<'PY'
from pathlib import Path
import re
import sys

pattern = re.compile(r'W19_SQL (/api/v1/\S+) trees=(false|true) calls=(\d+)')
expected = {(path, trees) for path in ('/api/v1/inbox', '/api/v1/me/replies') for trees in ('false', 'true')}


def observed(path):
    rows = pattern.findall(Path(path).read_text())
    assert len(rows) == len(expected), rows
    values = {(path, trees): int(count) for path, trees, count in rows}
    assert values.keys() == expected and all(values.values()), values
    return values


baseline, fault, heading = map(observed, sys.argv[1:])
for shape in sorted(baseline):
    assert fault[shape] == baseline[shape] + 1, (shape, baseline[shape], fault[shape])
    assert heading[shape] == baseline[shape], (shape, baseline[shape], heading[shape])
    print(f'{shape[0]} trees={shape[1]} baseline={baseline[shape]} extra-read={fault[shape]} heading={heading[shape]}')
PY
cp "$stage/v1_member_bytes_test.go" "$fixture"
rm -- "$api/w19_query_receipt_test.go"
git diff --exit-code --stat
printf 'W19_HEADING_QUERY_TREE %s\n' "$tree" | tee "$out/verdict"
