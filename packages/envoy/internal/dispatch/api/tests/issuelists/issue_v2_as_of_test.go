//go:build testhooks

package issuelists_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issuePageAtCut struct {
	Items []map[string]any `json:"items"`
	Total int              `json:"total"`
}

func (p issuePageAtCut) keys() []string {
	keys := make([]string, len(p.Items))
	for index, item := range p.Items {
		keys[index], _ = item["key"].(string)
	}
	return keys
}

// requireSharedMembers holds each member that both answers give to the old answer's value, and each
// member that the old answer alone gives to be one the caller names.
func requireSharedMembers(t *testing.T, what string, old, current map[string]any, oldAlone ...string) {
	t.Helper()
	shared := 0
	for name, want := range old {
		got, given := current[name]
		switch {
		case !given && !slices.Contains(oldAlone, name):
			t.Errorf("%s: the old route answers %s %s and the /api/v2 route leaves it out", what, name, apitest.AbbreviateValue(want))
		case given && !reflect.DeepEqual(got, want):
			t.Errorf("%s: %s is %s from the /api/v2 route, and %s from the old one", what, name, apitest.AbbreviateValue(got), apitest.AbbreviateValue(want))
		case given:
			shared++
		}
	}
	if shared < 10 {
		t.Errorf("%s: the two answers share %d members, so the comparison holds next to nothing", what, shared)
	}
}

// requireV2AnswersTheOldReadAtTheCut compares each /api/v2 read of a project's issues with the old
// route's answer at the same cut.
func requireV2AnswersTheOldReadAtTheCut(t *testing.T, handler http.Handler, project string, cut asof.Cut, keys ...string) {
	t.Helper()
	oldRows, _ := issuestest.ReadAsAlice[[]map[string]any](t, handler, testserver.WithAsOf(t, "/api/v1/issues?project="+project, cut))
	for _, target := range []string{"/api/v2/issues?project=" + project, "/api/v2/projects/" + project + "/issues"} {
		page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, target, cut))
		if page.Total != len(oldRows) || len(page.Items) != len(oldRows) {
			t.Errorf("GET %s at the cut lists %v of %d, and the old list holds %d issues", target, page.keys(), page.Total, len(oldRows))
			continue
		}
		for index, old := range oldRows {
			requireSharedMembers(t, fmt.Sprintf("row %d of GET %s, %v", index, target, old["key"]), old, page.Items[index])
		}
	}
	for _, key := range keys {
		target := "/api/v1/issues/" + key
		old, _ := issuestest.ReadAsAlice[map[string]any](t, handler, testserver.WithAsOf(t, target, cut))
		include := "?include=blocks,comment_count,open_asks,children,progress,approval_gate"
		current, _ := issuestest.ReadAsAlice[map[string]any](t, handler, testserver.WithAsOf(t, "/api/v2/issues/"+key+include, cut))
		for _, shapedAnew := range []string{"artifacts", "open_asks"} {
			before, _ := old[shapedAnew].([]any)
			after, _ := current[shapedAnew].([]any)
			if !slices.Equal(elementIDs(before), elementIDs(after)) {
				t.Errorf("%s of %s at the cut are %v from the /api/v2 route, and %v from the old one", shapedAnew, key, elementIDs(after), elementIDs(before))
			}
			delete(old, shapedAnew)
		}
		requireSharedMembers(t, "GET /api/v2/issues/"+key, old, current,
			"route_status", "route_holder", "route_status_reason", "holder_state", "last_seen", "takeable_at")

		oldEvents, _ := issuestest.ReadAsAlice[[]map[string]any](t, handler, testserver.WithAsOf(t, target+"/events", cut))
		log, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, "/api/v2/issues/"+key+"/events", cut))
		if len(oldEvents) == 0 || log.Total != len(oldEvents) || len(log.Items) != len(oldEvents) {
			t.Errorf("the log of %s at the cut holds %d of %d events from the /api/v2 route, want the %d of the old one", key, len(log.Items), log.Total, len(oldEvents))
			continue
		}
		for index, event := range oldEvents {
			payload, _ := log.Items[index]["payload"].(map[string]any)
			for _, newerThanTheOldRoute := range []string{"eligible", "unmet_blockers"} {
				delete(payload, newerThanTheOldRoute)
			}
			if difference, found := apitest.FirstDifference("", event, log.Items[index]); found {
				t.Errorf("event %d of the log of %s at the cut: %s", index, key, difference)
			}
		}
	}
}

