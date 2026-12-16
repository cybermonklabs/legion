package api

// sight_security_test.go holds three answers to a caller that does not see HIDDEN that the mounted
// walk (sight_walk_test.go) sends no request for: an ask source written as a prefix that a SEEN
// row and a HIDDEN row share, the answers of the writes to a SEEN issue that names a HIDDEN one,
// and a priority a SEEN issue inherits only through a HIDDEN one.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnAskSourcePrefixNamesNoHiddenRow: an ask of SEEN's issue and an ask of HIDDEN's share their
// first eight characters. GET /api/v2/asks?source=ask:<those eight> answers sightOutsider the
// question map of SEEN's issue's spec, as if HIDDEN's ask were not there, and sightControl, who
// sees both, 409 ID_AMBIGUOUS naming both. Eight characters of HIDDEN's document alone answer
// sightOutsider exactly as eight characters no id starts with.
func TestAnAskSourcePrefixNamesNoHiddenRow(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	const shared = "5ee0a5c0"
	seenAsk, hiddenAsk := chosenID(shared, 1), chosenID(shared, 2)
	seedAsk(t, f.rig.database, f.seen.issue, seenAsk, "Which way for SEEN?")
	seedAsk(t, f.rig.database, f.hidden.issue, hiddenAsk, "Which way for HIDDEN?")
	seenSpec := f.lookup(`select id::text from artifacts where issue_key = $1 and is_primary`, f.seen.issue)
	target := "/api/v2/asks?source=ask:" + shared

	outsider := dispatchRequest(t, handler, http.MethodGet, target, nil, sightOutsider)
	if outsider.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s, want the question map of SEEN's spec", target, sightOutsider, outsider.Code, outsider.Body.String())
	}
	document := decodeBody[struct {
		Document *string `json:"document"`
	}](t, outsider).Document
	if document == nil || *document != seenSpec || strings.Contains(outsider.Body.String(), hiddenAsk) ||
		strings.Contains(outsider.Body.String(), sightHidden) {
		t.Errorf("GET %s as %s: %s, want the map of SEEN's spec %s and nothing of HIDDEN's ask %s",
			target, sightOutsider, outsider.Body.String(), seenSpec, hiddenAsk)
	}

	control := dispatchRequest(t, handler, http.MethodGet, target, nil, sightControl)
	ambiguous := decodeBody[ambiguousIDAnswer](t, control)
	var candidates []string
	for _, candidate := range ambiguous.Candidates {
		candidates = append(candidates, candidate.ID)
	}
	slices.Sort(candidates)
	if control.Code != http.StatusConflict || ambiguous.Code != contracts.IDAmbiguous || !slices.Equal(candidates, []string{seenAsk, hiddenAsk}) {
		t.Fatalf("GET %s as %s, who sees HIDDEN: %d %s, want 409 %s naming %s and %s",
			target, sightControl, control.Code, control.Body.String(), contracts.IDAmbiguous, seenAsk, hiddenAsk)
	}

	hiddenPrefix, nobody := f.hidden.document[:8], "ffffffff"
	if strings.HasPrefix(f.hidden.document, nobody) {
		nobody = "00000000"
	}
	hidden := dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?source=artifact:"+hiddenPrefix, nil, sightOutsider)
	missing := dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?source=artifact:"+nobody, nil, sightOutsider)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code ||
		strings.ReplaceAll(hidden.Body.String(), hiddenPrefix, nobody) != missing.Body.String() {
		t.Errorf("a source of eight characters of HIDDEN's document as %s: %d %s; of eight no id starts with: %d %s; want one 404",
			sightOutsider, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
	}
}

