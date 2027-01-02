//go:build testhooks

package issuelists_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/lists"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issuePageAtCut struct {
	Items []map[string]any `json:"items"`
	Total int              `json:"total"`
	Next  *string          `json:"next"`
}

func (p issuePageAtCut) keys() []string {
	keys := make([]string, len(p.Items))
	for index, item := range p.Items {
		keys[index], _ = item["key"].(string)
	}
	return keys
}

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
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": later, "title": "Advanced after the cut"}, "alice")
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
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/artifacts/"+spec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "- [x] Written after the cut\n"}}, "summary": "One more task",
	}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "After the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Not any more."}, "alice")
	made := apitest.CreateAtCutIssue(t, handler, project, "Made after the cut", map[string]any{"parent": parent})
	settle()

	requireV2AnswersTheOldReadAtTheCut(t, handler, project, cut, parent, blocker, child)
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
	for _, target := range []string{"/api/v2/issues/" + made} {
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if code := refusalCodeOf(answer.Body.Bytes()); answer.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
			t.Errorf("GET %s, an issue made after the cut: status=%d body=%s, want 404 ISSUE_NOT_FOUND", target, answer.Code, answer.Body.String())
		}
	}
}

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

func listFormsRefusedAtACut(ancestor string) map[string]string {
	return map[string]string{
		"route_status=no_holder": "route_status", "claim=unclaimed": "claim=unclaimed",
		"pinned=true": "pinned", "unread=true": "unread", "changed_after=0": "changed_after", "continuation=true": "continuation",
		"include=steps": "include=steps", "include=plan_facts": "include=plan_facts", "include=billing_owner_email": "include=billing_owner_email",
		"include=check_in": "include=check_in", "check_in=a-session": "check_in",
		"q=issue": "q", "open_asks=true": "open_asks", "roots=true": "roots", "ancestor=" + ancestor: "ancestor",
	}
}

var listFormsRefusedAtACutAlone = map[string]string{"/api/v2/issues?claim=takeable": "claim=takeable"}

func TestTheV2IssueReadsRefuseAtACutWhatNoRecordGivesAndNameIt(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVR"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "What a cut refuses"}, "alice")
	issue := apitest.CreateAtCutIssue(t, handler, project, "An issue", nil)
	apitest.CreateAtCutIssue(t, handler, project, "An issue of the next page", nil)
	cut := apitest.CutAfterSettling(t, database, settle)

	forms := map[string]string{}
	for _, list := range []string{"/api/v2/issues?project=" + project + "&", "/api/v2/projects/" + project + "/issues?"} {
		for sent, named := range listFormsRefusedAtACut(issue) {
			forms[list+sent] = named
		}
	}
	for _, member := range []string{"design_gates", "reach", "referenced_by_count", "legion", "blocker_evidence", "plan_needs", "pull_request", "conversation_nodes", "timeline"} {
		forms["/api/v2/issues/"+issue+"?include=progress,"+member] = "include=" + member
	}
	for target, named := range forms {
		if present := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusOK {
			t.Errorf("GET %s at the present: status=%d body=%s, want 200", target, present.Code, present.Body.String())
		}
		past := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if past.Code != http.StatusBadRequest || refusalCodeOf(past.Body.Bytes()) != contracts.DispatchAsOfNotServed || !strings.Contains(past.Body.String(), `"`+named+`: `) {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 %s that begins with %s", target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, named)
		}
	}
	continued, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, "/api/v2/issues?project="+project+"&limit=1&continuation=true")
	if continued.Next == nil {
		t.Fatal("the continued list of two issues names no page after its first issue")
	}
	alone := maps.Clone(listFormsRefusedAtACutAlone)
	alone[*continued.Next] = "page_token"
	for target, named := range alone {
		past := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if past.Code != http.StatusBadRequest || refusalCodeOf(past.Body.Bytes()) != contracts.DispatchAsOfNotServed || !strings.Contains(past.Body.String(), `"`+named+`: `) {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 %s that begins with %s", target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, named)
		}
	}
}

