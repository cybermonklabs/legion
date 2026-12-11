package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// actorAnswerWorld adds the objects read by the route probes to the feed rows' world.
// Writes go through the same HTTP handlers as requests outside the test.
type actorAnswerWorld struct {
	*actorSightWorld
	caller *brokerCaller
	// broker is the stub secrets broker the world's server asks about a broker token: a probe
	// stages a token of its own on it (Says), bound to caller's key.
	broker          *ciphertokentest.StubBroker
	values          map[string]string
	getVariants     map[string][]string
	expected        actorExpectations
	hiddenSuccessor *atomic.Bool
	// sockets and socketServer serve the world's handler on a listener of its own, where a probe
	// opens a document socket (openDocumentAs); the server closes with the world.
	sockets      *servedSockets
	socketServer *httptest.Server
}

func newActorAnswerWorld(t *testing.T) *actorAnswerWorld {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	caller := newBrokerCaller(t)
	for _, login := range []string{rlsOwner, rlsMember} {
		answer := signInApproveAnswer(caller.jkt)
		answer.Session, answer.Person = sightHidden, login
		broker.Says("sight-"+login, answer)
	}
	fake := twoSourceFake()
	options := architectureAppOptions(t, fake)
	hiddenSuccessor := &atomic.Bool{}
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+sightSeen+`","title":"The visible recipient","capabilities":["btw","steer"],"state":"live"},{"session_id":"`+sightHidden+`","title":"`+sightHiddenTitle+`","capabilities":["btw","steer"],"state":"live"}]`, func(answer http.ResponseWriter, request *http.Request) bool {
		if request.Method != http.MethodGet || request.URL.Path != "/v1/sessions/"+sightSeen+"/successors" {
			return false
		}
		successors := []string{}
		if hiddenSuccessor.Load() {
			successors = append(successors, sightHidden)
		}
		WriteJSON(answer, http.StatusOK, map[string]any{"session_id": sightSeen, "principal": rlsOwner, "successors": successors})
		return true
	})
	w := &actorAnswerWorld{
		actorSightWorld: newActorSightWorldWith(t, rlsServerConfig{broker: broker, app: options.app, githubAPIBase: options.githubAPIBase, envoyURL: listener.URL, embedder: &fakeEmbedder{vectors: map[string][]float32{"lantern": queryVector()}}, docTestHooks: true}),
		caller:          caller, broker: broker, values: map[string]string{"project": rlsOpen, "session": sightSeen, "person": rlsMember, "phase": "plan"},
		hiddenSuccessor: hiddenSuccessor,
		sockets:         &servedSockets{finished: make(map[string]chan struct{})},
	}
	w.socketServer = httptest.NewServer(w.sockets.serve(w.handler.ServeHTTP))
	testcleanup.Add(t, w.socketServer.Close)
	// The visible recipient's conversation is read through bob, who sees OPEN.
	w.exec(t, `insert into session_owners (session_id, login) values ($1, $2)`, sightSeen, rlsMember)
	issue := createdIssue(t, "T's covered issue", w.writeT(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The covered lantern issue", "spec": driveSpec, "force": true,
	}, http.StatusCreated))
	w.issue = issue.Key
	w.values["issue"], w.values["spec"] = issue.Key, issue.PrimaryArtifactID
	w.values["issueRef"] = url.QueryEscape("dispatch://" + issue.Key)
	w.values["specRef"] = url.QueryEscape("dispatch://" + issue.Key + "/spec")
	w.writeT(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", nil, http.StatusOK)
	child := createdIssue(t, "T's covered child", w.writeT(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The covered child", "parent": issue.Key, "force": true,
	}, http.StatusCreated))
	w.writeT(t, http.MethodPost, "/api/v1/issues/"+child.Key+"/claim", nil, http.StatusOK)
	w.values["child"] = child.Key
	owner := "/api/v1/issues/" + issue.Key
	notes := w.document(t, owner, "notes.md", "# Covered notes\n\nThe lantern is lit.\n")
	w.values["notes"], w.values["notesSlug"] = notes.Artifact.ID, notes.Artifact.Slug
	guide := w.document(t, "/api/v1/projects/"+rlsOpen, "guide.md", "# Covered guide\n\nRead dispatch://"+issue.Key+"/artifact/"+notes.Artifact.Slug+".\n")
	w.values["guide"], w.values["guideSlug"] = guide.Artifact.ID, guide.Artifact.Slug
	decisions := w.document(t, owner, "choices.md", ":::decision{#covered-choice shaped=\"dispatch://"+issue.Key+"/spec#b-r1\"}\nThe covered choice.\n:::\n")
	// The block-links read's from document (readRowDrives names it $linksRef): its block links
	// into the spec.
	w.values["linksRef"] = url.QueryEscape("dispatch://" + issue.Key + "/artifact/" + decisions.Artifact.Slug)
	w.document(t, owner, "verification.md", tourChecks)
	approval := w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/approval-requests", nil, http.StatusCreated)
	w.values["approvalAsk"] = decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, approval).Ask.ID
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+notes.Artifact.ID+"/versions", map[string]any{"summary": "The covered version"}, http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+guide.Artifact.ID+"/comments", map[string]any{"body": "A covered lantern remark on the guide."}, http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/artifacts/"+guide.Artifact.ID+"/asks", map[string]any{"question": "Is the covered guide clear?"}, http.StatusCreated)
	upload := actorRequest{file: "covered.txt"}.encoded(t, map[string]any{"name": "covered.txt", "actor": claimActorBody(sightHidden, sightHiddenTitle)})
	request := (&routeTour{}).request(t, apiRoute{Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/artifacts"}, tourRequest{
		Path: map[string]string{"session_id": sightSeen}, Query: url.Values{"session": {sightHidden}}, Body: upload,
		As: tourBearer(personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson)),
	}, "")
	file := decodeBody[uploadedArtifact](t, wantStatus(t, "T's conversation file", w.serve(t, request), http.StatusCreated))
	w.values["fileSlug"] = file.Artifact.Slug

	comment := w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered lantern remark cites dispatch://" + issue.Key + "."}, http.StatusCreated)
	w.values["comment"] = idOf(t, "covered comment", comment)
	w.writeT(t, http.MethodPatch, "/api/v1/comments/"+w.values["comment"], map[string]any{"body": "The covered lantern remark, corrected, cites dispatch://" + issue.Key + "."}, http.StatusOK)
	w.values["correctedComment"] = w.values["comment"]
	w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The covered reply.", "reply_to": w.values["comment"], "reply_to_block": "b1"}, http.StatusCreated)
	message := w.writeT(t, http.MethodPost, owner+"/messages", map[string]any{"body": "The covered lantern message.", "target": "session:" + sightSeen, "delivery": "btw"}, http.StatusCreated)
	w.values["message"] = idOf(t, "covered message", message)
	w.writeT(t, http.MethodPatch, "/api/v1/messages/"+w.values["message"], map[string]any{"body": "The covered lantern message, corrected."}, http.StatusOK)
	w.values["correctedMessage"] = w.values["message"]
	w.writeT(t, http.MethodPost, owner+"/messages", map[string]any{"body": "The covered message reply.", "in_reply_to": w.values["message"], "in_reply_to_block": "b1"}, http.StatusCreated)
	wantStatus(t, "the covered direct note through T", w.bearer(t, personalTokenOwnedBy(t, w.database, rlsOwner, model.ScopePerson), http.MethodPost, "/api/v1/agents/"+sightSeen+"/messages?session="+sightHidden, map[string]any{"body": "A covered direct note.", "delivery": "btw"}), http.StatusCreated)
	w.values["ask"] = idOf(t, "covered ask", w.writeT(t, http.MethodPost, owner+"/asks", map[string]any{"question": "Which way does the covered lantern go?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated))
	for _, login := range []string{rlsMember, rlsOwner} {
		ask := idOf(t, "covered ask of "+login, w.writeT(t, http.MethodPost, owner+"/asks", map[string]any{"question": "Shall the covered lantern go on, " + login + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}}, http.StatusCreated))
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+ask+"/asked-of", map[string]any{"asked_of": login}, http.StatusOK)
		w.personT(t, login, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Yes.", "expected_edited_at": nil}, http.StatusOK)
		reply := idOf(t, "covered ask reply", w.personT(t, login, http.MethodPost, owner+"/comments", map[string]any{"body": "A covered answer reply.", "ask_id": ask}, http.StatusCreated))
		w.personT(t, login, http.MethodDelete, "/api/v1/comments/"+reply, nil, http.StatusOK)
		root := createThreadComment(t, w.handler, issue.Key, map[string]any{"body": "A covered thread of " + login + "."}, login)
		threadReply := idOf(t, "T's reply to "+login, w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "T answers the covered thread.", "reply_to": root.ID}, http.StatusCreated))
		w.writeT(t, http.MethodDelete, "/api/v1/comments/"+threadReply, nil, http.StatusOK)
		openAsk := idOf(t, "covered open ask of "+login, w.writeT(t, http.MethodPost, owner+"/asks", map[string]any{"question": "What remains of the covered lantern, " + login + "?"}, http.StatusCreated))
		w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/asks/"+openAsk+"/asked-of", map[string]any{"asked_of": login}, http.StatusOK)
		w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "The hidden tester's last reply.", "ask_id": openAsk}, http.StatusCreated)
	}
	w.writeT(t, http.MethodPost, owner+"/comments", map[string]any{"body": "T's covered ask reply.", "ask_id": w.values["ask"]}, http.StatusCreated)
	w.values["broadcast"] = idOf(t, "covered broadcast", w.personT(t, rlsOwner, http.MethodPost, "/api/v1/broadcasts", map[string]any{"body": "Report the covered lantern state.", "delivery": "btw", "session_ids": []string{sightSeen}}, http.StatusCreated))
	w.values["priority"] = idOf(t, "covered priority", w.writeT(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": "covered-lantern", "title": "The covered lantern priority", "owner": rlsOwner}, http.StatusCreated))
	w.writeT(t, http.MethodPatch, owner, map[string]any{"advances": []string{w.values["priority"]}}, http.StatusOK)
	w.values["handoff"] = idOf(t, "covered handoff", w.writeT(t, http.MethodPost, owner+"/handoffs/plan", map[string]any{"body": `{"plan":"covered"}`}, http.StatusCreated))
	publishRoleHolders(t, w.handler, w.issue, []issueRoleHolder{{Role: "implementer", Session: sightHidden}})
	w.writeT(t, http.MethodPost, owner+"/results", resultBody("k1", "pass", headCommit, nil), http.StatusCreated)
	w.writeT(t, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{"name": "The covered group", "sessions": []string{sightSeen}}, http.StatusCreated)
	w.writeT(t, http.MethodPut, sourcePath(rlsOpen, "acme/infra"), map[string]any{"branch": "main"}, http.StatusOK)
	w.writeT(t, http.MethodPut, specSourcePath(rlsOpen, "acme/infra"), map[string]any{"branch": "main"}, http.StatusOK)
	w.writeT(t, http.MethodPut, "/api/v1/projects/"+rlsOpen+"/legion/daemon", map[string]any{"state_url": "http://daemon.example:13370"}, http.StatusOK)
	w.writeT(t, http.MethodPut, "/api/v1/settings/delivery", map[string]any{"deploy_repo": "acme/infra", "deploy_workflow_path": ".github/workflows/deploy.yml", "production_job_names": []string{"release"}, "pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "population_authors": []string{"octocat"}}, http.StatusOK)
	w.personT(t, rlsOwner, http.MethodPost, "/api/v1/deploys", map[string]any{"repo": "acme/infra", "program": "covered", "commit": shaInfra}, http.StatusCreated)
	w.values["answersSince"] = url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	w.values["timelineFrom"] = url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	w.values["timelineTo"] = url.QueryEscape(time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	w.awaitWork(t)
	awaitSettledDocuments(t, w.database)
	return w
}

func (w *actorAnswerWorld) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("seed actor answer state: %v", err)
	}
}

// allowHiddenSuccessor makes the world's listener name T as U's successor until
// restore runs. Replies use a personal credential naming T, not a credential proving
// a different registration principal. The control is local to this world's listener.
func (w *actorAnswerWorld) allowHiddenSuccessor(t *testing.T) func() {
	t.Helper()
	previous := w.hiddenSuccessor.Swap(true)
	restore := sync.OnceFunc(func() { w.hiddenSuccessor.Store(previous) })
	testcleanup.Add(t, restore)
	return restore
}

// readerToken uses the same project-list API as a person's token settings.
// A personal token proves no session; only alice's token receives HUSH.
func (w *actorAnswerWorld) readerToken(t *testing.T, login, name string, scopes []string) createAgentTokenResponse {
	t.Helper()
	projects := []string{}
	if login == rlsOwner {
		projects = append(projects, rlsHush)
	}
	token := decodeBody[createAgentTokenResponse](t, w.asOK(t, login, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": name, "scopes": scopes, "projects": projects,
	}, http.StatusCreated))
	if token.Token == "" || !slices.Equal(token.Projects, projects) {
		t.Fatalf("%s's token projects=%v, want %v and a real token", login, token.Projects, projects)
	}
	listed := decodeBody[[]model.Project](t, wantStatus(t, login+"'s token project sight", w.bearer(t, token.Token, http.MethodGet, "/api/v1/projects", nil), http.StatusOK))
	seesHush := slices.ContainsFunc(listed, func(project model.Project) bool { return project.Key == rlsHush })
	agents := decodeBody[[]agentResponse](t, wantStatus(t, login+"'s token session sight", w.bearer(t, token.Token, http.MethodGet, "/api/v1/agents", nil), http.StatusOK))
	seesT := slices.ContainsFunc(agents, func(agent agentResponse) bool { return agent.SessionID == sightHidden })
	if want := login == rlsOwner; seesHush != want || seesT != want {
		t.Fatalf("%s's actual personal-token viewer sees HUSH=%t T=%t, want both %t: the row proves nothing", login, seesHush, seesT, want)
	}
	return token
}

// expectActorAt registers one whole T actor or act at an exact response path. A callback
// takes value from the actual provisioning write, public read, or stored row for that
// object, never from the alice response under test. Register each array member once.
func (w *actorAnswerWorld) expectActorAt(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("the expected actor at %s is no object: %v", path, err)
	}
	_, actor := object["kind"]
	if (actor && (object["kind"] != "session" || object["id"] != sightHidden)) || (!actor && object["session"] != sightHidden) {
		t.Fatalf("the expectation at %s names no T actor or act: %s", path, raw)
	}
	// Encode the decoded object, as actorObjectsOfT does, so struct field order cannot
	// differ from the map's and every JSON field participates in the comparison.
	canonical, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	if w.expected == nil {
		w.expected = actorExpectations{}
	}
	w.expected[path] = append(w.expected[path], string(canonical))
}

