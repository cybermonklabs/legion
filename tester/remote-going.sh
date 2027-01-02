set -uo pipefail
export DISPATCH_TEST_LAZY_TEMPLATES=1
git fetch --quiet --filter=blob:none --depth=400 origin main 2>/dev/null || true
head=$(git rev-parse HEAD)
f=packages/envoy/internal/dispatch/api/tests/going/zz_going_test.go
printf '%s' "$ZG" | base64 -d | gunzip > /tmp/zz_going_test.go
run() { cp /tmp/zz_going_test.go $f; (cd packages/envoy && go test -count=1 -tags testhooks -timeout 20m -v -run '^TestZTGoingRunOfAReadRow$' ./internal/dispatch/api/tests/going) > /tmp/$1.log 2>&1; echo "RUN-SET $1 at $(git rev-parse HEAD) exit=$?"; grep -E 'zz_going_test.go|^(=== RUN|--- |\s+--- |PASS|FAIL|ok|panic)' /tmp/$1.log | cut -c1-600; }
run head
echo "the program lines that make the row read only, put back to what e70bd15727 had"
rm -f $f
git fetch --quiet --filter=blob:none origin e70bd15727a43d04988ef20e57e6d5bcb7107504
git checkout --quiet e70bd15727a43d04988ef20e57e6d5bcb7107504 && run base
