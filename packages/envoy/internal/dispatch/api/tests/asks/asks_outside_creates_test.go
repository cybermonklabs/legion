//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnEmptyQuestionOpensNoAsk(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t)
	issue := apitest.CreateOutsideIssue(t, rig.handler, "EMPTY", "An empty question", "The quick brown fox.\n")
	document := testserver.CreateProjectDocument(t, rig.handler, "EMPTY", "Design notes", "The quick brown fox.\n").ID
	events := len(outsideEventsOf(t, rig.handler, issue.Key))

	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []string{"/issues/" + issue.Key, "/artifacts/" + document} {
			for _, question := range []string{"", " \r\n\t\u00a0"} {
				requireAgreementRefusal(t, version+" ask of an empty question on "+owner,
					apitest.OutsideSession("session-asks-nothing").Send(t, rig.handler, http.MethodPost, "/api/"+version+owner+"/asks",
						map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}}}),
					http.StatusBadRequest, "INVALID_ASK")
			}
		}
	}

	if asks := apitest.OutsideAsksOf(t, rig.handler, issue.Key, "all"); len(asks) != 0 {
		t.Errorf("the refused asks left %s on the issue, want none", apitest.AsJSON(t, asks))
	}
	if asks := apitest.OutsideRead[apitest.OutsideAskPage](t, rig.handler, "/api/v2/artifacts/"+document+"/asks?state=all"); asks.Total != 0 {
		t.Errorf("the refused asks left %s on the document, want none", apitest.AsJSON(t, asks))
	}
	if after := len(outsideEventsOf(t, rig.handler, issue.Key)); after != events {
		t.Errorf("the refused asks appended %d events, want none", after-events)
	}
}

type outsideRelated struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Href string `json:"href"`
}

type outsideAdvice struct {
	IssueStatus             string `json:"issue_status"`
	SessionWritesSinceHuman int    `json:"session_writes_since_human"`
	YourOpenAsks            []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
	} `json:"your_open_asks"`
	DeclinedAsks []struct {
		ID       string `json:"id"`
		Question string `json:"question"`
		Note     string `json:"note"`
	} `json:"declined_asks"`
	Suggestions *struct {
		Outcome string           `json:"outcome"`
		Related []outsideRelated `json:"related"`
	} `json:"suggestions"`
}

func TestAV2AskAnswersItsAdviceAndTheItemsLikeIt(t *testing.T) {
	t.Parallel()
	rig := newOutsideRig(t, func(options *testserver.TestServerOptions) { options.RelatedBound = apitest.SharedWaitBound(t) })
	like := apitest.CreateOutsideIssue(t, rig.handler, "ADVICE", "Pick a transport for the zymurgy ledger's public API", "")
	apitest.CreateOutsideIssue(t, rig.handler, "ADVICE", "Harbour crane schedule", "")
	issue := apitest.CreateOutsideIssue(t, rig.handler, "ADVICE", "Decide three things", "A spec.\n")
	document := testserver.CreateProjectDocument(t, rig.handler, "ADVICE", "Design notes", "# Design notes\n").ID
	session := apitest.OutsideSession("session-takes-advice")
	type advised struct {
		apitest.OutsideAsk
		Advice *outsideAdvice `json:"advice"`
	}
	open := func(target, question string) advised {
		t.Helper()
		return apitest.DecodeBody[advised](t, session.Must(t, rig.handler, http.MethodPost, "/api/v2"+target+"/asks", map[string]any{"question": question}, http.StatusCreated))
	}
	declined := open("/issues/"+issue.Key, "Which font does the ledger use?")
	apitest.OutsidePerson("alice").Must(t, rig.handler, http.MethodPut, "/api/v2/asks/"+declined.ID+"/state",
		map[string]any{"state": "declined", "reason": "Decide it yourself."}, http.StatusOK)
	waiting := open("/issues/"+issue.Key, "Which day does it ship?")

	asked := open("/issues/"+issue.Key, "Should the zymurgy ledger's public API use REST or GraphQL?")

	if asked.State != "open" || asked.Author != session.Actor() || asked.Advice == nil {
		t.Fatalf("the v2 ask answers %s, want the session's open ask with advice", apitest.AsJSON(t, asked))
	}
	advice := *asked.Advice
	status := apitest.OutsideRead[struct {
		Status string `json:"status"`
	}](t, rig.handler, "/api/v2/issues/"+issue.Key).Status
	if advice.IssueStatus != status || advice.SessionWritesSinceHuman != 2 {
		t.Errorf("the advice names status %q and %d writes since a person's, want %q and 2", advice.IssueStatus, advice.SessionWritesSinceHuman, status)
	}
	if len(advice.YourOpenAsks) != 1 || advice.YourOpenAsks[0].ID != waiting.ID || advice.YourOpenAsks[0].Question != waiting.Question {
		t.Errorf("the advice names the open asks %+v, want %s alone", advice.YourOpenAsks, waiting.ID)
	}
	if len(advice.DeclinedAsks) != 1 || advice.DeclinedAsks[0].ID != declined.ID || advice.DeclinedAsks[0].Question != declined.Question ||
		advice.DeclinedAsks[0].Note != "Decide it yourself." {
		t.Errorf("the advice names the declined asks %+v, want %s with its note", advice.DeclinedAsks, declined.ID)
	}

	onDocument := open("/artifacts/"+document, "Does the zymurgy ledger's public API keep its transport?")
	for where, suggestions := range map[string]*outsideAdvice{"on the issue": asked.Advice, "on the document": onDocument.Advice} {
		if suggestions == nil || suggestions.Suggestions == nil || suggestions.Suggestions.Outcome != "found" {
			t.Fatalf("the v2 ask %s answers the advice %s, want the items like it, found", where, apitest.AsJSON(t, suggestions))
		}
		if !slices.ContainsFunc(suggestions.Suggestions.Related, func(item outsideRelated) bool {
			return item.Kind == "issue" && item.ID == like.Key && item.Href == "/issues/"+like.Key
		}) {
			t.Errorf("the v2 ask %s names the related items %s, want %s among them", where, apitest.AsJSON(t, suggestions.Suggestions.Related), like.Key)
		}
	}
	if advice := onDocument.Advice; advice.IssueStatus != "" || advice.YourOpenAsks != nil {
		t.Errorf("the v2 ask on a project document answers %s, want no advice of an issue", apitest.AsJSON(t, advice))
	}
}
