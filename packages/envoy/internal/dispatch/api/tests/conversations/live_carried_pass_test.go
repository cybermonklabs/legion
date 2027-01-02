//go:build testhooks

package conversations_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheLiveEventsOfACarriedPassFollowTheRuleOfTheLists(t *testing.T) {
	t.Parallel()
	rig := newPrivacyRig(t, nil, false)
	rig.putVaultUnderPublic(t)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.public, "verification.md",
		apitest.CheckStatesBlock("seen", "", "The public issue runs this one.")+apitest.CheckStatesBlock("unseen", "", "VAULT's issue runs this one."))
	apitest.WriteHeadOf(t, rig.Database, "acme/widgets", 7, rig.public, apitest.PrEventOf("opened", apitest.FormerA, 0))
	record := func(issue, check string) string {
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "alice", apitest.ResultBody(
			"dispatch://"+rig.public+"/artifact/verification-md#b-"+check, "pass", apitest.FormerA,
			map[string]any{"run": "bash " + check + ".sh", "run_branch": "main", "surface": "cli"})).ID
	}
	carried := map[string]string{}
	for check, source := range map[string]string{"seen": rig.public, "unseen": rig.vault} {
		record(source, check)
		carried[check] = record(rig.public, check)
		apitest.SeedExec(t, rig.Database, "make "+carried[check]+" a carried pass", `update check_results set carried_from = commit_sha where id = $1::uuid`, carried[check])
	}
	pages := map[string][]*feedPage{}
	for _, login := range []string{bob, carol} {
		pages[login] = []*feedPage{rig.open(t, login), rig.open(t, login)}
		pages[login][0].subscribe(t, nil)
	}
	since := apitest.EventHead(t, rig.Database)
	words := map[string][]string{}
	for check, id := range carried {
		role, reason, counted := "the role of the "+check+" pass", "the reason of the "+check+" pass", "counted-"+check
		words[check] = []string{role, reason, counted}
		apitest.SeedExec(t, rig.Database, "count the result for "+counted, `update check_results set role = $2 where id = $1::uuid`, id, counted)
		for _, event := range []model.Event{
			{Type: "result.recorded", Payload: model.CheckResultEventPayload{ResultID: id, Issue: rig.public, CheckIssue: rig.public, Role: role}},
			{Type: "result.retracted", Payload: model.CheckResultRetractedEventPayload{ResultID: id, Issue: rig.public, CheckIssue: rig.public, Reason: reason}},
			{Type: model.CheckStateChangedEventType, Payload: model.CheckStateChangedEventPayload{Issue: rig.public, Roles: []string{counted}, Results: []string{id}}},
		} {
			event.IssueKey = &rig.public
			rig.append(t, event)
		}
	}
	last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
	for login, opened := range pages {
		opened[1].subscribe(t, &since)
		for at, page := range opened {
			page.through(t, last)
			for check, told := range words {
				for _, word := range told {
					if want := login == bob || check == "seen"; page.names(word) != want {
						t.Errorf("%s, replayed %t, got %q: %t, want %t", login, at == 1, word, page.names(word), want)
					}
				}
			}
		}
	}
}
