//go:build testhooks

package routereads_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAWindowCountsFromTheCut: a window a route counts back from now counts back from the cut
// (decision 12). The cut is taken after an open ask and a message the listener took for its
// session. The test then waits until the database's clock, which counts an ask's age at the
// present, and Go's clock, which the answers read takes its now from, are both more than a second
// past the cut, and sends a second such message, so a window counted from now differs from one
// counted from the cut. GET /api/v1/asks/open answers as_of the cut and each ask's age_seconds
// from the cut. GET /api/v1/agents/{session_id}/answers takes since as the cut less 72 hours when
// the request names none and lists the message sent before the cut and not the one after; it
// takes a since a second less than seven days before the cut, which is more than seven days
// before now, and refuses one a second more than seven days before the cut 400.
func TestAWindowCountsFromTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.NewAsOfListener(t)})
	const project = "ASOW"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The window"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Windows count from the cut"}).Key
	send := func(body string) string {
		t.Helper()
		sent := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": body, "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
		}, "alice"))
		if len(sent.Deliveries) != 1 {
			t.Fatalf("the message %q's deliveries = %+v, want one attempt", body, sent.Deliveries)
		}
		if attempt := testserver.SettledMessageDelivery(t, database, sent.ID, 1); attempt.State != "sent" {
			t.Fatalf("the message %q's attempt = %+v, want sent", body, attempt)
		}
		return sent.ID
	}
	open := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]any{"question": "Is the window counted from the cut?"})).ID
	before := send("Sent before the cut.")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	past := cut.Time().Add(time.Second)
	apitest.AwaitDatabasePast(t, database, past)
	apitest.AwaitGoClockPast(t, "the answers read", past)
	send("Sent after the cut.")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)

	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
		if response.Code == http.StatusOK && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Errorf("GET %s answered 200 with %s %q, want the cut %s: the route answers the present",
				target, contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader), cut)
		}
		return response
	}
	answers := "/api/v1/agents/" + apitest.AsOfListenerSession + "/answers"
	listed := func(t *testing.T, response *httptest.ResponseRecorder) (time.Time, []string) {
		t.Helper()
		answer := apitest.DecodeBody[struct {
			Since time.Time `json:"since"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}](t, response)
		ids := []string{}
		for _, item := range answer.Items {
			ids = append(ids, item.ID)
		}
		return answer.Since, ids
	}

	t.Run("open asks", func(t *testing.T) {
		response := read(t, "/api/v1/asks/open?project="+project)
		if response.Code != http.StatusOK {
			t.Fatalf("open asks as of the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[struct {
			AsOf string `json:"as_of"`
			Asks []struct {
				ID         string    `json:"id"`
				CreatedAt  time.Time `json:"created_at"`
				AgeSeconds int64     `json:"age_seconds"`
			} `json:"asks"`
		}](t, response)
		if !apitest.NamesInstant(answer.AsOf, cut.Time()) {
			t.Errorf("as_of = %s, want the cut %s", answer.AsOf, cut)
		}
		var ids []string
		for _, ask := range answer.Asks {
			want := max(0, (cut.Time().UnixMicro()-ask.CreatedAt.UnixMicro())/int64(time.Second/time.Microsecond))
			if ask.AgeSeconds != want {
				t.Errorf("ask %s: age_seconds = %d, want %d, its age at the cut", ask.ID, ask.AgeSeconds, want)
			}
			ids = append(ids, ask.ID)
		}
		if !slices.Equal(ids, []string{open}) {
			t.Errorf("open asks as of the cut = %v, want the one ask open then, %s", ids, open)
		}
	})
	t.Run("the answers' default since", func(t *testing.T) {
		response := read(t, answers)
		if response.Code != http.StatusOK {
			t.Fatalf("answers as of the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		since, ids := listed(t, response)
		if want := cut.Time().Add(-conversations.SessionAnswersWindowForTest); !since.Equal(want) {
			t.Errorf("since = %s, want the cut less 72 hours, %s", since.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
		if !slices.Equal(ids, []string{before}) {
			t.Errorf("answers as of the cut = %v, want the one message sent before it, %s", ids, before)
		}
	})
	t.Run("a since a week before the cut", func(t *testing.T) {
		week := cut.Time().Add(-conversations.SessionAnswersOldestForTest)
		taken := read(t, answers+"?"+url.Values{"since": {week.Add(time.Second).Format(time.RFC3339Nano)}}.Encode())
		if taken.Code != http.StatusOK {
			t.Errorf("a since a second inside the week before the cut: status=%d body=%s, want 200: the week counts back from the cut",
				taken.Code, taken.Body.String())
		}
		refused := read(t, answers+"?"+url.Values{"since": {week.Add(-time.Second).Format(time.RFC3339Nano)}}.Encode())
		if refused.Code != http.StatusBadRequest {
			t.Errorf("a since a second before the week before the cut: status=%d body=%s, want 400", refused.Code, refused.Body.String())
		}
	})
}

// TestThePastTimeIssueListingRefusesAFilterWithNoHistory: the issue listing serves route_status
// and pinned at the present, and refuses each with a cut 400 AS_OF_NOT_SERVED naming the
// parameter, since the route roster and a person's pins keep no history (decision 5).
func TestThePastTimeIssueListingRefusesAFilterWithNoHistory(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const project = "ASOL"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The listing"}, "alice")
	apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "An issue the listing lists"})
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	for _, filter := range []struct{ parameter, value string }{
		{"route_status", model.RouteNoHolder},
		{"pinned", "true"},
	} {
		t.Run(filter.parameter, func(t *testing.T) {
			target := "/api/v1/issues?" + url.Values{"project": {project}, filter.parameter: {filter.value}}.Encode()
			if present := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusOK {
				t.Fatalf("%s at the present: status=%d body=%s, want 200: the listing serves the filter", target, present.Code, present.Body.String())
			}
			past := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, target, cut), nil, "alice")
			var refusal apitest.RefusalAnswer
			_ = json.Unmarshal(past.Body.Bytes(), &refusal)
			if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.Contains(refusal.Error, filter.parameter) {
				t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming %s",
					target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed, filter.parameter)
			}
		})
	}
}

// TestAPastTimeThreadListRefusesAPageOfThreads: the three issue thread lists answer a page of
// threads (?order=activity) at the present, and refuse it at a cut 400 AS_OF_NOT_SERVED naming
// order (refuseThreadPageAtCut), before the list parses the page. A page whose
// limit the present refuses 400 INVALID_QUERY is refused at the cut for its order all the same.
// The same list at the cut with no order answers
// 200.
func TestAPastTimeThreadListRefusesAPageOfThreads(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const project = "ASOP"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "The thread pages"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "An issue whose threads are paged"})
	testserver.SettlePendingDocuments(t, database, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	for _, list := range []string{"asks", "comments", "messages"} {
		t.Run(list, func(t *testing.T) {
			base := "/api/v1/issues/" + issue.Key + "/" + list
			page := base + "?" + url.Values{"order": {"activity"}}.Encode()
			if present := testserver.ListRead(t, handler, page, apitest.ListReadOptions{}); present.Code != http.StatusOK || !strings.Contains(present.Body.String(), `"threads"`) {
				t.Fatalf("%s at the present: status=%d body=%s, want 200 with a page of threads", page, present.Code, present.Body.String())
			}
			unparsed := base + "?" + url.Values{"order": {"activity"}, "limit": {"0"}}.Encode()
			if present := testserver.ListRead(t, handler, unparsed, apitest.ListReadOptions{}); present.Code != http.StatusBadRequest {
				t.Fatalf("%s at the present: status=%d body=%s, want 400: the page's limit is out of range", unparsed, present.Code, present.Body.String())
			}
			for _, target := range []string{page, unparsed} {
				past := testserver.ListRead(t, handler, testserver.WithAsOf(t, target, cut), apitest.ListReadOptions{})
				var refusal apitest.RefusalAnswer
				_ = json.Unmarshal(past.Body.Bytes(), &refusal)
				if past.Code != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, "order: ") {
					t.Errorf("%s as of the cut: status=%d body=%s, want 400 %s naming order",
						target, past.Code, past.Body.String(), contracts.DispatchAsOfNotServed)
				}
			}
			if past := testserver.ListRead(t, handler, testserver.WithAsOf(t, base, cut), apitest.ListReadOptions{}); past.Code != http.StatusOK {
				t.Errorf("%s as of the cut: status=%d body=%s, want 200: the list with no order answers at a cut", base, past.Code, past.Body.String())
			}
		})
	}
}
