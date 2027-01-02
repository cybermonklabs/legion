//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type sightPlanter struct {
	t      *testing.T
	tour   *testserver.RouteTour
	f      *routedrives.SightFixture
	kept   *[]sightKept
	pins   map[string][]string
	silent *sightSilent
	turn   *sightTurn
	lane   map[string][]string
}

type sightSeeds struct {
	hub                    apitest.ProjectFixture
	routed                 sightRouted
	seenChild, reportIssue string
}

type sightSeeded struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Document  string `json:"primary_artifact_id"`
	Address   string `json:"address"`
	Token     string `json:"token"`
	CreatedAt string `json:"created_at"`
	Artifact  struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"artifact"`
	Recipients []struct {
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	} `json:"recipients"`
}

func plantSight(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) (seeds sightSeeds) {
	t.Helper()
	nameSightRecipients(tour, f)
	handler := tour.Handler
	turn := &sightTurn{Handler: handler}
	tour.Handler, f.Rig.Handler = turn, turn
	turn.taken.Lock()
	p := sightPlanter{t: t, tour: tour, f: f, kept: &[]sightKept{}, pins: map[string][]string{}, silent: &sightSilent{}, turn: turn}
	apitest.ApplySearchUpkeep(t, tour.Database)
	p.plantSession()
	p.plantAgents()
	p.plantPod()
	var acted, undone, replied, proven apitest.ProjectFixture
	p.sideBySide(
		func(p sightPlanter) {
			p.plantNearCopy()
			p.plantPriority()
		},
		func(p sightPlanter) {
			p.plantConversation()
			p.plantHandoff()
			p.plantDefinitions()
			p.plantDocuments()
		},
		func(p sightPlanter) {
			p.plantAsking()
			p.plantPlan()
			p.plantAskedOfHidden()
		},
		func(p sightPlanter) {
			acted, undone, replied = p.plantPublicActs()
			p.plantSuperseded()
		},
		func(p sightPlanter) {
			p.plantPast(apitest.SightOutsider, "outsider", 40)
			seedHiddenReportReads(t, tour, f)
		},
		func(p sightPlanter) { p.plantPast(apitest.SightControl, "control", 60) },
		func(p sightPlanter) { seeds.hub = p.plantTouching() },
		func(p sightPlanter) { p.plantMembersAgents() },
		func(p sightPlanter) { seeds.routed = p.plantRouted() },
	)
	p.sideBySide(
		func(p sightPlanter) {
			p.plantReasoning(seeds.hub)
			p.plantDaemon(seeds.hub.Issue)
			p.plantDelivery(seeds.hub)
			p.plantBoard()
			p.plantAnsweredByBoth(seeds.hub.Issue)
			p.plantRefusedSends(seeds.hub.Issue)
		},
		func(p sightPlanter) { p.plantWork() },
		func(p sightPlanter) { p.plantMeaningSoFar() },
		func(sightPlanter) { seedOwnRows(t, f, apitest.SightOutsider) },
		func(sightPlanter) { seedOwnRows(t, f, apitest.SightControl) },
		func(p sightPlanter) {
			seedOwnReviews(t, f, apitest.SightOutsider)
			seedOwnReviews(t, f, apitest.SightControl)
			proven = p.plantCI()
		},
	)
	p.plantSettings()
	p.sideBySide(
		func(sightPlanter) { seedHiddenPriorities(t, tour, f) },
		func(sightPlanter) { f.Empty = seedEmptyProject(t, f.Rig) },
		func(sightPlanter) {
			seeds.seenChild = apitest.CreatedIssue(t, "file SEEN's child of HIDDEN's issue", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.SightSeen, "title": "Cross-project child", "parent": f.Hidden.Issue, "force": true})).Key
			seeds.reportIssue = apitest.CreatedIssue(t, "file HIDDEN's issue for the report walk", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": apitest.SightHidden, "title": "Private report for the sight walk", "force": true})).Key
		},
	)
	p.plantMarks()
	p.askByMeaning()
	p.plantCheckIn()
	routed := &seeds.routed
	f.SeenMore = []apitest.ProjectFixture{acted, undone, replied, proven}
	if routed.visible.Key != "" {
		moved := f.Seen
		moved.Issue, moved.Document = routed.visible.Key, routed.visible.Document
		f.SeenMore = append(f.SeenMore, moved)
	}
	p.delivered()
	turn.taken.Unlock()
	tour.Handler, f.Rig.Handler = handler, handler
	routed.kept, routed.pins, routed.silent = *p.kept, p.pins, *p.silent
	return seeds
}

const (
	sightCheckInList = "GET /api/v2/agents/{session_id}/check-ins"
	sightIssueV2     = "/api/v2/issues/{key}"
	sightReminder    = sightIssueV2 + "/check-in/reminders"
	sightReport      = sightIssueV2 + "/check-in/reports"
	sightCheckInWord = "plantedCheckInPrompt"
)

func (p sightPlanter) plantCheckIn() {
	p.t.Helper()
	issue := p.f.Hidden.Issue
	prompt := "Report here." + p.f.Plant(sightCheckInWord, "the prompt of HIDDEN's check-in", issue)
	var id string
	if err := p.tour.Database.Pool.QueryRow(p.t.Context(), `
		update check_ins set owner_login = $2, session_id = $3, prompt = $4, anchor_at = now() - interval '1 day'
		where issue_key = $1 and state = 'active' returning id::text`,
		issue, apitest.SightControl, testserver.SightHiddenAgentSession, prompt).Scan(&id); err != nil {
		p.t.Fatalf("plant HIDDEN's check-in: %v", err)
	}
	p.keep("check-in", id)
	p.f.WalkReadAs[sightCheckInList] = p.f.HiddenAgent
	p.f.WalkValues[sightCheckInList+" {session_id}"] = testserver.SightHiddenAgentSession
	p.f.WalkValues["?check_in"] = testserver.SightHiddenAgentSession

	path := "/api/v2/issues/" + issue + "/check-in/reminders"
	recorded := p.signed(http.MethodPost, path, map[string]any{"check_in_id": id})
	apitest.RequireTaken(p.t, "plant a reminder for HIDDEN's check-in", recorded, http.StatusCreated)
	p.exec("bring HIDDEN's check-in due again", `update check_ins set anchor_at = now() - interval '1 day' where id = $1`, id)

	seen := p.f.Seen
	session := uuid.NewString()
	caller := testserver.NewBrokerCaller(p.t)
	token := apitest.PersonScopedTokenAnswer(caller.Jkt)
	token.Person, token.Session, token.Projects = apitest.SightControl, session, []string{p.f.Hidden.Key}
	p.tour.BrokerSays(session, token)
	if !p.exec("place the agent assigned to SEEN's check-in in HIDDEN",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, session, p.f.Hidden.Key) {
		return
	}
	p.f.PlantedIDs["session"] = append(p.f.PlantedIDs["session"], session)
	p.f.WalkMarkers = append(p.f.WalkMarkers, session)
	if err := p.tour.Database.Pool.QueryRow(p.t.Context(), `
		insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		values ($1, $2, $3, $4, 'Report here.', 2, 'active', now() - interval '1 day', now(), now())
		returning id::text`,
		seen.Issue, seen.Comment, apitest.SightControl, session).Scan(&id); err != nil {
		p.t.Fatalf("plant SEEN's check-in for HIDDEN's agent: %v", err)
	}
	path = "/api/v2/issues/" + seen.Issue
	assigned := testserver.TourCaller{Token: session, Broker: caller}
	recorded = p.f.ServeAgent(p.t, assigned, http.MethodPost, path+"/check-in/reminders", map[string]any{"check_in_id": id}, uuid.NewString())
	apitest.RequireTaken(p.t, "plant a reminder for SEEN's check-in", recorded, http.StatusCreated)
	for _, include := range []string{"check_in", "check_in_reminders"} {
		p.call(http.MethodGet+" "+sightIssueV2, path, url.Values{"include": {include}}, seen.Issue)
	}
	query := url.Values{"include": {"check_in"}, "key": {seen.Issue}}
	p.call("GET /api/v2/issues", "/api/v2/issues", query)
	p.call("GET /api/v2/projects/{key}/issues", "/api/v2/projects/"+seen.Key+"/issues", query, seen.Key)
}

type sightKept struct {
	method, pattern, path, key string
	body                       map[string]any
}

func (k sightKept) send(t *testing.T, handler http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(k.body)
	if err != nil {
		t.Fatalf("encode the body of %s: %v", k.path, err)
	}
	request := httptest.NewRequest(k.method, k.path, strings.NewReader(string(encoded)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", apitest.SightOutsider)
	request.Header.Set(contracts.IdempotencyKeyHeader, k.key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func (p sightPlanter) keepRefusal(what, word string, kept sightKept) {
	p.t.Helper()
	kept.key = uuid.NewString()
	refused := kept.send(p.t, p.f.Rig.Handler)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), word) {
		p.t.Errorf("seed %s, refused to the outsider while HIDDEN is public: %d %.400s, want a 409 that holds %s", what, refused.Code, refused.Body.String(), word)
		return
	}
	*p.kept = append(*p.kept, kept)
}

func (p sightPlanter) plantReasoning(hub apitest.ProjectFixture) {
	p.t.Helper()
	p.plantExternalLinks(hub)
	reasoned := p.plantReasoned()
	p.plantLenses(hub, reasoned)
	p.plantQuestions(reasoned)
	for _, kind := range []string{"", "issue", "ask", "decision_block"} {
		query := url.Values{"project": {apitest.SightHidden}}
		if kind != "" {
			query.Set("source_kind", kind)
		}
		p.call("GET /api/v1/related-checks", "/api/v1/related-checks", query)
		p.call("GET /api/v2/related-check-stats", "/api/v2/related-check-stats", query)
	}
}

func (p sightPlanter) plantDelivery(hub apitest.ProjectFixture) {
	p.t.Helper()
	p.plantStreamHistory()
	p.plantGuest()
	p.plantAdmission(hub)
	p.plantDeploy()
	p.plantWindow()
	apitest.OpenCIPass(p.t, p.tour.Database, uuid.NewString(), time.Minute)
}

func (p sightPlanter) as(login, method, path string, body any) *httptest.ResponseRecorder {
	p.t.Helper()
	return apitest.DispatchRequest(p.t, p.tour.Handler, method, path, body, login)
}

func (p sightPlanter) agent(method, path string, body map[string]any) *httptest.ResponseRecorder {
	p.t.Helper()
	if _, named := body["actor"]; !named {
		body["actor"] = map[string]any{"kind": "session", "id": p.f.HiddenSession}
	}
	return apitest.BearerRequest(p.t, p.tour.Handler, method, path, body)
}

func (p sightPlanter) signed(method, path string, body any) *httptest.ResponseRecorder {
	p.t.Helper()
	return p.f.ServeAgent(p.t, p.f.HiddenAgent, method, path, body, uuid.NewString())
}

func (p sightPlanter) verified(what, key string) {
	p.t.Helper()
	uploaded, wrote := p.wrote("the check that CI proves on "+what, p.as("alice", http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]any{"name": "verification.md", "content": sightCICheck}), http.StatusCreated)
	if wrote {
		p.settled(uploaded.Artifact.ID)
	}
}

func (p sightPlanter) wrote(what string, response *httptest.ResponseRecorder, status int, words ...string) (sightSeeded, bool) {
	p.t.Helper()
	var seeded sightSeeded
	if response.Code != status {
		p.t.Errorf("seed %s: %d %.600s, want %d; nothing holds %v now", what, response.Code, response.Body.String(), status, words)
		return seeded, false
	}
	if status == http.StatusNoContent {
		return seeded, true
	}
	if err := json.Unmarshal(response.Body.Bytes(), &seeded); err != nil {
		p.t.Errorf("seed %s: decode %.600s: %v", what, response.Body.String(), err)
		return seeded, false
	}
	return seeded, true
}

func (p sightPlanter) wroteResponse(what string, response *httptest.ResponseRecorder, status int) (*httptest.ResponseRecorder, bool) {
	p.t.Helper()
	if response.Code != status {
		p.t.Errorf("seed %s: %d %.400s, want %d", what, response.Code, response.Body.String(), status)
		return response, false
	}
	return response, true
}

func (p sightPlanter) exec(what, query string, args ...any) bool {
	p.t.Helper()
	var err error
	p.turn.apart(func() { _, err = p.tour.Database.Pool.Exec(context.Background(), query, args...) })
	if err != nil {
		p.t.Errorf("seed %s: %v", what, err)
		return false
	}
	return true
}

func (p sightPlanter) change(what, query string, args ...any) {
	p.t.Helper()
	var rows int64
	var err error
	p.turn.apart(func() {
		changed, failure := p.tour.Database.Pool.Exec(context.Background(), query, args...)
		rows, err = changed.RowsAffected(), failure
	})
	if err != nil || rows == 0 {
		p.t.Errorf("seed %s: %d rows changed, %v", what, rows, err)
	}
}

func (p sightPlanter) keep(kind string, ids ...string) {
	into := p.f.PlantedIDs
	if p.lane != nil {
		into = p.lane
	}
	for _, id := range ids {
		if id != "" {
			into[kind] = append(into[kind], id)
		}
	}
}

func (p sightPlanter) call(name, path string, query url.Values, sent ...string) {
	for _, values := range query {
		sent = append(sent, values...)
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{Target: target, Sent: sent})
}

func (p sightPlanter) callHandoff(issue, id string) {
	if id == "" {
		return
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		p.call("GET "+version+"/handoffs/{id}", version+"/handoffs/"+id, nil)
		p.call("GET "+version+"/issues/{key}/handoffs/bodies", version+"/issues/"+issue+"/handoffs/bodies", url.Values{"ids": {id}})
	}
}

func (p sightPlanter) issue(what string, words []string, body map[string]any) sightSeeded {
	p.t.Helper()
	body["force"] = true
	issue, _ := p.wrote(what, p.as("alice", http.MethodPost, "/api/v1/issues", body), http.StatusCreated, words...)
	if body["project"] == apitest.SightHidden {
		p.keep("issue", issue.Key)
	}
	return issue
}

func (p sightPlanter) inHidden(word, what string, body map[string]any) sightSeeded {
	p.t.Helper()
	body["project"] = apitest.SightHidden
	body["title"] = "A HIDDEN issue." + p.f.Plant(word, "the title of "+what, "an issue of HIDDEN")
	return p.issue(what, []string{word}, body)
}

func (p sightPlanter) ask(pattern string, query url.Values) {
	var sent []string
	for _, values := range query {
		sent = append(sent, values...)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		name := "GET " + version + pattern
		p.f.WalkCalls[name] = append(p.f.WalkCalls[name], apitest.SightCall{Target: version + pattern + "?" + query.Encode(), Sent: sent})
	}
}
