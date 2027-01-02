//go:build testhooks

package sight_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const hiddenReadsPriority = "hidden-reads"

type hiddenIssueReads struct {
	*routedrives.SightFixture
	belowHidden, belowHiddenLeaf, belowHiddenChild, waitingChild string
}

func newHiddenIssueReads(t *testing.T) *hiddenIssueReads {
	t.Helper()
	reads := &hiddenIssueReads{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	reads.SightFixture = routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		file := func(title string, fields map[string]any) string {
			body := map[string]any{"project": apitest.SightSeen, "title": title, "force": true}
			for name, value := range fields {
				body[name] = value
			}
			return apitest.CreatedIssue(t, title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
		}
		apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": hiddenReadsPriority, "title": "Hidden reads", "owner": "alice"}, "alice")
		apitest.RequireTaken(t, "give HIDDEN's issue a priority", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+f.Hidden.Issue,
			map[string]any{"priority": 1, "advances": []string{hiddenReadsPriority}}), http.StatusOK)
		reads.belowHidden = file("Below a hidden parent", map[string]any{"parent": f.Hidden.Issue})
		reads.belowHiddenLeaf = file("Two below a hidden parent", map[string]any{"parent": reads.belowHidden})
		reads.belowHiddenChild = file("Below a hidden child", map[string]any{"parent": f.HiddenChild})
		reads.waitingChild = file("A child that waits", map[string]any{"parent": f.Seen.Issue, "blocked_by": []string{f.Hidden.Issue, reads.belowHidden}})
		for _, key := range []string{f.Seen.Issue, f.Hidden.Issue} {
			for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
				apitest.RequireTaken(t, "pin "+key, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state",
					map[string]bool{"pinned": true}, login), http.StatusOK)
			}
		}
	})
	return reads
}

func (reads *hiddenIssueReads) read(t *testing.T, target, login string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodGet, target, nil, login)
	apitest.RequireTaken(t, "read "+target+" as "+login, response, http.StatusOK)
	return response.Body.String()
}

func (reads *hiddenIssueReads) requireNothingHidden(t *testing.T, target, body string) {
	t.Helper()
	if fields := apitest.LeakedFields(body, reads.HiddenMarkers(), apitest.SightCall{Target: target}); len(fields) != 0 {
		t.Errorf("GET %s names HIDDEN to somebody who does not see it, in %v: %.900s", target, fields, body)
	}
}

func listedIssueKeys(issues []displaymodel.IssueSummary) []string {
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	return keys
}

func TestTheV1IssueListLeavesOutTheIssuesOfAHiddenProject(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	ofHidden := func(key string) bool { return strings.HasPrefix(key, apitest.SightHidden+"-") }
	for _, query := range []string{
		"",
		"order=rank",
		"project=" + apitest.SightHidden,
		"order=rank&project=" + apitest.SightHidden,
		"project=" + apitest.SightSeen + "&project=" + apitest.SightHidden,
		"order=rank&project=" + apitest.SightSeen + "&project=" + apitest.SightHidden,
		"pinned=true",
		"advances=" + hiddenReadsPriority,
		"advances=" + hiddenReadsPriority + "&own=true",
		"priority=1",
		"parent=" + reads.Seen.Issue,
		past,
		past + "&order=rank",
		past + "&project=" + apitest.SightHidden,
		past + "&project=" + apitest.SightSeen + "&project=" + apitest.SightHidden,
		past + "&parent=" + reads.Seen.Issue,
	} {
		target := "/api/v1/issues?" + query
		every := listedIssueKeys(apitest.DecodeAnswer[[]displaymodel.IssueSummary](t, []byte(reads.read(t, target, apitest.SightControl))))
		if !slices.ContainsFunc(every, ofHidden) {
			t.Fatalf("GET %s answers %v to a member of HIDDEN, want an issue of HIDDEN among them", target, every)
		}
		want := slices.DeleteFunc(slices.Clone(every), ofHidden)
		body := reads.read(t, target, apitest.SightOutsider)
		reads.requireNothingHidden(t, target, body)
		if got := listedIssueKeys(apitest.DecodeAnswer[[]displaymodel.IssueSummary](t, []byte(body))); !slices.Equal(got, want) {
			t.Errorf("GET %s answers %v to an outsider, want %v", target, got, want)
		}
		if strings.Contains(query, "pinned") {
			continue
		}
		var paged []string
		for offset := 0; offset <= len(want); offset += 2 {
			page := fmt.Sprintf("%s&limit=2&offset=%d", target, offset)
			body := reads.read(t, page, apitest.SightOutsider)
			reads.requireNothingHidden(t, page, body)
			answer := apitest.DecodeAnswer[displaymodel.IssueSummaryPage](t, []byte(body))
			if answer.Total != len(want) {
				t.Errorf("GET %s counts %d issues to an outsider, want %d", page, answer.Total, len(want))
			}
			paged = append(paged, listedIssueKeys(answer.Issues)...)
		}
		if !slices.Equal(paged, want) {
			t.Errorf("the pages of GET %s hold %v for an outsider, want %v", target, paged, want)
		}
	}

	var followed []string
	after := "/api/v1/issues?advances=" + hiddenReadsPriority + "&limit=1"
	for target := after; target != ""; {
		body := reads.read(t, target, apitest.SightOutsider)
		reads.requireNothingHidden(t, target, body)
		answer := apitest.DecodeAnswer[displaymodel.IssueSummaryPage](t, []byte(body))
		followed = append(followed, listedIssueKeys(answer.Issues)...)
		target = ""
		if answer.NextAfter != "" {
			target = after + "&after=" + url.QueryEscape(answer.NextAfter)
		}
	}
	slices.Sort(followed)
	if want := []string{reads.belowHidden, reads.belowHiddenLeaf}; !slices.Equal(followed, want) {
		t.Errorf("the pages that follow next_after hold %v for an outsider, want %v", followed, want)
	}

	for _, below := range []string{reads.Hidden.Issue, reads.HiddenChild} {
		for _, query := range []string{"parent=" + below, past + "&parent=" + below} {
			if body := reads.read(t, "/api/v1/issues?"+query, apitest.SightOutsider); strings.TrimSpace(body) != "[]" {
				t.Errorf("GET /api/v1/issues?%s answers an outsider %.300s, want what an issue nobody holds gives: []", query, body)
			}
		}
	}
}