func elementIDs(elements []any) []string {
	ids := make([]string, len(elements))
	for index, element := range elements {
		held, _ := element.(map[string]any)
		ids[index], _ = held["id"].(string)
	}
	return ids
}

func TestTheV2IssueReadsAtACutAnswerWhatTheOldReadsAnswerThere(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, later = "ATVA", "advanced-after-the-cut"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Both versions at a cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{"id": later, "title": "Advanced after the cut"}, "alice")
	parent := apitest.CreateAtCutIssue(t, handler, project, "A parent", map[string]any{
		"priority": 1, "labels": []string{"kept"}, "spec": "# Spec\n\n- [x] Written\n- [ ] Read\n",
	})
	blocker := apitest.CreateAtCutIssue(t, handler, project, "A blocker", nil)
	child := apitest.CreateAtCutIssue(t, handler, project, "A child", map[string]any{"parent": parent, "blocked_by": []string{blocker}})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Before the cut."}, "alice")
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/asks", map[string]any{"question": "Open at the cut?"}, "alice")).ID
	cut := apitest.CutAfterSettling(t, database, settle)

	atTheCut, _ := issuestest.ReadAsAlice[map[string]any](t, handler, "/api/v2/issues/"+parent+"?include=comment_count,open_asks,children,progress")
	patch := func(key string, body map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
	}
	patch(parent, map[string]any{"title": "A parent, renamed", "labels": []string{"replaced"}, "priority": 3})
	patch(blocker, map[string]any{"status": "done"})
	patch(child, map[string]any{"parent": nil, "blocked_by": []string{}, "advances": []string{later}, "status": "in_progress"})
	spec := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+parent, nil, "alice")).PrimaryArtifactID
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "- [x] Written after the cut\n"}}, "summary": "One more task",
	}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "After the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Not any more."}, "alice")
	made := apitest.CreateAtCutIssue(t, handler, project, "Made after the cut", map[string]any{"parent": parent})
	settle()

	requireV2AnswersTheOldReadAtTheCut(t, handler, project, cut, parent, blocker, child)
	for filters, want := range map[string][]string{
		"priority=1&key=" + child: {child}, "parent=" + parent + "&key=" + child: {child}, "label=kept&key=" + parent + "&key=" + child: {parent},
		"priority=3&key=" + child: {}, "key=" + made: {},
	} {
		if page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, "/api/v2/issues?"+filters, cut)); !slices.Equal(page.keys(), want) {
			t.Errorf("GET /api/v2/issues?%s at the cut lists %v, want %v", filters, page.keys(), want)
		}
	}
	past, absent := issuestest.ReadAsAlice[map[string]any](t, handler, testserver.WithAsOf(t, "/api/v2/issues/"+parent+"?include=comment_count,open_asks,children,progress", cut))
	present, _ := issuestest.ReadAsAlice[map[string]any](t, handler, "/api/v2/issues/"+parent+"?include=comment_count,open_asks,children,progress")
	for _, member := range []string{"title", "labels", "priority", "last_seq", "comment_count", "progress", "children"} {
		if !reflect.DeepEqual(past[member], atTheCut[member]) && !slices.Contains(absent, "/"+member) {
			t.Errorf("%s of %s is %s as of the cut, and was %s at it", member, parent, apitest.AbbreviateValue(past[member]), apitest.AbbreviateValue(atTheCut[member]))
		}
		if reflect.DeepEqual(past[member], present[member]) {
			t.Errorf("%s of %s is the same now as at the cut, %s: the writes after the cut did not reach it, so the read proves nothing", member, parent, apitest.AbbreviateValue(present[member]))
		}
	}
	for _, target := range []string{"/api/v2/issues/" + made, "/api/v2/issues/" + made + "/events"} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if code := refusalCodeOf(answer.Body.Bytes()); answer.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
			t.Errorf("GET %s, an issue made after the cut: status=%d body=%s, want 404 ISSUE_NOT_FOUND", target, answer.Code, answer.Body.String())
		}
	}
}

