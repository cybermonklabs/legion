package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// The stored-version hook stores a source's markdown byte for byte as the spec's next version,
// which GET /api/v1/artifacts/{id}/versions/{number} answers as stored, as JSON and as a download:
// a task box inside a heading (`- # [x] words`), a source of CRLF line ends, and a source an
// upload refuses, a line only the browser editor's parser reads as a block of HTML before a task
// list. Each seed adds exactly one version. A counted seed records the issue's task count at it
// from the tree it seeds from, here the markdown's rendering (pmdoc.ParseRendering); the source
// an upload refuses renders no tree, so a counted seed of it is refused, 400 INVALID_BODY, and
// stores nothing, and it is seeded uncounted, which clears the issue's count.
func TestTheStoredVersionHookStoresTheExactMarkdown(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "TEST", "Stored versions", "- [ ] one\n")
	spec := issue.PrimaryArtifactID
	awaitSettled(t, database, spec)
	const refusedSource = "<div\tclass=\"note\">x</div>\n\n- [x] one\n- [ ] two\n"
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

// Under "task_progress": "uncounted" the hook stores the markdown byte for byte and counts
// nothing: the issue reads no task count, its stored count names no version, and its stamp still
// names the version the issue was created with. A task_progress the hook does not take is 400
// INVALID_BODY and stores nothing.
func TestTheStoredVersionHookLeavesAnUncountedVersionUncounted(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "TEST", "Uncounted versions", "- [ ] one\n")
	spec := issue.PrimaryArtifactID
	awaitSettled(t, database, spec)
	const source = "- # [x] words\n"
	number := seedStoredVersionThroughHook(t, handler, spec, map[string]any{"markdown": source, "task_progress": "uncounted"})
	if number != 2 {
		t.Fatalf("the hook answered version %d, want 2, the one after the spec's first", number)
	}
	if markdown := hookVersionMarkdown(t, database, spec, number); markdown != source {
		t.Fatalf("version %d stores %q, want %q byte for byte", number, markdown, source)
	}
	if counted := hookTasksVersion(t, database, issue.Key); counted != -1 {
		t.Fatalf("the issue's task count names version %d after the uncounted seed, want none", counted)
	}
	wantNull(t, "the uncounted version's tasks", progressOf(t, handler, issue.Key).Tasks)
	var stamped int
	if err := database.Pool.QueryRow(context.Background(),
		`select counted_version from issue_task_progress_rules where issue_key = $1`, issue.Key).Scan(&stamped); err != nil || stamped != 1 {
		t.Fatalf("the issue's stamp names version %d (%v) after the uncounted seed, want version 1, which its creation counted", stamped, err)
	}

	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/_test/stored-version",
		map[string]any{"markdown": source, "task_progress": "later"}, "alice")
	if refused.Code != http.StatusBadRequest || decodeBody[refusedAnswer](t, refused).Code != "INVALID_BODY" {
		t.Fatalf("a task_progress the hook does not take answered %d %s, want 400 INVALID_BODY", refused.Code, refused.Body.String())
	}
	if versions := hookVersionCount(t, database, spec); versions != 2 {
		t.Fatalf("the spec holds %d versions after the refusal, want the 2 it held", versions)
	}
}

