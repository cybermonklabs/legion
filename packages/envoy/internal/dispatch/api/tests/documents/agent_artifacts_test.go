//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestAnAgentsConversationOwnsTheFilesUploadedToIt(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	image := apitest.PngBytes(strings.Repeat("pixels", 1024))
	base := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"

	response := apitest.MultipartRequest(t, handler, base, map[string]string{"name": "shot.png"}, "shot.png", "image/png", image, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	artifact := created.Artifact
	if artifact.SessionID == nil || *artifact.SessionID != apitest.AgentSession || artifact.IssueKey != nil ||
		artifact.Project != "" || artifact.RefKey != "agent/"+apitest.AgentSession+"/shot-png" || artifact.Kind != "image" {
		t.Fatalf("artifact = %+v, want an image owned by session %s alone at agent/%s/shot-png", artifact, apitest.AgentSession, apitest.AgentSession)
	}
	if !strings.Contains(response.Body.String(), `"session_id":"`+apitest.AgentSession+`"`) || !strings.Contains(response.Body.String(), `"issue_key":null`) {
		t.Fatalf("upload body %s, want session_id set and issue_key null", response.Body.String())
	}

	served := apitest.DispatchRequest(t, handler, http.MethodGet, base+"/shot-png/versions/1", nil, "alice")
	if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), image) {
		t.Fatalf("serve by slug: status=%d, %d body bytes, want 200 with the image", served.Code, served.Body.Len())
	}
	if got := served.Header().Get("Cache-Control"); got != "private, max-age=31536000, immutable" {
		t.Errorf("Cache-Control %q, want private, max-age=31536000, immutable", got)
	}
	if got := served.Header().Get("ETag"); got != files.SHA256(image) {
		t.Errorf("ETag %q, want the bytes' sha256", got)
	}
	byID := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/versions/1", nil, "alice")
	if byID.Code != http.StatusOK || !bytes.Equal(byID.Body.Bytes(), image) {
		t.Fatalf("serve by id: status=%d, %d body bytes", byID.Code, byID.Body.Len())
	}

	if again := apitest.MultipartRequest(t, handler, base, map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes("second"), "alice"); again.Code != http.StatusCreated {
		t.Fatalf("second version: status=%d body=%s", again.Code, again.Body.String())
	}
	if other := apitest.MultipartRequest(t, handler, base, map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("plain"), "alice"); other.Code != http.StatusCreated {
		t.Fatalf("second artifact: status=%d body=%s", other.Code, other.Body.String())
	}
	read := apitest.DecodeBody[model.Artifact](t, apitest.DispatchRequest(t, handler, http.MethodGet, base+"/shot-png", nil, "alice"))
	if read.ID != artifact.ID || len(read.Versions) != 2 {
		t.Fatalf("read by slug = %+v, want %s with two versions", read, artifact.ID)
	}
	if missing := apitest.DispatchRequest(t, handler, http.MethodGet, base+"/absent-png", nil, "alice"); missing.Code != http.StatusNotFound {
		t.Fatalf("an absent slug: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}

	issue := testserver.FileIssue(t, handler)
	if message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
		"body": "Here:\n\n![shot.png](dispatch://agent/" + apitest.AgentSession + "/artifact/shot-png@v1)",
	}, "alice"); message.Code != http.StatusCreated {
		t.Fatalf("post message: status=%d body=%s", message.Code, message.Body.String())
	}
	backlinks := apitest.GraphEdges(t, handler, url.Values{"to": {"dispatch://agent/" + apitest.AgentSession + "/artifact/shot-png"}})
	if backlinks.Node.ID != artifact.ID || backlinks.Node.Ref != "dispatch://agent/"+apitest.AgentSession+"/artifact/shot-png" {
		t.Fatalf("node = %+v, want artifact %s addressed under the session", backlinks.Node, artifact.ID)
	}
	if len(backlinks.Edges) != 1 || backlinks.Edges[0].Kind != "mentions" || backlinks.Edges[0].Node.Kind != "block" ||
		backlinks.Edges[0].Node.Parent == nil || backlinks.Edges[0].Node.Parent.Kind != "message" {
		t.Fatalf("edges = %+v, want the message's one mention, from its block", backlinks.Edges)
	}
}

