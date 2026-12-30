//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type hiddenResultClose struct {
	name, method, path, field string
	dryRun, marked            bool
}

var hiddenResultCloses = []hiddenResultClose{
	{name: "PATCH v1", method: http.MethodPatch, path: "/api/v1/issues/%s", field: "status"},
	{name: "PATCH v2", method: http.MethodPatch, path: "/api/v2/issues/%s", field: "status"},
	{name: "status change", method: http.MethodPost, path: "/api/v1/issues/%s/status-change", field: "status", dryRun: true},
	{name: "status write", method: http.MethodPost, path: "/api/v2/issues/%s/status-writes", field: "status", marked: true},
	{name: "state", method: http.MethodPut, path: "/api/v2/issues/%s/state", field: "state", dryRun: true},
}

func (c hiddenResultClose) send(t *testing.T, rig testserver.HiddenResultsRig, key, who string, dryRun bool) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{c.field: "done"}
	if dryRun {
		body["dry_run"] = true
	}
	if c.marked {
		body["expected_sequence"], body["write_id"] = apitest.ReadMarkedIssueState(t, rig.Database, key).LastSeq, uuid.NewString()
	}
	return apitest.DispatchRequest(t, rig.Handler, c.method, fmt.Sprintf(c.path, key), body, who)
}

