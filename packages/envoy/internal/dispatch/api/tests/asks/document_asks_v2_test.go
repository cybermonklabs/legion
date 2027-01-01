//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnIssuesAsksOfOneDocumentPageWithTheOtherOpenAsks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	asker, alice := apitest.OutsideSession("session-asks-of-a-document"), apitest.OutsidePerson("alice")
	issue := apitest.CreateOutsideIssue(t, handler, "DOCASKS", "Asks of its spec", "The quick brown fox.\n")
	other := apitest.CreateOutsideIssue(t, handler, "DOCASKS", "Another issue", "Another spec.\n")
	open := func(on, question, quote string) string {
		t.Helper()
		body := map[string]any{"question": question}
		if quote != "" {
			body["anchor"] = map[string]any{"artifact": "spec", "quote": quote}
		}
		return apitest.DecodeBody[apitest.OutsideAsk](t, asker.Must(t, handler, http.MethodPost, "/api/v2/issues/"+on+"/asks", body, http.StatusCreated)).ID
	}
	answer := func(ask string) {
		t.Helper()
		alice.Must(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
			map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}, http.StatusOK)
	}
	elsewhere := open(issue.Key, "Open, on no document?", "")
	quoted := open(issue.Key, "Open, on the spec?", "quick")
	settled := open(issue.Key, "Answered, on the spec?", "brown")
	unrelated := open(issue.Key, "Answered, on no document?", "")
	last := open(issue.Key, "Open and last?", "")
	open(other.Key, "Open on another issue?", "")
	answer(settled)
	answer(unrelated)

	target := "/api/v2/issues/" + issue.Key + "/asks?artifact=" + issue.Spec
	require := func(query string, total int, want ...string) {
		t.Helper()
		page := apitest.OutsideRead[apitest.OutsideAskPage](t, handler, target+query)
		ids := make([]string, len(page.Items))
		for index, ask := range page.Items {
			ids[index] = ask.ID
		}
		if !slices.Equal(ids, want) || page.Total != total {
			t.Errorf("GET %s: asks %v of a total of %d, want %v of %d", target+query, ids, page.Total, want, total)
		}
	}
	require("", 2, quoted, settled)
	require("&include_issue_open=false", 2, quoted, settled)
	require("&state=open", 1, quoted)
	require("&state=answered", 1, settled)
	const withOpen = "&include_issue_open=true"
	require(withOpen, 4, elsewhere, quoted, settled, last)
	require(withOpen+"&limit=2", 4, elsewhere, quoted)
	require(withOpen+"&limit=2&offset=2", 4, settled, last)
	require(withOpen+"&offset=9", 4)
	require(withOpen+"&state=open", 3, elsewhere, quoted, last)
	require(withOpen+"&state=answered", 1, settled)

	target = "/api/v2/issues/" + issue.Key + "/asks?artifact=" + other.Spec
	require(withOpen, 0)

	for _, refused := range []struct{ query, naming string }{
		{"artifact=spec", "artifact"},
		{"artifact=", "artifact"},
		{"artifact=" + strings.ToUpper(issue.Spec), "artifact"},
		{"include_issue_open=true", "artifact"},
		{"include_issue_open=1&artifact=" + issue.Spec, "include_issue_open"},
	} {
		response := alice.Send(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/asks?"+refused.query, nil)
		requireAgreementRefusal(t, "?"+refused.query, response, http.StatusBadRequest, "INVALID_QUERY")
		if !strings.Contains(response.Body.String(), refused.naming) {
			t.Errorf("?%s: the refusal %s does not name %s", refused.query, response.Body, refused.naming)
		}
	}
}

func TestTheDocumentAsksOfAHiddenIssueNeverShow(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	spec := fixture.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, fixture.Hidden.Issue)
	read := func(issue, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.OutsidePerson(login).Send(t, fixture.Rig.Handler, http.MethodGet,
			"/api/v2/issues/"+issue+"/asks?include_issue_open=true&artifact="+spec, nil)
	}
	member := apitest.WantStatus(t, "a member's read", read(fixture.Hidden.Issue, apitest.SightControl), http.StatusOK)
	if !strings.Contains(member.Body.String(), fixture.Hidden.Ask) {
		t.Fatalf("a member's read of the hidden issue holds no ask %s: %s", fixture.Hidden.Ask, member.Body)
	}
	requireAgreementRefusal(t, "an outsider's read of the hidden issue", read(fixture.Hidden.Issue, apitest.SightOutsider), http.StatusNotFound, "ISSUE_NOT_FOUND")
	seen := apitest.WantStatus(t, "an outsider's read of an issue it sees", read(fixture.Seen.Issue, apitest.SightOutsider), http.StatusOK)
	if page := apitest.DecodeBody[apitest.OutsideAskPage](t, seen); page.Total != 0 || len(page.Items) != 0 {
		t.Errorf("an outsider's read of a visible issue about a document of the hidden one holds %+v, want no ask", page)
	}
}
