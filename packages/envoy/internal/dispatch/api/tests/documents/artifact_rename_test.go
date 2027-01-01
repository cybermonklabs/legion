//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	apidocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func readAs[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[T](t, response)
}

func readArtifact(t *testing.T, handler http.Handler, artifactID string) documentkit.ArtifactRead {
	t.Helper()
	return readAs[documentkit.ArtifactRead](t, handler, "/api/v1/artifacts/"+artifactID)
}

func readIssueEvents(t *testing.T, handler http.Handler, issueKey string) []core.ScopedEvent {
	t.Helper()
	return readAs[[]core.ScopedEvent](t, handler, "/api/v1/issues/"+issueKey+"/events")
}

func servedPayload[T any](t *testing.T, event core.ScopedEvent) T {
	t.Helper()
	served, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode the served %s payload: %v", event.Type, err)
	}
	var payload T
	if err := json.Unmarshal(served, &payload); err != nil {
		t.Fatalf("decode the served %s payload %s: %v", event.Type, served, err)
	}
	return payload
}

func renameEvents(t *testing.T, handler http.Handler, issueKey string) []model.ArtifactRenamedEventPayload {
	t.Helper()
	renamed := []model.ArtifactRenamedEventPayload{}
	for _, event := range readIssueEvents(t, handler, issueKey) {
		if event.Type == "artifact.renamed" {
			renamed = append(renamed, servedPayload[model.ArtifactRenamedEventPayload](t, event))
		}
	}
	return renamed
}

