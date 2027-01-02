//go:build testhooks

package sight_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sightTourRig(tour *testserver.RouteTour) *testserver.BrokerTokenRig {
	return &testserver.BrokerTokenRig{Handler: tour.Handler, Deps: (*api.ServerDepsForTest(tour.Served)), Database: tour.Database, Broker: tour.BrokerTokens, Served: tour.Served}
}

func (p sightPlanter) document(issue, name, content string) model.Artifact {
	p.t.Helper()
	document := apitest.UploadDocument(p.t, p.tour.Handler, "/api/v1/issues/"+issue, name, content).Artifact
	p.settled(document.ID)
	return document
}

func (p sightPlanter) plantTable(issue string) {
	p.t.Helper()
	t, tour, f := p.t, p.tour, p.f
	table := p.document(issue, "table.md", "# Days\n\n| Day | What"+f.Plant("planted37header", "the header of a table's column", issue+", table.md")+
		" |\n| --- | --- |\n| One | A visit"+f.Plant("planted37cell", "a cell of a table", issue+", table.md")+" |\n")
	made := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "A remark on one cell.", "anchor": map[string]any{"artifact": table.Slug, "quote": "planted37cell"}}, "alice")
	var comment struct {
		ID     string `json:"id"`
		Anchor struct {
			Block string `json:"block_id"`
		} `json:"anchor"`
	}
	if err := json.Unmarshal(made.Body.Bytes(), &comment); err != nil || made.Code != http.StatusCreated || comment.Anchor.Block == "" {
		t.Errorf("seed a comment on a table's cell: %d %.400s", made.Code, made.Body.String())
		return
	}
	p.keep("comment", comment.ID)
	f.WalkMarkers = append(f.WalkMarkers, comment.ID)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := "GET " + version + "/artifacts/{id}/blocks/{block_id}"
		f.WalkCalls[route] = append(f.WalkCalls[route], apitest.SightCall{
			Target: version + "/artifacts/" + table.ID + "/blocks/" + comment.Anchor.Block, Sent: []string{table.ID, comment.Anchor.Block}})
	}
}

func (p sightPlanter) hiddenIssue() apitest.TourIssue {
	return apitest.TourIssue{Key: p.f.Hidden.Issue,
		Document: p.f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, p.f.Hidden.Issue)}
}

