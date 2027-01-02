//go:build testhooks

package artifacts_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func uploadBaseHandler(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	return handler, database
}

type uploadRoute struct{ name, version, target string }

func uploadRoutes(issueKey string) []uploadRoute {
	var routes []uploadRoute
	for _, version := range []string{"v1", "v2"} {
		routes = append(routes,
			uploadRoute{version + " to an issue", version, "/api/" + version + "/issues/" + issueKey + "/artifacts"},
			uploadRoute{version + " to a project", version, "/api/" + version + "/projects/TEST/artifacts"})
	}
	return routes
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

func TestUploadReplacingADocumentWithNoTokenIsRefusedAndLogged(t *testing.T) {
	t.Parallel()
	const refusalLine = "dispatch: refused an upload that names no version of the document it replaces"
	logs, logger := apitest.ServerLog()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Logger: logger})
	issue := apitest.CreateArtifactIssue(t, handler)
	ofProject := testserver.CreateProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n\nbefore\n")
	owners := []struct{ name, path, document string }{
		{"an issue", "/issues/" + issue.Key, testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")},
		{"a project", "/projects/TEST", ofProject.ID},
	}
	sendJSON := func(login, target, content string, base map[string]string, members map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := map[string]any{"name": "notes.md", "content": content}
		maps.Copy(body, members)
		if base != nil {
			body["precondition"] = base
		}
		return apitest.DispatchRequest(t, handler, http.MethodPost, target, body, login)
	}
	sendForm := func(login, target, content string, base map[string]string, members map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		fields := map[string]string{"name": "notes.md"}
		maps.Copy(fields, members)
		if base != nil {
			fields["precondition"] = apitest.EncodeUploadBase(t, base)
		}
		return apitest.MultipartRequest(t, handler, target, fields, "notes.md", "text/markdown", []byte(content), login)
	}
	shapes := []struct {
		name string
		send func(login, target, content string, base map[string]string) *httptest.ResponseRecorder
	}{
		{"JSON", func(login, target, content string, base map[string]string) *httptest.ResponseRecorder {
			return sendJSON(login, target, content, base, nil)
		}},
		{"JSON with a delete count", func(login, target, content string, base map[string]string) *httptest.ResponseRecorder {
			return sendJSON(login, target, content, base, map[string]any{"delete_count": 0})
		}},
		{"multipart", func(login, target, content string, base map[string]string) *httptest.ResponseRecorder {
			return sendForm(login, target, content, base, nil)
		}},
		{"multipart with a delete count", func(login, target, content string, base map[string]string) *httptest.ResponseRecorder {
			return sendForm(login, target, content, base, map[string]string{"delete_count": "0"})
		}},
	}
	uploads := 0
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range owners {
			for _, shape := range shapes {
				uploads++
				content := fmt.Sprintf("# Notes\n\nupload %d\n", uploads)
				t.Run(version+" "+shape.name+" to "+owner.name, func(t *testing.T) {
					target := "/api/" + version + owner.path + "/artifacts"
					before := apitest.ReadDocumentPrecondition(t, handler, owner.document)
					versionsBefore := apitest.UploadedVersionCount(t, database, owner.document)
					loggedBefore := logs.Lines(refusalLine)

					refused := shape.send("bob", target, content, nil)
					code, message := testserver.RefusalOf(t, refused)
					if want := apitest.PreconditionRequiredStatus(version); refused.Code != want || code != "PRECONDITION_REQUIRED" {
						t.Fatalf("a replacement naming no token = %d %s, want %d PRECONDITION_REQUIRED: %s", refused.Code, code, want, refused.Body.String())
					}
					for _, want := range []string{`"notes.md"`, "`dispatch doc-read`", "`Document token: sha256:…`", `--precondition-json '{"document":"sha256:…"}'`, "`precondition`"} {
						if !strings.Contains(message, want) {
							t.Errorf("the refusal = %q, want it to name %s", message, want)
						}
					}
					if after := apitest.UploadedVersionCount(t, database, owner.document); after != versionsBefore {
						t.Errorf("the refused upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
					}
					if after := apitest.ReadDocumentPrecondition(t, handler, owner.document); after.Markdown != before.Markdown || after.Token != before.Token {
						t.Errorf("the document after the refused upload = %q (%s), want it as it was, %q (%s)", after.Markdown, after.Token, before.Markdown, before.Token)
					}
					logged := strings.TrimPrefix(logs.Lines(refusalLine), loggedBefore)
					if strings.Count(logged, "\n") != 1 {
						t.Fatalf("the refusal logged %q, want one line", logged)
					}
					want := fmt.Sprintf("level=INFO msg=%q artifact=%s caller_kind=user caller=bob\n", refusalLine, owner.document)
					if _, line, _ := strings.Cut(logged, " "); line != want {
						t.Errorf("the refusal logged %q, want after its time %q alone: the document by its id, and who sent it", logged, want)
					}

					taken := shape.send("alice", target, content, apitest.UploadBase(t, handler, owner.document))
					if taken.Code != http.StatusCreated {
						t.Fatalf("the upload sent again naming the token the document has = %d, want 201: %s", taken.Code, taken.Body.String())
					}
					if after := apitest.ReadDocumentPrecondition(t, handler, owner.document); after.Markdown != content {
						t.Errorf("the document after the upload that names its version = %q, want %q", after.Markdown, content)
					}
					if after := apitest.UploadedVersionCount(t, database, owner.document); after != versionsBefore+1 {
						t.Errorf("the upload that names its version left %d versions, want %d", after, versionsBefore+1)
					}
					if logged := strings.TrimPrefix(logs.Lines(refusalLine), loggedBefore); strings.Count(logged, "\n") != 1 {
						t.Errorf("the upload that names its version logged a refusal: %q", logged)
					}
				})
			}
		}
	}
}