func TestEveryArtifactSlugReadsBackAsItsArtifact(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"shot.png",
		"café.png",
		"ÉTÉ.PNG",
		"スクリーンショット.png",
		"Capture d'écran 2026-10-05 à 10.15.32.png",
		"--.png--",
		"日本",
	} {
		slug := model.ArtifactSlug(name)
		for _, reference := range []string{
			"![" + name + "](dispatch://CORE-1/artifact/" + slug + "@v1)",
			"![" + name + "](dispatch://agent/" + apitest.AgentSession + "/artifact/" + slug + "@v1)",
		} {
			refs := text.Extract(reference, text.Origins{})
			if len(refs) != 1 || refs[0].Kind != "artifact" || refs[0].ID != slug {
				t.Errorf("model.ArtifactSlug(%q) = %q, and %s reads as %#v; want that artifact", name, slug, reference, refs)
			}
		}
	}
}

func TestEachAgentsConversationKeepsItsFilesApartFromAnothers(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	const other = "01a1058e-f14f-7684-87eb-3dc885955552"
	upload := func(session, name string, content []byte) apitest.Uploaded {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": name}, name, "image/png", content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s to %s: status=%d body=%s", name, session, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.Uploaded](t, response)
	}

	mine := upload(apitest.AgentSession, "shot.png", []byte("mine"))
	theirs := upload(other, "shot.png", []byte("theirs"))
	upload(apitest.AgentSession, "only-mine.png", []byte("only mine"))
	if mine.Artifact.ID == theirs.Artifact.ID || mine.Version.Number != 1 || theirs.Version.Number != 1 {
		t.Fatalf("shot.png to two conversations = %+v and %+v, want two artifacts each at version 1", mine, theirs)
	}

	if read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+other+"/artifacts/only-mine-png", nil, "alice"); read.Code != http.StatusNotFound {
		t.Fatalf("another conversation's slug: status=%d body=%s, want 404", read.Code, read.Body.String())
	}
	served := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+other+"/artifacts/shot-png/versions/1", nil, "alice")
	if served.Code != http.StatusOK || served.Body.String() != "theirs" {
		t.Fatalf("the other conversation's shot-png: status=%d body=%q, want 200 with its own bytes", served.Code, served.Body.String())
	}
}

func TestConcurrentUploadsOfOneNameToAnAgentsConversationBecomeItsVersions(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	const uploads = 6
	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, uploads)
	for index := range uploads {
		go func() {
			<-start
			responses <- apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "image.png"}, "image.png", "image/png", []byte("paste "+strconv.Itoa(index)), "alice")
		}()
	}
	close(start)

	artifacts := map[string]bool{}
	numbers := []int{}
	for range uploads {
		response := apitest.AwaitResponse(t, responses)
		if response.Code != http.StatusCreated {
			t.Fatalf("concurrent upload: status=%d body=%s, want 201", response.Code, response.Body.String())
		}
		created := apitest.DecodeBody[apitest.Uploaded](t, response)
		artifacts[created.Artifact.ID] = true
		numbers = append(numbers, created.Version.Number)
	}
	slices.Sort(numbers)
	if len(artifacts) != 1 || !slices.Equal(numbers, []int{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("concurrent uploads made artifacts %v with versions %v, want one artifact with versions 1-6", artifacts, numbers)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAgentsArtifactLookupsReadTheSessionIndex(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	if response := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes("pixels"), "alice"); response.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	explain := func(query string, args ...any) json.RawMessage {
		t.Helper()
		var planJSON []byte
		if err := tx.QueryRow(ctx, "explain (format json) "+query, args...).Scan(&planJSON); err != nil {
			t.Fatalf("explain %s: %v", query, err)
		}
		var plans []struct {
			Plan json.RawMessage `json:"Plan"`
		}
		if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("explain output %s: %v, want one plan", planJSON, err)
		}
		return plans[0].Plan
	}

	for _, lookup := range []struct {
		statement, query, second string
		args                     []any
	}{
		{"agent_artifact_by_name_or_slug", core.AgentArtifactByNameOrSlugSQLForTest(""), "shot.png", []any{apitest.AgentSession, "shot.png"}},
		{"agent_artifact_by_name_or_slug_seen", core.AgentArtifactByNameOrSlugSQLForTest(" and " + core.ExceptFilesSQLForTest("artifacts.id", 3)), "shot.png", []any{apitest.AgentSession, "shot.png", []string{}}},
		{"agent_artifact_by_name_or_slug_unseen", core.AgentArtifactByNameOrSlugSQLForTest(" and " + core.SentUnseenSQLForTest("artifacts.id")), "shot.png", []any{apitest.AgentSession, "shot.png"}},
		{"agent_artifact_slug_taken", core.AgentArtifactSlugTakenSQLForTest, "shot-png", []any{apitest.AgentSession, "shot-png"}},
		{"agent_artifacts_of_outsiders", core.OutsidersFilesSQLForTest, "", []any{apitest.AgentSession}},
	} {
		if custom := explain(lookup.query, lookup.args...); !apitest.PlanReadsIndex(t, custom, "artifacts_session_id") {
			t.Errorf("%s's custom plan reads no artifacts_session_id:\n%s", lookup.statement, custom)
		}
		if _, err := tx.Exec(ctx, "prepare "+lookup.statement+" (text, text, uuid[]) as "+lookup.query); err != nil {
			t.Fatalf("prepare %s: %v", lookup.statement, err)
		}
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
			t.Fatalf("force generic plans: %v", err)
		}
		generic := explain("execute " + lookup.statement + "('" + apitest.AgentSession + "', '" + lookup.second + "', '{}')")
		if !apitest.PlanReadsIndex(t, generic, "artifacts_session_id") {
			t.Errorf("%s's generic plan reads no artifacts_session_id:\n%s", lookup.statement, generic)
		}
		if _, err := tx.Exec(ctx, "set local plan_cache_mode = auto"); err != nil {
			t.Fatalf("restore plan cache mode: %v", err)
		}
	}
}

