//go:build testhooks

package routes_test

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type pastAsks struct {
	*testserver.AsOfThreadWorld
	cut                                                                                          asof.Cut
	issue, document                                                                              string
	issueThen, repliedThen                                                                       map[string]any
	answered, edited, replied, anchored, closedBefore, resolvedBefore, resolved, late, onProject string
}

func newPastAsks(t *testing.T, project string) *pastAsks {
	t.Helper()
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	w := &pastAsks{AsOfThreadWorld: world}
	apitest.DispatchRequest(t, w.Handler, http.MethodGet, "/api/v1/projects", nil, "bob")
	made := apitest.AsOfIssue(t, w.Handler, map[string]any{
		"project": project, "title": "Asks read at a cut", "spec": "Intro.\n\nThe second paragraph.\n", "assignee": "alice", "priority": 2,
	})
	w.issue, w.issueThen = made.Key, map[string]any{"key": made.Key, "title": "Asks read at a cut", "status": made.Status, "assignee": "alice"}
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
	w.resolvedBefore = open(issue, map[string]any{"question": "Was this one needed?"})
	w.resolved = open(issue, map[string]any{"question": "Is this one needed?"})
	document := apitest.AsOfUpload(t, w.Handler, "/api/v1/projects/"+project, "plan.md", "# Plan\n\nThe plan.\n")
	w.document = document.ID
	w.onProject = open("/api/v1/artifacts/"+document.ID, map[string]any{"question": "Is the plan right?"})
	reply := func(ask, body string) model.Comment {
		t.Helper()
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, issue+"/comments", map[string]any{"body": body, "ask_id": ask}, "alice"))
	}
	w.repliedThen = map[string]any{
		"author":     map[string]any{"kind": "user", "id": "alice", "proven": true},
		"created_at": reply(w.replied, "Written before the cut.").CreatedAt.UTC().Format(time.RFC3339Nano),
	}
	w.answer(t, w.closedBefore, map[string]any{"selected": []string{"Monday"}})
	w.resolve(t, w.resolvedBefore, "Settled before the cut.")
	w.edit(t, w.edited, "Do we ship this month?")
	w.edit(t, w.replied, "Who of us reviews it?")

	w.cut = takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(w.Served).Store, w.cut.Time().Add(time.Millisecond))
	w.answer(t, w.answered, map[string]any{"selected": []string{"Tuesday"}})
	w.edit(t, w.edited, "Do we ship this year?")
	reply(w.replied, "Written after the cut.")
	reply(w.anchored, "Written after the cut.")
	w.resolve(t, w.resolved, "Settled elsewhere.")
	w.answer(t, w.onProject, map[string]any{"text": "Yes."})
	w.late = open(issue, map[string]any{"question": "Opened after the cut?"})
	w.patchIssue(t, map[string]any{"assignee": "bob", "priority": 0, "title": "Renamed after the cut", "status": "in_progress"})
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/artifacts/"+w.document, map[string]any{"name": "renamed.md"}, "alice")
	w.Settle(t)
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