func TestResolveFindsAHiddenIssueOnlyForItsReaders(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	apitest.RequireTaken(t, "link HIDDEN's issue to a pull request", apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+reads.Hidden.Issue,
		map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/7"}}}, apitest.SightControl), http.StatusOK)
	resolve := func(ref, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodGet, "/api/v1/issues/resolve?ref="+url.QueryEscape(ref), nil, login)
	}
	for _, ref := range []struct{ held, free string }{
		{"acme/widgets#7", "acme/widgets#8"}, {reads.Hidden.Issue, apitest.SightHidden + "-1999999999"},
	} {
		if found := resolve(ref.held, apitest.SightControl); found.Code != http.StatusOK || !strings.Contains(found.Body.String(), `"`+reads.Hidden.Issue+`"`) {
			t.Fatalf("resolve %s answers a member of HIDDEN %d %s, want %s", ref.held, found.Code, found.Body, reads.Hidden.Issue)
		}
		hidden, free := resolve(ref.held, apitest.SightOutsider), resolve(ref.free, apitest.SightOutsider)
		if hidden.Code != free.Code || hidden.Code == http.StatusOK || strings.ReplaceAll(hidden.Body.String(), ref.held, ref.free) != free.Body.String() {
			t.Errorf("resolve %s answers an outsider %d %s, want what %s gets, which names no issue: %d %s", ref.held, hidden.Code, hidden.Body,
				ref.free, free.Code, free.Body)
		}
	}
}

func TestAnImportOfALinkedPullRequestNamesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	const both, hiddenAlone = "acme/widgets#7", "acme/widgets#8"
	apitest.SeedExec(t, reads.Rig.Database, "link two pull requests to two issues each", `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/widgets/pull/7', 'url'), ($2, 'https://github.com/acme/widgets/issues/7', 'url'),
		       ($1, 'https://github.com/acme/widgets/pull/8', 'url'), ($3, 'https://github.com/acme/widgets/issues/8', 'url')`,
		reads.Hidden.Issue, reads.Seen.Issue, reads.HiddenChild)
	for _, tc := range []struct {
		external, login string
		status          int
		says            string
	}{
		{both, apitest.SightControl, http.StatusBadRequest, reads.Hidden.Issue + ", " + reads.Seen.Issue},
		{both, apitest.SightOutsider, http.StatusBadRequest, "issues: " + reads.Seen.Issue + ", an issue of another project"},
		{hiddenAlone, apitest.SightOutsider, http.StatusBadRequest, "issues: an issue of another project"},
	} {
		answer := apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "external": tc.external}, tc.login)
		if answer.Code != tc.status || !strings.Contains(answer.Body.String(), tc.says) {
			t.Errorf("an import of %s answers %s %d %s, want %d saying %s", tc.external, tc.login, answer.Code, answer.Body, tc.status, tc.says)
		}
		if tc.login == apitest.SightOutsider {
			reads.requireNothingHidden(t, "an import of "+tc.external, answer.Body.String())
		}
	}
}

func TestARefusalOfAParentOrAPriorityNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	move := map[string]any{"parent": reads.belowHiddenChild}
	path := "/api/v1/issues/" + reads.Seen.Issue
	every := apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, path, move, apitest.SightControl)
	whole := reads.Seen.Issue + " → " + reads.belowHiddenChild + " → " + reads.HiddenChild + " → " + reads.Seen.Issue
	if every.Code != http.StatusConflict || !strings.Contains(every.Body.String(), whole) {
		t.Fatalf("a ring through a hidden issue answers a member of HIDDEN %d %s, want 409 with the ring %s", every.Code, every.Body, whole)
	}
	seen := apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, path, move, apitest.SightOutsider)
	short := reads.Seen.Issue + " → " + reads.belowHiddenChild + " → " + reads.Seen.Issue
	if seen.Code != every.Code || !strings.Contains(seen.Body.String(), short) {
		t.Errorf("a ring through a hidden issue answers an outsider %d %s, want %d with the ring %s", seen.Code, seen.Body, every.Code, short)
	}
	reads.requireNothingHidden(t, path, seen.Body.String())

	give := func(issue string, priority int) {
		t.Helper()
		apitest.RequireTaken(t, fmt.Sprintf("give %s the priority %d", issue, priority), apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue,
			map[string]any{"priority": priority}, apitest.SightControl), http.StatusOK)
	}
	token := testserver.PersonalTokenOwnedBy(t, reads.Rig.Database, apitest.SightOutsider)
	clear := func(issue string, fields map[string]any, from string) (said string) {
		t.Helper()
		written := maps.Clone(fields)
		written["actor"] = map[string]string{"kind": "session", "id": "ses-clears"}
		patched := apitest.AgentRequest(t, reads.Rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, written, token)
		if patched.Code != http.StatusForbidden {
			t.Errorf("a clear of %s by %v answers %d, want 403", issue, fields, patched.Code)
		}
		said = patched.Body.String()
		if !strings.Contains(said, "would take priority 0 from "+from+",") {
			t.Errorf("a clear of %s by %v is refused by %s, want it to name %s", issue, fields, said, from)
		}
		return said
	}
	give(reads.Hidden.Issue, 0)
	give(reads.belowHiddenLeaf, 2)
	alone := map[string]any{"priority": nil}
	reads.requireNothingHidden(t, "a clear two below", clear(reads.belowHiddenLeaf, alone, "an ancestor"))
	give(reads.belowHidden, 2)
	for _, fields := range []map[string]any{alone, {"priority": nil, "parent": nil}, {"priority": nil, "status": "done"}} {
		reads.requireNothingHidden(t, "a clear below", clear(reads.belowHidden, fields, "an ancestor"))
	}
	reads.HiddenNoLonger(t)
	clear(reads.belowHidden, alone, reads.Hidden.Issue)
}

func TestTheIssueMapEndsAtAHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + reads.Seen.Issue + "/map"
		if every := reads.read(t, target, apitest.SightControl); !strings.Contains(every, reads.HiddenChild) || !strings.Contains(every, reads.belowHiddenChild) ||
			!strings.Contains(every, `"`+reads.Hidden.Issue+`"`) {
			t.Fatalf("GET %s answers a member of HIDDEN without the hidden child, what is below it, or the hidden blocker: %s", target, every)
		}
		body := reads.read(t, target, apitest.SightOutsider)
		reads.requireNothingHidden(t, target, body)
		if strings.Contains(body, reads.belowHiddenChild) {
			t.Errorf("GET %s draws %s, which an outsider reaches through a hidden issue alone: %s", target, reads.belowHiddenChild, body)
		}
		if !strings.Contains(body, reads.waitingChild) {
			t.Errorf("GET %s leaves out %s, a child that an outsider sees: %s", target, reads.waitingChild, body)
		}

		inherited := "/api/" + version + "/issues/" + reads.belowHidden + "/map"
		if every := reads.read(t, inherited, apitest.SightControl); !strings.Contains(every, `"priority_from":"`+reads.Hidden.Issue+`"`) {
			t.Fatalf("GET %s names no hidden source of a priority to a member of HIDDEN: %s", inherited, every)
		}
		body = reads.read(t, inherited, apitest.SightOutsider)
		reads.requireNothingHidden(t, inherited, body)
		if !strings.Contains(body, reads.belowHiddenLeaf) || !strings.Contains(body, `"resolved_priority":1`) {
			t.Errorf("GET %s loses the child or the priority that it inherits: %s", inherited, body)
		}
	}
}

func TestAnIssueInheritsNoStrategicPriorityThroughAHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	const seenPriority = "seen-reads"
	apitest.CreateTestPriority(t, reads.Rig.Handler, map[string]any{"id": seenPriority, "title": "Seen reads", "owner": "alice"}, "alice")
	apitest.RequireTaken(t, "give the parent that an outsider sees a priority", reads.Rig.AsPerson(t, http.MethodPatch,
		"/api/v2/issues/"+reads.belowHidden, map[string]any{"advances": []string{seenPriority}}), http.StatusOK)

	type inheriting struct {
		Advances         []model.IssueAdvance `json:"advances"`
		ResolvedPriority *int                 `json:"resolved_priority"`
		PriorityFrom     *string              `json:"priority_from"`
	}
	require := func(what, answer string, seesHidden bool) {
		t.Helper()
		body := apitest.DecodeAnswer[struct {
			inheriting
			Issue *inheriting `json:"issue"`
		}](t, []byte(answer))
		got := body.inheriting
		if body.Issue != nil {
			got = *body.Issue
		}
		want, from := []model.IssueAdvance{{ID: seenPriority, Inherited: true}}, ""
		if seesHidden {
			want, from = append([]model.IssueAdvance{{ID: hiddenReadsPriority, Inherited: true}}, want...), reads.Hidden.Issue
		} else if strings.Contains(answer, hiddenReadsPriority) {
			t.Errorf("%s names the priority of a hidden issue: %.900s", what, answer)
		}
		if !slices.Equal(got.Advances, want) {
			t.Errorf("%s answers advances %+v, want %+v", what, got.Advances, want)
		}
		if got.ResolvedPriority == nil || *got.ResolvedPriority != 1 || (got.PriorityFrom == nil) != (from == "") ||
			got.PriorityFrom != nil && *got.PriorityFrom != from {
			t.Errorf("%s answers the inherited priority %v from %v, want 1 from %q: %.900s", what, got.ResolvedPriority, got.PriorityFrom, from, answer)
		}
	}

	leaf := "/issues/" + reads.belowHiddenLeaf
	past := "?as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	requireReads := func(outsiderSeesHidden bool) {
		t.Helper()
		for _, target := range []string{"/api/v1" + leaf, "/api/v2" + leaf, "/api/v1" + leaf + past, "/api/v2" + leaf + past} {
			require("GET "+target+" as a member of HIDDEN", reads.read(t, target, apitest.SightControl), true)
			require("GET "+target+" as an outsider", reads.read(t, target, apitest.SightOutsider), outsiderSeesHidden)
		}
	}
	requireWrites := func(keys, login, turn string, seesHidden bool) {
		t.Helper()
		for index, write := range []struct{ method, path, body string }{
			{http.MethodPatch, "/api/v1" + leaf, `{"title":"Two below, named again"}`},
			{http.MethodPatch, "/api/v2" + leaf, `{"title":"Two below, named once more"}`},
			{http.MethodPut, "/api/v2" + leaf + "/state", `{"state":"todo","reason":"now"}`},
			{http.MethodPatch, "/api/v2" + leaf, `{"status":"backlog","include_children":true}`},
		} {
			what := fmt.Sprintf("%s %s %s as %s, %s", write.method, write.path, write.body, login, turn)
			answer := reads.KeyedWrite(write.method, write.path, write.body, fmt.Sprintf("%s-%d", keys, index), login)
			apitest.RequireTaken(t, what, answer, http.StatusOK)
			require(what, answer.Body.String(), seesHidden)
		}
	}
	requireReads(false)
	for _, turn := range []string{"sent", "repeated"} {
		requireWrites("outsider", apitest.SightOutsider, turn, false)
		requireWrites("member", apitest.SightControl, turn, true)
	}
	apitest.AccessWrite(t, reads.Rig.Database, "take the member off HIDDEN's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, reads.Rig.Deps.Events, apitest.SightHidden, access.PrincipalPerson, apitest.SightControl,
			model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	requireWrites("member", apitest.SightControl, "repeated off the list", false)
	reads.HiddenNoLonger(t)
	requireReads(true)
	requireWrites("public", apitest.SightOutsider, "sent while HIDDEN is public", true)
}