// membersLeftOut lists the members that present gives and past does not, each by its pointer with * for
// an element of an array, and reports a member that past alone gives.
func membersLeftOut(t *testing.T, present, past any, pointer string, leftOut map[string]bool) {
	t.Helper()
	switch now := present.(type) {
	case map[string]any:
		then, _ := past.(map[string]any)
		for name, value := range now {
			if _, given := then[name]; !given {
				leftOut[pointer+"/"+name] = true
				continue
			}
			membersLeftOut(t, value, then[name], pointer+"/"+name, leftOut)
		}
		for name := range then {
			if _, given := now[name]; !given {
				t.Errorf("the past answer alone gives %s/%s", pointer, name)
			}
		}
	case []any:
		then, _ := past.([]any)
		if len(then) != len(now) {
			t.Errorf("%s holds %d elements now and %d at the cut, and nothing was written between them", pointer, len(now), len(then))
			return
		}
		for index := range now {
			membersLeftOut(t, now[index], then[index], pointer+"/*", leftOut)
		}
	}
}

func TestAV2IssueAnswerAtACutLeavesOutExactlyTheMembersItsHeaderNames(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVN"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "What a cut leaves out"}, "alice")
	seedComponentModel(t, database, project)
	issue := apitest.CreateAtCutIssue(t, handler, project, "With each member that no record gives", map[string]any{
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}}, "spec": "# Spec\n\n- [ ] A task\n",
	})
	apitest.CreateAtCutIssue(t, handler, project, "Its child", map[string]any{"parent": issue})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"route": "role:reviewer"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Which one?", "options": []map[string]string{{"label": "This one"}, {"label": "That one"}},
	}, "alice")
	cut := apitest.CutAfterSettling(t, database, settle)

	row := []string{
		"/items/*/route_status", "/items/*/route_holder", "/items/*/route_status_reason", "/items/*/last_event_id",
		"/items/*/components/ids", "/items/*/components/unknown",
	}
	for target, want := range map[string]struct{ leftOut, emptyAtPresent []string }{
		"/api/v2/issues?project=" + project:       {leftOut: row},
		"/api/v2/projects/" + project + "/issues": {leftOut: row},
		"/api/v2/issues/" + issue + "?include=blocks,comment_count,open_asks,children,progress,approval_gate": {
			leftOut: []string{
				"/components/ids", "/components/unknown", "/plan_needed_by", "/open_asks/*/options/*/id",
				"/open_asks/*/referenced_by_count", "/open_asks/*/revision",
			},
			emptyAtPresent: []string{"/children/*/plan_needs", "/open_asks/*/rewrite"},
		},
		"/api/v2/issues/" + issue + "/events": {leftOut: []string{
			"/items/*/payload/options/*/id", "/items/*/payload/referenced_by_count", "/items/*/payload/revision",
		}},
	} {
		present, _ := issuestest.ReadAsAlice[map[string]any](t, handler, target)
		past, named := issuestest.ReadAsAlice[map[string]any](t, handler, testserver.WithAsOf(t, target, cut))
		members := map[string]bool{}
		membersLeftOut(t, present, past, "", members)
		if leftOut := slices.Sorted(maps.Keys(members)); !slices.Equal(leftOut, slices.Sorted(slices.Values(want.leftOut))) {
			t.Errorf("GET %s as of the cut leaves out %v, want %v", target, leftOut, want.leftOut)
		}
		if whole := slices.Concat(want.leftOut, want.emptyAtPresent); !slices.Equal(slices.Sorted(slices.Values(named)), slices.Sorted(slices.Values(whole))) {
			t.Errorf("GET %s as of the cut names %v absent, want what it leaves out and what the present leaves out where it is empty, %v", target, named, whole)
		}
		for _, problem := range apitest.AbsentButGiven(past, named) {
			t.Errorf("GET %s as of the cut: %s", target, problem)
		}
	}
}

