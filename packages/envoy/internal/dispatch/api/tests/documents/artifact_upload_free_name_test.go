//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// An upload that asks for a free name is stored as a new artifact under the first name that its owner does not
// hold, as a name or as a slug.
func TestAnUploadThatAsksForAFreeNameIsStoredUnderTheFirstOne(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	note, text, picture := heldUploads[0], heldUploads[2], heldUploads[3]
	for _, owner := range uploadAddresses(issue.Key) {
		stored := func(t *testing.T, file heldUpload, name, slug string) string {
			t.Helper()
			made := requireStored(t, "the upload of "+file.name, file.send(t, handler, owner.one+"&free_name=true", file.contents[0], ""))
			if made.Artifact.Name != name || made.Artifact.Slug != slug || made.Version.Number != 1 {
				t.Errorf("%s was stored as %+v, want version 1 of %s at %s", file.name, made, name, slug)
			}
			return made.Artifact.ID
		}
		t.Run("a picture of "+owner.name, func(t *testing.T) {
			stored(t, picture, "view.png", "view-png")
			stored(t, picture, "view-2.png", "view-2-png")
			stored(t, picture, "view-3.png", "view-3-png")
			stored(t, picture.under("view-png"), "view-png-2", "view-png-2")
			stored(t, picture.under("View.png"), "View-4.png", "view-4-png")
		})
		t.Run("a file of "+owner.name, func(t *testing.T) {
			stored(t, text.under("a b.txt"), "a b.txt", "a-b-txt")
			stored(t, text.under("a-b.txt"), "a-b-2.txt", "a-b-2-txt")
			stored(t, text.under(".env"), ".env", "env")
			stored(t, text.under(".env"), ".env-2", "env-2")
			made := requireStored(t, "an upload at the old address", text.under("a b.txt").send(t, handler, owner.old+"?free_name=true", text.contents[0], ""))
			if made.Artifact.Name != "a b-3.txt" || made.Version.Number != 1 {
				t.Errorf("at the old address a b.txt was stored as %+v, want version 1 of a b-3.txt, since a-b-2.txt holds the slug of a b-2.txt", made)
			}
		})
		if owner.name == "a conversation" {
			continue
		}
		t.Run("a document of "+owner.name, func(t *testing.T) {
			apitest.MarkDeleted(t, database, stored(t, note, "notes.md", "notes-md"), 1)
			stored(t, note, "notes-2.md", "notes-2-md")
		})
	}
}