func (w *actorAnswerWorld) writeT(t *testing.T, method, target string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = claimActorBody(sightHidden, sightHiddenTitle)
	return wantStatus(t, "T's "+method+" "+target, w.serve(t, w.caller.presenting(t, method, target, "sight-"+rlsOwner, body)), status)
}

func (w *actorAnswerWorld) personT(t *testing.T, login, method, target string, body any, status int) *httptest.ResponseRecorder {
	t.Helper()
	return wantStatus(t, login+" through T: "+method+" "+target, w.serve(t, w.caller.presenting(t, method, target, "sight-"+login, body)), status)
}

func (w *actorAnswerWorld) document(t *testing.T, owner, name, content string) uploadedArtifact {
	t.Helper()
	return decodeBody[uploadedArtifact](t, w.writeT(t, http.MethodPost, owner+"/artifacts", map[string]any{"name": name, "content": content, "precondition": uploadBaseNamed(t, w.handler, owner+"/artifacts", name)}, http.StatusCreated))
}

// openDocumentAs opens room's document socket as the dashboard's editor does, on the world's
// socket server, presenting token under DPoP with a fresh proof of the world's caller's key
// (presentingAt), as documentSocketTokenRig.openDocument opens one, and closes it when t ends.
func (w *actorAnswerWorld) openDocumentAs(t *testing.T, room, token string) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(w.socketServer.URL, "http") + "/ws/doc/" + room, sockets: w.sockets,
		headers: presentingAt(t, w.caller, room, token), artifactID: room, doc: crdt.New(),
	}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	return peer
}

