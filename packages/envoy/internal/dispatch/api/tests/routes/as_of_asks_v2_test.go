//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type askCutKey struct{}

func answeringPastAsks(t *testing.T, handler http.Handler, served *api.ServerForTest) http.Handler {
	t.Helper()
	past := http.NewServeMux()
	for name, place := range map[string]string{"GET /api/v2/asks": "/items/*", "GET /api/v2/issues/{key}/asks": "/items/*", "GET /api/v2/asks/{id}": ""} {
		thread := place + "/thread"
		absent := slices.Concat(asof.AskFields(place), asof.RouteReachFields(thread), asof.CommentFields(thread+"/replies/*"), []asof.AbsentField{
			{Pointer: place + "/anchor_block", Reason: asof.ReasonAnchorBlock},
			{Pointer: place + "/mark/snoozed_until", Reason: asof.ReasonNoEvent},
		})
		routes := api.ServerRoutesForTest(served)
		route := routes[slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == name })]
		present := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			core.NewPastAnswerForTest(core.PastAnswerFieldsForTest{
				ResponseWriter: w, Route: name, Absent: absent, Cut: r.Context().Value(askCutKey{}).(asof.Cut),
				Misnamed: func(route, problem string) { t.Errorf("%s: %s", route, problem) },
			}).Serve(r, present)
		}
		past.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		value := query.Get(core.AsOfParameterForTest)
		if !strings.HasPrefix(r.URL.Path, "/api/v2/") || value == "" {
			handler.ServeHTTP(w, r)
			return
		}
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			t.Errorf("read the time of %s: %v", r.URL, err)
			return
		}
		query.Del(core.AsOfParameterForTest)
		asked := r.Clone(context.WithValue(r.Context(), askCutKey{}, asof.CutAt(at)))
		asked.URL.RawQuery = query.Encode()
		past.ServeHTTP(w, asked)
	})
}

type pastAsks struct {
	*testserver.AsOfThreadWorld
	cut                                                                          asof.Cut
	issue, document                                                              string
	answered, edited, replied, anchored, closedBefore, resolved, late, onProject string
}

