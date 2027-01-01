//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldUpload struct {
	name, contentType string
	contents          [3]string
}

var heldUploads = []heldUpload{
	{"notes.md", "", [3]string{"# Notes\n\nOne.\n", "# Notes\n\nTwo.\n", "# Notes\n\nThree.\n"}},
	{"design.md", "text/markdown", [3]string{"# Design\n\nOne.\n", "# Design\n\nTwo.\n", "# Design\n\nThree.\n"}},
	{"run.txt", "text/plain", [3]string{"one", "two", "three"}},
	{"view.png", "image/png", [3]string{string(apitest.PngBytes("one")), string(apitest.PngBytes("two")), string(apitest.PngBytes("three"))}},
}

func (file heldUpload) body(content, token string) map[string]any {
	body := map[string]any{"name": file.name, "content": content}
	if token != "" {
		body["precondition"] = map[string]string{"document": token}
	}
	return body
}

func (file heldUpload) fields(t *testing.T, token string) map[string]string {
	t.Helper()
	fields := map[string]string{"name": file.name}
	if token != "" {
		fields["precondition"] = apitest.EncodeUploadBase(t, map[string]string{"document": token})
	}
	return fields
}

func (file heldUpload) send(t *testing.T, handler http.Handler, target, content, token string) *httptest.ResponseRecorder {
	t.Helper()
	if file.contentType == "" {
		return apitest.DispatchRequest(t, handler, http.MethodPost, target, file.body(content, token), "alice")
	}
	return apitest.MultipartRequest(t, handler, target, file.fields(t, token), file.name, file.contentType, []byte(content), "alice")
}

func (file heldUpload) first(t *testing.T, handler http.Handler, target string) string {
	t.Helper()
	stored := file.send(t, handler, target, file.contents[0], "")
	apitest.RequireTaken(t, "the first upload of "+file.name, stored, http.StatusCreated)
	return apitest.DecodeBody[struct{ Artifact struct{ ID string } }](t, stored).Artifact.ID
}

func (file heldUpload) token(t *testing.T, handler http.Handler, artifact string) string {
	t.Helper()
	target, document := "/api/v2/artifacts/"+artifact, strings.HasSuffix(file.name, ".md")
	if document {
		target += "?include=text"
	} else {
		target += "/versions?sort=-number&limit=1"
	}
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	apitest.RequireTaken(t, "the token of "+file.name, answer, http.StatusOK)
	read := apitest.DecodeBody[struct {
		Token string
		Items []struct{ Token string }
	}](t, answer)
	if document {
		return read.Token
	}
	return read.Items[0].Token
}

var tokenRead = regexp.MustCompile(`GET (/api/v2/artifacts/[^ "]+) answers`)

func tokenAtTheReadNamedBy(t *testing.T, handler http.Handler, refusal string) string {
	t.Helper()
	read := tokenRead.FindStringSubmatch(strings.ReplaceAll(refusal, `\u0026`, "&"))
	if read == nil || strings.Contains(refusal, "sha256:") {
		t.Fatalf("the refusal without a token says %s, want the read that answers the token, and no token", refusal)
	}
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, read[1], nil, "alice")
	apitest.RequireTaken(t, "the read that the refusal names, "+read[1], answer, http.StatusOK)
	answered := apitest.DecodeBody[struct {
		Token string
		Items []struct{ Token string }
	}](t, answer)
	if len(answered.Items) == 1 {
		return answered.Items[0].Token
	}
	return answered.Token
}

func requireCode(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if answer.Code != status || apitest.RefusalCode(answer.Body.Bytes()) != code {
		t.Fatalf("%s: answered %d %s, want %d %s", what, answer.Code, answer.Body.String(), status, code)
	}
}