// searchHitRoutes are the routes whose answer is a page of search hits. target reads each at
// searchMaxLimit, and the GET probe holds each answer to every hit it counts
// (requireWholeSearchPage).
var searchHitRoutes = map[string]bool{"/api/v1/search": true, "/api/v1/search/results": true, "/api/v2/search-results": true}

func (w *actorAnswerWorld) target(t *testing.T, route string, login string) string {
	t.Helper()
	drive, ok := readRowDrives["GET "+route]
	if !ok {
		drive, ok = getWriteDrives["GET "+route]
	}
	if !ok {
		t.Fatalf("GET %s has no request in readRowDrives or getWriteDrives", route)
	}
	target := drive.target
	target = strings.ReplaceAll(target, "repo=acme/widgets", "repo=acme/infra")
	if strings.Contains(route, "/search") {
		target = strings.ReplaceAll(target, "q=drive", "q=lantern")
	}
	if searchHitRoutes[route] {
		// The probe inspects every hit, whatever its rank or its place in the order, so it reads
		// them on one page of the largest limit; a world whose hits outgrow that page fails
		// requireWholeSearchPage.
		target += "&limit=" + strconv.Itoa(searchMaxLimit)
	}
	if strings.Contains(route, "/reference-targets") {
		target = strings.Split(target, "?")[0] + "?ref=" + url.QueryEscape("dispatch://"+w.issue+"/comment/"+w.values["comment"])
	}
	if strings.Contains(route, "/artifacts/{id}/references") {
		target = strings.ReplaceAll(target, "$spec", "$guide")
	}
	if strings.HasSuffix(route, "/nodes") {
		w.values["person"] = login
	}
	return os.Expand(target, func(name string) string {
		value, ok := w.values[name]
		if !ok {
			t.Fatalf("%s needs $%s, absent from the actor world", target, name)
		}
		return value
	})
}

