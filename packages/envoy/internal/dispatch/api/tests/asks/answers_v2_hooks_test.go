//go:build testhooks

package asks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func encodedMark(t *testing.T, mark *v2Agreement) string {
	t.Helper()
	if mark == nil {
		return "null"
	}
	held := *mark
	held.AgreedAt = held.AgreedAt.UTC()
	if held.Change != nil {
		change := *held.Change
		change.At = change.At.UTC()
		held.Change = &change
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		t.Fatalf("encode the mark %+v: %v", held, err)
	}
	return string(encoded)
}

type recordedAnswer struct {
	event int64
	at    time.Time
	by    model.Actor
}

func recordedAnswersOf(t *testing.T, database *store.Store, askID string) []recordedAnswer {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, (payload->'answer'->>'at')::timestamptz, actor
		from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, askID)
	if err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	defer rows.Close()
	var answers []recordedAnswer
	for rows.Next() {
		var answer recordedAnswer
		var actor []byte
		if err := rows.Scan(&answer.event, &answer.at, &actor); err != nil {
			t.Fatalf("scan an answer event of ask %s: %v", askID, err)
		}
		if err := json.Unmarshal(actor, &answer.by); err != nil {
			t.Fatalf("decode the actor of answer event %d: %v", answer.event, err)
		}
		answers = append(answers, answer)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	return answers
}

func requirePageRefused(t *testing.T, schema *jsonschema.Schema, route core.ApiRouteForTest, response *httptest.ResponseRecorder, what string, index int, item map[string]json.RawMessage) {
	t.Helper()
	var page map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode a read of /api/v2's answers: %v", err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(page["items"], &items); err != nil || index >= len(items) {
		t.Fatalf("UNKNOWN: the page holds no item %d to replace with %s: %v", index, what, err)
	}
	edited, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	items[index] = edited
	if page["items"], err = json.Marshal(items); err != nil {
		t.Fatalf("encode the page's items: %v", err)
	}
	body, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("encode the page: %v", err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("read the page back: %v", err)
	}
	if err := schema.Validate(value); err == nil {
		t.Errorf("the committed document's schema of %s %s holds a page whose item %d is %s: %s", route.Method, route.Pattern, index, what, edited)
	}
}

