//go:build testhooks

package sight_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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
	sightUnseeingReader    = "outsiders-agent-for-HIDDEN"
	sightUnseeingSession   = "session-of-outsider-2"
)

type sightCaller struct {
	who, login, bearer string
	agent              *testserver.TourCaller
	nobodys            *testserver.TourCaller
	refusedElsewhere   bool
}

func (c sightCaller) seesHidden() bool {
	return c.who == sightMember || c.who == sightHiddenAgentReader
}

type sightOverseer struct {
	http.Handler
	mu     sync.Mutex
	broken string
}

func (o *sightOverseer) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	o.Handler.ServeHTTP(response, request)
	answered, recorded := response.(*httptest.ResponseRecorder)
	if !recorded || answered.Code != http.StatusTooManyRequests && answered.Code < http.StatusInternalServerError {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.broken == "" {
		o.broken = fmt.Sprintf("%s %s answers %d %.300s", request.Method, request.URL, answered.Code, strings.TrimSpace(answered.Body.String()))
	}
}

func (w *sightWalk) end(part int) {
	w.t.Helper()
	if !w.ended {
		w.t.Error(strings.Join(w.cutOff(part), "\n"))
		return
	}
	fmt.Printf("WALKED\t%s\t%d of %d rows\t%d open\n", sightPartName(part), w.walked, len(w.dealt), w.judge.open())
}

func (w *sightWalk) cutOff(part int) []string {
	lines := []string{fmt.Sprintf("NOT COMPLETE: %s, %d of %d rows: it ended at %s", sightPartName(part), w.walked, len(w.dealt), cmp.Or(w.last, "its seeds"))}
	for _, name := range w.dealt[w.walked:] {
		lines = append(lines, "NOT REACHED\t"+name)
	}
	if w.judge == nil {
		return lines
	}
	for _, name := range slices.Sorted(maps.Keys(sightWriteParts)) {
		if _, tried := w.judge.proving[name]; !tried && sightWriteParts[name] == part+1 && !slices.Contains(w.dealt[w.walked:], name) {
			lines = append(lines, "NOT REACHED\t"+name)
		}
	}
	return append(lines, w.judge.finds("SEEN", true)...)
}

func (w *sightWalk) sound(name string) {
	w.t.Helper()
	w.overseer.mu.Lock()
	defer w.overseer.mu.Unlock()
	if end, bounded := testwait.GiveUpAt(w.t); bounded && time.Now().After(end) {
		w.t.Fatalf("the walk stops at %s: the time limit of the test binary is near, and the server's own checks give up from here on", name)
	}
	if w.overseer.broken != "" {
		w.t.Fatalf("the walk stops at %s, since a 429 or a 5xx says nothing of what a reader sees: %s", name, w.overseer.broken)
	}
}

type sightWalk struct {
	world                sightWorld
	overseer             *sightOverseer
	dealt                []string
	walked               int
	last                 string
	ended                bool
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
	shared, unseeing     sightCaller
	hearing              sync.Mutex
	heard                map[string]bool
	told                 map[string]*httptest.ResponseRecorder
}

func (w *sightWalk) admit() {
	w.t.Helper()
	w.overseer = &sightOverseer{Handler: w.f.Rig.Handler}
	w.f.Rig.Handler = w.overseer
	if w.world == sightWhilePublic {
		w.admitLimited()
	} else {
		w.admitUnlisted()
	}
	var admitted []string
	for _, caller := range w.some(w.member, w.hiddenAgent, w.outsider, w.restricted, w.agent, w.noList, w.token, w.shared, w.unseeing) {
		admitted = append(admitted, caller.who)
	}
	if want := w.world.readers(); !slices.Equal(admitted, want) {
		w.t.Fatalf("the walk admits %q, want each reader of its world, %q", admitted, want)
	}
}