func declaredQueryNames(query reflect.Type) []string {
	var names []string
	for index := range query.NumField() {
		field := query.Field(index)
		tag, _, _ := strings.Cut(field.Tag.Get("query"), ",")
		switch {
		case tag != "":
			names = append(names, tag)
		case field.Anonymous:
			names = append(names, declaredQueryNames(field.Type)...)
		}
	}
	return names
}

func TestEachFilterOfAV2ListIsAppliedOrRefusedAtACut(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, advanced = "ATVF", "advanced-at-the-cut"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Filters at a cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": advanced, "title": "Advanced at the cut"}, "alice")
	patch := func(key string, body map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
	}
	parent := apitest.CreateAtCutIssue(t, handler, project, "The parent", nil)
	later := apitest.CreateAtCutIssue(t, handler, project, "It matches after the cut", nil)
	shut := apitest.CreateAtCutIssue(t, handler, project, "Closed at the cut", nil)
	patch(shut, map[string]any{"status": "done"})
	aside := apitest.CreateAtCutIssue(t, handler, project, "Set aside at the cut", nil)
	patch(aside, map[string]any{"status": "backlog"})
	matching := map[string]any{"parent": parent, "labels": []string{"kept"}, "priority": 1, "advances": []string{advanced}, "status": "in_progress"}
	held := apitest.CreateAtCutIssue(t, handler, project, "It matches at the cut", nil)
	patch(held, matching)
	heir := apitest.CreateAtCutIssue(t, handler, project, "It inherits at the cut", map[string]any{"parent": held})
	cut := apitest.CutAfterSettling(t, database, settle)
	patch(held, map[string]any{"parent": nil, "labels": []string{}, "priority": nil, "advances": []string{}, "status": "todo"})
	patch(later, matching)
	patch(shut, map[string]any{"status": "todo"})
	patch(aside, map[string]any{"status": "todo"})
	made := apitest.CreateAtCutIssue(t, handler, project, "Made after the cut", nil)
	settle()

	list := "/api/v2/projects/" + project + "/issues?"
	sent := func(values url.Values) string { return list + values.Encode() }
	past := func(target string) issuePageAtCut {
		t.Helper()
		page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, testserver.WithAsOf(t, target, cut))
		return page
	}
	whole := past(list)
	timeOf := func(key, member string) string {
		t.Helper()
		at, _ := whole.Items[slices.Index(whole.keys(), key)][member].(string)
		if at == "" {
			t.Fatalf("%s has no %s at the cut", key, member)
		}
		return at
	}
	updated, closed := timeOf(held, "updated_at"), timeOf(shut, "closed_at")
	applied := map[string]struct {
		sent url.Values
		want []string
	}{
		"status":       {url.Values{"status": {"in_progress"}}, []string{held}},
		"parent":       {url.Values{"parent": {parent}}, []string{held}},
		"label":        {url.Values{"label": {"kept"}}, []string{held}},
		"priority":     {url.Values{"priority": {"1"}}, []string{held, heir}},
		"advances":     {url.Values{"advances": {advanced}}, []string{held, heir}},
		"own":          {url.Values{"advances": {advanced}, "own": {"true"}}, []string{held}},
		"open":         {url.Values{"open": {"true"}}, []string{parent, later, aside, held, heir}},
		"updated_from": {url.Values{"updated_from": {updated}}, []string{held, heir}},
		"updated_to":   {url.Values{"updated_to": {updated}}, []string{parent, later, shut, aside}},
		"closed_from":  {url.Values{"closed_from": {closed}}, []string{shut}},
		"closed_to":    {url.Values{"closed_to": {cut.Time().Format(time.RFC3339Nano)}}, []string{shut}},
		"key":          {url.Values{"key": {held, made}}, []string{held}},
	}
	for name, row := range applied {
		target := sent(row.sent)
		want := slices.Sorted(slices.Values(row.want))
		page := past(target)
		if got := slices.Sorted(slices.Values(page.keys())); !slices.Equal(got, want) || page.Total != len(want) {
			t.Errorf("GET %s as of the cut lists %v of %d, want %v, which %s kept then", target, got, page.Total, want, name)
		}
		if present, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target); slices.Equal(slices.Sorted(slices.Values(present.keys())), want) {
			t.Errorf("GET %s lists %v now as at the cut, so its answer there proves nothing", target, want)
		}
	}
	withMoves := past(sent(url.Values{"moved": {"true"}}))
	for _, row := range withMoves.Items {
		if at, given := row["moved_at"]; (at != nil && given) != (row["key"] == aside) {
			t.Errorf("moved=true as of the cut gives %v the moved_at %v, want a time for %s alone, which stood in the backlog then", row["key"], at, aside)
		}
	}
	if !slices.Equal(withMoves.keys(), whole.keys()) {
		t.Errorf("moved=true as of the cut lists %v, want every issue, %v", withMoves.keys(), whole.keys())
	}

	known := append(slices.Collect(maps.Keys(applied)), "moved", "sort", "limit", "offset", "page_token")
	for form := range listFormsRefusedAtACut(held) {
		name, _, _ := strings.Cut(form, "=")
		known = append(known, name)
	}
	for _, name := range declaredQueryNames(reflect.TypeFor[lists.IssueFiltersV2]()) {
		if !slices.Contains(known, name) {
			t.Errorf("the /api/v2 issue lists take %s, and no test says whether a past time applies it or refuses it: apply it in the list's statement at a cut or refuse it in RefuseIssueListAtCut, then add it here", name)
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

// TestTheSecondPageOfAV2ListAtACutHoldsWhatFollowedTheFirstThen holds the pages of a list at a past time
// to the list as it stood then, in each order, by offset and by the next of each page. The next of a page
// reads the time of its page alone.
func TestTheSecondPageOfAV2ListAtACutHoldsWhatFollowedTheFirstThen(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVP"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Pages at a cut"}, "alice")
	parent := apitest.CreateAtCutIssue(t, handler, project, "A parent", nil)
	for index := range 4 {
		apitest.CreateAtCutIssue(t, handler, project, fmt.Sprintf("Issue %d", index), map[string]any{"parent": parent})
	}
	earlier := apitest.CutAfterSettling(t, database, settle)
	apitest.CreateAtCutIssue(t, handler, project, "Issue 4", map[string]any{"parent": parent})
	cut := apitest.CutAfterSettling(t, database, settle)
	orders := []string{"", "&sort=-status", "&sort=rank", "&sort=-rank", "&sort=created", "&sort=-created"}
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
		followed, behind := was.first.keys(), was.first
		for behind.Next != nil && len(followed) < len(was.whole) {
			behind, _ = issuestest.ReadAsAlice[issuePageAtCut](t, handler, *behind.Next)
			if behind.Total != len(was.whole) {
				t.Errorf("GET %s: a page that next names counts %d issues as of the cut, want %d as on the first page", target, behind.Total, len(was.whole))
			}
			followed = append(followed, behind.keys()...)
		}
		if !slices.Equal(followed, was.whole) || behind.Next != nil {
			t.Errorf("GET %s: the pages that next names hold %v as of the cut, want the list as it stood then, %v, and no page after it", target, followed, was.whole)
		}
		now := withoutAsOf(t, *was.first.Next)
		for _, moved := range []string{now, testserver.WithAsOf(t, now, earlier)} {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, moved, nil, "alice"), http.StatusBadRequest, apicode.PageTokenFilters.Name())
		}
		if past := page(target, 90); len(past.Items) != 0 || past.Total != len(was.whole) {
			t.Errorf("GET %s past the last issue as of the cut: %v of %d, want no issue of %d", target, past.keys(), past.Total, len(was.whole))
		}
		present, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, target)
		if !slices.Equal(present.keys(), was.whole) && slices.Contains(present.keys(), made) {
			changed++
		}
	}
	if changed != len(targets) {
		t.Errorf("the writes between the pages changed %d of the %d lists: the others prove nothing", changed, len(targets))
	}
}