func (p sightPlanter) plantDocuments() {
	p.t.Helper()
	t, tour, f, issue := p.t, p.tour, p.f, p.hiddenIssue()
	if issue.Document == "x" {
		t.Fatal("HIDDEN's issue holds no document")
	}
	folder := p.as("alice", http.MethodPost, "/api/v2/folders", map[string]any{
		"issue": issue.Key, "name": "A folder" + f.Plant(sightFolderName, "the name of a folder on HIDDEN's issue", issue.Key),
	})
	apitest.RequireTaken(t, "plant HIDDEN's folder", folder, http.StatusCreated)
	id := sightMadeAt(folder, "id")
	if id == "" {
		t.Fatalf("HIDDEN's new folder has no id: %s", folder.Body)
	}
	p.keep("folder", id)
	f.WalkValues["PATCH /api/v2/folders/{id} {id}"] = id
	f.WalkValues["DELETE /api/v2/folders/{id} {id}"] = id
	f.WalkValues["PUT /api/v2/artifacts/{id}/folder {id}"] = issue.Document
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: "acme/hidden", Number: 17, State: "open", Issue: issue.Key})
	if second := apitest.UploadDocument(t, tour.Handler, "/api/v1/projects/"+apitest.SightHidden, "notes.md", "# Notes\n\nHIDDEN's second version."+
		f.Plant("planted23documentv2", "the text of a project document's second version", "HIDDEN's notes.md, version 2")+
		"\n\n## A section"+f.Plant("planted23section", "the heading of a section of that version", "HIDDEN's notes.md, version 2")+
		"\n\n:::decision{#planted23block}\nIt holds.\n:::\n").Artifact; second.ID != f.Hidden.Document {
		t.Fatalf("a second notes.md of HIDDEN is the document %s, want a second version of %s", second.ID, f.Hidden.Document)
	}
	apitest.CreateReferenceAPIComment(t, tour.Handler, issue.Key,
		"dispatch://"+apitest.SightHidden+"/artifact/"+f.Lookup(`select slug from artifacts where id::text = $1`, f.Hidden.Document)+
			f.Plant("planted32ownreference", "a comment that cites a hidden document", issue.Key))
	seenDocument := "dispatch://" + apitest.SightSeen + "/artifact/" + f.Lookup(`select slug from artifacts where id::text = $1`, f.Seen.Document)
	apitest.CreateReferenceAPIComment(t, tour.Handler, issue.Key, "dispatch://"+f.Seen.Issue+
		f.Plant("planted14commentonissue", "a hidden comment that cites the visible issue "+f.Seen.Issue, issue.Key))
	apitest.CreateReferenceAPIComment(t, tour.Handler, issue.Key, seenDocument+
		f.Plant("planted14commentondocument", "a hidden comment that cites SEEN's notes.md", issue.Key))
	if reviewed := tour.Send(t, tour.StepRoute(t, testserver.TourStep{Method: http.MethodPost, Pattern: "/artifacts/{id}/reviews"}), testserver.TourRequest{
		Path: map[string]string{"id": issue.Document}, Body: map[string]any{"state": "approved"}, As: testserver.TourPerson("alice"),
	}, ""); reviewed.Code != http.StatusCreated {
		t.Fatalf("review HIDDEN's spec: %d %s", reviewed.Code, reviewed.Body.String())
	}
	p.keep("named", issue.Document)
	if f.HiddenHandoff == "" {
		f.HiddenHandoff = tour.Handoff(t, issue)
	}
	f.Plant("planted23block", "the id of a block of that version", "HIDDEN's notes.md, version 2")
	f.Plant(tour.SubscribeToIssue(t, issue.Key), "a session that follows a hidden issue", issue.Key)
	f.Plant(tour.SubscribeToDocument(t, f.Hidden.Document), "a session that follows a hidden document", "HIDDEN's notes.md")
	apitest.RequireTaken(t, "ask on HIDDEN's document", apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+f.Hidden.Document+"/asks",
		map[string]any{"question": "Which way does the document go?" + f.Plant("planted33documentquestion", "a question on a project document", "HIDDEN's notes.md")}, "alice"), http.StatusCreated)
	apitest.RequireTaken(t, "comment on HIDDEN's document", apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/artifacts/"+f.Hidden.Document+"/comments",
		map[string]any{"body": "A comment on the document." + f.Plant("planted34documentcomment", "a comment on a project document", "HIDDEN's notes.md")}, "alice"), http.StatusCreated)
	apitest.CreateIssueMessage(t, tour.Handler, issue.Key, map[string]any{
		"body":   "HIDDEN's note to a session." + f.Plant("planted34sessionnote", "a note to a session on a hidden issue", issue.Key),
		"target": "session:" + apitest.TourRecipient, "delivery": "btw",
	}, "alice")
	apitest.RequireTaken(t, "a session's question in HIDDEN", apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way does the tour go?" + f.Plant("planted35agentquestion", "a question by another agent", issue.Key),
		"actor":    map[string]any{"kind": "session", "id": apitest.TourSession},
	}), http.StatusCreated)
	p.document(issue.Key, "choices.md", ":::decision{#keep-the-tour-short}\nThe tour reads one decision."+
		f.Plant("planted36decision", "the text of a decision", issue.Key+", choices.md")+"\n:::\n")
	p.plantTable(issue.Key)
	tour.WriteTwoTasks(t, issue)
	const label = "private-label-for-sight"
	f.WalkMarkers = append(f.WalkMarkers, label)
	apitest.RequireTaken(t, "assign and label HIDDEN's issue", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"assignee": apitest.SightControl, "labels": []string{label}}, "alice"), http.StatusOK)
}