func TestAnIssuesEventsTellNoStrategicPriorityThroughAHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	const seenPriority = "seen-reads"
	apitest.CreateTestPriority(t, reads.Rig.Handler, map[string]any{"id": seenPriority, "title": "Seen reads", "owner": "alice"}, "alice")
	apitest.RequireTaken(t, "give the parent that an outsider sees a priority", reads.Rig.AsPerson(t, http.MethodPatch,
		"/api/v2/issues/"+reads.belowHidden, map[string]any{"advances": []string{seenPriority}}), http.StatusOK)
	server := httptest.NewServer(reads.Rig.Handler)
	testcleanup.Add(t, server.Close)
	readers := []string{apitest.SightControl, apitest.SightOutsider}
	sockets := map[string]eventSocket{}
	for _, login := range readers {
		sockets[login] = openEventSocket(t, reads.SightFixture, server, personReader(t, login))
		testserver.SubscribeEvents(t, sockets[login].SocketClient, "events", nil)
	}
	apitest.RequireTaken(t, "rename the issue below them", reads.Rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+reads.belowHiddenLeaf,
		map[string]any{"title": "Two below, renamed"}), http.StatusOK)

	require := func(what, event string, seesHidden bool) {
		t.Helper()
		if !strings.Contains(event, seenPriority) {
			t.Errorf("%s leaves out the priority that comes through an issue its reader sees: %.900s", what, event)
		}
		if told := strings.Contains(event, hiddenReadsPriority); told != seesHidden {
			t.Errorf("%s names the priority that comes through HIDDEN's issue: %t, want %t: %.900s", what, told, seesHidden, event)
		}
	}
	for _, login := range readers {
		require("the live event of "+login, string(testserver.EventFeedEvent(t, sockets[login].SocketClient, "events").Event), login == apitest.SightControl)
	}
	agents := newPriorityReaders(t, reads.SightFixture)
	requireHistory := func(outsiderSeesHidden bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			target := "/api/" + version + "/issues/" + reads.belowHiddenLeaf + "/events"
			require("GET "+target+" as a member of HIDDEN", reads.read(t, target, apitest.SightControl), true)
			for _, outsider := range []string{apitest.SightOutsider, listingAgent} {
				require("GET "+target+" as "+outsider, agents.read(t, target, outsider), outsiderSeesHidden)
			}
		}
	}
	requireHistory(false)
	reads.HiddenNoLonger(t)
	requireHistory(true)
}

func TestAParkedIssueTellsNoStrategicPriorityThroughAHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	const ownPriority = "parked-reads"
	apitest.CreateTestPriority(t, reads.Rig.Handler, map[string]any{"id": ownPriority, "title": "Parked reads", "owner": "alice"}, "alice")
	parked := apitest.SeedPriorityIssue(t, reads.Rig.Handler, apitest.SightSeen, "Parked below a hidden issue", "backlog", reads.belowHidden, []string{ownPriority})
	agents := newPriorityReaders(t, reads.SightFixture)
	require := func(reader string, seesHidden bool) {
		t.Helper()
		want := []model.IssueAdvance{{ID: ownPriority}}
		if seesHidden {
			want = append([]model.IssueAdvance{{ID: hiddenReadsPriority, Inherited: true}}, want...)
		}
		for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues&limit=50"} {
			body := apitest.DecodeAnswer[struct {
				Parked struct {
					Issues []model.PriorityIssue `json:"issues"`
				} `json:"priority_work_parked"`
			}](t, []byte(agents.read(t, target, reader)))
			index := slices.IndexFunc(body.Parked.Issues, func(issue model.PriorityIssue) bool { return issue.Key == parked })
			if index < 0 {
				t.Fatalf("GET %s as %s does not list the parked issue %s: %+v", target, reader, parked, body.Parked.Issues)
			}
			if got := body.Parked.Issues[index].Advances; !slices.Equal(got, want) {
				t.Errorf("GET %s as %s answers the parked issue's advances %+v, want %+v", target, reader, got, want)
			}
		}
	}
	require(apitest.SightControl, true)
	for _, outsider := range []string{apitest.SightOutsider, listingAgent} {
		require(outsider, false)
	}
	reads.HiddenNoLonger(t)
	for _, reader := range []string{apitest.SightControl, apitest.SightOutsider, listingAgent} {
		require(reader, true)
	}
}