func TestAnAgentsConversationRefusesADocumentAndAnInvalidSessionID(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	base := "/api/v1/agents/" + apitest.AgentSession + "/artifacts"
	before := apitest.DatabaseFingerprint(t, database)

	for name, response := range map[string]*httptest.ResponseRecorder{
		"inline JSON":   apitest.DispatchRequest(t, handler, http.MethodPost, base, map[string]string{"name": "notes.md", "content": "# Notes"}, "alice"),
		"markdown file": apitest.MultipartRequest(t, handler, base, map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("# Notes"), "alice"),
	} {
		refusal := apitest.DecodeBody[struct{ Code, Error string }](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != "ARTIFACT_INPUT" || refusal.Error != core.AgentOwnsFilesOnlyForTest {
			t.Errorf("%s: %d %s %q, want 400 ARTIFACT_INPUT %q", name, response.Code, refusal.Code, refusal.Error, core.AgentOwnsFilesOnlyForTest)
		}
	}
	for _, session := range []string{"a%2Fb", "a%3Fb", "a%23b", "a%20b", "a%09b"} {
		upload := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+session+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
		if upload.Code != http.StatusBadRequest || apitest.ResponseCode(t, upload) != "INVALID_SESSION_ID" {
			t.Errorf("upload to %s: status=%d body=%s, want 400 INVALID_SESSION_ID", session, upload.Code, upload.Body.String())
		}
		for _, path := range []string{"/shot-png", "/shot-png/versions/1"} {
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+session+"/artifacts"+path, nil, "alice")
			if read.Code != http.StatusBadRequest || apitest.ResponseCode(t, read) != "INVALID_SESSION_ID" {
				t.Errorf("GET %s%s: status=%d body=%s, want 400 INVALID_SESSION_ID", session, path, read.Code, read.Body.String())
			}
		}
	}
	apitest.AssertUnchanged(t, "a refused agent upload", before, apitest.DatabaseFingerprint(t, database))

	uploaded := apitest.MultipartRequest(t, handler, base, map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	id := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	for _, path := range []string{"/comments", "/asks"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+path, map[string]any{"body": "Nice", "question": "Nice?"}, "alice")
		if response.Code != http.StatusBadRequest || apitest.ResponseCode(t, response) != "ARTIFACT_AGENT_OWNED" {
			t.Errorf("POST %s on a session's file: status=%d body=%s, want 400 ARTIFACT_AGENT_OWNED", path, response.Code, response.Body.String())
		}
	}
}

