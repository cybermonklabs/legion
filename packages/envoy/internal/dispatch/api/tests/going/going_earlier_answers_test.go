//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnEarlierAnswerIsGivenOnlyWhileItsPersonMayReadAllItWasMadeFrom(t *testing.T) {
	t.Parallel()
	listing := &apitest.ScriptedDecisions{Yes: []string{"listing", "table"},
		Picks: map[string]string{"scope": "all", "group": "project", "shape": "table", "status": "any", "assignee": "any", "label": "any"}}
	created := func(t *testing.T, w testserver.CommandWitness, path string, body map[string]any) string {
		t.Helper()
		res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, path, body, "")
		apitest.RequireCommandStatus(t, "write on "+path, res, http.StatusCreated)
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, res).ID
	}
	vaultIssue := func(t *testing.T, w testserver.CommandWitness) string {
		return testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	}
	loseVault := func(t *testing.T, w testserver.CommandWitness, _ string) {
		w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	}
	regainVault := func(t *testing.T, w testserver.CommandWitness, _ string) {
		w.SetVisibility(t, "VAULT", model.ProjectPublic, apitest.CommandWitnessAlice)
	}
	remove := func(path string) func(*testing.T, testserver.CommandWitness, string) {
		return func(t *testing.T, w testserver.CommandWitness, id string) {
			if res := apitest.DispatchRequest(t, w.Alice, http.MethodDelete, path+id, nil, ""); res.Code/100 != 2 {
				t.Fatalf("delete %s%s: HTTP %d %s", path, id, res.Code, res.Body)
			}
		}
	}
	for _, tc := range []struct {
		name, words  string
		decisions    *apitest.ScriptedDecisions
		seed         func(*testing.T, testserver.CommandWitness) string
		lose, regain func(*testing.T, testserver.CommandWitness, string)
		toldOf       bool
	}{
		{name: "an issue it named", words: "what is VAULT-1 about", decisions: &apitest.ScriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault, toldOf: true},
		{name: "a search", words: "harbour code east gate", decisions: &apitest.ScriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault, toldOf: true},
		{name: "a list", words: "how many issues does each project have", decisions: listing, seed: vaultIssue, lose: loseVault, regain: regainVault, toldOf: true},
		{name: "a comment, deleted since", words: "what is FERRY-1 about", decisions: &apitest.ScriptedDecisions{},
			seed: func(t *testing.T, w testserver.CommandWitness) string {
				return created(t, w, "/api/v1/issues/FERRY-1/comments", map[string]any{"body": "The harbour code is " + apitest.HarbourCode})
			}, lose: remove("/api/v1/comments/")},
		{name: "a message, deleted since", words: "what is FERRY-1 about", decisions: &apitest.ScriptedDecisions{},
			seed: func(t *testing.T, w testserver.CommandWitness) string {
				return created(t, w, "/api/v1/issues/FERRY-1/messages", map[string]any{"body": "The harbour code is " + apitest.HarbourCode})
			}, lose: remove("/api/v1/messages/")},
		{name: "a document, deleted since", words: "what is FERRY-1 about", decisions: &apitest.ScriptedDecisions{},
			seed: func(t *testing.T, w testserver.CommandWitness) string {
				up := apitest.MultipartRequest(t, w.Alice, "/api/v1/issues/FERRY-1/artifacts", map[string]string{"name": "gate.txt"}, "gate.txt", "text/plain", []byte("The harbour code is "+apitest.HarbourCode), "")
				apitest.RequireCommandStatus(t, "attach a document", up, http.StatusCreated)
				return apitest.DecodeBody[struct {
					Artifact struct {
						ID string `json:"id"`
					} `json:"artifact"`
				}](t, up).Artifact.ID
			}, lose: func(t *testing.T, w testserver.CommandWitness, id string) {
				apitest.SeedExec(t, w.Db, "delete the document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind": "user", "id": "alice"}')`, id)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			seeded := tc.seed(t, w)
			c := w.Converse(t, w.Bob)
			if input := c.Ask(t, tc.words, apitest.HarbourAnswer, tc.decisions); !strings.Contains(input, apitest.HarbourCode) {
				t.Fatalf("the first answer was not made from %s, so this reading sees nothing:\n%s", tc.name, input)
			}
			c.RequireEarlierAnswer(t, "while bob may read it", true)
			tc.lose(t, w, seeded)
			if tc.toldOf {
				requireFollowUpRefused(t, w, w.Bob, c.Last, "after bob lost VAULT, which the conversation was told of", apitest.HarbourCode, "VAULT")
			} else {
				c.RequireEarlierAnswer(t, "after bob lost it", false)
			}
			if tc.regain != nil {
				tc.regain(t, w, seeded)
				c.RequireEarlierAnswer(t, "after bob got it back", true)
			}
		})
	}
}

