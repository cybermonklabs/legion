//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	}{
		{name: "an issue it named", words: "what is VAULT-1 about", decisions: &apitest.ScriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault},
		{name: "a search", words: "harbour code east gate", decisions: &apitest.ScriptedDecisions{}, seed: vaultIssue, lose: loseVault, regain: regainVault},
		{name: "a list", words: "how many issues does each project have", decisions: listing, seed: vaultIssue, lose: loseVault, regain: regainVault},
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
			c.RequireEarlierAnswer(t, "after bob lost it", false)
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
	c.Ask(t, "harbour code east gate", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	const again = "As I said, it is " + apitest.HarbourCode + "."
	if input := c.Ask(t, "say that again", again, &apitest.ScriptedDecisions{}); !strings.Contains(input, apitest.HarbourAnswer) {
		t.Fatalf("the second question was not given the first answer:\n%s", input)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	const after = "The winter timetable is on its way."
	for turn := 3; turn <= 11; turn++ {
		input := c.Ask(t, "what is FERRY-1 about", after, &apitest.ScriptedDecisions{})
		if strings.Contains(input, apitest.HarbourCode) {
			t.Fatalf("question %d of the conversation was given what bob lost before question 3:\n%s", turn, input)
		}
		if turn > 3 && !strings.Contains(input, after) {
			t.Fatalf("question %d was not given the answer to question %d, which bob may read whole:\n%s", turn, turn-1, input)
		}
	}
}

func TestAFollowUpThroughATokenIsGivenOnlyWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	c := w.Converse(t, w.Alice)
	c.Ask(t, "harbour code east gate", apitest.HarbourAnswer, &apitest.ScriptedDecisions{})
	c.RequireEarlierAnswer(t, "from alice's browser", true)
	c.As = w.TokenFor(t, apitest.CommandWitnessProject)
	c.RequireEarlierAnswer(t, "through a token for "+apitest.CommandWitnessProject+" alone", false)
}

func TestEveryReadOfTheCommandBarSaysWhatItsAnswersAreMadeFrom(t *testing.T) {
	t.Parallel()
	// Every read whose answer is the same for each caller that it serves, so that an answer from
	// it is made from no row. A route that keeps its rows to its caller, whatever its sight, is
	// made from those rows and belongs in none of this list. The value says whether the route
	// refuses a restricted member, so that a member who becomes one loses the whole list.
	deploymentWide := map[string]bool{
		"/api/v1/whoami": false,
		"/api/v2/me":     false,
		"/api/v1/limits": false,
		"/api/v1/people": true,
	}
	bound := 0
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method != http.MethodGet || !api.GoingAgentReadRouteForTest(route.Pattern) {
			continue
		}
		bound++
		rows, listed := core.GoingReadSourcesForTest[route.Pattern]
		open := route.Sight == core.SightUntilPrivateForTest
		fullMembers, wide := deploymentWide[route.Pattern]
		switch {
		case !listed:
			t.Errorf("the command bar reads %s, and goingReadSources does not say what an answer from it is made from", route.Pattern)
		case core.GoingReadRowsNothingForTest(&rows) && !wide:
			t.Errorf("%s answers rows of its own caller, so an answer from it is made from them and not from nothing", route.Pattern)
		case !core.GoingReadRowsNothingForTest(&rows) && wide:
			t.Errorf("%s answers the same rows to every caller, so goingReadSources should say an answer from it is made from nothing", route.Pattern)
		case wide && fullMembers != open:
			t.Errorf("%s is %s and this test says that only full members read it = %t", route.Pattern, route.Sight, fullMembers)
		case core.GoingReadRowsUnheldForTest(&rows) != open:
			t.Errorf("%s is %s and goingReadSources says unheld = %t", route.Pattern, route.Sight, core.GoingReadRowsUnheldForTest(&rows))
		}
	}
	for pattern := range deploymentWide {
		if _, listed := core.GoingReadSourcesForTest[pattern]; !listed {
			t.Errorf("%s is named as a deployment-wide read, and the command bar reads no such route", pattern)
		}
	}
	if bound != len(core.GoingReadSourcesForTest) {
		t.Errorf("the command bar reads %d routes and goingReadSources lists %d", bound, len(core.GoingReadSourcesForTest))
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
		{name: "the list of people", pattern: "/api/v1/people", path: "/api/v1/people", body: `[{"name":"Ana","email":"ana@example.com"}]`, want: `{"open_list":["/api/v1/people"]}`},
		{name: "counts by project", pattern: "/api/v2/priorities", path: "/api/v2/priorities",
			body: `{"items":[],"total":0,"work_under_no_priority":{"by_project":{"VAULT":3}}}`, want: `{"open_list":["/api/v2/priorities"],"project":["VAULT"]}`},
		{name: "the text of a file", pattern: "/api/v2/artifacts/{id}/versions/{number}", path: "/api/v2/artifacts/" + one + "/versions/1",
			body: `The harbour code is 4242`, want: `{"artifact":["` + one + `"]}`},
		{name: "a route that the list does not name", pattern: "/api/v2/nowhere", path: "/api/v2/nowhere", body: `{}`, want: `{"unknown":["/api/v2/nowhere"]}`},
		{name: "the links to a block, which a document and a comment hold", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1%2Fspec%23b-abcdefgh",
			body: `{"node":{"kind":"block","id":"b-abcdefgh","project":"FERRY","text":"The harbour code is 4242.","parent":{"kind":"artifact","id":"` + one + `"}},` +
				`"items":[{"kind":"mentions","direction":"in","node":{"kind":"comment_block","id":"b-ijklmnop","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"artifact":["` + one + `"],"comment":["` + two + `"],"open_list":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "a linked node of a kind the reader of sources does not know", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"constrained_by","node":{"kind":"constraint","id":"FERRY/c1","parent":null}}],"total":1}`,
			want: `{"open_list":["/api/v2/references"],"project":["FERRY"],"unknown":["constraint"]}`},
		{name: "blocks that name no holder but their address", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","block":{"kind":"block","id":"VAULT-2/spec#x","parent":null}},{"kind":"mentions","block":{"kind":"block","id":"notes#y"}}],"total":2}`,
			want: `{"open_list":["/api/v2/references"],"project":["FERRY","VAULT"],"unknown":["block"]}`},
		{name: "a linked node deleted before the read", pattern: "/api/v2/references", path: "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
			body: `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"comment_block","id":"b-x","deleted_at":"2026-11-02T09:00:00Z","parent":{"kind":"comment","id":"` + two + `"}}}],"total":1}`,
			want: `{"open_list":["/api/v2/references"],"project":["FERRY"]}`},
		{name: "the documents an ask names", pattern: "/api/v2/asks", path: "/api/v2/asks",
			body: `{"items":[{"id":"` + one + `","scope_artifact_id":"` + two + `","block_artifact":{"id":"33333333-3333-4333-8333-333333333333","slug":"spec"},"question_document":"44444444-4444-4444-8444-444444444444"}],"total":1}`,
			want: `{"artifact":["22222222-2222-4222-8222-222222222222","33333333-3333-4333-8333-333333333333","44444444-4444-4444-8444-444444444444"],"ask":["` + one + `"],"open_list":["/api/v2/asks"]}`},
	} {
		sources := make(core.GoingSourcesForTest)
		everyProject := core.GoingSourcesReadFromForTest(sources, tc.pattern, tc.path, []byte(tc.body))
		if got, err := json.Marshal(sources); err != nil || string(got) != tc.want || everyProject != tc.everyProject {
			t.Errorf("%s: made from %s, every project %t (%v), want %s, %t", tc.name, got, everyProject, err, tc.want, tc.everyProject)
		}
	}
}