// targets drives both the legacy list and its declared page envelope. The actor
// paths of one response shape cannot witness paths belonging to the other. A v2 read
// whose members are answered only on request is read with them (include, relation),
// and a list held to pages of 20 is read page by page.
func (w *actorAnswerWorld) targets(t *testing.T, route, login string) []string {
	t.Helper()
	page, err := url.Parse(w.target(t, route, login))
	if err != nil {
		t.Fatal(err)
	}
	query := page.Query()
	switch route {
	case "/api/v1/issues", "/api/v2/issues", "/api/v2/projects/{key}/issues":
		query.Set("moved", "true")
	case "/api/v2/issues/{key}":
		query.Set("include", "children,open_asks,design_gates,reach,legion")
	case "/api/v2/asks":
		// include=thread renders each listed row, so v2 takes at most 20 rows a page with it
		// (envelope_v2.go, 400 INVALID_LIMIT), and the asks of every state of the world's
		// project can run past one such page: the second switch reads the pages after this one,
		// in the order the asks were asked, which no reader's sight and no read moves.
		query.Set("state", "all")
		query.Set("sort", "created_at")
		query.Set("limit", "20")
	case "/api/v2/issues/{key}/decisions":
		// The spec's open asks are answered only with include=open_questions.
		query.Set("include", "open_questions")
	case "/api/v2/priorities":
		// Each fault's issues are answered only with include=fault_issues.
		query.Set("include", "fault_issues")
	case "/api/v2/issues/{key}/asks", "/api/v2/artifacts/{id}/asks":
		// include=thread renders each listed row, so v2 takes at most 20 rows a page with it
		// (envelope_v2.go, 400 INVALID_LIMIT); the world's asks fit in one such page.
		query.Set("include", "thread")
		query.Set("limit", "20")
	}
	page.RawQuery = query.Encode()
	targets := []string{page.String()}
	switch route {
	case "/api/v1/issues":
		query.Set("limit", "100")
	case "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/messages", "/api/v1/issues/{key}/asks":
		query.Set("order", "activity")
		query.Set("limit", "100")
	case "/api/v2/asks":
		// The pages after the first, up to the hundredth ask; a page past the last ask is empty.
		for _, offset := range []string{"20", "40", "60", "80"} {
			query.Set("offset", offset)
			page.RawQuery = query.Encode()
			targets = append(targets, page.String())
		}
		return append(targets, w.getVariants[route]...)
	case "/api/v2/issues/{key}/references":
		// The default relation, members, lists the documents alone; links lists every node
		// the issue's content links to, a post T deleted among them.
		query.Set("relation", "links")
	default:
		return append(targets, w.getVariants[route]...)
	}
	page.RawQuery = query.Encode()
	targets = append(targets, page.String())
	return append(targets, w.getVariants[route]...)
}
