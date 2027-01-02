//go:build testhooks

package sight_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedHiddenAnswers gives the outsider and the member an answer in HIDDEN, each with its mark, and
// the outsider a second answer there given through a personal token: the walk also reads GET
// /api/v2/me/answers with through_token=true (SightFixture.Options), and that read has to hold a row
// of HIDDEN for the outsider too (sightOutsiderSeeded).
func seedHiddenAnswers(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "sign "+apitest.SightOutsider+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, apitest.SightOutsider)
	ask := func(question string) string {
		asked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+f.Hidden.Issue+"/asks", map[string]any{
			"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, "alice")
		apitest.WantStatus(t, "ask "+question, asked, http.StatusCreated)
		id := apitest.DecodeBody[model.Ask](t, asked).ID
		f.WalkMarkers = append(f.WalkMarkers, id)
		return id
	}
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		asked := ask("Which way does " + login + " take in HIDDEN?")
		event := answerForAccess(t, tour.Handler, tour.Database, login, asked)
		markAnswerForAccess(t, tour.Handler, login, asked, event)
	}
	asked := ask("Which way does the agent of " + apitest.SightOutsider + " take in HIDDEN?")
	token := testserver.PersonalTokenOwnedBy(t, tour.Database, apitest.SightOutsider, model.ScopePerson)
	apitest.WantStatus(t, apitest.SightOutsider+"'s token answers ask "+asked,
		apitest.AnswerAsToken(t, tour.Handler, asked, token, "", map[string]any{"selected": []string{"Yes"}}), http.StatusOK)
}

func answerForAccess(t *testing.T, handler http.Handler, database *store.Store, login, askID string) int64 {
	t.Helper()
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
		map[string]any{"selected": []string{"Yes"}}, login)
	apitest.WantStatus(t, login+" answers ask "+askID, answered, http.StatusOK)
	events := apitest.AnswerEventIDsOf(t, database, askID)
	if len(events) != 1 {
		t.Fatalf("ask %s records answer events %v, want one event from %s", askID, events, login)
	}
	return events[0]
}

func markAnswerForAccess(t *testing.T, handler http.Handler, login, askID string, event int64) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/agreement",
		map[string]any{"answer_event_id": event, "agreed": true}, login)
	apitest.WantStatus(t, login+" marks ask "+askID, response, http.StatusOK)
	written := apitest.DecodeBody[struct {
		AskID         string  `json:"ask_id"`
		AnswerEventID int64   `json:"answer_event_id"`
		Agreed        bool    `json:"agreed"`
		AgreedAt      *string `json:"agreed_at"`
	}](t, response)
	if written.AskID != askID || written.AnswerEventID != event || !written.Agreed || written.AgreedAt == nil {
		t.Fatalf("%s's mark of answer event %d of ask %s answered %+v, want that mark", login, event, askID, written)
	}
}