// A write with no event changes the wording of one of two open asks after the cut, so no record gives
// the wording at the cut. The issue then leaves out that ask's question, options, multiple and
// urgency, and its header names each. The other ask keeps all four.
func TestAV2IssueAtACutNamesTheWordingOfAnAskThatNoRecordGives(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVW"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "A wording with no record"}, "alice")
	issue := apitest.CreateAtCutIssue(t, handler, project, "With two open asks", nil)
	ask := func(question string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "This one"}, {"label": "That one"}},
		}, "alice")).ID
	}
	changed, kept := ask("Which one was it?"), ask("Which one is it?")
	cut := apitest.CutAfterSettling(t, database, settle)
	apitest.SeedExec(t, database, "change the wording of one ask with no event", `update asks set question = $2 where id = $1::uuid`, changed, "Which one will it be?")

	target := testserver.WithAsOf(t, "/api/v2/issues/"+issue+"?include=open_asks", cut)
	past, named := issuestest.ReadAsAlice[struct {
		OpenAsks []map[string]any `json:"open_asks"`
	}](t, handler, target)
	given := map[string]map[string]bool{}
	for _, read := range past.OpenAsks {
		id, _ := read["id"].(string)
		given[id] = map[string]bool{}
		for _, member := range []string{"question", "options", "multiple", "urgency"} {
			_, given[id][member] = read[member]
		}
	}
	want := map[string]map[string]bool{
		changed: {"question": false, "options": false, "multiple": false, "urgency": false},
		kept:    {"question": true, "options": true, "multiple": true, "urgency": true},
	}
	if !reflect.DeepEqual(given, want) {
		t.Errorf("GET %s gives the wording %v of its open asks, want %v", target, given, want)
	}
	for member := range want[changed] {
		if pointer := "/open_asks/*/" + member; !slices.Contains(named, pointer) {
			t.Errorf("GET %s names %v absent, want %s among them", target, named, pointer)
		}
	}
}

