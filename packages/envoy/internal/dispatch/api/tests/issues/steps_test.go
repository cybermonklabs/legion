//go:build testhooks

package issues_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheDaemonWritesAStepAndAReaderReadsIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	id := uuid.NewString()

	started := apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))
	if started.StartedAt == nil || !started.StartedAt.Equal(apitest.StepStart) || started.Result != "" || started.EndedAt != nil {
		t.Fatalf("the start's answer is %s, want the run started at %s and not ended", apitest.AsJSON(t, started), apitest.StepStart)
	}
	ended := apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerEnd(apitest.DaemonSessionOf("LEG"), "passed", apitest.StepEnd))

	read := apitest.ReadSteps(t, handler, issue)
	if read.Issue != issue || len(read.Tasks) != 1 || read.Tasks[0].Task != "default" || len(read.Tasks[0].Steps) != 1 {
		t.Fatalf("the read of %s is %+v, want the one task default with one step", issue, read)
	}
	want := model.StepRecord{
		ID: id, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Model: "anthropic/claude-opus-5",
		Generation: 1, Attempt: 1, StartedAt: &apitest.StepStart, EndedAt: &apitest.StepEnd, Result: "passed",
	}
	if got := apitest.AsJSON(t, read.Tasks[0].Steps[0]); got != apitest.AsJSON(t, want) {
		t.Fatalf("the read lists\n%s\nwant\n%s", got, apitest.AsJSON(t, want))
	}
	if got := apitest.AsJSON(t, ended); got != apitest.AsJSON(t, want) {
		t.Fatalf("the end's answer is\n%s\nwant the record as the read lists it\n%s", got, apitest.AsJSON(t, want))
	}
	raw := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
	for _, absent := range []string{`"returned_to":null`, `"report":null`} {
		if !strings.Contains(raw, absent) {
			t.Fatalf("the read %s does not carry %s", raw, absent)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARunsSessionReportAndGenerationComeBackAsWritten(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	id, report := uuid.NewString(), uuid.NewString()
	identity := apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("LEG")), map[string]any{"generation": 2})
	started := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(identity, map[string]any{
		"agent": "legion-leg-leg-1-implementer", "started_at": apitest.StepStart,
	}))
	if started.Session != "" || started.Model != "" {
		t.Fatalf("the start answers %s, want no session and no model yet", apitest.AsJSON(t, started))
	}
	ended := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(identity, map[string]any{
		"result": "failed", "ended_at": apitest.StepEnd, "model": "anthropic/claude-opus-5",
		"session": "ses_implementer_run", "report": strings.ToUpper(report), "returned_to": 1,
	}))

	returned := 1
	want := model.StepRecord{
		ID: id, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Session: "ses_implementer_run",
		Model: "anthropic/claude-opus-5", Generation: 2, Attempt: 1, StartedAt: &apitest.StepStart,
		EndedAt: &apitest.StepEnd, Result: "failed", ReturnedTo: &returned, Report: &report,
	}
	if got := apitest.AsJSON(t, ended); got != apitest.AsJSON(t, want) {
		t.Fatalf("the end's answer is\n%s\nwant\n%s", got, apitest.AsJSON(t, want))
	}
	again := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(identity, map[string]any{
		"result": "failed", "ended_at": apitest.StepEnd, "session": "ses_a_later_session",
	}))
	if got := apitest.AsJSON(t, again); got != apitest.AsJSON(t, want) {
		t.Fatalf("the repeated end's answer is\n%s\nwant the first end's session\n%s", got, apitest.AsJSON(t, want))
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || apitest.AsJSON(t, steps[0]) != apitest.AsJSON(t, want) {
		t.Fatalf("the read lists %+v, want the one record\n%s", steps, apitest.AsJSON(t, want))
	}
}

func TestStepsWithholdRosterOnlyConversation(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	const agent = "same-worker-name"
	const rosterOnly = "4f2f1e23-e67a-4d02-9df8-4cb99e36aa10"
	const unknown = "4f2f1e23-e67a-4d02-9df8-4cb99e36aa11"
	const liveSession = "4f2f1e23-e67a-4d02-9df8-4cb99e36aa12"
	const firstSession = "first-worker-conversation"
	const secondSession = "second-worker-conversation"

	tour.Listener.Mu.Lock()
	tour.Listener.Sessions = []map[string]any{
		{"session_id": rosterOnly, "title": agent, "roles": []string{}, "state": "live"},
		{"session_id": liveSession, "title": agent, "roles": []string{}, "state": "live"},
	}
	tour.Listener.Mu.Unlock()
	tour.AgentStream.SetResponder(rosterOnly, false)
	tour.AgentStream.SetReplay(liveSession, []byte(`{"v":1,"type":"replay","frames":[]}`))
	tour.AgentStream.SetHistory(liveSession, contracts.AgentStreamHistoryProbe,
		[]byte(`{"v":1,"kind":"history","session_id":"`+liveSession+`","frames":[]}`))
	roster := apitest.WantStatus(t, "read the actual roster", apitest.DispatchRequest(t, tour.Handler,
		http.MethodGet, "/api/v1/agents", nil, "alice"), http.StatusOK)
	rows := apitest.DecodeBody[[]struct {
		Session string `json:"session_id"`
	}](t, roster)
	listed := func(session string) bool {
		for _, row := range rows {
			if row.Session == session {
				return true
			}
		}
		return false
	}
	if len(rows) != 2 || !listed(rosterOnly) || !listed(liveSession) {
		t.Fatalf("roster = %s, want %q and %q", roster.Body, rosterOnly, liveSession)
	}

	firstRoot := seedStepConversation(t, tour.Database, issue.Key, firstSession, "The first run kept the parser.")
	secondRoot := seedStepConversation(t, tour.Database, issue.Key, secondSession, "The second run replaced the parser.")
	nameRoot := seedStepConversation(t, tour.Database, issue.Key, agent, "A different conversation under the agent name.")
	runs := []struct {
		id, session, root string
	}{
		{uuid.NewString(), firstSession, firstRoot},
		{uuid.NewString(), secondSession, secondRoot},
		{uuid.NewString(), rosterOnly, ""},
		{uuid.NewString(), unknown, ""},
		{uuid.NewString(), liveSession, ""},
	}
	for i, run := range runs {
		started := apitest.StepStart.Add(time.Duration(i) * time.Hour)
		tour.WriteStep(t, issue, run.id, apitest.WithFields(apitest.TourStepStart(), map[string]any{
			"agent": agent, "session": run.session, "started_at": started,
			"ended_at": started.Add(time.Minute), "result": "passed",
		}))
	}

	for _, version := range stepRouteVersions {
		t.Run(strings.TrimPrefix(version, "/api/"), func(t *testing.T) {
			records, eligible := readStepConversations(t, tour.Handler, version, issue.Key, "alice")
			if len(records) != len(runs) {
				t.Fatalf("Steps returned %+v, want %d runs", records, len(runs))
			}
			for _, run := range runs {
				index := slices.IndexFunc(records, func(record model.StepRecord) bool { return record.ID == run.id })
				if index < 0 {
					t.Fatalf("Steps did not return run %s", run.id)
				}
				record := records[index]
				if record.Agent != agent || record.Session != run.session {
					t.Errorf("run %s returned agent %q and session %q, want %q and %q", run.id, record.Agent, record.Session, agent, run.session)
				}
				checkStepConversationDestination(t, tour.Handler, version, "alice", record.Session, run.root)
			}
			checkStepConversationDestination(t, tour.Handler, version, "alice", agent, nameRoot)
			liveProbe := apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
				version+"/agents/"+liveSession+"/stream/history?before="+contracts.AgentStreamHistoryProbe, nil, "alice")
			apitest.WantStatus(t, "the live session's history probe", liveProbe, http.StatusOK)
			for _, session := range []string{rosterOnly, unknown} {
				get := apitest.DispatchRequest(t, tour.Handler, http.MethodGet,
					version+"/agents/"+session+"/stream/history?before="+contracts.AgentStreamHistoryProbe, nil, "alice")
				t.Run("an unanswered history probe for "+session, func(t *testing.T) {
					apitest.RequireRefused(t, get, http.StatusConflict, apicode.AgentHistoryNoAnswer.Name())
				})
			}
			if want := []string{liveSession, firstSession, secondSession}; !slices.Equal(eligible, want) {
				t.Errorf("conversation_sessions = %v, want %v; roster-only %s and unknown %s have empty destinations", eligible, want, rosterOnly, unknown)
			}
		})
	}

	t.Run("private executing team", checkStepsWithholdPrivateExecutingTeamConversation)
}

func checkStepsWithholdPrivateExecutingTeamConversation(t *testing.T) {
	t.Helper()
	source := testserver.NewTaskWorkflowRig(t)
	executor, team, attempt := issuestest.TakeNativeStepFromPrivateTeam(t, source)
	apitest.SeedSnapshotReader(t, source.Database)
	const session = "private-executing-team-conversation"
	const unknown = "unknown-executing-team-conversation"
	worker := executor.Worker(t, session)
	apitest.WantStatus(t, "confirm the private team's launch", source.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, executor.Daemon, map[string]any{
			"team_run": team, "session": worker.Token, "binding_id": uuid.NewString(),
			"readiness_revision": source.LaunchRevision(t, attempt),
		}), http.StatusOK)
	root := seedStepConversation(t, source.Database, executor.Issue.Key, session, "The private team's implementation.")
	apitest.SeedExec(t, source.Database, "record the private team's project as the one its worker works in",
		`insert into session_projects (session_id, project_key) values ($1, $2) on conflict do nothing`,
		session, core.LegionProjectOfForTest(executor.Issue.Key))

	login := apitest.SnapshotReader
	reader := testserver.TourPerson(login)
	apitest.WantStatus(t, "verify the viewer cannot read the executing team's issue", executor.Call(t,
		http.MethodGet, "/workflow", reader, nil), http.StatusNotFound)
	for _, version := range stepRouteVersions {
		records, eligible := readStepConversations(t, source.Handler, version, source.Issue.Key, login)
		if len(records) != 0 || len(eligible) != 0 {
			t.Errorf("%s leaked the private team's run or conversation: records=%+v, conversation_sessions=%v", version, records, eligible)
		}
		checkStepConversationDestination(t, source.Handler, version, login, session, "")
		checkStepConversationDestination(t, source.Handler, version, login, unknown, "")
	}

	grant := "/api/v2/projects/" + core.LegionProjectOfForTest(executor.Issue.Key) + "/access/persons/" + login
	apitest.WantStatus(t, "grant the same viewer access to the executing team", apitest.DispatchRequest(t, source.Handler,
		http.MethodPut, grant, nil, "alice"), http.StatusOK)
	apitest.WantStatus(t, "verify the viewer can now read the executing team's issue", executor.Call(t,
		http.MethodGet, "/workflow", reader, nil), http.StatusOK)
	for _, version := range stepRouteVersions {
		records, eligible := readStepConversations(t, source.Handler, version, source.Issue.Key, login)
		if len(records) != 1 || records[0].ID != attempt || records[0].Session != session {
			t.Fatalf("%s after granting team access returned %+v, want run %s for session %s", version, records, attempt, session)
		}
		if !slices.Equal(eligible, []string{session}) {
			t.Errorf("%s after granting team access: conversation_sessions = %v, want [%s]", version, eligible, session)
		}
		checkStepConversationDestination(t, source.Handler, version, login, records[0].Session, root)
	}
}