func TestAnIssuesChildrenAndTheirBlockersLeaveOutAHiddenIssue(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, target := range []string{
		"/api/v1/issues/" + reads.Seen.Issue,
		"/api/v1/issues/" + reads.Seen.Issue + "?" + past,
		"/api/v2/issues/" + reads.Seen.Issue + "?include=children",
		"/api/v2/issues/" + reads.Seen.Issue + "?include=children&" + past,
	} {
		type issue struct {
			Children []model.IssueChild `json:"children"`
		}
		childOf := func(read issue, key string) *model.IssueChild {
			at := slices.IndexFunc(read.Children, func(child model.IssueChild) bool { return child.Key == key })
			if at < 0 {
				return nil
			}
			return &read.Children[at]
		}
		every := apitest.DecodeAnswer[issue](t, []byte(reads.read(t, target, apitest.SightControl)))
		if waiting := childOf(every, reads.waitingChild); childOf(every, reads.HiddenChild) == nil || waiting == nil || len(waiting.Blockers) != 2 {
			t.Fatalf("GET %s answers a member of HIDDEN the children %+v, want the hidden one, and one with two blockers", target, every.Children)
		}
		body := reads.read(t, target, apitest.SightOutsider)
		reads.requireNothingHidden(t, target, body)
		waiting := childOf(apitest.DecodeAnswer[issue](t, []byte(body)), reads.waitingChild)
		if waiting == nil || len(waiting.Blockers) != 1 || waiting.Blockers[0].Key != reads.belowHidden {
			t.Errorf("GET %s answers an outsider the child %+v, want it with the blocker %s alone", target, waiting, reads.belowHidden)
		}
	}

	apitest.RequireTaken(t, "the hidden child leaves its parent", reads.Rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+reads.HiddenChild,
		map[string]any{"parent": nil}), http.StatusOK)
	for _, target := range []string{
		"/api/v1/issues/" + reads.Seen.Issue + "?" + past,
		"/api/v2/issues/" + reads.Seen.Issue + "?include=children&" + past,
	} {
		if every := reads.read(t, target, apitest.SightControl); !strings.Contains(every, `"`+reads.HiddenChild+`"`) {
			t.Fatalf("GET %s answers a member of HIDDEN %s, want the child %s, which has left since", target, every, reads.HiddenChild)
		}
		reads.requireNothingHidden(t, target, reads.read(t, target, apitest.SightOutsider))
	}
}

const sealedProject = "SEALED"

type daemonIssueReads struct {
	*hiddenIssueReads
	caller  *testserver.BrokerCaller
	readers []daemonIssueReader
}

type daemonIssueReader struct {
	token string
	sees  bool
}

