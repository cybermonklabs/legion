//go:build testhooks

package requests_test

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
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// TestTheOpenAsksAtACutOnV2AreWhatV1Answers: the open asks of a project and those of a session at a
// past time are the ones of the old route, whose members they give at that time. The counts, the
// pages and as_of are of that time too.
func TestTheOpenAsksAtACutOnV2AreWhatV1Answers(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVL")
	want := []string{w.answered, w.edited, w.replied, w.anchored, w.resolved, w.onProject}
	for name, scope := range map[string]string{"a project's": "project=ASVL", "a session's": "author_session=" + apitest.SessionActor()["id"].(string)} {
		t.Run(name, func(t *testing.T) {
			target := "/api/v2/asks?state=open&sort=created_at&include=thread&" + scope
			read, left := w.ReadAt(t, target, w.cut)
			list := read.(map[string]any)
			items, _ := list["items"].([]any)
			if ids := idsOf(items); !slices.Equal(ids, want) {
				t.Fatalf("the open asks at the cut are %v, want %v", ids, want)
			}
			if at, _ := list["as_of"].(string); !apitest.NamesInstant(at, w.cut.Time()) {
				t.Errorf("as_of at the cut is %q, want %s", at, w.cut)
			}
			counts := map[string]any{"total": number(6), "count": number(6), "waiting_on_human": number(5), "waiting_on_agent": number(1)}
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

// TestAQuestionHandedToAPersonAfterTheCutWaitsOnTheAgentAtIt: a question that a person asked under a
// node of its issue's conversation tree, and of nobody, waits on the agent until somebody hands it to
// a person. At a past time before that it still does, in both versions of the API, and the counts of
// the list go by it. A hand-on changes the turn of no other question. Each goes to the issue's
// assignee, since such a hand-on leaves asked_of empty, as the opening did.
func TestAQuestionHandedToAPersonAfterTheCutWaitsOnTheAgentAtIt(t *testing.T) {
	t.Parallel()
	w, takeCut := testserver.NewAsOfThreadWorld(t, "ASVTURN")
	apitest.DispatchRequest(t, w.Handler, http.MethodGet, "/api/v1/projects", nil, "bob")
	ask := func(body map[string]any) string {
		t.Helper()
		body["question"] = "Which way?"
		return apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v2/issues/"+w.Issue+"/asks", body, "alice")).ID
	}
	handOn := func(id string) {
		t.Helper()
		apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v2/asks/"+id, map[string]any{"asked_of": "bob"}, "alice")
	}
	apitest.AsOfWrite(t, w.Handler, http.MethodPatch, "/api/v2/issues/"+w.Issue, map[string]any{"assignee": "bob"}, "alice")
	under := "dispatch://" + w.Issue
	handed, handedBefore, kept := ask(map[string]any{"under": under}), ask(map[string]any{"under": under}), ask(map[string]any{"under": under})
	ofAPerson, underNothing := ask(map[string]any{"under": under, "asked_of": "alice"}), ask(map[string]any{})
	ofAnAgent := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.Issue+"/asks",
		map[string]any{"question": "Which way?", "under": under})).ID
	handOn(handedBefore)

	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(w.Served).Store, cut.Time().Add(time.Millisecond))
	for _, id := range []string{handed, ofAPerson, underNothing, ofAnAgent} {
		handOn(id)
	}
	w.Settle(t)

	then := map[string]string{handed: "agent", handedBefore: "human", kept: "agent", ofAPerson: "human", underNothing: "human", ofAnAgent: "human"}
	now := maps.Clone(then)
	now[handed] = "human"
	for _, target := range []string{"/api/v2/asks?state=open&sort=created_at&project=ASVTURN", "/api/v1/asks/open?project=ASVTURN"} {
		was, _ := w.ReadAt(t, target, cut)
		for when, read := range map[string]struct {
			answer any
			want   map[string]string
			agents int
		}{"at the cut": {was, then, 2}, "at the present": {w.ReadNow(t, target), now, 1}} {
			rows := rowsByID(t, read.answer)
			for id, turn := range read.want {
				if rows[id]["waiting_on"] != turn {
					t.Errorf("GET %s %s: ask %s waits on %v, want %s", target, when, id, rows[id]["waiting_on"], turn)
				}
			}
			counts := read.answer.(map[string]any)
			if counts["waiting_on_agent"] != number(read.agents) || counts["waiting_on_human"] != number(len(then)-read.agents) {
				t.Errorf("GET %s %s: %v wait on the agent and %v on a person, want %d and %d",
					target, when, counts["waiting_on_agent"], counts["waiting_on_human"], read.agents, len(then)-read.agents)
			}
		}
	}
	for id, turn := range then {
		if one, _ := w.ReadAt(t, "/api/v2/asks/"+id, cut); one.(map[string]any)["waiting_on"] != turn {
			t.Errorf("GET /api/v2/asks/%s at the cut waits on %v, want %s", id, one.(map[string]any)["waiting_on"], turn)
		}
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
		{"/api/v2/asks?project=ASVF", "sort"},
		{"/api/v2/asks?project=ASVF&sort=priority", "sort"},
		{"/api/v2/asks?project=ASVF&sort=-created_at", "sort"},
		{served + "&state=answered", "state=answered"},
		{served + "&state=resolved", "state=resolved"},
		{served + "&state=all", "state=all"},
		{served + "&waiting_on=none", "waiting_on"},
		{served + "&waiting_on=me", "waiting_on"},
		{served + "&from=" + day, "from"},
		{served + "&to=" + day, "to"},
		{"/api/v2/asks?sort=created_at&source=artifact:" + issue.PrimaryArtifactID, "source"},
		{"/api/v2/asks?sort=created_at", "project, author_session"},
		{"/api/v2/asks?sort=created_at&project=", "project, author_session"},
		{served + "&project=ASVG", "project, author_session"},
		{served + "&author_session=" + apitest.SessionActor()["id"].(string), "project, author_session"},
	} {
		for what, refusal := range refusalsAtCut(t, rig, reader, token, cut, form.target, form.named) {
			if form.named == "sort" && !strings.HasSuffix(refusal, "send sort=created_at") {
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

// TestAnAskMadeAfterTheCutIsMissingOnV2: an ask opened after the cut is the refusal of an ask that is
// not there.
func TestAnAskMadeAfterTheCutIsMissingOnV2(t *testing.T) {
	t.Parallel()
	w := newPastAsks(t, "ASVM")
	for target, want := range map[string]struct {
		status int
		code   string
	}{
		"/api/v2/asks/" + w.late:                     {http.StatusNotFound, "ASK_NOT_FOUND"},
		"/api/v2/asks/" + w.late + "?include=mark":   {http.StatusNotFound, "ASK_NOT_FOUND"},
		"/api/v2/issues/" + w.issue + "/ask-threads": {http.StatusBadRequest, "QUERY_KEY_UNKNOWN"},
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
		"/api/v2/asks/" + w.edited:                  http.StatusNotFound,
		"/api/v2/asks?sort=created_at&project=ASVP": http.StatusOK,
		"/api/v2/asks?sort=created_at&author_session=" + apitest.SessionActor()["id"].(string): http.StatusOK,
	} {
		for login, sees := range map[string]bool{"alice": true, "bob": false} {
			want := http.StatusOK
			if !sees {
				want = hidden
			}
			for when, read := range map[string]string{"at the cut": testserver.WithAsOf(t, target, w.cut), "at the present": target} {
				answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, read, nil, login)
				if shows := strings.Contains(answer.Body.String(), w.edited); answer.Code != want || shows != sees && !(login == "bob" && want == http.StatusNotFound) {
					t.Errorf("GET %s %s as %s answers %d %s, want %d and the ask shown: %t", target, when, login, answer.Code, answer.Body.String(), want, sees)
				}
				if sees || answer.Code != http.StatusOK {
					continue
				}
				page := apitest.DecodeBody[askroutes.AskListV2](t, answer)
				if len(page.Items) != 0 || page.Total != 0 || page.Count != 0 || page.WaitingOnHuman != 0 || page.WaitingOnAgent != 0 {
					t.Errorf("GET %s %s as %s holds %d asks, total %d, count %d, waiting_on_human %d, waiting_on_agent %d, want none and 0 of each",
						target, when, login, len(page.Items), page.Total, page.Count, page.WaitingOnHuman, page.WaitingOnAgent)
				}
			}
		}
	}
}

// TestALimitedMemberReadsAnAgentsAskAtACutAsNow: an ask on a file of an agent's conversation stands in
// no project. A limited member reads it where the agent's row names them, and not where the row names
// nobody, at a past time as now, in /api/v2 as in /api/v1. The lists of asks serve no limited member.
func TestALimitedMemberReadsAnAgentsAskAtACutAsNow(t *testing.T) {
	t.Parallel()
	const member = "carol@example.com"
	w, takeCut := testserver.NewAsOfThreadWorld(t, "ASVM")
	deps := *api.ServerDepsForTest(w.Served)
	testserver.SeedMember(t, deps.Store, deps, member, "restricted", "ASVM")
	agents := []struct {
		name, session, person string
		reads                 bool
	}{
		{"whose row names the member", "ses_a1a1a1a1a1a1", member, true},
		{"whose row names nobody", "ses_b2b2b2b2b2b2", "", false},
	}
	asks := map[string]string{}
	for _, agent := range agents {
		use := store.SessionUse{Session: agent.session, Person: agent.person, Projects: []string{"ASVM"}}
		if _, err := store.RecordSessionUse(t.Context(), deps.Store.Pool, use); err != nil {
			t.Fatalf("record the use of an agent %s: %v", agent.name, err)
		}
		apitest.SeedExec(t, deps.Store, "tie the agent to the member",
			`insert into session_owners (session_id, login) values ($1, $2)`, agent.session, member)
		var ask string
		if err := deps.Store.Pool.QueryRow(t.Context(), `
			with file as (
				insert into artifacts (session_id, slug, name, kind, created_by)
				values ($1, 'walk-' || $1::text, 'walk.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
				returning id),
			ask as (
				insert into asks (artifact_id, author, question)
				select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which way?' from file
				returning *)
			insert into events (artifact_id, seq, type, actor, payload, notify)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(ask), false from ask
			returning payload->>'id'`, agent.session).Scan(&ask); err != nil {
			t.Fatalf("store the ask of an agent %s: %v", agent.name, err)
		}
		asks[agent.session] = ask
	}

	cut := takeCut()
	absent := uuid.NewString()
	for _, agent := range agents {
		ask := asks[agent.session]
		for _, past := range []bool{false, true} {
			read := func(target string) *httptest.ResponseRecorder {
				t.Helper()
				if past {
					target = testserver.WithAsOf(t, target, cut)
				}
				answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, member)
				if at := answer.Header().Get(contracts.DispatchAsOfHeader); past && answer.Code == http.StatusOK && at != cut.String() {
					t.Errorf("GET %s answers as of %q, want %s", target, at, cut)
				}
				return answer
			}
			for _, one := range []string{"/api/v1/asks/", "/api/v2/asks/"} {
				alone, none := read(one+ask), read(one+absent)
				if agent.reads && (alone.Code != http.StatusOK || !strings.Contains(alone.Body.String(), ask)) {
					t.Errorf("GET %s of an agent %s, at the cut %t: %d %s, want the ask", one, agent.name, past, alone.Code, alone.Body)
				}
				if want := strings.ReplaceAll(none.Body.String(), absent, ask); !agent.reads && (alone.Code != http.StatusNotFound || alone.Body.String() != want) {
					t.Errorf("GET %s of an agent %s, at the cut %t: %d %s, want the answer of an ask that is not there, %d %s",
						one, agent.name, past, alone.Code, alone.Body, none.Code, want)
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
		"/api/v2/asks?state=open&sort=created_at&author_session=" + session:                every,
		"/api/v2/issues/" + w.raised + "?include=open_asks":                                {w.ofRaised, w.inSpec},
	}
	if !atACut {
		reads["/api/v2/asks?project="+w.project] = every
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
			routes.HandleFunc(pattern, route.Handler)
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
