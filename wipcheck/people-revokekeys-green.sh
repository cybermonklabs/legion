#!/usr/bin/env bash
# people-revokekeys-green.sh: vet in both build modes, the packages that revoke a sign-in, and the two log lines as the broker's own handler writes them
set -uo pipefail
cd packages/envoy || exit 1
bad=0
say() { printf 'REVOKEKEYS %s rc=%d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
V=(./internal/cipher/... ./cmd/cipher ./cmd/cipher-devrelay ./cmd/cipherd ./cmd/cipher-refgen ./internal/dispatch/api/apitest/...)
go vet "${V[@]}" 2>&1 | grep -v downloading; say 'vet' "${PIPESTATUS[0]}"
go vet -tags testhooks "${V[@]}" 2>&1 | grep -v downloading; say 'vet -tags testhooks' "${PIPESTATUS[0]}"
c=./internal/cipher
go test -tags testhooks -count=1 -p 3 -timeout 20m $c/api $c/enroll $c/store $c/machine $c/oauth $c/oauthstore 2>&1; say 'six packages' $?
go test -tags testhooks -count=1 -p 2 -timeout 20m $c/approval $c/answer ./cmd/cipher-refgen 2>&1; say 'approval, answer, cipher-refgen' $?
go test -tags testhooks -count=1 -v -run '^(TestRevokingASignInEndsItAndLeavesThePersonsOthers|TestRevokingAReplacedAccountEndsWhatItAndNoAccountMade)$' $c/api 2>&1 | grep -E '^(---|ok|FAIL|PASS)|_test.go:'; say 'the two tests by name' "${PIPESTATUS[0]}"
go test -tags testhooks -count=1 -v -run '^(TestTheOperatorEndsASignInAndAMachineLoginWhileDispatchIsAway|TestTheBinaryRevokesAReplacedAccountBySubject)$' ./cmd/cipherd 2>&1 | grep -E '^(---|ok|FAIL|PASS)|_test.go:'; say 'cipherd' "${PIPESTATUS[0]}"
cat >internal/cipher/api/zz_revokekeys_use_test.go <<'GO'
package api_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestZZUseOfTheTwoLines(t *testing.T) {
	out := &logtest.Buffer{}
	logtest.SetDefault(t, logging.NewCloudHandlerThrough(out, logmask.Writer))
	ts := newTestServer(t)
	ts.signIn(t, signInAda, adaBoxOne, signInFleetOne)
	id := ts.personSignIns(t, signInAda)[0].SignInID
	for _, person := range []string{signInGrace, signInAda, signInAda} {
		status, body := ts.ui(t, http.MethodPost, "/v1/person-signins/"+id+"/revoke", map[string]any{"person": person})
		fmt.Printf("USE answer to %s: %d %s\n", person, status, body)
	}
	fmt.Printf("USE lines:\n%s", out.Lines("person sign-in revoked"))
	const many = 400
	for i := range many {
		ts.signInAs(t, testApprover, fmt.Sprintf("%043d", i), signInFleetOne, accountOf(testApprover))
	}
	for range 2 {
		fmt.Printf("USE answer: %+v\n", ts.revokedSubject(t, testApprover, accountOf(testApprover), holderOf(testApprover), 1))
	}
	written := out.Lines("person subject revocation relayed")
	for _, line := range logtest.JSONLines(t, written) {
		thumbprints, _ := line["thumbprints"].([]any)
		named := map[any]bool{}
		for _, thumbprint := range thumbprints {
			named[thumbprint] = true
		}
		fmt.Printf("USE account line: signins %v, different thumbprints %d\n", line["signins"], len(named))
		if len(thumbprints) > 2 {
			line["thumbprints"] = append(thumbprints[:2:2], "...")
		}
		fmt.Printf("USE account line, its list shortened here: %v\n", line)
	}
	fmt.Printf("USE bytes of the account lines: %d\n", len(written))
}
GO
go test -tags testhooks -count=1 -v -run '^TestZZUseOfTheTwoLines$' $c/api 2>&1 | grep -E '^(USE|\{|---|ok|FAIL|PASS)|_test.go:'; say 'use' "${PIPESTATUS[0]}"
rm internal/cipher/api/zz_revokekeys_use_test.go
exit $bad