// TestAnIssueWriteAnswerNamesNoHiddenIssue: the answers of a PATCH, a claim and a release of
// seenWaiting, SEEN's issue blocked by HIDDEN's, name HIDDEN's issue in neither blocked_by nor needs
// nor anywhere else for sightOutsider, and in both for sightControl, who sees HIDDEN; the answer of
// a PATCH of a SEEN child of HIDDEN's issue answers sightOutsider parent null, and sightControl that
// parent.
func TestAnIssueWriteAnswerNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	f := newSightFixture(t)
	handler := f.rig.handler
	child := createdIssue(t, "file SEEN's child of HIDDEN's issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sightSeen, "title": "A SEEN child of a hidden issue", "parent": f.hidden.issue, "force": true}, "alice")).Key
	type issueNames struct {
		BlockedBy []string `json:"blocked_by"`
		Needs     []string `json:"needs"`
		Parent    *string  `json:"parent"`
	}
	for _, login := range []string{sightOutsider, sightControl} {
		sees := login == sightControl
		for _, write := range []struct{ method, path string }{
			{http.MethodPatch, "/api/v1/issues/" + f.seenWaiting},
			{http.MethodPost, "/api/v1/issues/" + f.seenWaiting + "/claim"},
			{http.MethodDelete, "/api/v1/issues/" + f.seenWaiting + "/claim"},
			{http.MethodPatch, "/api/v1/issues/" + child},
		} {
			var body any
			switch write.method {
			case http.MethodPatch:
				body = map[string]any{"title": "Written as " + login}
			case http.MethodPost:
				body = map[string]any{}
			}
			answer := dispatchRequest(t, handler, write.method, write.path, body, login)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s %s as %s: %d %s", write.method, write.path, login, answer.Code, answer.Body.String())
			}
			names := decodeBody[issueNames](t, answer)
			named := slices.Contains(names.BlockedBy, f.hidden.issue) && slices.Contains(names.Needs, f.hidden.issue)
			if write.path == "/api/v1/issues/"+child {
				named = names.Parent != nil && *names.Parent == f.hidden.issue
			}
			if named != sees || !sees && strings.Contains(answer.Body.String(), f.hidden.issue) {
				t.Errorf("%s %s as %s answered %s; want HIDDEN's issue %s named %t", write.method, write.path, login,
					answer.Body.String(), f.hidden.issue, sees)
			}
		}
	}
}

// inheritedAnswers is what one viewer is answered of a priority SEEN's issue inherits through a
// HIDDEN one (TestAPriorityInheritedThroughAHiddenIssueIsNone): whether the issue's read, its
// PATCH's answer and its row of SEEN's listing carry the inherited entry, whether the listing of
// SEEN's issues by ?advances=, the priority's complete page and its paged page list the issue, and
// the paged page's total; how many issues of the test's run the listing by ?advances= lists, and
// whether the listing by ?advances= and none lists the run's issue that states only another
// priority and the issue below it.
type inheritedAnswers struct {
	read, write, row, listing, page, paged, named bool
	run, total                                    int
}