func refusalCodeOf(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

func queryFormsOf(route core.ApiRouteForTest) []string {
	var forms []string
	for key, field := range queryFieldsOf(route) {
		if len(field.Enum) == 0 {
			forms = append(forms, key)
		}
		for _, value := range field.Enum {
			forms = append(forms, key+"="+value)
		}
	}
	return forms
}

// TestTheV2IssueReadsRefuseAtACutWhatNoRecordGivesAndNameIt sends each form that the query type of an
// /api/v2 issue read declares as of a cut. formsAtACut and memberFormsAtACut say for each whether a
// past time answers it or refuses it 400 AS_OF_NOT_SERVED, and which form the refusal names, so a key
// or a value that a later change declares fails here until its row says which.
func TestTheV2IssueReadsRefuseAtACutWhatNoRecordGivesAndNameIt(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVR"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "What a cut refuses"}, "alice")
	issue := apitest.CreateAtCutIssue(t, handler, project, "An issue", nil)
	cut := apitest.CutAfterSettling(t, database, settle)

	type formAtACut struct{ sent, refused string }
	const day = "2026-12-01T00:00:00Z"
	formsAtACut := map[string]formAtACut{
		"limit": {sent: "limit=1"}, "offset": {sent: "offset=1"}, "sort=status": {}, "sort=rank": {},
		"project": {sent: "project=" + project}, "ref": {sent: "ref=" + issue}, "key": {sent: "key=" + issue}, "parent": {sent: "parent=" + issue},
		"status": {sent: "status=triage"}, "label": {sent: "label=bug"}, "priority": {sent: "priority=1"},
		"advances": {sent: "advances=any"}, "own": {sent: "own=true&advances=any"}, "open": {sent: "open=true"}, "moved": {sent: "moved=true"},
		"updated_from": {sent: "updated_from=" + day}, "updated_to": {sent: "updated_to=" + day},
		"closed_from": {sent: "closed_from=" + day}, "closed_to": {sent: "closed_to=" + day},

		"route_status=live": {refused: "route_status"}, "route_status=holder_unresponsive": {refused: "route_status"},
		"route_status=no_holder": {refused: "route_status"}, "route_status=unknown": {refused: "route_status"},
		"claim=takeable": {refused: "claim=takeable"}, "claim=unclaimed": {refused: "claim=unclaimed"},
		"pinned": {"pinned=true", "pinned"}, "unread": {"unread=true", "unread"}, "changed_after": {"changed_after=0", "changed_after"},
		"continuation": {"continuation=true", "continuation"}, "page_token": {"page_token=anything", "page_token"},
		"include=steps": {refused: "include=steps"}, "include=billing_owner_email": {refused: "include=billing_owner_email"},
		"q": {"q=issue", "q"}, "open_asks": {"open_asks=true", "open_asks"}, "roots": {"roots=true", "roots"}, "ancestor": {"ancestor=" + issue, "ancestor"},
	}
	memberFormsAtACut := map[string]formAtACut{"exclude=artifacts": {}}
	for _, answered := range []string{"blocks", "comment_count", "open_asks", "children", "progress", "approval_gate"} {
		memberFormsAtACut["include="+answered] = formAtACut{}
	}
	for _, refused := range []string{"design_gates", "reach", "referenced_by_count", "legion", "blocker_evidence", "plan_needs", "pull_request", "conversation_nodes"} {
		memberFormsAtACut["include="+refused] = formAtACut{"include=progress," + refused, "include=" + refused}
	}
	onlyRefused := []string{"page_token", "claim=takeable"}

	routes := map[string]core.ApiRouteForTest{}
	for _, route := range requestkit.ServedAtForTest(core.ApiV2ForTest, api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))) {
		if route.Method == http.MethodGet {
			routes[route.Pattern] = route
		}
	}
	decided := map[string]bool{}
	for pattern, read := range map[string]struct {
		target string
		forms  map[string]formAtACut
	}{
		issueListPatternV2:        {"/api/v2/issues", formsAtACut},
		projectIssueListPatternV2: {"/api/v2/projects/" + project + "/issues", formsAtACut},
		"/api/v2/issues/{key}":    {"/api/v2/issues/" + issue, memberFormsAtACut},
	} {
		declared := queryFormsOf(routes[pattern])
		if !slices.Contains(declared, "as_of") {
			t.Fatalf("GET %s declares %v, and no as_of", pattern, declared)
		}
		for _, form := range declared {
			if form == "as_of" {
				continue
			}
			row, held := read.forms[form]
			if !held {
				t.Errorf("GET %s declares %s, and no row says whether a past time answers it", pattern, form)
				continue
			}
			decided[form] = true
			target := read.target + "?" + cmp.Or(row.sent, form)
			if !slices.Contains(onlyRefused, form) {
				if present := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusOK {
					t.Errorf("GET %s at the present: status=%d body=%s, want 200", target, present.Code, present.Body.String())
				}
			}
			past := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
			switch {
			case row.refused == "" && (past.Code != http.StatusOK || past.Header().Get(contracts.DispatchAsOfHeader) != cut.String()):
				t.Errorf("GET %s as of the cut: status=%d %s=%q body=%s, want 200 as of %s", target, past.Code,
					contracts.DispatchAsOfHeader, past.Header().Get(contracts.DispatchAsOfHeader), past.Body.String(), cut)
			case row.refused != "" && (past.Code != http.StatusBadRequest || refusalCodeOf(past.Body.Bytes()) != contracts.DispatchAsOfNotServed ||
				!strings.Contains(past.Body.String(), `"`+row.refused+`: `)):
				t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 %s that begins with %s", target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, row.refused)
			}
		}
	}
	for _, forms := range []map[string]formAtACut{formsAtACut, memberFormsAtACut} {
		for form := range forms {
			if !decided[form] {
				t.Errorf("a row says what a past time does with %s, which no route declares", form)
			}
		}
	}
}

