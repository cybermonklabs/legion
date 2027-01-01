#!/usr/bin/env bash
# people-lostcarry-red.sh: the carried follow-up without the redirect repair: the redirect test, which has to fail; what the repair does to the client's own tests; main's rule for a repeated result where a token lost the check's project; then both vets and the own tests
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
bad=0; C=packages/envoy/internal/dispatch/cipher/client.go; R=packages/envoy/internal/dispatch/api/tests/routes/lost_result_probe_test.go
show() { grep -aE '^ *--- (FAIL|PASS|SKIP)|_test\.go:[0-9]+: |^(ok|FAIL|panic|#)|\.go:[0-9]+:[0-9]+: ' | grep -av 'cloned from' | cut -c1-700 | head -60; }
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestARevokeThatTheBrokersAddressRedirectsIsNotReportedAsDone$' ./internal/dispatch/api/tests/access 2>&1 | show; rc=${PIPESTATUS[0]}; echo "REDIRECT_WITHOUT_THE_REPAIR_EXIT $rc"; [ $rc = 1 ] || bad=1
sed -i 's|HTTP:    &http.Client{Timeout: CallTimeout},|HTTP:    redirects.Refused(\&http.Client{Timeout: CallTimeout}),|' $C; git diff --stat -- $C
go -C packages/envoy test -count=1 -v ./internal/dispatch/cipher 2>&1 | show | grep -v -- '--- PASS'; echo "CLIENT_TESTS_WITH_THE_REPAIR_EXIT ${PIPESTATUS[0]}"; git checkout -q -- $C
cat > $R <<'GO'
//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestLostResultProbe(t *testing.T) {
	rig, parent, child := openChildOfAHiddenParent(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	both := []string{repeatsHidden, repeatsOpen}
	listing := agentOfThePerson(t, rig, "listing", both...)
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	for name, shape := range map[string]func(*ciphertoken.Introspection){
		"lost the hidden one": func(says *ciphertoken.Introspection) { says.Projects, says.IssuedProjects = []string{repeatsOpen}, both },
		"named, for the open one": func(says *ciphertoken.Introspection) { says.ProjectScope, says.Projects = ciphertoken.ProjectScopeNamed, []string{repeatsOpen} },
		"lost every project": func(says *ciphertoken.Introspection) { says.Projects, says.IssuedProjects = []string{}, []string{repeatsHidden} },
		"named, lost its project": func(says *ciphertoken.Introspection) { says.ProjectScope, says.Projects, says.IssuedProjects = ciphertoken.ProjectScopeNamed, []string{}, []string{repeatsHidden} },
	} {
		holder := agentHolding(t, rig, name, shape)
		for _, version := range []string{"/api/v1", "/api/v2"} {
			path, key := version+"/issues/"+child+"/results", uuid.NewString()
			requireWritten(t, "the result", listing.send(t, path, result, key), http.StatusCreated)
			again := holder.send(t, path, result, key)
			t.Logf("PROBE %s %s: %d %s", name, version, again.Code, strings.TrimSpace(again.Body.String()))
			if again.Code < 300 && !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || strings.Contains(again.Body.String(), parent) || strings.Contains(again.Body.String(), repeatsHidden) {
				t.Errorf("%s %s sees the result of the hidden check", name, version)
			}
		}
	}
}
GO
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestLostResultProbe$' ./internal/dispatch/api/tests/routes 2>&1 | show; rc=${PIPESTATUS[0]}; echo "REPEATED_RESULT_PROBE_EXIT $rc"; [ $rc = 0 ] || bad=1; rm $R
for tag in none testhooks; do f=(); [ "$tag" = none ] || f=(-tags "$tag"); go -C packages/envoy vet "${f[@]}" ./internal/dispatch/... ./cmd/dispatch/... 2>&1 | tail -20; rc=${PIPESTATUS[0]}; echo "CARRY_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
bash wipcheck/people-lostnext-own.sh; rc=$?; echo "CARRY_OWN_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "LOSTCARRY_RED_EXIT $bad"; exit $bad