func (w *pastAsks) resolve(t *testing.T, ask, reason string) {
	t.Helper()
	apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": "resolved", "reason": reason})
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

func requireSameMembers(t *testing.T, what string, was, is map[string]any, added []string) {
	t.Helper()
	for member, value := range was {
		now, held := is[member]
		switch {
		case !held:
			t.Errorf("%s: the new answer has no %s, which the old one gives as %s", what, member, apitest.AbbreviateValue(value))
		case !reflect.DeepEqual(value, now):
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

var addedToAskRows = []string{"opened_event_id", "ref", "issue", "document", "priority", "resolved_priority", "priority_from", "last_reply", "scope_artifact_id"}

func (w *pastAsks) requireOwnerThen(t *testing.T, ask string, is map[string]any) {
	t.Helper()
	want := map[string]any{"issue": w.issueThen, "document": nil, "priority": number(2), "resolved_priority": number(2), "priority_from": nil, "last_reply": nil, "ref": "dispatch://" + w.issue + "/ask/" + ask}
	moved := []string{"issue", "priority", "resolved_priority"}
	switch ask {
	case w.onProject:
		project, _, _ := strings.Cut(w.issue, "-")
		want["issue"], want["priority"], want["resolved_priority"], want["ref"] = nil, nil, nil, "dispatch://"+project+"/artifact/plan-md/ask/"+ask
		want["document"] = map[string]any{"project": project, "slug": "plan-md", "name": "plan.md"}
		moved = []string{"document"}
	case w.replied:
		want["last_reply"] = w.repliedThen
		moved = append(moved, "last_reply")
	case w.anchored:
		moved = append(moved, "last_reply")
	}
	for member, value := range want {
		if !reflect.DeepEqual(is[member], value) {
			t.Errorf("%s at the cut is %s, want %s", member, apitest.AbbreviateValue(is[member]), apitest.AbbreviateValue(value))
		}
	}
	now := w.ReadNow(t, "/api/v2/asks/"+ask).(map[string]any)
	for _, member := range moved {
		if reflect.DeepEqual(now[member], want[member]) {
			t.Errorf("%s at the present is still %s, so its value at the cut proves nothing", member, apitest.AbbreviateValue(now[member]))
		}
	}
}

// TestOneAskAtACutOnV2IsWhatV1Answers: the read of an ask with its thread at a past time is the
// answer that the old route gives there, member by member, and it leaves out the same members. The
// members that the old route does not give are those of that time too, each of which has another value
// at the present. With Dispatch-Trees each answer draws the same trees.
func TestOneAskAtACutOnV2IsWhatV1Answers(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVO")
	for name, ask := range map[string]string{
		"answered after the cut": w.answered, "edited after the cut": w.edited, "replied to after the cut": w.replied,
		"anchored": w.anchored, "answered before the cut": w.closedBefore, "resolved before the cut": w.resolvedBefore,
		"resolved after the cut": w.resolved, "on a project's document": w.onProject,
	} {
		t.Run(name, func(t *testing.T) {
			var read any
			var left []string
			for _, trees := range []bool{true, false} {
				_, old, leftOld := answerAtCut(t, w.Handler, "/api/v1/asks/"+ask, w.cut, trees)
				_, read, left = answerAtCut(t, w.Handler, "/api/v2/asks/"+ask+"?include=thread", w.cut, trees)
				was, is := old.(map[string]any), read.(map[string]any)
				row, _ := was["ask"].(map[string]any)
				thread, _ := is["thread"].(map[string]any)
				delete(was, "ask")
				delete(is, "thread")
				requireSameMembers(t, "the ask", row, is, addedToAskRows)
				w.requireOwnerThen(t, ask, is)
				requireSameMembers(t, "its thread", was, thread, nil)
				requireSameLeftOut(t, "the ask", leftOld, left, func(pointer string) string {
					if rest, ofAsk := strings.CutPrefix(pointer, "/ask/"); ofAsk {
						return "/" + rest
					}
					return "/thread" + pointer
				})
				if _, drawn := is["question_tree"]; drawn != trees {
					t.Errorf("the ask at the cut has a question_tree: %t, want %t", drawn, trees)
				}
			}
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
	all := []string{w.answered, w.edited, w.replied, w.anchored, w.closedBefore, w.resolvedBefore, w.resolved}
	for state, want := range map[string][]string{"all": all, "open": open, "answered": {w.closedBefore}, "resolved": {w.resolvedBefore}} {
		t.Run(state, func(t *testing.T) {
			target := "/api/v2/asks?issue=" + w.issue + "&include=thread&state=" + state
			read, _ := w.ReadAt(t, target, w.cut)
			page := read.(map[string]any)
			items, _ := page["items"].([]any)
			if ids := idsOf(items); !slices.Equal(ids, want) || page["total"] != number(len(want)) {
				t.Fatalf("the asks at the cut are %v of %v, want %v and their number", ids, page["total"], want)
			}
			ofOldRoute := state
			if state == "resolved" {
				ofOldRoute = "all"
			}
			for _, trees := range []bool{true, false} {
				_, old, leftOld := answerAtCut(t, w.Handler, "/api/v1/issues/"+w.issue+"/asks?thread=1&state="+ofOldRoute, w.cut, trees)
				_, read, left := answerAtCut(t, w.Handler, target, w.cut, trees)
				was := slices.DeleteFunc(old.([]any), func(ask any) bool { return !slices.Contains(want, ask.(map[string]any)["id"].(string)) })
				requireSameRows(t, was, read.(map[string]any)["items"].([]any))
				if state == ofOldRoute {
					requireSameLeftOut(t, "the list", leftOld, left, func(pointer string) string { return "/items" + pointer })
				}
			}
			w.requirePages(t, target, items, len(want))
		})
	}
	_, left := w.ReadAt(t, "/api/v2/asks?include=mark&issue="+w.issue, w.cut)
	if !slices.Contains(left, "/items/*/mark/snoozed_until") {
		t.Errorf("the marks at the cut leave out %v, want /items/*/mark/snoozed_until among them", left)
	}
}

// TestTheAsksOfAnIssueAndOfADocumentAtACutAreThoseOfTheirOldListsInEachState: in each state that the list takes, the
// asks of an issue and those of a project's document at a past time are the ones that their old lists hold in that state,
// in the same order and with the same members. At the present each of these lists is another.
func TestTheAsksOfAnIssueAndOfADocumentAtACutAreThoseOfTheirOldListsInEachState(t *testing.T) {
	t.Parallel()
	w, takeCut := testserver.NewAsOfThreadWorld(t, "ASVE")
	document := apitest.AsOfUpload(t, w.Handler, "/api/v1/projects/ASVE", "plan.md", "# Plan\n\nThe plan.\n").ID
	places := map[string]string{"issue=" + w.Issue: "/api/v1/issues/" + w.Issue + "/asks", "artifact=" + document: "/api/v1/artifacts/" + document + "/asks"}
	end := func(ask, how string) {
		t.Helper()
		if how == "answered" {
			apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Yes."}, "alice")
			return
		}
		apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{"kind": how, "reason": "Not needed."})
	}
	open := func(old, question string) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, old, map[string]any{"question": question})).ID
	}
	later, stood := map[string]string{}, map[string]map[string][]string{}
	for place, old := range places {
		stood[place] = map[string][]string{}
		for _, one := range []struct{ state, before, after string }{
			{"open", "", ""}, {"answered", "answered", ""}, {"resolved", "resolved", ""}, {"resolved", "retracted", ""},
			{"open", "", "answered"}, {"open", "", "resolved"}, {"open", "", "retracted"},
		} {
			ask := open(old, "Is it "+one.before+" and then "+one.after+"?")
			stood[place][one.state], stood[place]["all"] = append(stood[place][one.state], ask), append(stood[place]["all"], ask)
			if one.before != "" {
				end(ask, one.before)
			}
			if one.after != "" {
				later[ask] = one.after
			}
		}
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(w.Served).Store, cut.Time().Add(time.Millisecond))
	for ask, how := range later {
		end(ask, how)
	}
	for _, old := range places {
		open(old, "Opened after the cut?")
	}
	w.Settle(t)
	for place, old := range places {
		_, all, _ := answerAtCut(t, w.Handler, old, cut, false)
		for _, state := range append([]string{"all"}, pmdoc.AskStateChoices...) {
			what := "GET /api/v2/asks?" + place + " in the state " + state
			was := slices.DeleteFunc(slices.Clone(all.([]any)), func(ask any) bool { return state != "all" && ask.(map[string]any)["state"] != state })
			list, _ := w.ReadAt(t, "/api/v2/asks?include=thread&"+place+"&state="+state, cut)
			items := list.(map[string]any)["items"].([]any)
			if want := stood[place][state]; len(want) == 0 || !slices.Equal(idsOf(was), want) || !slices.Equal(idsOf(items), want) {
				t.Errorf("%s holds %v at the cut and the old list %v, want %v of both", what, idsOf(items), idsOf(was), want)
				continue
			}
			for index := range was {
				requireSameMembers(t, what+": ask "+idsOf(items)[index], was[index].(map[string]any), items[index].(map[string]any), append([]string{"thread"}, addedToAskRows...))
			}
			if now := w.ReadNow(t, "/api/v2/asks?"+place+"&state="+state).(map[string]any)["items"].([]any); slices.Equal(idsOf(now), idsOf(items)) {
				t.Errorf("%s holds the same asks now as at the cut, so the cut proves nothing", what)
			}
		}
	}
}

func requireSameRows(t *testing.T, was, is []any) {
	t.Helper()
	if len(was) != len(is) {
		t.Fatalf("the old route lists %d asks at the cut and the new one %d", len(was), len(is))
	}
	for index := range was {
		row, now := was[index].(map[string]any), is[index].(map[string]any)
		requireSameMembers(t, "ask "+now["id"].(string), row, now, slices.DeleteFunc(slices.Clone(addedToAskRows), func(member string) bool { return member == "last_reply" }))
	}
}

// TestTheOpenAsksAtACutOnV2AreWhatV1Answers: the open asks of a project and those of a session at a
// past time are the ones of the old route, whose members they give at that time. The counts, the
// pages and as_of are of that time too.
func TestTheOpenAsksAtACutOnV2AreWhatV1Answers(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVL")
	want := []string{w.answered, w.edited, w.replied, w.anchored, w.resolved, w.onProject}
	for name, scope := range map[string]string{"a project's": "project=ASVL", "a session's": "author_session=" + apitest.SessionActor()["id"].(string)} {
		t.Run(name, func(t *testing.T) {
			target := "/api/v2/asks?state=open&sort=created_at&include=thread&" + strings.Replace(scope, "author_session", "agent", 1)
			read, left := w.ReadAt(t, target, w.cut)
			list := read.(map[string]any)
			items, _ := list["items"].([]any)
			if ids := idsOf(items); !slices.Equal(ids, want) {
				t.Fatalf("the open asks at the cut are %v, want %v", ids, want)
			}
			if at, _ := list["as_of"].(string); !apitest.NamesInstant(at, w.cut.Time()) {
				t.Errorf("as_of at the cut is %q, want %s", at, w.cut)
			}
			counts := map[string]any{"total": number(6), "waiting_on_human": number(5), "waiting_on_agent": number(1)}
			for member, value := range counts {
				if list[member] != value {
					t.Errorf("%s at the cut is %v, want %v", member, list[member], value)
				}
			}
			old, _ := w.ReadAt(t, "/api/v1/asks/open?"+scope, w.cut)
			listed, _ := old.(map[string]any)["asks"].([]any)
			byAge := slices.Clone(listed)
			slices.SortFunc(byAge, func(a, b any) int {
				x, y := a.(map[string]any), b.(map[string]any)
				return cmp.Or(strings.Compare(x["created_at"].(string), y["created_at"].(string)), strings.Compare(x["id"].(string), y["id"].(string)))
			})
			if ids := idsOf(byAge); !slices.Equal(ids, want) {
				t.Fatalf("the old route lists %v at the cut, want %v", ids, want)
			}
			for index, ask := range byAge {
				was, is := ask.(map[string]any), items[index].(map[string]any)
				owner, _ := was["owner"].(map[string]any)
				for kind, held := range owner {
					stands, _ := is[kind].(map[string]any)
					requireSameMembers(t, "the "+kind+" of ask "+is["id"].(string), held.(map[string]any), stands, []string{"status"})
				}
				delete(was, "ref")
				if reply, replied := was["last_reply"].(map[string]any); replied {
					at, err := time.Parse(time.RFC3339Nano, reply["created_at"].(string))
					if err != nil {
						t.Fatal(err)
					}
					reply["created_at"] = at.UTC().Format(time.RFC3339Nano)
				}
				for member := range was {
					if value, held := is[member]; held && !reflect.DeepEqual(value, was[member]) {
						t.Errorf("%s of ask %s is %s, want %s as the old list answers", member, is["id"], apitest.AbbreviateValue(value), apitest.AbbreviateValue(was[member]))
					}
				}
				one, leftOfOne := w.ReadAt(t, "/api/v2/asks/"+is["id"].(string)+"?include=thread", w.cut)
				if !reflect.DeepEqual(one, items[index]) {
					t.Errorf("ask %s in the list is %s, want %s as its own read answers", is["id"], apitest.AbbreviateValue(is), apitest.AbbreviateValue(one))
				}
				for _, pointer := range leftOfOne {
					if pointer != "/anchor_block" && !slices.Contains(left, "/items/*"+pointer) {
						t.Errorf("the list at the cut leaves out %v, want %s of the ask %s", left, pointer, is["id"])
					}
				}
			}
			w.requirePages(t, target, items, len(want))
		})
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

// TestAListOfAsksNamesTheTimeToReadItsOtherPagesAt: the first page of a list, read at the present,
// gives its time in Dispatch-As-Of. as_of with that time gives the other pages as the list stood
// then, although asks were edited, answered, replied to and opened between the two reads.
func TestAListOfAsksNamesTheTimeToReadItsOtherPagesAt(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVH")
	const limit = 2
	type reading struct {
		items []any
		at    string
	}
	lists := map[string]string{
		"asks by issue": "/api/v2/asks?include=thread&issue=" + w.issue,
		"the open asks": "/api/v2/asks?sort=created_at&include=thread&project=ASVH",
	}
	stood := map[string]reading{}
	for name, target := range lists {
		items := w.ReadNow(t, target).(map[string]any)["items"].([]any)
		first := testserver.ListRead(t, w.Handler, target+"&limit="+strconv.Itoa(limit), apitest.ListReadOptions{})
		page := apitest.DecodeAsOfAnswer(t, target, first).(map[string]any)
		if len(items) <= limit || !reflect.DeepEqual(page["items"], items[:limit]) {
			t.Fatalf("%s: the first page holds %v, want the first %d of %v", name, page["items"], limit, idsOf(items))
		}
		stood[name] = reading{items: items, at: first.Header().Get(contracts.DispatchAsOfHeader)}
	}
	w.edit(t, w.anchored, "Is the intro right now?")
	w.answer(t, w.late, map[string]any{"text": "Yes."})
	for _, change := range []struct {
		path string
		body map[string]any
	}{
		{"/comments", map[string]any{"body": "Written after the first page.", "ask_id": w.replied}},
		{"/asks", map[string]any{"question": "Opened after the first page?"}},
	} {
		apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.issue+change.path, change.body)
	}
	w.Settle(t)
	for name, target := range lists {
		t.Run(name, func(t *testing.T) {
			then := stood[name]
			at, err := asof.ParseCut(then.at)
			if err != nil {
				t.Fatalf("the first page names its time as %q: %v", then.at, err)
			}
			changed := false
			for offset := limit; offset < len(then.items); offset += limit {
				paged := target + "&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
				read, left := w.ReadAt(t, paged, at)
				page := read.(map[string]any)
				want := map[string]any{"items": then.items[offset:min(offset+limit, len(then.items))]}
				now := map[string]any{"items": w.ReadNow(t, paged).(map[string]any)["items"]}
				_, moved := apitest.FirstDifference("", want, now)
				changed = changed || moved
				is := map[string]any{"items": page["items"]}
				apitest.DropAbsent(want, is, left)
				if difference, found := apitest.FirstDifference("", want, is); found {
					t.Errorf("the page from %d at the first page's time: %s", offset, difference)
				}
				if page["total"] != number(len(then.items)) {
					t.Errorf("the page from %d has the total %v, want %d as the first page", offset, page["total"], len(then.items))
				}
			}
			if !changed {
				t.Error("each other page is the same at the present, so the answers at the first page's time prove nothing")
			}
		})
	}
}

func number(value int) json.Number { return json.Number(strconv.Itoa(value)) }

// TestAnAPIV2ListOfAsksRefusesAtACutWhatNoOldRouteAnswers: at a past time the list of asks across
// projects answers the open asks of one scope by their age, and refuses every other form by its
// name, sent with as_of or by a token that carries the cut. The present read answers each.
func TestAnAPIV2ListOfAsksRefusesAtACutWhatNoOldRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ASVF", "Asks listed at a cut", "The spec.\n")
	apitest.AsOfSessionWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Is this one listed?"})
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	reader, token := rig.Callers(t)[1], rig.CutCaller(t, cut)
	const served = "/api/v2/asks?project=ASVF&sort=created_at"
	day := url.QueryEscape(cut.Time().Add(-24 * time.Hour).Format(time.RFC3339))
	for _, form := range []struct{ target, named string }{
		{"/api/v2/asks?project=ASVF&sort=-priority", "sort"},
		{"/api/v2/asks?project=ASVF&sort=priority", "sort"},
		{"/api/v2/asks?project=ASVF&sort=-created_at", "sort"},
		{served + "&state=answered", "state=answered"},
		{served + "&state=resolved", "state=resolved"},
		{served + "&state=all", "state=all"},
		{served + "&waiting_on=none", "waiting_on"},
		{served + "&waiting_on=me", "waiting_on"},
		{served + "&kind=question", "kind"},
		{served + "&from=" + day, "from"},
		{served + "&to=" + day, "to"},
		{served + "&ids=" + uuid.NewString(), "ids"},
		{"/api/v2/asks?sort=created_at&source=artifact:" + issue.PrimaryArtifactID, "source"},
		{"/api/v2/asks?sort=created_at", "project, agent"},
		{"/api/v2/asks?sort=created_at&project=", "project, agent"},
		{served + "&project=ASVG", "project, agent"},
		{"/api/v2/asks?issue=" + issue.Key + "&participant=alice", "participant"},
		{"/api/v2/asks?issue=" + issue.Key + "&sort=-last_activity_at", "sort"},
		{"/api/v2/asks?issue=" + issue.Key + "&sort=priority", "sort"},
		{"/api/v2/asks?artifact=" + issue.PrimaryArtifactID, "artifact"},
		{"/api/v2/asks?artifact=" + issue.PrimaryArtifactID + "&include=issue_open", "artifact"},
		{"/api/v2/asks?artifact=" + issue.PrimaryArtifactID + "&include=mark", "include=mark"},
		{served + "&agent=" + apitest.SessionActor()["id"].(string), "project, agent"},
	} {
		for what, refusal := range refusalsAtCut(t, rig, reader, token, cut, form.target, form.named) {
			if form.named == "sort" && !strings.Contains(refusal, "the order of created_at, the oldest first") {
				t.Errorf("%s is refused with %q, want one that names the order it takes", what, refusal)
			}
		}
	}
	for what, answer := range map[string]apitest.AsOfAnswer{
		"with as_of":       rig.Read(t, reader, testserver.WithAsOf(t, served, cut), false),
		"with a cut token": rig.Read(t, token, served, false),
	} {
		var page askroutes.AskListV2
		if err := json.Unmarshal(answer.Body, &page); err != nil || answer.Status != http.StatusOK || page.Total != 1 || !apitest.NamesInstant(page.AsOf, cut.Time()) {
			t.Errorf("GET %s %s answers %d %s, want the one ask as of %s", served, what, answer.Status, apitest.AbbreviateAnswer(answer.Body), cut)
		}
	}
}

// TestEveryCaseOfTheListOfAsksAnswersAPastTimeAsItsEntrySays: a case whose entry answers a past time gives the asks
// of that time in the states that they had, and any other refuses as_of by its code. The access to an issue or a
// document is read there by a statement before the rows, without a snapshot: the rows of a past time do not change, so
// the answer is the one that a request at the moment of that statement would get.
func TestEveryCaseOfTheListOfAsksAnswersAPastTimeAsItsEntrySays(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVC")
	open := []string{w.answered + " open", w.edited + " open", w.replied + " open", w.anchored + " open"}
	asked := map[string]struct {
		named string
		then  []string
	}{
		"all":      {"project=ASVC", append(slices.Clone(open), w.resolved+" open", w.onProject+" open")},
		"issue":    {"issue=" + w.issue, append(slices.Clone(open), w.closedBefore+" answered", w.resolvedBefore+" resolved", w.resolved+" open")},
		"artifact": {"artifact=" + w.document, []string{w.onProject + " open"}},
	}
	read := func(target string) (int, string, []string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, "alice")
		if answer.Code != http.StatusOK {
			return answer.Code, apitest.GateRefusalOf(answer).Code, nil
		}
		rows := []string{}
		for _, ask := range apitest.DecodeBody[askroutes.AskListV2](t, answer).Items {
			rows = append(rows, ask.ID+" "+ask.State)
		}
		return answer.Code, "", rows
	}
	cases := 0
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		if route.Method+" "+route.Pattern != "GET /api/v2/asks" {
			continue
		}
		for _, entry := range route.Entries {
			cases++
			list, held := asked[entry.Name]
			if !held {
				t.Errorf("no request is stated for the case %s of GET /asks", entry.Name)
				continue
			}
			target := "/api/v2/asks?" + list.named
			status, refusal, then := read(testserver.WithAsOf(t, target, w.cut))
			if entry.Route.Read.AsOf != core.AsOfAnswersForTest {
				if status != http.StatusBadRequest || refusal != contracts.DispatchAsOfNotServed {
					t.Errorf("the case %s holds no past and answers %d %s at the cut, want 400 %s", entry.Name, status, refusal, contracts.DispatchAsOfNotServed)
				}
				continue
			}
			if status != http.StatusOK || !slices.Equal(then, list.then) {
				t.Errorf("the case %s answers %d %s %v at the cut, want 200 %v", entry.Name, status, refusal, then, list.then)
			}
			if _, _, now := read(target); slices.Equal(now, then) {
				t.Errorf("the case %s answers the same at the present, so its answer at the cut proves nothing", entry.Name)
			}
		}
	}
	if cases != len(asked) {
		t.Errorf("GET /asks has %d cases, want %d", cases, len(asked))
	}
}

// TestTheListOfAsksRefusesAnAsOfThatIsNoPastTime: each case of the list refuses a time that it cannot read, one sent
// twice and one that is still to come.
func TestTheListOfAsksRefusesAnAsOfThatIsNoPastTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ASVT", "Asks at no past time", "The spec.\n")
	document := testserver.CreateProjectDocument(t, handler, "ASVT", "notes.md", "# Notes").ID
	now := testserver.DatabaseNow(t, database.Pool).UTC()
	past, later := now.Add(-time.Minute).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)
	for _, list := range []string{"project=ASVT", "issue=" + issue.Key, "artifact=" + document} {
		for _, asOf := range []string{"as_of=yesterday", "as_of=" + past + "&as_of=" + past, "as_of=" + later, "as_of=%zz", "as_of=" + past + ";x"} {
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks?"+list+"&"+asOf, nil, "alice")
			if code := apitest.GateRefusalOf(answer).Code; answer.Code != http.StatusBadRequest || code != contracts.DispatchInvalidAsOf {
				t.Errorf("GET /asks?%s&%s answers %d %s, want 400 %s", list, asOf, answer.Code, answer.Body, contracts.DispatchInvalidAsOf)
			}
		}
	}
}

