//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	sightWindowRepo  = "acme/hidden"
	sightUUIDSession = "01a0e090-4848-7473-acc5-0000000d15ea"
)

const (
	sightHiddenRepo = "acme/planted110repo"
	sightCICheck    = `:::check{#proven negative_control="A build whose server does not build." ci_check="` + apitest.CiCheckRun + `"}` + "\nThe server builds at the head.\n:::\n"
)

func (p sightPlanter) plantNearCopy() {
	p.t.Helper()
	title := "Astrolabe calibration drifts after a reseat in HIDDEN" +
		p.f.Plant("planted06neartitle", "the title of a refused near copy, and the first title of the issue it repeats", "near_copy_checks")
	spec := apitest.DuplicateSpecAstrolabe +
		p.f.Plant("planted06nearspec", "the spec of a refused near copy, and of the issue it repeats", "near_copy_checks")
	words := []string{"planted06neartitle", "planted06nearspec"}
	original := p.issue("the issue a near copy repeats", words, map[string]any{"project": apitest.SightHidden, "title": title, "spec": spec})
	if original.Key == "" {
		return
	}
	p.settled(original.Document)
	refused := p.as("alice", http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.SightHidden, "title": title, "spec": spec})
	if _, wrote := p.wrote("a refused near copy", refused, http.StatusConflict, words...); !wrote {
		return
	}
	for _, pattern := range []string{"/api/v1/issues", "/api/v2/issues"} {
		p.keepRefusal("a filing that repeats a hidden issue", "planted06neartitle", sightKept{method: http.MethodPost, pattern: pattern, path: pattern, body: map[string]any{
			"project": apitest.SightHidden, "title": "Astrolabe calibration drifts after a reseat in HIDDEN", "spec": apitest.DuplicateSpecAstrolabe}})
	}
	p.wrote("a new title of the issue a near copy repeats", p.as("alice", http.MethodPatch, "/api/v1/issues/"+original.Key, map[string]any{
		"title": "The astrolabe of HIDDEN." + p.f.Plant("planted06original", "the present title of the issue that a refused near copy repeats", "an issue of HIDDEN"),
	}), http.StatusOK, "planted06original")
	id := p.f.Lookup(`select id::text from near_copy_checks where title like '%' || $1 || '%' order by created_at desc limit 1`, "planted06neartitle")
	if id == "x" {
		p.t.Errorf("seed a refused near copy: near_copy_checks holds no row of it")
		return
	}
	p.f.DriveValues["nearCopy"] = id
	p.keep("check", id)
}