// A session whose conversation the reader cannot open is not named to it, though the session ran on
// a public issue and its conversation's root is a message on that issue: the conversation page
// answers that reader with no root, because the session also worked in a private project that the
// reader does not see. Steps names each session to a reader who sees every row, as the page shows
// it each root.
func TestStepsNameAConversationOnlyToAReaderWhoMayOpenIt(t *testing.T) {
	t.Parallel()
	const (
		member, outsider              = apitest.BrokerTestPerson, "outsider@example.com"
		publicProject, privateProject = apitest.BrokerTestProject, apitest.PrivateTestProject
		publicWorker                  = "ses_a_worked_in_the_public_project"
		bothWorker                    = "ses_b_worked_in_both_projects"
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	issue := rig.Issue(t, publicProject, "A public issue with recorded runs", nil)
	daemon := testserver.NewBrokerCaller(t)
	daemonToken := "steps-daemon-" + daemon.Jkt
	rig.Broker.Says(daemonToken, testserver.LiveDaemonTokenOf(daemon.Jkt, publicProject))
	roots := map[string]string{}
	for i, session := range []string{publicWorker, bothWorker} {
		started := apitest.StepStart.Add(time.Duration(i) * time.Hour)
		run := apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(publicProject)), map[string]any{
			"session": session, "started_at": started, "ended_at": started.Add(time.Minute), "result": "passed",
		})
		apitest.WantStatus(t, "record the run of "+session, rig.Serve(daemon.Presenting(t, http.MethodPut,
			"/api/v1/issues/"+issue+"/steps/"+uuid.NewString(), daemonToken, run)), http.StatusOK)
		roots[session] = seedStepConversation(t, rig.Database, issue, session, "The run of "+session+".")
	}
	apitest.SeedExec(t, rig.Database, "record where the sessions worked", `
		insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3), ($2, $4)
		on conflict do nothing`, publicWorker, bothWorker, publicProject, privateProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)

	check := func(t *testing.T, login string, want []string) {
		t.Helper()
		for _, version := range stepRouteVersions {
			records, named := readStepConversations(t, rig.Handler, version, issue, login)
			if len(records) != 2 {
				t.Fatalf("%s as %s returned %+v, want the two runs", version, login, records)
			}
			if !slices.Equal(named, want) {
				t.Errorf("%s as %s names conversation_sessions %v, want %v", version, login, named, want)
			}
			for _, session := range []string{publicWorker, bothWorker} {
				root := ""
				if slices.Contains(want, session) {
					root = roots[session]
				}
				checkStepConversationDestination(t, rig.Handler, version, login, session, root)
			}
		}
	}
	t.Run("while no project is private", func(t *testing.T) {
		check(t, outsider, []string{publicWorker, bothWorker})
		check(t, member, []string{publicWorker, bothWorker})
	})
	rig.MakePrivate(t)
	t.Run("once a project is private", func(t *testing.T) {
		check(t, outsider, []string{publicWorker})
		check(t, member, []string{publicWorker, bothWorker})
	})
}