func storedRows(t *testing.T, database *store.Store) [3]int {
	t.Helper()
	var rows [3]int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from artifacts), (select count(*) from artifact_versions), (select count(*) from events)`).
		Scan(&rows[0], &rows[1], &rows[2]); err != nil {
		t.Fatalf("count what the store holds: %v", err)
	}
	return rows
}

// An upload under a name that its owner holds takes effect over the version that its sender read: it is
// refused without a token and with an old one, its dry run in the same words, and nothing is written. The
// refusal without one names the read whose token the upload is then taken with.
func TestAnUploadUnderAHeldNameNamesTheTokenThatItsSenderRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	for _, owner := range []struct{ name, old, one string }{
		{"an issue", "/api/v2/issues/" + issue.Key + "/artifacts", "/api/v2/artifacts?issue=" + issue.Key},
		{"a project", "/api/v2/projects/TEST/artifacts", "/api/v2/artifacts?project=TEST"},
		{"a conversation", "/api/v2/agents/" + artifactsSession + "/artifacts", "/api/v2/artifacts?agent=" + artifactsSession},
	} {
		for _, file := range heldUploads {
			if owner.name == "a conversation" && strings.HasSuffix(file.name, ".md") {
				continue
			}
			t.Run(file.name+" of "+owner.name, func(t *testing.T) {
				artifact := file.first(t, handler, owner.one)
				before := storedRows(t, database)
				requireBoth := func(what, token string, status int, code string) *httptest.ResponseRecorder {
					t.Helper()
					refused, tried := file.send(t, handler, owner.one, file.contents[2], token), file.send(t, handler, owner.one+"&dry_run=true", file.contents[2], token)
					requireCode(t, what, refused, status, code)
					if tried.Code != refused.Code || tried.Body.String() != refused.Body.String() {
						t.Errorf("%s: the dry run answered %d %s\nthe upload %d %s", what, tried.Code, tried.Body.String(), refused.Code, refused.Body.String())
					}
					if after := storedRows(t, database); after != before {
						t.Errorf("%s: took the store from %v to %v", what, before, after)
					}
					return refused
				}
				missing := requireBoth("without a token", "", http.StatusPreconditionRequired, "PRECONDITION_REQUIRED").Body.String()
				read := tokenAtTheReadNamedBy(t, handler, missing)
				apitest.RequireTaken(t, "a dry run with the token", file.send(t, handler, owner.one+"&dry_run=true", file.contents[1], read), http.StatusOK)
				if after := storedRows(t, database); after != before {
					t.Errorf("the dry run took the store from %v to %v", before, after)
				}
				second := file.send(t, handler, owner.one, file.contents[1], read)
				apitest.RequireTaken(t, "the second upload with the token", second, http.StatusCreated)
				if written := apitest.DecodeBody[struct{ Version struct{ Number int } }](t, second).Version.Number; written != 2 {
					t.Errorf("the second upload wrote version %d, want 2", written)
				}
				before = storedRows(t, database)
				stale := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, requireBoth("with the token of an older version", read, http.StatusConflict, "PRECONDITION_FAILED"))
				if now := file.token(t, handler, artifact); stale.Current.Document != now {
					t.Errorf("the refusal of an old token names %s as the one that stands, want %s", stale.Current.Document, now)
				}
				apitest.RequireTaken(t, "a second upload without a token at the old address", file.send(t, handler, owner.old, file.contents[2], ""), http.StatusCreated)
			})
		}
	}
}

// Where the store holds no token, an upload is asked for none, and one that is named is refused with the
// words that say to name none. The dry run answers the same, and what the upload stores has a token.
func TestAnUploadOverWhatHasNoTokenIsAskedForNone(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	one := "/api/v2/artifacts?issue=" + issue.Key
	document, file, picture, old := heldUploads[0], heldUploads[2], heldUploads[3], apitest.FileVersionTokenOf([]byte("old"))
	testserver.CreateCorruptedDocument(t, handler, database, deps, issue.Key, "broken.md", docs.OutsideSchemaCorruptionsForTest[0].Corrupt)
	for _, held := range []heldUpload{file, picture} {
		if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set sha256 = null where artifact_id = $1`, held.first(t, handler, one)); err != nil {
			t.Fatalf("take the hash from %s: %v", held.name, err)
		}
	}
	for what, upload := range map[string]heldUpload{
		"a document outside the schema":       {"broken.md", document.contentType, document.contents},
		"a version of a file with no hash":    file,
		"a version of a picture with no hash": picture,
	} {
		before := storedRows(t, database)
		refused, tried := upload.send(t, handler, one, upload.contents[1], old), upload.send(t, handler, one+"&dry_run=true", upload.contents[1], old)
		requireCode(t, what+" with a token", refused, http.StatusConflict, "PRECONDITION_FAILED")
		if !strings.Contains(refused.Body.String(), "naming no token") || tried.Code != refused.Code || tried.Body.String() != refused.Body.String() {
			t.Errorf("%s with a token: answered %s, and its dry run %d %s, want both to say that it names no token", what, refused.Body.String(), tried.Code, tried.Body.String())
		}
		apitest.RequireTaken(t, "a dry run over "+what+" without a token", upload.send(t, handler, one+"&dry_run=true", upload.contents[1], ""), http.StatusOK)
		if after := storedRows(t, database); after != before {
			t.Errorf("%s: the refusals and the dry run took the store from %v to %v", what, before, after)
		}
		apitest.RequireTaken(t, "an upload over "+what+" without a token", upload.send(t, handler, one, upload.contents[1], ""), http.StatusCreated)
		next := upload.send(t, handler, one, upload.contents[2], "")
		requireCode(t, "the next upload over "+what+" without a token", next, http.StatusPreconditionRequired, "PRECONDITION_REQUIRED")
		apitest.RequireTaken(t, "the next upload over "+what+" with the token", upload.send(t, handler, one, upload.contents[2], tokenAtTheReadNamedBy(t, handler, next.Body.String())), http.StatusCreated)
	}
}

