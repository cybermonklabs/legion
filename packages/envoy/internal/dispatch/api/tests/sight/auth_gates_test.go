//go:build testhooks

package sight_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var whatIsNoGate = map[string][]string{
	"the handler goes on to use what it reads, and an access clause only bounds it": {
		"access.(*Server).agentOpenAskCounts", "github.(*Server).githubAccount", "asks.(*Reads).beside", "graphkit.(*Server).DefineSubject", "results.(*Server).dryRunCheckResultFrom", "issues.(*Server).issueChildBranch", "documentkit.(*Server).coverageBy", "issues.(*Server).IssueEventBasis", "inbox.(*Server).marksPage",
		"inbox.(*Server).LoadUserAgentStates", "graphkit.queryDuplicateCandidates", "going.(*Server).readGoingRunWithPlan", "issues.(*Server).readIssueDetails",
		"issues.(*Server).ReadIssueParts", "searchkit.(*Server).readIssueKey", "graph.(*Server).ReadPersonNodes", "core.readStoredEvents", "searchkit.(*Server).RelatedSearch", "results.(*Server).ResolveCheckRows", "issues.(*Server).retireReportLaunch",
		"going.(*Server).undoGoingEffects", "platform.WaitingPairs", "graphkit.DocumentAtAddress", "issuekit.LockReasoningOwners", "graphkit.NodeOf", "issuekit.ReadIssueWriteRows", "searchkit.relatedMatchKeywords", "searchkit.queryRelatedTermCounts",
		"deliveryrank.(*Loaded).readInputs", "deliveryrank.(*rankExplanation).readDone", "deliveryrank.readClosure", "deliveryrank.readStackLending",
		"goingplan.readGoingPlan", "goingrun.LockOwned", "refs.Closure", "refs.IssueDescendants",
		"refs.readLinkRows", "refs.ReferencedByCount", "searchkit.readBM25As", "searchkit.countMatched", "searchkit.querySearchPage", "searchkit.(*Server).openPageItems",
	},
	"it shares its round trip with the content that the handler reads": {"asks.(*Reads).ReadWith", "asks.(*Reads).InRead", "issues.(*Server).commitRunReport", "going.(*PlanBackend).visibleTitles"},
	"its answer is the same for every caller":                          {"conversationkit.(*Server).DescribeAsk", "core.(*Server).ReadLegionIssue", "issuekit.(*issueWrite).planLocks", "documentkit.(*Server).LockUploadDestination", "conversationkit.ReadNewComment", "core.readLegionBoardSetting", "asking.(*Asks).StartRun", "conversationkit.askServer.HoldAsk"},
	"it asks who may make one change to a record":                      {"issuekit.readIssuePriorityStanding"},
	"it writes what the request asked for":                             {"writequeue.(*Writes).CommitReading"},
	"it reads the grant a run stored, not the request's credential":    {"going.(*Server).goingGrantCallerChecked"},
	"it is a read that requests share":                                 {"core.(*GitHubSnippetFiles).Read"},
}

// Each read whose answer depends on a request's own caller or its credential, and that the handler
// uses only to go on, to refuse or to hide, is on the request's open timer. The rows send about one
// request for each such gate, as a person, as a limited member and by a credential that a private
// project is hidden from, so that each gate asks the store. A row runs a gate inside the context a
// route gives it (GateReads.Inside) where the route needs more than these fixtures hold.
//
// A row fails where its request sends any access read on no open timer, unless whatIsNoGate says
// what the read is instead, and where it no longer reaches its own gate. An access read is known by
// the mark an access clause carries (apitest.AccessMark), or by its words where it carries none
// (UnmarkedGates in testserver), and by the function that sent it. A function that reads for a gate and for other
// work alike, or that only sends another's statement, goes by its caller (namedByTheirCaller in apitest).
//
// A gate that only another route reaches, whose words are not here, or that another service answers
// (TestAGateThatEnvoyAnswersIsInItsRequestsObservedAuthTime) can still be missed. TestV2RouteTour sends
// a request to every /api/v2 route but those marked Undecoded, and finds the untimed gates whose
// statement answers only yes or no.
//
// A row fails too where its answer starts while the request's timer is open, since an answer can wait
// for the client: the rest of a late body, or a slow reader. It is checked at the writer the route's
// own handler is given, since a layer outside keeps a GET's 200 until the handler has returned, and at
// the server's edge, for what a layer answers itself. A request that sends no statement is not checked.
//
// The test fails where no row sends a statement that holds one of the words of UnmarkedGates, since a
// statement rewritten without them is no longer checked.
//
// Controls: each timer of a gate removed alone fails this test, a row of auth_series_test.go,
// auth_series_access_test.go or auth_series_stream_test.go here, one of auth_series_test.go in the
// routes package, or TestALateBodysQuestionIsObservedAndItsWaitIsNot in the rest package, but for the
// two of GateCallerScopes, the ones of RefuseLimitedToken, HoldJudgeToQueries and PresentedCredential,
// which hold only work in memory and what OptionalActor's own timer holds, and the one of
// ReadGitHubReader, whose two reads each have a timer of their own.
// refuseLimitedToken and GateCallerScopes stopping their timers after their refusals each fail the
// row of a request they refuse.
func TestEachAccessReadOfARequestIsOnItsOpenTimer(t *testing.T) {
	t.Parallel()
	gates := &testserver.GateReads{Timed: map[string]bool{}, Untimed: map[string]string{}}
	unused := map[string]string{}
	for reason, senders := range whatIsNoGate {
		for _, sender := range senders {
			unused[sender] = reason
		}
	}
	excused := maps.Clone(unused)
	unmet := map[string]bool{}
	for _, words := range testserver.UnmarkedGates {
		unmet[words] = true
	}
	for _, world := range []struct {
		name string
		rows func(*testing.T, *testserver.GateReads) []apitest.GateRow
	}{
		{"a private project beside a public one", twoProjectGateRows},
		{"a command run's plan", testserver.PlanGateRows},
		{"a GitHub snippet", snippetGateRows},
		{"a limited member in one project", limitedMemberGateRows},
		{"a CI job's results", resultsTokenGateRows},
		{"a repeated create", keptAnswerGateRows},
		{"a task that another project's team took", outsideTeamGateRows},
		{"a plan that hands a task to a child issue", delegatedPlanGateRows},
	} {
		t.Run(world.name, func(t *testing.T) {
			rows := world.rows(t, gates)
			gates.Taken()
			for _, row := range rows {
				response := row.Send()
				timed, untimed, met, answered := gates.Taken()
				for _, words := range met {
					delete(unmet, words)
				}
				if answered != "" {
					t.Errorf("%s: %s began the answer while the request's timer was open: stop the timer once its read has answered", row.What, answered)
				}
				if response.Code != row.Status {
					t.Errorf("%s: %d %.300s, want %d", row.What, response.Code, response.Body.String(), row.Status)
				}
				if !timed[row.Gate] {
					t.Errorf("%s sent no read of %s on an open timer: it sent %v on one, and %v on none", row.What, row.Gate,
						slices.Sorted(maps.Keys(timed)), slices.Sorted(maps.Keys(untimed)))
				}
				for sender, sql := range untimed {
					if _, known := excused[sender]; !known {
						t.Errorf("%s: %s sent an access read on no open timer: time it (sightkit.AuthTimeOf(ctx).Span), or say in whatIsNoGate what it is instead\n\t%.300s",
							row.What, sender, sql)
					}
					delete(unused, sender)
				}
			}
		})
	}
	for sender, reason := range unused {
		t.Errorf("whatIsNoGate excuses %s because %s, and no row sends an untimed access read of it: remove it", sender, reason)
	}
	for words := range unmet {
		t.Errorf("UnmarkedGates knows an access read by the words %q, and no row sends a statement that holds them: give the statement's words of today, add a row that sends it, or remove them", words)
	}
}

func twoProjectGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	const (
		person                          = "bob"
		approver, delegated, controller = "an-approve-only-token", "a-delegated-token", "controller"
	)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listed := `[]`
		if r.URL.Path == "/v1/sessions" {
			listed = `[{"session_id":"ses-of-a-pod","title":"In a pod","roles":["legion-` + strings.ToLower(apitest.PrivateTestProject) + `-tester"],"last_seen":100}]`
		}
		_, _ = w.Write([]byte(listed))
	}))
	testcleanup.Add(t, envoy.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Metrics: metrics.New(), Tracer: gates, EnvoyURL: envoy.URL, PushPublicKey: apitest.PushTestPublicKey,
		PodView: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{"ses-of-a-pod": {Owner: person}}}, AgentStream: agentstream.NewMemory(), Serve: gates.Serve, Register: apptest.RegisterModules,
	}, apitest.ServeDelegationForTest)
	caller := testserver.NewBrokerCaller(t)
	scoped := apitest.LiveNamedToken(caller.Jkt)
	scoped.Projects = []string{apitest.BrokerTestProject}
	rig.Broker.Says(apitest.ScopedToken, scoped)
	rig.Broker.Says(approver, apitest.ApproveOnlyAnswer(caller.Jkt))
	rig.Broker.SaysRaw(delegated, strings.ReplaceAll(apitest.DelegationWireAnswer(t, caller.Jkt, "s1"), "ACME", apitest.BrokerTestProject))

	own := testserver.SeedCheckResult(t, rig, testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Open"))
	hidden := testserver.SeedProject(t, rig, apitest.PrivateTestProject, "Hidden")
	apitest.SeedExec(t, rig.Database, "one project made private", `update projects set owner = 'alice', visibility = 'private' where key = $1`, hidden.Key)
	apitest.SeedPeople(t, rig.Database, person)
	apitest.SeedExec(t, rig.Database, "the sessions' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "a session of the project the person sees", `insert into session_projects (session_id, project_key) values ('ses-seen', $1)`, own.Key)
	rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+own.Issue+"/comments", map[string]any{"body": "It is in dispatch://" + own.Key + "/artifact/notes-md."})
	parent := apitest.CreatedIssue(t, "file a parent", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.Key, "title": "The parent", "spec": "# The parent\n\n:::requirement{#r1}\nIt opens.\n:::\n", "force": true})).Key
	asController := &testserver.ControllerAPIRig{BrokerTokenRig: rig, Caller: caller}
	reply := testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+own.Issue+"/comments", map[string]any{"body": "It stands under the remark.", "reply_to": own.Comment})
	daemon := testserver.LiveDaemonToken(caller.Jkt)
	daemon.Session, daemon.Projects = "legion-daemon:"+own.Key, []string{own.Key}
	rig.Broker.Says("daemon-"+own.Key, daemon)
	asController.PublishRevision(t, own.Key, new(apitest.BrokerTestSession), 1)
	asController.SaySession(controller, own.Key, apitest.BrokerTestSession)

	issue := "/api/v1/issues/" + own.Issue
	recorded := func(verdict string) string {
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, own.Issue, person, apitest.ResultBody("k2", verdict, apitest.HeadCommit, nil)).ID
	}
	failed, passed := recorded("fail"), recorded("pass")
	apitest.SeedSupersession(t, rig.Database, passed, failed)
	apitest.SeedExec(t, rig.Database, "a refused close, as an older build stored it", `
		insert into issue_close_requests (issue_key, request_id, expected_revision, actor, outcome, code, reason, revision)
		values ($1, gen_random_uuid(), 1, '{"kind":"user","id":"alice"}', 'refused', $2, $3, 1)`,
		own.Issue, apicode.CloseDefectOpen.Name(), own.Issue+" stays open: its defects "+failed+" still need tasks.")
	gone := apitest.UploadDocument(t, rig.Handler, issue, "gone.md", apitest.DeletedDocumentText("gone.md", "gone_ask")).Artifact
	testserver.AwaitSettled(t, rig.Database, gone.ID)
	apitest.MarkDeleted(t, rig.Database, gone.ID, 1)
	goneBlock := refs.BlockRef("dispatch://"+own.Issue+"/artifact/"+gone.Slug, "gone_ask")
	apitest.SeedExec(t, rig.Database, "a comment's event of before events listed their reply's projects",
		`update events set payload = payload || '{"reply_block":{"node":"comment/`+own.Comment+`#p1","text":"A remark."}}'::jsonb
			where type = 'comment.created' and issue_key = $1`, own.Issue)
	apitest.NameLegionDaemon(t, rig.Handler, own.Key, "https://legion.example")
	apitest.SeedLegionObservation(t, rig.Database, own.Key, own.Issue, legion.FieldPhase, `"awaiting_person"`, time.Now())
	apitest.SeedLegionObservation(t, rig.Database, own.Key, own.Issue, legion.FieldWaitingOn, `{"kind":"ask","ask":"`+own.Ask+`"}`, time.Now())

	asPerson := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, path, body, person)
		}
	}
	createsStaged := func(send func() *httptest.ResponseRecorder) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			defer pmdoc.CreateStagedForTest()()
			return send()
		}
	}
	by := func(token, method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return rig.Serve(caller.Presenting(t, method, path, token, body)) }
	}
	inside := func(asked *http.Request, gate func(context.Context) error) func() *httptest.ResponseRecorder {
		return gates.Inside(rig.Served, asked, func(r *http.Request) error {
			caller, _, err := api.ServerOptionalActorForTest(rig.Served, r)
			if err != nil {
				return err
			}
			r = core.RequestWithViewerForTest(r, caller)
			if _, err := api.ServerRequestViewerForTest(rig.Served, r.Context()); err != nil {
				return err
			}
			return gate(r.Context())
		})
	}
	token := apitest.MintPersonalToken(t, rig.Handler, person, "on the page", nil)
	readOnly := apitest.MintPersonalToken(t, rig.Handler, person, "that only reads", []string{model.ScopeRead})
	unscoped := apitest.MintPersonalToken(t, rig.Handler, person, "that holds no scope", []string{})
	another := apitest.MintPersonalToken(t, rig.Handler, "alice", "of another person", nil)
	scopes := map[string]any{"scopes": []string{model.ScopePerson}}
	byToken := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
	byToken.Header.Set("Authorization", "Bearer "+token.Token)
	byPersonal := func(token apitest.AgentTokenResponse, method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, method, path, body, token.Token)
		}
	}
	child := func(title string) map[string]any {
		return map[string]any{"project": own.Key, "title": title, "parent": parent, "blocked_by": []string{own.Issue}, "force": true}
	}
	asDaemon := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return by("daemon-"+own.Key, method, path, body)
	}
	workflow := "/api/v2/issues/" + own.Issue
	keyedReport := func() *httptest.ResponseRecorder {
		return rig.Serve(testserver.SignedRunReport(t, caller, "daemon-"+own.Key, workflow+"/runs/"+uuid.NewString()+"/reports", report.Submission{
			Launch: 1, BindingID: uuid.NewString(), Session: apitest.BrokerTestSession,
			Facts: report.Facts{Summary: "A report of a run that no launch holds.", Commit: "0123456789abcdef0123456789abcdef01234567", Body: `{}`},
		}, uuid.NewString()))
	}
	admitted := apitest.CreatedIssue(t, "file an issue to admit", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": own.Key, "title": "Admitted once", "force": true})).Key
	apitest.WantStatus(t, "make it ready to admit", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+admitted, map[string]any{"status": "todo", "labels": []string{"legion"}}), http.StatusOK)
	var beforeAdmission int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, admitted).Scan(&beforeAdmission); err != nil {
		t.Fatal(err)
	}
	admit := func() *httptest.ResponseRecorder {
		asked := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+admitted, "daemon-"+own.Key,
			map[string]any{"status": "in_progress", "expected_sequence": beforeAdmission, "check_admission": true})
		asked.Header.Set(contracts.IdempotencyKeyHeader, "an-admission-kept-with-its-events")
		return rig.Serve(asked)
	}
	apitest.WantStatus(t, "admit it", admit(), http.StatusOK)
	searched := apitest.SeedSearchRecords(t, rig.Database, apitest.SeededSearchRecord{CallerID: person, Kinds: []string{"document"}, Ids: []string{own.Document}})[0]
	remover := model.Actor{Kind: "user", ID: person}
	testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(parent), "subscription.removed", remover, model.SubscriptionRemovedEventPayload{
		SessionID: "ses-seen", By: remover, Topics: []string{contracts.LegacyDispatchIssueSubject(parent, ">")},
	}, time.Time{})
	unsubscribes := byPersonal(token, http.MethodGet, "/api/v2/agents/ses-seen/unsubscribe-requests", nil)
	passing := "yes"
	for kind, payload := range map[string]any{
		model.CheckStateChangedEventType: model.CheckStateChangedEventPayload{Issue: own.Issue, State: &passing, Roles: []string{"tester"}, Results: []string{own.Result}},
		"issue.updated": model.IssueEventPayload{
			Issue: model.Issue{Key: own.Issue, Title: "Names a question by its document alone"},
			ReferenceChangesPayload: model.ReferenceChangesPayload{
				ReferencesChanged: []model.ChangedReference{{Kind: "ask", ID: own.Ask, ArtifactID: &own.Document}},
			},
		},
	} {
		testserver.SeedUnsubscribeEvent(t, rig.Database, core.IssueOwnerForTest(own.Issue), kind, remover, payload, time.Time{})
	}
	onGitHub := func(read func(context.Context, api.GitHubReader) error) func() *httptest.ResponseRecorder {
		return gates.Inside(rig.Served, apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, person), func(r *http.Request) error {
			reader, err := api.ReadGitHubReader(r.Context(), api.ServerDepsForTest(rig.Served).Store, person)
			if err != nil {
				return err
			}
			return read(r.Context(), reader)
		})
	}
	checksOfCommit := onGitHub(func(ctx context.Context, reader api.GitHubReader) error {
		_, err := reader.Commit(ctx, "acme/widgets", apitest.HeadCommit)
		return err
	})
	direct := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a direct post", `insert into comments (id, direct_session_id, author, body) values ($1, 'ses-seen', '{"kind":"user","id":"alice"}', 'A direct post.')`, direct)
	apitest.WantStatus(t, "pin an agent", asPerson(http.MethodPatch, "/api/v2/me/marks/agent/ses-seen", map[string]any{"pinned": true})(), http.StatusOK)
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{Timeout: time.Minute, Client: rerank.KeptOrder{}}
	rerankedKeySearch := func(key string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			asked := apitest.SearchAs("/api/v1/search/results?q="+url.QueryEscape(key), person, "a-reranked-search-of-a-key")
			asked.Header.Set(searchkit.RerankerHeader, "on")
			return apitest.ServeSearch(rig.Handler, asked)
		}
	}
	return []apitest.GateRow{
		{What: "a person's read of an issue", Gate: "sightkit.ReadSightRow", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue, nil)},
		{What: "a person's read of an issue's subscribers", Gate: "sightkit.IssueProject", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue+"/subscribers", nil)},
		{What: "a person's read of an issue's references", Gate: "sightkit.ReadSightRow", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue+"/references", nil)},
		{What: "a person's read of an issue's events", Gate: "sightkit.MissesProject", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue+"/events", nil)},
		{What: "which results those events may name", Gate: "core.(*Server).readableResultRoles", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue+"/events?exclude_types=issue.updated", nil)},
		{What: "which questions and documents they may cite", Gate: "core.(*Server).readableIDs", Status: http.StatusOK, Send: asPerson(http.MethodGet, issue+"/events?exclude_types="+model.CheckStateChangedEventType, nil)},
		{What: "a person's read of what an issue waits on", Gate: "sightkit.LegionWaitsSeen", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/issues/"+own.Issue+"?include=legion", nil)},
		{What: "a person's read of the Legion board", Gate: "sightkit.LegionWaitsSeen", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/projects/"+own.Key+"/legion/board", nil)},
		{What: "a person's read of what a Legion daemon reported", Gate: "legion.repeatedObservations", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/projects/"+own.Key+"/legion/observations?from="+
			url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))+"&to="+url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), nil)},
		{What: "a person's read of every project's admission block", Gate: "sightkit.MissesProject", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/legion/admission-blocks", nil)},
		{What: "a person's read of an ask", Gate: "core.ReadAskSeen", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/asks/"+own.Ask, nil)},
		{What: "a person's list of asks without a source", Gate: "access.Resolve", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/asks", nil)},
		{What: "a person's comment placed under an ask", Gate: "conversationkit.resolveUnder", Status: http.StatusCreated, Send: asPerson(http.MethodPost, issue+"/comments",
			map[string]any{"body": "It stands under the ask.", "under": "dispatch://" + own.Issue + "/ask/" + own.Ask})},
		{What: "a person's comment that responds to a reply", Gate: "conversationkit.resolveUnder", Status: http.StatusCreated, Send: asPerson(http.MethodPost, issue+"/comments",
			map[string]any{"body": "It answers the reply.", "responds_to": "dispatch://" + own.Issue + "/comment/" + reply})},
		{What: "a person's requirement that an ask informed", Gate: "conversationnodes.(*batch).informedBy", Status: http.StatusOK, Send: asPerson(http.MethodPost, "/api/v2/issues/"+own.Issue+"/node-operations",
			map[string]any{"ops": []map[string]any{{"op": "create", "kind": "requirement", "text": "A comment keeps its place.",
				"under": "dispatch://" + own.Issue + "/message/" + own.Message, "informed_by": []string{"dispatch://" + own.Issue + "/ask/" + own.Ask}}}})},
		{What: "a person's count of what refers to an issue", Gate: "refs.ReferencedByIssueReadable", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/v2/reference-row-count?"+apitest.ReferenceRowsQuery("dispatch://"+own.Issue, "header").Encode(), nil)},
		{What: "a person's read of a comment's followers", Gate: "conversations.CommentProject", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/comments/"+own.Comment+"/followers", nil)},
		{What: "a person's read of their mark on a document", Gate: "sightkit.ReadSightRow", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/me/marks/document/"+own.Document, nil)},
		{What: "a person's read of a deleted document's block", Gate: "graphkit.hidesBlock", Status: http.StatusGone, Send: asPerson(http.MethodGet, "/api/v1/references?to="+url.QueryEscape(goneBlock), nil)},
		{What: "a person's reranked search of a key alone", Gate: "searchkit.(*Server).ReadSearchEngineOf", Status: http.StatusOK, Send: rerankedKeySearch(own.Issue)},
		{What: "a person's reranked search of a key whose project is hidden from them", Gate: "searchkit.SearchParameters.keysAloneReadable", Status: http.StatusOK, Send: rerankedKeySearch(hidden.Issue)},
		{What: "a person's read of the search's coverage", Gate: "sightkit.MissesProject", Status: http.StatusNotFound, Send: asPerson(http.MethodGet, "/api/v2/search-coverage", nil)},
		{What: "a person's search of issues for one exact key", Gate: "searchkit.(*Server).readIssueKey", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/search?kind=issue&q="+own.Issue, nil)},
		{What: "a person's record of the search hit they opened", Gate: "refs.TargetNodes", Status: http.StatusCreated, Send: asPerson(http.MethodPost, "/api/v2/search-records/"+searched+"/opened-hits",
			map[string]any{"kind": "document", "id": own.Document, "rank": 1})},
		{What: "a person's read of the roster", Gate: "core.(*Server).ownPodSessions", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/agents", nil)},
		{What: "a person's read of the pods of a session they see and of one their pod runs", Gate: "core.(*Server).ownPodSessions", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/v2/agents/pods?id=ses-seen&id=ses-of-a-pod", nil)},
		{What: "a person's read of the roster, where an agent's role names a hidden project", Gate: "access.(*Server).withoutHiddenRoles", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/agents", nil)},
		{What: "a person's read of that agent's state", Gate: "access.(*Server).withoutHiddenRoles", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/v2/agents/states?id=ses-of-a-pod", nil)},
		{What: "a person's read of their mark on a thread", Gate: "inbox.(*Server).requireSeen", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/v2/me/marks/thread/"+own.Comment, nil)},
		{What: "a person's read of their mark on a thread that is not there", Gate: "inbox.(*Server).requireSeen", Status: http.StatusNotFound,
			Send: asPerson(http.MethodGet, "/api/v2/me/marks/thread/"+uuid.NewString(), nil)},
		{What: "a person's read of the earlier messages of an agent", Gate: "access.(*Server).readsSessionContent", Status: http.StatusConflict,
			Send: asPerson(http.MethodGet, "/api/v2/agents/"+uuid.NewString()+"/stream/history?before="+contracts.AgentStreamHistoryProbe, nil)},
		{What: "a person's mark on a reply of an agent", Gate: "inbox.requireOwnReplies", Status: http.StatusBadRequest,
			Send: asPerson(http.MethodPatch, "/api/v2/me/marks/agent/ses-seen", map[string]any{"read_replies": []string{uuid.NewString()}})},
		{What: "a person's marks on a document", Gate: "access.(*Server).unseen", Status: http.StatusOK, Send: asPerson(http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{{"kind": "document", "id": own.Document, "read_version": 1}}})},
		{What: "a person's marks on an ask", Gate: "access.(*Server).unseen", Status: http.StatusOK, Send: asPerson(http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{{"kind": "ask", "id": own.Ask, "snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}})},
		{What: "a person's first device", Gate: "platform.(*Server).postPushSubscription", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return apitest.PushTestRequest(t, rig.Handler, http.MethodPost, apitest.PushSubscriptionsPath, person, apitest.TestServerURL, apitest.PushTestBody(apitest.PushTestEndpoint, "Phone"))
		}},
		{What: "a person's create under a parent, behind a blocker", Gate: "sightkit.SeenIssueKeys", Status: http.StatusCreated, Send: asPerson(http.MethodPost, "/api/v1/issues", child("By a person"))},
		{What: "a credential's create under a parent, behind a blocker", Gate: "issuekit.ReadCreateParent", Status: http.StatusCreated, Send: by(apitest.ScopedToken, http.MethodPost, "/api/v1/issues", child("By a credential"))},
		{What: "a credential's create in its project", Gate: "sightkit.ProjectVisibility", Status: http.StatusCreated, Send: by(apitest.ScopedToken, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": own.Key, "title": "Alone", "force": true})},
		{What: "a person's read of the coverage of an issue with children", Gate: "documentkit.seenDescendants", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v1/issues/"+parent+"/coverage", nil)},
		{What: "a credential's change of a blocker", Gate: "core.ReadDependencyKeys", Status: http.StatusOK, Send: by(apitest.ScopedToken, http.MethodPatch, issue, map[string]any{"parent": parent})},
		{What: "a credential's comment on an issue", Gate: "sightkit.IssueProject", Status: http.StatusCreated, Send: by(apitest.ScopedToken, http.MethodPost, issue+"/comments", map[string]any{"body": "Seen."})},
		{What: "a credential's change of an issue's status", Gate: "sightkit.IssueProject", Status: http.StatusOK, Send: by(apitest.ScopedToken, http.MethodPost, issue+"/status-change", map[string]any{"status": "todo"})},
		{What: "a credential's result of a check", Gate: "sightkit.IssueProject", Status: http.StatusOK, Send: by(apitest.ScopedToken, http.MethodPost, issue+"/results/dry-run", apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))},
		{What: "a credential's retraction of a result", Gate: "sightkit.IssueProject", Status: http.StatusCreated, Send: by(apitest.ScopedToken, http.MethodPost, "/api/v1/results/"+own.Result+"/retract", map[string]any{"reason": "It read another commit."})},
		{What: "a person's retraction of a result that explains an earlier one", Gate: "core.SeesResult", Status: http.StatusOK,
			Send: asPerson(http.MethodPut, "/api/v2/results/"+passed+"/state", map[string]any{"state": "retracted", "reason": "It read another commit."})},
		{What: "a person's read of a refused close that an older build stored", Gate: "core.CollectDefectsAsOwner", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, workflow+"/close", nil)},
		{What: "a person's comment, whose answer names the events they see", Gate: "core.(*Server).seenWriteEvents", Status: http.StatusCreated,
			Send: asPerson(http.MethodPost, issue+"/comments", map[string]any{"body": "Which events does it write?"})},
		{What: "a credential's read of a head's checks", Gate: "delivery.(*Server).getCIVerification", Status: http.StatusNotFound, Send: by(apitest.ScopedToken, http.MethodGet, apitest.CiVerificationPath(own.Issue, apitest.CiVerificationHead()), nil)},
		{What: "a person's rewrite of an ask", Gate: "asks.(*Reads).InProjectOf", Status: http.StatusServiceUnavailable, Send: asPerson(http.MethodPut, "/api/v2/asks/"+own.Ask+"/rewrite", nil)},
		{What: "a person's stream of an ask's rewrite at its replaced address", Gate: "asks.(*Reads).InProjectOf", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/asks/"+own.Ask+"/rewrites/stream", nil)},
		{What: "an approve-only token's answer to an ask", Gate: "requestkit.askKind", Status: http.StatusForbidden, Send: func() *httptest.ResponseRecorder {
			answer := caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+own.Ask+"/answer", approver, map[string]any{"text": "This way.", "expected_edited_at": nil})
			answer.Header.Set(contracts.IdempotencyKeyHeader, "an-approve-only-answer")
			return rig.Serve(answer)
		}},
		{What: "a delegated token's reply to a comment", Gate: "conversations.CommentProject", Status: http.StatusCreated, Send: by(delegated, http.MethodPost, issue+"/comments", map[string]any{"body": "Agreed.", "reply_to": own.Comment})},
		{What: "a controller's write of its project's assignee", Gate: "core.LockProjectP0ControllerMatch", Status: http.StatusOK, Send: by(controller, http.MethodPatch, "/api/v2/projects/"+own.Key, map[string]any{"default_assignee": apitest.BrokerTestPerson})},
		{What: "a controller's create of a P0 issue", Gate: "core.projectP0ControllerMatches", Status: http.StatusCreated, Send: by(controller, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": own.Key, "title": "At once", "priority": 0, "force": true})},
		{What: "a personal token's sign-in to the page", Gate: "core.(*Server).lookUpPersonalToken", Status: http.StatusOK, Send: inside(byToken, func(context.Context) error { return nil })},
		{What: "a personal token's read of its person's marks on agents", Gate: "inbox.(*Server).LeaveOutUnseenAgents", Status: http.StatusOK, Send: byPersonal(token, http.MethodGet, "/api/v1/me/agents/state", nil)},
		{What: "a read-only token's comment, which the limited-token gate refuses", Gate: "core.(*Server).lookUpPersonalToken", Status: http.StatusForbidden,
			Send: byPersonal(readOnly, http.MethodPost, issue+"/comments", map[string]any{"body": "It only reads."})},
		{What: "a token's marks with no scope, which the scope gate refuses", Gate: "core.(*Server).lookUpPersonalToken", Status: http.StatusForbidden,
			Send: byPersonal(unscoped, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "document", "id": own.Document, "read_version": 1}}})},
		{What: "a personal token's comment as a session it names", Gate: "access.SessionOfAnotherPerson", Status: http.StatusCreated,
			Send: byPersonal(token, http.MethodPost, issue+"/comments", map[string]any{"body": "As a session.", "actor": apitest.NamedSession("ses-seen")})},
		{What: "a person's comment on an issue", Gate: "access.issueMissingOrUnseen", Status: http.StatusCreated, Send: asPerson(http.MethodPost, issue+"/comments", map[string]any{"body": "A comment."})},
		{What: "a person's change of their token's scopes", Gate: "access.(*Server).holdsAgentToken", Status: http.StatusOK, Send: asPerson(http.MethodPatch, "/api/v2/me/agent-tokens/"+token.ID, scopes)},
		{What: "a person's revocation of another person's token", Gate: "access.(*Server).holdsAgentToken", Status: http.StatusNotFound, Send: asPerson(http.MethodDelete, "/api/v2/me/agent-tokens/"+another.ID, nil)},
		{What: "a person's change of their read-only token's scopes", Gate: "access.(*Server).updateAgentTokenScopesFrom", Status: http.StatusBadRequest, Send: asPerson(http.MethodPatch, "/api/v2/me/agent-tokens/"+readOnly.ID, scopes)},
		{What: "a person's read of the session for new issues", Gate: "issues.(*Server).withholdNewIssueSession", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			if _, err := rig.Database.Pool.Exec(t.Context(), `insert into new_issue_settings (singleton, label, session, updated_by) values (true, '', 'ses-seen', '{"kind":"user","id":"alice"}')`); err != nil {
				t.Fatalf("name a session for new issues: %v", err)
			}
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/settings/new-issue", nil, person)
			if _, err := rig.Database.Pool.Exec(t.Context(), `delete from new_issue_settings`); err != nil {
				t.Fatalf("take the session for new issues back: %v", err)
			}
			return response
		}},
		{What: "a write made for a run of the command bar", Gate: "going.(*Server).ReadLiveGoingRun", Status: http.StatusNotFound, Send: func() *httptest.ResponseRecorder {
			asked := apitest.NewDispatchRequest(t, http.MethodPost, issue+"/comments", map[string]any{"body": "For a run."}, person)
			asked.Header.Set(contracts.GoingRunHeader, uuid.NewString())
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, asked)
			return response
		}},
		{What: "a person's read of a person's page", Gate: "graph.(*Server).ReadPersonNodes", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/nodes?person="+apitest.BrokerTestPerson, nil)},
		{What: "a daemon's read of a run's report", Gate: "issues.readRunReportAccess", Status: http.StatusNotFound, Send: by("daemon-"+own.Key, http.MethodGet, "/api/v2/issues/"+own.Issue+"/runs/"+uuid.NewString()+"/report", nil)},
		{What: "a report whose key asks for its issue's project", Gate: "issues.readRunReportAccess", Status: http.StatusNotFound, Send: keyedReport},
		{What: "a report whose key asks for the launch it reports", Gate: "issues.readReportSubmissionLaunch", Status: http.StatusNotFound, Send: keyedReport},
		{What: "a daemon's check of a prepared pull request", Gate: "legion.(*Server).preparedPullBasis", Status: http.StatusOK, Send: asDaemon(http.MethodPost, workflow+apitest.PreparedPullRoute, apitest.PreparedPullBody(own.Issue))},
		{What: "a session's read of an issue's workflow", Gate: "legionkit.readWorkflowPeopleFor", Status: http.StatusOK, Send: asDaemon(http.MethodGet, workflow+"/workflow", nil)},
		{What: "a person's plan whose task needs an issue they cannot see", Gate: "refs.ReadableIssues", Status: http.StatusBadRequest, Send: createsStaged(asPerson(http.MethodPost, issue+"/artifacts",
			map[string]any{"name": "plan.md", "content": ":::plan_task{#after role=\"implementer\" needs=\"dispatch://" + hidden.Issue + "\"}\nUse its result.\n:::\n"}))},
		{What: "a daemon's repeat of an admission whose receipt names events", Gate: "issues.(*Server).visibleAdmissionEventIDs", Status: http.StatusOK, Send: admit},
		{What: "a person's search for related work, an issue left out", Gate: "search.(*Server).requireProjectIssue", Status: http.StatusOK, Send: asPerson(http.MethodPost, "/api/v1/projects/"+own.Key+"/related",
			map[string]any{"title": "The parent", "exclude_issue": own.Issue, "keywords_only": true})},
		{What: "a person's read of the children of an issue, behind blockers", Gate: "issues.visibleTreeBlockers", Status: http.StatusOK, Send: asPerson(http.MethodGet, "/api/v2/issues/"+parent+"/tree?kind=issue", nil)},
		{What: "a person's order of issues to deliver", Gate: "deliveryrank.loadAcross", Status: http.StatusOK, Send: asPerson(http.MethodPost, "/api/v2/delivery-rank", map[string]any{"issues": []string{own.Issue}})},
		{What: "a credential's change of an issue's status, whose answer looks below the issue", Gate: "core.BelowHiddenIssues", Status: http.StatusOK,
			Send: by(apitest.ScopedToken, http.MethodPost, issue+"/status-change", map[string]any{"status": "backlog"})},
		{What: "a credential's reply under an id that no message holds", Gate: "core.SideQuestionWriter", Status: http.StatusNotFound,
			Send: by(apitest.ScopedToken, http.MethodPost, "/api/v2/messages/"+uuid.NewString()+"/replies", map[string]any{"attempt": 1, "body": "Answered."})},
		{What: "a person's reply that names a direct post", Gate: "core.SeesDirectPost", Status: http.StatusOK, Send: inside(apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			viewer, err := api.ServerRequestViewerForTest(rig.Served, ctx)
			if err != nil {
				return err
			}
			_, err = core.SeesDirectPost(ctx, api.ServerDepsForTest(rig.Served).Store.Pool, direct, viewer)
			return err
		})},
		{What: "a personal token's read of a session's unsubscribe requests", Gate: "access.SessionOfPerson", Status: http.StatusOK, Send: unsubscribes},
		{What: "whether that session works in a hidden project", Gate: "sessionanswers.judgeSession", Status: http.StatusOK, Send: unsubscribes},
		{What: "which of those requests are about a hidden project", Gate: "access.unseenUnsubscribeRequests", Status: http.StatusOK, Send: unsubscribes},
		{What: "a person's stream of an answer to a question no one asked", Gate: "going.(*Server).ReadGoingRequest", Status: http.StatusNotFound,
			Send: asPerson(http.MethodGet, "/api/v2/going-requests/"+uuid.NewString()+"/stream", nil)},
		{What: "a person's read of a day of the merge bot's journal", Gate: "delivery.readMergeBotStagingMembers", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/v2/merge-bot/journal?repo=acme/widgets&day=2026-12-07", nil)},
		{What: "a person's read of a page of the merge bot's stagings", Gate: "delivery.readMergeBotDayMembers", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/internal/merge-bot/staging?repo=acme/widgets&day=2026-12-07", nil)},
		{What: "a person's read of a page of the merge bot's groups", Gate: "delivery.readMergeBotGroupRanks", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/internal/merge-bot/groups?repo=acme/widgets&day="+time.Now().UTC().Format(time.DateOnly), nil)},
		{What: "a person's read of a page of the merge bot's journal", Gate: "delivery.readMergeBotDayJournalMembers", Status: http.StatusOK,
			Send: asPerson(http.MethodGet, "/api/internal/merge-bot/journal?repo=acme/widgets&day=2026-12-07", nil)},
		{What: "a person's read of a commit's checks through the GitHub proxy", Gate: "api.GitHubReader.pullRequestsAt", Status: http.StatusOK, Send: checksOfCommit},
		{What: "the projects of that commit's repository", Gate: "api.GitHubReader.hidesRepository", Status: http.StatusOK, Send: checksOfCommit},
		{What: "a person's read of a pull request through the GitHub proxy", Gate: "sightkit.PullRequestSights", Status: http.StatusOK,
			Send: onGitHub(func(ctx context.Context, reader api.GitHubReader) error {
				_, err := reader.Number(ctx, "acme/widgets", 7)
				return err
			})},
		{What: "a pull request that only its title names an issue of", Gate: "sightkit.NamesHiddenIssue", Status: http.StatusOK,
			Send: onGitHub(func(ctx context.Context, reader api.GitHubReader) error {
				_, err := reader.Titled(ctx, "Open the widget ("+own.Issue+")", "")
				return err
			})},
		{What: "a write on a node no issue holds", Gate: "nodes.findWrittenNode", Status: http.StatusNotFound, Send: inside(apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			caller := model.BrowserActor(person)
			ctx = core.WithRequestViewerForTest(ctx, caller)
			reader, err := api.ServerGraphReaderForTest(rig.Served, ctx, caller)
			if err == nil {
				_, _, err = nodes.FindWrittenNodeForTest(ctx, api.ServerDepsForTest(rig.Served).Store.Pool, reader.Reader(), own.Issue, "comment/"+uuid.NewString())
			}
			return err
		})},
		{What: "a person's pointer to a check from a node no issue holds", Gate: "nodes.findWrittenNode", Status: http.StatusNotFound,
			Send: asPerson(http.MethodPost, issue+apitest.NodePath("comment/"+uuid.NewString(), "pointers"), map[string]any{
				"kind": graphstore.TuplePreventedBy, "action": issuekit.PointerAppendForTest, "to": refs.BlockRef("dispatch://"+own.Issue+"/artifact/verification-md", "k1"),
			})},
		{What: "a definition of an ask's words", Gate: "core.ReadAskSeen", Status: http.StatusOK, Send: inside(apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			_, err := api.ServerDefineSubjectForTest(rig.Served, ctx, graphkit.DefineInputForTest{AskID: own.Ask}, person, []string{"way"})
			return err
		})},
		{What: "a spec form's finding in another document", Gate: "core.specFormHeldFrom", Status: http.StatusOK, Send: inside(apitest.NewDispatchRequest(t, http.MethodGet, "/", nil, person), func(ctx context.Context) error {
			_, _, _, err := core.SpecFormAnswerForForTest(ctx, api.ServerDepsForTest(rig.Served).Store.Pool, gone.ID, nil, []core.SpecFormFindingForTest{{ArtifactID: own.Document}}, core.SpecFormListForTest{})
			return err
		})},
	}
}

func snippetGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	database := storetest.Open(t)
	rig := testserver.SnippetRigOn(t, testserver.TestServerOptions{
		Store: storetest.TracedStore(t, database, gates), Metrics: metrics.New(), Serve: gates.Serve,
		Identity: &apitest.OnePrincipalIdentity{Header: apitest.HeaderIdentity(database), LoginField: "alice", PrincipalField: apitest.DrivePrincipal},
	})
	rig.Github.Private = true
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	apitest.LinkGitHubAccount(t, database, "alice", apitest.DrivePrincipal, "a-linked-token-not-a-secret", "a-refresh-token-not-a-secret")
	apitest.SeedPeople(t, database, "bob")
	read := func(login string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, apitest.SnippetsTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 20), nil, login)
		}
	}
	return []apitest.GateRow{
		{What: "a person's snippet of a repository no project they see names", Gate: "github.(*Server).getGitHubSnippet", Status: http.StatusOK, Send: read("bob")},
		{What: "a person's snippet through their linked account", Gate: "github.(*Server).linkedConnection", Status: http.StatusOK, Send: read("alice")},
		{What: "their linked account's token", Gate: "github.(*Server).snippetReader", Status: http.StatusOK, Send: read("alice")},
		{What: "their linked account, read again", Gate: "github.(*Server).currentSnippetReader", Status: http.StatusOK, Send: read("alice")},
		{What: "what they may see of the repository", Gate: "github.snippetAuthority", Status: http.StatusOK, Send: read("alice")},
	}
}

func limitedMemberGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	f := testserver.NewNamedPersonFixtureOn(t, testserver.TestServerOptions{Metrics: metrics.New(), Tracer: gates, Serve: func(served *api.ServerForTest, mounted http.Handler) http.Handler {
		api.ServerDepsForTest(served).ResolveWriteDestinations = func(_ context.Context, _ func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			return []model.WriteEventDestinations{{
				Event: model.Event{ID: ids[0], Project: apitest.NamedPersonProject},
				Items: []model.WriteRecipient{{Kind: "person", ID: apitest.NamedPersonAuthor}},
			}}, nil
		}
		return gates.Serve(served, mounted)
	}})
	ask := f.OpenAsk(t, f.Issue)
	issue := "/api/v1/issues/" + f.Issue
	created := f.Send(t, http.MethodPost, issue+"/artifacts", map[string]string{"name": "draft.md", "content": "# Draft"}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "create a readable draft", created, http.StatusCreated)
	document := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, created).Artifact.ID
	send := func(method, path string, body any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder { return f.Send(t, method, path, body, apitest.AccessRestricted) }
	}
	atPresentCut := func(path string) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return f.Send(t, http.MethodGet, path+"?as_of="+url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano)), nil, apitest.AccessRestricted)
		}
	}
	timed := api.NewServerForTest(core.ServerFieldsForTest{Deps: f.Deps})
	(*api.ServerAuthSecondsForTest(timed)) = requestkit.RegisterAuthSecondsForTest(metrics.New())
	limited := model.Viewer{Person: apitest.AccessRestricted, Restricted: true, Sees: []string{apitest.NamedPersonProject}}
	asked := httptest.NewRequest(http.MethodPost, "/", nil)
	asked = asked.WithContext(core.WithHeldViewerForTest(asked.Context(), limited))
	inside := func(gate func(context.Context) error) func() *httptest.ResponseRecorder {
		return gates.Inside(timed, asked, func(r *http.Request) error { return gate(r.Context()) })
	}
	return []apitest.GateRow{
		{What: "their issue given to another person", Gate: "issuekit.AllowedProjectLogin", Status: http.StatusOK, Send: send(http.MethodPatch, issue, map[string]any{"assignee": apitest.NamedPersonAuthor})},
		{What: "their mention of another person", Gate: "core.VisiblePersonMentions", Status: http.StatusCreated, Send: send(http.MethodPost, issue+"/comments",
			map[string]any{"body": "The notes are ready.", "mentions": []map[string]string{{"target": "person:" + apitest.NamedPersonAuthor}}})},
		{What: "their comment, whose answer names who it reaches", Gate: "core.(*namedPeopleFilter).names", Status: http.StatusCreated, Send: send(http.MethodPost, issue+"/comments", map[string]any{"body": "Who reads this?"})},
		{What: "their read of an issue's events", Gate: "core.(*namedPeopleFilter).names", Status: http.StatusOK, Send: send(http.MethodGet, issue+"/events", nil)},
		{What: "their edit beside another person's", Gate: "core.(*Server).participantsSeen", Status: http.StatusConflict, Send: inside(func(context.Context) error {
			return &docs.ErrEditLost{ArtifactID: document, Participants: []model.Actor{{Kind: "user", ID: apitest.NamedPersonAuthor}}}
		})},
		{What: "their read of an ask at a past time", Gate: "core.ReadAskSeen", Status: http.StatusOK, Send: atPresentCut("/api/v1/asks/" + ask)},
		{What: "their read of an issue's asks at a past time", Gate: "sightkit.ReadSightRow", Status: http.StatusOK, Send: atPresentCut(issue + "/asks")},
	}
}

func resultsTokenGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{Metrics: metrics.New(), Tracer: gates, Serve: gates.Serve})
	token := rig.Token(nil)
	return []apitest.GateRow{
		{What: "a job's result for the project of its repository", Gate: "checks.(*Server).recordSpecCheckResultAs", Status: http.StatusCreated, Send: func() *httptest.ResponseRecorder {
			return rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck))
		}},
	}
}

func keptAnswerGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	options := testserver.NearCopyVerdictOptions(t)
	options.Metrics, options.Tracer, options.Serve = metrics.New(), gates, gates.Serve
	handler, database, deps := testserver.NewTestServer(t, options)
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	fixture := apitest.NewDuplicateVocabulary(t, handler, "KEPT", 1)
	create := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fixture.Project, "title": fixture.Title, "spec": fixture.Spec, "force": true,
		}, "bob", "a-kept-near-copy")
	}
	names := func(response *httptest.ResponseRecorder) bool {
		matches := testserver.CreatedSuggestions(t, response).TitleMatches
		return len(matches) > 0 && matches[0].Key == fixture.Candidate.Key
	}
	first := create()
	apitest.NamedPersonStatus(t, "a create beside its near copy", first, http.StatusCreated)
	if apitest.Replayed(first) || !names(first) {
		t.Fatalf("the first create (replayed %t) names no near copy %s: %s", apitest.Replayed(first), fixture.Candidate.Key, first.Body.String())
	}
	return []apitest.GateRow{
		{What: "a person's repeat of a create whose kept answer names a near copy", Gate: "usecases.readableKeptNames", Status: http.StatusCreated, Send: func() *httptest.ResponseRecorder {
			again := create()
			if !apitest.Replayed(again) || !names(again) {
				t.Errorf("the repeat (replayed %t) is not the kept answer that names %s: %s", apitest.Replayed(again), fixture.Candidate.Key, again.Body.String())
			}
			return again
		}},
	}
}

func outsideTeamGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Metrics: metrics.New(), Tracer: gates, Serve: gates.Serve})
	tour := &testserver.RouteTour{Handler: broker.Handler, Database: broker.Database, BrokerTokens: broker.Broker}
	issue := tour.Issue(t)
	source := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOf(issue.Key), nil).As}
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOf(issue.Key), "acme/source")
	source.SetPlan(t, map[string]any{"id": "work", "role": "reviewer"})
	taker, team := testserver.ActiveTaskTeam(t, tour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the task for a team of another project",
		source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon,
			apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "reviewer")), http.StatusOK))
	launch := "/runs/" + grant.Attempt + "/launches/1"
	placed := map[string]any{
		"team_run": team, "session": taker.Worker(t, "session-of-the-outside-team").Token, "binding_id": uuid.NewString(),
		"readiness_revision": source.LaunchRevision(t, grant.Attempt),
	}
	return []apitest.GateRow{
		{What: "another project's daemon confirming the launch it placed", Gate: "core.(*Server).executesOutsideTask", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return source.Call(t, http.MethodPut, launch, taker.Daemon, placed)
		}},
		{What: "another project's daemon retiring that launch", Gate: "core.(*Server).executesOutsideTask", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return source.Call(t, http.MethodDelete, launch, taker.Daemon, nil)
		}},
		{What: "another project's daemon closing the task's custody", Gate: "core.(*Server).executesOutsideTask", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return source.Call(t, http.MethodPost, "/tasks/work/release/close", taker.Daemon, map[string]any{"team_run": team, "attempt": grant.Attempt})
		}},
	}
}