// A conversation that began with a post of the comments alone is one that a reader can open: a direct
// post to the run's session, and a comment on the issue that mentions it. A run whose session has
// neither is not named.
func TestStepsNameAConversationThatACommentBegan(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Runs whose conversations are comments")
	const direct, mentioned, silent = "ses-direct", "ses-mentioned", "ses-silent"
	for i, session := range []string{direct, mentioned, silent} {
		apitest.PutStepOK(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")),
			map[string]any{"session": session, "started_at": apitest.StepStart.Add(time.Duration(i) * time.Minute)}))
	}
	post := func(path string, body map[string]any) string {
		t.Helper()
		return testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice"))
	}
	roots := map[string]string{
		direct: post("/api/v2/agents/"+direct+"/comments", map[string]any{"body": "Take the run.", "delivery": "btw"}),
		mentioned: post("/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "Take the other run.", "mentions": []map[string]any{{"target": "session:" + mentioned}}, "delivery": "btw",
		}),
	}
	if _, named := readStepConversations(t, handler, "/api/v1", issue, "alice"); !slices.Equal(named, []string{direct, mentioned}) {
		t.Errorf("conversation_sessions = %v, want %s, which a direct post was written to, and %s, which a comment mentions", named, direct, mentioned)
	}
	for _, session := range []string{direct, mentioned, silent} {
		page := apitest.DecodeBody[core.PageForTest[model.Comment]](t, apitest.WantStatus(t, "read the conversation of "+session,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents/"+session+"/comments", nil, "alice"), http.StatusOK))
		var ids []string
		for _, comment := range page.Items {
			ids = append(ids, comment.ID)
		}
		if root := roots[session]; root == "" && len(ids) != 0 || root != "" && !slices.Equal(ids, []string{root}) {
			t.Errorf("the conversation of %s lists %v, want %q alone", session, ids, root)
		}
	}
}

func seedStepConversation(t *testing.T, database *store.Store, issue, session, body string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, database, "store the session's conversation root", `
		insert into comments (id, issue_key, author, body, moved)
		values ($1, $2, '{"kind":"user","id":"alice"}', $3, true)`, id, issue, body)
	apitest.SeedExec(t, database, "store the root's mention", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:' || $2::text, 'btw', $2)`, id, session)
	apitest.SeedExec(t, database, "store the root's first delivery", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session)
		values ($1, 'session:' || $2::text, 1, 'btw', $2, 'sent', true)`, id, session)
	return id
}

func readStepConversations(t *testing.T, handler http.Handler, version, issue, login string) ([]model.StepRecord, []string) {
	t.Helper()
	base := version + "/issues/" + issue
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, "read "+path+" as "+login,
			apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
	}
	read := get(base + "/steps")
	if version == "/api/v1" {
		answer := apitest.DecodeBody[struct {
			Tasks    []model.StepTask `json:"tasks"`
			Eligible []string         `json:"conversation_sessions"`
		}](t, read)
		return apiissues.StepRecordsOf(answer.Tasks), answer.Eligible
	}
	steps := apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, read)
	tasks := apitest.DecodeBody[core.PageForTest[model.StepTask]](t, get(base+"/step-tasks"))
	if steps.Total != len(steps.Items) || !slices.EqualFunc(steps.Items, apiissues.StepRecordsOf(tasks.Items), func(a, b model.StepRecord) bool {
		return a.ID == b.ID && a.Agent == b.Agent && a.Session == b.Session
	}) {
		t.Fatalf("v2 Steps and step-tasks disagree on the recorded runs: %+v, %+v", steps, tasks)
	}
	runs := apitest.DecodeBody[apiissues.IssueRuns](t, get(base+"/runs?include=conversation_sessions"))
	if got, want := sortedRunIDs(runs.Runs), sortedRunIDs(steps.Items); !slices.Equal(got, want) {
		t.Fatalf("v2 runs answers the runs %v, want those of v2 Steps %v", got, want)
	}
	if runs.ConversationSessions == nil {
		t.Fatalf("v2 runs with include=conversation_sessions answers no conversation_sessions: %+v", runs)
	}
	return steps.Items, *runs.ConversationSessions
}

func checkStepConversationDestination(t *testing.T, handler http.Handler, version, login, session, root string) {
	t.Helper()
	path := version + "/agents/" + session + "/messages"
	response := apitest.WantStatus(t, "read "+path+" as "+login,
		apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
	var ids []string
	if version == "/api/v1" {
		for _, row := range apitest.DecodeBody[[]struct {
			Message model.Message `json:"message"`
		}](t, response) {
			ids = append(ids, row.Message.ID)
		}
	} else {
		page := apitest.DecodeBody[core.PageForTest[model.Message]](t, response)
		if page.Total != len(page.Items) {
			t.Errorf("%s as %s returned a count outside its page: %s", path, login, response.Body)
		}
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
	}
	var want []string
	if root != "" {
		want = []string{root}
	}
	if !slices.Equal(ids, want) {
		t.Errorf("%s as %s returned roots %v, want %v", path, login, ids, want)
	}
}

func TestASecondRunOfAStepAnswersAttemptTwo(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	first, second := uuid.NewString(), uuid.NewString()
	apitest.PutStepOK(t, handler, issue, first, apitest.ImplementerStart(daemon))
	apitest.PutStepOK(t, handler, issue, first, apitest.ImplementerEnd(daemon, "stopped", apitest.StepEnd))

	againStart, againEnd := apitest.StepEnd.Add(time.Minute), apitest.StepEnd.Add(time.Hour)
	started := apitest.PutStepOK(t, handler, issue, second, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"started_at": againStart}))
	if started.Attempt != 2 || started.Generation != 1 {
		t.Fatalf("the second run's start answers %s, want attempt 2 of generation 1", apitest.AsJSON(t, started))
	}
	ended := apitest.PutStepOK(t, handler, issue, second, apitest.ImplementerEnd(daemon, "passed", againEnd))
	want := model.StepRecord{
		ID: second, Issue: issue, Task: "default", Step: 2, Kind: "step", Role: "implementer",
		Type: "implementation", Agent: "legion-leg-leg-1-implementer", Model: "anthropic/claude-opus-5",
		Generation: 1, Attempt: 2, StartedAt: &againStart, EndedAt: &againEnd, Result: "passed",
	}
	if got := apitest.AsJSON(t, ended); got != apitest.AsJSON(t, want) {
		t.Fatalf("the second run's end answers\n%s\nwant\n%s", got, apitest.AsJSON(t, want))
	}
	steps := apitest.StepsOf(t, handler, issue)
	if len(steps) != 2 || steps[0].ID != first || steps[0].Attempt != 1 || apitest.AsJSON(t, steps[1]) != apitest.AsJSON(t, want) {
		t.Fatalf("the read lists %+v, want the first run at attempt 1 and then\n%s", steps, apitest.AsJSON(t, want))
	}
}

func TestTheReadListsTasksInTheOrderOfTheirFirstStep(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	run := func(task string, place int, at time.Time) string {
		id := uuid.NewString()
		apitest.PutStepOK(t, handler, issue, id, map[string]any{
			"actor": daemon, "task": task, "step": place, "kind": "step", "role": "implementer",
			"type": "implementation", "generation": 1, "started_at": at,
		})
		return id
	}
	firstDocs := run("docs", 1, apitest.StepStart)
	code := run("default", 1, apitest.StepStart.Add(time.Minute))
	secondDocs := run("docs", 2, apitest.StepStart.Add(2*time.Minute))

	read := apitest.ReadSteps(t, handler, issue)
	var got []string
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			got = append(got, task.Task+"/"+step.ID)
		}
	}
	want := []string{"docs/" + firstDocs, "docs/" + secondDocs, "default/" + code}
	if !slices.Equal(got, want) {
		t.Fatalf("the read lists %v, want %v", got, want)
	}
}

// A person or an unproven credential naming the wrong session cannot write a daemon step.
func TestAWriteThatNamesAnotherSessionIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	path := "/api/v1/issues/" + issue + "/steps/"

	person := apitest.DispatchRequest(t, handler, http.MethodPut, path+uuid.NewString(), apitest.ImplementerStart(nil), "alice")
	apitest.RequireRefused(t, person, http.StatusForbidden, contracts.StepWriterCode)
	for _, session := range []string{core.LegionDaemonSessionPrefixForTest + "OTHER", "ses_agent"} {
		refused := apitest.SessionRequest(t, handler, http.MethodPut, path+uuid.NewString(), apitest.ImplementerStart(map[string]any{"kind": "session", "id": session}))
		t.Run("a write as "+session, func(t *testing.T) {
			apitest.RequireRefused(t, refused, http.StatusForbidden, contracts.StepWriterCode)
		})
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(steps))
	}

	id := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != id {
		t.Fatalf("the daemon's write left %+v, want the one record %s", steps, id)
	}
}

func TestAClosedIssueTakesItsMergeRecord(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	apitest.CloseIssue(t, handler, issue)

	apitest.AssertRefusedOnClosedIssue(t, "a handoff", apitest.PostHandoff(t, handler, issue, "implement", `{}`))
	id := uuid.NewString()
	merged := apitest.PutStepOK(t, handler, issue, id, map[string]any{
		"actor": apitest.DaemonSessionOf("LEG"), "task": "default", "step": 0, "kind": "merge", "role": "merger",
		"generation": 1, "result": "passed", "ended_at": apitest.StepEnd,
	})
	if merged.Kind != "merge" || merged.Step != 0 || merged.Agent != "" || merged.Result != "passed" || merged.Attempt != 1 {
		t.Fatalf("the merge record is %s, want a merge at step 0 with no agent, passed, attempt 1", apitest.AsJSON(t, merged))
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != id {
		t.Fatalf("the closed issue's read lists %+v, want its merge record", steps)
	}
}

func TestAnUnknownIssueIsIssueNotFound(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")

	missing := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/LEG-999/steps/"+uuid.NewString(),
		apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")), "alice")
	apitest.RequireRefused(t, missing, http.StatusNotFound, "ISSUE_NOT_FOUND", "LEG-999")
	unrouted := apitest.SessionRequest(t, handler, http.MethodPut, "/api/v1/issues/LEG-999/no-such-records/"+uuid.NewString(),
		apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))
	if unrouted.Code != http.StatusNotFound || strings.Contains(unrouted.Body.String(), "ISSUE_NOT_FOUND") {
		t.Fatalf("a write to a route no row serves: status=%d body=%s, want a 404 without ISSUE_NOT_FOUND", unrouted.Code, unrouted.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUnknownIssueReadsAsTheIssueRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "An issue Legion never ran")

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/LEG-999", nil, "alice")
	apitest.RequireRefused(t, read, http.StatusNotFound, "NOT_FOUND")
	steps := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/LEG-999/steps", nil, "alice")
	if steps.Code != read.Code || strings.TrimSpace(steps.Body.String()) != strings.TrimSpace(read.Body.String()) {
		t.Fatalf("the steps of LEG-999: status=%d body=%s, want the issue read's status=%d body=%s",
			steps.Code, steps.Body.String(), read.Code, read.Body.String())
	}
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, steps); strings.HasPrefix(refusal.Error, "no route") {
		t.Fatalf("the steps of LEG-999 answer the router's refusal %q, want the handler's", refusal.Error)
	}

	held := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice")
	if want := `{"issue":"` + issue + `","tasks":[]}`; held.Code != http.StatusOK || strings.TrimSpace(held.Body.String()) != want {
		t.Fatalf("the steps of %s, which no step ran on: status=%d body=%s, want 200 %s", issue, held.Code,
			held.Body.String(), want)
	}
}

func TestTheStepsOfAnUnknownIssueAreNotFoundEvenWhereThePlanReadFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options testserver.TestServerOptions
	}{
		{"plain", testserver.TestServerOptions{}},
		{"the plan read fails", testserver.TestServerOptions{Tracer: &apitest.FailingStatement{Marker: "then v.to_id::jsonb end"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler, _, _ := testserver.NewTestServer(t, row.options)
			for path, code := range map[string]string{
				"/api/v1/issues/LEG-999/steps":      "NOT_FOUND",
				"/api/v2/issues/LEG-999/steps":      "ISSUE_NOT_FOUND",
				"/api/v2/issues/LEG-999/step-tasks": "ISSUE_NOT_FOUND",
			} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response); response.Code != http.StatusNotFound || refusal.Code != code {
					t.Errorf("GET %s answered %d %s, want 404 %s", path, response.Code, response.Body.String(), code)
				}
			}
		})
	}
}

func TestAStepWriteAppendsItsEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")

	const id = "7a1c0d2e-3b4f-4a5b-8c6d-7e8f9a0b1c2d"
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(daemon))
	recorded := apitest.StepEventsOf(t, database, issue)
	if len(recorded) != 1 {
		t.Fatalf("the start appended %d step.recorded events, want one", len(recorded))
	}
	start := recorded[0]
	if start.Actor.Kind != "session" || start.Actor.ID != core.LegionDaemonSessionOfForTest(issue) || start.Notify {
		t.Fatalf("the start's event is by %+v, notify %t, want the daemon's session %s and no wake",
			start.Actor, start.Notify, core.LegionDaemonSessionOfForTest(issue))
	}
	if read := apitest.StepRead(t, handler, issue, id); !reflect.DeepEqual(start.Record.StepRecord, read) {
		t.Fatalf("the start's event carries %+v, want the record the steps read lists, %+v", start.Record.StepRecord, read)
	}
	if run := start.Record.StepRecord; run.ID != id || run.Issue != issue || run.Task != "default" || run.Step != 2 ||
		run.Kind != "step" || run.Role != "implementer" || run.Type != "implementation" || run.Generation != 1 ||
		run.Agent != "legion-leg-leg-1-implementer" || run.StartedAt == nil || !run.StartedAt.Equal(apitest.StepStart) ||
		run.EndedAt != nil || run.Result != "" || run.Attempt != 1 {
		t.Fatalf("the start's event carries %+v, want run %s of %s: the implementer's step 2 of task default, generation 1, attempt 1, its agent, started at %s",
			run, id, issue, apitest.StepStart)
	}
	wantStart := []string{"issue", "generation", "task", "kind", "step", "role", "type", "agent", "started_at"}
	if !slices.Equal(start.Record.Changed, wantStart) {
		t.Fatalf("the start's event names %v changed, want %v", start.Record.Changed, wantStart)
	}

	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(daemon))
	if again := apitest.StepEventsOf(t, database, issue); len(again) != 1 {
		t.Fatalf("the start sent again left %d step.recorded events, want the one the first write appended", len(again))
	}

	apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.ImplementerEnd(daemon, "failed", apitest.StepEnd), map[string]any{"returned_to": 1}))
	recorded = apitest.StepEventsOf(t, database, issue)
	if len(recorded) != 2 {
		t.Fatalf("the end left %d step.recorded events, want the start's and its own", len(recorded))
	}
	end := recorded[1]
	if read := apitest.StepRead(t, handler, issue, id); !reflect.DeepEqual(end.Record.StepRecord, read) {
		t.Fatalf("the end's event carries %+v, want the record the steps read lists, %+v", end.Record.StepRecord, read)
	}
	if run := end.Record.StepRecord; run.Result != "failed" || run.ReturnedTo == nil || *run.ReturnedTo != 1 ||
		run.EndedAt == nil || !run.EndedAt.Equal(apitest.StepEnd) || run.Model != "anthropic/claude-opus-5" ||
		run.StartedAt == nil || !run.StartedAt.Equal(apitest.StepStart) || run.ID != id {
		t.Fatalf("the end's event carries %+v, want run %s failed back to step 1, ended at %s by anthropic/claude-opus-5, still started at %s: a send-back names the step it went back to",
			run, id, apitest.StepEnd, apitest.StepStart)
	}
	wantEnd := []string{"model", "result", "ended_at", "returned_to"}
	if !slices.Equal(end.Record.Changed, wantEnd) {
		t.Fatalf("the end's event names %v changed, want %v", end.Record.Changed, wantEnd)
	}
	apitest.OwnedByNoIssue(t, issue, recorded)
}

func TestEachStepRouteNamesTheFieldsItSet(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Runs written by each route")
	daemon := apitest.DaemonSessionOf("LEG")
	retro, drawn, committed := uuid.NewString(), uuid.NewString(), uuid.NewString()
	started := map[string]any{"started_at": apitest.StepStart.Format(time.RFC3339)}
	apitest.PutStepOK(t, handler, issue, retro, apitest.WithFields(apitest.RetroIdentity(daemon, 1), started))
	apitest.PutStepOK(t, handler, issue, drawn, apitest.WithFields(apitest.StepIdentity(daemon), started))
	apitest.PutStepOK(t, handler, issue, committed, apitest.WithFields(apitest.StepIdentity(daemon), started))
	for _, write := range []struct {
		name, id, route string
		body            map[string]any
		changed         []string
	}{
		{"a rating", retro, "rating", apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."}), []string{"rating", "rating_reason"}},
		{"an experiment", drawn, "experiment", apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}), []string{"experiment", "variant"}},
		{"a commit set", committed, "commit-set", apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX, "fix_check": "k-ci"}), []string{"start_commit", "fix_check"}},
	} {
		before := len(apitest.StepEventsOf(t, database, issue))
		response := apitest.DaemonStepRequest(t, handler, "/api/v1/issues/"+issue+"/steps/"+write.id+"/"+write.route, write.body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s, want 200", write.name, response.Code, response.Body.String())
		}
		recorded := apitest.StepEventsOf(t, database, issue)
		if len(recorded) != before+1 {
			t.Fatalf("%s appended %d step.recorded events, want one", write.name, len(recorded)-before)
		}
		event := recorded[len(recorded)-1].Record
		if event.ID != write.id || !slices.Equal(event.Changed, write.changed) {
			t.Fatalf("%s's event names run %s and %v changed, want run %s and %v", write.name, event.ID, event.Changed, write.id, write.changed)
		}
		if read := apitest.StepRead(t, handler, issue, write.id); !reflect.DeepEqual(event.StepRecord, read) {
			t.Fatalf("%s's event carries %+v, want the record the steps read lists, %+v", write.name, event.StepRecord, read)
		}
	}
}

func TestARecordWriteRolledBackAppendsNoEventAndNoRecord(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_record_event() returns trigger language plpgsql as $$
		begin raise exception 'no record event'; end $$;
		create trigger refuse_record_event before insert on events
		for each row when (new.type in ('step.recorded', 'plan.recorded')) execute function refuse_record_event()
	`); err != nil {
		t.Fatalf("refuse the record events in the database: %v", err)
	}
	plans := func() int {
		read, err := workflowstore.IssuesPlans(t.Context(), database.Pool, []string{issue})
		if err != nil {
			t.Fatalf("read the plans of %s: %v", issue, err)
		}
		return len(read[issue].Versions)
	}

	step, plan := uuid.NewString(), uuid.NewString()
	if refused := apitest.PutStep(t, handler, issue, step, apitest.ImplementerStart(daemon)); refused.Code != http.StatusInternalServerError {
		t.Fatalf("the step write whose event the database refused: status=%d body=%s, want 500", refused.Code, refused.Body.String())
	}
	if refused := apitest.PutPlanRecord(t, handler, issue, plan, apitest.DefaultPlanBody(daemon, 1)); refused.Code != http.StatusInternalServerError {
		t.Fatalf("the plan write whose event the database refused: status=%d body=%s, want 500", refused.Code, refused.Body.String())
	}
	if steps, versions := len(apitest.StepsOf(t, handler, issue)), plans(); steps != 0 || versions != 0 {
		t.Fatalf("the issue holds %d step records and %d plan versions after the rolled-back writes, want none: a record outlived its event", steps, versions)
	}
	if steps, planned := len(apitest.StepEventsOf(t, database, issue)), len(apitest.PlanEventsOf(t, database, issue)); steps != 0 || planned != 0 {
		t.Fatalf("the rolled-back writes left %d step.recorded and %d plan.recorded events, want none", steps, planned)
	}

	if _, err := database.Pool.Exec(t.Context(), `drop trigger refuse_record_event on events`); err != nil {
		t.Fatalf("take the refusal off: %v", err)
	}
	apitest.PutStepOK(t, handler, issue, step, apitest.ImplementerStart(daemon))
	apitest.PutPlanRecordOK(t, handler, issue, plan, apitest.DefaultPlanBody(daemon, 1))
	if steps, versions := len(apitest.StepsOf(t, handler, issue)), plans(); steps != 1 || versions != 1 {
		t.Fatalf("with the refusal gone the writes left %d step records and %d plan versions, want one of each", steps, versions)
	}
	if steps, planned := len(apitest.StepEventsOf(t, database, issue)), len(apitest.PlanEventsOf(t, database, issue)); steps != 1 || planned != 1 {
		t.Fatalf("with the refusal gone the writes left %d step.recorded and %d plan.recorded events, want one of each", steps, planned)
	}
}

type issueRowState struct {
	Version   string
	LastSeq   int64
	UpdatedAt time.Time
}

func issueRowStateOf(t *testing.T, database *store.Store, key string) issueRowState {
	t.Helper()
	var state issueRowState
	if err := database.Pool.QueryRow(t.Context(), `select xmin::text, last_seq, updated_at from issues where key = $1`,
		key).Scan(&state.Version, &state.LastSeq, &state.UpdatedAt); err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return state
}