func withoutAsOf(t *testing.T, target string) string {
	t.Helper()
	address, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	query := address.Query()
	if !query.Has("as_of") {
		t.Fatalf("%s names no past time", target)
	}
	query.Del("as_of")
	address.RawQuery = query.Encode()
	return address.String()
}

func TestAV2ListByCloseTimeAtACutReadsTheClosesOfThen(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project = "ATVC"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Closes at a cut"}, "alice")
	setStatus := func(key, status string) {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, "alice")
	}
	closedLater := apitest.CreateAtCutIssue(t, handler, project, "Closed after the cut", nil)
	reopened := apitest.CreateAtCutIssue(t, handler, project, "Reopened after the cut", nil)
	last := apitest.CreateAtCutIssue(t, handler, project, "Closed last", nil)
	first := apitest.CreateAtCutIssue(t, handler, project, "Closed first", nil)
	open := apitest.CreateAtCutIssue(t, handler, project, "Never closed", nil)
	setStatus(first, "done")
	setStatus(reopened, "done")
	setStatus(last, "done")
	cut := apitest.CutAfterSettling(t, database, settle)
	setStatus(reopened, "todo")
	setStatus(closedLater, "done")
	settle()

	for sort, want := range map[string]struct{ then, now []string }{
		"closed_at":  {[]string{first, reopened, last, closedLater, open}, []string{first, last, closedLater, reopened, open}},
		"-closed_at": {[]string{last, reopened, first, open, closedLater}, []string{closedLater, last, first, open, reopened}},
	} {
		target := "/api/v2/projects/" + project + "/issues?sort=" + sort
		pages := func(target string) []string {
			var offsets, followed []string
			for _, offset := range []string{"0", "2", "4"} {
				page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, apitest.WithQuery(target, "limit=2&offset="+offset))
				offsets = append(offsets, page.keys()...)
			}
			for next := new(apitest.WithQuery(target, "limit=1")); next != nil && len(followed) < 10; {
				page, _ := issuestest.ReadAsAlice[issuePageAtCut](t, handler, *next)
				followed, next = append(followed, page.keys()...), page.Next
			}
			if !slices.Equal(followed, offsets) {
				t.Errorf("GET %s: the next pages list %v, and the offsets %v", target, followed, offsets)
			}
			return offsets
		}
		if now := pages(target); !slices.Equal(now, want.now) {
			t.Fatalf("GET %s now lists %v, want %v", target, now, want.now)
		}
		if then := pages(testserver.WithAsOf(t, target, cut)); !slices.Equal(then, want.then) {
			t.Errorf("GET %s as of the cut lists %v, want the closes of then, %v", target, then, want.then)
		}
	}
}