// TestTheAsksOfOneDocumentAreListedAtThePresentOnly: at a past time the list refuses the document of an
// issue, and says how to find its asks in the list of the issue. That way finds, of each document, the asks
// that the old list of that document's asks holds at that time.
func TestTheAsksOfOneDocumentAreListedAtThePresentOnly(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "ASVD", "Asks of two documents", "The spec.\n")
	old, list := "/api/v1/issues/"+issue.Key, "/api/v2/asks?issue="+issue.Key
	source := apitest.UploadDocument(t, rig.Handler, old, "source.md", "Context\n\n"+apitest.WaveAsk).Artifact
	block := apitest.IndexedDecisionBlocks(t, rig.Handler, issue.Key, source.ID, map[string]string{"wave": "How many regions take the first wave?"})["wave"]
	copied := apitest.UploadDocument(t, rig.Handler, old, "copy.md", testserver.DocumentMarkdown(t, rig.Handler, source.ID)).Artifact
	apitest.AwaitTextShows(t, rig.Handler, copied.ID, "its open source", apitest.Contains(`copied_from="`+block+`"`), nil)
	open := func(body map[string]any) string {
		t.Helper()
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, rig.Handler, http.MethodPost, old+"/asks", body)).ID
	}
	onSource := open(map[string]any{"question": "An ask of the source?", "anchor": map[string]any{"artifact": source.Slug, "quote": "Context"}})
	onCopy := open(map[string]any{"question": "An ask of the copy?", "anchor": map[string]any{"artifact": copied.Slug, "quote": "Context"}})
	open(map[string]any{"question": "On no document?"})
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	reader, token := rig.Callers(t)[1], rig.CutCaller(t, cut)

	for _, form := range []string{"?artifact=" + source.ID, "?include=issue_open&artifact=" + source.ID} {
		for what, refusal := range refusalsAtCut(t, rig, reader, token, cut, "/api/v2/asks"+form, "artifact") {
			for _, way := range []string{"GET " + list + "&as_of=", "block_artifact.id", "anchor.artifact_id"} {
				if !strings.Contains(refusal, way) {
					t.Errorf("%s is refused with %q, want one that names %s", what, refusal, way)
				}
			}
		}
	}

	var page struct{ Items []model.Ask }
	if answer := rig.Read(t, reader, testserver.WithAsOf(t, list, cut), false); json.Unmarshal(answer.Body, &page) != nil || len(page.Items) != 4 {
		t.Fatalf("GET %s at the cut answers %d %s, want four asks", list, answer.Status, apitest.AbbreviateAnswer(answer.Body))
	}
	named := map[string][]string{}
	for _, ask := range page.Items {
		switch {
		case ask.BlockArtifact != nil:
			named[ask.BlockArtifact.ID] = append(named[ask.BlockArtifact.ID], ask.ID)
		case ask.Anchor != nil:
			named[ask.Anchor.ArtifactID] = append(named[ask.Anchor.ArtifactID], ask.ID)
		}
	}
	for document, want := range map[string][]string{source.ID: {block, onSource}, copied.ID: {onCopy}} {
		if !slices.Equal(named[document], want) {
			t.Errorf("at the cut the asks that name document %s are %v, want %v", document, named[document], want)
		}
		var was []model.Ask
		target := testserver.WithAsOf(t, old+"/asks?state=all&document="+document, cut)
		if answer := rig.Read(t, reader, target, false); json.Unmarshal(answer.Body, &was) != nil || answer.Status != http.StatusOK {
			t.Fatalf("GET %s answers %d %s, want 200", target, answer.Status, apitest.AbbreviateAnswer(answer.Body))
		}
		ids := make([]string, len(was))
		for index, ask := range was {
			ids[index] = ask.ID
		}
		if !slices.Equal(ids, want) {
			t.Errorf("GET %s holds the asks %v, want %v", target, ids, want)
		}
	}
}