// A file or a picture that a Markdown upload turns into the issue's plan or verification has a token, and the
// upload names it as an upload of a file does.
func TestAnUploadThatTurnsAFileIntoARoleDocumentNamesTheTokenOfTheFile(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Files: filestest.NewMemory()})
	issue := apitest.CreateArtifactIssue(t, handler)
	one, old := "/api/v2/artifacts?issue="+issue.Key, "/api/v2/issues/"+issue.Key+"/artifacts"
	for _, becomes := range []struct {
		upload heldUpload
		held   heldUpload
		kind   string
	}{
		{heldUpload{"plan.md", "", heldUploads[0].contents}, heldUploads[2], "file"},
		{heldUpload{"verification.md", "text/markdown", heldUploads[1].contents}, heldUploads[3], "image"},
	} {
		upload := becomes.upload
		apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, upload.name, becomes.kind, becomes.held.contentType, []byte(becomes.held.contents[0]))
		before := storedRows(t, database)
		for what, refusal := range map[string]struct {
			token  string
			status int
			code   string
		}{
			"without a token":              {"", http.StatusPreconditionRequired, "PRECONDITION_REQUIRED"},
			"with the token of other text": {apitest.FileVersionTokenOf([]byte("other")), http.StatusConflict, "PRECONDITION_FAILED"},
		} {
			refused, tried := upload.send(t, handler, one, upload.contents[1], refusal.token), upload.send(t, handler, one+"&dry_run=true", upload.contents[1], refusal.token)
			requireCode(t, upload.name+" "+what, refused, refusal.status, refusal.code)
			if tried.Code != refused.Code || tried.Body.String() != refused.Body.String() {
				t.Errorf("%s %s: the dry run answered %d %s\nthe upload %d %s", upload.name, what, tried.Code, tried.Body.String(), refused.Code, refused.Body.String())
			}
		}
		if after := storedRows(t, database); after != before {
			t.Errorf("%s: the refusals took the store from %v to %v", upload.name, before, after)
		}
		read := tokenAtTheReadNamedBy(t, handler, upload.send(t, handler, one, upload.contents[1], "").Body.String())
		requireCode(t, upload.name+" with the token at the old address", upload.send(t, handler, old, upload.contents[1], read), http.StatusConflict, "PRECONDITION_FAILED")
		apitest.RequireTaken(t, "a dry run of "+upload.name+" with the token", upload.send(t, handler, one+"&dry_run=true", upload.contents[1], read), http.StatusOK)
		made := apitest.DecodeBody[struct {
			Artifact struct{ Kind, Role string }
			Version  struct{ Number int }
		}](t, upload.send(t, handler, one, upload.contents[1], read))
		if made.Artifact.Kind != "doc" || made.Artifact.Role+".md" != upload.name || made.Version.Number != 2 {
			t.Errorf("%s with the token became %+v, want version 2 of the document of its role", upload.name, made)
		}
	}
}

// A document whose history does not load is not one without a token: each upload over it is refused, and
// so is its dry run.
func TestAnUploadIsNotStoredWhereTheReadOfTheTokenFails(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue, file := apitest.CreateArtifactIssue(t, handler), heldUploads[0]
	one := "/api/v2/artifacts?issue=" + issue.Key
	artifact := file.first(t, handler, one)
	read := file.token(t, handler, artifact)
	documents, ok := testserver.DocumentServiceOf(deps.Docs)
	if !ok {
		t.Fatalf("the document service is %T", deps.Docs)
	}
	testserver.MakeDocumentUnloadable(t, testserver.RepairFixture{Database: database, Documents: documents}, artifact)
	before := storedRows(t, database)
	for _, query := range []string{"", "&dry_run=true"} {
		for _, token := range []string{"", read} {
			requireCode(t, "an upload"+query+" with the token "+token, file.send(t, handler, one+query, file.contents[1], token), http.StatusConflict, "DOCUMENT_UNLOADABLE")
		}
	}
	if after := storedRows(t, database); after != before {
		t.Errorf("the refusals took the store from %v to %v", before, after)
	}
}