func (p sightPlanter) plantWork() {
	p.t.Helper()
	t, tour, f, issue := p.t, p.tour, p.f, p.hiddenIssue()
	f.Plant(testserver.TourHolders[0].Session, "a session that holds a role on a hidden issue", issue.Key)
	apitest.SeedExec(t, tour.Database, "place that session in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		testserver.TourHolders[0].Session, apitest.SightHidden)
	tour.PublishRoleHolders(t, issue, testserver.TourHolders)
	tour.PublishRoleHolderSessionSet(t, issue, testserver.TourSessionHolders(issue))
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.SightHidden, "title": "A finished HIDDEN issue" + f.Plant("planted128finishedtitle", "the title of a finished issue", "HIDDEN"), "spec": "# Spec\n\nHIDDEN's finished passage.",
		"labels": []string{"HIDDEN-area"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("file HIDDEN's finished issue: %d %s", created.Code, created.Body.String())
	}
	finished := apitest.DecodeBody[apitest.TourIssue](t, created)
	p.settled(finished.Document)
	tour.WritePlan(t, finished, uuid.NewString(), apitest.TourDefaultPlan())
	apitest.CloseIssue(t, tour.Handler, finished.Key)
	if asked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which way for HIDDEN's work?", "options": []map[string]string{{"label": "North"}, {"label": "South"}},
	}, "alice"); asked.Code != http.StatusCreated {
		t.Fatalf("ask on HIDDEN's issue: %d %s", asked.Code, asked.Body.String())
	}
	if sub := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.SightHidden, "title": "A HIDDEN sub-issue", "parent": issue.Key,
	}, "alice"); sub.Code != http.StatusCreated {
		t.Fatalf("file HIDDEN's sub-issue: %d %s", sub.Code, sub.Body.String())
	}
	apitest.SeedExec(t, tour.Database, "observe HIDDEN's issue", `insert into legion_observations (project, issue_key, field, value)
		values ($1, $2, 'status', '"implementing"')`, apitest.SightHidden, issue.Key)
	apitest.SeedExec(t, tour.Database, "record HIDDEN's spec check", `insert into spec_check_results
		(project_key, repository, check_id, commit_sha, procedure_digest, job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, 'legion/arch', 'k1', $2, 'digest', 'spec', 'leg', 1, 1, 1, 'pass', '{"_type": "planted39attestation"}', $3)`, apitest.SightHidden, apitest.HeadCommit, apitest.SightHiddenSession)
	apitest.SeedExec(t, tour.Database, "record Dispatch's read of HIDDEN's CI run", `insert into spec_check_run_reads
		(repository, run_id, attempt, project_key, workflow_path, event, head_sha, outcome, results)
		values ('legion/arch', 1, 1, $1, '.github/workflows/' || $3 || '.yaml', 'push', $2, 'recorded', 1)`, apitest.SightHidden, apitest.HeadCommit,
		f.Plant("planted39workflow", "the workflow of HIDDEN's CI run that Dispatch read", "spec_check_run_reads"))
	f.Plant("planted39attestation", "the kind of a result of HIDDEN's spec check", "spec_check_results")
	standard, reference := f.Plant("planted29constraint", "the standard of a constraint", issue.Key), f.Plant("planted29reference", "the reference of a constraint", issue.Key)
	for _, proposed := range []bool{false, true} {
		written := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/constraints",
			map[string]any{"standard": "HIDDEN's rule" + standard, "reference": "HIDDEN's notes" + reference}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("write HIDDEN's constraint: %d %s", written.Code, written.Body.String())
		}
		if !proposed {
			continue
		}
		address := strings.TrimPrefix(apitest.DecodeBody[issues.ConstraintReadForTest](t, written).Address, "dispatch://")
		if state := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+apitest.NodePath(address, "state"),
			map[string]any{"state": graphstore.StateProposed}, "alice"); state.Code != http.StatusOK {
			t.Fatalf("propose HIDDEN's constraint: %d %s", state.Code, state.Body.String())
		}
	}
	for path, body := range map[string]string{
		"/api/v1/comments/" + f.Hidden.Comment: "A remark on HIDDEN, corrected." + f.Plant("planted26commentcorrected", "a comment's corrected text", issue.Key),
		"/api/v1/messages/" + f.Hidden.Message: "A note on HIDDEN, corrected." + f.Plant("planted28messagecorrected", "a message's corrected text", issue.Key),
	} {
		if edited := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, path, map[string]any{"body": body}, apitest.BrokerTestPerson); edited.Code != http.StatusOK {
			t.Fatalf("correct %s: %d %s", path, edited.Code, edited.Body.String())
		}
	}
	seedHiddenBroadcastsHandoffsLenses(t, tour, f)
	seedHiddenRunReport(t, tour, f)
}