func TestADocumentTitleIsCorrectedWithoutMovingItsAddress(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")

	t.Run("the title is the new one and the address is the first title's", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A corrected title")
		owner := "/api/v1/issues/" + issue.Key
		document := apitest.UploadDocument(t, handler, owner, "Lauch notes", "# Notes\n\nA passage.\n").Artifact
		if document.Slug != "lauch-notes" {
			t.Fatalf("the document made under the first title = %#v, want the slug lauch-notes", document)
		}
		comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "A remark on the notes.", "anchor": map[string]any{"artifact": document.Slug, "quote": "A passage."},
		}, "alice")

		corrected := apitest.CorrectedTitle(t, handler, document.ID, "Launch notes")
		if corrected.Name != "Launch notes" || corrected.Slug != document.Slug || corrected.RefKey != document.RefKey ||
			corrected.ID != document.ID || corrected.Role != document.Role || corrected.Primary != document.Primary {
			t.Fatalf("the corrected document = %#v, want %q under the slug %s and the reference key %s",
				corrected, "Launch notes", document.Slug, document.RefKey)
		}
		if len(corrected.Versions) != 1 {
			t.Fatalf("the corrected document holds %d versions, want the one it had", len(corrected.Versions))
		}
		if stored := readArtifact(t, handler, document.ID); stored.Name != "Launch notes" || stored.Slug != document.Slug {
			t.Fatalf("the document read back = %#v, want %q under the slug %s", stored, "Launch notes", document.Slug)
		}

		reference := "dispatch://" + issue.Key + "/artifact/" + document.Slug
		node := apitest.DecodeBody[graph.GraphReferencesReadForTest](t, apitest.WantStatus(t, "read "+reference,
			apitest.GraphRequest(t, handler, url.Values{"to": {reference}}), http.StatusOK)).Node
		if node.Kind != "artifact" || node.ID != document.ID {
			t.Fatalf("%s answers %#v, want the corrected document %s", reference, node, document.ID)
		}
		apitest.ReadNode(t, handler, reference)
		bySlug := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/artifacts/"+document.Slug, nil, "alice")
		if bySlug.Code != http.StatusOK {
			t.Fatalf("read %s by its first title's slug: status=%d body=%s", document.ID, bySlug.Code, bySlug.Body.String())
		}
		if read := apitest.DecodeBody[documentkit.ArtifactRead](t, bySlug); read.ID != document.ID || read.Name != "Launch notes" {
			t.Fatalf("the read by slug = %#v, want the corrected document %s", read, document.ID)
		}

		anchored := readAs[conversationkit.CommentRead](t, handler, "/api/v1/comments/"+comment.ID).Comment
		if anchored.Anchor == nil || anchored.Anchor.ArtifactID != document.ID || anchored.Anchor.Orphaned {
			t.Fatalf("the anchored comment after the correction = %#v, want its anchor in %s", anchored.Anchor, document.ID)
		}
		comments := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/comments", nil, "alice")
		if comments.Code != http.StatusOK || !slices.ContainsFunc(apitest.DecodeBody[[]displaymodel.ShapedComment](t, comments),
			func(listed displaymodel.ShapedComment) bool { return listed.ID == comment.ID }) {
			t.Fatalf("the issue's comments after the correction: status=%d body=%s", comments.Code, comments.Body.String())
		}

		renamed := renameEvents(t, handler, issue.Key)
		if len(renamed) != 1 {
			t.Fatalf("the issue's event log holds %d artifact.renamed events, want one", len(renamed))
		}
		if renamed[0].PreviousName != "Lauch notes" || renamed[0].Artifact.Name != "Launch notes" ||
			renamed[0].Artifact.ID != document.ID || renamed[0].Artifact.Slug != document.Slug {
			t.Fatalf("the artifact.renamed event = %#v with previous name %q, want both titles of %s",
				renamed[0].Artifact, renamed[0].PreviousName, document.ID)
		}
		want, err := json.Marshal(map[string]any{"artifact": corrected, "previous_name": "Lauch notes"})
		if err != nil {
			t.Fatalf("encode the corrected document: %v", err)
		}
		var stored []byte
		if err := database.Pool.QueryRow(t.Context(), `
			select payload from events where issue_key = $1 and type = 'artifact.renamed'
		`, issue.Key).Scan(&stored); err != nil {
			t.Fatalf("read the stored artifact.renamed payload: %v", err)
		}
		if !apitest.SameJSON(t, stored, want) {
			t.Fatalf("the stored artifact.renamed payload = %s, want %s", stored, want)
		}
	})

	t.Run("the role does not move, and the role's own name is this document's to take", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A plan with a corrected title")
		plan := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n").Artifact
		if plan.Slug != "plan-md" || plan.Role != model.ArtifactRolePlan {
			t.Fatalf("the plan document = %#v, want the slug plan-md playing the plan role", plan)
		}

		corrected := apitest.CorrectedTitle(t, handler, plan.ID, "The plan")
		if corrected.Name != "The plan" || corrected.Slug != "plan-md" || corrected.Role != model.ArtifactRolePlan {
			t.Fatalf("the corrected plan = %#v, want it under the slug plan-md still playing the plan role", corrected)
		}
		if roles := readAs[issues.IssueDetail](t, handler, "/api/v1/issues/"+issue.Key); roles.PlanArtifactID != plan.ID {
			t.Fatalf("the issue's plan document = %q, want %q, the row whose title was corrected", roles.PlanArtifactID, plan.ID)
		}

		back := apitest.CorrectedTitle(t, handler, plan.ID, "plan.md")
		if back.Name != "plan.md" || back.Slug != "plan-md" || back.Role != model.ArtifactRolePlan {
			t.Fatalf("the plan corrected back to plan.md = %#v, want it under the slug plan-md playing the plan role", back)
		}
	})

	t.Run("a title Dispatch holds to no name rule is the person's to give", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A freely titled document")
		document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Launch notes", "# Notes\n").Artifact

		for _, name := range []string{"rows.jsonl", "Release 1.2"} {
			corrected := apitest.CorrectedTitle(t, handler, document.ID, name)
			if corrected.Name != name || corrected.Slug != document.Slug || corrected.RefKey != document.RefKey {
				t.Fatalf("the document corrected to %q = %#v, want that title under the slug %s and the reference key %s",
					name, corrected, document.Slug, document.RefKey)
			}
			if stored := readArtifact(t, handler, document.ID); stored.Name != name || stored.Slug != document.Slug {
				t.Fatalf("the document read back after the correction to %q = %#v, want that title under the slug %s",
					name, stored, document.Slug)
			}
		}
	})

	t.Run("each refusal leaves the document as it was", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "Refused corrections")
		owner := "/api/v1/issues/" + issue.Key
		notes := apitest.UploadDocument(t, handler, owner, "Launch notes", "# Notes\n").Artifact
		design := apitest.UploadDocument(t, handler, owner, "Design notes", "# Design\n").Artifact
		picture := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
		longName := strings.Repeat("a", core.MaxNewArtifactNameBytesForTest+1)

		for _, refused := range []struct {
			what, artifactID, name, code string
			status                       int
			sentence                     string
		}{
			{
				what: "a name this owner holds as a name", artifactID: notes.ID, name: "Design notes",
				code: "ARTIFACT_NAME_TAKEN", status: http.StatusConflict,
				sentence: fmt.Sprintf("%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
					"Design notes", design.Slug, design.Name),
			},
			{
				what: "a name this owner holds as a slug", artifactID: notes.ID, name: "design-notes",
				code: "ARTIFACT_NAME_TAKEN", status: http.StatusConflict,
				sentence: fmt.Sprintf("%q names artifact %s (%s) of this owner; a document's name is its own here: give it another name",
					"design-notes", design.Slug, design.Name),
			},
			{
				what: "the name of a document Dispatch makes itself", artifactID: notes.ID, name: "plan.md",
				code: "ARTIFACT_ROLE_NAME", status: http.StatusBadRequest,
				sentence: fmt.Sprintf("%q gives the slug plan-md, the slug of the issue's %s document, which this document is not; give it another name",
					"plan.md", model.ArtifactRolePlan),
			},
			{
				what: "the issue's spec", artifactID: spec.PrimaryArtifactID, name: "The specification",
				code: "ARTIFACT_PRIMARY", status: http.StatusBadRequest,
				sentence: "this document is the issue's spec, and its name is how the spec is written whole; the spec's name does not change",
			},
			{
				what: "a picture", artifactID: picture.ID, name: "The diagram",
				code: "ARTIFACT_KIND_MISMATCH", status: http.StatusBadRequest,
				sentence: fmt.Sprintf("artifact %s (%s) is a %s; only a document's name changes",
					picture.Slug, picture.Name, picture.Kind),
			},
			{
				what: "an empty name", artifactID: notes.ID, name: "   ",
				code: "INVALID_ARTIFACT", status: http.StatusBadRequest,
				sentence: "artifact name is required",
			},
			{
				what: "a name past what a name may hold", artifactID: notes.ID, name: longName,
				code: "INVALID_ARTIFACT", status: http.StatusBadRequest,
				sentence: fmt.Sprintf("artifact name is %d bytes, past the %d bytes a new artifact's name may hold; give it a shorter name",
					len(longName), core.MaxNewArtifactNameBytesForTest),
			},
		} {
			before := readArtifact(t, handler, refused.artifactID)
			response := apitest.CorrectTitle(t, handler, refused.artifactID, refused.name)
			refusal := apitest.DecodeBody[core.ErrorBody](t, response)
			if response.Code != refused.status || refusal.Code != refused.code || refusal.Error != refused.sentence {
				t.Fatalf("the correction to %s: status=%d body=%s, want %d %s %q",
					refused.what, response.Code, response.Body.String(), refused.status, refused.code, refused.sentence)
			}
			after := readArtifact(t, handler, refused.artifactID)
			if after.Name != before.Name || after.Slug != before.Slug || after.RefKey != before.RefKey {
				t.Fatalf("the document after the refusal of %s = %#v, want it as it was: %#v", refused.what, after, before)
			}
		}
		if stored := readArtifact(t, handler, notes.ID); stored.Name != notes.Name || stored.Slug != notes.Slug {
			t.Fatalf("the refused document = %#v, want %q under the slug %s", stored, notes.Name, notes.Slug)
		}
		if stored := readArtifact(t, handler, picture.ID); stored.Name != picture.Name {
			t.Fatalf("the refused picture = %#v, want %q", stored, picture.Name)
		}
		if renamed := renameEvents(t, handler, issue.Key); len(renamed) != 0 {
			t.Fatalf("the refusals left %d artifact.renamed events, want none", len(renamed))
		}
	})

	t.Run("a closed issue refuses the correction before the name is read", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A closed issue")
		document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Launch notes", "# Notes\n").Artifact
		apitest.CloseIssue(t, handler, issue.Key)

		closed := apitest.CorrectTitle(t, handler, document.ID, "Lauch notes")
		if refusal := apitest.DecodeBody[core.ErrorBody](t, closed); closed.Code != http.StatusConflict || refusal.Code != "ISSUE_CLOSED" {
			t.Fatalf("a title correction on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", closed.Code, closed.Body.String())
		}
		if stored := readArtifact(t, handler, document.ID); stored.Name != "Launch notes" {
			t.Fatalf("the closed issue's document = %#v, want %q", stored, "Launch notes")
		}
	})

	t.Run("every credential that may write the document corrects its title, and the event records its writer", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "Who corrects a title")
		document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "Launch notes", "# Notes\n").Artifact
		session := apitest.SessionActor()["id"].(string)

		unnamed := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+document.ID, map[string]any{"name": "Nobody's title"})
		if refusal := apitest.DecodeBody[core.ErrorBody](t, unnamed); unnamed.Code != http.StatusBadRequest || refusal.Code != "ACTOR_KIND" {
			t.Fatalf("the shared token's correction naming no writer: status=%d body=%s, want 400 ACTOR_KIND", unnamed.Code, unnamed.Body.String())
		}
		if stored := readArtifact(t, handler, document.ID); stored.Name != "Launch notes" {
			t.Fatalf("the document after the refused correction = %#v, want %q", stored, "Launch notes")
		}
		for _, version := range []string{"v1", "v2"} {
			name := "An agent's title on " + version
			shared := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/"+version+"/artifacts/"+document.ID,
				map[string]any{"name": name, "actor": apitest.SessionActor()})
			if shared.Code != http.StatusOK {
				t.Fatalf("the shared token's correction on /api/%s naming %s: status=%d body=%s", version, session, shared.Code, shared.Body.String())
			}
			if version == "v2" {
				testserver.NewTourContract(t).Hold(t, testserver.TableRoute(t, "PATCH /api/v2/artifacts/{id}"), shared)
			}
			if stored := readArtifact(t, handler, document.ID); stored.Name != name || stored.Slug != document.Slug {
				t.Fatalf("the document after the session's correction on /api/%s = %#v, want %q under the slug %s",
					version, stored, name, document.Slug)
			}
		}

		personal := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
		byToken := apitest.AgentRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+document.ID, map[string]any{"name": "A token's title"}, personal)
		if byToken.Code != http.StatusOK {
			t.Fatalf("a personal token holding the person scope: status=%d body=%s", byToken.Code, byToken.Body.String())
		}
		if corrected := apitest.DecodeBody[model.Artifact](t, byToken); corrected.Name != "A token's title" {
			t.Fatalf("the token's correction = %#v, want %q", corrected, "A token's title")
		}
		byOther := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/artifacts/"+document.ID, map[string]any{"name": "Bob's title"}, "bob")
		if byOther.Code != http.StatusOK {
			t.Fatalf("another person's correction: status=%d body=%s", byOther.Code, byOther.Body.String())
		}
		if stored := readArtifact(t, handler, document.ID); stored.Name != "Bob's title" || stored.Slug != document.Slug {
			t.Fatalf("the document after every correction = %#v, want %q under the slug %s", stored, "Bob's title", document.Slug)
		}

		want := []string{"session/" + session, "session/" + session, "user/alice", "user/bob"}
		var writers []string
		for _, event := range readIssueEvents(t, handler, issue.Key) {
			if event.Type == "artifact.renamed" {
				writers = append(writers, event.Actor.Kind+"/"+event.Actor.ID)
			}
		}
		if !slices.Equal(writers, want) {
			t.Fatalf("the artifact.renamed events record the writers %v, want %v", writers, want)
		}
	})

	t.Run("two corrections at once under one title", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "Two corrections at once")
		owner := "/api/v1/issues/" + issue.Key
		first := apitest.UploadDocument(t, handler, owner, "First notes", "# First\n").Artifact
		second := apitest.UploadDocument(t, handler, owner, "Second notes", "# Second\n").Artifact

		start := make(chan struct{})
		responses := make(chan *httptest.ResponseRecorder, 2)
		for _, document := range []model.Artifact{first, second} {
			go func() {
				<-start
				responses <- apitest.CorrectTitle(t, handler, document.ID, "Launch notes")
			}()
		}
		close(start)
		accepted, refused := 0, 0
		for range 2 {
			response := apitest.AwaitResponse(t, responses)
			switch response.Code {
			case http.StatusOK:
				accepted++
			case http.StatusConflict:
				refused++
				if code := apitest.DecodeBody[core.ErrorBody](t, response).Code; code != "ARTIFACT_NAME_TAKEN" {
					t.Fatalf("the refused correction answered %q, want ARTIFACT_NAME_TAKEN", code)
				}
			default:
				t.Fatalf("a correction at once: status=%d body=%s", response.Code, response.Body.String())
			}
		}
		if accepted != 1 || refused != 1 {
			t.Fatalf("two corrections under one title: %d accepted and %d refused, want one of each", accepted, refused)
		}
		named := 0
		for _, document := range []model.Artifact{first, second} {
			if readArtifact(t, handler, document.ID).Name == "Launch notes" {
				named++
			}
		}
		if named != 1 {
			t.Fatalf("%d documents hold the title, want the one the accepted correction took", named)
		}
	})

	t.Run("the next upload goes by the new title", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "Uploads after a correction")
		upload := func(name, content string) apidocuments.ArtifactUploadResponseForTest {
			t.Helper()
			documents := "/api/v1/issues/" + issue.Key + "/artifacts"
			return apitest.DecodeBody[apidocuments.ArtifactUploadResponseForTest](t, apitest.Created(t, "upload "+name,
				apitest.DispatchRequest(t, handler, http.MethodPost, documents, map[string]any{
					"name": name, "content": content, "precondition": apitest.UploadBaseNamed(t, handler, documents, name),
				}, "alice")))
		}
		document := upload("Lauch notes", "# Notes\n").Artifact
		apitest.CorrectedTitle(t, handler, document.ID, "Launch notes")

		next := upload("Launch notes", "# Notes\n\nMore.\n")
		if next.Artifact.ID != document.ID || next.Version.Number != 2 {
			t.Fatalf("the upload under the new title = %#v version %d, want version 2 of %s", next.Artifact, next.Version.Number, document.ID)
		}
		under := upload("Lauch notes", "# The first title\n")
		if under.Artifact.ID == document.ID || under.Version.Number != 1 || under.Artifact.Slug == document.Slug {
			t.Fatalf("the upload under the first title = %#v version %d, want a second document", under.Artifact, under.Version.Number)
		}
	})
}