func newDaemonIssueReads(t *testing.T) *daemonIssueReads {
	t.Helper()
	reads := &daemonIssueReads{hiddenIssueReads: newHiddenIssueReads(t), caller: testserver.NewBrokerCaller(t)}
	apitest.RequireTaken(t, "file a second project", reads.Rig.AsPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": sealedProject, "name": "A second hidden project"}), http.StatusCreated)
	const sealedTitle = "Blocks from a second hidden project"
	sealed := apitest.CreatedIssue(t, sealedTitle, reads.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": sealedProject, "title": sealedTitle, "parent": reads.Seen.Issue, "force": true})).Key
	waiting := "/api/v2/issues/" + reads.waitingChild
	apitest.RequireTaken(t, "the second project's issue blocks too", reads.Rig.AsPerson(t, http.MethodPatch, waiting,
		map[string]any{"needs_add": []string{sealed}}), http.StatusOK)
	apitest.AccessWrite(t, reads.Rig.Database, "make "+sealedProject+" private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, reads.Rig.Deps.Events, sealedProject, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	if own := reads.Rig.AsPerson(t, http.MethodGet, waiting, nil); !strings.Contains(own.Body.String(), sealed) {
		t.Fatalf("the owner of %s does not read %s among the blockers: %.600s", sealedProject, sealed, own.Body)
	}

	daemon, agent := testserver.LiveDaemonTokenOf(reads.caller.Jkt, apitest.SightHidden), apitest.LiveNamedToken(reads.caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{apitest.SightHidden}
	const daemonToken, agentToken = "the-daemon-of-the-hidden-project", "an-outsiders-agent-that-names-it"
	reads.Rig.Broker.Says(daemonToken, daemon)
	reads.Rig.Broker.Says(agentToken, agent)
	reads.readers = []daemonIssueReader{{daemonToken, true}, {agentToken, false}}
	return reads
}

func (reads *daemonIssueReads) answer(t *testing.T, target string, reader daemonIssueReader) *httptest.ResponseRecorder {
	t.Helper()
	answer := reads.Rig.Serve(reads.caller.Presenting(t, http.MethodGet, target, reader.token, nil))
	apitest.RequireTaken(t, "GET "+target+" with "+reader.token, answer, http.StatusOK)
	return answer
}

type issueItems struct {
	Items []displaymodel.IssueSummary `json:"items"`
}

func TestAProjectsDaemonReadsItsHiddenProjectForAPersonWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	reads := newDaemonIssueReads(t)
	const secondAlone = "/issues?project=" + apitest.SightHidden + "&limit=1&offset=1"
	second := listedIssueKeys(slices.Concat(
		apitest.DecodeAnswer[struct {
			Issues []displaymodel.IssueSummary `json:"issues"`
		}](t, []byte(reads.read(t, "/api/v1"+secondAlone, apitest.SightControl))).Issues,
		apitest.DecodeAnswer[issueItems](t, []byte(reads.read(t, "/api/v2"+secondAlone, apitest.SightControl))).Items))
	if len(second) != 2 {
		t.Fatalf("a member of HIDDEN reads %v as its second issue in the two lists, want one issue in each", second)
	}
	waiting := "/api/v2/issues/" + reads.waitingChild
	past := "as_of=" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	for _, read := range []struct{ target, names string }{
		{"/api/v1/issues", reads.HiddenChild},
		{"/api/v1/issues?include=steps", reads.HiddenChild},
		{"/api/v1" + secondAlone, second[0]},
		{"/api/v1/issues?project=" + apitest.SightSeen, reads.Hidden.Issue},
		{"/api/v1/issues?advances=" + hiddenReadsPriority + "&limit=20", reads.Hidden.Issue},
		{"/api/v1/issues?parent=" + reads.Seen.Issue, reads.HiddenChild},
		{"/api/v1/issues?" + past, reads.HiddenChild},
		{"/api/v1/issues?" + past + "&parent=" + reads.Seen.Issue, reads.HiddenChild},
		{"/api/v1/issues/" + reads.waitingChild, reads.Hidden.Issue},
		{"/api/v1/issues/" + reads.waitingChild + "?" + past, reads.Hidden.Issue},
		{waiting, reads.Hidden.Issue},
		{waiting + "?" + past, reads.Hidden.Issue},
		{"/api/v2/issues/" + reads.Seen.Issue + "?include=children", reads.HiddenChild},
		{"/api/v2/issues/" + reads.Seen.Issue + "?include=children", reads.Hidden.Issue},
		{"/api/v1/issues/" + reads.Seen.Issue + "/map", reads.HiddenChild},
		{"/api/v2/issues", reads.HiddenChild},
		{"/api/v2" + secondAlone, second[1]},
		{"/api/v2/issues?project=" + apitest.SightSeen, reads.Hidden.Issue},
		{"/api/v2/issues?advances=" + hiddenReadsPriority + "&limit=20", reads.Hidden.Issue},
		{"/api/v2/issues?parent=" + reads.Seen.Issue, reads.HiddenChild},
		{"/api/v2/issues?" + past, reads.HiddenChild},
		{"/api/v2/issues?" + past + "&parent=" + reads.Seen.Issue, reads.HiddenChild},
	} {
		for _, reader := range reads.readers {
			body := reads.answer(t, read.target, reader).Body.String()
			if strings.Contains(body, read.names) != reader.sees {
				t.Errorf("GET %s names %s to %s: %t, want %t: %.600s", read.target, read.names, reader.token, !reader.sees, reader.sees, body)
			}
			if strings.Contains(body, sealedProject+"-") {
				t.Errorf("GET %s names an issue of %s, which the token does not name, to %s: %.600s", read.target, sealedProject, reader.token, body)
			}
		}
	}
}

func TestAProjectsDaemonReadsTheIssuesOfItsHiddenProjectPageByPage(t *testing.T) {
	t.Parallel()
	reads := newDaemonIssueReads(t)
	const label = "legion"
	apitest.RequireTaken(t, "label "+reads.Hidden.Issue, apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, "/api/v2/issues/"+reads.Hidden.Issue,
		map[string]any{"labels": []string{label}}, apitest.SightControl), http.StatusOK)
	for _, reader := range reads.readers {
		for _, list := range []string{
			"project=" + apitest.SightHidden,
			"project=" + apitest.SightHidden + "&label=" + label + "&status=triage&status=todo",
			"parent=" + reads.Seen.Issue,
		} {
			want := listedIssueKeys(apitest.DecodeAnswer[[]displaymodel.IssueSummary](t, reads.answer(t, "/api/v1/issues?"+list, reader).Body.Bytes()))
			if slices.ContainsFunc(want, func(key string) bool { return strings.HasPrefix(key, apitest.SightHidden+"-") }) != reader.sees {
				t.Fatalf("GET /api/v1/issues?%s names %v to %s, want an issue of HIDDEN there: %t", list, want, reader.token, reader.sees)
			}
			slices.Sort(want)
			for _, form := range []string{"limit=250", "limit=250&continuation=true", "limit=1&continuation=true&include=steps"} {
				var got []string
				for target := "/api/v2/issues?" + list + "&" + form; target != ""; {
					answer := reads.answer(t, target, reader)
					got = append(got, listedIssueKeys(apitest.DecodeAnswer[issueItems](t, answer.Body.Bytes()).Items)...)
					target = ""
					if strings.Contains(strings.Join(answer.Header().Values("Link"), " "), `rel="next"`) {
						target, _ = apitest.NextTargetOf(t, answer)
					}
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("GET /api/v2/issues?%s&%s names %v to %s, want what /api/v1/issues names: %v", list, form, got, reader.token, want)
				}
			}
		}
	}
}

func TestTheLimitOfBlockersCountsTheOnesItsWriterSees(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	public := make([]string, contracts.MaxIssueBlockers+1)
	for index := range public {
		title := fmt.Sprintf("Blocker %d in the open", index)
		public[index] = apitest.CreatedIssue(t, title, reads.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.SightSeen, "title": title, "force": true})).Key
	}
	const limit = contracts.MaxIssueBlockers
	target := "/api/v2/issues/" + reads.waitingChild
	patch := func(login string, fields map[string]any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, target, fields, login)
	}
	read := func(login string) []string {
		return apitest.DecodeAnswer[struct {
			BlockedBy []string `json:"blocked_by"`
		}](t, []byte(reads.read(t, target, login))).BlockedBy
	}
	const secondTitle = "A second hidden blocker"
	second := apitest.CreatedIssue(t, secondTitle, apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightHidden, "title": secondTitle, "force": true}, apitest.SightControl)).Key
	hidden := []string{reads.Hidden.Issue, second}
	apitest.RequireTaken(t, "a member of HIDDEN adds a second hidden blocker", patch(apitest.SightControl, map[string]any{"needs_add": []string{second}}), http.StatusOK)
	apitest.RequireTaken(t, "an outsider writes one blocker less than the limit", patch(apitest.SightOutsider, map[string]any{"blocked_by": public[:limit-1]}), http.StatusOK)
	apitest.RequireTaken(t, "an outsider adds the last blocker that the limit leaves them",
		patch(apitest.SightOutsider, map[string]any{"needs_add": public[limit-1 : limit]}), http.StatusOK)
	requireHeld := func(what string, want int) {
		t.Helper()
		held := read(apitest.SightControl)
		if len(held) != want || !slices.Contains(held, hidden[0]) || !slices.Contains(held, hidden[1]) {
			t.Errorf("%s: a member of HIDDEN reads %v, want %d blockers with both hidden ones", what, held, want)
		}
	}
	if seen := read(apitest.SightOutsider); len(seen) != limit {
		t.Errorf("at the limit an outsider reads %d blockers, want %d", len(seen), limit)
	}
	requireHeld("beside the outsider's full list", limit+2)
	apitest.RequireRefusal(t, "an outsider adds one more", patch(apitest.SightOutsider, map[string]any{"needs_add": public[limit:]}),
		"BLOCKED_BY_INPUT", fmt.Sprintf("(%d/%d)", limit+1, limit))
	apitest.RequireTaken(t, "a member of HIDDEN takes one of their many away", patch(apitest.SightControl, map[string]any{"needs_remove": public[:1]}), http.StatusOK)
	requireHeld("after a member took one away", limit+1)
	apitest.RequireRefusal(t, "that member adds one", patch(apitest.SightControl, map[string]any{"needs_add": public[limit:]}),
		"BLOCKED_BY_INPUT", fmt.Sprintf("(%d/%d)", limit+2, limit))
	requireHeld("after the refused one", limit+1)
}

