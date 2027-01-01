//go:build testhooks

package documents_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestDocumentAsksAndCommentsAreOwnerScoped(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	artifact := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	askResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/asks", map[string]any{
		"question": "Is this ready?", "anchor": map[string]string{"artifact": "design-notes", "quote": "Design"}, "actor": apitest.SessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, askResponse)
	if ask.IssueKey != nil || ask.ArtifactID == nil || *ask.ArtifactID != artifact.ID || ask.Anchor == nil {
		t.Fatalf("document ask = %#v", ask)
	}
	listedAsks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/asks", nil, "alice")
	if listedAsks.Code != http.StatusOK {
		t.Fatalf("list document asks: status=%d body=%s", listedAsks.Code, listedAsks.Body.String())
	}
	if values := apitest.DecodeBody[[]model.Ask](t, listedAsks); len(values) != 1 || values[0].ID != ask.ID {
		t.Fatalf("document asks = %#v", values)
	}
	answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]string{"text": "Yes"}, "alice")
	if answered.Code != http.StatusOK || !strings.Contains(answered.Body.String(), `"state":"answered"`) {
		t.Fatalf("answer document ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	commentResponse := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/comments", map[string]any{
		"body":       "Use Plan.",
		"anchor":     map[string]string{"artifact": "design-notes", "quote": "notes"},
		"suggestion": map[string]string{"replace_with": "plan"},
		"actor":      apitest.SessionActor(),
	})
	if commentResponse.Code != http.StatusCreated {
		t.Fatalf("create document suggestion: status=%d body=%s", commentResponse.Code, commentResponse.Body.String())
	}
	comment := apitest.DecodeBody[model.Comment](t, commentResponse)
	if comment.IssueKey != nil || comment.ArtifactID == nil || *comment.ArtifactID != artifact.ID || comment.Anchor == nil {
		t.Fatalf("document comment = %#v", comment)
	}
	listedComments := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/comments", nil, "alice")
	if listedComments.Code != http.StatusOK {
		t.Fatalf("list document comments: status=%d body=%s", listedComments.Code, listedComments.Body.String())
	}
	if values := apitest.DecodeBody[[]model.Comment](t, listedComments); len(values) != 1 || values[0].ID != comment.ID {
		t.Fatalf("document comments = %#v", values)
	}
	accepted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	if accepted.Code != http.StatusOK || !strings.Contains(accepted.Body.String(), `"accepted":true`) {
		t.Fatalf("accept document suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "Design plan") {
		t.Fatalf("read accepted document suggestion: status=%d body=%s", text.Code, text.Body.String())
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list document events: status=%d body=%s", events.Code, events.Body.String())
	}
	documentEvents := apitest.DecodeBody[[]model.Event](t, events)
	if len(documentEvents) == 0 {
		t.Fatal("document event list is empty")
	}
	var commentCreated *model.Event
	for index := range documentEvents {
		event := &documentEvents[index]
		if event.Seq != index+1 || event.IssueKey != nil || event.ArtifactID == nil || *event.ArtifactID != artifact.ID || event.Project != "CORE" {
			t.Fatalf("document event %d = %#v", index, event)
		}
		if event.Type == "comment.created" {
			commentCreated = event
		}
	}
	if commentCreated == nil {
		t.Fatal("document event list is missing comment.created")
	}
	payload, ok := commentCreated.Payload.(map[string]any)
	if !ok || payload["project_key"] != "CORE" || payload["artifact_slug"] != artifact.Slug {
		t.Fatalf("document comment payload = %#v, want project_key CORE and artifact_slug %q", commentCreated.Payload, artifact.Slug)
	}

	issue := apitest.CreateArtifactIssue(t, handler)
	issueComment := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "Issue comment", "actor": apitest.SessionActor()})
	if issueComment.Code != http.StatusCreated {
		t.Fatalf("create issue comment: status=%d body=%s", issueComment.Code, issueComment.Body.String())
	}
	otherComment := apitest.DecodeBody[model.Comment](t, issueComment)
	invalidReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifact.ID+"/comments", map[string]string{
		"body": "Wrong owner", "reply_to": otherComment.ID,
	}, "alice")
	if invalidReply.Code != http.StatusBadRequest || !strings.Contains(invalidReply.Body.String(), `"code":"INVALID_COMMENT"`) {
		t.Fatalf("cross-owner comment reply: status=%d body=%s", invalidReply.Code, invalidReply.Body.String())
	}
}

