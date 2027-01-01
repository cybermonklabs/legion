//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func uploadBaseHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	return handler, database
}

func TestUploadReplacingADocumentTakesTheBaseItNames(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	base := apitest.UploadBase(t, handler, artifactID)
	before := apitest.UploadedVersionCount(t, database, artifactID)
	replaced := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n", "precondition": base,
	})
	if replaced.Code != http.StatusCreated {
		t.Fatalf("upload naming the live base = %d (want 201) sending %q, body=%s", replaced.Code, base["document"], replaced.Body.String())
	}
	version := apitest.DecodeBody[struct {
		Version model.Version `json:"version"`
	}](t, replaced).Version
	if version.Number != 2 {
		t.Fatalf("upload naming the live base wrote version %d, want 2", version.Number)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != before+1 {
		t.Fatalf("upload naming the live base left %d versions, want %d", after, before+1)
	}
	if read := apitest.ReadDocumentPrecondition(t, handler, artifactID); read.Markdown != "# Notes\n\nafter\n" {
		t.Fatalf("document after the upload = %q, want the uploaded text", read.Markdown)
	}
}

func TestMultipartUploadNamesItsBaseInItsForm(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v2/issues/" + issue.Key + "/artifacts"
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

	malformed := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": "not json"},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if code, _ := testserver.RefusalOf(t, malformed); malformed.Code != http.StatusBadRequest || !strings.Contains(malformed.Body.String(), "precondition") {
		t.Fatalf("multipart upload whose base is not JSON = %d %q, want 400 naming the precondition field: %s", malformed.Code, code, malformed.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused multipart upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}

	replaced := apitest.MultipartRequest(t, handler, target,
		map[string]string{"name": "notes.md", "precondition": apitest.UploadBaseField(t, handler, artifactID)},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("multipart upload naming the live base = %d (want 201), body=%s", replaced.Code, replaced.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("multipart upload naming the live base left %d versions, want %d", after, versionsBefore+1)
	}
}

func TestAMemberNeitherUploadShapeDeclaresIsIgnoredAndAMisspelledTokenIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v2/issues/" + issue.Key + "/artifacts"

	base := apitest.UploadBase(t, handler, artifactID)
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)
	strayBase := fmt.Sprintf(`{"document":%q,"blocks_":[]}`, base["document"])
	taken := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": strayBase},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if taken.Code != http.StatusCreated {
		t.Fatalf("multipart base holding a member it does not name = %d, want 201: %s", taken.Code, taken.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the taken multipart upload wrote: %d versions, want %d", after, versionsBefore+1)
	}

	body := apitest.UploadBase(t, handler, artifactID)
	versionsBefore = apitest.UploadedVersionCount(t, database, artifactID)
	stored := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nagain\n",
		"precondition": map[string]any{"document": body["document"], "blocks_": []any{}},
	})
	if stored.Code != http.StatusCreated {
		t.Fatalf("a JSON body whose base holds a member it does not name = %d, want 201: %s", stored.Code, stored.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the taken JSON upload wrote: %d versions, want %d", after, versionsBefore+1)
	}

	misspelled := apitest.UploadBase(t, handler, artifactID)
	versionsBefore = apitest.UploadedVersionCount(t, database, artifactID)
	strayKey := fmt.Sprintf(`{"document_":%q}`, misspelled["document"])
	refusedForm := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": strayKey},
		"notes.md", "text/markdown", []byte("# Notes\n\nnever\n"), "alice")
	if code, text := testserver.RefusalOf(t, refusedForm); refusedForm.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("multipart base naming no token = %d %q %q, want 400 INVALID_PRECONDITION: %s",
			refusedForm.Code, code, text, refusedForm.Body.String())
	}
	refusedBody := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nnever\n",
		"precondition": map[string]any{"document_": misspelled["document"]},
	})
	if code, text := testserver.RefusalOf(t, refusedBody); refusedBody.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("a JSON base naming no token = %d %q %q, want 400 INVALID_PRECONDITION: %s",
			refusedBody.Code, code, text, refusedBody.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("a refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
}

func TestUploadNamingABaseBehindTheDocumentIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	stale := apitest.UploadBase(t, handler, artifactID)
	if first := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nfirst\n", "precondition": stale,
	}); first.Code != http.StatusCreated {
		t.Fatalf("the upload that moves the document on = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	current := apitest.ReadDocumentPrecondition(t, handler, artifactID)
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

	refused := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nsecond\n", "precondition": stale,
	})
	if refused.Code != http.StatusConflict {
		t.Fatalf("upload naming a base behind the document = %d (want 409) sending %q, body=%s", refused.Code, stale["document"], refused.Body.String())
	}
	conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
	if conflict.Code != "PRECONDITION_FAILED" {
		t.Fatalf("upload naming a stale base answered code %q, want PRECONDITION_FAILED: %s", conflict.Code, refused.Body.String())
	}
	if conflict.Current.Document != current.Token {
		t.Fatalf("the refusal's current.document = %q, want the token the document has now, %q (it was sent %q)",
			conflict.Current.Document, current.Token, stale["document"])
	}
	if conflict.Current.Version == nil || *conflict.Current.Version != versionsBefore {
		t.Fatalf("the refusal's current.version = %v, want the document's version %d: %s", conflict.Current.Version, versionsBefore, refused.Body.String())
	}
	if len(conflict.Mismatches) != 1 || conflict.Mismatches[0].Scope != "document" ||
		conflict.Mismatches[0].Expected != stale["document"] ||
		conflict.Mismatches[0].Current == nil || *conflict.Mismatches[0].Current != current.Token {
		t.Fatalf("the refusal's mismatches = %#v, want one document mismatch of %q against %q", conflict.Mismatches, stale["document"], current.Token)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
	if read := apitest.ReadDocumentPrecondition(t, handler, artifactID); read.Markdown != current.Markdown || read.Token != current.Token {
		t.Fatalf("document after the refused upload = %q (%s), want it as it was, %q (%s)", read.Markdown, read.Token, current.Markdown, current.Token)
	}
}

