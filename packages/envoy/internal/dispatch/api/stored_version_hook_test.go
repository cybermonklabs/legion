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

<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
// The stored-version hook stores a source's markdown byte for byte as the spec's next version,
// which GET /api/v1/artifacts/{id}/versions/{number} answers as stored, as JSON and as a download:
// a task box inside a heading (`- # [x] words`), a source of CRLF line ends, and a source an
// upload refuses, a block of HTML before a task list. Each seed adds exactly one version. A
// counted seed records the issue's task count at it from the tree it seeds from, here the
// markdown's rendering (pmdoc.ParseRendering); the source an upload refuses renders no tree, so a
// counted seed of it is refused, 400 INVALID_BODY, and stores nothing, and it is seeded uncounted,
// which clears the issue's count.
func TestTheStoredVersionHookStoresTheExactMarkdown(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "TEST", "Stored versions", "- [ ] one\n")
	spec := issue.PrimaryArtifactID
	awaitSettled(t, database, spec)
	const refusedSource = "<div>\nx\n</div>\n\n- [x] one\n- [ ] two\n"
	if refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "refused.md", "content": refusedSource,
	}, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("an upload of %q answered %d %s, want the writer's 400", refusedSource, refused.Code, refused.Body.String())
	}
	for _, source := range []struct {
		name, markdown string
		// counted is the done and total the source's task items give, nil where the test leaves
		// the counting rule to the counter's own tests.
		counted *[2]int
		// uncounted seeds the source "uncounted": a source with no tree to count.
		uncounted bool
	}{
		{name: "a task box inside a heading", markdown: "- # [x] words\n"},
		{name: "CRLF line ends", markdown: "- [x] a\r\n- [ ] b\r\n- [x] c\r\n", counted: &[2]int{2, 3}},
		{name: "a source an upload refuses", markdown: refusedSource, uncounted: true},
	} {
		before := hookVersionCount(t, database, spec)
		body := map[string]any{"markdown": source.markdown}
		if source.uncounted {
			refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/_test/stored-version", body, "alice")
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"INVALID_BODY"`) {
				t.Fatalf("%s: a counted seed answered %d %s, want 400 INVALID_BODY: it renders no tree to count", source.name, refused.Code, refused.Body.String())
			}
			if versions := hookVersionCount(t, database, spec); versions != before {
				t.Fatalf("%s: the refused counted seed left %d versions, want the %d before it", source.name, versions, before)
			}
			body["task_progress"] = "uncounted"
		}
		number := seedStoredVersionThroughHook(t, handler, spec, body)
		if number != before+1 {
			t.Fatalf("%s: the hook answered version %d, want %d, the one after the spec's latest", source.name, number, before+1)
		}
		if versions := hookVersionCount(t, database, spec); versions != before+1 {
			t.Fatalf("%s: the spec holds %d versions, want %d, one more than before", source.name, versions, before+1)
		}
		path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", spec, number)
		read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s", source.name, path, read.Code, read.Body.String())
		}
		if markdown := decodeBody[artifactVersionText](t, read).Markdown; markdown != source.markdown {
			t.Fatalf("%s: GET %s reads %q, want %q byte for byte", source.name, path, markdown, source.markdown)
		}
		download := dispatchRequest(t, handler, http.MethodGet, path+"?download=true", nil, "alice")
		if download.Code != http.StatusOK || download.Body.String() != source.markdown {
			t.Fatalf("%s: GET %s?download=true answered %d %q, want 200 %q", source.name, path, download.Code, download.Body.String(), source.markdown)
		}
		want := number
		if source.uncounted {
			want = -1
		}
		if counted := hookTasksVersion(t, database, issue.Key); counted != want {
			t.Fatalf("%s: the issue's task count names version %d, want %d", source.name, counted, want)
		}
		if source.counted != nil {
			wantCount(t, source.name+": the issue's tasks", progressOf(t, handler, issue.Key).Tasks, source.counted[0], source.counted[1])
		}
	}
}

// seedStoredVersionThroughHook posts body to the stored-version hook of document as alice,
// requires 200, and answers the number of the version the hook wrote.
=======
// The stored-version hook stores a source's markdown byte for byte as the spec's next version,
// which GET /api/v1/artifacts/{id}/versions/{number} answers as stored, as JSON and as a download:
// a task box inside a heading (`- # [x] words`), a source of CRLF line ends, and a source an
// upload refuses, a block of HTML before a task list. Each seed adds exactly one version.
// Uncounted seeds keep the bytes and clear the issue's count regardless of the parser's
// HTML policy. A source nested beyond the task reader's bound cannot be counted; the
// counted request must return 400 INVALID_BODY without storing a version.
func TestTheStoredVersionHookStoresTheExactMarkdown(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "TEST", "Stored versions", "- [ ] one\n")
	spec := issue.PrimaryArtifactID
	awaitSettled(t, database, spec)
	const refusedSource = "<div>\nx\n</div>\n\n- [x] one\n- [ ] two\n"
	if refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "refused.md", "content": refusedSource,
	}, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("an upload of %q answered %d %s, want the writer's 400", refusedSource, refused.Code, refused.Body.String())
	}
	deep := strings.Repeat("> ", 200) + "- [x] deep\n"
	for _, source := range []struct {
		name, markdown string
		// counted is the done and total the source's task items give, nil where the test leaves
		// the counting rule to the counter's own tests.
		counted     *[2]int
		uncounted   bool
		rejectCount bool
	}{
		{name: "a task box inside a heading", markdown: "- # [x] words\n"},
		{name: "CRLF line ends", markdown: "- [x] a\r\n- [ ] b\r\n- [x] c\r\n", counted: &[2]int{2, 3}},
		{name: "a source an upload refuses", markdown: refusedSource, uncounted: true},
		{name: "a source nested past the task reader's bound", markdown: deep, uncounted: true, rejectCount: true},
	} {
		before := hookVersionCount(t, database, spec)
		body := map[string]any{"markdown": source.markdown}
		if source.rejectCount {
			refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/_test/stored-version", body, "alice")
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"INVALID_BODY"`) {
				t.Fatalf("%s: a counted seed answered %d %s, want 400 INVALID_BODY from the task reader", source.name, refused.Code, refused.Body.String())
			}
			if versions := hookVersionCount(t, database, spec); versions != before {
				t.Fatalf("%s: the refused counted seed left %d versions, want the %d before it", source.name, versions, before)
			}
		}
		if source.uncounted {
			body["task_progress"] = "uncounted"
		}
		number := seedStoredVersionThroughHook(t, handler, spec, body)
		if number != before+1 {
			t.Fatalf("%s: the hook answered version %d, want %d, the one after the spec's latest", source.name, number, before+1)
		}
		if versions := hookVersionCount(t, database, spec); versions != before+1 {
			t.Fatalf("%s: the spec holds %d versions, want %d, one more than before", source.name, versions, before+1)
		}
		path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", spec, number)
		read := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("%s: GET %s answered %d %s", source.name, path, read.Code, read.Body.String())
		}
		if markdown := decodeBody[artifactVersionText](t, read).Markdown; markdown != source.markdown {
			t.Fatalf("%s: GET %s reads %q, want %q byte for byte", source.name, path, markdown, source.markdown)
		}
		download := dispatchRequest(t, handler, http.MethodGet, path+"?download=true", nil, "alice")
		if download.Code != http.StatusOK || download.Body.String() != source.markdown {
			t.Fatalf("%s: GET %s?download=true answered %d %q, want 200 %q", source.name, path, download.Code, download.Body.String(), source.markdown)
		}
		want := number
		if source.uncounted {
			want = -1
		}
		if counted := hookTasksVersion(t, database, issue.Key); counted != want {
			t.Fatalf("%s: the issue's task count names version %d, want %d", source.name, counted, want)
		}
		if source.counted != nil {
			wantCount(t, source.name+": the issue's tasks", progressOf(t, handler, issue.Key).Tasks, source.counted[0], source.counted[1])
		}
	}
}

// seedStoredVersionThroughHook posts body to the stored-version hook of document as alice,
// requires 200, and answers the number of the version the hook wrote.
>>>>>>> f18118e6
func seedStoredVersionThroughHook(t *testing.T, handler http.Handler, document string, body map[string]any) int {
	t.Helper()
	answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/stored-version", body, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("the stored-version hook answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	return decodeBody[storedVersionAnswer](t, answer).Version.Number
}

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
