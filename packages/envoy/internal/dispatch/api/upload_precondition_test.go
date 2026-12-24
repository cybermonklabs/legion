package api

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

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func uploadBase(t *testing.T, handler http.Handler, artifactID string) map[string]string {
	t.Helper()
	return map[string]string{"document": readDocumentPrecondition(t, handler, artifactID).Token}
}

func encodeUploadBase(t *testing.T, base map[string]string) string {
	t.Helper()
	encoded, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("encode the token the upload replaces: %v", err)
	}
	return string(encoded)
}

func uploadBaseField(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	return encodeUploadBase(t, uploadBase(t, handler, artifactID))
}

func uploadBaseNamed(t *testing.T, handler http.Handler, ownerPath, name string) map[string]string {
	t.Helper()
	artifactID := artifactIDNamed(t, handler, ownerPath, name)
	if artifactID == "" {
		return nil
	}
	return uploadBase(t, handler, artifactID)
}

func artifactIDNamed(tb testing.TB, handler http.Handler, ownerPath, name string) string {
	tb.Helper()
	listed := dispatchRequest(tb, handler, http.MethodGet, ownerPath, nil, "alice")
	if listed.Code != http.StatusOK {
		tb.Fatalf("list %s: status=%d body=%s", ownerPath, listed.Code, listed.Body.String())
	}
	ofTheProject := strings.Contains(ownerPath, "/projects/")
	for _, artifact := range decodeBody[[]model.Artifact](tb, listed) {
		if ofTheProject == (artifact.IssueKey != nil) {
			continue
		}
		if artifact.Name == name || artifact.Slug == name {
			return artifact.ID
		}
	}
	return ""
}

func uploadBaseHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	return handler, database
}

type uploadPreconditionConflict struct {
	Error   string `json:"error"`
	Code    string `json:"code"`
	Current struct {
		Document string `json:"document"`
		Version  *int   `json:"version"`
	} `json:"current"`
	Mismatches []documentPreconditionMismatch `json:"mismatches"`
}

func uploadedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	_, versions, _ := documentMutationCounts(t, database, artifactID)
	return versions
}

func postUpload(t *testing.T, handler http.Handler, issueKey string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", body, "alice")
}

func seedUploadedDocument(t *testing.T, handler http.Handler, issueKey, name, markdown string) string {
	t.Helper()
	created := postUpload(t, handler, issueKey, map[string]any{"name": name, "content": markdown})
	if created.Code != http.StatusCreated {
		t.Fatalf("seed %s: status=%d want 201, body=%s", name, created.Code, created.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
}

func TestUploadReplacingADocumentTakesTheBaseItNames(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	base := uploadBase(t, handler, artifactID)
	before := uploadedVersionCount(t, database, artifactID)
	replaced := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n", "precondition": base,
	})
	if replaced.Code != http.StatusCreated {
		t.Fatalf("upload naming the live base = %d (want 201) sending %q, body=%s", replaced.Code, base["document"], replaced.Body.String())
	}
	version := decodeBody[struct {
		Version model.Version `json:"version"`
	}](t, replaced).Version
	if version.Number != 2 {
		t.Fatalf("upload naming the live base wrote version %d, want 2", version.Number)
	}
	if after := uploadedVersionCount(t, database, artifactID); after != before+1 {
		t.Fatalf("upload naming the live base left %d versions, want %d", after, before+1)
	}
	if read := readDocumentPrecondition(t, handler, artifactID); read.Markdown != "# Notes\n\nafter\n" {
		t.Fatalf("document after the upload = %q, want the uploaded text", read.Markdown)
	}
}