func TestAHiddenResultDecidesACloseWhoeverAsks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	owners, fails := make([]string, len(hiddenResultCloses)), make([]string, len(hiddenResultCloses))
	for index, route := range hiddenResultCloses {
		owner, hidden := rig.Verified(t, "Closed by "+route.name, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
		head := rig.Merged(t, owner, 20+index)
		rig.Record(t, owner, owner, "k1", "implementer", "pass", head)
		rig.Record(t, owner, hidden, "k2", "tester", "pass", head)
		owners[index], fails[index] = owner, rig.Record(t, owner, hidden, "k1", "tester", "fail", head)
		rig.Finish(t, hidden)
		apitest.ReadResults(t, rig.Handler, owner)
	}
	rig.MakePrivate(t)
	testserver.SettledResultsCut(t, rig.Database, rig.Served)
	for index, route := range hiddenResultCloses {
		t.Run(route.name, func(t *testing.T) {
			owner := owners[index]
			for _, dryRun := range slices.Compact([]bool{route.dryRun, false}) {
				member := route.send(t, rig, owner, testserver.HiddenResultsMember, dryRun)
				apitest.CloseCheckRefusal(t, member, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
				for _, who := range []string{testserver.HiddenResultsOutsider, testserver.HiddenResultsLimited} {
					if refused := route.send(t, rig, owner, who, dryRun); refused.Code != member.Code || refused.Body.String() != member.Body.String() {
						t.Errorf("the close by %s (dry_run %t) answers %d %s, and a member of both projects reads %d %s", who, dryRun,
							refused.Code, refused.Body, member.Code, member.Body)
					}
				}
			}
			apitest.CloseCheckStatus(t, rig.Database, owner, "triage", false)
			rig.Retract(t, fails[index])
			if route.dryRun {
				apitest.RequireTaken(t, "preview the close once the hidden fail is retracted", route.send(t, rig, owner, testserver.HiddenResultsOutsider, true), http.StatusOK)
				apitest.CloseCheckStatus(t, rig.Database, owner, "triage", false)
			}
			apitest.RequireTaken(t, "close by the hidden pass once the hidden fail is retracted", route.send(t, rig, owner, testserver.HiddenResultsOutsider, false), http.StatusOK)
			apitest.CloseCheckStatus(t, rig.Database, owner, "done", true)
		})
	}
}

func TestTheEndOfAnOutageCountsHiddenResults(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	send := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/legion-outages", "daemon", body)
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		return rig.Serve(request)
	}
	joined := send(apitest.OutageJoin(1, 1, apitest.BrokerTestProject+"-1/task", "launch refused"))
	apitest.RequireTaken(t, "open the outage", joined, http.StatusOK)
	owner := apitest.DecodeBody[core.LegionOutageRecordForTest](t, joined).Issue
	hidden := rig.Recorder(t, owner, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := rig.Merged(t, owner, 20)
	rig.Record(t, owner, hidden, "k1", "tester", "pass", head)
	fail := rig.Record(t, owner, hidden, "k1", "tester", "fail", head)
	rig.Finish(t, hidden)
	rig.MakePrivate(t)

	end := map[string]any{"action": "end", "item": 1, "effect": 2}
	apitest.CloseCheckRefusal(t, send(end), http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
	rig.Retract(t, fail)
	apitest.RequireTaken(t, "end the outage by the hidden pass", send(end), http.StatusOK)
	apitest.CloseCheckStatus(t, rig.Database, owner, "done", true)
}

func TestAHiddenFailDuringACloseHoldsIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	closes := slices.DeleteFunc(slices.Clone(hiddenResultCloses), func(route hiddenResultClose) bool { return route.marked })
	owners, recorders, heads := make([]string, len(closes)), make([]string, len(closes)), make([]string, len(closes))
	for index, route := range closes {
		owners[index], recorders[index] = rig.Verified(t, "Raced by a hidden fail through "+route.name, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		heads[index] = rig.Merged(t, owners[index], 20+index)
		rig.Record(t, owners[index], owners[index], "k1", "implementer", "pass", heads[index])
	}
	rig.MakePrivate(t)
	deps := api.ServerDepsForTest(rig.Served)
	documents := deps.Docs
	for index, route := range closes {
		t.Run(route.name, func(t *testing.T) {
			fail := ""
			deps.Docs = &afterCloseSettlementDocs{API: documents, after: func() {
				fail = rig.Record(t, owners[index], recorders[index], "k1", "", "fail", heads[index])
			}}
			defer func() { deps.Docs = documents }()
			answer := route.send(t, rig, owners[index], testserver.HiddenResultsOutsider, false)
			if fail == "" {
				t.Fatal("the close did not settle its document before its write")
			}
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (unknown, pass_and_fail)")
			testserver.RequireHidesResults(t, "the refusal", answer.Body.String(), recorders[index], fail)
			apitest.CloseCheckStatus(t, rig.Database, owners[index], "triage", false)
		})
	}
}

func TestAHiddenResultDecidesAVerifiedCloseWhoeverAsks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHiddenResultsRig(t)
	apitest.SeedExec(t, rig.Database, "the default branch of "+apitest.CloseRepo,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.CloseRepo)
	apitest.PublishGatedSteps(t, rig.Handler, apitest.BrokerTestProject, []string{})
	owner, hidden := rig.Verified(t, "Delivered by its checks",
		apitest.CloseDocumentCheck+"\n:::check{#d2 when=\"default_branch\"}\nThe trunk renders the document.\n:::\n")
	rig.Record(t, owner, owner, "d2", "implementer", "pass", apitest.MergeCommit)
	rig.Record(t, owner, hidden, "d1", "tester", "pass", apitest.MergeCommit)
	fail := rig.Record(t, owner, hidden, "d1", "tester", "fail", apitest.IntegrationCommit)
	rig.Finish(t, hidden)
	apitest.ReadResults(t, rig.Handler, owner)
	rig.MakePrivate(t)
	testserver.SettledResultsCut(t, rig.Database, rig.Served)

	path := "/api/v2/issues/" + owner + "/close"
	blockers := func(who string) []core.IssueCloseBlocker {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, who)
		apitest.RequireTaken(t, who+" reads the close", response, http.StatusOK)
		testserver.RequireHidesResults(t, who+"'s read of the close", response.Body.String(), hidden, fail)
		return apitest.DecodeBody[api.IssueCloseStateForTest](t, response).Blockers
	}
	request := func(who string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{
			"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, owner).LastSeq,
		}, who)
	}
	readers := []string{testserver.HiddenResultsMember, testserver.HiddenResultsOutsider, testserver.HiddenResultsLimited}
	for _, who := range readers {
		if held := blockers(who); len(held) != 1 || held[0].Rule != apicode.CloseCheckFailed.Name() || !slices.Equal(held[0].Keys, []string{"d1"}) {
			t.Errorf("%s reads the blockers %+v, want CLOSE_CHECK_FAILED for d1 alone", who, held)
		}
	}
	for _, who := range readers[:2] {
		testserver.WantCloseRefused(t, request(who), apicode.CloseCheckFailed, "d1")
	}
	rig.Retract(t, fail)
	for _, who := range readers {
		if held := blockers(who); len(held) != 0 {
			t.Errorf("once the hidden fail is retracted, %s reads the blockers %+v, want none", who, held)
		}
	}
	testserver.WantClosed(t, request(testserver.HiddenResultsOutsider), core.CloseOutcomeClosedForTest)
}
