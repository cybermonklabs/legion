//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func verdictAct(attester string, pull bool, body map[string]any) issueAct {
	old, internal := "/attestations/1/build/"+attester+"/1", "/attestations/1/build/"+attester+"/1"
	if pull {
		old, internal = "/pull-request-attestations/1/build/"+attester+"/1/Acme/widgets/7", internal+"?repository=Acme/widgets&pull_request=7"
	}
	return issueAct{old: actForm{method: http.MethodPut, path: old, body: body}, internal: actForm{method: http.MethodPut, path: internal, body: body}}
}

func TestAVerdictIsRecordedTheSameAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	f := newIssueActs(t, independentTasks("build")...)
	daemon := apitest.DaemonSessionOf(core.LegionProjectOfForTest(f.Issue.Key))
	verdict := func(word string, attempt int) map[string]any {
		return apitest.WithFields(apitest.AttestationBody(daemon, uuid.NewString(), word), map[string]any{"attempt": attempt})
	}
	for _, pull := range []bool{false, true} {
		t.Run(fmt.Sprintf("of a pull request: %t", pull), func(t *testing.T) {
			f.requireSameRefusals(t, verdictAct("tester", pull, verdict("pass", 2)))
			f.requireSameWrite(t, "the verdict", verdictAct("tester", pull, verdict("pass", 2)), verdictAct("reviewer", pull, verdict("read", 2)), f.Daemon)

			for index, attester := range []string{"tester", "reviewer"} {
				key, internalFirst := uuid.NewString(), index == 1
				later := verdictAct(attester, pull, verdict("fail", 3))
				first := apitest.WantStatus(t, "the later verdict", f.at(t, later, internalFirst, f.Daemon, key), http.StatusOK)
				repeat := f.at(t, later, !internalFirst, f.Daemon, key)
				if repeat.Code != first.Code || !apitest.Replayed(repeat) || repeat.Body.String() != first.Body.String() {
					t.Errorf("the keyed repeat of %s's verdict answered %d %s (replayed: %t), want the first answer %s",
						attester, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), first.Body.String())
				}
				earlier := verdictAct(attester, pull, verdict("pass", 1))
				stands := apitest.WantStatus(t, "a verdict of an earlier attempt", f.at(t, earlier, true, f.Daemon, ""), http.StatusOK)
				if record := apitest.DecodeBody[model.AttestationRecord](t, stands); record.Verdict != "fail" || record.Attempt != 3 || (record.PullRequest != nil) != pull {
					t.Errorf("after a verdict of an earlier attempt the record is %s, want the later one", stands.Body.String())
				}
			}
		})
	}
	const path = "/attestations/1/build/tester/1"
	for what, query := range map[string]string{
		"a repository alone":          "?repository=acme/widgets",
		"a pull request alone":        "?pull_request=7",
		"a repository with no owner":  "?repository=widgets&pull_request=7",
		"a repository of three parts": "?repository=a/b/c&pull_request=7",
		"a pull request with no name": "?repository=acme/widgets&pull_request=0",
	} {
		f.requireRefused(t, what, actForm{method: http.MethodPut, path: path + query, body: verdict("pass", 4)}, apicode.StepInput)
	}
}