// TestAnAskOrAnIssueMadeAfterTheCutIsMissingOnV2: an ask opened after the cut and the asks of an
// issue made after it are the refusals of an ask and an issue that are not there.
func TestAnAskOrAnIssueMadeAfterTheCutIsMissingOnV2(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVM")
	late := apitest.AsOfIssue(t, w.Handler, map[string]any{"project": "ASVM", "title": "Made after the cut"}).Key
	for target, want := range map[string]struct {
		status int
		code   string
	}{
		"/api/v2/asks/" + w.late:                   {http.StatusNotFound, "ASK_NOT_FOUND"},
		"/api/v2/asks/" + w.late + "?include=mark": {http.StatusNotFound, "ASK_NOT_FOUND"},
		"/api/v2/asks?issue=" + late:               {http.StatusNotFound, "ISSUE_NOT_FOUND"},
	} {
		if now := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, "alice"); now.Code != http.StatusOK {
			t.Errorf("GET %s now answers %d %s, want 200", target, now.Code, now.Body.String())
		}
		answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, testserver.WithAsOf(t, target, w.cut), nil, "alice")
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
		if answer.Code != want.status || refusal.Code != want.code {
			t.Errorf("GET %s at the cut answers %d %s, want %d %s", target, answer.Code, answer.Body.String(), want.status, want.code)
		}
	}
}