func TestFirstUploadOfANameNoArtifactHoldsNeedsNoToken(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, route := range uploadRoutes(issue.Key) {
		t.Run(route.name, func(t *testing.T) {
			created := apitest.DispatchRequest(t, handler, http.MethodPost, route.target, map[string]any{"name": route.version + "-fresh.md", "content": "# Fresh\n"}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("first upload of a name no artifact holds = %d (want 201), body=%s", created.Code, created.Body.String())
			}
			upload := apitest.DecodeBody[apitest.UploadedArtifact](t, created)
			if upload.Version.Number != 1 {
				t.Fatalf("first upload wrote version %d, want 1", upload.Version.Number)
			}
			if read := apitest.ReadDocumentPrecondition(t, handler, upload.Artifact.ID); read.Markdown != "# Fresh\n" {
				t.Fatalf("the created document = %q, want the uploaded text", read.Markdown)
			}
		})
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

func TestUploadDocumentWritesTheNextVersionOfItsOwnersDocument(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	ofIssue, ofProject := apitest.IssueOwner(issue.Key), apitest.ProjectOwner("TEST")

	first := map[apitest.DocumentOwner]apitest.UploadedArtifact{
		ofIssue:   apitest.UploadDocument(t, handler, ofIssue, "notes.md", "# Notes\n\nbefore, of the issue\n"),
		ofProject: apitest.UploadDocument(t, handler, ofProject, "notes.md", "# Notes\n\nbefore, of the project\n"),
	}
	if key := first[ofIssue].Artifact.IssueKey; key == nil || *key != issue.Key {
		t.Fatalf("the document uploaded to %s = %+v, want one that the issue holds", ofIssue, first[ofIssue].Artifact)
	}
	if document := first[ofProject].Artifact; document.IssueKey != nil || document.Project != "TEST" {
		t.Fatalf("the document uploaded to %s = %+v, want one that the project holds and no issue", ofProject, document)
	}
	for owner, before := range first {
		text := "# Notes\n\nafter, of " + owner.String() + "\n"
		after := apitest.UploadDocument(t, handler, owner, "notes.md", text)
		if before.Version.Number != 1 || after.Version.Number != 2 || after.Artifact.ID != before.Artifact.ID {
			t.Errorf("two uploads of notes.md to %s wrote version %d of %s and version %d of %s, want versions 1 and 2 of one document",
				owner, before.Version.Number, before.Artifact.ID, after.Version.Number, after.Artifact.ID)
		}
		if read := apitest.ReadDocumentPrecondition(t, handler, before.Artifact.ID); read.Markdown != text {
			t.Errorf("the document of %s after its second upload = %q, want %q", owner, read.Markdown, text)
		}
	}
}

func TestFileUploadNeedsNoBase(t *testing.T) {
	t.Parallel()
	handler, _ := uploadBaseHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, route := range uploadRoutes(issue.Key) {
		for _, file := range apitest.UploadedFiles {
			t.Run(route.name+", a "+file.Word, func(t *testing.T) {
				upload := func(content []byte, number int) {
					t.Helper()
					name := route.version + "-" + file.Name
					stored := apitest.MultipartRequest(t, handler, route.target,
						map[string]string{"name": name}, name, file.ContentType, content, "alice")
					if stored.Code != http.StatusCreated {
						t.Fatalf("the upload of %s's version %d naming no base = %d (want 201), body=%s", name, number, stored.Code, stored.Body.String())
					}
					if wrote := apitest.DecodeBody[apitest.UploadedArtifact](t, stored).Version.Number; wrote != number {
						t.Fatalf("the upload of %s wrote version %d, want %d", name, wrote, number)
					}
				}
				upload(file.First, 1)
				upload(file.Second, 2)
			})
		}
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
	for _, route := range uploadRoutes(issue.Key) {
		notes, fresh := route.version+"-notes.md", route.version+"-fresh.md"
		seeded := apitest.DispatchRequest(t, handler, http.MethodPost, route.target, map[string]any{"name": notes, "content": "# Notes\n\nbefore\n"}, "alice")
		if seeded.Code != http.StatusCreated {
			t.Fatalf("seed %s: status=%d want 201, body=%s", notes, seeded.Code, seeded.Body.String())
		}
		base := apitest.UploadBase(t, handler, apitest.DecodeBody[apitest.UploadedArtifact](t, seeded).Artifact.ID)
		for _, upload := range []struct {
			name     string
			body     map[string]any
			anew     int
			anewCode string
		}{
			{"a replacement that names its version", map[string]any{"name": notes, "content": "# Notes\n\nafter\n", "precondition": base},
				http.StatusConflict, "PRECONDITION_FAILED"},
			{"a creation that names no version", map[string]any{"name": fresh, "content": "# Fresh\n"},
				apitest.PreconditionRequiredStatus(route.version), "PRECONDITION_REQUIRED"},
		} {
			t.Run(route.name+", "+upload.name, func(t *testing.T) {
				key := strings.ReplaceAll(route.name+" "+upload.name, " ", "-")
				first := apitest.KeyedRequest(t, handler, http.MethodPost, route.target, upload.body, "alice", key)
				if first.Code != http.StatusCreated {
					t.Fatalf("the keyed upload = %d (want 201), body=%s", first.Code, first.Body.String())
				}
				artifactID := apitest.DecodeBody[apitest.UploadedArtifact](t, first).Artifact.ID
				versionsAfterFirst := apitest.UploadedVersionCount(t, database, artifactID)

				repeat := apitest.KeyedRequest(t, handler, http.MethodPost, route.target, upload.body, "alice", key)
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

				anew := apitest.KeyedRequest(t, handler, http.MethodPost, route.target, upload.body, "alice", key+"-anew")
				if code, _ := testserver.RefusalOf(t, anew); anew.Code != upload.anew || code != upload.anewCode {
					t.Fatalf("the same upload under a new key = %d %s, want %d %s: %s", anew.Code, code, upload.anew, upload.anewCode, anew.Body.String())
				}
				if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsAfterFirst {
					t.Fatalf("the upload under a new key wrote: %d versions, want %d", after, versionsAfterFirst)
				}
			})
		}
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
	sendJSON := func(t *testing.T, handler http.Handler, target string, base map[string]string, content string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{
			"name": "notes.md", "content": content, "precondition": base,
		}, "alice")
	}
	sendForm := func(t *testing.T, handler http.Handler, target string, base map[string]string, content string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.MultipartRequest(t, handler, target,
			map[string]string{"name": "notes.md", "precondition": apitest.EncodeUploadBase(t, base)},
			"notes.md", "text/markdown", []byte(content), "alice")
	}
	for _, test := range []struct {
		name, target string
		upload       func(t *testing.T, handler http.Handler, target string, base map[string]string, content string) *httptest.ResponseRecorder
	}{
		{"v1, the JSON body", "/api/v1/projects/TEST/artifacts", sendJSON},
		{"v1, the multipart form", "/api/v1/projects/TEST/artifacts", sendForm},
		{"v2, the JSON body", "/api/v2/projects/TEST/artifacts", sendJSON},
		{"v2, the multipart form", "/api/v2/projects/TEST/artifacts", sendForm},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database := projectUploadBaseHandler(t)
			artifactID := testserver.CreateProjectDocument(t, handler, "TEST", "notes.md", "# Notes\n\nbefore\n").ID

			base := apitest.UploadBase(t, handler, artifactID)
			replaced := test.upload(t, handler, test.target, base, "# Notes\n\nfirst\n")
			if replaced.Code != http.StatusCreated {
				t.Fatalf("project upload naming the live base = %d (want 201) sending %q, body=%s", replaced.Code, base["document"], replaced.Body.String())
			}
			current := apitest.ReadDocumentPrecondition(t, handler, artifactID)
			if current.Markdown != "# Notes\n\nfirst\n" {
				t.Fatalf("the project document after the upload reads %q, want the text it named its base for", current.Markdown)
			}
			versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

			refused := test.upload(t, handler, test.target, base, "# Notes\n\nsecond\n")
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