func TestAWriteOfTheBlockersKeepsTheOnesItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	type blockers struct {
		BlockedBy []string `json:"blocked_by"`
		Needs     []string `json:"needs"`
	}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/" + reads.waitingChild
		read := func(login string) []string {
			answer := apitest.DecodeAnswer[blockers](t, []byte(reads.read(t, target, login)))
			if !slices.Equal(answer.BlockedBy, answer.Needs) {
				t.Errorf("GET %s answers blocked_by %v and needs %v, want one list", target, answer.BlockedBy, answer.Needs)
			}
			return answer.BlockedBy
		}
		for _, write := range []struct {
			what   string
			fields func(seen []string) map[string]any
			seen   []string
		}{
			{"the list it read, sent back", func(seen []string) map[string]any { return map[string]any{"blocked_by": seen} }, []string{reads.belowHidden}},
			{"one more in the list it read", func(seen []string) map[string]any {
				return map[string]any{"needs": append(slices.Clone(seen), reads.belowHiddenLeaf)}
			}, []string{reads.belowHidden, reads.belowHiddenLeaf}},
			{"one taken away by name", func([]string) map[string]any {
				return map[string]any{"needs_remove": []string{reads.belowHiddenLeaf}}
			}, []string{reads.belowHidden}},
			{"the hidden one taken away by name", func([]string) map[string]any {
				return map[string]any{"needs_remove": []string{reads.Hidden.Issue}}
			}, []string{reads.belowHidden}},
			{"an empty list", func([]string) map[string]any { return map[string]any{"blocked_by": []string{}} }, []string{}},
			{"one added to a list that reads empty", func([]string) map[string]any {
				return map[string]any{"needs_add": []string{reads.belowHidden}}
			}, []string{reads.belowHidden}},
		} {
			written := apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, target, write.fields(read(apitest.SightOutsider)), apitest.SightOutsider)
			apitest.RequireTaken(t, "an outsider's write of "+write.what, written, http.StatusOK)
			answer := written.Body.String()
			if strings.Contains(answer, reads.Hidden.Issue) {
				t.Errorf("PATCH %s with %s names %s to an outsider: %.900s", target, write.what, reads.Hidden.Issue, answer)
			}
			if got := apitest.DecodeAnswer[blockers](t, []byte(answer)); !slices.Equal(got.BlockedBy, write.seen) || !slices.Equal(got.Needs, write.seen) {
				t.Errorf("PATCH %s with %s answers blocked_by %v and needs %v, want %v", target, write.what, got.BlockedBy, got.Needs, write.seen)
			}
			if got := read(apitest.SightOutsider); !slices.Equal(got, write.seen) {
				t.Errorf("after %s an outsider reads %v at %s, want %v", write.what, got, target, write.seen)
			}
			whole := append([]string{reads.Hidden.Issue}, write.seen...)
			slices.Sort(whole)
			if got := read(apitest.SightControl); !slices.Equal(got, whole) {
				t.Errorf("after an outsider wrote %s a member of HIDDEN reads the blockers %v at %s, want %v", write.what, got, target, whole)
			}
		}

		missing := apitest.SightHidden + "-1999999999"
		named := func(key, login string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch, target, map[string]any{"needs_add": []string{key}}, login)
		}
		hidden, absent := named(reads.Hidden.Issue, apitest.SightOutsider), named(missing, apitest.SightOutsider)
		if hidden.Code != http.StatusBadRequest || absent.Code != hidden.Code ||
			strings.ReplaceAll(hidden.Body.String(), reads.Hidden.Issue, missing) != absent.Body.String() {
			t.Errorf("PATCH %s with a hidden blocker answers %d %s, want what a missing one gets: %d %s", target,
				hidden.Code, hidden.Body, absent.Code, absent.Body)
		}

		apitest.RequireTaken(t, "a member of HIDDEN takes the hidden blocker away", apitest.DispatchRequest(t, reads.Rig.Handler, http.MethodPatch,
			target, map[string]any{"needs": []string{reads.belowHidden}}, apitest.SightControl), http.StatusOK)
		if got := read(apitest.SightControl); !slices.Equal(got, []string{reads.belowHidden}) {
			t.Errorf("after a member of HIDDEN took the hidden blocker away it reads %v at %s, want %s alone", got, target, reads.belowHidden)
		}
		apitest.RequireTaken(t, "a member of HIDDEN puts the hidden blocker back", named(reads.Hidden.Issue, apitest.SightControl), http.StatusOK)
	}
}