func TestAnAgentsFileTakesAndListsNoCommentOrAsk(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", []byte("png"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	file := "/artifacts/" + apitest.DecodeBody[apitest.Uploaded](t, uploaded).Artifact.ID
	want := apitest.RefusalAnswer{Code: "ARTIFACT_AGENT_OWNED", Error: "artifact belongs to agent " + apitest.AgentSession +
		"'s conversation, which holds files and images only: it has no comments, asks, events or subscribers, " +
		"which belong to an issue's or a project's documents"}
	for _, login := range []string{"alice", "bob"} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for _, post := range []struct{ path, field string }{{"/comments", "body"}, {"/asks", "question"}} {
				for method, body := range map[string]any{http.MethodGet: nil, http.MethodPost: map[string]any{post.field: "Nice?"}} {
					response := apitest.DispatchRequest(t, handler, method, version+file+post.path, body, login)
					if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response) != want {
						t.Errorf("%s %s%s of alice's file as %s: status=%d body=%s, want 400 %+v",
							method, version, post.path, login, response.Code, response.Body.String(), want)
					}
				}
			}
		}
	}
}

// TestNoWriteLogsAnEventOnAConversationsFile: an event takes its project from its issue or its project's document, so one
// on a file of an agent's conversation would stand without a project and be shown to every full member. The walk sends
// each route of the table that writes to a document by its id a request that the route takes for a document, and fails for
// a route that names no such request.
func TestNoWriteLogsAnEventOnAConversationsFile(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	upload := func(content string) string {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes(content), "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.Uploaded](t, response).Artifact.ID
	}
	file := upload("the first version")
	if again := upload("the second version"); again != file {
		t.Fatalf("the second upload made the file %s, want a version of %s", again, file)
	}

	type refusedWrite struct {
		body any
		code string
	}
	edit := map[string]any{"ops": []map[string]any{{"op": "replace", "find": "a", "with": "b"}}}
	writes := map[string]refusedWrite{
		"PATCH /artifacts/{id}":                           {map[string]any{"name": "other.png"}, "ARTIFACT_KIND_MISMATCH"},
		"DELETE /artifacts/{id}":                          {nil, "ARTIFACT_NOT_UNTOUCHED"},
		"DELETE /artifacts/{id}/subscribers/{session_id}": {nil, "ARTIFACT_AGENT_OWNED"},
		"POST /artifacts/{id}/approval-requests":          {map[string]any{}, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/asks":                       {map[string]any{"question": "Nice?"}, "ARTIFACT_AGENT_OWNED"},
		"POST /artifacts/{id}/blocks/{block_id}/keep":     {map[string]any{"text_sha256": strings.Repeat("0", 64)}, "TARGET_NOT_FOUND"},
		"POST /artifacts/{id}/comments":                   {map[string]any{"body": "Nice."}, "ARTIFACT_AGENT_OWNED"},
		"POST /artifacts/{id}/edits":                      {edit, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/plan-reviews":               {map[string]any{"version": 1}, "NOT_PLAN_DOCUMENT"},
		"POST /artifacts/{id}/rebuild":                    {map[string]any{}, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/rebuilds":                   {map[string]any{}, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/restores":                   {map[string]any{}, "ARTIFACT_KIND_MISMATCH"},
		"POST /artifacts/{id}/reviews":                    {map[string]any{"state": "approved", "version": 1}, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/versions":                   {map[string]any{"summary": "Named"}, "NOT_DOCUMENT"},
		"POST /artifacts/{id}/versions/{number}/reviews":  {map[string]any{"state": "approved"}, "NOT_DOCUMENT"},
	}
	place := strings.NewReplacer("{id}", file, "{session_id}", apitest.AgentSession, "{block_id}", "b1", "{number}", "1")
	walked := 0
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Method == http.MethodGet || !strings.Contains(route.Pattern, "/artifacts/{id}") || strings.Contains(route.Pattern, "~test") {
			continue
		}
		walked++
		name := route.Method + " " + route.Pattern[strings.Index(route.Pattern, "/artifacts/{id}"):]
		write, known := writes[name]
		if !known {
			t.Errorf("%s %s writes to a document by its id, and the walk has no request for it", route.Method, route.Pattern)
			continue
		}
		response := apitest.DispatchRequest(t, handler, route.Method, place.Replace(route.Pattern), write.body, "alice")
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; code != write.code {
			t.Errorf("%s %s of a conversation's file: status=%d body=%s, want %s", route.Method, route.Pattern, response.Code, response.Body.String(), write.code)
		}
	}
	if walked < len(writes) {
		t.Errorf("the walk sent %d writes, want at least one for each of the %d it knows", walked, len(writes))
	}

	var logged []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(type order by id), '{}') from events where artifact_id = $1 or payload::text like '%' || $1::text || '%'`, file).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if len(logged) != 0 {
		t.Errorf("the file has the events %v, want none", logged)
	}
}

func TestAnUploadIsHeldToTheSessionTheCredentialProved(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-uploading-into-a-conversation"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	const anotherSession = "01a1058e-f14f-7684-87eb-3dc885955552"
	image := apitest.PngBytes("another session's conversation")

	intruding := rig.Serve(caller.PresentingUpload(t,
		"/api/v1/agents/"+anotherSession+"/artifacts", token, "shot.png", "image/png", image))
	if intruding.Code != http.StatusForbidden {
		t.Fatalf("an upload into another session: status=%d body=%s, want 403", intruding.Code, intruding.Body.String())
	}
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, intruding)
	if refusal.Code != apicode.SessionScope.V1Name() {
		t.Fatalf("refusal = %+v, want %s", refusal, apicode.SessionScope.V1Name())
	}
	if strings.Contains(refusal.Error, apitest.BrokerTestSession) || !strings.Contains(refusal.Error, anotherSession) || !strings.Contains(refusal.Error, "/api/v1/whoami") {
		t.Fatalf("refusal %q, want the addressed session %s and whoami, not the credential's session %s",
			refusal.Error, anotherSession, apitest.BrokerTestSession)
	}
	if strings.Contains(refusal.Error, token) {
		t.Fatalf("the refusal repeats the token: %q", refusal.Error)
	}
	who := apitest.DecodeBody[apitest.WhoamiAnswer](t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/whoami", token, nil)))
	if who.Session == nil || *who.Session != apitest.BrokerTestSession {
		t.Fatalf("whoami session = %q, want %s, the session the refusal sends the caller to read", core.DerefForTest(who.Session), apitest.BrokerTestSession)
	}
	read := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet,
		"/api/v1/agents/"+anotherSession+"/artifacts/shot-png", nil, "", ""), apitest.BrokerTestPerson))
	if read.Code != http.StatusNotFound {
		t.Fatalf("the other session's conversation: status=%d body=%s, want nothing stored in it", read.Code, read.Body.String())
	}

	own := rig.Serve(caller.PresentingUpload(t,
		"/api/v1/agents/"+apitest.BrokerTestSession+"/artifacts", token, "shot.png", "image/png", image))
	if own.Code != http.StatusCreated {
		t.Fatalf("an upload into its own conversation: status=%d body=%s, want 201", own.Code, own.Body.String())
	}
	stored := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, own).Artifact
	if stored.SessionID == nil || *stored.SessionID != apitest.BrokerTestSession || stored.RefKey != "agent/"+apitest.BrokerTestSession+"/shot-png" {
		t.Fatalf("artifact = %+v, want it owned by session %s", stored, apitest.BrokerTestSession)
	}
}

func TestAgentUploadRefusesAnotherBodySessionBeforeKeys(t *testing.T) {
	t.Parallel()
	memory := &apitest.AgentUploadRepeatFiles{Memory: filestest.NewMemory()}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Files: memory})
	caller := testserver.NewBrokerCaller(t)
	const sessionA, sessionB = apitest.AgentSession, "01a1058e-f14f-7684-87eb-3dc885955552"
	const token = "upload-body-session-a"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = sessionA
	rig.Broker.Says(token, answer)
	target := "/api/v1/agents/" + sessionA + "/artifacts"
	content := apitest.PngBytes(strings.Repeat("x", int(core.MaxJSONRequestBytesForTest)))
	multipartBody := func(name, session string) ([]byte, string) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if err := writer.WriteField("name", name); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
		if err := writer.WriteField("actor", `{"kind":"session","id":"`+session+`"}`); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return body.Bytes(), writer.FormDataContentType()
	}
	send := func(body []byte, contentType, key string, browser bool) *httptest.ResponseRecorder {
		t.Helper()
		var request *http.Request
		if browser {
			request = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, target, nil, "", ""), apitest.BrokerTestPerson)
		} else {
			request = caller.Presenting(t, http.MethodPost, target, token, nil)
		}
		request.Body = io.NopCloser(bytes.NewReader(body))
		request.ContentLength = int64(len(body))
		request.Header.Set("Content-Type", contentType)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(request)
	}
	refused := func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		var refusal apitest.RefusalAnswer
		err := json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusForbidden || err != nil || refusal.Code != "ACTOR_SESSION_MISMATCH" {
			t.Errorf("body naming another session: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH",
				response.Code, response.Body.String())
		}
		if echo, replay := response.Header().Get(contracts.IdempotencyKeyHeader), response.Header().Get(contracts.IdempotencyReplayedHeader); echo != "" || replay != "" {
			t.Errorf("body naming another session: key=%q replay=%q, want neither header", echo, replay)
		}
	}
	storedKey := func(t *testing.T, key string, success *httptest.ResponseRecorder) string {
		t.Helper()
		var row, digest string
		var status int
		var response []byte
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select to_jsonb(k)::text, request_digest, status, response from request_keys k
			where login = $1 and idempotency_key = $2
		`, apitest.BrokerTestPerson, key).Scan(&row, &digest, &status, &response); err != nil {
			t.Fatalf("read the successful upload's key %s: %v", key, err)
		}
		if digest == "" || status != http.StatusCreated || !bytes.Equal(response, success.Body.Bytes()) {
			t.Errorf("key %s: digest=%q status=%d response=%s, want a digest and the saved 201 body %s",
				key, digest, status, response, success.Body.String())
		}
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 1 {
			t.Errorf("key %s has %d rows, want one for the shared owner", key, rows)
		}
		return row
	}
	requireClientDigest := func(t *testing.T, key string, body []byte, contentType string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		request.SetPathValue("session_id", sessionA)
		want := testserver.RequestDigestOf(t, request, "/api/v1/agents/{session_id}/artifacts")
		var digest string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select request_digest from request_keys where login = $1 and idempotency_key = $2
		`, apitest.BrokerTestPerson, key).Scan(&digest); err != nil {
			t.Fatalf("read the upload's original digest: %v", err)
		}
		if digest != want {
			t.Errorf("key %s digested %q, want the original client bytes' digest %q", key, digest, want)
		}
	}
	storedFile := func(t *testing.T, response *httptest.ResponseRecorder, actorKind, actorID string) {
		t.Helper()
		made := apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
			Version  model.Version  `json:"version"`
		}](t, response)
		if made.Artifact.ID == "" || core.DerefForTest(made.Artifact.SessionID) != sessionA || made.Artifact.IssueKey != nil ||
			made.Artifact.CreatedBy.Kind != actorKind || made.Artifact.CreatedBy.ID != actorID || made.Version.Number != 1 {
			t.Fatalf("stored upload = %+v, want version 1 in %s by %s %s", made, sessionA, actorKind, actorID)
		}
		served := rig.AsPerson(t, http.MethodGet, "/api/v1/artifacts/"+made.Artifact.ID+"/versions/1", nil)
		if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), content) {
			t.Fatalf("read the uploaded file: status=%d bytes=%d, want all %d uploaded bytes",
				served.Code, served.Body.Len(), len(content))
		}
		if versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions where artifact_id = $1`, made.Artifact.ID); versions != 1 {
			t.Errorf("artifact %s has %d versions, want one", made.Artifact.ID, versions)
		}
	}

	t.Run("fresh-multipart-key", func(t *testing.T) {
		body, contentType := multipartBody("fresh.png", sessionB)
		const key = "upload-body-fresh"
		refused(t, send(body, contentType, key, false))
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
			t.Errorf("the refused upload stored %d request-key rows, want none", rows)
		}
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA); rows != 0 || memory.Len() != 0 {
			t.Errorf("the refused upload left %d artifacts and %d stored files, want none", rows, memory.Len())
		}
	})

	t.Run("held-multipart-success", func(t *testing.T) {
		body, contentType := multipartBody("held.png", sessionB)
		const key = "upload-body-held"
		success := send(body, contentType, key, true)
		if success.Code != http.StatusCreated || apitest.Replayed(success) || success.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Fatalf("the same owner's browser: status=%d headers=%v body=%s, want a new keyed 201",
				success.Code, success.Header(), success.Body.String())
		}
		storedFile(t, success, "user", apitest.BrokerTestPerson)
		before := storedKey(t, key, success)
		requireClientDigest(t, key, body, contentType)
		beforeArtifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA)
		beforeVersions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
		beforeKeys, beforeFiles, beforePuts := apitest.CountRequestKeys(t, rig.Database), memory.Len(), memory.Puts.Load()
		for _, test := range []struct {
			name string
			body []byte
		}{
			{name: "matching-body", body: body},
			{name: "different-body", body: bytes.ReplaceAll(body, []byte("held.png"), []byte("different.png"))},
		} {
			t.Run(test.name, func(t *testing.T) {
				wrong := send(test.body, contentType, key, false)
				refused(t, wrong)
				if wrong.Body.String() == success.Body.String() {
					t.Error("the other body session received the browser's saved success")
				}
				if after := storedKey(t, key, success); after != before {
					t.Errorf("the refused attempt changed the stored key:\nbefore %s\nafter %s", before, after)
				}
				artifacts := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1`, sessionA)
				versions := apitest.CountRows(t, rig.Database, `select count(*) from artifact_versions`)
				if artifacts != beforeArtifacts || versions != beforeVersions || apitest.CountRequestKeys(t, rig.Database) != beforeKeys ||
					memory.Len() != beforeFiles || memory.Puts.Load() != beforePuts {
					t.Errorf("wrong-actor upload wrote: artifacts=%d/%d versions=%d/%d keys=%d/%d files=%d/%d puts=%d/%d, want no writes",
						artifacts, beforeArtifacts, versions, beforeVersions, apitest.CountRequestKeys(t, rig.Database), beforeKeys,
						memory.Len(), beforeFiles, memory.Puts.Load(), beforePuts)
				}
			})
		}
		again := send(body, contentType, key, true)
		if again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Body.String() != success.Body.String() {
			t.Errorf("the browser's replay: status=%d headers=%v body=%s, want its unchanged saved 201",
				again.Code, again.Header(), again.Body.String())
		}
		storedFile(t, success, "user", apitest.BrokerTestPerson)
	})

	t.Run("own-multipart-success-and-replay", func(t *testing.T) {
		body, contentType := multipartBody("own.png", sessionA)
		const key = "upload-body-own"
		success := send(body, contentType, key, false)
		if success.Code != http.StatusCreated || apitest.Replayed(success) || success.Header().Get(contracts.IdempotencyKeyHeader) != key {
			t.Fatalf("the proved body session: status=%d headers=%v body=%s, want a new keyed 201",
				success.Code, success.Header(), success.Body.String())
		}
		before := storedKey(t, key, success)
		requireClientDigest(t, key, body, contentType)
		again := send(body, contentType, key, false)
		if again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Body.String() != success.Body.String() {
			t.Errorf("the proved session's replay: status=%d headers=%v body=%s, want its saved 201",
				again.Code, again.Header(), again.Body.String())
		}
		if after := storedKey(t, key, success); after != before {
			t.Errorf("the own-session replay changed the stored key:\nbefore %s\nafter %s", before, after)
		}
		storedFile(t, success, "session", sessionA)
	})

	t.Run("json-actor-after-inspection-bound", func(t *testing.T) {
		body := []byte(`{"name":"large.md","content":"` + strings.Repeat("x", int(core.MaxJSONRequestBytesForTest)) +
			`","actor":{"kind":"session","id":"` + sessionB + `"}}`)
		const key = "upload-body-json"
		refused(t, send(body, "application/json", key, false))
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
			t.Errorf("the refused JSON upload stored %d request-key rows, want none", rows)
		}
		for name, response := range map[string]*httptest.ResponseRecorder{
			"browser":     send(body, "application/json", "", true),
			"own session": send(bytes.Replace(body, []byte(sessionB), []byte(sessionA), 1), "application/json", "", false),
		} {
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "ARTIFACT_INPUT" || refusal.Error != core.AgentOwnsFilesOnlyForTest {
				t.Errorf("%s's JSON document: status=%d body=%s, want the agent's 400 ARTIFACT_INPUT",
					name, response.Code, response.Body.String())
			}
		}
		if rows := apitest.CountRows(t, rig.Database, `select count(*) from artifacts where session_id = $1 and name = 'large.md'`, sessionA); rows != 0 {
			t.Errorf("the JSON document left %d agent artifacts, want none", rows)
		}
	})
}