func TestAV2ListByReferenceFollowsTheLinksOfTheCut(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVL"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Links at a cut"}, "alice")
	link := func(key string, urls ...string) {
		t.Helper()
		links := []map[string]string{}
		for _, linked := range urls {
			links = append(links, map[string]string{"url": linked})
		}
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"external_links": links}, "alice")
	}
	const linked = "https://github.com/example/links/pull/7"
	removed := apitest.CreateAtCutIssue(t, handler, project, "Its link goes after the cut", nil)
	added := apitest.CreateAtCutIssue(t, handler, project, "Its link comes after the cut", nil)
	link(removed, linked)
	cut := apitest.CutAfterSettling(t, database, settle)
	link(removed)
	link(added, linked)
	settle()

	for _, target := range []string{
		"/api/v2/issues?" + url.Values{"ref": {"example/links#7"}}.Encode(),
		"/api/v2/issues?" + url.Values{"ref": {"example/links#7"}, "project": {project}, "open": {"true"}}.Encode(),
	} {
		if present, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target); !slices.Equal(present.keys(), []string{added}) {
			t.Fatalf("GET %s now lists %v, want [%s]", target, present.keys(), added)
		}
		if past, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, target, cut)); !slices.Equal(past.keys(), []string{removed}) || past.Total != 1 {
			t.Errorf("GET %s as of the cut lists %v of %d, want [%s]: that issue alone was linked then", target, past.keys(), past.Total, removed)
		}
	}
	for ref, want := range map[string][]string{added: {added}, "example/links#8": {}} {
		target := "/api/v2/issues?" + url.Values{"ref": {ref}}.Encode()
		if past, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, target, cut)); !slices.Equal(past.keys(), want) {
			t.Errorf("GET %s as of the cut lists %v, want %v", target, past.keys(), want)
		}
	}
}

func TestTheSecondPageOfAV2ListAtACutHoldsWhatFollowedTheFirstThen(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVP"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Pages at a cut"}, "alice")
	parent := apitest.CreateAtCutIssue(t, handler, project, "A parent", nil)
	for index := range 5 {
		apitest.CreateAtCutIssue(t, handler, project, fmt.Sprintf("Issue %d", index), map[string]any{"parent": parent})
	}
	cut := apitest.CutAfterSettling(t, database, settle)
	orders := []string{"", "&sort=-status", "&sort=rank", "&sort=-rank"}
	page := func(target string, offset int) issuePageAtCut {
		t.Helper()
		read, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, fmt.Sprintf("%s&limit=2&offset=%d", target, offset), cut))
		return read
	}
	type listed struct {
		whole []string
		first issuePageAtCut
	}
	before := map[string]listed{}
	targets := []string{}
	for _, order := range orders {
		for _, filter := range []string{"", "&open=true&parent=" + parent} {
			target := "/api/v2/projects/" + project + "/issues?x=" + order + filter
			target = strings.Replace(target, "?x=&", "?", 1)
			if order == "" && filter == "" {
				target = "/api/v2/issues?project=" + project
			}
			whole, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target)
			before[target] = listed{whole: whole.keys(), first: page(target, 0)}
			targets = append(targets, target)
		}
	}
	plain := before["/api/v2/issues?project="+project].whole
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+plain[3], map[string]any{"status": "in_progress"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+plain[4], map[string]any{"status": "done"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+plain[5], map[string]any{"parent": nil}, "alice")
	made := apitest.CreateAtCutIssue(t, handler, project, "Made between the pages", map[string]any{"parent": parent, "status": "in_progress"})
	settle()

	changed := 0
	for _, target := range targets {
		was := before[target]
		if !slices.Equal(was.first.keys(), was.whole[:2]) || was.first.Total != len(was.whole) {
			t.Fatalf("GET %s: the first page at the cut holds %v of %d, want %v of %d", target, was.first.keys(), was.first.Total, was.whole[:2], len(was.whole))
		}
		read := was.first.keys()
		for offset := 2; offset < len(was.whole); offset += 2 {
			next := page(target, offset)
			if next.Total != len(was.whole) {
				t.Errorf("GET %s at offset %d as of the cut: total %d, want %d as on the first page", target, offset, next.Total, len(was.whole))
			}
			read = append(read, next.keys()...)
		}
		if !slices.Equal(read, was.whole) {
			t.Errorf("GET %s: the pages as of the cut hold %v, want the list as it stood then, %v", target, read, was.whole)
		}
		if past := page(target, 90); len(past.Items) != 0 || past.Total != len(was.whole) {
			t.Errorf("GET %s past the last issue as of the cut: %v of %d, want no issue of %d", target, past.keys(), past.Total, len(was.whole))
		}
		now, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target)
		if !slices.Equal(now.keys(), was.whole) && slices.Contains(now.keys(), made) {
			changed++
		}
	}
	if changed != len(targets) {
		t.Errorf("the writes between the pages changed %d of the %d lists: the others prove nothing", changed, len(targets))
	}
}