func TestMultipartUploadNamesItsBaseInItsForm(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	versionsBefore := uploadedVersionCount(t, database, artifactID)

	malformed := multipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": "not json"},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if code, _ := refusalOf(t, malformed); malformed.Code != http.StatusBadRequest || !strings.Contains(malformed.Body.String(), "precondition") {
		t.Fatalf("multipart upload whose base is not JSON = %d %q, want 400 naming the precondition field: %s", malformed.Code, code, malformed.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused multipart upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}

	replaced := multipartRequest(t, handler, target,
		map[string]string{"name": "notes.md", "precondition": uploadBaseField(t, handler, artifactID)},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("multipart upload naming the live base = %d (want 201), body=%s", replaced.Code, replaced.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("multipart upload naming the live base left %d versions, want %d", after, versionsBefore+1)
	}
}

func TestAMemberNeitherUploadShapeDeclaresIsIgnoredAndAMisspelledTokenIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v1/issues/" + issue.Key + "/artifacts"

	base := uploadBase(t, handler, artifactID)
	versionsBefore := uploadedVersionCount(t, database, artifactID)
	strayBase := fmt.Sprintf(`{"document":%q,"blocks_":[]}`, base["document"])
	taken := multipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": strayBase},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if taken.Code != http.StatusCreated {
		t.Fatalf("multipart base holding a member it does not name = %d, want 201: %s", taken.Code, taken.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the taken multipart upload wrote: %d versions, want %d", after, versionsBefore+1)
	}

	body := uploadBase(t, handler, artifactID)
	versionsBefore = uploadedVersionCount(t, database, artifactID)
	stored := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nagain\n",
		"precondition": map[string]any{"document": body["document"], "blocks_": []any{}},
	})
	if stored.Code != http.StatusCreated {
		t.Fatalf("a JSON body whose base holds a member it does not name = %d, want 201: %s", stored.Code, stored.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the taken JSON upload wrote: %d versions, want %d", after, versionsBefore+1)
	}

	misspelled := uploadBase(t, handler, artifactID)
	versionsBefore = uploadedVersionCount(t, database, artifactID)
	strayKey := fmt.Sprintf(`{"document_":%q}`, misspelled["document"])
	refusedForm := multipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": strayKey},
		"notes.md", "text/markdown", []byte("# Notes\n\nnever\n"), "alice")
	if code, text := refusalOf(t, refusedForm); refusedForm.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("multipart base naming no token = %d %q %q, want 400 INVALID_PRECONDITION: %s",
			refusedForm.Code, code, text, refusedForm.Body.String())
	}
	refusedBody := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nnever\n",
		"precondition": map[string]any{"document_": misspelled["document"]},
	})
	if code, text := refusalOf(t, refusedBody); refusedBody.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("a JSON base naming no token = %d %q %q, want 400 INVALID_PRECONDITION: %s",
			refusedBody.Code, code, text, refusedBody.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("a refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
}

func TestUploadNamingABaseBehindTheDocumentIsRefusedAndWritesNothing(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	stale := uploadBase(t, handler, artifactID)
	if first := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nfirst\n", "precondition": stale,
	}); first.Code != http.StatusCreated {
		t.Fatalf("the upload that moves the document on = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	current := readDocumentPrecondition(t, handler, artifactID)
	versionsBefore := uploadedVersionCount(t, database, artifactID)

	refused := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nsecond\n", "precondition": stale,
	})
	if refused.Code != http.StatusConflict {
		t.Fatalf("upload naming a base behind the document = %d (want 409) sending %q, body=%s", refused.Code, stale["document"], refused.Body.String())
	}
	conflict := decodeBody[uploadPreconditionConflict](t, refused)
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
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
	if read := readDocumentPrecondition(t, handler, artifactID); read.Markdown != current.Markdown || read.Token != current.Token {
		t.Fatalf("document after the refused upload = %q (%s), want it as it was, %q (%s)", read.Markdown, read.Token, current.Markdown, current.Token)
	}
}

