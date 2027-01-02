rm -f zz-loop.sh
git config user.email x@x; git config user.name x; git add -A; git commit -qm x
cd packages/envoy
T=./internal/dispatch/api/tests/conversations
A="./internal/dispatch/api ./internal/dispatch/api/core ./internal/dispatch/api/core/conversationkit ./internal/dispatch/api/conversations ./internal/dispatch/api/issues ./internal/dispatch/api/issues/issuekit"
echo "== go vet -tags testhooks $A $T ./internal/dispatch/api/tests/delivery"; go vet -tags testhooks $A $T ./internal/dispatch/api/tests/delivery; echo "vet exit $?"
echo "== go vet $A"; go vet $A; echo "vet without the tag exit $?"
echo "== GREEN: go test -count=1 -tags testhooks -timeout 15m $T -run '^TestAWriteToASessionIDLongerThanAnyIsRefusedBeforeItIsStored\$' -v"
go test -count=1 -tags testhooks -timeout 15m $T -run '^TestAWriteToASessionIDLongerThanAnyIsRefusedBeforeItIsStored$' -v > /tmp/o 2>&1; echo "exit $?"; grep -E '^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)' /tmp/o
run() { n=$1; shift; echo "== $n: go test -count=1 -tags testhooks -timeout 10m $*"; go test -count=1 -tags testhooks -timeout 10m "$@" > /tmp/o 2>&1; echo "exit $?"; grep -E '^\s*--- (FAIL|SKIP)|^(ok|FAIL|panic)|refusal_cases_test.go' /tmp/o | cut -c1-400 | head -20; }
run routes ./internal/dispatch/api/tests/routes -run 'OpenAPI|Refusal|Codes|Description|Document|Published'
run routestable ./internal/dispatch/routes/...
run writes ./internal/dispatch/api/tests/writes -run 'Static|Refusal'
echo "== the package without the tag, as the branch had the file"; sed -i '1,2d' $T/long_session_id_test.go; go vet $T 2>&1 | grep -v downloading | head -4 | cut -c1-240; git checkout -q -- $T/long_session_id_test.go
cd ../..
B=$(go env GOPATH)/bin/bazelisk
timeout 300 $B run //:gazelle > /tmp/gz.txt 2>&1; echo "gazelle exit $?; files that it changed: $(git status --short | wc -l)"
timeout 300 $B build //packages/envoy/internal/dispatch/api/core:core > /tmp/b.txt 2>&1; echo "bazel build //packages/envoy/internal/dispatch/api/core:core exit $?"; grep -E "^ERROR|Build completed" /tmp/b.txt | head -5 | cut -c1-300
$B shutdown >/dev/null 2>&1
