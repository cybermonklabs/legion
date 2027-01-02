//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

func listedFilesPath(session string) string {
	return "/api/v2/agents/" + session + "/artifacts"
}

func TestAnAgentsConversationListsItsFilesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	const other = "01a1058e-f14f-7684-87eb-3dc885955552"
	upload := func(session, name, contentType string, content []byte) {
		t.Helper()
		response := apitest.MultipartRequest(t, handler, listedFilesPath(session), map[string]string{"name": name},
			name, contentType, content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s to %s: status=%d body=%s", name, session, response.Code, response.Body.String())
		}
	}
	upload(apitest.AgentSession, "shot.png", "image/png", apitest.PngBytes("first"))
	upload(apitest.AgentSession, "notes.txt", "text/plain", []byte("plain"))
	upload(apitest.AgentSession, "shot.png", "image/png", apitest.PngBytes("second"))
	upload(other, "theirs.png", "image/png", apitest.PngBytes("theirs"))

	list := func(session string) []documentkit.ArtifactV2 {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, listedFilesPath(session)+"?sort=-created_at", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.Page[documentkit.ArtifactV2]](t, response).Items
	}

	type listed struct {
		slug, name, kind string
		versions         int
	}
	for session, want := range map[string][]listed{
		apitest.AgentSession: {{"notes-txt", "notes.txt", "file", 1}, {"shot-png", "shot.png", "image", 2}},
		other:                {{"theirs-png", "theirs.png", "image", 1}},
	} {
		got := list(session)
		if len(got) != len(want) {
			t.Fatalf("%s lists %d files, want %d: %+v", session, len(got), len(want), got)
		}
		for index, artifact := range got {
			expected := want[index]
			if artifact.Slug != expected.slug || artifact.Name != expected.name || artifact.Kind != expected.kind {
				t.Fatalf("%s's file %d = %s %q %s, want %s %q %s", session, index,
					artifact.Slug, artifact.Name, artifact.Kind, expected.slug, expected.name, expected.kind)
			}
			if artifact.SessionID == nil || *artifact.SessionID != session || artifact.IssueKey != nil ||
				artifact.RefKey != core.AgentOwnerKeyForTest(session)+"/"+expected.slug {
				t.Fatalf("%s's file %s is owned by session %v, issue %v, at %s; want the conversation alone",
					session, expected.slug, artifact.SessionID, artifact.IssueKey, artifact.RefKey)
			}
			if artifact.VersionCount != expected.versions || artifact.LatestVersion == nil || *artifact.LatestVersion != expected.versions {
				t.Fatalf("%s's file %s carries %d versions, the latest %v; want %d", session, expected.slug,
					artifact.VersionCount, artifact.LatestVersion, expected.versions)
			}
		}
	}

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, listedFilesPath("s-holds-nothing"), nil, "alice")
	if page := apitest.DecodeBody[core.Page[documentkit.ArtifactV2]](t, empty); empty.Code != http.StatusOK || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("a conversation with no file: status=%d body=%s, want 200 and an empty list", empty.Code, empty.Body.String())
	}
	invalid := apitest.DispatchRequest(t, handler, http.MethodGet, listedFilesPath("s%20one"), nil, "alice")
	if invalid.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, invalid).Code != "INVALID_SESSION_ID" {
		t.Fatalf("a session id holding a space: status=%d body=%s, want 400 INVALID_SESSION_ID",
			invalid.Code, invalid.Body.String())
	}
}

func TestTheListOfAnAgentsFilesTakesItsOrder(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	ids := map[string]string{}
	for _, name := range []string{"first.txt", "second.txt", "third.txt"} {
		response := apitest.MultipartRequest(t, handler, listedFilesPath(apitest.AgentSession), map[string]string{"name": name},
			name, "text/plain", []byte(name), "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
		}
		ids[name] = apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, response).Artifact.ID
	}
	path := listedFilesPath(apitest.AgentSession)
	oldestFirst := []string{ids["first.txt"], ids["second.txt"], ids["third.txt"]}
	newestFirst := []string{ids["third.txt"], ids["second.txt"], ids["first.txt"]}
	for query, want := range map[string][]string{
		"":                                   oldestFirst,
		"?sort=created_at":                   oldestFirst,
		"?sort=-created_at":                  newestFirst,
		"?sort=-created_at&limit=2&offset=1": {ids["second.txt"], ids["first.txt"]},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s", path, query, response.Code, response.Body.String())
		}
		var got []string
		for _, file := range apitest.DecodeBody[core.Page[documentkit.ArtifactV2]](t, response).Items {
			got = append(got, file.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("GET %s%s lists %v, want %v", path, query, got, want)
		}
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?sort=name", nil, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
		t.Errorf("a sort the list does not have: %d %s, want 400 %s", refused.Code, refused.Body.String(), apicode.InvalidQuery.Name())
	}
}

func TestAgentFileListAdmitsExactlyTheCallersTheConversationReadAdmits(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.SeedListedFile(t, rig.Database)
	expectSameCallersAsConversationRead(t, rig, "the file list", apitest.ListedSession, listedFilesPath(apitest.ListedSession))
}

func TestAgentFileListRefusesACallerTheConversationReadRefuses(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedListedFile(t, database)

	for name, token := range map[string]string{
		"the deployment's shared token":     "agent-token",
		"a person's token holding no scope": testserver.PersonalTokenHolding(t, database),
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{"/api/v1/agents/" + apitest.ListedSession + "/messages", listedFilesPath(apitest.ListedSession)} {
				request := httptest.NewRequest(http.MethodGet, path, nil)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if code := apicode.OAuthScopeRequired.V1Name(); response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != code {
					t.Fatalf("GET %s: status=%d body=%s, want 403 %s", path, response.Code, response.Body.String(), code)
				}
				if strings.Contains(response.Body.String(), apitest.ListedFile) {
					t.Fatalf("GET %s refused the caller and named the file: %s", path, response.Body.String())
				}
			}
		})
	}

	admitted := apitest.DispatchRequest(t, handler, http.MethodGet, listedFilesPath(apitest.ListedSession), nil, "alice")
	if admitted.Code != http.StatusOK {
		t.Fatalf("the person's browser: status=%d body=%s, want 200", admitted.Code, admitted.Body.String())
	}
	if got := apitest.DecodeBody[core.Page[documentkit.ArtifactV2]](t, admitted).Items; len(got) != 1 || got[0].Name != apitest.ListedFile {
		t.Fatalf("the person's browser is answered %+v, want %s alone", got, apitest.ListedFile)
	}
}