// TestAPriorityInheritedThroughAHiddenIssueIsNone: SEEN's issue under, a child of a HIDDEN issue
// that advances a priority, takes that priority from no issue sightOutsider sees. While HIDDEN is
// private, sightOutsider is answered no inherited entry of it on under's read, its PATCH's answer
// and its row of SEEN's listing, and neither the listing by ?advances=, the priority's complete page
// nor its paged page lists under or counts it; sightControl, who sees HIDDEN, is answered all of
// it, and so is sightOutsider once HIDDEN is public. Beside them a run of SEEN issues nested under
// one another each states the priority, so the walks reach the run's lower issues from every issue
// above them: every viewer is answered all six issues of the run, each counted once, and the run's
// child that states only another priority, with the issue below it, as named by ?advances=.
func TestAPriorityInheritedThroughAHiddenIssueIsNone(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	// The fills record themselves done before the server first reads their records, so a listing
	// of one priority's issues sends the page's own statement (priorityPageSource).
	fillPriorityMembers(t, rig.database)
	var priority, under string
	var run []string
	f := sightFixtureOn(t, rig, func(*sightFixture) {
		priority = createTestPriority(t, rig.handler, map[string]any{
			"id": "sight-inherited", "title": "A priority a HIDDEN issue advances", "owner": "alice",
		}, "alice").ID
		other := createTestPriority(t, rig.handler, map[string]any{
			"id": "sight-beside", "title": "A priority beside it", "owner": "alice",
		}, "alice").ID
		above := createAdvancingIssue(t, rig.handler, map[string]any{
			"project": sightHidden, "title": "A HIDDEN issue that advances it", "force": true, "advances": []string{priority},
		}, "alice")
		under = createAdvancingIssue(t, rig.handler, map[string]any{
			"project": sightSeen, "title": "A SEEN issue under it", "force": true, "parent": above.Key,
		}, "alice").Key
		file := func(title, parent string, advances ...string) string {
			body := map[string]any{"project": sightSeen, "title": title, "force": true}
			if parent != "" {
				body["parent"] = parent
			}
			if len(advances) > 0 {
				body["advances"] = advances
			}
			key := createAdvancingIssue(t, rig.handler, body, "alice").Key
			run = append(run, key)
			return key
		}
		top := file("The top of a run that states it", "", priority)
		middle := file("The middle of the run", top, priority)
		bottom := file("The bottom of the run", middle, priority)
		file("Below the run", bottom)
		beside := file("Beside the run, stating only another priority", top, other)
		file("Below the issue beside the run", beside)
	})
	if _, served := rig.served.priorityPageSource(context.Background(), true); !served {
		t.Fatal("the server sends the general listing for a listing of one priority's issues, so the pages below would not be read")
	}
	inherited := model.IssueAdvance{ID: priority, Inherited: true}
	lists := func(rows []model.IssueSummary, key string) bool {
		return slices.ContainsFunc(rows, func(row model.IssueSummary) bool { return row.Key == key })
	}
	answeredTo := func(login string) inheritedAnswers {
		t.Helper()
		answer := func(method, target string, body any) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, rig.handler, method, target, body, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s %s as %s: %d %s", method, target, login, response.Code, response.Body.String())
			}
			return response
		}
		var got inheritedAnswers
		got.read = slices.Contains(decodeBody[model.Issue](t, answer(http.MethodGet, "/api/v1/issues/"+under, nil)).Advances, inherited)
		got.write = slices.Contains(decodeBody[model.Issue](t, answer(http.MethodPatch, "/api/v1/issues/"+under,
			map[string]any{"title": "A SEEN issue under it, as " + login})).Advances, inherited)
		for _, row := range decodeBody[[]model.IssueSummary](t, answer(http.MethodGet, "/api/v1/issues?project="+sightSeen, nil)) {
			got.row = got.row || row.Key == under && slices.Contains(row.Advances, inherited)
		}
		advancing := decodeBody[[]model.IssueSummary](t, answer(http.MethodGet,
			"/api/v1/issues?project="+sightSeen+"&advances="+priority, nil))
		got.listing = lists(advancing, under)
		for _, key := range run {
			if lists(advancing, key) {
				got.run++
			}
		}
		namedOrNone := decodeBody[[]model.IssueSummary](t, answer(http.MethodGet,
			"/api/v1/issues?project="+sightSeen+"&advances="+priority+"&advances=none", nil))
		got.named = lists(namedOrNone, run[4]) && lists(namedOrNone, run[5])
		got.page = lists(decodeBody[[]model.IssueSummary](t, answer(http.MethodGet, "/api/v1/issues?advances="+priority, nil)), under)
		paged := decodeBody[model.IssueSummaryPage](t, answer(http.MethodGet, "/api/v1/issues?advances="+priority+"&limit=50&offset=0", nil))
		got.paged, got.total = lists(paged.Issues, under), paged.Total
		return got
	}
	held := inheritedAnswers{named: true, run: 6, total: 6}
	every := inheritedAnswers{read: true, write: true, row: true, listing: true, page: true, paged: true, named: true, run: 6, total: 8}
	if got := answeredTo(sightOutsider); got != held {
		t.Errorf("while HIDDEN is private, %s is answered %+v of %s, want %+v: nothing of the priority it inherits through HIDDEN's issue",
			sightOutsider, got, under, held)
	}
	if got := answeredTo(sightControl); got != every {
		t.Errorf("%s, who sees HIDDEN, is answered %+v of %s, want %+v", sightControl, got, under, every)
	}
	f.hiddenNoLonger(t)
	if got := answeredTo(sightOutsider); got != every {
		t.Errorf("once HIDDEN is public, %s is answered %+v of %s, want %+v", sightOutsider, got, under, every)
	}
}
