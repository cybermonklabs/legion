//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func compactJSON(t *testing.T, body []byte) string {
	t.Helper()
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, body); err != nil {
		t.Fatalf("the body is no JSON: %v: %s", err, body)
	}
	return compacted.String()
}

var statementTime = regexp.MustCompile(`"as_of":"[^"]*"`)

func withoutStatementTime(body string) string {
	return statementTime.ReplaceAllString(body, `"as_of":""`)
}

// If this test fails because it is brittle, delete it.
func TestAReadOfSeveralRecordsAnswersEachRecordAsItsSingleRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "First paragraph.\n\nSecond paragraph.\n")
	other := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	ids := testserver.BlockIDsByText(t, handler, issue.PrimaryArtifactID)
	if ids["First paragraph."] == "" {
		t.Fatalf("the spec's blocks are %v, want its first paragraph", ids)
	}
	block := "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ids["First paragraph."])
	comment := apitest.CreateReferenceAPIComment(t, handler, other.Key, "A comment the document links.")
	ask := apitest.CreateIssueAsk(t, handler, other.Key, "An ask the document links?")
	message := apitest.CreateIssueMessage(t, handler, other.Key, map[string]any{"body": "A message the document links."}, "alice")
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	const deletedCommentText = "A comment whose words its author withdrew."
	const deletedMessageText = "A message whose words its author withdrew."
	deletedComment := apitest.CreateReferenceAPIComment(t, handler, other.Key, deletedCommentText)
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+deletedComment.ID, nil, "alice")
	deletedMessage := apitest.CreateIssueMessage(t, handler, other.Key, map[string]any{"body": deletedMessageText}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+deletedMessage.ID, nil, "alice")
	deletedDocument := testserver.CreateProjectDocument(t, handler, "CORE", "Old notes", "# Old notes\n")
	apitest.MarkDeleted(t, database, deletedDocument.ID, 1)
	if response := testserver.ListRead(t, handler, "/api/v1/projects/CORE/artifacts/"+deletedDocument.Slug+"/summary", apitest.ListReadOptions{Trees: true}); response.Code != http.StatusGone {
		t.Fatalf("the summary of the project document marked deleted answered status=%d body=%s, want 410 ARTIFACT_DELETED", response.Code, response.Body.String())
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'acme/core', 'main', 1, '{"kind":"user","id":"alice"}')
	`); err != nil {
		t.Fatalf("add the architecture source: %v", err)
	}
	uploaded := apitest.MultipartRequest(t, handler, "/api/v1/agents/"+apitest.AgentSession+"/artifacts", map[string]string{"name": "report.txt"},
		"report.txt", "text/plain", []byte("A report of the agent.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the agent's file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	agentFile := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.Slug
	namesRead := func(address string) string {
		return "/api/v1/reference-targets?" + url.Values{"ref": {address}}.Encode()
	}

	v1Reads := []string{
		"/api/v1/agents/" + apitest.AgentSession + "/artifacts/" + agentFile,
		"/api/v1/projects/CORE/architecture",
		"/api/v1/asks/" + ask,
		"/api/v1/comments/" + comment.ID,
		"/api/v1/issues/" + other.Key + "/messages/" + message.ID,
		"/api/v1/issues/" + issue.Key + "/summary",
		"/api/v1/projects/CORE/artifacts/" + document.Slug + "/summary",
		"/api/v1/references?" + url.Values{"to": {block}}.Encode(),
		"/api/v1/references/questions?" + url.Values{"id": {ask}, "kind": {"ask"}}.Encode(),
		namesRead("dispatch://CORE/artifact/" + document.Slug),
		"/api/v1/comments/" + deletedComment.ID,
		"/api/v1/issues/" + other.Key + "/messages/" + deletedMessage.ID,
		namesRead("dispatch://" + other.Key + "/comment/" + deletedComment.ID),
		"/api/v1/projects/CORE/artifacts/" + deletedDocument.Slug + "/summary",
		namesRead("dispatch://CORE/artifact/" + deletedDocument.Slug),
		"/api/v1/asks/" + uuid.NewString(),
		"/api/v1/issues/CORE-999999/summary",
		"/api/v1/comments/" + comment.ID,
	}
	v2Reads := []struct {
		read   string
		status int
	}{
		{"/api/v2/agents/" + apitest.AgentSession + "/artifacts?slug=" + agentFile, http.StatusOK},
		{"/api/v2/asks/" + ask, http.StatusOK},
		{"/api/v2/comments/" + comment.ID, http.StatusOK},
		{"/api/v2/messages/" + message.ID, http.StatusOK},
		{"/api/v2/issues/" + issue.Key, http.StatusOK},
		{"/api/v2/projects/CORE/architecture", http.StatusOK},
		{"/api/v2/projects/CORE/artifacts?issue=none&slug=" + document.Slug, http.StatusOK},
		{"/api/v2/reference-targets?" + url.Values{"ref": {"dispatch://CORE/artifact/" + document.Slug}}.Encode(), http.StatusOK},
		{"/api/v2/references?" + url.Values{"to": {block}}.Encode(), http.StatusOK},
		{"/api/v2/asks?" + url.Values{"source": {"ask:" + ask}}.Encode(), http.StatusOK},
		{"/api/v2/asks/" + ask + "?include=thread", http.StatusOK},
		{"/api/v2/comments/" + deletedComment.ID, http.StatusOK},
		{"/api/v2/asks/" + uuid.NewString(), http.StatusNotFound},
		{"/api/v2/issues/CORE-999999", http.StatusNotFound},
		{"/api/v2/comments/" + comment.ID + "?undeclared=1", http.StatusBadRequest},
	}
	bothReads := slices.Clone(v1Reads)
	for _, v2 := range v2Reads {
		if single := testserver.ListRead(t, handler, v2.read, apitest.ListReadOptions{Trees: true}); single.Code != v2.status {
			t.Fatalf("%s alone answered status=%d body=%s, want %d", v2.read, single.Code, single.Body.String(), v2.status)
		}
		bothReads = append(bothReads, v2.read)
	}
	for version, reads := range map[string][]string{"v1": v1Reads, "v2": bothReads} {
		response := testserver.ListRead(t, handler, apitest.ReferenceReadsOf(version, reads...), apitest.ListReadOptions{Trees: true})
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the read of several records answered status=%d body=%s", version, response.Code, response.Body.String())
		}
		for _, withdrawn := range []string{deletedCommentText, deletedMessageText} {
			if strings.Contains(response.Body.String(), withdrawn) {
				t.Errorf("%s: the answer holds %q, the text of a deleted post", version, withdrawn)
			}
		}
		answer := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response)
		if answer.Total != len(reads) || len(answer.Items) != len(reads) {
			t.Fatalf("%s: the answer holds %d of %d members, want one per read: %s", version, len(answer.Items), answer.Total, response.Body.String())
		}
		for index, read := range reads {
			member := answer.Items[index]
			single := testserver.ListRead(t, handler, read, apitest.ListReadOptions{Trees: true})
			if member.Read != read {
				t.Errorf("%s: member %d names %q, want the read as it was written, %q", version, index, member.Read, read)
			}
			if member.Status != single.Code {
				t.Errorf("%s: %s answered status %d in the read of several, and %d alone", version, read, member.Status, single.Code)
			}
			if got, want := withoutStatementTime(compactJSON(t, member.Body)), withoutStatementTime(compactJSON(t, single.Body.Bytes())); got != want {
				t.Errorf("%s: %s answered\n%s\nin the read of several, and alone\n%s", version, read, got, want)
			}
			if got, want := member.RetryAfter, single.Header().Get("Retry-After"); got != want {
				t.Errorf("%s: %s carried Retry-After %q in the read of several, and %q alone", version, read, got, want)
			}
		}
	}
}

func servedV1Reads() []string {
	ended := map[string]bool{}
	for _, composed := range app.Build(app.Modules(), core.Deps{}).Routes {
		ended[composed.Key()] = composed.Route.Route.HasEnded()
	}
	return slices.DeleteFunc(slices.Clone(graph.ReferenceReadRoutes), func(name string) bool { return ended[name] })
}

func TestAReadOfSeveralRecordsRefusesWhatIsNoSingleRead(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	summary := "/api/v1/issues/" + issue.Key + "/summary"
	refused := []string{
		"/api/v1/issues/" + issue.Key,
		"/api/v2/issues/" + issue.Key + "/summary",
		"/api/v1/issues/../issues/" + issue.Key + "/summary",
		"https://dispatch.internal.example" + summary,
		apitest.ReferenceReadsOf("v1", summary),
		apitest.ReferenceReadsOf("v2", summary),
	}
	refusedByV2 := append(slices.Clone(refused),
		"/api/v2/issues",
		"/api/v2/issues/../issues/"+issue.Key,
		"https://dispatch.internal.example/api/v2/issues/"+issue.Key,
		"/api/v2/asks",
		"/api/v2/asks?state=open",
		"/api/v2/asks?source=",
		"/api/v2/agents/"+apitest.AgentSession+"/artifacts",
		"/api/v2/agents/"+apitest.AgentSession+"/artifacts?slug=",
		"/api/v2/projects/CORE/artifacts",
		"/api/v2/projects/CORE/artifacts?slug=design-notes",
		"/api/v2/projects/CORE/artifacts?issue=none",
		"/api/v2/projects/CORE/artifacts?issue=none&slug=",
		"/api/v2/projects/CORE/artifacts?issue="+issue.Key+"&slug=spec",
		"/api/v2/projects/CORE/artifacts?issue=none&issue="+issue.Key+"&slug=spec",
	)
	for _, mount := range []struct {
		version string
		taken   string
		refused []string
		named   []string
	}{
		{"v1", summary, append(slices.Clone(refused), "/api/v2/issues/"+issue.Key), servedV1Reads()},
		{"v2", "/api/v2/issues/" + issue.Key, refusedByV2, slices.Concat(servedV1Reads(), graph.ReferenceReadNames())},
	} {
		response := testserver.ListRead(t, handler, apitest.ReferenceReadsOf(mount.version, append([]string{mount.taken}, mount.refused...)...), apitest.ListReadOptions{})
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the read answered status=%d body=%s", mount.version, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response)
		if len(answer.Items) != len(mount.refused)+1 {
			t.Fatalf("%s: the answer holds %d members, want %d: %s", mount.version, len(answer.Items), len(mount.refused)+1, response.Body.String())
		}
		if answer.Items[0].Status != http.StatusOK {
			t.Errorf("%s: %s beside the refused reads answered %d %s, want 200", mount.version, mount.taken, answer.Items[0].Status, answer.Items[0].Body)
		}
		for index, read := range mount.refused {
			member := answer.Items[index+1]
			var body struct {
				Code   string `json:"code"`
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := json.Unmarshal(member.Body, &body); err != nil {
				t.Fatalf("%s: %q answered no error body: %s", mount.version, read, member.Body)
			}
			if member.Status != http.StatusBadRequest || body.Code != "INVALID_QUERY" {
				t.Errorf("%s: %q answered %d %s, want 400 INVALID_QUERY", mount.version, read, member.Status, member.Body)
			}
			said := body.Error
			if mount.version == "v2" {
				said = body.Detail
			}
			for _, name := range mount.named {
				if !strings.Contains(said, name) {
					t.Errorf("%s: the refusal of %q does not name %s: %s", mount.version, read, name, member.Body)
				}
			}
			if mount.version == "v1" && !strings.HasSuffix(said, ", by its path under /api/v1 and its query") {
				t.Errorf("v1: the refusal of %q reads %q, want the reads under /api/v1 alone", read, said)
			}
		}
	}

	if none := testserver.ListRead(t, handler, "/api/v1/reference-reads", apitest.ListReadOptions{}); none.Code != http.StatusBadRequest ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, none).Code != "INVALID_QUERY" {
		t.Errorf("a read of no record answered status=%d body=%s, want 400 INVALID_QUERY", none.Code, none.Body.String())
	}
	past := make([]string, graphkit.ReferenceTargetsMaxForTest+1)
	for index := range past {
		past[index] = summary
	}
	if over := testserver.ListRead(t, handler, apitest.ReferenceReadsOf("v1", past...), apitest.ListReadOptions{}); over.Code != http.StatusBadRequest ||
		apitest.DecodeBody[apitest.RefusalAnswer](t, over).Code != "CAP_EXCEEDED" {
		t.Errorf("%d reads answered status=%d body=%s, want 400 CAP_EXCEEDED", len(past), over.Code, over.Body.String())
	}
}

// TestAReadOfSeveralRecordsThatNamesAnEndedReadEndsWhole sends a program's request and a test's. An open
// page of an older build looks for a 410 of the whole answer and offers a reload, and would take a
// refused member for a record that is gone.
func TestAReadOfSeveralRecordsThatNamesAnEndedReadEndsWhole(t *testing.T) {
	t.Parallel()
	const ended = "GET /api/v1/issues/{key}/summary"
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	comment := "/api/v1/comments/" + apitest.CreateReferenceAPIComment(t, handler, issue.Key, "A comment beside the issue.").ID
	summary := "/api/v1/issues/" + issue.Key + "/summary"
	send := func(target string, byAProgram bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if byAProgram {
			request = request.WithContext(context.WithValue(request.Context(), http.ServerContextKey, &http.Server{}))
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	for version, code := range map[string]string{"v1": "API_V1_ENDED", "v2": "API_ROUTE_ENDED"} {
		for _, reads := range [][]string{{summary}, {comment, summary}, {summary + "?marker=of-the-query", comment}} {
			for _, page := range []string{"", "&limit=1"} {
				target := apitest.ReferenceReadsOf(version, reads...) + page
				if answer := send(target, true); answer.Code != http.StatusGone || apitest.RefusalCode(answer.Body.Bytes()) != code ||
					!strings.Contains(answer.Body.String(), ended) || answer.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("GET %s answered a program %d %s with the header Cache-Control %q, want 410 %s that names %s, and no-store", target, answer.Code, answer.Body, answer.Header().Get("Cache-Control"), code, ended)
				}
				if answer := send(target, false); answer.Code != http.StatusOK {
					t.Errorf("GET %s answered a test %d %s, want 200", target, answer.Code, answer.Body)
				}
			}
		}
		const unknown = "/api/v1/no-such-route"
		answer := send(apitest.ReferenceReadsOf(version, comment, unknown), true)
		page := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, answer)
		if answer.Code != http.StatusOK || len(page.Items) != 2 || page.Items[0].Status != http.StatusOK || page.Items[1].Status != http.StatusBadRequest {
			t.Fatalf("%s: a program's read of a comment beside %s answered %d %s, want the comment and a 400", version, unknown, answer.Code, answer.Body)
		}
		if refusal := string(page.Items[1].Body); strings.Contains(refusal, ended) || !strings.Contains(refusal, "GET /api/v1/comments/{id}") {
			t.Errorf("%s: the refusal of %s names the reads %s, want each read that is served and not %s", version, unknown, refusal, ended)
		}
	}
}

func TestAReadOfSeveralRecordsNamesTheRoutesOfItsReadsOnItsLine(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Logger: logger})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CORE")
	first := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "The first comment of the request.")
	second := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "The second comment of the request.")
	reads := []string{
		"/api/v1/comments/" + first.ID,
		"/api/v2/comments/" + first.ID,
		"/api/v1/no-such-route/" + issue.Key + "?marker=of-the-query",
		"/api/v1/comments/" + second.ID,
	}
	lineOf := func(target, route string) (string, *httptest.ResponseRecorder) {
		before := len(apitest.AccessLines(t, logged))
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{})
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s answered status=%d body=%s", target, response.Code, response.Body.String())
		}
		return apitest.RequestLineSince(t, logged, before, http.MethodGet, route), response
	}
	for _, outer := range []struct {
		version  string
		page     string
		statuses []int
		routes   string
	}{
		{"v1", "", []int{http.StatusOK, http.StatusBadRequest, http.StatusBadRequest, http.StatusOK},
			"/api/v1/comments/{id}=2,unmatched=2"},
		{"v2", "", []int{http.StatusOK, http.StatusOK, http.StatusBadRequest, http.StatusOK},
			"/api/v1/comments/{id}=2,/api/v2/comments/{id}=1,unmatched=1"},
		{"v2", "&limit=2&offset=2", []int{http.StatusBadRequest, http.StatusOK},
			"/api/v1/comments/{id}=1,unmatched=1"},
	} {
		line, response := lineOf(apitest.ReferenceReadsOf(outer.version, reads...)+outer.page, "/api/"+outer.version+"/reference-reads")
		var statuses []int
		for _, member := range apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response).Items {
			statuses = append(statuses, member.Status)
		}
		if !slices.Equal(statuses, outer.statuses) {
			t.Errorf("%s%s: the reads answered %v, want %v: %s", outer.version, outer.page, statuses, outer.statuses, response.Body.String())
		}
		if named := apitest.MembersNamed(line, "member_routes"); !slices.Equal(named, []string{outer.routes}) {
			t.Errorf("%s%s: the line names member_routes %q, want %q once: %s", outer.version, outer.page, named, outer.routes, line)
		}
		for _, sent := range []string{first.ID, second.ID, issue.Key, "no-such-route", "marker", "of-the-query"} {
			if strings.Contains(line, sent) {
				t.Errorf("%s%s: the line holds %q, text of the request: %s", outer.version, outer.page, sent, line)
			}
		}
	}
	if line, _ := lineOf(reads[0], "/api/v1/comments/{id}"); len(apitest.MembersNamed(line, "member_routes")) != 0 {
		t.Errorf("the line of a read sent alone names member_routes: %s", line)
	}
}

func TestAMemberCarriesTheRetryAfterItsSingleReadWrote(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Not-Carried", "kept back")
		if r.PathValue("id") == "busy" {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"DATABASE_BUSY","error":"the database is busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"comment":{"id":"fine"}}`))
	})
	s := &api.ServerForTest{Server: &core.Server{}}
	(*api.ServerReferenceReadsForTest(s)) = mux
	request := httptest.NewRequest(http.MethodGet, "/api/v2/reference-reads", nil)

	busy := api.ServerReferenceReadForTest(s, context.Background(), httptest.NewRecorder(), request, "/api/v1/comments/busy")
	if busy.Status != http.StatusServiceUnavailable || busy.RetryAfter != "7" {
		t.Fatalf("a busy member answered status=%d retry_after=%q, want 503 and 7", busy.Status, busy.RetryAfter)
	}
	written, err := json.Marshal(busy)
	if err != nil {
		t.Fatalf("write the busy member: %v", err)
	}
	if !strings.Contains(string(written), `"retry_after":"7"`) || strings.Contains(string(written), "kept back") {
		t.Errorf("the busy member is written %s, want its retry_after and no other header", written)
	}

	fine := api.ServerReferenceReadForTest(s, context.Background(), httptest.NewRecorder(), request, "/api/v1/comments/fine")
	written, err = json.Marshal(fine)
	if err != nil {
		t.Fatalf("write the answered member: %v", err)
	}
	if fine.Status != http.StatusOK || strings.Contains(string(written), "retry_after") {
		t.Errorf("an answered member is written %s with status %d, want 200 and no retry_after", written, fine.Status)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAReadOfSeveralRecordsItsClientClosedWritesNoErrorLine(t *testing.T) {
	logged := apitest.CaptureDebugLog(t)
	ctx, closeRequest := context.WithCancel(context.Background())
	defer closeRequest()
	s := &api.ServerForTest{Server: &core.Server{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		closeRequest()
		api.ServerWriteHandlerErrorForTest(s, w, r, fmt.Errorf("read comment %s: %w", r.PathValue("id"), r.Context().Err()))
	})
	(*api.ServerReferenceReadsForTest(s)) = mux
	row := testserver.MadeUpRow()
	row.Query, row.List = graph.ReferenceReadsQueryForTest{}, core.ListBoundsForTest{Default: graphkit.ReferenceTargetsMaxForTest, Max: graphkit.ReferenceTargetsMaxForTest}
	route := testserver.MadeUpV2Route(row)
	handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
		decoded, err := api.DecodeV2RequestForTest(r, route)
		if err != nil {
			t.Errorf("decode the read of several records: %v", err)
			return
		}
		api.ServerListReferenceReadsForTest(s, w, decoded)
	}, nil)
	caller := context.WithValue(ctx, core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: core.ScopelessCredentialForTest}}))
	request := httptest.NewRequest(http.MethodGet, apitest.ReferenceReadsOf("v2", "/api/v1/comments/first", "/api/v1/comments/second"), nil).WithContext(caller)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if lines := apitest.AccessLines(t, logged); len(lines) != 1 || accesslogtest.Field(lines[0], "status") != strconv.Itoa(accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status=%d", lines, accesslog.StatusClientClosed)
	}
	if closed, failures := apitest.HandlerErrorLines(logged); len(failures) != 0 || len(closed) == 0 {
		t.Errorf("logged %q and %q, want no ERROR line and a debug line for a request its client closed", failures, closed)
	}
	answer := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, response)
	if len(answer.Items) != 2 {
		t.Fatalf("answered %s, want both members", response.Body.String())
	}
	for _, member := range answer.Items {
		if member.Status != http.StatusInternalServerError {
			t.Errorf("member %s answered %d, want the 500 its single read answers a cancel with", member.Read, member.Status)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadOfSeveralRecordsAnswersACutTokenAsItsSingleReadsDo(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	callers := rig.Callers(t)
	token := rig.CutCaller(t, cut)
	held := slices.IndexFunc(callers, func(caller apitest.AsOfReader) bool { return caller.Person && caller.Login == token.Login })
	if held < 0 {
		t.Fatalf("no caller of the harness names %s, the person the cut token names", token.Login)
	}
	present := callers[held]

	rows := map[string]testserver.AsOfRow{}
	for _, row := range testserver.AsOfEqualityRows {
		rows[row.Route] = row
	}
	var reads []string
	changed := 0
	for _, route := range []string{"GET /api/v1/comments/{id}", "GET /api/v1/asks/{id}", "GET /api/v1/issues/{key}/messages/{id}"} {
		row, found := rows[route]
		if !found {
			t.Fatalf("the as_of harness holds no read of %s", route)
		}
		for _, read := range row.Reads(world) {
			single := rig.Read(t, token, read.Target, false)
			if single.Status != http.StatusOK || single.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("%s alone answered the cut token %d %s with %s %q, want 200 naming the cut %s",
					read.Target, single.Status, apitest.AbbreviateAnswer(single.Body), contracts.DispatchAsOfHeader,
					single.Header.Get(contracts.DispatchAsOfHeader), cut)
			}
			if now := rig.Read(t, present, read.Target, false); compactJSON(t, now.Body) != compactJSON(t, single.Body) {
				changed++
			}
			reads = append(reads, read.Target)
		}
	}
	if changed == 0 {
		t.Fatalf("none of %v answers otherwise now than at the cut, so a member answered as of the present would pass", reads)
	}
	summary := "/api/v1/issues/" + world.Parent + "/summary"
	if single := rig.Read(t, token, summary, false); single.Status != http.StatusForbidden ||
		!strings.Contains(string(single.Body), contracts.DispatchAsOfTokenNotServed) {
		t.Fatalf("%s alone answered the cut token %d %s, want 403 %s", summary, single.Status, apitest.AbbreviateAnswer(single.Body),
			contracts.DispatchAsOfTokenNotServed)
	}
	reads = append(reads, summary)

	v2Comment := strings.Replace(reads[0], "/api/v1/", "/api/v2/", 1)
	if single := rig.Read(t, token, v2Comment, false); single.Status != http.StatusForbidden ||
		!strings.Contains(string(single.Body), contracts.DispatchAsOfTokenNotServed) {
		t.Fatalf("%s alone answered the cut token %d %s, want 403 %s", v2Comment, single.Status, apitest.AbbreviateAnswer(single.Body),
			contracts.DispatchAsOfTokenNotServed)
	}

	for version, reads := range map[string][]string{"v1": reads, "v2": append(slices.Clone(reads), v2Comment)} {
		got := rig.Read(t, token, apitest.ReferenceReadsOf(version, reads...), false)
		if got.Status != http.StatusOK {
			t.Errorf("%s: the read of several records answered the cut token %d %s, want 200 with each member as its single read answers",
				version, got.Status, apitest.AbbreviateAnswer(got.Body))
			continue
		}
		var answer core.PageForTest[graph.ReferenceReadForTest]
		if err := json.Unmarshal(got.Body, &answer); err != nil || len(answer.Items) != len(reads) {
			t.Fatalf("%s: the answer %s holds no member per read (%v)", version, apitest.AbbreviateAnswer(got.Body), err)
		}
		for index, read := range reads {
			member := answer.Items[index]
			single := rig.Read(t, token, read, false)
			if member.Status != single.Status {
				t.Errorf("%s: %s answered the cut token status %d in the read of several, and %d alone", version, read, member.Status, single.Status)
			}
			if got, want := compactJSON(t, member.Body), compactJSON(t, single.Body); got != want {
				t.Errorf("%s: %s answered the cut token\n%s\nin the read of several, and alone\n%s", version, read, got, want)
			}
		}
	}
}

//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAMemberWhoseSingleReadPanicsEndsOnlyItsRequest(t *testing.T) {
	wrapped := fmt.Errorf("the member's read gave up: %w", http.ErrAbortHandler)
	for _, c := range []struct {
		panicked any
		aborts   int
	}{
		{panicked: "the member's read broke"},
		{panicked: http.ErrAbortHandler},
		{panicked: wrapped},
		{panicked: "the member's read broke", aborts: graph.ReferenceReadsAtOnceForTest},
	} {
		panicked := c.panicked
		s := &api.ServerForTest{Server: &core.Server{}}
		var calmRead atomic.Bool
		mux := http.NewServeMux()
		mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
			id := r.PathValue("id")
			if strings.HasPrefix(id, "aborts-") {
				panic(http.ErrAbortHandler)
			}
			if id == "panics" {
				panic(panicked)
			}
			calmRead.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"comment":{"id":"calm"}}`))
		})
		(*api.ServerReferenceReadsForTest(s)) = mux
		row := testserver.MadeUpRow()
		row.Query, row.List = graph.ReferenceReadsQueryForTest{}, core.ListBoundsForTest{Default: graphkit.ReferenceTargetsMaxForTest, Max: graphkit.ReferenceTargetsMaxForTest}
		route := testserver.MadeUpV2Route(row)
		handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
			decoded, err := api.DecodeV2RequestForTest(r, route)
			if err != nil {
				t.Errorf("decode the read of several records: %v", err)
				return
			}
			api.ServerListReferenceReadsForTest(s, w, decoded)
		}, nil)
		caller := context.WithValue(context.Background(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: core.ScopelessCredentialForTest}}))
		reads := make([]string, 0, c.aborts+2)
		for index := range c.aborts {
			reads = append(reads, fmt.Sprintf("/api/v1/comments/aborts-%d", index))
		}
		reads = append(reads, "/api/v1/comments/panics?as_of=query-marker", "/api/v1/comments/calm")
		request := httptest.NewRequest(http.MethodGet, apitest.ReferenceReadsOf("v2", reads...), nil).WithContext(caller)
		response := httptest.NewRecorder()
		recovered := func() (value any) {
			defer func() { value = recover() }()
			handler.ServeHTTP(response, request)
			return nil
		}()

		if panicked == http.ErrAbortHandler {
			if recovered != http.ErrAbortHandler {
				t.Errorf("a member that aborted raised %v on the request's goroutine, want http.ErrAbortHandler", recovered)
			}
		} else {
			member, ok := recovered.(*graph.MemberPanicForTest)
			if !ok || graph.MemberPanicPathForTest(member) != "/api/v1/comments/{id}" || graph.MemberPanicValueForTest(member) != panicked {
				t.Fatalf("after %d aborts, the request's goroutine recovered %#v, want the panic of /api/v1/comments/{id}", c.aborts, recovered)
			}
			message := member.Error()
			if !strings.Contains(message, fmt.Sprint(panicked)) || !strings.Contains(message, "reference_reads_test.go") {
				t.Errorf("the raised panic reads %q, want the member's value and the stack it panicked on", message)
			}
			if strings.Contains(message, "query-marker") {
				t.Errorf("the raised panic reads %q, which carries the member's query", message)
			}
		}
		if !calmRead.Load() {
			t.Errorf("%v: the other member was not read", panicked)
		}
		if response.Body.Len() != 0 {
			t.Errorf("%v: answered %q, want no answer for a request a member's panic ended", panicked, response.Body.String())
		}
	}
}

func TestAMemberPanicNetHTTPLogsIsRaisedOverAHeldAbort(t *testing.T) {
	t.Parallel()
	abort := graph.NewMemberPanicForTest(graph.MemberPanicFieldsForTest{Path: "/api/v1/comments/aborts", Value: http.ErrAbortHandler})
	secondAbort := graph.NewMemberPanicForTest(graph.MemberPanicFieldsForTest{Path: "/api/v1/comments/aborts-too", Value: http.ErrAbortHandler})
	broke := graph.NewMemberPanicForTest(graph.MemberPanicFieldsForTest{Path: "/api/v1/comments/broke", Value: "the member's read broke"})
	alsoBroke := graph.NewMemberPanicForTest(graph.MemberPanicFieldsForTest{Path: "/api/v1/comments/also-broke", Value: "another member's read broke"})
	wrapped := graph.NewMemberPanicForTest(graph.MemberPanicFieldsForTest{Path: "/api/v1/comments/gave-up", Value: fmt.Errorf("the member's read gave up: %w", http.ErrAbortHandler)})
	for _, c := range []struct {
		name  string
		order []*graph.MemberPanicForTest
		want  *graph.MemberPanicForTest
	}{
		{"an abort, then a panic", []*graph.MemberPanicForTest{abort, broke}, broke},
		{"an abort, then an error that wraps the abort", []*graph.MemberPanicForTest{abort, wrapped}, wrapped},
		{"a panic, then an abort", []*graph.MemberPanicForTest{broke, abort}, broke},
		{"two panics", []*graph.MemberPanicForTest{broke, alsoBroke}, broke},
		{"two aborts", []*graph.MemberPanicForTest{abort, secondAbort}, abort},
	} {
		var held atomic.Pointer[graph.MemberPanicForTest]
		for _, p := range c.order {
			graph.MemberPanicHoldInForTest(p, &held)
		}
		if got := held.Load(); got != c.want {
			t.Errorf("%s: held the panic of %s, want that of %s", c.name, graph.MemberPanicPathForTest(got), graph.MemberPanicPathForTest(c.want))
		}
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureDebugLog, logtest.SetDefault).
func TestAMemberWhoseSingleReadFailsWritesItsOwnAccessLine(t *testing.T) {
	logged := apitest.CaptureDebugLog(t)
	s := &api.ServerForTest{Server: &core.Server{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/comments/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.PathValue("id") == "busy" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"DATABASE_BUSY","error":"the database is busy"}`))
			return
		}
		_, _ = w.Write([]byte(`{"comment":{"id":"fine"}}`))
	})
	(*api.ServerReferenceReadsForTest(s)) = mux
	row := testserver.MadeUpRow()
	row.Query, row.List = graph.ReferenceReadsQueryForTest{}, core.ListBoundsForTest{Default: graphkit.ReferenceTargetsMaxForTest, Max: graphkit.ReferenceTargetsMaxForTest}
	route := testserver.MadeUpV2Route(row)
	handler := accesslog.HandlerFunc("/api/v2/reference-reads", func(w http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindSession, "session-of-the-reads")
		decoded, err := api.DecodeV2RequestForTest(r, route)
		if err != nil {
			t.Errorf("decode the read of several records: %v", err)
			return
		}
		api.ServerListReferenceReadsForTest(s, w, decoded)
	}, nil)
	caller := context.WithValue(context.Background(), core.ResolvedCallerKeyForTest{}, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{Credential: core.ScopelessCredentialForTest}}))
	request := httptest.NewRequest(http.MethodGet, apitest.ReferenceReadsOf("v2", "/api/v1/comments/busy?view=full", "/api/v1/comments/fine"), nil).WithContext(caller)
	request.Header.Set("User-Agent", "reference-reads-test/1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("answered %d %s, want 200 with both members", response.Code, response.Body.String())
	}
	lines := apitest.AccessLines(t, logged)
	var members, requests []string
	for _, line := range lines {
		if accesslogtest.Field(line, "member_of") != "" {
			members = append(members, line)
		} else {
			requests = append(requests, line)
		}
	}
	if len(requests) != 1 || accesslogtest.Field(requests[0], "route") != "/api/v2/reference-reads" || accesslogtest.Field(requests[0], "status") != "200" {
		t.Fatalf("request lines %q, want the read of several's one line with status=200", requests)
	}
	if len(members) != 1 {
		t.Fatalf("member lines %q, want one, for the member that answered 503", members)
	}
	apitest.Carries(t, members[0], "method=GET", "route=/api/v1/comments/{id}", "path=/api/v1/comments/{id}", "status=503",
		"member_of=/api/v2/reference-reads")
	if _, err := strconv.ParseInt(accesslogtest.Field(members[0], "elapsed_ms"), 10, 64); err != nil {
		t.Errorf("member line %q carries no elapsed_ms: %v", members[0], err)
	}
	for _, want := range []string{"caller_kind=session", "caller=session-of-the-reads", "user_agent=reference-reads-test/1"} {
		apitest.Carries(t, requests[0], want)
		apitest.Carries(t, members[0], want)
	}
	if strings.Contains(members[0], "view=full") || accesslogtest.Field(members[0], "db_ms") != "" {
		t.Errorf("member line %q carries the read's query or a store time, which stays on the request's line", members[0])
	}
}