func (w *sightWalk) admitUnlisted() {
	w.t.Helper()
	noList := testserver.NewBrokerCaller(w.t)
	answer := apitest.PersonScopedTokenAnswer(noList.Jkt)
	answer.Person, answer.Session = apitest.SightControl, "session-of-control-no-list"
	w.tour.BrokerSays(answer.Session, answer)
	for who, past := range w.routed.past {
		noteSight(w.judge.searched, who, past.words)
		for _, token := range past.tokens {
			if who == sightOutsiderReader {
				noteSight(w.judge.own, who, sightOwnToken+token)
			}
		}
	}
	noteSight(w.judge.own, sightOutsiderReader, sightOwnLogin+apitest.SightOutsider)
	for _, session := range w.routed.pins[apitest.SightOutsider] {
		noteSight(w.judge.own, sightOutsiderReader, sightOwnMark+session)
	}
	w.member = sightCaller{who: sightMember, login: apitest.SightControl}
	w.hiddenAgent = sightCaller{who: sightHiddenAgentReader, agent: &w.f.HiddenAgent}
	w.outsider = sightCaller{who: sightOutsiderReader, login: apitest.SightOutsider}
	w.restricted = sightCaller{who: sightRestrictedReader, login: apitest.SightRestricted}
	w.agent = sightCaller{who: sightAgentReader, agent: &w.f.SeenAgent}
	w.noList = sightCaller{who: sightNoListReader, agent: &testserver.TourCaller{Token: answer.Session, Broker: noList}}
	w.shared = sightCaller{who: sightSharedReader, bearer: "agent-token", refusedElsewhere: true}
	w.unseeing = sightCaller{who: sightUnseeingReader, agent: w.agentOf(sightUnseeingSession, apitest.SightOutsider, apitest.SightHidden),
		nobodys: w.agentOf("session-of-outsider-3", apitest.SightOutsider, "ZNOPE"), refusedElsewhere: true}
	if known := w.send(w.unseeing, sightWrite{step: "who it is", method: http.MethodGet, path: "/api/v1/whoami"}); !taken(known) {
		w.t.Errorf("seed the outsider's agent whose token names HIDDEN: %d %.300s", known.Code, known.Body.String())
	}
	w.token = sightCaller{who: sightTokenReader, bearer: testserver.PersonalTokenOwnedBy(w.t, w.tour.Database, apitest.SightControl, model.ScopePerson)}
}

func (w *sightWalk) some(callers ...sightCaller) []sightCaller {
	return slices.DeleteFunc(callers, func(caller sightCaller) bool { return caller.who == "" })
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
	if caller.who != "" {
		w.hearing.Lock()
		defer w.hearing.Unlock()
		w.heard[caller.who] = w.heard[caller.who] || taken(response)
	}
	return response
}

func (w *sightWalk) everyoneHeard() {
	w.t.Helper()
	for _, who := range slices.Sorted(maps.Keys(w.heard)) {
		if !w.heard[who] {
			w.t.Errorf("%s gets no 2xx from anything that this part asks, so its refusals prove nothing", who)
		}
	}
}

func (w *sightWalk) listSessions() {
	w.t.Helper()
	listed := w.send(w.member, sightWrite{step: "the list of sessions", method: http.MethodGet, path: "/api/v1/agents"})
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
	stored := w.f.Lookup(`select count(*)::text from route_roster where sessions::text like '%' || $1 || '%'`, w.f.HiddenSession)
	if !taken(listed) || stored != "1" {
		w.t.Errorf("seed the server's copy of the session list: %d, and %s copies name %s: %.300s", listed.Code, stored, w.f.HiddenSession, listed.Body.String())
	}
}

func (c sightCaller) atNobodys() sightCaller {
	if c.nobodys != nil {
		c.agent = c.nobodys
	}
	return c
}

func (w *sightWalk) read(reader sightCaller, route core.ApiRouteForTest, call apitest.SightCall, headers map[string]string) *httptest.ResponseRecorder {
	w.t.Helper()
	response := w.send(reader, sightWrite{step: "a read", method: route.Method, path: w.f.At(route, call.Target, nil).Target, headers: headers})
	if sightRouteName(route) == "GET /api/v2/openapi" && reader.who == sightOutsiderReader && response.Code == http.StatusOK {
		body, ok := strings.CutSuffix(strings.TrimSpace(response.Body.String()), "}")
		if !ok || w.f.Hidden.Document == "" {
			w.t.Error("expected the OpenAPI object and a hidden document ID for the sight fault")
			return response
		}
		response.Body.Reset()
		fmt.Fprintf(response.Body, `%s,"sight_fault_hidden_document":%q}`, body, w.f.Hidden.Document)
	}
	return response
}

func (w *sightWalk) agentOf(session, person, project string) *testserver.TourCaller {
	w.t.Helper()
	caller := sightAgentOf(w.t, w.tour, session, person, project)
	return &caller
}

func sightAgentOf(t *testing.T, tour *testserver.RouteTour, session, person, project string) testserver.TourCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session, answer.Projects = person, session, []string{project}
	tour.BrokerSays(session, answer)
	return testserver.TourCaller{Token: session, Broker: caller}
}