func TestAnAnswerLeftOutOnceStaysOutForTheWholeConversation(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	c := w.Converse(t, w.Bob)
	var decided struct {
		sync.Mutex
		bodies []string
	}
	deciding := func() *apitest.ScriptedDecisions {
		decided.Lock()
		defer decided.Unlock()
		decided.bodies = nil
		return &apitest.ScriptedDecisions{Seen: func(body []byte) {
			decided.Lock()
			defer decided.Unlock()
			decided.bodies = append(decided.bodies, string(body))
		}}
	}
	decisionInput := func() (int, string) {
		decided.Lock()
		defer decided.Unlock()
		return len(decided.bodies), strings.Join(decided.bodies, "\n")
	}
	notes := func() string {
		var kept string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(note, E'\n'), '') from going_run_steps where run_id = $1::uuid`, c.Last).Scan(&kept); err != nil {
			t.Fatal(err)
		}
		return kept
	}
	c.Ask(t, "harbour code east gate", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	const again = "As I said, it is " + apitest.HarbourCode + "."
	if input := c.Ask(t, "say that again", again, deciding()); !strings.Contains(input, apitest.HarbourAnswer) {
		t.Fatalf("the second question was not given the first answer:\n%s", input)
	}
	if calls, input := decisionInput(); !strings.Contains(input, apitest.HarbourCode) {
		t.Fatalf("control: while bob may read the project, the second question's %d decision calls were not given the first answer:\n%s", calls, input)
	}
	t.Logf("the second question keeps the notes:\n%s", notes())
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	for turn := 3; turn <= 11; turn++ {
		requireFollowUpRefused(t, w, w.Bob, c.Last, "question "+strconv.Itoa(turn)+" follows up a conversation that was given what bob lost before question 3",
			apitest.HarbourCode, "VAULT", "Harbour code")
	}
}

func TestATokenFollowsUpNoRunThatItMayNotRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Alice)
	c.Ask(t, "harbour code east gate", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	c.RequireEarlierAnswer(t, "from alice's browser", true)
	before := apitest.CountRows(t, w.Db, `select count(*) from going_runs`)
	res := apitest.DispatchRequest(t, w.TokenFor(t, apitest.CommandWitnessProject), http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: "and who wrote it", Line: "ask", Continues: c.Last}, "")
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), "GOING_RUN_NOT_FOUND") || strings.Contains(res.Body.String(), apitest.HarbourCode) {
		t.Errorf("a token for %s alone follows up alice's run: %d %s, want 404 GOING_RUN_NOT_FOUND", apitest.CommandWitnessProject, res.Code, res.Body)
	}
	if after := apitest.CountRows(t, w.Db, `select count(*) from going_runs`); after != before {
		t.Errorf("%d runs began for a token that may not read the run it follows", after-before)
	}
}

func TestEveryReadOfTheCommandBarSaysWhatItsAnswersAreMadeFrom(t *testing.T) {
	t.Parallel()
	deploymentWide := map[string]bool{
		"/api/v2/me": true,
	}
	sources := api.GoingReadSourcesForTest()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	mounts := catalogue.Mounts()
	bound := 0
	for _, route := range served {
		if route.Method != http.MethodGet || !mounts[[2]string{route.Method, route.Pattern}] {
			continue
		}
		bound++
		rows, listed := sources[route.Pattern]
		open := route.Sight == core.SightUntilPrivateForTest || route.Sight == core.SightOpenOnlyForTest
		wide := deploymentWide[route.Pattern] || route.Sight == core.SightDeploymentForTest
		derived, decided := apiMoveGoing.GoingReadRowsOfForTest(route)
		hand, byHand := apiMoveGoing.GoingReadSourcesByHandForTest[route.Pattern]
		switch {
		case !listed:
			t.Errorf("the command bar reads %s, and neither its declaration nor goingReadSourcesByHand says what an answer from it is made from", route.Pattern)
		case byHand && decided && hand == derived:
			t.Errorf("goingReadSourcesByHand repeats what the declaration of %s says", route.Pattern)
		case core.GoingReadRowsNothingForTest(&rows) && !wide:
			t.Errorf("%s answers rows of its own caller, so an answer from it is made from them and not from nothing", route.Pattern)
		case !core.GoingReadRowsNothingForTest(&rows) && wide:
			t.Errorf("%s answers the same rows to every caller, so an answer from it should be made from nothing", route.Pattern)
		case core.GoingReadRowsUnheldForTest(&rows) != (route.Sight == core.SightUntilPrivateForTest):
			t.Errorf("%s is %s and its rows say unheld = %t", route.Pattern, route.Sight, core.GoingReadRowsUnheldForTest(&rows))
		case core.GoingReadRowsOpenForTest(&rows) != open:
			t.Errorf("%s is %s, which answers a restricted member %t, and its rows say open = %t", route.Pattern, route.Sight, !open, core.GoingReadRowsOpenForTest(&rows))
		}
	}
	for pattern := range deploymentWide {
		if _, listed := sources[pattern]; !listed {
			t.Errorf("%s is named as a deployment-wide read, and the command bar reads no such route", pattern)
		}
	}
	if bound != len(sources) {
		t.Errorf("the command bar reads %d routes and goingReadSources lists %d", bound, len(sources))
	}
}

func TestAReadIsMadeFromWhatItsDeclarationNames(t *testing.T) {
	t.Parallel()
	routes := make(map[string]core.ApiRoute)
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method == http.MethodGet {
			routes[route.Pattern] = route
		}
	}
	for pattern, want := range map[string]core.GoingReadRowsFieldsForTest{
		"/api/v2/artifacts/{id}/comments":          {Item: apiMoveGoing.SourceDocumentForTest, Kind: apiMoveGoing.SourceCommentForTest, Id: "id"},
		"/api/v2/issues/{key}/asks":                {Kind: apiMoveGoing.SourceAskForTest, Replies: apiMoveGoing.SourceCommentForTest, Id: "id"},
		"/api/v2/agents/{session_id}/messages":     {Kind: apiMoveGoing.SourceMessageForTest, Id: "id", Open: true},
		"/api/v2/agents":                           {Kind: apiMoveGoing.SourceSessionForTest, Id: "session_id", Open: true},
		"/api/v2/agents/states":                    {Kind: apiMoveGoing.SourceSessionForTest, Id: "session_id", Open: true},
		"/api/v2/agents/pods":                      {Kind: apiMoveGoing.SourceSessionForTest, Id: "session_id", Open: true},
		"/api/v2/known-sessions":                   {Kind: apiMoveGoing.SourceSessionForTest, Id: "session_id", Open: true},
		"/api/v2/me/inbox":                         {Id: "id", Open: true, Own: true},
		"/api/v2/me/definitions":                   {Id: "id", Own: true},
		"/api/v2/members":                          {Id: "email", Open: true},
		"/api/v2/search-records":                   {Id: "id"},
		"/api/v2/issues/{key}/events":              {Events: true, Id: "id"},
		"/api/v2/limit-set":                        {Nothing: true},
		"/api/v2/settings/text-model":              {Nothing: true},
		"/api/v2/comments/{id}/corrections":        {Item: apiMoveGoing.SourceCommentForTest, Id: "id"},
		"/api/v2/projects/{key}/legion/board":      {Id: "id"},
		"/api/v2/artifacts/{id}/versions/{number}": {Item: apiMoveGoing.SourceDocumentForTest, Id: "number"},
	} {
		route, declared := routes[pattern]
		if !declared {
			t.Errorf("no GET %s is declared", pattern)
			continue
		}
		if got, decided := apiMoveGoing.GoingReadRowsOfForTest(route); !decided || got != *core.NewGoingReadRowsForTest(want) {
			t.Errorf("%s: its declaration says %+v (decided %t), want %+v", pattern, got, decided, want)
		}
	}
	for _, undecided := range []core.ApiRoute{
		{RouteRow: core.RouteRow{Pattern: "/api/v2/results/{id}", Sight: core.SightPath, ProjectOf: core.ProjectPathResult, Kind: core.KindItem}},
		{RouteRow: core.RouteRow{Pattern: "/api/v2/stamps", Sight: core.SightFiltered, Kind: core.KindSingleton}},
		{RouteRow: core.RouteRow{Pattern: "/api/v2/files", Sight: core.SightFiltered, Kind: core.KindBytes}},
		{RouteRow: core.RouteRow{Pattern: "/api/v2/unclassed", Sight: core.SightUnset, Kind: core.KindCollection}},
	} {
		if rows, decided := apiMoveGoing.GoingReadRowsOfForTest(undecided); decided {
			t.Errorf("%s decides its sources as %+v, want a row by hand", undecided.Pattern, rows)
		}
	}
}

func TestAReadSaysWhatAnAnswerFromItIsMadeFrom(t *testing.T) {
	t.Parallel()
	const one, two = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	for _, tc := range []struct {
		name, pattern, path, body, want string
		everyProject                    bool
	}{
		{name: "an issue and what it names", pattern: "/api/v2/issues/{key}", path: "/api/v2/issues/FERRY-1",
			body: `{"key":"FERRY-1","title":"SHOAL-9","parent":"VAULT-1","blocked_by":["REEF-2"]}`, want: `{"project":["FERRY","VAULT"]}`},
		{name: "a page of a list", pattern: "/api/v2/issues", path: "/api/v2/issues?limit=1",
			body: `{"items":[{"key":"FERRY-1"}],"total":37}`, want: `{"project":["FERRY"]}`, everyProject: true},
		{name: "a count of one project", pattern: "/api/v2/issues", path: "/api/v2/issues?limit=1&project=VAULT",
			body: `{"items":[],"total":37}`, want: `{"project":["VAULT"]}`},
		{name: "a project that holds nothing", pattern: "/api/v2/issues", path: "/api/v2/issues?project=VAULT",
			body: `{"items":[],"total":0}`, want: `{}`},
		{name: "a search", pattern: "/api/v2/search-results", path: "/api/v2/search-results?q=gate",
			body: `{"items":[{"kind":"document","id":"` + one + `","owner":{"kind":"document","project":"REEF"}},{"kind":"comment","id":"` + two + `","owner":{"key":"FERRY-1"}}]}`,
			want: `{"artifact":["` + one + `"],"comment":["` + two + `"],"project":["FERRY","REEF"]}`},
		{name: "a thread", pattern: "/api/v2/issues/{key}/messages", path: "/api/v2/issues/FERRY-1/messages",
			body: `{"items":[{"id":"` + one + `","replies":[{"id":"` + two + `"}]}],"total":1}`, want: `{"message":["` + one + `","` + two + `"],"project":["FERRY"]}`},
		{name: "events, one of a comment deleted before the read", pattern: "/api/v2/issues/{key}/events", path: "/api/v2/issues/FERRY-1/events",
			body: `{"items":[{"type":"comment.created","payload":{"id":"` + one + `","body":"Tides"}},{"type":"comment.created","payload":{"id":"` + two + `","deleted_at":"2026-11-02T09:00:00Z"}},{"type":"comment.deleted","payload":{"id":"` + two + `","deleted_at":"2026-11-02T09:00:00Z"}}]}`,
			want: `{"comment":["` + one + `"],"project":["FERRY"]}`},
		{name: "the list of people", pattern: "/api/v2/users", path: "/api/v2/users", body: `{"items":[{"login":"ana@example.com","name":"Ana"}],"total":1}`, want: `{"open":["/api/v2/users"]}`},
		{name: "counts by project", pattern: "/api/v2/priorities", path: "/api/v2/priorities",
			body: `{"items":[],"total":0,"work_under_no_priority":{"by_project":{"VAULT":3}}}`, want: `{"open":["/api/v2/priorities"],"project":["VAULT"]}`},
		{name: "the text of a file", pattern: "/api/v2/artifacts/{id}/versions/{number}", path: "/api/v2/artifacts/" + one + "/versions/1",
			body: `The harbour code is 4242`, want: `{"artifact":["` + one + `"]}`},
		{name: "a route that the list does not name", pattern: "/api/v2/nowhere", path: "/api/v2/nowhere", body: `{}`, want: `{"unknown":["/api/v2/nowhere"]}`},
		{name: "the comments of a document", pattern: "/api/v2/artifacts/{id}/comments", path: "/api/v2/artifacts/" + one + "/comments",
			body: `{"items":[{"id":"` + two + `","body":"Tides"}],"total":1}`, want: `{"artifact":["` + one + `"],"comment":["` + two + `"]}`},
		{name: "a key that names no issue or project", pattern: "/api/v2/request-keys/{key}/received", path: "/api/v2/request-keys/VAULT-1/received",
			body: `{"received":true}`, want: `{}`},
		{name: "the issue a query names", pattern: "/api/v2/ci-verification", path: "/api/v2/ci-verification?issue=VAULT-1&owner=acme&repo=widgets&number=7&sha=" + strings.Repeat("a", 40),
			body: `{"verified_rev":"1","verified_stream":"2"}`, want: `{"project":["VAULT"]}`},
		{name: "a query that names no issue", pattern: "/api/v2/ci-verification", path: "/api/v2/ci-verification?issue=vault",
			body: `{"verified_rev":"1","verified_stream":"2"}`, want: `{"unknown":["/api/v2/ci-verification"]}`},
		{name: "a session's messages", pattern: "/api/v2/agents/{session_id}/messages", path: "/api/v2/agents/legion-ferry-1/messages",
			body: `{"items":[{"id":"` + one + `"}],"total":1}`, want: `{"message":["` + one + `"],"open":["/api/v2/agents/{session_id}/messages"],"session":["legion-ferry-1"]}`},
		{name: "a deployment-wide read", pattern: "/api/v2/limit-set", path: "/api/v2/limit-set", body: `{"project":"VAULT"}`, want: `{}`},
		{name: "the links to a block, which a document and a comment hold", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1%2Fspec%23b-abcdefgh",
			body: `{"node":{"kind":"block","id":"b-abcdefgh","project":"FERRY","text":"The harbour code is 4242.","parent":{"kind":"artifact","id":"` + one + `"}},` +
				`"items":[{"kind":"mentions","direction":"in","node":{"kind":"comment_block","id":"b-ijklmnop","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"artifact":["` + one + `"],"comment":["` + two + `"],"open":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "linked nodes of kinds the reader of sources does not know, or whose holder the answer leaves out", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"links","node":{"kind":"widget","id":"w1"}},{"kind":"links","node":{"kind":"role","id":"reviewer"}},` +
				`{"kind":"constrained_by","node":{"kind":"constraint","id":"` + one + `","parent":null}}],"total":3}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY"],"unknown":["constraint","role","widget"]}`},
		{name: "linked nodes held by what the answer carries beside them", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"constrained_by","node":{"kind":"constraint","id":"` + one + `","project":"VAULT"}},` +
				`{"kind":"part_of","node":{"kind":"component","id":"HARBOUR/quay","project":"HARBOUR","parent":{"kind":"component","id":"DOCK/pier"}}},` +
				`{"kind":"part_of","node":{"kind":"lens","id":"` + two + `","parent":{"kind":"artifact","id":"` + one + `"}}}],"total":3}`,
			want: `{"artifact":["` + one + `"],"open":["/api/v2/references"],"project":["DOCK","FERRY","HARBOUR","VAULT"]}`},
		{name: "a linked person, a session's page and a lens kind", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"person","id":"carol@d.example"}},{"kind":"links","node":{"kind":"page","id":"session/legion-ferry-1"}},` +
				`{"kind":"links","node":{"kind":"page","id":"role/reviewer"}},{"kind":"kind","node":{"kind":"lens_kind","id":"trade-off"}}],"total":4}`,
			want: `{"open":["/api/v2/references"],"person":["carol@d.example"],"project":["FERRY"],"session":["legion-ferry-1"],"unknown":["page"]}`},
		{name: "blocks that name no holder but their address", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","block":{"kind":"block","id":"VAULT-2/spec#x","parent":null}},{"kind":"mentions","block":{"kind":"block","id":"notes#y"}}],"total":2}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY","VAULT"],"unknown":["block"]}`},
		{name: "a linked node deleted before the read", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"comment_block","id":"b-x","deleted_at":"2026-11-02T09:00:00Z","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"open":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "the documents an ask names", pattern: "/api/v2/asks/{id}", path: "/api/v2/asks/" + one,
			body: `{"id":"` + one + `","scope_artifact_id":"` + two + `","block_artifact":{"id":"33333333-3333-4333-8333-333333333333","slug":"spec"},"question_document":"44444444-4444-4444-8444-444444444444"}`,
			want: `{"artifact":["22222222-2222-4222-8222-222222222222","33333333-3333-4333-8333-333333333333","44444444-4444-4444-8444-444444444444"],"ask":["` + one + `"]}`},
	} {
		sources := make(apiMoveGoing.GoingSourcesForTest)
		everyProject := apiMoveGoing.GoingSourcesReadFromForTest(sources, api.GoingReadSourcesForTest(), tc.pattern, tc.path, []byte(tc.body))
		if got, err := json.Marshal(sources); err != nil || string(got) != tc.want || everyProject != tc.everyProject {
			t.Errorf("%s: made from %s, every project %t (%v), want %s, %t", tc.name, got, everyProject, err, tc.want, tc.everyProject)
		}
	}
}