func TestTheAnswerOfAWriteAndItsRepeatNameNoHiddenBlocker(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	writes := []struct{ method, path, body string }{
		{http.MethodPatch, "/api/v1/issues/ISSUE", `{"title":"Named again"}`},
		{http.MethodPatch, "/api/v2/issues/ISSUE", `{"title":"Named once more"}`},
		{http.MethodPost, "/api/v1/issues/ISSUE/claim", `{}`},
		{http.MethodDelete, "/api/v1/issues/ISSUE/claim", ``},
		{http.MethodPut, "/api/v2/issues/ISSUE/claim", `{}`},
		{http.MethodDelete, "/api/v2/issues/ISSUE/claim", ``},
		{http.MethodPost, "/api/v1/issues/ISSUE/status-change", `{"status":"backlog","reason":"later"}`},
		{http.MethodPut, "/api/v2/issues/ISSUE/state", `{"state":"todo","reason":"now"}`},
		{http.MethodPatch, "/api/v2/issues/ISSUE", `{"status":"backlog","include_children":true}`},
		{http.MethodPatch, "/api/v2/issues/ISSUE", `{"status":"todo","include_children":true,"dry_run":true}`},
	}
	send := func(key string, check func(what, answer string)) {
		for index, write := range writes {
			path := strings.Replace(write.path, "ISSUE", reads.waitingChild, 1)
			answer := reads.KeyedWrite(write.method, path, write.body, fmt.Sprintf("%s-%d", key, index), apitest.SightOutsider)
			what := fmt.Sprintf("%s %s %s (%s)", write.method, path, write.body, key)
			apitest.RequireTaken(t, what, answer, http.StatusOK)
			check(what, answer.Body.String())
		}
	}
	withoutTheHidden := func(what, answer string) {
		if fields := apitest.LeakedFields(answer, reads.HiddenMarkers(), apitest.SightCall{}); len(fields) != 0 {
			t.Errorf("%s names HIDDEN to an outsider in %v: %.900s", what, fields, answer)
		}
		if !strings.Contains(answer, `"blocked_by":["`+reads.belowHidden+`"]`) || !strings.Contains(answer, `"needs":["`+reads.belowHidden+`"]`) {
			t.Errorf("%s answers without the blocker %s that an outsider sees: %.900s", what, reads.belowHidden, answer)
		}
	}
	send("private", withoutTheHidden)
	reads.HiddenNoLonger(t)
	send("public", func(what, answer string) {
		if !strings.Contains(answer, `"`+reads.Hidden.Issue+`"`) {
			t.Errorf("%s leaves out the blocker %s, which everybody sees: %.900s", what, reads.Hidden.Issue, answer)
		}
	})
	testserver.MakeProjectPrivate(t, reads.Rig.Database, reads.Rig.Deps, apitest.SightHidden)
	send("public", withoutTheHidden)
}