// With a browser's whole Yjs state beside the markdown, the hook writes that tree into an empty
// document's live tree before the version: the stored tree reads back as the browser's, block ids
// included, once the hook answers and once the settlement its append left owed has run, and the
// document holds exactly one more version, the source's markdown. A document whose live tree
// holds content is refused 409 PRECONDITION_FAILED rather than merged into, and a tree outside the
// schema 400 INVALID_BODY; neither stores a version or changes the stored tree.
func TestTheStoredVersionHookSeedsABrowsersTreeIntoAnEmptyDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	issue := createInteractionIssue(t, handler, "TEST", "Seeded trees", "Spec.\n")
	const source = "- [x] <!-- -->\n  # Heading CHARLIE\n"
	parsed, err := pmdoc.Parse(source)
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	update, want := browserStateOf(t, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		return pmdoc.Update(transaction, fragment, parsed)
	})

	empty := createIssueDocument(t, handler, issue.Key, "drawing.md", "").ID
	number := seedStoredVersionThroughHook(t, handler, empty, map[string]any{"markdown": source, "yjs_update_v1_b64": update})
	if number != 2 {
		t.Fatalf("the hook answered version %d, want 2, the one after the empty document's first", number)
	}
	if markdown := hookVersionMarkdown(t, database, empty, 2); markdown != source {
		t.Fatalf("version 2 stores %q, want %q byte for byte", markdown, source)
	}
	requireHookTree(t, database, empty, want, "once the hook answered")
	awaitSettled(t, database, empty)
	if versions := hookVersionCount(t, database, empty); versions != 2 {
		t.Fatalf("the document holds %d versions once its settlement ran, want the 2 it held after the seed", versions)
	}
	requireHookTree(t, database, empty, want, "once the owed settlement ran")

	full := createIssueDocument(t, handler, issue.Key, "notes.md", "Already here.\n").ID
	invalid, _ := browserStateOf(t, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		// A callout holding no block, which the schema's "block+" refuses.
		fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("callout"))
		return nil
	})
	untouched := createIssueDocument(t, handler, issue.Key, "untouched.md", "").ID
	for _, refusal := range []struct {
		name, document, code string
		status               int
		update               []byte
	}{
		{name: "a document holding content", document: full, update: update, status: http.StatusConflict, code: "PRECONDITION_FAILED"},
		{name: "a tree outside the schema", document: untouched, update: invalid, status: http.StatusBadRequest, code: "INVALID_BODY"},
	} {
		awaitSettled(t, database, refusal.document)
		stored, err := docs.StoredTreeForTest(ctx, database, refusal.document)
		if err != nil {
			t.Fatalf("%s: read the stored tree before the hook: %v", refusal.name, err)
		}
		answer := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+refusal.document+"/_test/stored-version",
			map[string]any{"markdown": source, "yjs_update_v1_b64": refusal.update}, "alice")
		if answer.Code != refusal.status || decodeBody[refusedAnswer](t, answer).Code != refusal.code {
			t.Fatalf("%s: the hook answered %d %s, want %d %s", refusal.name, answer.Code, answer.Body.String(), refusal.status, refusal.code)
		}
		if versions := hookVersionCount(t, database, refusal.document); versions != 1 {
			t.Fatalf("%s: the document holds %d versions after the refusal, want the 1 it had", refusal.name, versions)
		}
		requireHookTree(t, database, refusal.document, stored, "after the refusal")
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

// browserStateOf is the whole state of a document a client wrote with write, as one Yjs V1 update,
// and that document's tree, read as a room reads one (nil for a tree outside the schema).
func browserStateOf(t *testing.T, write func(*crdt.Transaction, *crdt.YXmlFragment) error) ([]byte, *pmdoc.Node) {
	t.Helper()
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	if err := doc.TransactE(func(transaction *crdt.Transaction) error { return write(transaction, fragment) }); err != nil {
		t.Fatalf("write the browser's document: %v", err)
	}
	tree, _ := pmdoc.Read(fragment)
	return crdt.EncodeStateAsUpdateV1(doc, nil), tree
}

// requireHookTree fails t unless document's stored tree is want, block ids included.
func requireHookTree(t *testing.T, database *store.Store, document string, want *pmdoc.Node, when string) {
	t.Helper()
	got, err := docs.StoredTreeForTest(context.Background(), database, document)
	if err != nil {
		t.Fatalf("read the stored tree %s: %v", when, err)
	}
	if !got.EqualWithBlockIDs(want) {
		gotJSON, _ := got.JSON()
		wantJSON, _ := want.JSON()
		t.Fatalf("the stored tree %s is\n%s\nwant\n%s", when, gotJSON, wantJSON)
	}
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

// hookTasksVersion is the version the issue's stored task count names, -1 for none.
func hookTasksVersion(t *testing.T, database *store.Store, issueKey string) int {
	t.Helper()
	var version int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(tasks_version, -1) from issues where key = $1
	`, issueKey).Scan(&version); err != nil {
		t.Fatalf("read the task count of %s: %v", issueKey, err)
	}
	return version
}
