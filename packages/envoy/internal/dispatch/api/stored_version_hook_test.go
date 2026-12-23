package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The stored-version hook is a route of the test hooks alone: without DISPATCH_TEST_HOOKS neither
// its /api/v1 path nor its /api/v2/_test path is mounted, and each answers 404; with them, a
// caller with no identity is refused 401. Either way the document keeps the one version it had,
// and the issue the count that version gave it.
func TestTheStoredVersionHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: hooks})
		issue := createInteractionIssue(t, handler, "TEST", "Stored versions", "- [ ] one\n")
		spec := issue.PrimaryArtifactID
		before := hookVersionMarkdown(t, database, spec, 1)
		body := map[string]any{"markdown": "- [x] one\n"}
		for _, path := range []string{
			"/api/v1/artifacts/" + spec + "/_test/stored-version",
			"/api/v2/_test/artifacts/" + spec + "/stored-version",
		} {
			if !hooks {
				if answer := dispatchRequest(t, handler, http.MethodPost, path, body, "alice"); answer.Code != http.StatusNotFound {
					t.Fatalf("without the test hooks, POST %s answered %d %s, want 404", path, answer.Code, answer.Body.String())
				}
				continue
			}
			if answer := dispatchRequest(t, handler, http.MethodPost, path, body, ""); answer.Code != http.StatusUnauthorized {
				t.Fatalf("with the test hooks, POST %s from a caller with no identity answered %d %s, want 401", path, answer.Code, answer.Body.String())
			}
		}
		if versions := hookVersionCount(t, database, spec); versions != 1 {
			t.Fatalf("test hooks %v: the spec holds %d versions, want the 1 it was created with", hooks, versions)
		}
		if after := hookVersionMarkdown(t, database, spec, 1); after != before {
			t.Fatalf("test hooks %v: the spec's version 1 reads %q, want %q as it was", hooks, after, before)
		}
		wantCount(t, fmt.Sprintf("test hooks %v: the spec's tasks", hooks), progressOf(t, handler, issue.Key).Tasks, 0, 1)
	}
}

// seedStoredVersionThroughHook posts body to the stored-version hook of document as alice,
// requires 200, and answers the number of the version the hook wrote.
func seedStoredVersionThroughHook(t *testing.T, handler http.Handler, document string, body map[string]any) int {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/stored-version", body, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("the stored-version hook answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	return decodeBody[storedVersionAnswer](t, answer).Version.Number
}

// hookVersionCount is how many versions document holds.
func hookVersionCount(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var versions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, document).Scan(&versions); err != nil {
		t.Fatalf("count the versions of %s: %v", document, err)
	}
	return versions
}

// hookVersionMarkdown is the markdown version number of document stores.
func hookVersionMarkdown(t *testing.T, database *store.Store, document string, number int) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 and number = $2
	`, document, number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d of %s: %v", number, document, err)
	}
	return markdown
}