func newPastAsks(t *testing.T, project string) *pastAsks {
	t.Helper()
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	w := &pastAsks{AsOfThreadWorld: world}
	apitest.DispatchRequest(t, w.Handler, http.MethodGet, "/api/v1/projects", nil, "bob")
	w.issue = apitest.AsOfIssue(t, w.Handler, map[string]any{
		"project": project, "title": "Asks read at a cut", "spec": "Intro.\n\nThe second paragraph.\n", "assignee": "alice", "priority": 2,
	}).Key
	issue := "/api/v1/issues/" + w.issue
	w.patchIssue(t, map[string]any{"route": "session:" + apitest.AsOfListenerSession})
	open := func(owner string, body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, owner+"/asks", body)).ID
	}
	w.answered = open(issue, map[string]any{"question": "Which day do we ship?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}}})
	w.edited = open(issue, map[string]any{"question": "Do we ship this week?"})
	w.replied = open(issue, map[string]any{"question": "Who reviews it?", "urgency": "blocking"})
	w.anchored = open(issue, map[string]any{"question": "Is the intro right?", "anchor": map[string]any{"artifact": "spec", "quote": "Intro."}})
	w.closedBefore = open(issue, map[string]any{"question": "Which day do we review?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}}})
	w.resolved = open(issue, map[string]any{"question": "Is this one needed?"})
	document := apitest.AsOfUpload(t, w.Handler, "/api/v1/projects/"+project, "plan.md", "# Plan\n\nThe plan.\n")
	w.document = document.ID
	w.onProject = open("/api/v1/artifacts/"+document.ID, map[string]any{"question": "Is the plan right?"})
	reply := func(ask, body string) {
		t.Helper()
		apitest.AsOfWrite(t, w.Handler, http.MethodPost, issue+"/comments", map[string]any{"body": body, "ask_id": ask}, "alice")
	}
	reply(w.replied, "Written before the cut.")
	w.answer(t, w.closedBefore, map[string]any{"selected": []string{"Monday"}})
	w.edit(t, w.edited, "Do we ship this month?")
	w.edit(t, w.replied, "Who of us reviews it?")

	w.cut = takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(w.Served).Store, w.cut.Time().Add(time.Millisecond))
	w.answer(t, w.answered, map[string]any{"selected": []string{"Tuesday"}})
	w.edit(t, w.edited, "Do we ship this year?")
	reply(w.replied, "Written after the cut.")
	reply(w.anchored, "Written after the cut.")
	apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, "/api/v1/asks/"+w.resolved+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	w.answer(t, w.onProject, map[string]any{"text": "Yes."})
	w.late = open(issue, map[string]any{"question": "Opened after the cut?"})
	w.patchIssue(t, map[string]any{"assignee": "bob", "priority": 0, "title": "Renamed after the cut"})
	w.Settle(t)
	w.Handler = answeringPastAsks(t, w.Handler, w.Served)
	return w
}

func (w *pastAsks) patchIssue(t *testing.T, body map[string]any) {
	t.Helper()
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.issue, body, "alice")
}

func (w *pastAsks) answer(t *testing.T, ask string, body map[string]any) {
	t.Helper()
	apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", body, "alice")
}

func (w *pastAsks) edit(t *testing.T, ask, question string) {
	t.Helper()
	apitest.AsOfSessionWrite(t, w.Handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{"question": question})
}

func idsOf(asks []any) []string {
	ids := []string{}
	for _, ask := range asks {
		ids = append(ids, ask.(map[string]any)["id"].(string))
	}
	return ids
}

func requireSameMembers(t *testing.T, what string, was, is map[string]any, gone, added []string) {
	t.Helper()
	for member, value := range was {
		now, held := is[member]
		switch {
		case !held && !slices.Contains(gone, member):
			t.Errorf("%s: the new answer has no %s, which the old one gives as %s", what, member, apitest.AbbreviateValue(value))
		case held && !reflect.DeepEqual(value, now):
			t.Errorf("%s: %s is %s, want %s as the old route answers", what, member, apitest.AbbreviateValue(now), apitest.AbbreviateValue(value))
		}
	}
	for member, value := range is {
		if _, held := was[member]; !held && !slices.Contains(added, member) {
			t.Errorf("%s: the new answer has %s as well: %s", what, member, apitest.AbbreviateValue(value))
		}
	}
}

func requireSameLeftOut(t *testing.T, what string, was, is []string, moved func(string) string) {
	t.Helper()
	want := make([]string, len(was))
	for index, pointer := range was {
		want[index] = moved(pointer)
	}
	slices.Sort(want)
	left := slices.Sorted(slices.Values(is))
	if !slices.Equal(left, want) {
		t.Errorf("%s leaves out %v, want %v as the old route does", what, left, want)
	}
}

var addedToAskRows = []string{"opened_event_id", "ref", "issue", "document", "priority", "last_reply", "scope_artifact_id"}

// TestOneAskAtACutOnV2IsWhatV1Answers: the read of an ask with its thread at a past time is the
// answer that the old route gives there, member by member, and it leaves out the same members.
func TestOneAskAtACutOnV2IsWhatV1Answers(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVO")
	for name, ask := range map[string]string{
		"answered after the cut": w.answered, "edited after the cut": w.edited, "replied to after the cut": w.replied,
		"anchored": w.anchored, "answered before the cut": w.closedBefore, "resolved after the cut": w.resolved, "on a project's document": w.onProject,
	} {
		t.Run(name, func(t *testing.T) {
			old, leftOld := w.ReadAt(t, "/api/v1/asks/"+ask, w.cut)
			read, left := w.ReadAt(t, "/api/v2/asks/"+ask+"?include=thread", w.cut)
			was, is := old.(map[string]any), read.(map[string]any)
			row, _ := was["ask"].(map[string]any)
			thread, _ := is["thread"].(map[string]any)
			delete(was, "ask")
			delete(is, "thread")
			requireSameMembers(t, "the ask", row, is, nil, addedToAskRows)
			requireSameMembers(t, "its thread", was, thread, nil, nil)
			requireSameLeftOut(t, "the ask", leftOld, left, func(pointer string) string {
				if rest, ofAsk := strings.CutPrefix(pointer, "/ask/"); ofAsk {
					return "/" + rest
				}
				return "/thread" + pointer
			})
			alone, leftAlone := w.ReadAt(t, "/api/v2/asks/"+ask, w.cut)
			if !reflect.DeepEqual(alone, read) {
				t.Errorf("without its thread the ask at the cut is %s, want %s", apitest.AbbreviateValue(alone), apitest.AbbreviateValue(read))
			}
			ofAsk := slices.DeleteFunc(slices.Clone(left), func(pointer string) bool { return strings.HasPrefix(pointer, "/thread") })
			requireSameLeftOut(t, "the ask without its thread", ofAsk, leftAlone, func(pointer string) string { return pointer })
			marked, leftMarked := w.ReadAt(t, "/api/v2/asks/"+ask+"?include=mark", w.cut)
			if mark, _ := marked.(map[string]any)["mark"].(map[string]any); mark["id"] != ask || !slices.Contains(leftMarked, "/mark/snoozed_until") {
				t.Errorf("the ask's mark at the cut is %s and it leaves out %v, want /mark/snoozed_until among them, which no event records", apitest.AbbreviateValue(mark), leftMarked)
			}
		})
	}
}

// TestAnIssuesAsksAtACutOnV2AreWhatV1Answers: in each state the list of an issue's asks at a past
// time is the old route's, in its order, and its pages and total are those of that time.
func TestAnIssuesAsksAtACutOnV2AreWhatV1Answers(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVI")
	open := []string{w.answered, w.edited, w.replied, w.anchored, w.resolved}
	all := []string{w.answered, w.edited, w.replied, w.anchored, w.closedBefore, w.resolved}
	for state, want := range map[string][]string{"all": all, "open": open, "answered": {w.closedBefore}, "resolved": {}} {
		t.Run(state, func(t *testing.T) {
			target := "/api/v2/issues/" + w.issue + "/asks?include=thread&state=" + state
			read, left := w.ReadAt(t, target, w.cut)
			page := read.(map[string]any)
			items, _ := page["items"].([]any)
			if ids := idsOf(items); !slices.Equal(ids, want) || page["total"] != number(len(want)) {
				t.Fatalf("the asks at the cut are %v of %v, want %v and their number", ids, page["total"], want)
			}
			if state != "resolved" {
				old, leftOld := w.ReadAt(t, "/api/v1/issues/"+w.issue+"/asks?thread=1&state="+state, w.cut)
				requireSameRows(t, old.([]any), items)
				requireSameLeftOut(t, "the list", leftOld, left, func(pointer string) string { return "/items" + pointer })
			}
			w.requirePages(t, target, items, len(want))
		})
	}
	_, left := w.ReadAt(t, "/api/v2/issues/"+w.issue+"/asks?include=mark", w.cut)
	if !slices.Contains(left, "/items/*/mark/snoozed_until") {
		t.Errorf("the marks at the cut leave out %v, want /items/*/mark/snoozed_until among them", left)
	}
}

func (w *pastAsks) requirePages(t *testing.T, target string, items []any, total int) {
	t.Helper()
	const limit = 2
	paged := []any{}
	for offset := 0; offset == 0 || offset < total; offset += limit {
		read, _ := w.ReadAt(t, target+"&"+url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}.Encode(), w.cut)
		page := read.(map[string]any)
		if page["total"] != number(total) {
			t.Errorf("the page from %d has the total %v, want %d", offset, page["total"], total)
		}
		paged = append(paged, page["items"].([]any)...)
	}
	if !reflect.DeepEqual(paged, append([]any{}, items...)) {
		t.Errorf("the pages at the cut hold %v, want %v", idsOf(paged), idsOf(items))
	}
}

func requireSameRows(t *testing.T, was, is []any) {
	t.Helper()
	if len(was) != len(is) {
		t.Fatalf("the old route lists %d asks at the cut and the new one %d", len(was), len(is))
	}
	for index := range was {
		row, now := was[index].(map[string]any), is[index].(map[string]any)
		requireSameMembers(t, "ask "+now["id"].(string), row, now, nil, slices.DeleteFunc(slices.Clone(addedToAskRows), func(member string) bool { return member == "last_reply" }))
	}
}

func number(value int) json.Number { return json.Number(strconv.Itoa(value)) }