// TestAPrivateProjectsAsksStayHiddenAtACutOnV2: a person whom a private project does not list sees
// none of its asks at a past time when they could read them, and no count of a list holds one. One ask
// that they name, by its id or by the start of it, reads as one that is not there. The present read
// hides them too.
func TestAPrivateProjectsAsksStayHiddenAtACutOnV2(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVP")
	absent := uuid.NewString()
	named := map[string]string{w.edited: absent, w.edited[:8]: absent[:8]}
	atTheCut := func(id string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, w.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v2/asks/"+id, w.cut), nil, "bob")
	}
	for id := range named {
		if before := atTheCut(id); before.Code != http.StatusOK {
			t.Fatalf("the ask %s at the cut before the project was private: %d %s, want 200", id, before.Code, before.Body)
		}
	}
	apitest.SeedExec(t, api.ServerDepsForTest(w.Served).Store, "the project is made private",
		`update projects set owner = 'alice', visibility = 'private' where key = 'ASVP'`)
	for id, missing := range named {
		hidden, none := atTheCut(id), atTheCut(missing)
		if want := strings.ReplaceAll(none.Body.String(), missing, id); hidden.Code != none.Code || hidden.Body.String() != want {
			t.Errorf("the ask %s at the cut, which bob no longer sees: %d %s, want the answer of an ask that is not there, %d %s",
				id, hidden.Code, hidden.Body, none.Code, want)
		}
	}
	for target, hidden := range map[string]int{
		"/api/v2/asks/" + w.edited:                                                    http.StatusNotFound,
		"/api/v2/asks?issue=" + w.issue:                                               http.StatusNotFound,
		"/api/v2/asks?artifact=" + w.document:                                         http.StatusNotFound,
		"/api/v2/asks?sort=created_at&project=ASVP":                                   http.StatusOK,
		"/api/v2/asks?sort=created_at&agent=" + apitest.SessionActor()["id"].(string): http.StatusOK,
	} {
		for login, sees := range map[string]bool{"alice": true, "bob": false} {
			want := http.StatusOK
			if !sees {
				want = hidden
			}
			for when, read := range map[string]string{"at the cut": testserver.WithAsOf(t, target, w.cut), "at the present": target} {
				answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, read, nil, login)
				if shows := strings.Contains(answer.Body.String(), w.edited) || strings.Contains(answer.Body.String(), w.onProject); answer.Code != want || shows != sees && !(login == "bob" && want == http.StatusNotFound) {
					t.Errorf("GET %s %s as %s answers %d %s, want %d and the ask shown: %t", target, when, login, answer.Code, answer.Body.String(), want, sees)
				}
				if sees || answer.Code != http.StatusOK {
					continue
				}
				page := apitest.DecodeBody[askroutes.AskListV2](t, answer)
				if len(page.Items) != 0 || page.Total != 0 || page.WaitingOnHuman != 0 || page.WaitingOnAgent != 0 {
					t.Errorf("GET %s %s as %s holds %d asks, total %d, waiting_on_human %d, waiting_on_agent %d, want none and 0 of each",
						target, when, login, len(page.Items), page.Total, page.WaitingOnHuman, page.WaitingOnAgent)
				}
			}
		}
	}
}

