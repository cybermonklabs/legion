#!/usr/bin/env bash
# people-lost-repair.sh: the tests of the repair after the review, and then the same tests with each of its rules undone; a rule whose tests stay green is not held by them
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
A=internal/dispatch/api
own=0; go vet -tags testhooks ./$A ./$A/core ./$A/tests/access ./cmd/listener 2>&1 | head -30; [ "${PIPESTATUS[0]}" = 0 ] || { echo "=== it does not compile"; exit 1; }
run() { go test -tags testhooks -count=1 -timeout 20m -v -run "$2" $3 "$1" 2>&1 | grep -aE '^(ok|FAIL|#|panic)|^ *--- |_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' | grep -v 'storetest\|cloned from' | cut -c1-500 | head -120; rc=${PIPESTATUS[0]}; echo "=== $1 $2 rc=$rc"; [ $rc = 0 ] || own=1; }
S='TestAnOpenSocketClosesOnce' C='TestARepeatedCreateAnswersNoIssueOfALostProject' N='TestATokenThatNeverNamedAProjectIsHeldToNone' L='TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey' R='TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne'
run ./$A/tests/access "$S|$C|$N|$L|$R"
run ./$A/tests/access "$S" -race
run ./cmd/listener 'TestAnOpenSocketClosesByTheBrokersAnswer'
undo() {
  file=$1; cp "$file" "$TMPDIR/undo.$$"
  [ "$(grep -cF -- "$2" "$file")" = 1 ] || { echo "=== undo $1: its place is not there once"; own=1; return; }
  OLD=$2 NEW=$3 perl -0pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/' "$file"
  go test -tags testhooks -count=1 -timeout ${5:-10m} -run "$4" "./$A/tests/access" 2>&1 | grep -aE '^(ok|FAIL|#|panic)|^ *--- |_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' | grep -v 'storetest\|cloned from' | cut -c1-420 | head -14; echo "=== undone in $file: $2: rc=${PIPESTATUS[0]}"
  cp "$TMPDIR/undo.$$" "$file"; rm -f "$TMPDIR/undo.$$"
}
undo $A/broker_token.go 'requireSameBrokerActor(caller, kept.Admitted())' 'func(ciphertoken.Caller) error { return nil }(caller)' "$S" 10m
perl -0pi -e 's/(\tcaller\.KeyThumbprint = kept\.answer\.Thumbprint)(\n\treturn caller, v\.began\.Add\(kept\.deadline\), nil)/\t_ = kept.answer.Thumbprint$2/' internal/ciphertoken/brokertoken.go; git diff --stat -- internal/ciphertoken | cat
go test -tags testhooks -count=1 -timeout 150s -run "$S" ./$A/tests/access 2>&1 | grep -aE '^(ok|FAIL|#|panic)|^ *--- |_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+:' | grep -v 'storetest\|cloned from' | cut -c1-420 | head -14; echo "=== undone: the key of a renewed caller: rc=${PIPESTATUS[0]}"
perl -0pi -e 's/\t_ = kept\.answer\.Thumbprint\n/\tcaller.KeyThumbprint = kept.answer.Thumbprint\n/' internal/ciphertoken/brokertoken.go
[ "${ONLY:-}" != sockets ] || exit $own
undo $A/route_api_v1_issues+post.go 'AuthorizeStoredSuccess: (*core.Server).AuthorizeStoredIssue,' '' "$C"
undo $A/route_api_v2_issues+post.go 'AuthorizeStoredSuccess: s.AuthorizeStoredIssue,' '' "$C"
undo $A/core/project_scope.go 'token != nil && token.LostProjects &&' 'token != nil && len(token.Projects) == 0 &&' "$N"
undo $A/results.go 'if !caller.Tied() {' 'if caller.Key() == "" {' "$R"
undo $A/results_retract.go 'if !caller.Tied() {' 'if caller.Key() == "" {' "$R"
undo $A/core/issue_create.go 'if caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), project, private)' 'if caller.Key() != "" && !access.CredentialCovers(ListedCredential(ctx, caller), project, private)' "$L"
undo $A/core/issue_parent.go '(caller.Tied() && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate))' '(caller.Key() != "" && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate))' "$L"
undo $A/core/issue_parent.go 'if targetProject != project && caller.Tied() &&' 'if targetProject != project && caller.Key() != "" &&' "$L"
exit $own