func TestAV2IssueReadAtACutHidesAPrivateProjectsIssues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const seen = apitest.BrokerTestProject
	hiddenParent := rig.Issue(t, apitest.PrivateTestProject, "The concealed parent", map[string]any{"priority": 1})
	hiddenBlocker := rig.Issue(t, apitest.PrivateTestProject, "The concealed blocker", nil)
	shown := rig.Issue(t, seen, "An issue under a private one", map[string]any{"parent": hiddenParent, "blocked_by": []string{hiddenBlocker}})
	rig.Issue(t, apitest.PrivateTestProject, "The concealed child", map[string]any{"parent": shown})
	whilePublic := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePublic.Time())
	rig.MakePrivate(t)
	whilePrivate := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, whilePrivate.Time())

	read := func(target, person string) (int, string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
		return answer.Code, answer.Body.String()
	}
	list := "/api/v2/issues?project=" + seen + "&project=" + apitest.PrivateTestProject
	for when, cut := range map[string]asof.Cut{"while the project was public": whilePublic, "while the project was private": whilePrivate} {
		at := func(target string) string { return testserver.WithAsOf(t, target, cut) }
		for _, target := range []string{
			"/api/v2/issues/" + hiddenParent, "/api/v2/issues/" + hiddenParent + "/events", "/api/v2/projects/" + apitest.PrivateTestProject + "/issues",
		} {
			if status, body := read(at(target), apitest.BrokerTestPerson); status != http.StatusOK {
				t.Errorf("GET %s by a member at a cut %s: %d %s, want 200", target, when, status, body)
			}
			if status, body := read(at(target), apitest.UnlistedPerson); status != http.StatusNotFound {
				t.Errorf("GET %s by a person the project does not list at a cut %s: %d %s, want 404", target, when, status, body)
			}
		}
		_, whole := read(at(list), apitest.BrokerTestPerson)
		if !strings.Contains(whole, hiddenParent) || !strings.Contains(whole, hiddenBlocker) {
			t.Fatalf("GET %s by a member at a cut %s names no private issue: %s", list, when, whole)
		}
		for _, target := range []string{
			list, "/api/v2/issues?ref=" + hiddenParent, "/api/v2/issues?key=" + hiddenParent, "/api/v2/issues?parent=" + hiddenParent, "/api/v2/issues?priority=1",
			"/api/v2/projects/" + seen + "/issues",
		} {
			present, now := read(target, apitest.UnlistedPerson)
			past, then := read(at(target), apitest.UnlistedPerson)
			if present != http.StatusOK || past != http.StatusOK || strings.Contains(then, apitest.PrivateTestProject+"-") || strings.Contains(then, "concealed ") {
				t.Errorf("GET %s by a person the project does not list at a cut %s: %d %s, want 200 with no word of the private project", target, when, past, then)
			}
			if nowKeys, thenKeys := pageOf(t, now).keys(), pageOf(t, then).keys(); !slices.Equal(nowKeys, thenKeys) {
				t.Errorf("GET %s by a person the project does not list at a cut %s lists %v, and %v now", target, when, thenKeys, nowKeys)
			}
		}
		_, rows := read(at("/api/v2/issues?key="+shown), apitest.UnlistedPerson)
		row := pageOf(t, rows).Items[0]
		progress, _ := row["progress"].(map[string]any)
		if row["parent"] != nil || row["priority_from"] != nil || row["eligible"] != false || progress["children"] != nil ||
			apitest.AbbreviateValue(row["blocked_by"]) != "[]" || apitest.AbbreviateValue(row["unmet_blockers"]) != "[]" {
			t.Errorf("the row of %s at a cut %s is %s, want no parent, no source of its priority, no child, no blocker named and not eligible", shown, when, apitest.AbbreviateValue(row))
		}
	}
}

func pageOf(t *testing.T, body string) issuePageAtCut {
	t.Helper()
	var page issuePageAtCut
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode the page %s: %v", body, err)
	}
	return page
}