func TestOwnerRoutesRejectLinkedArtifact(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	base := "/api/v2/artifacts/" + issue.PrimaryArtifactID
	for _, route := range []struct {
		method string
		suffix string
		body   any
	}{
		{method: http.MethodGet, suffix: "/asks"},
		{method: http.MethodPost, suffix: "/asks", body: map[string]string{"question": "Nope"}},
		{method: http.MethodGet, suffix: "/comments"},
		{method: http.MethodPost, suffix: "/comments", body: map[string]string{"body": "Nope"}},
		{method: http.MethodGet, suffix: "/events"},
	} {
		response := apitest.DispatchRequest(t, handler, route.method, base+route.suffix, route.body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_LINKED"`) || !strings.Contains(response.Body.String(), issue.Key) {
			t.Fatalf("linked artifact %s %s: status=%d body=%s", route.method, route.suffix, response.Code, response.Body.String())
		}
	}
}

// The reads of the reference graph rest on it (packages/envoy/ARCHITECTURE.md): a reader of a comment
// or an ask may read the document it is anchored to, since no route anchors one to a document of
// another issue.
func TestNoItemOfAnIssueIsAnchoredToAnotherIssuesDocument(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "The item's issue", "before")
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "The document's issue", "spec": "Words of another issue's document.",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the document's issue: status=%d body=%s", created.Code, created.Body.String())
	}
	elsewhere := apitest.DecodeBody[struct {
		Key  string `json:"key"`
		Spec string `json:"primary_artifact_id"`
	}](t, created)
	anchor := map[string]any{"artifact": elsewhere.Spec, "quote": "Words of another issue's document."}
	for _, item := range []struct {
		name, path string
		body       map[string]any
	}{
		{"a comment", "/comments", map[string]any{"body": "Elsewhere."}},
		{"an ask", "/asks", map[string]any{"question": "Elsewhere?"}},
	} {
		item.body["anchor"] = anchor
		if own := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+elsewhere.Key+item.path, item.body, "alice"); own.Code != http.StatusCreated {
			t.Errorf("%s anchored to its own issue's document: status=%d body=%s, want 201", item.name, own.Code, own.Body.String())
		}
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+item.path, item.body, "alice")
		if refused.Code != http.StatusNotFound || apitest.ResponseCode(t, refused) != "NOT_FOUND" {
			t.Errorf("%s anchored to another issue's document: status=%d body=%s, want 404 NOT_FOUND", item.name, refused.Code, refused.Body.String())
		}
	}
}

// The reads of the reference graph rest on it (packages/envoy/ARCHITECTURE.md): a reader who may read
// an issue may read its documents' blocks, since both writes that make a document of an issue give it
// the issue's project.
func TestADocumentOfAnIssueStandsInTheIssuesProject(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "OTHER", "An issue of another project", "Its spec.")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An issue with documents", "The spec.")
	uploaded := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "Words of a document.")
	for _, document := range []struct{ name, id string }{
		{"the spec of a created issue", issue.PrimaryArtifactID},
		{"a document uploaded to an issue", uploaded.Artifact.ID},
	} {
		var issueKey, project string
		if err := database.Pool.QueryRow(t.Context(),
			`select coalesce(issue_key, ''), coalesce(project_key, '') from artifacts where id = $1::uuid`, document.id).Scan(&issueKey, &project); err != nil {
			t.Fatalf("read %s: %v", document.name, err)
		}
		if issueKey != issue.Key || project != "TEST" {
			t.Errorf("%s stands on issue %q in project %q, want %q in \"TEST\"", document.name, issueKey, project, issue.Key)
		}
	}
}

func TestDocumentAnchorMustTargetTheDocument(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	first := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	second := testserver.CreateProjectDocument(t, handler, "CORE", "Other notes", "# Other notes\n")

	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+first.ID+"/asks", map[string]any{
		"question": "Can I anchor elsewhere?", "anchor": map[string]string{"artifact": second.Slug, "quote": "Other"}, "actor": apitest.SessionActor(),
	})
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_ANCHOR"`) || !strings.Contains(response.Body.String(), "anchor must target this document") {
		t.Fatalf("cross-document anchor: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestArtifactOwnerWritesAuthenticateBeforeResolvingOwner(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	targets := []string{
		issue.PrimaryArtifactID,
		"00000000-0000-0000-0000-000000000001",
	}
	writes := []struct {
		suffix string
		body   map[string]string
	}{
		{suffix: "/asks", body: map[string]string{"question": "No identity"}},
		{suffix: "/comments", body: map[string]string{"body": "No identity"}},
	}
	for _, target := range targets {
		for _, write := range writes {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+target+write.suffix, write.body, "")
			if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), `"code":"NO_IDENTITY"`) {
				t.Fatalf("unauthenticated artifact write %s%s: status=%d body=%s", target, write.suffix, response.Code, response.Body.String())
			}
		}
	}
}
