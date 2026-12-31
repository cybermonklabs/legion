//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	sightMember            = "member"
	sightHiddenAgentReader = "agent-of-HIDDEN"
	sightOutsiderReader    = "outsider"
	sightRestrictedReader  = "restricted"
	sightAgentReader       = "agent"
	sightNoListReader      = "agent-no-list"
	sightTokenReader       = "personal-token"
	sightSharedReader      = "shared-token"
	sightServiceReader     = "service"
)

type sightCaller struct {
	who, login, bearer string
	agent              *testserver.TourCaller
	personless         bool
}

func (c sightCaller) seesHidden() bool {
	return c.who == sightMember || c.who == sightHiddenAgentReader
}

type sightWalk struct {
	t                    *testing.T
	f                    *testserver.SightFixture
	tour                 *testserver.RouteTour
	judge                *sightJudge
	routed               sightRouted
	routes               map[string]core.ApiRouteForTest
	mine                 map[string]bool
	visible              []apitest.ProjectFixture
	member, hiddenAgent  sightCaller
	outsider, restricted sightCaller
	agent, noList, token sightCaller
	shared, service      sightCaller
	told                 map[string]*httptest.ResponseRecorder
}

func (w *sightWalk) admit() {
	w.t.Helper()
	noList := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(noList.Jkt)
	answer.Person, answer.Session = apitest.SightControl, "session-of-control-no-list"
	w.tour.BrokerSays(answer.Session, answer)
	for who, past := range w.routed.past {
		noteSight(w.judge.searched, who, past.words)
	}
	w.member = sightCaller{who: sightMember, login: apitest.SightControl}
	w.hiddenAgent = sightCaller{who: sightHiddenAgentReader, agent: &w.f.HiddenAgent}
	w.outsider = sightCaller{who: sightOutsiderReader, login: apitest.SightOutsider}
	w.restricted = sightCaller{who: sightRestrictedReader, login: apitest.SightRestricted}
	w.agent = sightCaller{who: sightAgentReader, agent: &w.f.SeenAgent}
	w.noList = sightCaller{who: sightNoListReader, agent: &testserver.TourCaller{Token: answer.Session, Broker: noList}}
	w.shared = sightCaller{who: sightSharedReader, bearer: "agent-token", personless: true}
	w.service = sightCaller{who: sightServiceReader, bearer: w.tour.ServiceTokens.MintMethod(w.t, apitest.ServiceTokenAudience), personless: true}
	w.token = sightCaller{who: sightTokenReader, bearer: testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, apitest.SightControl, model.ScopePerson)}
}

func (w *sightWalk) send(caller sightCaller, write sightWrite) *httptest.ResponseRecorder {
	w.t.Helper()
	w.judge.searches(caller.who, write.path)
	var request *http.Request
	switch {
	case caller.agent != nil && write.file != "":
		request = caller.agent.Broker.PresentingUpload(w.t, write.path, caller.agent.Token, write.file, "text/plain", []byte("A visible file.\n"))
	case caller.agent != nil:
		var body any
		if write.body != nil {
			body = write.body
		}
		request = caller.agent.Broker.Presenting(w.t, write.method, write.path, caller.agent.Token, body)
	case write.file != "":
		body, contentType, err := apitest.MultipartUpload(map[string]string{"name": write.file}, write.file, "text/plain", []byte("A visible file.\n"))
		if err != nil {
			w.t.Fatalf("encode the file of %s: %v", write.step, err)
		}
		request = httptest.NewRequest(write.method, write.path, body)
		request.Header.Set("Content-Type", contentType)
	default:
		body := ""
		if write.body != nil {
			encoded, err := json.Marshal(write.body)
			if err != nil {
				w.t.Fatalf("encode the body of %s: %v", write.step, err)
			}
			body = string(encoded)
		}
		request = httptest.NewRequest(write.method, write.path, strings.NewReader(body))
	}
	switch {
	case caller.agent != nil:
	case caller.bearer != "":
		request.Header.Set("Authorization", "Bearer "+caller.bearer)
	default:
		request.Header.Set("X-Dispatch-User", caller.login)
	}
	if write.method != http.MethodGet {
		if write.file == "" {
			request.Header.Set("Content-Type", "application/json")
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		request.Header.Set("Prefer", core.RecipientPreference)
	}
	for name, value := range write.headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	w.f.Rig.Handler.ServeHTTP(response, request)
	return response
}

func (w *sightWalk) read(reader sightCaller, route core.ApiRouteForTest, call apitest.SightCall) *httptest.ResponseRecorder {
	w.t.Helper()
	return w.send(reader, sightWrite{step: "a read", method: route.Method, path: call.Target})
}

func (w *sightWalk) agentOf(session, person, project string) *testserver.TourCaller {
	w.t.Helper()
	caller := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.Projects = person, session, []string{project}
	w.tour.BrokerSays(session, answer)
	return &testserver.TourCaller{Token: session, Broker: caller}
}

func (w *sightWalk) outsidersAgentForHidden() sightCaller {
	w.t.Helper()
	return sightCaller{who: "outsiders-agent-for-HIDDEN", agent: w.agentOf("session-of-outsider-2", apitest.SightOutsider, apitest.SightHidden)}
}
