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
	onOther := open(other.Key, "Open on another issue?", "")
	answer(settled)
	answer(unrelated)

	target := "/api/v2/asks?artifact=" + issue.Spec
	holds := func(target string, total int, want ...string) {
		t.Helper()
		page := apitest.OutsideRead[apitest.OutsideAskPage](t, handler, target)
		ids := make([]string, len(page.Items))
		for index, ask := range page.Items {
			ids[index] = ask.ID
		}
		if !slices.Equal(ids, want) || page.Total != total {
			t.Errorf("GET %s: asks %v of a total of %d, want %v of %d", target, ids, page.Total, want, total)
		}
	}
	require := func(query string, total int, want ...string) {
		t.Helper()
		holds(target+query, total, want...)
	}
	require("", 2, quoted, settled)
	require("&state=open", 1, quoted)
	require("&state=answered", 1, settled)
	const withOpen = "&include=issue_open"
	require(withOpen, 4, elsewhere, quoted, settled, last)
	require(withOpen+"&limit=2", 4, elsewhere, quoted)
	require(withOpen+"&limit=2&offset=2", 4, settled, last)
	require(withOpen+"&offset=9", 4)
	require(withOpen+"&state=open", 3, elsewhere, quoted, last)
	require(withOpen+"&state=answered", 1, settled)
	require(withOpen+"&sort=created_at&state=all&limit=200", 4, elsewhere, quoted, settled, last)

	holds("/api/v2/asks?artifact="+other.Spec+withOpen, 1, onOther)
	for _, list := range []string{"project=DOCASKS", "issue=" + issue.Key} {
		want := []string{elsewhere, quoted, settled, unrelated, last, onOther}
		if strings.HasPrefix(list, "issue=") {
			want = want[:5]
		}
		holds("/api/v2/asks?"+list+"&sort=created_at&state=all&limit=200", len(want), want...)
	}
}

func TestTheDocumentAsksOfAHiddenIssueNeverShow(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	spec := fixture.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, fixture.Hidden.Issue)
	read := func(login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.OutsidePerson(login).Send(t, fixture.Rig.Handler, http.MethodGet, "/api/v2/asks?include=issue_open&artifact="+spec, nil)
	}
	member := apitest.WantStatus(t, "a member's read", read(apitest.SightControl), http.StatusOK)
	if !strings.Contains(member.Body.String(), fixture.Hidden.Ask) {
		t.Fatalf("a member's read of the hidden document's asks holds no ask %s: %s", fixture.Hidden.Ask, member.Body)
	}
	outsider := read(apitest.SightOutsider)
	if code := apitest.GateRefusalOf(outsider).Code; outsider.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
		t.Errorf("an outsider's read is answered %d %s, want 404 ARTIFACT_NOT_FOUND", outsider.Code, outsider.Body)
	}
}