type inheritedAsks struct {
	*testserver.AsOfThreadWorld
	cut                                               asof.Cut
	project, high, low, raised, spec, moved, document string
	ofRaised, inSpec, ofMoved, onProject              string
}

func newInheritedAsks(t *testing.T, project, parents string) *inheritedAsks {
	t.Helper()
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	w := &inheritedAsks{AsOfThreadWorld: world, project: project}
	apitest.DispatchRequest(t, w.Handler, http.MethodGet, "/api/v1/projects", nil, "bob")
	if parents != project {
		apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": parents, "name": "Of the parents"}, "alice")
	}
	issue := func(body map[string]any) string {
		t.Helper()
		return apitest.AsOfIssue(t, w.Handler, body).Key
	}
	ask := func(owner string) string {
		t.Helper()
		body := map[string]any{"question": "Which way?"}
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, owner+"/asks", body)).ID
	}
	w.high = issue(map[string]any{"project": parents, "title": "The parent with P1", "priority": 1})
	w.low = issue(map[string]any{"project": parents, "title": "The parent with P2", "priority": 2})
	between := issue(map[string]any{"project": project, "title": "Between the two", "parent": w.high})
	raised := apitest.AsOfIssue(t, w.Handler, map[string]any{"project": project, "title": "Two below the parent", "parent": between, "spec": "Intro.\n"})
	w.raised, w.spec = raised.Key, raised.PrimaryArtifactID
	w.moved = issue(map[string]any{"project": project, "title": "Below another parent later", "parent": w.high})
	w.document = apitest.AsOfUpload(t, w.Handler, "/api/v1/projects/"+project, "plan.md", "# Plan\n").ID
	w.ofRaised, w.ofMoved, w.onProject = ask("/api/v1/issues/"+w.raised), ask("/api/v1/issues/"+w.moved), ask("/api/v1/artifacts/"+w.document)
	w.inSpec = apitest.WriteBlockAsk(t, w.Handler, w.raised, w.spec, "side", ":::ask{#side}\nWhich side?\n\n- Left\n- Right\n:::\n", "Which side?")

	w.cut = takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(w.Served).Store, w.cut.Time().Add(time.Millisecond))
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.high, map[string]any{"priority": 3}, "alice")
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v1/issues/"+w.moved, map[string]any{"parent": w.low}, "alice")
	w.Settle(t)
	return w
}