// One page of /api/v2's answers holds both kinds of item and holds to the committed document,
// which refuses that page with its marked answer's agreement taken off or with that agreement on
// its reply. Each answer carries alice's own mark as her writes made it, member by member: the
// time and token her mark's PUT answered, and the answer's own token on the two answers marked
// another way than they were given. Each mark carries the first answer the ask took after
// it as the database records that answer (the changed ask takes two). /api/v1's agreements read
// gives each mark alike. bob's mark on one of her answers is not hers. Every page of one item is
// the item the whole read holds at its offset, and the page past the last item holds none; each
// carries the whole read's total.
func TestTheAnswersReadOnAPIV2CarriesTheCallersOwnMarkOnEachAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	routes := api.ServerRoutesForTest(served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return core.ApiRouteV2BoundForTest(route) && route.Method == http.MethodGet && route.Pattern == "/api/v2/me/answers"
	})
	if at < 0 {
		t.Fatal("the server mounts no GET /api/v2/me/answers")
	}
	route := routes[at]
	issue := apitest.CreateInteractionIssue(t, handler, "MARKS", "Marks on the answers read", "A spec")
	proxy := apitest.MintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	answered := func(question string, throughToken bool) (string, int64) {
		ask := testserver.OpenAskAs(t, handler, issue.Key, "session-asking", question)
		if throughToken {
			tokenAnswer(t, handler, ask, proxy.Token, "session-owner-proxy", "Yes")
		} else {
			browserAnswer(t, handler, ask, "alice", "Yes", nil)
		}
		return ask, apitest.AnswerEventIDsOf(t, database, ask)[0]
	}
	written := map[int64]agreementWrite{}
	markAnswer := func(ask string, event int64, throughToken bool) {
		if throughToken {
			written[event] = tokenMarks(t, handler, proxy.Token, "session-owner-proxy", ask, event, true)
		} else {
			written[event] = agreeWith(t, handler, "alice", ask, event, true)
		}
	}
	crossedTokens := map[int64]*doneToken{}
	for _, way := range []struct {
		question                     string
		answeredByToken, markByToken bool
	}{
		{"Answered and marked in the browser?", false, false},
		{"Answered and marked through the token?", true, true},
		{"Answered in the browser and marked through the token?", false, true},
		{"Answered through the token and marked in the browser?", true, false},
	} {
		ask, event := answered(way.question, way.answeredByToken)
		markAnswer(ask, event, way.markByToken)
		if way.answeredByToken != way.markByToken {
			var token *doneToken
			if way.answeredByToken {
				token = &doneToken{Session: "session-owner-proxy", TokenName: proxy.Name, Scopes: proxy.Scopes}
			}
			crossedTokens[event] = token
		}
	}
	if len(crossedTokens) != 2 {
		t.Fatalf("UNKNOWN: %d of alice's marks are made another way than their answer was given, want 2", len(crossedTokens))
	}
	bobMarked, bobEvent := answered("Marked by bob alone?", false)
	agreeWith(t, handler, "bob", bobMarked, bobEvent, true)
	changed, firstEvent := answered("Changed after the mark?", false)
	markAnswer(changed, firstEvent, false)
	first := doneRowOf(t, doneAnswers(t, handler, "alice"), changed, "answer")
	browserAnswer(t, handler, changed, "alice", "No", &first.Answer.At)
	answers := doneRowsOf(doneAnswers(t, handler, "alice"), changed, "answer")
	current := slices.IndexFunc(answers, func(row doneRow) bool { return row.Current })
	if current < 0 {
		t.Fatalf("UNKNOWN: no answer of ask %s is current after its change: %+v", changed, answers)
	}
	browserAnswer(t, handler, changed, "alice", "Yes", &answers[current].Answer.At)
	events := recordedAnswersOf(t, database, changed)
	if len(events) != 3 {
		t.Fatalf("UNKNOWN: ask %s took %d answers, want the marked one and two after it: "+
			"with one later answer, the first and the newest are the same", changed, len(events))
	}
	change, last := events[1], events[2]
	if events[0].event != firstEvent || !change.at.After(events[0].at) || !last.at.After(change.at) {
		t.Fatalf("UNKNOWN: ask %s's answers %+v are not the marked answer %d and two later ones, each after the one before", changed, events, firstEvent)
	}
	changes := map[int64]*v2Change{firstEvent: {AnswerEventID: change.event, At: change.at, By: change.by}}
	if replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": bobMarked, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	response := v2AnswersRead(t, handler, "alice", "?limit=200")
	contract := testserver.NewTourContract(t)
	contract.Hold(t, route, response)
	full, total := v2AnswerPage(t, response)
	kinds := map[string]int{}
	agreements := map[int64]*v2Agreement{}
	markedAt, replyAt := -1, -1
	for index, item := range full {
		kind := itemMember[string](t, item, "kind")
		kinds[kind]++
		if kind == "reply" {
			replyAt = index
			continue
		}
		event := itemMember[int64](t, item, "event_id")
		if want, crossed := crossedTokens[event]; crossed {
			if got := itemMember[*doneToken](t, item, "through_token"); !sameDoneToken(got, want) {
				t.Errorf("answer event %d carries through_token %+v, want the answer's own token %+v", event, got, want)
			}
		}
		agreements[event] = itemMember[*v2Agreement](t, item, "agreement")
		if agreements[event] != nil {
			markedAt = index
		}
	}
	if len(full) != 9 || total != len(full) || kinds["answer"] != 8 || kinds["reply"] != 1 || len(agreements) != 8 {
		t.Fatalf("alice's page on /api/v2 holds %d items of kinds %v and total %d, want her eight answers and one reply on one page",
			len(full), kinds, total)
	}
	for event := range written {
		if _, listed := agreements[event]; !listed {
			t.Fatalf("alice's mark on answer event %d is on no answer of her page on /api/v2", event)
		}
	}
	for event, got := range agreements {
		write, marked := written[event]
		if !marked {
			if got != nil {
				t.Fatalf("answer event %d carries agreement %s, want null: alice made no mark on it", event, encodedMark(t, got))
			}
			continue
		}
		if write.AgreedAt == nil {
			t.Fatalf("UNKNOWN: alice's mark on answer event %d answered no agreed_at: %+v", event, write)
		}
		agreedAt, err := time.Parse(time.RFC3339Nano, *write.AgreedAt)
		if err != nil {
			t.Fatalf("alice's mark on answer event %d answered agreed_at %q, no RFC 3339 time: %v", event, *write.AgreedAt, err)
		}
		want := encodedMark(t, &v2Agreement{AgreedAt: agreedAt, Change: changes[event], ThroughToken: write.ThroughToken})
		if held := encodedMark(t, got); held != want {
			t.Fatalf("answer event %d carries agreement %s, want alice's mark as her write made it and the ask's first later answer: %s",
				event, held, want)
		}
	}

	schema, err := contract.CompileAt("paths", route.Pattern, strings.ToLower(route.Method), "responses", "200", "content", "application/json", "schema")
	if err != nil {
		t.Fatal(err)
	}
	withoutMark := maps.Clone(full[markedAt])
	delete(withoutMark, "agreement")
	requirePageRefused(t, schema, route, response, "an answer with no agreement", markedAt, withoutMark)
	replyWithMark := maps.Clone(full[replyAt])
	replyWithMark["agreement"] = full[markedAt]["agreement"]
	requirePageRefused(t, schema, route, response, "a reply that carries an answer's agreement", replyAt, replyWithMark)

	marks := map[int64]agreementRow{}
	for _, row := range agreementsOf(t, handler, "alice", "").Rows {
		marks[row.AnswerEventID] = row
	}
	if len(marks) != len(written) {
		t.Fatalf("alice's agreements on /api/v1 = %+v, want her %d marks", marks, len(written))
	}
	for event, mark := range marks {
		want := encodedMark(t, &v2Agreement{AgreedAt: mark.AgreedAt, Change: (*v2Change)(mark.Change), ThroughToken: mark.ThroughToken})
		if held := encodedMark(t, agreements[event]); held != want {
			t.Fatalf("answer event %d carries agreement %s, want alice's mark as /api/v1's agreements read gives it: %s", event, held, want)
		}
	}

	for offset := range len(full) + 1 {
		paged, pagedTotal := v2AnswerPage(t, v2AnswersRead(t, handler, "alice", "?limit=1&offset="+strconv.Itoa(offset)))
		want := "[]"
		if offset < len(full) {
			item, _ := json.Marshal(full[offset])
			want = "[" + string(item) + "]"
		}
		if got, _ := json.Marshal(paged); string(got) != want || pagedTotal != total {
			t.Fatalf("the page at offset %d = %s with total %d, want %s with the whole read's total %d", offset, got, pagedTotal, want, total)
		}
	}
}