func TestAnAnswerFromAListThatIsOpenToAllIsKeptThoughItNamesAProjectItsReaderNeverSaw(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	apitest.SeedExec(t, w.Db, "work in both projects", `update issues set status = 'in_progress'`)
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	testserver.StartBarRun(t, w.Bob, api.GoingRunInputForTest{Words: "which work is under no priority", Line: "ask"})
	planner := core.ServerChangePlannerForTest(w.Server.Server, ctx)
	claim, refusal := core.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "open-list-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	read, err := (*core.NewQuestionWorkForTest(core.QuestionWorkFieldsForTest{ChangeWork: core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})})).Get(ctx, "Read the priorities", "/api/v2/priorities")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(read.Body), "VAULT") {
		t.Fatalf("GET /api/v2/priorities names no project that bob does not see, so goingReadSources must hold it and this test can go: %s", read.Body)
	}
	sights, err := api.ServerGoingRunSightsForTest(w.Server, ctx, model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}, []string{claim.Run.ID})
	if err != nil {
		t.Fatal(err)
	}
	if sight := sights[claim.Run.ID]; !core.GoingRunSightListedForTest(&sight) || core.GoingRunSightHiddenForTest(&sight) || !core.GoingRunSightMadeFromForTest(&sight)[*core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: core.SourceProjectForTest, Id: apitest.CommandWitnessProject})] {
		t.Fatalf("the run is seen as %+v, want a list that names %s and hides nothing", sight, apitest.CommandWitnessProject)
	}
}

func TestAnAnswerFromAnOpenListThatLinksANodeOfAnUnknownKindIsWithheld(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	var listener *core.AgentListener
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(a *core.AgentListener) { listener = a })
	reader := model.Actor{Kind: "user", ID: apitest.CommandWitnessBob, Credential: core.PersonCredentialForTest, Proven: true}
	work := core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: listener})
	before, err := api.ServerViewerOfForTest(w.Server, t.Context(), reader)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"node":{"kind":"issue","id":"FERRY-1"},"items":[{"kind":"mentions","node":{"kind":"issue","id":"VAULT-1"}},` +
		`{"kind":"constrained_by","node":{"kind":"future_kind","id":"future-1"}}],"total":2}`
	if err := core.ChangeWorkRecordReadForTest(work, t.Context(), reader, before, "/api/v2/references?to=dispatch%3A%2F%2FFERRY-1",
		agentwire.CallAnswer{Status: http.StatusOK, Body: []byte(body)}); err != nil {
		t.Fatal(err)
	}
	all := core.GoingSourceListAllForTest(core.ChangeWorkSourcesForTest(work))
	made, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	if string(made) != `{"issue":["FERRY-1"],"open_list":["/api/v2/references"],"project":["FERRY"],"unknown":["future_kind"]}` {
		t.Errorf("the answer is made from %s, want FERRY and the node of an unknown kind, and not VAULT, which bob never saw", made)
	}
	lost, err := api.ServerHiddenSourcesForTest(w.Server, t.Context(), reader, all)
	if err != nil {
		t.Fatal(err)
	}
	if !lost[*core.NewGoingSourceForTest(core.GoingSourceFieldsForTest{Kind: core.SourceUnknownForTest, Id: "future_kind"})] {
		t.Errorf("an answer made from a node of a kind Dispatch does not know is shown to bob: hidden %v", lost)
	}
}