type inheritedPriority struct {
	priority int
	from     string
}

func (w *inheritedAsks) then() map[string]inheritedPriority {
	return map[string]inheritedPriority{w.ofRaised: {1, w.high}, w.inSpec: {1, w.high}, w.ofMoved: {1, w.high}}
}

func (w *inheritedAsks) now() map[string]inheritedPriority {
	return map[string]inheritedPriority{w.ofRaised: {3, w.high}, w.inSpec: {3, w.high}, w.ofMoved: {2, w.low}}
}

func (w *inheritedAsks) reads(atACut bool) map[string][]string {
	every, session := []string{w.ofRaised, w.inSpec, w.ofMoved, w.onProject}, apitest.SessionActor()["id"].(string)
	reads := map[string][]string{
		"/api/v2/asks/" + w.ofRaised + "?include=thread,mark":                              {w.ofRaised},
		"/api/v2/asks/" + w.ofMoved:                                                        {w.ofMoved},
		"/api/v2/asks?state=open&sort=created_at&include=thread,mark&project=" + w.project: every,
		"/api/v2/asks?include=thread,mark&issue=" + w.raised:                               {w.ofRaised, w.inSpec},
		"/api/v2/asks?issue=" + w.moved:                                                    {w.ofMoved},
		"/api/v2/asks?artifact=" + w.document:                                              {w.onProject},
		"/api/v2/asks?include=issue_open&artifact=" + w.document:                           {w.onProject},
		"/api/v2/asks?state=open&sort=created_at&agent=" + session:                         every,
		"/api/v2/issues/" + w.raised + "?include=open_asks":                                {w.ofRaised, w.inSpec},
	}
	if !atACut {
		reads["/api/v2/asks?project="+w.project] = every
		reads["/api/v2/asks?artifact="+w.spec] = []string{w.inSpec}
		reads["/api/v2/asks?issue="+w.raised+"&sort=-last_activity_at"] = []string{w.ofRaised, w.inSpec}
		reads["/api/v2/issues/"+w.raised+"/asks?include=thread,mark"] = []string{w.ofRaised, w.inSpec}
		reads["/api/v2/issues/"+w.moved+"/asks"] = []string{w.ofMoved}
		reads["/api/v2/artifacts/"+w.document+"/asks"] = []string{w.onProject}
		reads["/api/v2/issues/"+w.raised+"/decisions?include=open_questions"] = []string{w.inSpec}
		reads["/api/v2/issues/"+w.raised+"/ask-threads?include=thread"] = []string{w.ofRaised, w.inSpec}
		reads["/api/v2/issues/"+w.moved+"/ask-threads"] = []string{w.ofMoved}
	}
	return reads
}