func (p sightPlanter) plantSettings() {
	p.t.Helper()
	t, tour, f := p.t, p.tour, p.f
	repo, daemon := tour.ArchitectureRepo(t), sightHiddenDaemon(t)
	f.Plant(repo, "the repository of HIDDEN's architecture and specs", "architecture_sources and spec_sources")
	f.Plant(daemon, "the address of HIDDEN's Legion daemon", "the project's settings")
	f.Plant("planted127repository", "the default repository that HIDDEN had for a time", "events, project.updated")
	apitest.SeedExec(t, tour.Database, "sign "+apitest.SightControl+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, apitest.SightControl)
	const hidden = "/api/v1/projects/" + apitest.SightHidden
	for _, setting := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v2/projects/" + apitest.SightHidden + "/architecture-sources/" + repo, map[string]any{"branch": "main"}},
		{"/api/v2/projects/" + apitest.SightHidden + "/spec-sources/" + repo, map[string]any{"branch": "main"}},
		{hidden + "/legion/daemon", map[string]any{"state_url": daemon}},
		{hidden + "/default-assignee", map[string]any{"assignee": "planted55guest@example.com"}},
		{hidden + "/default-repository", map[string]any{"repo": "acme/planted127repository"}},
		{"/api/v2/settings/new-issue", map[string]any{"label": "", "session": apitest.SightHiddenSession}},
	} {
		apitest.RequireTaken(t, "write "+setting.path, apitest.DispatchRequest(t, tour.Handler, http.MethodPut, setting.path, setting.body, "alice"), http.StatusOK)
	}
	apitest.SeedExec(t, tour.Database, "name HIDDEN's controller", `insert into project_controllers
		(project_key, session, written_at, publication_revision, published_session) values ($1, $2, now(), 1, $2)`,
		apitest.SightHidden, apitest.SightHiddenSession)
	seedHiddenSnippet(t, tour, f)
}

func (p sightPlanter) plantMarks() {
	p.t.Helper()
	t, tour, f := p.t, p.tour, p.f
	f.WalkValues["GET /api/v1/asks/open ?"] = "project=" + apitest.SightHidden
	seedHiddenAttestation(t, tour, f)
	seedHiddenDesignGateChange(t, tour, f)
	seedHiddenLabel(t, tour, f)
	seedHiddenNearCopyCheck(t, f)
	seedHiddenWorkflowChange(t, tour, f)
	f.WalkValues["GET /api/v1/people/{login}/nodes {login}"] = apitest.BrokerTestPerson
	f.WalkValues["GET /api/v2/nodes ?"] = "person=" + apitest.BrokerTestPerson
	seedHiddenLiveSession(t, tour)
	seedHiddenDocumentMark(t, tour, f)
	apitest.RequireTaken(t, "pin HIDDEN's session as "+apitest.SightControl, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch,
		"/api/v2/me/marks/agent/"+apitest.SightHiddenSession, map[string]any{"pinned": true}, apitest.SightControl), http.StatusOK)
}

func seedHiddenLiveSession(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	testserver.ExpireStoredRoster(t, tour.Served)
	for _, path := range []string{"/api/v1/agents", "/api/v1/agents/known?id=" + apitest.SightHiddenSession} {
		if read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path, nil, apitest.BrokerTestPerson); !strings.Contains(read.Body.String(), testserver.SightHiddenSessionTitle) {
			t.Fatalf("GET %s as HIDDEN's owner: %d %s, want the live session's title", path, read.Code, read.Body.String())
		}
	}
}

func seedHiddenDocumentMark(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	const route = "GET /api/v2/me/marks/{kind}/{id}"
	f.WalkValues[route+" {kind}"], f.WalkValues[route+" {id}"] = "document", f.Hidden.Document
	apitest.RequireTaken(t, "mark HIDDEN's document read as "+apitest.SightControl, apitest.DispatchRequest(t, tour.Handler, http.MethodPatch,
		"/api/v2/me/marks/document/"+f.Hidden.Document, map[string]any{"read_version": 1}, apitest.SightControl), http.StatusOK)
}