func uploadFromClient(t *testing.T, handler http.Handler, issueKey string, body map[string]any, form map[string]string, content string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if form == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		request = httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issueKey+"/artifacts", bytes.NewReader(encoded))
		request.Header.Set("Content-Type", "application/json")
	} else {
		encoded, bodyType, err := apitest.MultipartUpload(form, form["name"], "text/markdown", []byte(content))
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		request = httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+issueKey+"/artifacts", encoded)
		request.Header.Set("Content-Type", bodyType)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestUploadReplacingADocumentWithNoTokenIsTakenCountedAndLogged(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Metrics: registry})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 0"; sample != want {
		t.Fatalf("after a first upload the counter reads %q, want %q: no replacement counted", sample, want)
	}

	for _, upload := range []struct {
		shape, markdown string
		form            map[string]string
	}{
		{shape: "inline", markdown: "# Notes\n\ninline\n"},
		{shape: "multipart", markdown: "# Notes\n\nform\n", form: map[string]string{"name": "notes.md"}},
	} {
		versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)
		answer := uploadFromClient(t, handler, issue.Key,
			map[string]any{"name": "notes.md", "content": upload.markdown}, upload.form, upload.markdown)
		if answer.Code != http.StatusCreated {
			t.Fatalf("the %s replacement naming no token = %d (want 201), body=%s", upload.shape, answer.Code, answer.Body.String())
		}
		if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
			t.Fatalf("the %s replacement naming no token left %d versions, want %d", upload.shape, after, versionsBefore+1)
		}
		if read := apitest.ReadDocumentPrecondition(t, handler, artifactID); read.Markdown != upload.markdown {
			t.Fatalf("the document after the %s replacement naming no token = %q, want %q", upload.shape, read.Markdown, upload.markdown)
		}
	}

	guarded := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nguarded\n", "precondition": apitest.UploadBase(t, handler, artifactID),
	})
	if guarded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming the live token = %d (want 201), body=%s", guarded.Code, guarded.Body.String())
	}

	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 2"; sample != want {
		t.Fatalf("the counter reads %q, want %q: the two replacements naming no token, and not the one naming a token", sample, want)
	}
}

func TestFirstUploadOfANameNoArtifactHoldsNeedsNoToken(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)

	created := apitest.PostUpload(t, handler, issue.Key, map[string]any{"name": "fresh.md", "content": "# Fresh\n"})
	if created.Code != http.StatusCreated {
		t.Fatalf("first upload of a name no artifact holds = %d (want 201), body=%s", created.Code, created.Body.String())
	}
	upload := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, created)
	if upload.Version.Number != 1 {
		t.Fatalf("first upload wrote version %d, want 1", upload.Version.Number)
	}
	if read := apitest.ReadDocumentPrecondition(t, handler, upload.Artifact.ID); read.Markdown != "# Fresh\n" {
		t.Fatalf("the created document = %q, want the uploaded text", read.Markdown)
	}
}

func TestFirstUploadNamingABaseIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)

	refused := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "fresh.md", "content": "# Fresh\n",
		"precondition": map[string]string{"document": "sha256:" + strings.Repeat("a", 64)},
	})
	if refused.Code != http.StatusConflict {
		t.Fatalf("a first upload naming a base = %d (want 409), body=%s", refused.Code, refused.Body.String())
	}
	conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
	if conflict.Code != "PRECONDITION_FAILED" {
		t.Fatalf("the refusal's code = %q, want PRECONDITION_FAILED: %s", conflict.Code, refused.Body.String())
	}
	if !strings.Contains(conflict.Error, "has no token for an upload to name: send it again naming no token") {
		t.Fatalf("the refusal reads %q, want it to say the name has no token for an upload to name and to ask for one naming none", conflict.Error)
	}
	if strings.Contains(conflict.Error, "dispatch doc-read") {
		t.Fatalf("the refusal reads %q, want it not to send the caller after a token no document has", conflict.Error)
	}
	if strings.Contains(refused.Body.String(), `"current"`) || strings.Contains(refused.Body.String(), `"mismatches"`) {
		t.Fatalf("the refusal body = %s, want neither a current token nor a mismatch: this owner holds no document under the name", refused.Body.String())
	}
	var artifacts int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifacts where issue_key = $1`, issue.Key).Scan(&artifacts); err != nil {
		t.Fatalf("count the issue's artifacts: %v", err)
	}
	if artifacts != 1 {
		t.Fatalf("the issue holds %d artifacts after the refused first upload, want only the spec it was created with", artifacts)
	}
}

func TestFileUploadNeedsNoBase(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	path := "/api/v2/issues/" + issue.Key + "/artifacts"
	fields := map[string]string{"name": "diagram.png"}

	created := apitest.MultipartRequest(t, handler, path, fields, "diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nfirst"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("first upload of the file = %d (want 201), body=%s", created.Code, created.Body.String())
	}
	replaced := apitest.MultipartRequest(t, handler, path, fields, "diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nsecond"), "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("a file replaced naming no base = %d (want 201), body=%s", replaced.Code, replaced.Body.String())
	}
	if version := apitest.DecodeBody[struct {
		Version model.Version `json:"version"`
	}](t, replaced).Version; version.Number != 2 {
		t.Fatalf("the replacing file upload wrote version %d, want 2", version.Number)
	}
}

func TestUploadNamingBlocksAsItsBaseIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	blocks := apitest.ReadDocumentPreconditionBlocks(t, handler, artifactID)
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

	refused := apitest.PostUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n",
		"precondition": map[string]any{"blocks": []map[string]string{{"id": blocks[0].ID, "token": blocks[0].Token}}},
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("upload naming a blocks base = %d (want 400) sending block %q, body=%s", refused.Code, blocks[0].ID, refused.Body.String())
	}
	code, _ := testserver.RefusalOf(t, refused)
	if code != "INVALID_PRECONDITION" {
		t.Fatalf("upload naming a blocks base answered code %q, want INVALID_PRECONDITION: %s", code, refused.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
}

func TestRepeatedUploadUnderOneKeyIsAnsweredByItsFirstCall(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	body := map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n", "precondition": apitest.UploadBase(t, handler, artifactID),
	}
	target := "/api/v2/issues/" + issue.Key + "/artifacts"
	first := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "upload-notes-2")
	if first.Code != http.StatusCreated {
		t.Fatalf("the keyed upload = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	versionsAfterFirst := apitest.UploadedVersionCount(t, database, artifactID)

	repeat := apitest.KeyedRequest(t, handler, http.MethodPost, target, body, "alice", "upload-notes-2")
	if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
		t.Fatalf("the repeat under the same key = %d (replayed %t), want the first call's stored 201, body=%s",
			repeat.Code, apitest.Replayed(repeat), repeat.Body.String())
	}
	if repeat.Body.String() != first.Body.String() {
		t.Fatalf("the repeat answered %s, want the first call's own answer %s", repeat.Body.String(), first.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsAfterFirst {
		t.Fatalf("the repeat wrote: %d versions, want the %d its first call left", after, versionsAfterFirst)
	}
}

func projectUploadBaseHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database := uploadBaseHandler(t)
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project the documents belong to: status=%d body=%s", created.Code, created.Body.String())
	}
	return handler, database
}

func TestUploadReplacingAProjectDocumentHoldsTheBaseItNames(t *testing.T) {
	t.Parallel()
	const target = "/api/v2/projects/TEST/artifacts"
	for _, test := range []struct {
		name   string
		upload func(t *testing.T, handler http.Handler, base map[string]string, content string) *httptest.ResponseRecorder
	}{
		{
			name: "the JSON body",
			upload: func(t *testing.T, handler http.Handler, base map[string]string, content string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{
					"name": "notes.md", "content": content, "precondition": base,
				}, "alice")
			},
		},
		{
			name: "the multipart form",
			upload: func(t *testing.T, handler http.Handler, base map[string]string, content string) *httptest.ResponseRecorder {
				t.Helper()
				encoded, err := json.Marshal(base)
				if err != nil {
					t.Fatalf("encode the upload's base: %v", err)
				}
				return apitest.MultipartRequest(t, handler, target,
					map[string]string{"name": "notes.md", "precondition": string(encoded)},
					"notes.md", "text/markdown", []byte(content), "alice")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database := projectUploadBaseHandler(t)
			artifactID := testserver.CreateProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n\nbefore\n").ID

			base := apitest.UploadBase(t, handler, artifactID)
			replaced := test.upload(t, handler, base, "# Notes\n\nfirst\n")
			if replaced.Code != http.StatusCreated {
				t.Fatalf("project upload naming the live base = %d (want 201) sending %q, body=%s", replaced.Code, base["document"], replaced.Body.String())
			}
			current := apitest.ReadDocumentPrecondition(t, handler, artifactID)
			if current.Markdown != "# Notes\n\nfirst\n" {
				t.Fatalf("the project document after the upload reads %q, want the text it named its base for", current.Markdown)
			}
			versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

			refused := test.upload(t, handler, base, "# Notes\n\nsecond\n")
			if refused.Code != http.StatusConflict {
				t.Fatalf("project upload naming a base behind the document = %d (want 409) sending %q, body=%s", refused.Code, base["document"], refused.Body.String())
			}
			conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
			if conflict.Code != "PRECONDITION_FAILED" {
				t.Fatalf("the project upload's refusal answered code %q, want PRECONDITION_FAILED: %s", conflict.Code, refused.Body.String())
			}
			if conflict.Current.Document != current.Token {
				t.Fatalf("the refusal's current.document = %q, want the token the project document has now, %q (it was sent %q)",
					conflict.Current.Document, current.Token, base["document"])
			}
			if conflict.Current.Version == nil || *conflict.Current.Version != versionsBefore {
				t.Fatalf("the refusal's current.version = %v, want the project document's version %d: %s", conflict.Current.Version, versionsBefore, refused.Body.String())
			}
			if len(conflict.Mismatches) != 1 || conflict.Mismatches[0].Scope != "document" ||
				conflict.Mismatches[0].Expected != base["document"] ||
				conflict.Mismatches[0].Current == nil || *conflict.Mismatches[0].Current != current.Token {
				t.Fatalf("the refusal's mismatches = %#v, want one document mismatch of %q against %q", conflict.Mismatches, base["document"], current.Token)
			}
			if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
				t.Fatalf("the refused project upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
			}
			if read := apitest.ReadDocumentPrecondition(t, handler, artifactID); read.Markdown != current.Markdown || read.Token != current.Token {
				t.Fatalf("the project document after the refused upload = %q (%s), want it as it was, %q (%s)", read.Markdown, read.Token, current.Markdown, current.Token)
			}
		})
	}
}

func TestConcurrentUploadsOfOneBaseLandTheFirstAndRefuseTheSecond(t *testing.T) {
	t.Parallel()
	f := testserver.NewUploadRaceFixture(t)
	base := apitest.UploadBase(t, f.Handler, f.Document.ID)
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)

	f.Persistence.HoldNextAppend()
	firsts := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firsts <- f.Request(ctx, http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]any{
			"name": f.Document.Name, "content": "before\n\nfirst", "precondition": base,
		})
	}()
	f.Persistence.WaitHeld(t)
	seconds := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		seconds <- f.Request(ctx, http.MethodPost, "/api/v2/projects/TEST/artifacts", map[string]any{
			"name": f.Document.Name, "content": "before\n\nsecond", "precondition": base,
		})
	}()
	if response, early := storetest.AwaitWriterInMemory(t, f.Database, "the second upload of the base", seconds); early {
		t.Fatalf("the second upload answered while the first was held: status=%d body=%s", response.Code, response.Body.String())
	}
	f.Persistence.Release()

	first := apitest.AwaitWithin(t, firsts, cancel, "the first upload of the base")
	second := apitest.AwaitWithin(t, seconds, cancel, "the second upload of the base")
	if first.Code != http.StatusCreated {
		t.Fatalf("the first upload of the base = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("the second upload of the same base = %d (want 409) sending %q, body=%s", second.Code, base["document"], second.Body.String())
	}
	conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, second)
	current := apitest.ReadDocumentPrecondition(t, f.Handler, f.Document.ID)
	if conflict.Code != "PRECONDITION_FAILED" || conflict.Current.Document != current.Token {
		t.Fatalf("the second upload's refusal = %q on %q, want PRECONDITION_FAILED on the token the first upload left, %q: %s",
			conflict.Code, conflict.Current.Document, current.Token, second.Body.String())
	}
	if current.Markdown != "before\n\nfirst\n" {
		t.Fatalf("the document after the race reads %q, want the first upload's text, which the second must not have replaced", current.Markdown)
	}
	if versions := apitest.UploadedVersionCount(t, f.Database, f.Document.ID); versions != 2 {
		t.Fatalf("the document holds %d versions after the race, want the 2 the seed and the first upload wrote", versions)
	}
}