func TestAV2IssueReadAtACutHidesAPrivateProjectsIssues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const seen = apitest.BrokerTestProject
	goal := apitest.CreateTestPriority(t, rig.Handler, map[string]any{"title": "A goal of the private parent"}, apitest.BrokerTestPerson).ID
	hiddenParent := rig.Issue(t, apitest.PrivateTestProject, "The concealed parent", map[string]any{"priority": 1, "advances": []string{goal}})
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
			"/api/v2/issues/" + hiddenParent, "/api/v2/projects/" + apitest.PrivateTestProject + "/issues",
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
		byGoal := "/api/v2/issues?advances=" + goal
		if _, advancing := read(at(byGoal), apitest.BrokerTestPerson); !slices.Contains(pageOf(t, advancing).keys(), shown) {
			t.Fatalf("GET %s by a member at a cut %s lists %v, want %s, which has the goal from its private parent", byGoal, when, pageOf(t, advancing).keys(), shown)
		}
		for _, target := range []string{
			list, "/api/v2/issues?ref=" + hiddenParent, "/api/v2/issues?key=" + hiddenParent, "/api/v2/issues?parent=" + hiddenParent, "/api/v2/issues?priority=1",
			byGoal, byGoal + "&own=true", "/api/v2/projects/" + seen + "/issues",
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

func TestAProjectsIssueListAtACutAnswersByTheProjectsOfThatTime(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	const before, later, hidden, missing = apitest.BrokerTestProject, "LATER", apitest.PrivateTestProject, "NEVER"
	kept := rig.Issue(t, before, "Made before the cut", nil)
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": later, "name": "Made after the cut"}, apitest.BrokerTestPerson)
	made := rig.Issue(t, later, "Made after the cut", nil)
	testserver.SettleServed(t, rig.Served)

	const notServed = "400 " + contracts.DispatchAsOfNotServed
	for _, reader := range []struct {
		name, person string
		prepare      func(*testing.T)
		seesHidden   bool
	}{
		{name: "a caller who sees every row", person: apitest.BrokerTestPerson, prepare: func(*testing.T) {}, seesHidden: true},
		{name: "a caller with limited sight", person: apitest.UnlistedPerson, prepare: rig.MakePrivate},
	} {
		reader.prepare(t)
		read := func(target string) string {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, reader.person)
			switch answer.Code {
			case http.StatusNotFound:
				return fmt.Sprintf("404 %v %s", answer.Header(), answer.Body)
			case http.StatusBadRequest:
				return "400 " + refusalCodeOf(answer.Body.Bytes())
			}
			page := apitest.DecodeBody[issuePageAtCut](t, answer)
			return fmt.Sprintf("200 %v of %d", page.keys(), page.Total)
		}
		listOf := func(project, query string) string { return "/api/v2/projects/" + project + "/issues" + query }
		notFoundThen, notFoundNow := read(testserver.WithAsOf(t, listOf(missing, ""), cut)), read(listOf(missing, ""))
		for _, answer := range []string{notFoundThen, notFoundNow} {
			if !strings.HasPrefix(answer, "404 ") || !strings.Contains(answer, `"PROJECT_NOT_FOUND"`) {
				t.Fatalf("the issue list of no project by %s answers %s, want 404 PROJECT_NOT_FOUND", reader.name, answer)
			}
		}
		hiddenThen, hiddenNow, hiddenRefused := "200 [] of 0", "200 [] of 0", notServed
		if !reader.seesHidden {
			hiddenThen, hiddenNow, hiddenRefused = notFoundThen, notFoundNow, notFoundThen
		}
		for _, row := range []struct{ target, then, now string }{
			{listOf(before, ""), "200 [" + kept + "] of 1", "200 [" + kept + "] of 1"},
			{listOf(later, ""), notFoundThen, "200 [" + made + "] of 1"},
			{listOf(hidden, ""), hiddenThen, hiddenNow},
			{listOf(missing, ""), notFoundThen, notFoundNow},
			{listOf(before, "?claim=unclaimed"), notServed, "200 [" + kept + "] of 1"},
			{listOf(later, "?claim=unclaimed"), notFoundThen, "200 [" + made + "] of 1"},
			{listOf(hidden, "?claim=unclaimed"), hiddenRefused, hiddenNow},
			{listOf(missing, "?claim=unclaimed"), notFoundThen, notFoundNow},
			{"/api/v2/issues?project=" + later, "200 [] of 0", "200 [" + made + "] of 1"},
			{"/api/v2/issues?project=" + missing, "200 [] of 0", "200 [] of 0"},
		} {
			if then := read(testserver.WithAsOf(t, row.target, cut)); then != row.then {
				t.Errorf("GET %s as of the cut by %s answers %s, want %s", row.target, reader.name, then, row.then)
			}
			if now := read(row.target); now != row.now {
				t.Errorf("GET %s by %s answers %s, want %s", row.target, reader.name, now, row.now)
			}
		}
	}
}