func counterSampleLine(t *testing.T, registry *metrics.Registry, name string) string {
	t.Helper()
	for line := range strings.Lines(scrape(t, registry)) {
		if strings.HasPrefix(line, name+" ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func uploadFromClient(t *testing.T, handler http.Handler, issueKey string, body map[string]any, form map[string]string, content string) *httptest.ResponseRecorder {
	t.Helper()
	var request *http.Request
	if form == nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		request = httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", bytes.NewReader(encoded))
		request.Header.Set("Content-Type", "application/json")
	} else {
		encoded, bodyType, err := apitest.MultipartUpload(form, form["name"], "text/markdown", []byte(content))
		if err != nil {
			t.Fatalf("encode the upload: %v", err)
		}
		request = httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", encoded)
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
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, metrics: registry})
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	if sample, want := counterSampleLine(t, registry, unguardedReplacementsMetric), unguardedReplacementsMetric+" 0"; sample != want {
		t.Fatalf("after a first upload the counter reads %q, want %q: no replacement counted", sample, want)
	}

	for _, upload := range []struct {
		shape, markdown string
		form            map[string]string
	}{
		{shape: "inline", markdown: "# Notes\n\ninline\n"},
		{shape: "multipart", markdown: "# Notes\n\nform\n", form: map[string]string{"name": "notes.md"}},
	} {
		versionsBefore := uploadedVersionCount(t, database, artifactID)
		answer := uploadFromClient(t, handler, issue.Key,
			map[string]any{"name": "notes.md", "content": upload.markdown}, upload.form, upload.markdown)
		if answer.Code != http.StatusCreated {
			t.Fatalf("the %s replacement naming no token = %d (want 201), body=%s", upload.shape, answer.Code, answer.Body.String())
		}
		if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
			t.Fatalf("the %s replacement naming no token left %d versions, want %d", upload.shape, after, versionsBefore+1)
		}
		if read := readDocumentPrecondition(t, handler, artifactID); read.Markdown != upload.markdown {
			t.Fatalf("the document after the %s replacement naming no token = %q, want %q", upload.shape, read.Markdown, upload.markdown)
		}
	}

	guarded := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nguarded\n", "precondition": uploadBase(t, handler, artifactID),
	})
	if guarded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming the live token = %d (want 201), body=%s", guarded.Code, guarded.Body.String())
	}

	if sample, want := counterSampleLine(t, registry, unguardedReplacementsMetric), unguardedReplacementsMetric+" 2"; sample != want {
		t.Fatalf("the counter reads %q, want %q: the two replacements naming no token, and not the one naming a token", sample, want)
	}
}

func TestFirstUploadOfANameNoArtifactHoldsNeedsNoToken(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)

	created := postUpload(t, handler, issue.Key, map[string]any{"name": "fresh.md", "content": "# Fresh\n"})
	if created.Code != http.StatusCreated {
		t.Fatalf("first upload of a name no artifact holds = %d (want 201), body=%s", created.Code, created.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, created)
	if upload.Version.Number != 1 {
		t.Fatalf("first upload wrote version %d, want 1", upload.Version.Number)
	}
	if read := readDocumentPrecondition(t, handler, upload.Artifact.ID); read.Markdown != "# Fresh\n" {
		t.Fatalf("the created document = %q, want the uploaded text", read.Markdown)
	}
}

func TestFirstUploadNamingABaseIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)

	refused := postUpload(t, handler, issue.Key, map[string]any{
		"name": "fresh.md", "content": "# Fresh\n",
		"precondition": map[string]string{"document": "sha256:" + strings.Repeat("a", 64)},
	})
	if refused.Code != http.StatusConflict {
		t.Fatalf("a first upload naming a base = %d (want 409), body=%s", refused.Code, refused.Body.String())
	}
	conflict := decodeBody[uploadPreconditionConflict](t, refused)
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
	issue := createArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"
	fields := map[string]string{"name": "diagram.png"}

	created := multipartRequest(t, handler, path, fields, "diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nfirst"), "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("first upload of the file = %d (want 201), body=%s", created.Code, created.Body.String())
	}
	replaced := multipartRequest(t, handler, path, fields, "diagram.png", "image/png", []byte("\x89PNG\r\n\x1a\nsecond"), "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("a file replaced naming no base = %d (want 201), body=%s", replaced.Code, replaced.Body.String())
	}
	if version := decodeBody[struct {
		Version model.Version `json:"version"`
	}](t, replaced).Version; version.Number != 2 {
		t.Fatalf("the replacing file upload wrote version %d, want 2", version.Number)
	}
}

