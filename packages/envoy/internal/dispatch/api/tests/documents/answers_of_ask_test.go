//go:build testhooks

package documents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func answersTo(t *testing.T, handler http.Handler, askID string) []listedObject {
	t.Helper()
	page := readListedPage(t, handler, "/api/v2/answers?ask="+askID, "alice")
	if page.Total != len(page.Items) || page.Next != nil {
		t.Fatalf("the list of ask %s holds %d of %d with the next %v, want all and no next", askID, len(page.Items), page.Total, page.Next)
	}
	return page.Items
}

// requireFields compares members of an object with the JSON that they have to be.
func requireFields(t *testing.T, what string, object listedObject, want map[string]string) {
	t.Helper()
	for field, value := range want {
		if got := string(object[field]); got != value {
			t.Errorf("%s has the %s %s, want %s", what, field, got, value)
		}
	}
}

func currentOf(t *testing.T, answer listedObject) bool {
	t.Helper()
	var ask struct {
		Current bool `json:"current"`
	}
	if err := json.Unmarshal(answer["ask"], &ask); err != nil {
		t.Fatalf("ask is %s: %v", answer["ask"], err)
	}
	return ask.Current
}

type decidedEvent struct {
	id string
	at time.Time
}

// eventsOf are the events of a type of an ask, the newest first.
func eventsOf(t *testing.T, database *store.Store, askID, kind string) []decidedEvent {
	t.Helper()
	found, err := database.Pool.Query(t.Context(), `select id::text, created_at from events where type = $2 and payload->>'id' = $1 order by id desc`, askID, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer found.Close()
	var events []decidedEvent
	for found.Next() {
		var event decidedEvent
		if err := found.Scan(&event.id, &event.at); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	if err := found.Err(); err != nil {
		t.Fatal(err)
	}
	return events
}

// answeredTwice opens a question that alice answers with Ship, and then bob with Hold.
func answeredTwice(t *testing.T, handler http.Handler, issueKey string) string {
	t.Helper()
	question := apitest.CreateChangeableAsk(t, handler, issueKey).ID
	first := apitest.AnswerAskForChange(t, handler, question, "alice", "Ship", nil)
	at := first.Answer.At.Format(time.RFC3339Nano)
	apitest.AnswerAskForChange(t, handler, question, "bob", "Hold", &at)
	return question
}

func TestTheAnswersToAnAskAreEachOfThoseThatItWasGiven(t *testing.T) {
	t.Parallel()
	t.Run("an answer that another person replaced", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := answersServer(t)
		question := answeredTwice(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "Answered twice", "A spec").Key)
		answers, events := answersTo(t, handler, question), eventsOf(t, database, question, "ask.answered")
		if len(answers) != 2 || len(events) != 2 {
			t.Fatalf("the list holds %d answers of %d events, want two of two", len(answers), len(events))
		}
		for index, want := range []struct{ login, selected string }{{"bob", "Hold"}, {"alice", "Ship"}} {
			answer := answers[index]
			requireFields(t, fmt.Sprintf("answer %d", index), answer, map[string]string{
				"id": `"` + events[index].id + `"`, "type": `"answer"`, "kind": `"person"`, "outcome": `"answered"`, "by_person": "true", "carried": "false",
				"actor": `{"kind":"user","id":"` + want.login + `"}`, "selected": `["` + want.selected + `"]`, "text": "null",
				"ask_id": `"` + question + `"`, "artifacts": "[]",
			})
			if at := timeOf(t, answer); !at.Equal(events[index].at) {
				t.Errorf("answer %d is of %s, want the time of its event, %s", index, at, events[index].at)
			}
			if current := currentOf(t, answer); current != (index == 0) {
				t.Errorf("answer %d is current %t, want it of the newest alone", index, current)
			}
		}
	})
	t.Run("a decline", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := answersServer(t)
		question := apitest.CreateChangeableAsk(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "Declined", "A spec").Key).ID
		if none := answersTo(t, handler, question); none == nil || len(none) != 0 {
			t.Errorf("an open question has the answers %s, want an empty list", encoded(t, none))
		}
		declined := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+question+"/state",
			map[string]any{"state": "declined", "reason": "Not mine to say."}, "alice")
		if declined.Code != http.StatusOK {
			t.Fatalf("decline: %d %s", declined.Code, declined.Body)
		}
		answers, events := answersTo(t, handler, question), eventsOf(t, database, question, "ask.resolved")
		if len(answers) != 1 || len(events) != 1 {
			t.Fatalf("the list holds %d acts of %d events, want one of one", len(answers), len(events))
		}
		requireFields(t, "the decline", answers[0], map[string]string{
			"id": `"` + events[0].id + `"`, "type": `"decline"`, "kind": `"person"`, "outcome": `"declined"`, "by_person": "true", "carried": "false",
			"actor": `{"kind":"user","id":"alice"}`, "selected": "[]", "text": `"Not mine to say."`, "ask_id": `"` + question + `"`, "artifacts": "[]",
		})
		if at, want := timeOf(t, answers[0]), apitest.StoredAskResolution(t, database, question).At.Round(time.Microsecond); !at.Equal(want) {
			t.Errorf("the decline is of %s, want the time that its question keeps, %s", at, want)
		}
		if !currentOf(t, answers[0]) {
			t.Error("the decline that the question holds is not current")
		}
	})
	for name, request := range map[string]func(*testing.T) twoArtifactRequest{
		"an approval of two artifacts":                        approvedInOneAct,
		"an approval after one was carried under the request": carriedWhileTheRequestStaysOpen,
		"an approval carried to close its request":            carriedToCloseTheRequest,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := request(t)
			answers, about := answersTo(t, world.handler, world.id), answersAbout(t, world.handler, world.verification)
			if len(answers) != 1 || !reflect.DeepEqual(answers[0], about[0]) {
				t.Errorf("the request has the answers\n%s\nwant the newest one about its artifact alone,\n%s", encoded(t, answers), encoded(t, about[0]))
			}
		})
	}
}