func (p sightPlanter) plantPriority() {
	p.t.Helper()
	const id = "a-visible-priority"
	if _, wrote := p.wrote("a priority", p.as("alice", http.MethodPost, "/api/v2/priorities", map[string]any{"id": id, "title": "A priority every member may read"}), http.StatusCreated); !wrote {
		return
	}
	p.f.DriveValues["priority"] = id
	advancing := p.inHidden("planted07advancing", "an open issue in progress that advances the priority", map[string]any{"advances": []string{id}})
	parked := p.inHidden("planted07parked", "an issue in the backlog that names the priority itself (the fault of parked work)", map[string]any{"advances": []string{id}})
	unplaced := p.inHidden("planted07unplaced", "an issue in progress that advances no priority (the fault of unplaced work)", map[string]any{})
	for key, status := range map[string]string{advancing.Key: "in_progress", parked.Key: "backlog", unplaced.Key: "in_progress"} {
		if key != "" {
			p.wrote("the status of "+key, p.as("alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		}
	}
	p.f.Typed = append(p.f.Typed, "dispatch://"+advancing.Key)
	p.wrote("the priority's reference to a hidden issue", p.as("alice", http.MethodPatch, "/api/v1/priorities/"+id,
		map[string]any{"description": "See dispatch://" + advancing.Key + "."}), http.StatusOK)
	p.plantAgentsPriority()
}

// plantAgentsPriority has an agent at work in HIDDEN write a strategic priority. A priority belongs to
// the whole deployment, so whoever writes one publishes it to every full member, and a limited member
// sees no priority.
func (p sightPlanter) plantAgentsPriority() {
	p.t.Helper()
	const session = "session-of-control-writing-a-priority"
	caller := testserver.NewBrokerCaller(p.t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Person, answer.Session = apitest.SightControl, session
	p.tour.BrokerSays(session, answer)
	if !p.exec("the project of the agent that writes a priority", `insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`,
		session, apitest.SightHidden) {
		return
	}
	title := "A priority that an agent wrote." + p.f.PlantOf(sightPriorityKind, sightPriorityWord, "the title of a strategic priority that an agent at work in HIDDEN wrote", "priority_nodes")
	p.wrote("a priority that an agent at work in HIDDEN wrote", p.f.ServeAgent(p.t, testserver.TourCaller{Token: session, Broker: caller}, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "a-priority-an-agent-wrote", "title": title, "actor": map[string]any{"kind": "session", "id": session}}, uuid.NewString()), http.StatusCreated)
}

func (p sightPlanter) plantDefinitions() {
	p.t.Helper()
	p.f.Plant("planted46meaning", "the meaning of a word of a hidden question", "definitions")
	for login, word := range map[string]string{apitest.SightOutsider: "planted46outsiderword", apitest.SightControl: "planted66controlword"} {
		p.f.Plant(word, "a word "+login+" asked the meaning of in a hidden question", "definitions and word_questions of HIDDEN")
		var definition string
		if err := p.tour.Database.Pool.QueryRow(context.Background(), `
			insert into definitions (id, person, ask_id, project, words, inputs, definitions, calls)
			values (gen_random_uuid(), $1, $2::uuid, $3, $4, '{text}', jsonb_build_array(jsonb_build_object('words', $5::text, 'meaning', 'It means planted46meaning.')), '[]') returning id::text`,
			login, p.f.Hidden.Ask, apitest.SightHidden, []string{word}, word).Scan(&definition); err != nil {
			p.t.Errorf("seed %s's definition: %v", login, err)
			continue
		}
		if err := p.tour.Database.RecordDefineUse(context.Background(), p.tour.Database.Pool, store.DefineUse{
			DefinitionID: definition, Person: login, Project: apitest.SightHidden, Words: []string{word}, Answers: "ask:" + p.f.Hidden.Ask,
		}); err != nil {
			p.t.Errorf("seed %s's Define use: %v", login, err)
		}
		if read := p.as(login, http.MethodGet, "/api/v2/me/definitions", nil); !strings.Contains(read.Body.String(), word) {
			p.t.Errorf("seed %s's definition: while HIDDEN is public it shows them no %s: %d %.300s", login, word, read.Code, read.Body.String())
		}
		if login == apitest.SightControl {
			p.f.DriveValues["definition"] = definition
		}
		p.f.WalkCalls["GET /api/v2/words"] = append(p.f.WalkCalls["GET /api/v2/words"],
			apitest.SightCall{Target: "/api/v2/words?reader=" + login, Sent: []string{login}})
	}
}

func (p sightPlanter) plantAdmission(hub apitest.ProjectFixture) {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) < 3 {
		p.t.Errorf("seed an admission block: HIDDEN holds %d planted issues, want 3", len(planted))
		return
	}
	apitest.NameLegionDaemon(p.t, p.tour.Handler, apitest.SightSeen, sightHiddenDaemon(p.t))
	now := time.Now().UTC()
	apitest.SeedLegionObservation(p.t, p.tour.Database, apitest.SightHidden, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(
		`{"cap":2,"active":[%q],"waiting":[%q],"trees":[%q],"blocked":[{"issue":%q,"blockedBy":[%q]}],"held":[{"issue":%q,"reason":%q}]}`,
		planted[0], planted[1], planted[0], planted[1], planted[0], planted[2],
		"Not yet."+p.f.Plant("planted56held", "why HIDDEN's Legion daemon holds an issue", "HIDDEN's admission block")), now)
	apitest.SeedLegionObservation(p.t, p.tour.Database, apitest.SightSeen, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(
		`{"cap":2,"active":[%q],"waiting":[],"trees":[%q],"blocked":[{"issue":%q,"blockedBy":[%q]}]}`,
		p.f.Seen.Issue, planted[0], hub.Issue, planted[0]), now)
}

func (p sightPlanter) plantDeploy() {
	p.t.Helper()
	if p.exec("a deploy of HIDDEN's repository", `insert into deploys (repo, program, commit_sha, deployed_at, source, url, recorded_by)
		values ($1, 'planted58program', $2, now(), 'route', 'https://deploys.example/planted58url', '{"kind":"user","id":"alice"}')`, sightWindowRepo, apitest.HeadCommit) {
		p.f.PlantOf("repository", "planted58program", "the program of a deploy of "+sightWindowRepo+", the repository of HIDDEN-1's pull request", "deploys")
		p.f.PlantOf("repository", "planted58url", "the address of that deploy", "deploys")
	}
}

func (p sightPlanter) plantWindow() {
	p.t.Helper()
	if p.exec("a merge window decision on HIDDEN's pull request", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
		values ($1, 17, 'planted59head', 'issue_link', 'dispatch', 'planted59source', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z',
			'held', true, '[{"number": 18, "head": "planted59holder"}]', 'MERGEABLE')`, sightWindowRepo) {
		p.f.PlantOf("repository", "planted59head", "the head of HIDDEN-1's pull request in a merge window decision", "merge_window_events")
		p.f.PlantOf("repository", "planted59source", "the event that the decision answers", "merge_window_events")
		p.f.PlantOf("repository", "planted59holder", "the head of the pull request that holds it", "merge_window_events")
	}
	p.call("GET /api/v2/merge-window/decisions", "/api/v2/merge-window/decisions", url.Values{"repo": {sightWindowRepo}, "day": {"2026-12-07"}})
	p.exec("the main branch of HIDDEN's repository", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, github_readiness_complete_at)
		values ($1, 'main', $2, $3, now() + interval '1 hour', now() + interval '1 hour')`, sightWindowRepo, apitest.HeadCommit, []string{checknames.MergeWindowCheck})
	if p.exec("the merge queue of HIDDEN's repository", `insert into merge_window_queues (repo, read_at, entries) values ($1, now() + interval '1 hour', $2::jsonb)`, sightWindowRepo,
		`[{"number":17,"position":1,"head":"planted59queued","group":"planted59group","state":"AWAITING_CHECKS"}]`) {
		p.f.PlantOf("repository", "planted59queued", "the head of a pull request in the merge queue of HIDDEN's repository", "merge_window_queues")
		p.f.PlantOf("repository", "planted59group", "the head of its group in that queue", "merge_window_queues")
	}
	p.call("GET /api/v1/merge-window/repos/{owner}/{name}/tail", "/api/v1/merge-window/repos/"+sightWindowRepo+"/tail", nil)
	p.call("GET /api/v2/merge-window/tail", "/api/v2/merge-window/tail", url.Values{"repo": {sightWindowRepo}})
}

func openSightWindow(tour *testserver.RouteTour) {
	deps := api.ServerDepsForTest(tour.Served)
	deps.MergeWindowRepos, deps.MergeWindowQueueCaps = []string{sightWindowRepo}, mergewindow.QueueCaps{sightWindowRepo: 1}
}

func (p sightPlanter) plantCI() (proven apitest.ProjectFixture) {
	p.t.Helper()
	proven = p.f.Seen
	visible := p.issue("the visible issue whose check CI proves", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue that CI proves", "repo": "acme/widgets"})
	hidden := p.inHidden("planted110issue", "the hidden issue below it, whose pull request CI has run on", map[string]any{"parent": visible.Key, "repo": sightHiddenRepo})
	if visible.Key == "" || hidden.Key == "" {
		return proven
	}
	proven.Issue = visible.Key
	p.verified("the visible issue", visible.Key)
	p.verified("the hidden issue", hidden.Key)
	head, elsewhere := apitest.CiRecordSHA(110), apitest.CiRecordSHA(111)
	p.turn.apart(func() {
		p.t.Run("the CI record of a hidden issue", func(t *testing.T) {
			rig := apitest.NewCIRecordRig(t)
			rig.Attach(p.tour.Database.Pool)
			apitest.WriteHead(t, p.tour.Database, sightHiddenRepo, 4110, head, "open", hidden.Key)
			apitest.WriteHead(t, p.tour.Database, "acme/widgets", 4111, elsewhere, "open", hidden.Key)
			run := apitest.CompletedRun(4110, apitest.CiCheckRun, "success")
			run["html_url"] = "https://github.com/" + sightHiddenRepo + "/runs/4110"
			apitest.DeliverCIRuns(t, rig, sightHiddenRepo, head, []map[string]any{run})
			apitest.DeliverCIRuns(t, rig, "acme/widgets", elsewhere, []map[string]any{apitest.CompletedRun(4111, apitest.CiCheckRun, "success")})
		})
	})
	p.f.Plant("planted110repo", "the repository of a hidden issue's pull request, which the CI record names", "pull_request_heads and the CI record of "+hidden.Key)
	p.f.Plant(head, "the head commit of that pull request", hidden.Key)
	p.f.Plant(elsewhere, "the head commit of its pull request in a visible repository", hidden.Key)
	owner, repo, _ := strings.Cut(sightHiddenRepo, "/")
	p.ask("/ci-verification", url.Values{"issue": {hidden.Key}, "owner": {owner}, "repo": {repo}, "number": {"4110"}, "sha": {head}})
	for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
		for _, sha := range []string{head, elsewhere, apitest.HeadCommit} {
			p.call("GET /api/v1/projects/{key}/results", "/api/v1/projects/"+project+"/results", url.Values{"commit": {sha}}, project)
			for _, read := range []string{"spec-check-results", "spec-check-run-reads"} {
				p.call("GET /api/v2/projects/{key}/"+read, "/api/v2/projects/"+project+"/"+read, url.Values{"commit": {sha}}, project)
			}
		}
	}
	return proven
}

func (p sightPlanter) plantSuperseded() {
	p.t.Helper()
	handler, seen := p.f.Rig.Handler, p.f.Seen.Issue
	apitest.UploadDocument(p.t, handler, "/api/v1/issues/"+seen, "verification.md", apitest.TwoChecks)
	check := apitest.ResultBody("dispatch://"+seen+"/artifact/verification-md#b-k1", "pass", apitest.HeadCommit, nil)
	later := apitest.RecordBranchResultAsPerson(p.t, handler, seen, apitest.SightControl, check).ID
	earlier := apitest.RecordBranchResultAsPerson(p.t, handler, p.f.HiddenChild, apitest.SightControl, check).ID
	p.exec("SEEN's result in place of HIDDEN's", hiddenSupersession, later, earlier)
	p.f.WalkMarkers = append(p.f.WalkMarkers, earlier)
}

func (p sightPlanter) plantBoard() {
	p.t.Helper()
	planted := p.f.PlantedIDs["issue"]
	if len(planted) == 0 {
		p.t.Errorf("seed the boards: HIDDEN holds no planted issue")
		return
	}
	p.t.Run("the boards' cards", func(t *testing.T) {
		now := time.Now().UTC()
		for _, card := range [][2]string{{apitest.SightHidden, planted[0]}, {apitest.SightSeen, planted[0]}, {apitest.SightSeen, p.f.Seen.Issue}} {
			apitest.SeedLegionObservation(t, p.tour.Database, card[0], card[1], legion.FieldPhase, `"implementing"`, now)
		}
		for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
			apitest.SeedLegionRead(t, p.tour.Database, project, now, "")
		}
	})
	p.f.Plant(testserver.SightHiddenStage, "the stage that the event store holds for HIDDEN's issues", "the event store")
}

func (p sightPlanter) plantPlan() {
	p.t.Helper()
	issue := p.inHidden("planted39planned", "a hidden issue with a plan of tasks", map[string]any{})
	if issue.Key == "" {
		return
	}
	p.settled(issue.Document)
	of, task := apitest.TourIssue{Key: issue.Key, Document: issue.Document}, "planted39task"
	p.f.Plant(task, "a task of the plan of a hidden issue", issue.Key)
	plan := apitest.TourTwoTaskPlan(issue.Document)
	plan["tasks"] = []map[string]any{{"id": task, "steps": []string{"implementer", "reviewer"}, "needs": []string{}}}
	p.tour.WritePlan(p.t, of, uuid.NewString(), plan)
	p.tour.WriteStep(p.t, of, uuid.NewString(), apitest.TourTaskStart(task, 1))
}