func seedHiddenNearCopyCheck(t *testing.T, f *routedrives.SightFixture) {
	t.Helper()
	check := f.Lookup(`select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, apitest.SightHidden)
	if check == "x" {
		t.Fatal("HIDDEN's creates recorded no near-copy check")
	}
	f.PlantedIDs["check"] = append(f.PlantedIDs["check"], check)
	f.WalkValues["GET /api/v2/near-copy-checks/{id} {id}"] = check
}

func seedHiddenReportReads(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	issue := apitest.CreatedIssue(t, "file HIDDEN's work for a bound worker", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightHidden, "title": "HIDDEN's work for a bound worker"}))
	worker, launch, reported, receipt := seedBoundReportReads(t, tour, issue.Key, "session-of-HIDDEN-reports", f.Plant("planted39report", "the summary of a run's report", issue.Key))
	f.WalkMarkers = append(f.WalkMarkers, issue.Key, receipt.ID)
	const prefix = "GET /api/v2/issues/{key}/runs/{run}"
	f.WalkReadAs = map[string]testserver.TourCaller{
		prefix + "/launches/{number}": worker,
		prefix + "/report":            worker,
		prefix + "/reports/{receipt}": worker,
		apitest.InternalReportReadRow: worker,
	}
	for _, route := range []string{prefix + "/report", prefix + "/reports/{receipt}", apitest.InternalReportReadRow} {
		f.WalkValues[route+" {key}"] = issue.Key
		f.WalkValues[route+" {run}"] = reported
	}
	f.WalkValues[prefix+"/reports/{receipt} {receipt}"] = receipt.ID
	f.WalkValues[apitest.InternalReportReadRow+" {receipt}"] = receipt.ID
	f.WalkValues[prefix+"/launches/{number} {key}"] = issue.Key
	f.WalkValues[prefix+"/launches/{number} {run}"] = launch
	f.WalkValues[prefix+"/launches/{number} ?"] = "task=launch"
}

func seedHiddenBroadcastsHandoffsLenses(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	sent := apitest.PostBroadcast(t, tour.Handler, map[string]any{
		"body": "Report on HIDDEN's work.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient},
	}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send HIDDEN's session a broadcast: %d %s", sent.Code, sent.Body.String())
	}
	apitest.SeedExec(t, tour.Database, "place the broadcast's session in HIDDEN",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, apitest.TourRecipient, apitest.SightHidden)
	apitest.SeedExec(t, tour.Database, "tie the broadcast's session to the control",
		`insert into session_owners (session_id, login) values ($1, $2)`, apitest.TourRecipient, apitest.SightControl)
	address := "dispatch://" + f.Hidden.Issue
	if invoked := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+f.Hidden.Issue+"/lenses", map[string]any{
		"on": address, "kind": graphstore.LensKindPreMortem, "verdict": "HIDDEN's work can stall.",
	}, "alice"); invoked.Code != http.StatusCreated {
		t.Fatalf("invoke a lens on HIDDEN's issue: %d %s", invoked.Code, invoked.Body.String())
	}
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID
	f.PlantedIDs["broadcast"] = append(f.PlantedIDs["broadcast"], broadcast)
	f.WalkMarkers = append(f.WalkMarkers, apitest.TourRecipient)
	f.WalkValues["GET /api/v2/broadcasts/{id} {id}"] = broadcast
	for _, version := range []string{"/api/v1", "/api/v2"} {
		f.WalkValues["GET "+version+"/handoffs/{id} {id}"] = f.HiddenHandoff
		f.WalkValues["GET "+version+"/lenses ?"] = url.Values{"on": {address}}.Encode()
	}
}

func seedBoundReportReads(t *testing.T, tour *testserver.RouteTour, issue, session, summary string) (worker testserver.TourCaller, launch, reported string, receipt report.Receipt) {
	t.Helper()
	daemon := testserver.NewBrokerCaller(t)
	token := "split-report-read-daemon-" + issue
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(daemon.Jkt, core.LegionProjectOfForTest(issue)))
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: apitest.TourIssue{Key: issue},
		Daemon: testserver.TourCaller{Token: token, Broker: daemon}}
	rig.SetPlan(t, map[string]any{"id": "launch", "role": "implementer"},
		map[string]any{"id": "report", "role": "implementer"})
	worker = rig.Worker(t, session)
	team := uuid.NewString()
	launch = rig.Take(t, "launch", team)
	rig.Confirm(t, launch, team, worker)
	reported = rig.Take(t, "report", team)
	binding := rig.Confirm(t, reported, team, worker)
	receipt = apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "record the bound worker's report",
		rig.Submit(t, reported, binding, worker, report.Facts{Summary: "The worker's report" + summary, Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	return worker, launch, reported, receipt
}

const (
	sightReportTask = "report-work"
)

func seedHiddenRunReport(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	rig := testserver.TaskWorkflowRig{
		RouteTour: tour,
		Issue:     apitest.TourIssue{Key: f.Hidden.Issue},
		Daemon:    testserver.OutageByItsDaemon(t, tour, f.Hidden.Key, nil).As,
	}
	apitest.WantStatus(t, "select a task plan after HIDDEN's legacy plan", rig.Call(t, http.MethodPut,
		"/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2,
			"tasks": []map[string]any{{"id": sightReportTask, "role": "implementer"}, {"id": apitest.SightLaunchTask, "role": "implementer"}},
		}), http.StatusOK)
	team := uuid.NewString()
	run := rig.Take(t, sightReportTask, team)
	worker := rig.Worker(t, "session-of-HIDDEN-report")
	binding := rig.Confirm(t, run, team, worker)
	facts := report.Facts{Summary: "Report on HIDDEN's work", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	accepted := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit HIDDEN's task report",
		rig.Submit(t, run, binding, worker, facts), http.StatusOK))
	if accepted.ID == "" || accepted.Issue != f.Hidden.Issue || accepted.Run != run || accepted.Launch != 1 ||
		accepted.Session != worker.Token || accepted.Status != report.Accepted || !reflect.DeepEqual(accepted.Facts, facts) {
		t.Fatalf("HIDDEN's report submission returned %+v, want the bound task's accepted receipt with %+v", accepted, facts)
	}
	launch := testserver.SightLaunch{Run: rig.Take(t, apitest.SightLaunchTask, team), Worker: rig.Worker(t, "session-of-HIDDEN-launch")}
	rig.Confirm(t, launch.Run, team, launch.Worker)

	const outsiderSession = "session-of-outsider-report"
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Session, answer.Projects = apitest.SightOutsider, outsiderSession, []string{f.Hidden.Key}
	tour.BrokerSays(outsiderSession, answer)
	f.RunReport = testserver.SightRunReport{Worker: worker, Outsider: testserver.TourCaller{Token: outsiderSession, Broker: caller}, Receipt: accepted, Launch: launch}
}

func seedHiddenSnippet(t *testing.T, tour *testserver.RouteTour, f *routedrives.SightFixture) {
	t.Helper()
	apitest.SeedExec(t, tour.Database, "name the snippet's repository as HIDDEN's default",
		`update projects set default_repo = $1 where key = $2`, sightSnippetRepository, apitest.SightHidden)
	apitest.SeedExec(t, tour.Database, "record GitHub's decision that the snippet's repository is PUBLIC", `
		insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ($1, 4242, 'PUBLIC', 0, now())`, sightSnippetRepository)
	content := "Notes." + f.Plant("planted39snippet", "the text of a file of HIDDEN's repository", "github_snippet_files") + "\n"
	apitest.SeedExec(t, tour.Database, "keep the snippet's file in the shared cache", `
		insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
		values ($1, $2, $3, $4, $5, false, $6)`,
		github.CacheKey(sightSnippetRepository, apitest.SightSnippetCommit, apitest.SightSnippetPath), sightSnippetRepository,
		apitest.SightSnippetCommit, apitest.SightSnippetPath, content,
		len(sightSnippetRepository)+len(apitest.SightSnippetCommit)+len(apitest.SightSnippetPath)+len(content)+github.SnippetEntryBytes)
	owner, repo, _ := strings.Cut(sightSnippetRepository, "/")
	for _, version := range []string{"/api/v1", "/api/v2"} {
		route := http.MethodGet + " " + version + "/repositories/{owner}/{repo}/snippet"
		f.WalkValues[route+" {owner}"] = owner
		f.WalkValues[route+" {repo}"] = repo
	}
	f.WalkValues["GET /api/v2/snippets ?"] = url.Values{
		"repo": {sightSnippetRepository}, "blob": {apitest.SightSnippetCommit + "/" + apitest.SightSnippetPath}, "from": {"1"},
	}.Encode()
}

func sightHiddenDaemon(t *testing.T) string {
	daemon := httptest.NewServer(http.NotFoundHandler())
	testcleanup.Add(t, daemon.Close)
	return daemon.URL
}