func rowsByID(t *testing.T, answer any) map[string]map[string]any {
	t.Helper()
	read := answer.(map[string]any)
	rows := []any{read}
	for _, member := range []string{"items", "asks", "open_asks", "open_questions"} {
		if listed, held := read[member].([]any); held {
			rows = listed
		}
	}
	byID := map[string]map[string]any{}
	for _, row := range rows {
		held := row.(map[string]any)
		byID[held["id"].(string)] = held
	}
	return byID
}

func requireInherited(t *testing.T, what string, answer any, ids []string, want map[string]inheritedPriority, shown bool) {
	t.Helper()
	rows := rowsByID(t, answer)
	if len(rows) != len(ids) {
		t.Errorf("%s holds %d asks, want %d", what, len(rows), len(ids))
	}
	for _, id := range ids {
		var priority, from any
		if inherited, inherits := want[id]; inherits {
			priority = number(inherited.priority)
			if shown {
				from = inherited.from
			}
		}
		row := rows[id]
		for member, value := range map[string]any{"priority": nil, "resolved_priority": priority, "priority_from": from} {
			if given, held := row[member]; !held || given != value {
				t.Errorf("%s: %s of ask %s is %v (given: %t), want %v", what, member, id, given, held, value)
			}
		}
	}
}

func holdsAskRow(answer reflect.Type, seen map[reflect.Type]bool) bool {
	if answer == nil || seen[answer] {
		return false
	}
	seen[answer] = true
	switch answer.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return holdsAskRow(answer.Elem(), seen)
	case reflect.Struct:
		if answer == reflect.TypeFor[displaymodel.AskV2]() {
			return true
		}
		for index := range answer.NumField() {
			if holdsAskRow(answer.Field(index).Type, seen) {
				return true
			}
		}
	}
	return false
}

func (w *inheritedAsks) requireEveryRead(t *testing.T, reads map[string][]string) {
	t.Helper()
	routes, unread := http.NewServeMux(), map[string]bool{}
	for _, route := range api.ServerRoutesForTest(w.Served) {
		if holdsAskRow(reflect.TypeOf(route.ShapeForAPI().Response), map[reflect.Type]bool{}) {
			pattern := route.Method + " " + route.Pattern
			routes.Handle(pattern, http.NotFoundHandler())
			unread[pattern] = true
		}
	}
	if len(unread) == 0 {
		t.Fatal("no route answers an ask row, so the test reads nothing")
	}
	for target := range reads {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, pattern := routes.Handler(request)
		delete(unread, pattern)
	}
	if len(unread) > 0 {
		t.Errorf("no read here holds the ask rows of %v to the priority of their issues", slices.Sorted(maps.Keys(unread)))
	}
}

// TestAnAskOnV2HasThePriorityThatItsIssueInherits: each route that answers an ask row gives the
// priority that the ask's issue takes from the issues above it, and which of them holds it. At a
// past time both are those of that time, when the parent had another priority and the issue another
// parent, as the old list of open asks gives them there. A new route with the row fails here until
// it is read.
func TestAnAskOnV2HasThePriorityThatItsIssueInherits(t *testing.T) {
	t.Parallel()
	w := newInheritedAsks(t, "ASVH", "ASVH")
	w.requireEveryRead(t, w.reads(false))
	for target, ids := range w.reads(true) {
		read, _ := w.ReadAt(t, target, w.cut)
		requireInherited(t, "GET "+target+" at the cut", read, ids, w.then(), true)
	}
	for target, ids := range w.reads(false) {
		requireInherited(t, "GET "+target+" at the present", w.ReadNow(t, target), ids, w.now(), true)
	}
	const old = "/api/v1/asks/open?project=ASVH"
	read, _ := w.ReadAt(t, old, w.cut)
	was, is := rowsByID(t, read), rowsByID(t, w.ReadNow(t, old))
	for id := range w.then() {
		for when, row := range map[string]struct {
			held map[string]any
			want inheritedPriority
		}{"at the cut": {was[id], w.then()[id]}, "at the present": {is[id], w.now()[id]}} {
			if row.held["resolved_priority"] != number(row.want.priority) || row.held["priority_from"] != row.want.from {
				t.Errorf("GET %s %s: ask %s has resolved_priority %v and priority_from %v, want %d and %s",
					old, when, id, row.held["resolved_priority"], row.held["priority_from"], row.want.priority, row.want.from)
			}
		}
	}
}

// TestAnAskOnV2NamesNoPrivateIssueAboveItsOwn: a person whom the private project of the parents does
// not list reads the priority that an ask inherits from there, and the key of no issue of that
// project, at a past time when they could read it and at the present.
func TestAnAskOnV2NamesNoPrivateIssueAboveItsOwn(t *testing.T) {
	t.Parallel()
	w := newInheritedAsks(t, "ASVU", "ASVHIDDEN")
	apitest.SeedExec(t, api.ServerDepsForTest(w.Served).Store, "the parents' project is made private",
		`update projects set owner = 'alice', visibility = 'private' where key = 'ASVHIDDEN'`)
	for when, atACut := range map[string]bool{"at the cut": true, "at the present": false} {
		want := w.now()
		if atACut {
			want = w.then()
		}
		for target, ids := range w.reads(atACut) {
			read := target
			if atACut {
				read = testserver.WithAsOf(t, target, w.cut)
			}
			for login, sees := range map[string]bool{"alice": true, "bob": false} {
				what := "GET " + target + " " + when + " as " + login
				answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, read, nil, login)
				if answer.Code != http.StatusOK {
					t.Errorf("%s answers %d %s, want 200", what, answer.Code, answer.Body)
					continue
				}
				if !sees && strings.Contains(answer.Body.String(), "ASVHIDDEN") {
					t.Errorf("%s names the private project: %s", what, answer.Body)
				}
				requireInherited(t, what, apitest.DecodeAsOfAnswer(t, target, answer), ids, want, sees)
			}
		}
	}
}