func TestAnUploadUnderTheNameOfADeletedDocumentIsRefusedAsDeletedWhateverItNames(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue, file := apitest.CreateArtifactIssue(t, handler), heldUploads[0]
	one := "/api/v2/artifacts?issue=" + issue.Key
	artifact := file.first(t, handler, one)
	read := file.token(t, handler, artifact)
	apitest.MarkDeleted(t, database, artifact, 1)
	old := file.send(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts", file.contents[1], "")
	requireCode(t, "at the old address", old, http.StatusGone, "ARTIFACT_DELETED")
	for what, answer := range map[string]*httptest.ResponseRecorder{
		"without a token":           file.send(t, handler, one, file.contents[1], ""),
		"with a token":              file.send(t, handler, one, file.contents[1], read),
		"a dry run without a token": file.send(t, handler, one+"&dry_run=true", file.contents[1], ""),
		"a dry run with a token":    file.send(t, handler, one+"&dry_run=true", file.contents[1], read),
	} {
		if answer.Code != old.Code || answer.Body.String() != old.Body.String() {
			t.Errorf("%s: answered %d %s\nat the old address %d %s", what, answer.Code, answer.Body.String(), old.Code, old.Body.String())
		}
	}
}

func uploadsAtOnce(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue, file heldUpload, target, token string) []*httptest.ResponseRecorder {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := testserver.UploadOwners[0].Hold(ctx, holder, issue); err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	answers := make(chan *httptest.ResponseRecorder, 2)
	for _, content := range file.contents[1:] {
		go func() { answers <- file.send(t, handler, target, content, token) }()
	}
	testwait.Until(t, "both uploads to wait for the issue (how many wait at the lock and in memory)", func() ([2]int, bool) {
		select {
		case early := <-answers:
			t.Fatalf("an upload was answered while the issue was held: %d %s", early.Code, early.Body.String())
		default:
		}
		atLock, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		inMemory := database.Pool.WritersInMemoryForTest()
		return [2]int{atLock, inMemory}, atLock > 0 && atLock+inMemory > 1
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the issue: %v", err)
	}
	return []*httptest.ResponseRecorder{
		testwait.Receive(t, "the answer of one of the two uploads", answers), testwait.Receive(t, "the answer of the other", answers),
	}
}

// Of two uploads that wait for the owner at once, one is stored: under one new name the other names no
// token, and under a held name the token that both name no longer stands.
func TestOfTwoUploadsAtOnceOneIsStored(t *testing.T) {
	t.Parallel()
	for _, file := range heldUploads {
		for _, held := range []bool{false, true} {
			name, status, code, versions := file.name+" under one new name", http.StatusPreconditionRequired, "PRECONDITION_REQUIRED", 1
			if held {
				name, status, code, versions = file.name+" with one token", http.StatusConflict, "PRECONDITION_FAILED", 2
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
				issue := apitest.CreateArtifactIssue(t, handler)
				target, token := "/api/v2/artifacts?issue="+issue.Key, ""
				if held {
					token = file.token(t, handler, file.first(t, handler, target))
				}
				stored := 0
				for _, answer := range uploadsAtOnce(t, handler, database, issue, file, target, token) {
					if answer.Code == http.StatusCreated {
						stored++
						continue
					}
					requireCode(t, "the upload that came second", answer, status, code)
				}
				var artifacts, written int
				if err := database.Pool.QueryRow(t.Context(), `select count(distinct a.id), count(*) from artifacts a join artifact_versions v on v.artifact_id = a.id where a.name = $1`, file.name).Scan(&artifacts, &written); err != nil {
					t.Fatalf("count the versions of %s: %v", file.name, err)
				}
				if stored != 1 || artifacts != 1 || written != versions {
					t.Errorf("%d uploads were stored, as %d artifacts with %d versions, want one, and one artifact with %d", stored, artifacts, written, versions)
				}
			})
		}
	}
}