// A name that Dispatch keeps for a document of its own is refused, or gives that document, as it is where the
// upload asks for no free name.
func TestAFreeNameLeavesTheNamesThatDispatchKeeps(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	one := "/api/v2/artifacts?issue=" + issue.Key + "&free_name=true"
	note, picture := heldUploads[0], heldUploads[3]
	refused := func(file heldUpload, status int, code string) {
		t.Helper()
		rows := storedRows(t, database)
		requireCode(t, file.name, file.send(t, handler, one, file.contents[0], ""), status, code)
		if after := storedRows(t, database); after != rows {
			t.Errorf("the refusal of %s took the store from %v to %v", file.name, rows, after)
		}
	}
	refused(note.under("decisions.md"), http.StatusConflict, "DECISIONS_ARE_NODES")
	refused(picture.under("plan.md"), http.StatusBadRequest, "ARTIFACT_ROLE_NAME")
	type named struct{ Name, Role string }
	for _, want := range []named{{"plan.md", "plan"}, {"plan-2.md", ""}} {
		made := apitest.DecodeBody[struct{ Artifact named }](t, note.under("plan.md").send(t, handler, one, note.contents[0], ""))
		if made.Artifact != want {
			t.Errorf("a plan under a free name became %+v, want %+v", made.Artifact, want)
		}
	}
	refused(picture.under("plan.md"), http.StatusBadRequest, "ARTIFACT_ROLE_NAME")
	spec := apitest.DecodeBody[artifactsListed](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts?issue="+issue.Key+"&slug=spec", nil, "alice")).Items[0]
	if made := requireStored(t, "a second spec", note.under(spec.Name).send(t, handler, one, note.contents[0], "")).Artifact; made.ID == spec.ID || made.Name == spec.Name {
		t.Errorf("an upload of %s under a free name was stored as %+v, want a new document", spec.Name, made)
	}
}

func TestAFreeNameAndATokenContradictEachOther(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	one := "/api/v2/artifacts?issue=" + issue.Key
	for _, file := range heldUploads {
		token := file.token(t, handler, file.first(t, handler, one))
		rows := storedRows(t, database)
		for _, address := range []string{one + "&free_name=true", "/api/v2/issues/" + issue.Key + "/artifacts?free_name=true"} {
			refused := file.send(t, handler, address, file.contents[1], token)
			requireCode(t, file.name+" at "+address, refused, http.StatusBadRequest, "INVALID_QUERY")
			if !strings.Contains(refused.Body.String(), "replaces nothing") {
				t.Errorf("%s at %s: answered %s, want the reason", file.name, address, refused.Body.String())
			}
		}
		requireCode(t, file.name+" with a free_name that is no answer", file.send(t, handler, one+"&free_name=perhaps", file.contents[1], ""), http.StatusBadRequest, "INVALID_QUERY")
		requireCode(t, file.name+" with free_name=false", file.send(t, handler, one+"&free_name=false", file.contents[1], ""), http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
		if after := storedRows(t, database); after != rows {
			t.Errorf("the refusals took the store from %v to %v", rows, after)
		}
	}
}

func TestAnUploadSentAgainUnderItsKeyKeepsItsFreeName(t *testing.T) {
	t.Parallel()
	rig := newSessionsRig(t)
	sender, file := rig.proven(t), heldUploads[0]
	target := "/api/v2/artifacts?issue=" + rig.issue.Key + "&free_name=true"
	requireStored(t, "the first of the name", sender.send(t, file, target, file.contents[0], ""))
	key := uuid.NewString()
	send := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := sender.caller.Presenting(t, http.MethodPost, target, sender.token, file.body(file.contents[1], ""))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.Serve(request)
	}
	once, again := send(target), send(target)
	if made := requireStored(t, "the upload", once); made.Artifact.Name != "notes-2.md" || once.Body.String() != again.Body.String() || !apitest.Replayed(again) {
		t.Errorf("the upload answered %s\nthe same again %d %s, want notes-2.md twice", once.Body.String(), again.Code, again.Body.String())
	}
	requireCode(t, "the same key with no free name", send(strings.TrimSuffix(target, "&free_name=true")), http.StatusUnprocessableEntity, "KEY_REUSED")
}

func TestTwoUploadsAtOnceThatAskForAFreeNameTakeTwoNames(t *testing.T) {
	t.Parallel()
	for _, file := range heldUploads {
		t.Run(file.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
			issue := apitest.CreateArtifactIssue(t, handler)
			first := file.first(t, handler, "/api/v2/artifacts?issue="+issue.Key)
			held := file.token(t, handler, first)
			var names []string
			for _, answer := range uploadsAtOnce(t, handler, database, issue, file, "/api/v2/artifacts?issue="+issue.Key+"&free_name=true", "") {
				names = append(names, requireStored(t, "an upload of the two", answer).Artifact.Name)
			}
			slices.Sort(names)
			stem, extension, _ := strings.Cut(file.name, ".")
			if want := []string{stem + "-2." + extension, stem + "-3." + extension}; !slices.Equal(names, want) {
				t.Errorf("the two uploads took the names %q, want %q", names, want)
			}
			if stands := file.token(t, handler, first); stands != held {
				t.Errorf("%s went from %s to %s", file.name, held, stands)
			}
		})
	}
}