func delegatedPlanGateRows(t *testing.T, gates *testserver.GateReads) []apitest.GateRow {
	broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Metrics: metrics.New(), Tracer: gates, Serve: gates.Serve})
	tour := &testserver.RouteTour{Handler: broker.Handler, Database: broker.Database, BrokerTokens: broker.Broker}
	child, parent := testserver.NewDependencyPlanIssue(t, tour, "work"), tour.Issue(t)
	apitest.WantStatus(t, "put the child under the parent",
		child.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"parent": parent.Key}), http.StatusOK)
	parent.Document = testserver.CreateIssueDocument(t, tour.Handler, parent.Key, "plan.md",
		":::plan_task{#delegate issue=\"dispatch://"+child.Issue.Key+"\"}\nHand this to the child.\n:::\n").ID
	plan := testserver.DependencyPlanIssue{Plan: uuid.NewString(), TaskWorkflowRig: testserver.TaskWorkflowRig{
		RouteTour: tour, Issue: parent, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOf(parent.Key), nil).As,
	}}
	delegate := apitest.GraphTask("delegate")
	delegate["child_issue"] = child.Issue.Key
	apitest.WantStatus(t, "select the plan that names the child", tour.Serve(plan.Selection(t, plan.Plan, 1, delegate)), http.StatusOK)
	return []apitest.GateRow{
		{What: "a person's read of the workflow of a plan that names a child", Gate: "workflowstore.(*dependencyResultsReader).visible", Status: http.StatusOK, Send: func() *httptest.ResponseRecorder {
			return plan.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil)
		}},
	}
}