func TestAStepWriteLeavesTheIssueRowAlone(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run that moves nothing of its issue")
	daemon := apitest.DaemonSessionOf("LEG")
	before := issueRowStateOf(t, database, issue)

	id := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(daemon))
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerEnd(daemon, "passed", apitest.StepEnd))
	if after := issueRowStateOf(t, database, issue); after != before {
		t.Fatalf("a step's start and end moved the row of %s from %+v to %+v, want it as it was", issue, before, after)
	}
	if recorded := apitest.StepEventsOf(t, database, issue); len(recorded) != 2 {
		t.Fatalf("the start and the end appended %d step.recorded events, want two", len(recorded))
	}
	if listed := apitest.IssueEventsOfType(t, handler, issue, model.StepRecordedEventType); len(listed) != 0 {
		t.Fatalf("the events of %s list %d step.recorded, want none: no issue owns a record", issue, len(listed))
	}
}

func TestAFencedWriteAfterAStepWriteLands(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A fenced write beside a run")
	daemon := apitest.DaemonSessionOf("LEG")
	reading := issueRowStateOf(t, database, issue).LastSeq

	run := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, run, apitest.ImplementerStart(daemon))
	if recorded := apitest.StepEventsOf(t, database, issue); len(recorded) != 1 || recorded[0].Record.ID != run {
		t.Fatalf("the step write left %d step.recorded events of %s, want one of run %s", len(recorded), issue, run)
	} else {
		apitest.OwnedByNoIssue(t, issue, recorded)
	}
	fenced := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": "Written beside a run", "expected_sequence": reading}, "alice")
	if fenced.Code != http.StatusOK {
		t.Fatalf("the write fenced on %d after a step write: status=%d body=%s, want 200: a step record is no event of the issue",
			reading, fenced.Code, fenced.Body.String())
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string]any{"title": "Written after a person's write", "expected_sequence": reading}, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "ISSUE_CHANGED" {
		t.Fatalf("the write fenced on %d after a person's write: status=%d body=%s, want 409 ISSUE_CHANGED",
			reading, refused.Code, refused.Body.String())
	}
}

func TestAStepWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	start := apitest.ImplementerStart(daemon)
	without := func(field string) map[string]any {
		body := maps.Clone(start)
		delete(body, field)
		return body
	}

	for _, row := range []struct {
		name, id string
		body     map[string]any
		field    string
	}{
		{"a kind that is no kind", "", apitest.WithFields(start, map[string]any{"kind": "phase"}), "kind"},
		{"a result that is no result", "", apitest.WithFields(start, map[string]any{"result": "done", "ended_at": apitest.StepEnd}), "result"},
		{"an end with no result", "", apitest.WithFields(start, map[string]any{"ended_at": apitest.StepEnd}), "ended_at"},
		{"a result with no end", "", apitest.WithFields(start, map[string]any{"result": "passed"}), "result"},
		{"a step returned to by a run that passed", "", apitest.WithFields(start, map[string]any{"result": "passed", "ended_at": apitest.StepEnd, "returned_to": 2}), "returned_to"},
		{"a retro returned to by a run that passed", "", apitest.WithFields(start, map[string]any{"result": "passed", "ended_at": apitest.StepEnd, "returned_to": 0}), "returned_to"},
		{"a returned_to below 0", "", apitest.WithFields(start, map[string]any{"result": "failed", "ended_at": apitest.StepEnd, "returned_to": -1}), "returned_to -1"},
		{"a step returned to by a write that names no result", "", apitest.WithFields(start, map[string]any{"returned_to": 2}), `this write's result is ""`},
		{"a first write with no task", "", without("task"), "does not name its task:"},
		{"a first write with no kind", "", without("kind"), "does not name its kind:"},
		{"a first write with no step", "", without("step"), "does not name its step:"},
		{"a first write with no role", "", without("role"), "does not name its role:"},
		{"a first write with no generation", "", without("generation"), "does not name its generation:"},
		{"a generation that is no run", "", apitest.WithFields(start, map[string]any{"generation": 0}), "generation"},
		{"a place below 0", "", apitest.WithFields(without("kind"), map[string]any{"step": -1}), "0 or more"},
		{"a step of kind step at place 0", "", apitest.WithFields(start, map[string]any{"step": 0}), "count from 1"},
		{"a retro at a step's place", "", apitest.WithFields(start, map[string]any{"kind": "retro", "type": ""}), "its step is 0"},
		{"a merge at a step's place", "", apitest.WithFields(start, map[string]any{"kind": "merge", "type": "", "role": "merger"}), "its step is 0"},
		{"a role that is no role", "", apitest.WithFields(start, map[string]any{"role": "Implementer"}), "role"},
		{"a type that is no type", "", apitest.WithFields(start, map[string]any{"type": "Review"}), "type"},
		{"a retro with a type", "", apitest.WithFields(start, map[string]any{"kind": "retro", "step": 0}), "type"},
		{"a merge with a type", "", apitest.WithFields(start, map[string]any{"kind": "merge", "step": 0, "role": "merger"}), "type"},
		{"a report that is no uuid", "", apitest.WithFields(start, map[string]any{"result": "passed", "ended_at": apitest.StepEnd, "report": "plan-1"}), "report"},
		{"a task that is no task id", "", apitest.WithFields(start, map[string]any{"task": "Default"}), "task"},
		{"an id that is no uuid", "not-a-uuid", start, "id"},
		{"a start before the UTC year range", "", apitest.WithFields(start, map[string]any{"started_at": "0000-01-01T00:00:00+01:00"}), "started_at"},
		{"a start after the UTC year range", "", apitest.WithFields(start, map[string]any{"started_at": "9999-12-31T23:59:59-01:00"}), "started_at"},
		{"an end before the UTC year range", "", apitest.WithFields(start, map[string]any{"result": "failed", "ended_at": "0000-01-01T00:00:00+01:00"}), "ended_at"},
		{"an end after the UTC year range", "", apitest.WithFields(start, map[string]any{"result": "failed", "ended_at": "9999-12-31T23:59:59-01:00"}), "ended_at"},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := cmp.Or(row.id, uuid.NewString())
			apitest.RequireRefused(t, apitest.PutStep(t, handler, issue, id, row.body), http.StatusBadRequest, contracts.StepInputCode, row.field)
		})
	}
	for name, raw := range map[string]string{
		"a body that is not JSON":   `{"task":`,
		"a step that is no number":  `{"actor":{"kind":"session","id":"legion-daemon:LEG"},"step":"two"}`,
		"a start that is no moment": `{"actor":{"kind":"session","id":"legion-daemon:LEG"},"started_at":"yesterday"}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+uuid.NewString(), bytes.NewReader([]byte(raw)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer agent-token")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_JSON")
		})
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(steps))
	}
}

func TestAStepMomentAtTheUTCYearBoundsIsReadable(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	for _, row := range []struct{ input, want string }{
		{"0000-01-01T01:00:00+01:00", "0000-01-01T00:00:00Z"},
		{"9999-12-31T22:59:59-01:00", "9999-12-31T23:59:59Z"},
	} {
		id := uuid.NewString()
		written := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")), map[string]any{"started_at": row.input}))
		if written.StartedAt == nil || written.StartedAt.Format(time.RFC3339Nano) != row.want {
			t.Fatalf("the write of %s answers %s, want start %s", row.input, apitest.AsJSON(t, written), row.want)
		}
		if step := apitest.StepOf(t, handler, issue, id); step.StartedAt == nil || step.StartedAt.Format(time.RFC3339Nano) != row.want {
			t.Fatalf("the read lists %s, want start %s", apitest.AsJSON(t, step), row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoPutsOfOneStepAtOneTimeKeepBoth(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	start := apitest.ImplementerStart(daemon)
	end := apitest.ImplementerEnd(daemon, "passed", apitest.StepEnd)

	const rounds = 20
	ids := make([]string, rounds)
	for round := range rounds {
		ids[round] = uuid.NewString()
		release := make(chan struct{})
		responses := make([]*httptest.ResponseRecorder, 2)
		var sent sync.WaitGroup
		for index, body := range []map[string]any{start, end} {
			request := handler.DaemonRequest(t, "/api/v1/issues/"+issue+"/steps/"+ids[round], body)
			sent.Go(func() {
				<-release
				responses[index] = httptest.NewRecorder()
				handler.ServeHTTP(responses[index], request)
			})
		}
		close(release)
		sent.Wait()
		for index, response := range responses {
			if response.Code != http.StatusOK {
				t.Fatalf("round %d, write %d: status=%d body=%s, want 200", round, index, response.Code, response.Body.String())
			}
		}
	}

	steps := apitest.StepsOf(t, handler, issue)
	byID := map[string]model.StepRecord{}
	for _, step := range steps {
		if _, twice := byID[step.ID]; twice {
			t.Fatalf("the read lists %s twice", step.ID)
		}
		byID[step.ID] = step
	}
	for round, id := range ids {
		step, listed := byID[id]
		if !listed || step.StartedAt == nil || !step.StartedAt.Equal(apitest.StepStart) || step.Agent == "" ||
			step.Result != "passed" || step.EndedAt == nil || !step.EndedAt.Equal(apitest.StepEnd) || step.Model == "" {
			t.Fatalf("round %d: the read lists %s, want the start's started_at and agent beside the end's result, ended_at and model", round, apitest.AsJSON(t, step))
		}
	}
	if len(steps) != rounds {
		t.Fatalf("the read lists %d records, want one for each of the %d rounds", len(steps), rounds)
	}
}

func TestAnEndPutTwiceKeepsItsFirstEnd(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	id := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerEnd(apitest.DaemonSessionOf("LEG"), "stopped", apitest.StepEnd))

	again := apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerEnd(apitest.DaemonSessionOf("LEG"), "passed", apitest.StepEnd.Add(time.Hour)))
	if again.Result != "stopped" || again.EndedAt == nil || !again.EndedAt.Equal(apitest.StepEnd) {
		t.Fatalf("the second end answers %s, want the first end, stopped at %s", apitest.AsJSON(t, again), apitest.StepEnd)
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].Result != "stopped" || !steps[0].EndedAt.Equal(apitest.StepEnd) {
		t.Fatalf("the read lists %+v, want the one run ended stopped at %s", steps, apitest.StepEnd)
	}
}

func TestTheExperimentRouteWritesTheVariantOfARun(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of an experiment")
	daemon := apitest.DaemonSessionOf("LEG")
	id := uuid.NewString()
	variant := func(step model.StepRecord) string {
		if step.Experiment == nil || step.Variant == nil {
			return fmt.Sprintf("%v/%v", step.Experiment, step.Variant)
		}
		return *step.Experiment + "/" + *step.Variant
	}

	written := apitest.PutExperiment(t, handler, issue, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}))
	if written.Code != http.StatusOK {
		t.Fatalf("write the variant of %s: status=%d body=%s, want 200", id, written.Code, written.Body.String())
	}
	if got := variant(apitest.DecodeBody[model.StepRecord](t, written)); got != "planning/b" {
		t.Fatalf("the write answers the variant %s, want planning/b", got)
	}
	apitest.PutStepOK(t, handler, issue, id, apitest.ImplementerStart(daemon))
	if step := apitest.StepOf(t, handler, issue, id); variant(step) != "planning/b" || step.StartedAt == nil {
		t.Fatalf("the read lists %s, want the run started with the variant planning/b", apitest.AsJSON(t, step))
	}

	dropped := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, dropped, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"experiment": "planning", "variant": "b"}))
	if step := apitest.StepOf(t, handler, issue, dropped); step.Experiment != nil || step.Variant != nil {
		t.Fatalf("the step route wrote the variant %s, want it dropped as a member the route does not declare", variant(step))
	}

	neither := apitest.PutExperiment(t, handler, issue, uuid.NewString(), apitest.StepIdentity(daemon))
	apitest.RequireRefused(t, neither, http.StatusBadRequest, contracts.StepInputCode)
	alone := apitest.PutExperiment(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning"}))
	apitest.RequireRefused(t, alone, http.StatusBadRequest, contracts.StepInputCode)
	bad := apitest.PutExperiment(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "Bad", "variant": "b"}))
	apitest.RequireRefused(t, bad, http.StatusBadRequest, contracts.StepInputCode)

	again := apitest.PutExperiment(t, handler, issue, id, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "a"}))
	if again.Code != http.StatusOK {
		t.Fatalf("write a second variant of %s: status=%d body=%s, want 200", id, again.Code, again.Body.String())
	}
	if step := apitest.StepOf(t, handler, issue, id); variant(step) != "planning/b" {
		t.Fatalf("after a second variant the read lists %s, want the first, planning/b", variant(step))
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 2 {
		t.Fatalf("the read lists %d records, want the two the taken writes made", len(steps))
	}
}

func TestAVariantIsTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of an experiment")
	run := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, run, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))
	pair := map[string]any{"experiment": "planning", "variant": "b"}

	for _, id := range []string{run, uuid.NewString()} {
		path := "/api/v1/issues/" + issue + "/steps/" + id + "/experiment"
		person := apitest.DispatchRequest(t, handler, http.MethodPut, path, apitest.WithFields(apitest.StepIdentity(nil), pair), "alice")
		t.Run("a person's variant of "+id, func(t *testing.T) {
			apitest.RequireRefused(t, person, http.StatusForbidden, contracts.StepWriterCode)
		})
		for _, session := range []string{core.LegionDaemonSessionPrefixForTest + "OTHER", "ses_agent"} {
			refused := apitest.SessionRequest(t, handler, http.MethodPut, path, apitest.WithFields(apitest.StepIdentity(map[string]any{"kind": "session", "id": session}), pair))
			t.Run("a variant of "+id+" as "+session, func(t *testing.T) {
				apitest.RequireRefused(t, refused, http.StatusForbidden, contracts.StepWriterCode)
			})
		}
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != run || steps[0].Experiment != nil || steps[0].Variant != nil {
		t.Fatalf("the refused variants left %s, want the one run %s, with no variant", apitest.AsJSON(t, steps), run)
	}

	written := apitest.PutExperiment(t, handler, issue, run, apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("LEG")), pair))
	if written.Code != http.StatusOK {
		t.Fatalf("the daemon's variant of %s: status=%d body=%s, want 200", run, written.Code, written.Body.String())
	}
	if step := apitest.StepOf(t, handler, issue, run); step.Experiment == nil || *step.Experiment != "planning" || step.Variant == nil || *step.Variant != "b" {
		t.Fatalf("after the daemon's write the read lists %s, want the run with the variant planning/b", apitest.AsJSON(t, step))
	}

	checkStepRouteRequiresProof(t, "/experiment", map[string]any{
		"experiment": "planning", "variant": "b", "result": "passed", "ended_at": apitest.StepEnd,
		"repo": "acme/widgets", "pull_request": 12,
	}, func(t *testing.T, run workflowstore.StepRead) {
		if run.Experiment == nil || run.Experiment.Experiment != "planning" || run.Experiment.Variant != "b" ||
			run.Result != "passed" || run.PullRequest == nil || run.PullRequest.Repo != "acme/widgets" || run.PullRequest.Number != 12 {
			t.Errorf("proven experiment did not store variant, result and pull request: %s", apitest.AsJSON(t, run))
		}
	})
}

func TestAStepReturnedToRetroKeepsPlaceZero(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	for _, endFirst := range []bool{false, true} {
		t.Run(strconv.FormatBool(endFirst), func(t *testing.T) {
			id := uuid.NewString()
			identity := map[string]any{
				"actor": apitest.DaemonSessionOf("LEG"), "task": "default", "step": 0, "kind": "merge",
				"role": "merger", "type": "", "agent": "legion-leg-leg-1-merger", "generation": 1,
			}
			start := apitest.WithFields(identity, map[string]any{"started_at": apitest.StepStart})
			end := apitest.WithFields(identity, map[string]any{"ended_at": apitest.StepEnd, "result": "failed", "returned_to": 0})
			if !endFirst {
				started := apitest.PutStepOK(t, handler, issue, id, start)
				if started.ReturnedTo != nil {
					t.Fatalf("a start returned to %v, want no destination", started.ReturnedTo)
				}
			}
			ended := apitest.PutStepOK(t, handler, issue, id, end)
			if ended.ReturnedTo == nil || *ended.ReturnedTo != 0 {
				t.Fatalf("the end answers %s, want returned_to 0, not null", apitest.AsJSON(t, ended))
			}
			if endFirst {
				apitest.PutStepOK(t, handler, issue, id, start)
			}
			again := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(end, map[string]any{"returned_to": 2}))
			if again.ReturnedTo == nil || *again.ReturnedTo != 0 {
				t.Fatalf("the later end answers %s, want the first return to place 0", apitest.AsJSON(t, again))
			}
			if step := apitest.StepOf(t, handler, issue, id); step.ReturnedTo == nil || *step.ReturnedTo != 0 {
				t.Fatalf("the read lists %s, want returned_to 0, not null", apitest.AsJSON(t, step))
			}
		})
	}
}

func TestAStepOfAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issues := []string{
		testserver.CreateTestIssue(t, handler, "LEG", "A run of steps"),
		apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "Another run of steps"}, "alice").Key,
	}
	id := uuid.NewString()
	apitest.PutStepOK(t, handler, issues[0], id, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))

	other := apitest.PutStep(t, handler, issues[1], id, apitest.ImplementerEnd(apitest.DaemonSessionOf("LEG"), "passed", apitest.StepEnd))
	apitest.RequireRefused(t, other, http.StatusConflict, contracts.StepOtherIssueCode, issues[0], issues[1])
	if steps := apitest.StepsOf(t, handler, issues[1]); len(steps) != 0 {
		t.Fatalf("%s lists %+v, want nothing", issues[1], steps)
	}
	if steps := apitest.StepsOf(t, handler, issues[0]); len(steps) != 1 || steps[0].Result != "" {
		t.Fatalf("%s lists %+v, want its one run, not ended", issues[0], steps)
	}
}

func TestARunOfAHiddenProjectStaysOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with the runs of two projects", nil)
	keyed := func(project, version, run, key string, body map[string]any, want int) *httptest.ResponseRecorder {
		t.Helper()
		token, path := "run-daemon-"+project, "/api/"+version+"/issues/"+issue+"/steps/"+run
		rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
		request := rig.Caller.Presenting(t, http.MethodPut, path, token, body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := rig.Serve(request)
		apitest.RequireTaken(t, "write "+path, response, http.StatusOK)
		if attempt := apitest.DecodeBody[model.StepRecord](t, response).Attempt; attempt != want {
			t.Errorf("the write of %s answers %s the attempt %d, want %d", path, project, attempt, want)
		}
		return response
	}
	write := func(project, version, run string, body map[string]any, want int) {
		t.Helper()
		keyed(project, version, run, "", body, want)
	}
	start := func(project string, minute int) map[string]any {
		return apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(project)), map[string]any{"started_at": apitest.At(minute)})
	}
	hidden, seen := uuid.NewString(), uuid.NewString()
	write(apitest.PrivateTestProject, "v1", hidden, start(apitest.PrivateTestProject, 0), 1)
	const key = "the-start-of-the-visible-run"
	repeat := func(when string, want int) {
		t.Helper()
		if !apitest.Replayed(keyed(apitest.BrokerTestProject, "v2", seen, key, start(apitest.BrokerTestProject, 1), want)) {
			t.Fatalf("the write that repeats the key %s ran again, so it shows nothing of a repeat", when)
		}
	}
	keyed(apitest.BrokerTestProject, "v2", seen, key, start(apitest.BrokerTestProject, 1), 2)
	repeat("while every project is public", 2)
	rig.MakePrivate(t)
	repeat("once a project is private", 1)
	for token, want := range map[string]map[string]int{
		apitest.NamingToken: {hidden: 1, seen: 2},
		apitest.ScopedToken: {seen: 1},
	} {
		response := rig.Send(t, token, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil)
		apitest.RequireTaken(t, token+" reads the workflow", response, http.StatusOK)
		attempts := map[string]int{}
		for _, attempt := range apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, response).Attempts {
			if attempt.Step == nil {
				t.Fatalf("%s reads the attempt %s without its run", token, attempt.ID)
			}
			attempts[attempt.ID] = attempt.Step.Attempt
		}
		if !maps.Equal(attempts, want) {
			t.Errorf("%s reads the attempts %v in the workflow of the issue, want %v", token, attempts, want)
		}
	}
	daemon := apitest.DaemonSessionOf(apitest.BrokerTestProject)
	commits := apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX})
	for _, version := range []string{"v1", "v2"} {
		write(apitest.BrokerTestProject, version, seen, apitest.ImplementerEnd(daemon, "passed", apitest.StepEnd), 1)
		write(apitest.BrokerTestProject, version, seen+"/commit-set", commits, 1)
	}
	var stored []int
	for _, event := range apitest.StepEventsOf(t, rig.Database, issue) {
		if event.Record.ID == seen {
			stored = append(stored, event.Record.Attempt)
		}
	}
	if !slices.Equal(stored, []int{2, 2, 2}) {
		t.Errorf("the events of the run's start, end and commit hold the attempts %v, want 2 in each, its place among the runs of both projects", stored)
	}
}

type issueRecordWrite struct {
	name    string
	path    func(issue string) string
	body    func(actor map[string]any) map[string]any
	refusal string
	landed  func(t *testing.T, handler http.Handler, issue string)
}

func issueRecordWrites() []issueRecordWrite {
	step, retro, drawn, committed, plan := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	holders := []apiissues.IssueRoleHolderForTest{{Role: "tester", Session: "ses-tester"}}
	return []issueRecordWrite{
		{
			name: "a step", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + step },
			body: apitest.ImplementerStart,
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := apitest.StepOf(t, handler, issue, step); read.StartedAt == nil || !read.StartedAt.Equal(apitest.StepStart) {
					t.Errorf("the step read back is %s, want the run started at %s", apitest.AsJSON(t, read), apitest.StepStart)
				}
			},
		},
		{
			name: "a step rating", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + retro + "/rating" },
			body: func(actor map[string]any) map[string]any {
				return apitest.WithFields(apitest.RetroIdentity(actor, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := apitest.StepOf(t, handler, issue, retro); read.Rating == nil || *read.Rating != 3 {
					t.Errorf("the retro read back is %s, want its rating 3", apitest.AsJSON(t, read))
				}
			},
		},
		{
			name: "a step experiment", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + drawn + "/experiment" },
			body: func(actor map[string]any) map[string]any {
				return apitest.WithFields(apitest.StepIdentity(actor), map[string]any{"experiment": "planning", "variant": "b"})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				read := apitest.StepOf(t, handler, issue, drawn)
				if read.Experiment == nil || *read.Experiment != "planning" || read.Variant == nil || *read.Variant != "b" {
					t.Errorf("the run read back is %s, want its variant planning/b", apitest.AsJSON(t, read))
				}
			},
		},
		{
			name: "a step's commits", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/steps/" + committed + "/commit-set" },
			body: func(actor map[string]any) map[string]any {
				return apitest.WithFields(apitest.StepIdentity(actor), map[string]any{"start_commit": apitest.HeadX, "fix_check": "k-ci"})
			},
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if read := apitest.StepOf(t, handler, issue, committed); apitest.PtrText(read.StartCommit) != apitest.HeadX || apitest.PtrText(read.FixCheck) != "k-ci" {
					t.Errorf("the run read back is %s, want start_commit %s and fix_check k-ci", apitest.AsJSON(t, read), apitest.HeadX)
				}
			},
		},
		{
			name: "a plan", refusal: apicode.StepWriter.V1Name(),
			path: func(issue string) string { return "/api/v1/issues/" + issue + "/plans/" + plan },
			body: func(actor map[string]any) map[string]any { return apitest.DefaultPlanBody(actor, 1) },
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				if !apitest.HoldsPlan(t, handler, issue) {
					t.Errorf("the read of %s's project lists no plan of it", issue)
				}
			},
		},
		{
			name: "the role holders", refusal: "ROLE_HOLDER_FORBIDDEN",
			path: func(issue string) string { return "/api/v2/issues/" + issue + "/role-holder-set" },
			body: func(actor map[string]any) map[string]any { return map[string]any{"holders": holders, "actor": actor} },
			landed: func(t *testing.T, handler http.Handler, issue string) {
				t.Helper()
				read := testserver.ReadRoleHolders(t, handler, issue)
				if len(read.Holders) != 1 || read.Holders[0].Role != "tester" || read.Holders[0].Session != "ses-tester" {
					t.Errorf("the role holders read back are %+v, want tester ses-tester", read.Holders)
				}
			},
		},
	}
}

func expectNoRecordWritten(t *testing.T, database *store.Store, write issueRecordWrite, send func() *httptest.ResponseRecorder) {
	t.Helper()
	workflow, holders := workflowRows(t, database), issuestest.CountRoleHolders(t, database)
	refused := send()
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != write.refusal {
		t.Errorf("%s: status=%d body=%s, want 403 %s", write.name, refused.Code, refused.Body.String(), write.refusal)
	}
	if after := workflowRows(t, database); after != workflow {
		t.Errorf("the refused write took the workflow store from %d rows to %d, want none written", workflow, after)
	}
	if after := issuestest.CountRoleHolders(t, database); after != holders {
		t.Errorf("the refused write took the role holders from %d rows to %d, want none written", holders, after)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnotherProjectsDaemonWritesTheRecordsOfAnIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-daemon-token-of-one-project"
	rig.Broker.Says(token, testserver.LiveDaemonToken(caller.Jkt))
	apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
	apitest.CreateAdviceProject(t, rig.Handler, "OTH")
	daemon := apitest.DaemonSessionOf(apitest.BrokerTestProject)

	for _, write := range issueRecordWrites() {
		t.Run(write.name, func(t *testing.T) {
			issue := testserver.CreateAdviceIssue(t, rig.Handler, "OTH", "Records of another project: "+write.name, nil).Key
			written := rig.Serve(caller.Presenting(t, http.MethodPut, write.path(issue), token, write.body(daemon)))
			if written.Code != http.StatusOK {
				t.Errorf("%s of %s by the daemon of %s: status=%d body=%s, want 200",
					write.name, issue, apitest.BrokerTestProject, written.Code, written.Body.String())
				return
			}
			write.landed(t, rig.Handler, issue)
		})
	}

	issue := testserver.CreateAdviceIssue(t, rig.Handler, "OTH", "The maker owns pull-request fields", nil).Key
	local := testserver.DaemonStepSender(t, rig, "OTH")
	foreign := testserver.DaemonStepSender(t, rig, apitest.BrokerTestProject)
	for _, version := range apitest.CommitSetVersions {
		for _, maker := range []struct {
			project, otherProject string
			send, other           func(*testing.T, string, any) *httptest.ResponseRecorder
		}{
			{"OTH", apitest.BrokerTestProject, local, foreign},
			{apitest.BrokerTestProject, "OTH", foreign, local},
		} {
			t.Run(version+"/"+maker.project, func(t *testing.T) {
				identity := apitest.StepIdentity(apitest.DaemonSessionOf(maker.project))
				pair := map[string]any{"repo": "acme/widgets", "pull_request": 12}
				for _, route := range []struct {
					name, suffix string
					facts        map[string]any
				}{
					{"step", "", map[string]any{"result": "passed", "ended_at": apitest.StepEnd}},
					{"experiment", "/experiment", map[string]any{"experiment": "planning", "variant": "b", "result": "passed", "ended_at": apitest.StepEnd}},
					{"commit-set", "/commit-set", map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY}},
				} {
					t.Run(route.name, func(t *testing.T) {
						id := uuid.NewString()
						path := version + "/issues/" + issue + "/steps/" + id
						body := apitest.WithFields(apitest.WithFields(identity, route.facts), pair)
						if route.name != "commit-set" {
							testserver.RequireStepWrite(t, maker.send(t, path, identity))
							before := testserver.StoredStep(t, rig.Database, issue, id)
							if before.PullRequest != nil || !before.MadeBy.Proven || before.MadeBy.ID != "legion-daemon:"+maker.project {
								t.Fatalf("control run has the wrong maker or already names a pull request: %s", apitest.AsJSON(t, before))
							}
							answer := maker.other(t, path+route.suffix, apitest.WithFields(body, map[string]any{"actor": apitest.DaemonSessionOf(maker.otherProject)}))
							testserver.ExpectStepProofRefusal(t, answer, "legion-daemon:"+maker.project)
							if after := testserver.StoredStep(t, rig.Database, issue, id); !reflect.DeepEqual(after, before) {
								t.Errorf("different proven daemon changed run: before=%s after=%s", apitest.AsJSON(t, before), apitest.AsJSON(t, after))
							}
						}
						testserver.RequireStepWrite(t, maker.send(t, path+route.suffix, body))
						run := testserver.StoredStep(t, rig.Database, issue, id)
						if !run.MadeBy.Proven || run.MadeBy.ID != "legion-daemon:"+maker.project {
							t.Errorf("stored maker=%+v, want a proven session of %s", run.MadeBy, maker.project)
						}
						switch route.name {
						case "step", "experiment":
							testserver.AssertProofTestPullRequest(t, run)
							if run.Result != "passed" || run.EndedAt == nil || !run.EndedAt.Equal(apitest.StepEnd) {
								t.Errorf("stored result and end differ from the request: %s", apitest.AsJSON(t, run))
							}
							if route.name == "experiment" && (run.Experiment == nil || run.Experiment.Experiment != "planning" || run.Experiment.Variant != "b") {
								t.Errorf("stored experiment=%+v, want planning/b", run.Experiment)
							}
						case "commit-set":
							if run.PullRequest != nil || run.StartCommit != apitest.HeadX || run.EndCommit != apitest.HeadY {
								t.Errorf("commit-set must store the commits without attaching the pull request: %s", apitest.AsJSON(t, run))
							}
						}
					})
				}
			})
		}
	}
}

func TestARoleSessionWritesNoRecordOfAnIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-role-token-of-one-project"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
	apitest.CreateAdviceProject(t, rig.Handler, "OTH")
	session := map[string]any{"kind": "session", "id": apitest.BrokerTestSession}

	for _, project := range []string{apitest.BrokerTestProject, "OTH"} {
		issue := testserver.CreateAdviceIssue(t, rig.Handler, project, "Records of "+project, nil).Key
		for _, write := range issueRecordWrites() {
			t.Run(write.name+" of "+issue, func(t *testing.T) {
				expectNoRecordWritten(t, rig.Database, write, func() *httptest.ResponseRecorder {
					return rig.Serve(caller.Presenting(t, http.MethodPut, write.path(issue), token, write.body(session)))
				})
			})
		}
	}
}

func TestANoProjectCredentialNamingAnotherProjectsDaemonWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateAdviceProject(t, rig.Handler, "OTH")
	issue := testserver.CreateAdviceIssue(t, rig.Handler, "OTH", "Records of OTH", nil).Key
	daemon := apitest.DaemonSessionOf(apitest.BrokerTestProject)

	for _, write := range issueRecordWrites() {
		t.Run(write.name, func(t *testing.T) {
			expectNoRecordWritten(t, rig.Database, write, func() *httptest.ResponseRecorder {
				response := apitest.SessionRequest(t, rig.Handler, http.MethodPut, write.path(issue), write.body(daemon))
				reason := response.Body.String()
				switch write.name {
				case "a step", "a step experiment", "a step's commits":
					if !strings.Contains(reason, "must prove") || !strings.Contains(reason, "legion-daemon:OTH") ||
						strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must direct the daemon to prove its session: %s", reason)
					}
				case "a plan", "an attestation":
					if !strings.Contains(reason, "proves legion-daemon:OTH") || strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must name the daemon session proof: %s", reason)
					}
				case "a step rating":
					if !strings.Contains(reason, "acts for no person") {
						t.Errorf("refusal must still describe the shared-token path: %s", reason)
					}
				}
				return response
			})
		})
	}
}

// A person's token naming the daemon writes no record, even one that proves the daemon's session.
// The daemon's broker token still writes each record. The shared token still writes the rating.
func TestAPersonsTokenNamingTheDaemonWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
	daemon := apitest.DaemonSessionOf(apitest.BrokerTestProject)
	caller := testserver.NewBrokerCaller(t)
	const daemonToken = "the-daemon-token"
	rig.Broker.Says(daemonToken, testserver.LiveDaemonToken(caller.Jkt))
	bearer := func(token string) func(t *testing.T, path string, body map[string]any) *http.Request {
		return func(t *testing.T, path string, body map[string]any) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer "+token, "")
		}
	}
	provingTheDaemon := func(token string, answer ciphertoken.Introspection) func(t *testing.T, path string, body map[string]any) *http.Request {
		answer.Session = core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
		rig.Broker.Says(token, answer)
		return func(t *testing.T, path string, body map[string]any) *http.Request {
			return caller.Presenting(t, http.MethodPut, path, token, body)
		}
	}

	for _, person := range []struct {
		name       string
		mismatched []string
		send       func(t *testing.T, path string, body map[string]any) *http.Request
	}{
		{"a personal token holding person", []string{"a step", "a step's commits"},
			bearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))},
		{"a personal token holding no scope", []string{"a step", "a step's commits", "a step rating", "a step experiment", "a plan", "the role holders"},
			bearer(testserver.PersonalTokenHolding(t, rig.Database))},
		{"a person-scoped broker token proving the daemon's session", nil,
			provingTheDaemon("a-person-scoped-daemon-token", apitest.PersonScopedTokenAnswer(caller.Jkt))},
		{"a Dispatch sign-in's token holding p0 and not person, proving the daemon's session", nil,
			provingTheDaemon("a-consented-daemon-token", apitest.ConsentedToken(caller.Jkt, model.ScopeP0))},
	} {
		issue := testserver.CreateAdviceIssue(t, rig.Handler, apitest.BrokerTestProject, "Records of "+person.name, nil).Key
		for _, write := range issueRecordWrites() {
			if slices.Contains(person.mismatched, write.name) {
				write.refusal = apicode.ActorSessionMismatch.V1Name()
			}
			t.Run(person.name+": "+write.name, func(t *testing.T) {
				expectNoRecordWritten(t, rig.Database, write, func() *httptest.ResponseRecorder {
					return rig.Serve(person.send(t, write.path(issue), write.body(daemon)))
				})
			})
		}
	}

	for _, writer := range []struct {
		name string
		send func(t *testing.T, path string, body map[string]any) *http.Request
	}{
		{"the shared agent token", func(t *testing.T, path string, body map[string]any) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, path, body, "Bearer agent-token", "")
		}},
		{"the daemon's own broker token", func(t *testing.T, path string, body map[string]any) *http.Request {
			return caller.Presenting(t, http.MethodPut, path, daemonToken, body)
		}},
	} {
		for _, write := range issueRecordWrites() {
			if writer.name == "the shared agent token" && write.name != "a step rating" {
				continue
			}
			issue := testserver.CreateAdviceIssue(t, rig.Handler, apitest.BrokerTestProject, "Records of "+writer.name+": "+write.name, nil).Key
			t.Run(writer.name+": "+write.name, func(t *testing.T) {
				written := rig.Serve(writer.send(t, write.path(issue), write.body(daemon)))
				if written.Code != http.StatusOK {
					t.Errorf("%s of %s: status=%d body=%s, want 200", write.name, issue, written.Code, written.Body.String())
					return
				}
				write.landed(t, rig.Handler, issue)
			})
		}
	}
}

func TestADaemonSessionTokenWithoutLegionStatusWritesNoRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-named-token-proving-a-daemon-session"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject
	rig.Broker.Says(token, answer)
	apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
	apitest.CreateAdviceProject(t, rig.Handler, "OTH")
	daemon := apitest.DaemonSessionOf(apitest.BrokerTestProject)

	for _, project := range []string{apitest.BrokerTestProject, "OTH"} {
		issue := testserver.CreateAdviceIssue(t, rig.Handler, project, "Records of "+project+" on a token without legion-status", nil).Key
		for _, write := range issueRecordWrites() {
			t.Run(write.name+" of "+issue, func(t *testing.T) {
				expectNoRecordWritten(t, rig.Database, write, func() *httptest.ResponseRecorder {
					return rig.Serve(caller.Presenting(t, http.MethodPut, write.path(issue), token, write.body(daemon)))
				})
			})
		}
	}
}

func TestPrivateStepRecordFollowsIssueVisibility(t *testing.T) {
	t.Parallel()
	checkOwnerlessRecordVisibility(t, model.StepRecordedEventType, nil, writeSignedSightStep, writeForeignSightSteps)
}

func TestPrivatePlanRecordFollowsIssueVisibility(t *testing.T) {
	t.Parallel()
	checkOwnerlessRecordVisibility(t, model.PlanRecordedEventType, nil, writeSignedSightPlan, nil)
}

func checkOwnerlessRecordVisibility[T any](
	t *testing.T, kind string,
	prepare func(t *testing.T, rig *testserver.PrivateProjectRig, private, public string),
	write func(*testing.T, *testserver.PrivateProjectRig, string, string) apitest.RecordedEvent[T],
	writeForeign func(*testing.T, *testserver.PrivateProjectRig, string) []apitest.RecordedEvent[T],
) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Relay: true})
	private := rig.Issue(t, apitest.PrivateTestProject, "A private step run", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A public step run", nil)
	shared := rig.Issue(t, apitest.BrokerTestProject, "A public issue with the steps of another project", nil)
	rig.MakePrivate(t)
	recordSightDaemons(t, rig)
	path := "/api/v2/issues/" + private
	apitest.RequireTaken(t, "the full member's token names only the allowed project", rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil), http.StatusNotFound)
	apitest.RequireTaken(t, "the token naming the private project sees the original issue", rig.Send(t, apitest.NamingToken, http.MethodGet, path, nil), http.StatusOK)
	if prepare != nil {
		prepare(t, rig, private, public)
	}

	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *testserver.SocketClient {
		t.Helper()
		header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=step-record-sight"
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, url, header).ServedBy(rig.Database).Read()
	}
	approved, scoped := dial(t, apitest.NamingToken), dial(t, apitest.ScopedToken)
	approvedAfter := testserver.SubscribeEvents(t, approved, "events", nil)
	scopedAfter := testserver.SubscribeEvents(t, scoped, "events", nil)
	privateRecord := write(t, rig, apitest.PrivateTestProject, private)
	hidden := []apitest.RecordedEvent[T]{privateRecord}
	if writeForeign != nil {
		hidden = append(hidden, writeForeign(t, rig, shared)...)
	}
	publicRecord := write(t, rig, apitest.BrokerTestProject, public)
	if privateRecord.ID <= max(approvedAfter, scopedAfter) || publicRecord.ID <= privateRecord.ID {
		t.Fatalf("record positions did not advance beyond both subscriptions: private=%d public=%d", privateRecord.ID, publicRecord.ID)
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of the step record scope control", nil)

	check := func(t *testing.T, rows []model.Event, token string, after int64) {
		t.Helper()
		seen := map[int64]bool{}
		for _, row := range rows {
			if row.ID <= after {
				t.Fatalf("event ids must advance beyond %d, got %d", after, row.ID)
			}
			after = row.ID
			if row.Type != kind {
				continue
			}
			stored := publicRecord
			if index := slices.IndexFunc(hidden, func(record apitest.RecordedEvent[T]) bool { return record.ID == row.ID }); index >= 0 {
				stored = hidden[index]
				if token != apitest.NamingToken {
					t.Errorf("scoped full member received %s event %d, record %d of the private project: %+v", kind, row.ID, index, row.Payload)
				}
			}
			checkOriginalRecord(t, row, stored)
			seen[row.ID] = true
		}
		if !seen[publicRecord.ID] || token == apitest.NamingToken &&
			slices.ContainsFunc(hidden, func(record apitest.RecordedEvent[T]) bool { return !seen[record.ID] }) {
			t.Errorf("authorized step records are missing for %s: got %v", token, seen)
		}
	}
	readSocket := func(t *testing.T, client *testserver.SocketClient) []model.Event {
		t.Helper()
		var rows []model.Event
		for range 64 {
			frame, event := testserver.NextEvent(t, client, "events")
			if event.Type == "issue.created" && event.IssueKey != nil && *event.IssueKey == marker {
				return rows
			}
			var row model.Event
			if err := json.Unmarshal(frame.Event, &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		t.Fatal("the event pulse did not reach the visible marker")
		return nil
	}
	t.Run("live", func(t *testing.T) {
		check(t, readSocket(t, approved), apitest.NamingToken, approvedAfter)
		check(t, readSocket(t, scoped), apitest.ScopedToken, scopedAfter)
	})
	t.Run("resumed", func(t *testing.T) {
		for _, reader := range []struct {
			token string
			after int64
		}{{apitest.NamingToken, approvedAfter}, {apitest.ScopedToken, scopedAfter}} {
			client := dial(t, reader.token)
			if start := testserver.SubscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("the resumed read did not replay committed positions: %+v", start)
			}
			check(t, readSocket(t, client), reader.token, reader.after)
		}
	})
	for _, route := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(route, func(t *testing.T) {
			read := func(token string, after int64, limit int) []model.Event {
				t.Helper()
				path := fmt.Sprintf("%s?after=%d&limit=%d", route, after, limit)
				response := rig.Send(t, token, http.MethodGet, path, nil)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				if strings.HasPrefix(route, "/api/v1/") {
					return apitest.DecodeBody[[]model.Event](t, response)
				}
				return apitest.DecodeBody[core.LogPageForTest[model.Event]](t, response).Items
			}
			for _, token := range []string{apitest.NamingToken, apitest.ScopedToken} {
				after := min(approvedAfter, scopedAfter)
				rows := apitest.AwaitHorizonRead(t, rig.Database, route, func() []model.Event { return read(token, after, 100) },
					func(rows []model.Event) bool {
						return slices.ContainsFunc(rows, func(row model.Event) bool {
							return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker
						})
					}, func(rows []model.Event) string { return fmt.Sprintf("%d rows", len(rows)) })
				check(t, rows, token, after)
			}
			if rows := read(apitest.NamingToken, privateRecord.ID-1, 1); len(rows) != 1 || rows[0].ID != privateRecord.ID {
				t.Fatalf("the approved one-row page lost the original event position: %+v", rows)
			}
			if rows := read(apitest.ScopedToken, privateRecord.ID-1, 1); len(rows) != 1 || rows[0].ID != publicRecord.ID {
				t.Errorf("the scoped one-row page did not advance to the next visible record event %d: %+v", publicRecord.ID, rows)
			}
		})
	}
}

func recordSightDaemons(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "each daemon recorded in the project it serves", `
		insert into session_projects (session_id, project_key) select $1::text || served.key, served.key from unnest($2::text[]) as served(key)
	`, core.LegionDaemonSessionPrefixForTest, []string{apitest.PrivateTestProject, apitest.BrokerTestProject})
}

func writeSignedSightStep(t *testing.T, rig *testserver.PrivateProjectRig, project, issue string) apitest.RecordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	return putSignedSightStep(t, rig, project, issue, uuid.NewString(), apitest.ImplementerStart(apitest.DaemonSessionOf(project)))
}

func writeForeignSightSteps(t *testing.T, rig *testserver.PrivateProjectRig, issue string) []apitest.RecordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	id := uuid.NewString()
	return []apitest.RecordedEvent[model.StepRecordedEventPayload]{
		putSignedSightStep(t, rig, apitest.PrivateTestProject, issue, id, apitest.ImplementerStart(apitest.DaemonSessionOf(apitest.PrivateTestProject))),
		putSignedSightStep(t, rig, apitest.BrokerTestProject, issue, id,
			apitest.ImplementerEnd(apitest.DaemonSessionOf(apitest.BrokerTestProject), "passed", apitest.StepEnd)),
	}
}

func putSignedSightStep(
	t *testing.T, rig *testserver.PrivateProjectRig, project, issue, id string, body map[string]any,
) apitest.RecordedEvent[model.StepRecordedEventPayload] {
	t.Helper()
	token := "step-sight-daemon-" + project
	rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
	response := rig.Send(t, token, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+id, body)
	apitest.RequireTaken(t, "write a step through the project's proven daemon", response, http.StatusOK)
	written := apitest.DecodeBody[model.StepRecord](t, response)
	for _, row := range slices.Backward(apitest.StepEventsOf(t, rig.Database, issue)) {
		if row.Record.ID == id {
			if !reflect.DeepEqual(row.Record.StepRecord, written) || row.Record.Issue != issue || row.Actor.ID != core.LegionDaemonSessionPrefixForTest+project {
				t.Fatalf("the stored step disagrees with its own write: response=%+v stored=%+v", written, row)
			}
			return row
		}
	}
	t.Fatalf("the actual step write did not append record %s", id)
	return apitest.RecordedEvent[model.StepRecordedEventPayload]{}
}

func writeSignedSightPlan(t *testing.T, rig *testserver.PrivateProjectRig, project, issue string) apitest.RecordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	id := uuid.NewString()
	token := "plan-sight-daemon-" + project
	rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
	response := rig.Send(t, token, http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+id, apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 1))
	apitest.RequireTaken(t, "write a plan through the issue's proven daemon", response, http.StatusOK)
	written := apitest.DecodeBody[model.PlanRecord](t, response)
	recorded := apitest.PlanEventsOf(t, rig.Database, issue)
	if len(recorded) != 1 || recorded[0].Record.ID != id || recorded[0].Record.Issue != issue ||
		!reflect.DeepEqual(recorded[0].Record.PlanRecord, written) || recorded[0].Actor.ID != core.LegionDaemonSessionOfForTest(issue) {
		t.Fatalf("the real plan write did not append its exact record: response=%+v stored=%+v", written, recorded)
	}
	return recorded[0]
}

func checkOriginalRecord[T any](t *testing.T, row model.Event, stored apitest.RecordedEvent[T]) {
	t.Helper()
	if row.ID != stored.ID || row.IssueKey != nil || row.Project != "" || row.Seq != 0 || stored.IssueKey != nil || stored.Seq != 0 ||
		row.Notify || stored.Notify || !stored.Actor.Proven || stored.Actor.Kind != "session" {
		t.Fatalf("the log changed the ownerless record or its position: event=%+v stored=%+v", row, stored)
	}
	encoded, err := json.Marshal(row.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var record T
	if err := json.Unmarshal(encoded, &record); err != nil || !reflect.DeepEqual(record, stored.Record) || !reflect.DeepEqual(row.Actor, stored.Actor) {
		t.Fatalf("the served event differs from its stored actor or payload: event=%+v stored=%+v error=%v", row, stored, err)
	}
}

const recordRevokedReader = "record-reader@example.com"

type recordAccessRaceGate struct {
	socket  bool
	armed   atomic.Bool
	ready   chan struct{}
	release chan struct{}
}

type recordAccessRacingQuery struct{}

func (gate *recordAccessRaceGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if !gate.socket && query.SQL == access.VisibleProjectsSQL && len(query.Args) > 0 {
		if person, ok := query.Args[0].(*string); ok && person != nil && *person == recordRevokedReader && gate.armed.CompareAndSwap(true, false) {
			return context.WithValue(ctx, recordAccessRacingQuery{}, true)
		}
	}
	if reader, ok := model.SocketReader(ctx); ok && reader.Viewer != nil && reader.Viewer.Person == recordRevokedReader &&
		strings.Contains(query.SQL, "record_visibility as materialized") && gate.armed.CompareAndSwap(true, false) {
		gate.Hold(ctx)
	}
	return ctx
}

func (gate *recordAccessRaceGate) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, end pgx.TraceQueryEndData) {
	if end.Err == nil && ctx.Value(recordAccessRacingQuery{}) != nil {
		gate.Hold(ctx)
	}
}

func (gate *recordAccessRaceGate) Hold(ctx context.Context) {
	close(gate.ready)
	select {
	case <-gate.release:
	case <-ctx.Done():
	}
}

func TestStepRecordUsesTheEventQueryGrantSnapshot(t *testing.T) {
	t.Parallel()
	for _, surface := range []string{"rest-v1", "rest-v2", "live", "resumed"} {
		t.Run(surface, func(t *testing.T) {
			gate := &recordAccessRaceGate{socket: !strings.HasPrefix(surface, "rest-"), ready: make(chan struct{}), release: make(chan struct{})}
			resume := sync.OnceFunc(func() { close(gate.release) })
			defer resume()
			// Drive the real event relay without consuming access notices. The event read must
			// respect the committed grant change before a notice can invalidate the held viewer.
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context(), Tracer: gate})
			testserver.RunRelayBeside(t, rig.Served)
			apitest.SeedPeople(t, rig.Database, recordRevokedReader)
			private := rig.Issue(t, apitest.PrivateTestProject, "A step whose grant will be revoked", nil)
			public := rig.Issue(t, apitest.BrokerTestProject, "A public step control", nil)
			rig.MakePrivate(t)
			recordSightDaemons(t, rig)
			by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
			apitest.AccessWrite(t, rig.Database, "grant the second full member access to the private project", func(tx pgx.Tx) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, recordRevokedReader, by)
				return err
			})
			const readerToken = "revocable-step-reader"
			answer := apitest.LiveNamedToken(rig.Caller.Jkt)
			answer.Person, answer.Projects = recordRevokedReader, []string{apitest.PrivateTestProject}
			rig.Broker.Says(readerToken, answer)
			privatePath := "/api/v2/issues/" + private
			apitest.RequireTaken(t, "the named credential can read the granted private issue", rig.Send(t, readerToken, http.MethodGet, privatePath, nil), http.StatusOK)
			// Settle the cursor before the new records, including the authorized issue/grant writes.
			since := apitest.EventHead(t, rig.Database)
			var socket *testserver.SocketClient
			var readResult <-chan *httptest.ResponseRecorder
			var beforeRevoke *apitest.RecordedEvent[model.StepRecordedEventPayload]
			if strings.HasPrefix(surface, "rest-") {
				path := "/api/v1/events/log"
				if surface == "rest-v2" {
					path = "/api/v2/events"
				}
				request := rig.Caller.Presenting(t, http.MethodGet, fmt.Sprintf("%s?after=%d", path, since), readerToken, nil)
				done := make(chan *httptest.ResponseRecorder, 1)
				readResult = done
				gate.armed.Store(true)
				go func() { done <- rig.Serve(request) }()
			} else {
				server := httptest.NewServer(rig.Handler)
				testcleanup.Add(t, server.Close)
				dial := func(token string) *testserver.SocketClient {
					t.Helper()
					header := rig.Caller.Presenting(t, http.MethodGet, "/ws/live", token, nil).Header
					return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=record-revocation", header).ServedBy(rig.Database).Read()
				}
				socket = dial(readerToken)
				if surface == "live" {
					since = testserver.SubscribeEvents(t, socket, "events", nil)
					gate.armed.Store(true)
					beforeRevoke = new(writeSignedSightStep(t, rig, apitest.PrivateTestProject, private))
				} else {
					approved := dial(apitest.NamingToken)
					since = testserver.SubscribeEvents(t, approved, "events", nil)
					beforeRevoke = new(writeSignedSightStep(t, rig, apitest.PrivateTestProject, private))
					apitest.WaitUntil(t, "the resumed record is in the relay's committed range", func() bool {
						state := (*api.ServerEventRelayForTest(rig.Served)).StateForTest()
						return state.Running && state.Published >= beforeRevoke.ID
					})
					gate.armed.Store(true)
					testserver.SendEventsSubscribe(t, socket, "events", &since)
					if start := testserver.EventsStart(t, socket, "events"); !start.ReplayComplete {
						t.Fatalf("the socket did not enter replay: %+v", start)
					}
				}
			}
			testwait.Receive(t, "the revocable reader holds its viewer before sending records", gate.ready)
			apitest.AccessWrite(t, rig.Database, "remove the same credential's only private grant", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, recordRevokedReader, by)
				return err
			})
			apitest.RequireTaken(t, "a fresh request using the revoked credential cannot see the private issue", rig.Send(t, readerToken, http.MethodGet, privatePath, nil), http.StatusNotFound)
			revocation := apitest.EventHead(t, rig.Database)
			late := writeSignedSightStep(t, rig, apitest.PrivateTestProject, private)
			visible := writeSignedSightStep(t, rig, apitest.BrokerTestProject, public)
			marker := rig.Issue(t, apitest.BrokerTestProject, "End of the record grant race", nil)
			if late.ID <= revocation || visible.ID <= late.ID || beforeRevoke != nil && beforeRevoke.ID >= revocation {
				t.Fatalf("the writes did not straddle revocation %d: early=%+v late=%d public=%d", revocation, beforeRevoke, late.ID, visible.ID)
			}
			isMarker := func(row model.Event) bool {
				return row.Type == "issue.created" && row.IssueKey != nil && *row.IssueKey == marker
			}
			approvedRows := apitest.AwaitHorizonRead(t, rig.Database, "the approved reader reaches the public marker", func() []model.Event {
				path := fmt.Sprintf("/api/v2/events?after=%d", since)
				response := rig.Send(t, apitest.NamingToken, http.MethodGet, path, nil)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				return apitest.DecodeBody[core.LogPageForTest[model.Event]](t, response).Items
			}, func(rows []model.Event) bool { return slices.ContainsFunc(rows, isMarker) }, func(rows []model.Event) string { return fmt.Sprintf("%d rows", len(rows)) })
			for _, stored := range []*apitest.RecordedEvent[model.StepRecordedEventPayload]{beforeRevoke, &late, &visible} {
				if stored == nil {
					continue
				}
				index := slices.IndexFunc(approvedRows, func(row model.Event) bool { return row.ID == stored.ID })
				if index < 0 {
					t.Fatalf("the approved reader lost source record %d", stored.ID)
				}
				checkOriginalRecord(t, approvedRows[index], *stored)
			}
			resume()
			var rows []model.Event
			if readResult != nil {
				response := testwait.Receive(t, "the original held global log request returns", readResult)
				apitest.RequireTaken(t, "read the held global log", response, http.StatusOK)
				if surface == "rest-v1" {
					rows = apitest.DecodeBody[[]model.Event](t, response)
				} else {
					rows = apitest.DecodeBody[core.LogPageForTest[model.Event]](t, response).Items
				}
			} else {
				last := since
				ends := 0
				for range 64 {
					arrived := testserver.EventFeedFrame(t, socket, "an event or the end of the revoked reader's view")
					if ended, over := arrived.(apiaccess.LiveEnded); over {
						if ends++; ended.Reason != apiaccess.LiveEndedBehindForTest {
							t.Fatalf("the revoked reader's view ended as %q, want %q", ended.Reason, apiaccess.LiveEndedBehindForTest)
						}
						if start := testserver.SubscribeEventsStart(t, socket, "events", &last); start.ReplayComplete {
							t.Fatalf("the revoked reader's view began again with %+v, want it told to read again", start)
						}
						continue
					}
					frame, ok := arrived.(core.LiveEventFrame)
					if !ok {
						t.Fatalf("frame = %+v, want an event of the revoked reader's view", arrived)
					}
					var row model.Event
					if err := json.Unmarshal(frame.Event, &row); err != nil {
						t.Fatal(err)
					}
					if row.ID <= last {
						t.Fatalf("socket position reversed: %d after %d", row.ID, last)
					}
					last = row.ID
					rows = append(rows, row)
					if isMarker(row) {
						break
					}
				}
				if ends != 1 {
					t.Errorf("the revoked reader's view ended %d times, want once at the revocation", ends)
				}
			}
			if !slices.ContainsFunc(rows, isMarker) {
				t.Fatal("the held request did not get through the committed public marker")
			}
			index := slices.IndexFunc(rows, func(row model.Event) bool { return row.ID == visible.ID })
			if index < 0 {
				t.Fatal("the revoked reader lost the public step control")
			}
			checkOriginalRecord(t, rows[index], visible)
			for _, row := range rows {
				if row.ID == late.ID || beforeRevoke != nil && row.ID == beforeRevoke.ID {
					t.Errorf("the revoked reader received private %s event %d after grant revocation %d", row.Type, row.ID, revocation)
				}
			}
			if !t.Failed() {
				t.Logf("approved reader retained the exact private records and %s withheld them after revocation %d while serving public record %d", surface, revocation, visible.ID)
			}
		})
	}
}

// Two runs carry one agent name and two sessions. The Steps read names each run's own session as one
// a reader can open only while the reader may see where that conversation began, never the agent
// name and never a session with no conversation.
func TestStepsNameEachRunsOwnReadableConversation(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "VAULT")
	const reader = "steps-reader@example.com"
	testserver.SeedMember(t, database, deps, reader, "full", "")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Runs that share an agent name")
	source := testserver.CreateProjectIssue(t, handler, "VAULT", "Where a private conversation began", "")
	const agent = "parser-worker"
	runs := map[string]string{
		uuid.NewString(): "ses-first-run",
		uuid.NewString(): "ses-second-run",
		uuid.NewString(): "ses-missing-run",
		uuid.NewString(): "ses-private-run",
	}
	minute := 0
	for id, session := range runs {
		apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")),
			map[string]any{"agent": agent, "session": session, "started_at": apitest.StepStart.Add(time.Duration(minute) * time.Minute)}))
		minute++
	}
	for session, began := range map[string]string{"ses-first-run": issue, "ses-second-run": issue, "ses-private-run": source} {
		seedStepConversation(t, database, began, session, "Take the run.")
		apitest.SeedExec(t, database, "record that "+session+" works where its conversation began", `
			insert into session_projects (session_id, project_key) values ($1, split_part($2, '-', 1))
			on conflict do nothing`, session, began)
	}
	apitest.SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")

	read := func(login string, want ...string) {
		t.Helper()
		response := apitest.WantStatus(t, "the steps of "+issue+" as "+login,
			apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, login), http.StatusOK)
		steps := apitest.DecodeBody[model.IssueSteps](t, response)
		if !slices.Equal(steps.ConversationSessions, want) {
			t.Errorf("%s reads conversation_sessions %q, want %q", login, steps.ConversationSessions, want)
		}
		recorded := map[string]string{}
		for _, task := range steps.Tasks {
			for _, run := range task.Steps {
				if run.Agent != agent {
					t.Errorf("run %s reads agent %q, want %q", run.ID, run.Agent, agent)
				}
				recorded[run.ID] = run.Session
			}
		}
		if !maps.Equal(recorded, runs) {
			t.Errorf("%s reads the runs' sessions %v, want %v", login, recorded, runs)
		}
		if !slices.Contains(want, "ses-private-run") && strings.Contains(response.Body.String(), source) {
			t.Errorf("%s, who may not see %s, reads it in %s", login, source, response.Body.String())
		}
	}
	read("alice", "ses-first-run", "ses-private-run", "ses-second-run")
	read(reader, "ses-first-run", "ses-second-run")
	testserver.SeedMember(t, database, deps, reader, "full", "VAULT")
	read(reader, "ses-first-run", "ses-private-run", "ses-second-run")
	apitest.AccessWrite(t, database, "take the reader off VAULT's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "VAULT", access.PrincipalPerson, reader, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	read(reader, "ses-first-run", "ses-second-run")
}