func TestAnAnswerFromAListThatIsOpenToAllIsKeptWithoutTheProjectItsReaderNeverSaw(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	apitest.SeedExec(t, w.Db, "work in both projects", `update issues set status = 'in_progress'`)
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "which work is under no priority", Line: "ask"})
	agent, listener := testserver.AgentOf(w.Server, ctx)
	claim, refusal := apiMoveGoing.AgentListenerClaimForTest(listener, ctx, agentwire.ClaimRequest{Instance: "open-list-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	read, err := goingagent.NewWork(agent, *claim.Run).Question().Get(ctx, "Read the priorities", "/api/v2/priorities")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(read.Body), "VAULT") || !strings.Contains(string(read.Body), apitest.CommandWitnessProject) {
		t.Fatalf("GET /api/v2/priorities reaches bob, who is on no list of private VAULT, as %s: want the work of %s and no word of VAULT", read.Body, apitest.CommandWitnessProject)
	}
	sights, err := api.ServerGoingRunSightsForTest(w.Server, ctx, model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}, []string{claim.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	if sight := sights[claim.Run.ID]; !apiMoveGoing.GoingRunSightListedForTest(&sight) || apiMoveGoing.GoingRunSightHiddenForTest(&sight) || !apiMoveGoing.GoingRunSightMadeFromForTest(&sight)[*apiMoveGoing.NewGoingSourceForTest(apiMoveGoing.GoingSourceFieldsForTest{Kind: apiMoveGoing.SourceProjectForTest, Id: apitest.CommandWitnessProject})] {
		t.Fatalf("the run is seen as %+v, want a list that names %s and hides nothing", sight, apitest.CommandWitnessProject)
	}
}

// TestWhatAPlanLeftOutReachesTheNextPlanOnlyWhileItsTurnMayBeGiven: the steps in which the bar told
// the person what a turn's plan left out (question.LeftOut) reach the planner of the next turn, the
// oldest first, at most goingEarlierTurns of them and at most contracts.GoingWordsMax UTF-16 units in
// all, a line past a bound left out whole. Such a line can name an item, so once the person may no
// longer read what the turn was made from, its lines are withheld with its reply, also where the turn
// gave no reply, as a plan's turn does.
func TestWhatAPlanLeftOutReachesTheNextPlanOnlyWhileItsTurnMayBeGiven(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/FERRY-1/comments", map[string]any{"body": "The harbour code is " + apitest.HarbourCode}, "")
	apitest.RequireCommandStatus(t, "comment on FERRY-1", res, http.StatusCreated)
	comment := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, res).ID
	c := w.Converse(t, w.Bob)
	if input := c.Ask(t, "what is FERRY-1 about", apitest.HarbourAnswer, &apitest.ScriptedDecisions{}); !strings.Contains(input, apitest.HarbourCode) {
		t.Fatalf("the first turn was not made from the comment, so this test sees nothing:\n%s", input)
	}
	first := c.Last
	apitest.SeedExec(t, w.Db, "make the first turn a change", `update going_runs set line = 'do' where id = $1::uuid`, first)
	apitest.SeedExec(t, w.Db, "take the first turn's reply out, as a plan's turn gives none", `delete from going_run_events where run_id = $1::uuid and name = 'reply'`, first)
	lines := make([]string, apiMoveGoing.ChangeEarlierTurnsForTest+1)
	for at := range lines {
		lines[at] = question.LeftOut + "“tell Ana that the gate opens at " + strconv.Itoa(at) + " o'clock”. Say so if you want it too."
	}
	lines[1] = question.LeftOut + strings.Repeat("x", contracts.GoingWordsMax)
	for at, line := range lines {
		apitest.SeedExec(t, w.Db, "save a line of what the plan left out", `insert into going_run_steps (run_id, step, kind, body, note)
			values ($1::uuid, $2, $3, '{}', $4)`, first, 1000+at, agentwire.StepModel, line)
	}
	planned := func(words string) string {
		shown := &apitest.ShownStates{}
		c.Plan(t, words, &apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}, Shown: shown})
		return shown.All()
	}
	states := planned("yes, that too")
	for at, line := range lines {
		if want := at != 1 && at < apiMoveGoing.ChangeEarlierTurnsForTest; strings.Contains(states, line) != want {
			t.Errorf("while bob may read the comment, line %d reached the next plan: %t, want %t", at, !want, want)
		}
	}
	if t.Failed() {
		t.Fatalf("the next plan's model read:\n%s", states)
	}
	if res := apitest.DispatchRequest(t, w.Alice, http.MethodDelete, "/api/v1/comments/"+comment, nil, ""); res.Code/100 != 2 {
		t.Fatalf("delete the comment: HTTP %d %s", res.Code, res.Body)
	}
	states = planned("and the rest")
	for at, line := range lines {
		if strings.Contains(states, line) {
			t.Errorf("after the comment was deleted, line %d of the first turn still reached a plan:\n%s", at, states)
		}
	}
	if !strings.Contains(states, "and the rest") {
		t.Fatalf("control: the plan after the deletion read none of its own words, so it shows nothing:\n%s", states)
	}
}