func TestTheNextOfEachPageLeadsThroughEveryAnswerToAnAskOnce(t *testing.T) {
	t.Parallel()
	handler, database, _ := answersServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answered and declined at one time", "A spec")
	question := answeredTwice(t, handler, issue.Key)
	answered := eventsOf(t, database, question, "ask.answered")
	apitest.AppendAskEventAsAnEarlierRelease(t, database, issue.Key, "ask.resolved", map[string]any{
		"id": question, "resolution": model.AskResolution{
			Kind: model.AskResolutionDeclined, Reason: "Not mine to say.", Actor: model.Actor{Kind: "user", ID: "alice"}, At: answered[0].at,
		},
	})
	want := []string{answered[0].id, eventsOf(t, database, question, "ask.resolved")[0].id}
	slices.Sort(want)
	slices.Reverse(want)
	want = append(want, answered[1].id)
	oldestFirst := slices.Clone(want)
	slices.Reverse(oldestFirst)
	for sort, want := range map[string][]string{"": want, "&sort=-created_at": want, "&sort=created_at": oldestFirst} {
		for limit := 1; limit <= len(want)+1; limit++ {
			var walked []string
			next := fmt.Sprintf("/api/v2/answers?ask=%s%s&limit=%d", question, sort, limit)
			for pages := 0; next != ""; pages++ {
				page := readListedPage(t, handler, next, "alice")
				if pages == len(want) || page.Total != len(want) || len(page.Items) > limit {
					t.Fatalf("%q limit=%d: page %d holds %d of %d, want at most the limit, of %d", sort, limit, pages+1, len(page.Items), page.Total, len(want))
				}
				for _, answer := range page.Items {
					walked = append(walked, textOf(t, answer, "id"))
				}
				if next = ""; page.Next != nil {
					next = *page.Next
				}
			}
			if !slices.Equal(walked, want) {
				t.Errorf("%q limit=%d: the pages hold %v, want %v", sort, limit, walked, want)
			}
		}
	}
	if none := readListedPage(t, handler, "/api/v2/answers?limit=0&ask="+question, "alice"); len(none.Items) != 0 || none.Total != len(want) || none.Next != nil {
		t.Errorf("limit=0 gives %d answers of %d with the next %v, want none of %d and no next", len(none.Items), none.Total, none.Next, len(want))
	}
}

func TestTheAnswersToAnAskThatTheCallerCannotReadAreThoseOfOneThatIsMissing(t *testing.T) {
	t.Parallel()
	handler, database, deps := answersServer(t)
	question := answeredTwice(t, handler, apitest.CreateInteractionIssue(t, handler, "TEST", "Read before and after", "A spec").Key)
	first := readListedPage(t, handler, "/api/v2/answers?limit=1&ask="+question, "bob")
	if len(first.Items) != 1 || first.Total != 2 || first.Next == nil {
		t.Fatalf("the first page holds %d of %d with the next %v, want one of two and a next", len(first.Items), first.Total, first.Next)
	}
	testserver.MakeProjectPrivate(t, database, deps, "TEST")
	read := func(address, askID string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, address, nil, "bob")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.AskNotFound.Name() {
			t.Errorf("GET %s: %d %s, want 404 %s", address, response.Code, response.Body, apicode.AskNotFound.Name())
		}
		return strings.ReplaceAll(response.Body.String(), askID, "the ask")
	}
	missing := read("/api/v2/answers?ask="+apitest.MissingDocument, apitest.MissingDocument)
	for _, address := range []string{"/api/v2/answers?ask=" + question, *first.Next} {
		if hidden := read(address, question); hidden != missing {
			t.Errorf("GET %s answers %s, and for an ask that nobody has %s", address, hidden, missing)
		}
	}
	for _, id := range []string{"not-an-id", "1111"} {
		if answer := read("/api/v2/answers?ask="+id, id); answer != missing {
			t.Errorf("ask=%s answers %s, and for an ask that nobody has %s", id, answer, missing)
		}
	}
	if owner := answersTo(t, handler, question); len(owner) != 2 {
		t.Errorf("the owner reads %d answers, want both", len(owner))
	}
}