func TestRepairingUploadNeedsNoToken(t *testing.T) {
	t.Parallel()
	for _, test := range outsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			// settle: past any run (pastTheRun), so the settlement that creating the document
			// arms never fires within the run. corruptDocument's eviction ends it while its
			// timer is armed but not once it has started, and one that has started loads the
			// corrupted tree and stamps the block id that a tree only the renderer refuses
			// lacks. That document renders, so the upload below would replace it, not repair it.
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createArtifactIssue(t, handler)
			artifact := createCorruptedDocument(t, handler, database, deps, issue.Key, "repair.md", test.Corrupt)

			repaired := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "repair.md"},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if repaired.Code != http.StatusCreated {
				t.Fatalf("a repairing upload naming no base = %d (want 201), body=%s", repaired.Code, repaired.Body.String())
			}
			text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text", nil, "alice")
			if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"repaired\n"`) {
				t.Fatalf("read the repaired document: status=%d body=%s", text.Code, text.Body.String())
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRepairingUploadNamingABaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range outsideSchemaCorruptions {
		t.Run(test.Name, func(t *testing.T) {
			// settle: past any run (pastTheRun), so the settlement that creating the document
			// arms never fires within the run. corruptDocument's eviction ends it while its
			// timer is armed but not once it has started, and one that has started loads the
			// corrupted tree and stamps the block id that a tree only the renderer refuses
			// lacks. That document renders and has a token, so the upload below would be
			// refused as naming a token the document has moved past, not one it never had.
			handler, database, deps := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createArtifactIssue(t, handler)
			artifact := createCorruptedDocument(t, handler, database, deps, issue.Key, "repair.md", test.Corrupt)
			versionsBefore := uploadedVersionCount(t, database, artifact.ID)

			refused := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts",
				map[string]string{"name": "repair.md", "precondition": `{"document":"sha256:` + strings.Repeat("a", 64) + `"}`},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if refused.Code != http.StatusConflict {
				t.Fatalf("a repairing upload naming a base = %d (want 409), body=%s", refused.Code, refused.Body.String())
			}
			conflict := decodeBody[uploadPreconditionConflict](t, refused)
			if conflict.Code != "PRECONDITION_FAILED" {
				t.Fatalf("the refusal's code = %q, want PRECONDITION_FAILED: %s", conflict.Code, refused.Body.String())
			}
			if !strings.Contains(conflict.Error, "send it again naming no token") {
				t.Fatalf("the refusal reads %q, want it to say the document has no token and the repair names none", conflict.Error)
			}
			if strings.Contains(conflict.Error, "dispatch doc-read") {
				t.Fatalf("the refusal reads %q, want it not to send the caller after a token no document has", conflict.Error)
			}
			if after := uploadedVersionCount(t, database, artifact.ID); after != versionsBefore {
				t.Fatalf("the refused repair wrote: %d versions, want the %d standing before it", after, versionsBefore)
			}
			repaired := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "repair.md"},
				"repair.md", "text/markdown", []byte("repaired\n"), "alice")
			if repaired.Code != http.StatusCreated {
				t.Fatalf("the repair naming no base after the refusal = %d (want 201), body=%s", repaired.Code, repaired.Body.String())
			}
		})
	}
}

func TestUploadNamingBlocksAsItsBaseIsRefused(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	blocks := readDocumentPreconditionBlocks(t, handler, artifactID)
	versionsBefore := uploadedVersionCount(t, database, artifactID)

	refused := postUpload(t, handler, issue.Key, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n",
		"precondition": map[string]any{"blocks": []map[string]string{{"id": blocks[0].ID, "token": blocks[0].Token}}},
	})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("upload naming a blocks base = %d (want 400) sending block %q, body=%s", refused.Code, blocks[0].ID, refused.Body.String())
	}
	code, _ := refusalOf(t, refused)
	if code != "INVALID_PRECONDITION" {
		t.Fatalf("upload naming a blocks base answered code %q, want INVALID_PRECONDITION: %s", code, refused.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}
}

func TestRepeatedUploadUnderOneKeyIsAnsweredByItsFirstCall(t *testing.T) {
	t.Parallel()
	handler, database := uploadBaseHandler(t)
	issue := createArtifactIssue(t, handler)
	artifactID := seedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")

	body := map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n", "precondition": uploadBase(t, handler, artifactID),
	}
	target := "/api/v1/issues/" + issue.Key + "/artifacts"
	first := keyedRequest(t, handler, http.MethodPost, target, body, "alice", "upload-notes-2")
	if first.Code != http.StatusCreated {
		t.Fatalf("the keyed upload = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	versionsAfterFirst := uploadedVersionCount(t, database, artifactID)

	repeat := keyedRequest(t, handler, http.MethodPost, target, body, "alice", "upload-notes-2")
	if repeat.Code != http.StatusCreated || !replayed(repeat) {
		t.Fatalf("the repeat under the same key = %d (replayed %t), want the first call's stored 201, body=%s",
			repeat.Code, replayed(repeat), repeat.Body.String())
	}
	if repeat.Body.String() != first.Body.String() {
		t.Fatalf("the repeat answered %s, want the first call's own answer %s", repeat.Body.String(), first.Body.String())
	}
	if after := uploadedVersionCount(t, database, artifactID); after != versionsAfterFirst {
		t.Fatalf("the repeat wrote: %d versions, want the %d its first call left", after, versionsAfterFirst)
	}
}

func projectUploadBaseHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database := uploadBaseHandler(t)
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project the documents belong to: status=%d body=%s", created.Code, created.Body.String())
	}
	return handler, database
}

func TestUploadReplacingAProjectDocumentHoldsTheBaseItNames(t *testing.T) {
	t.Parallel()
	const target = "/api/v1/projects/TEST/artifacts"
	for _, test := range []struct {
		name   string
		upload func(t *testing.T, handler http.Handler, base map[string]string, content string) *httptest.ResponseRecorder
	}{
		{
			name: "the JSON body",
			upload: func(t *testing.T, handler http.Handler, base map[string]string, content string) *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, target, map[string]any{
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
				return multipartRequest(t, handler, target,
					map[string]string{"name": "notes.md", "precondition": string(encoded)},
					"notes.md", "text/markdown", []byte(content), "alice")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database := projectUploadBaseHandler(t)
			artifactID := createProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n\nbefore\n").ID

			base := uploadBase(t, handler, artifactID)
			replaced := test.upload(t, handler, base, "# Notes\n\nfirst\n")
			if replaced.Code != http.StatusCreated {
				t.Fatalf("project upload naming the live base = %d (want 201) sending %q, body=%s", replaced.Code, base["document"], replaced.Body.String())
			}
			current := readDocumentPrecondition(t, handler, artifactID)
			if current.Markdown != "# Notes\n\nfirst\n" {
				t.Fatalf("the project document after the upload reads %q, want the text it named its base for", current.Markdown)
			}
			versionsBefore := uploadedVersionCount(t, database, artifactID)

			refused := test.upload(t, handler, base, "# Notes\n\nsecond\n")
			if refused.Code != http.StatusConflict {
				t.Fatalf("project upload naming a base behind the document = %d (want 409) sending %q, body=%s", refused.Code, base["document"], refused.Body.String())
			}
			conflict := decodeBody[uploadPreconditionConflict](t, refused)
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
			if after := uploadedVersionCount(t, database, artifactID); after != versionsBefore {
				t.Fatalf("the refused project upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
			}
			if read := readDocumentPrecondition(t, handler, artifactID); read.Markdown != current.Markdown || read.Token != current.Token {
				t.Fatalf("the project document after the refused upload = %q (%s), want it as it was, %q (%s)", read.Markdown, read.Token, current.Markdown, current.Token)
			}
		})
	}
}

func TestConcurrentUploadsOfOneBaseLandTheFirstAndRefuseTheSecond(t *testing.T) {
	t.Parallel()
	f := newUploadRaceFixture(t)
	base := uploadBase(t, f.handler, f.document.ID)
	ctx, cancel := context.WithCancel(context.Background())
	testcleanup.Add(t, cancel)

	f.persistence.holdNextAppend()
	firsts := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firsts <- f.request(ctx, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
			"name": f.document.Name, "content": "before\n\nfirst", "precondition": base,
		})
	}()
	f.persistence.waitHeld(t)
	seconds := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		seconds <- f.request(ctx, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
			"name": f.document.Name, "content": "before\n\nsecond", "precondition": base,
		})
	}()
	f.waitForWriteToEngage(t)
	f.persistence.release()

	first := awaitWithin(t, firsts, cancel, "the first upload of the base")
	second := awaitWithin(t, seconds, cancel, "the second upload of the base")
	if first.Code != http.StatusCreated {
		t.Fatalf("the first upload of the base = %d (want 201), body=%s", first.Code, first.Body.String())
	}
	if second.Code != http.StatusConflict {
		t.Fatalf("the second upload of the same base = %d (want 409) sending %q, body=%s", second.Code, base["document"], second.Body.String())
	}
	conflict := decodeBody[uploadPreconditionConflict](t, second)
	current := readDocumentPrecondition(t, f.handler, f.document.ID)
	if conflict.Code != "PRECONDITION_FAILED" || conflict.Current.Document != current.Token {
		t.Fatalf("the second upload's refusal = %q on %q, want PRECONDITION_FAILED on the token the first upload left, %q: %s",
			conflict.Code, conflict.Current.Document, current.Token, second.Body.String())
	}
	if current.Markdown != "before\n\nfirst\n" {
		t.Fatalf("the document after the race reads %q, want the first upload's text, which the second must not have replaced", current.Markdown)
	}
	if versions := uploadedVersionCount(t, f.database, f.document.ID); versions != 2 {
		t.Fatalf("the document holds %d versions after the race, want the 2 the seed and the first upload wrote", versions)
	}
}
