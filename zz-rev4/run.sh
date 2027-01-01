#!/usr/bin/env bash
# run.sh <processor>: times the edits of an open document that another write or a typing page meets, a deleted row, and added text with a silent server.
set -uo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
[[ $model == *"$1"* ]] || exit 4
echo "HEAD $(git -C "$root" rev-parse HEAD) of $(git -C "$root" rev-parse HEAD^)"
psql "$DISPATCH_TEST_DATABASE_URL" -X -A -t -c "select name || ' = ' || current_setting(name) from pg_settings where name in ('fsync', 'synchronous_commit', 'full_page_writes') order by name"
mkdir -p /work/out
cd "$root/packages/envoy" || exit 5
for form in now before; do
  [[ $form == now ]] || cp "$root/zz-rev4/lostedit-before.txt" internal/dispatch/docs/lostedit.go
  go test $(scripts/nats-server-stamp.sh) -vet=off -v -tags testhooks -count=1 -timeout 50m -run '^TestReviewOpenDocumentTimes$' ./internal/dispatch/api/tests/documents/ 2>&1 | tee "/work/out/review-$form.log" |
    grep --line-buffered -E '^(SHAPE|CONTROL|EDIT|ALL-TRIES|MEDIAN|NOT-JUDGED|REVIEW|WALL|#)|_test\.go:[0-9]+|\.go:[0-9]+:[0-9]+:|--- (FAIL|SKIP)|^panic|^FAIL|^ok|^fatal' | cut -c1-900 | sed -u "s/^/$form /"
  echo "REVIEW $form exit=${PIPESTATUS[0]} edits=$(grep -c '^EDIT ' "/work/out/review-$form.log")"
done
