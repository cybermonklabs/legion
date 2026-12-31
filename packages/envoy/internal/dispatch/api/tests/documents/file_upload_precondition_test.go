//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func takenAndRefused(t *testing.T, answers <-chan *httptest.ResponseRecorder) (*httptest.ResponseRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	var taken, refused []*httptest.ResponseRecorder
	for index := range 2 {
		answer := testwait.Receive(t, fmt.Sprintf("answer %d of the two uploads naming one token", index+1), answers)
		switch answer.Code {
		case http.StatusCreated:
			taken = append(taken, answer)
		case http.StatusConflict:
			refused = append(refused, answer)
		default:
			t.Fatalf("an upload answered %d, want 201 or 409: %s", answer.Code, answer.Body.String())
		}
	}
	if len(taken) != 1 || len(refused) != 1 {
		t.Fatalf("%d uploads were taken and %d refused, want one of each", len(taken), len(refused))
	}
	return taken[0], refused[0]
}

func TestFileUploadNamesTheTokenOfTheVersionItReplaces(t *testing.T) {
	t.Parallel()
	testserver.ForEachFileUpload(t, func(t *testing.T, c testserver.FileUpload) {
		artifactID, firstToken := c.Create(t)

		replaced := c.Upload(t, c.File.Second, firstToken)
		if replaced.Code != http.StatusCreated {
			t.Fatalf("upload naming the token of the version that stands = %d (want 201), body=%s", replaced.Code, replaced.Body.String())
		}
		second := apitest.DecodeBody[struct {
			Version model.Version `json:"version"`
		}](t, replaced).Version
		if second.Number != 2 || second.Token == nil || *second.Token != apitest.FileVersionTokenOf(c.File.Second) {
			t.Fatalf("the replacing upload answered version %+v, want version 2 carrying token %s", second, apitest.FileVersionTokenOf(c.File.Second))
		}

		stale := c.Upload(t, c.File.Third, firstToken)
		if stale.Code != http.StatusConflict {
			t.Fatalf("upload naming the token of a replaced version = %d (want 409), body=%s", stale.Code, stale.Body.String())
		}
		conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, stale)
		if conflict.Code != "PRECONDITION_FAILED" ||
			conflict.Current.Document != apitest.FileVersionTokenOf(c.File.Second) ||
			conflict.Current.Version == nil || *conflict.Current.Version != 2 {
			t.Fatalf("the refusal = %s, want PRECONDITION_FAILED naming version 2 and its token %s", stale.Body.String(), apitest.FileVersionTokenOf(c.File.Second))
		}
		if len(conflict.Mismatches) != 1 || conflict.Mismatches[0].Scope != "document" ||
			conflict.Mismatches[0].Expected != firstToken ||
			conflict.Mismatches[0].Current == nil || *conflict.Mismatches[0].Current != apitest.FileVersionTokenOf(c.File.Second) {
			t.Fatalf("the refusal's mismatches = %+v, want the one document mismatch from %s to %s", conflict.Mismatches, firstToken, apitest.FileVersionTokenOf(c.File.Second))
		}
		if !strings.HasPrefix(conflict.Error, c.File.Word+" upload precondition failed") ||
			!strings.Contains(conflict.Error, "read the "+c.File.Word+" with `dispatch doc-read`") ||
			strings.Contains(conflict.Error, "document edit") || strings.Contains(conflict.Error, "read the document") {
			t.Fatalf("the refusal reads %q, want it to name the %s and its read with dispatch doc-read, and no document", conflict.Error, c.File.Word)
		}
		if count := apitest.UploadedVersionCount(t, c.Database, artifactID); count != 2 {
			t.Fatalf("%s holds %d versions after the refused upload, want 2", c.File.Name, count)
		}
		if c.Memory != nil && c.Memory.Len() != 2 {
			t.Fatalf("the file store holds %d objects after the refused upload, want the two versions' alone", c.Memory.Len())
		}
	})
}

func TestTwoFileUploadsNamingOneTokenTakeOne(t *testing.T) {
	t.Parallel()
	testserver.ForEachFileUpload(t, func(t *testing.T, c testserver.FileUpload) {
		artifactID, firstToken := c.Create(t)
		ctx := context.Background()
		holder, err := c.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder: %v", err)
		}
		defer func() { _ = holder.Rollback(ctx) }()
		if err := c.Owner.Hold(ctx, holder, c.Issue); err != nil {
			t.Fatalf("hold the %s's upload lock: %v", c.Owner.Name, err)
		}
		answers := make(chan *httptest.ResponseRecorder, 2)
		for _, content := range [][]byte{c.File.Second, c.File.Third} {
			go func() { answers <- c.Upload(t, content, firstToken) }()
		}
		testwait.Until(t, "one upload to wait in memory behind the other at the lock (how many writes last waited at the lock and in memory)", func() ([2]int, bool) {
			select {
			case response := <-answers:
				t.Fatalf("an upload answered while the lock was held: status=%d body=%s", response.Code, response.Body.String())
			default:
			}
			atLock, err := storetest.LockWaiters(ctx, holder)
			if err != nil {
				t.Fatal(err)
			}
			inMemory := c.Database.Pool.WritersInMemoryForTest()
			return [2]int{atLock, inMemory}, atLock > 0 && inMemory > 0
		})
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release the lock: %v", err)
		}
		taken, refused := takenAndRefused(t, answers)
		won := apitest.DecodeBody[struct {
			Version model.Version `json:"version"`
		}](t, taken).Version
		conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
		if won.Number != 2 || won.Token == nil || conflict.Code != "PRECONDITION_FAILED" ||
			conflict.Current.Document != *won.Token || conflict.Current.Version == nil || *conflict.Current.Version != 2 {
			t.Fatalf("taken %+v and refused %s, want version 2 taken and the other refused naming it", won, refused.Body.String())
		}
		if count := apitest.UploadedVersionCount(t, c.Database, artifactID); count != 2 {
			t.Fatalf("%s holds %d versions, want 2", c.File.Name, count)
		}
	})
}

func TestFirstFileUploadNamingABaseIsRefused(t *testing.T) {
	t.Parallel()
	testserver.ForEachFileUpload(t, func(t *testing.T, c testserver.FileUpload) {
		refused := c.Upload(t, c.File.First, apitest.FileVersionTokenOf(c.File.First))
		if refused.Code != http.StatusConflict {
			t.Fatalf("a first upload naming a base = %d (want 409), body=%s", refused.Code, refused.Body.String())
		}
		conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused)
		if conflict.Code != "PRECONDITION_FAILED" || !strings.Contains(conflict.Error, "has no token for an upload to name: send it again naming no token") {
			t.Fatalf("the refusal = %s, want PRECONDITION_FAILED asking for the upload again naming no token", refused.Body.String())
		}
		var artifacts int
		if err := c.Database.Pool.QueryRow(context.Background(),
			`select count(*) from artifacts where name = $1`, c.File.Name).Scan(&artifacts); err != nil {
			t.Fatalf("count the artifacts named %s: %v", c.File.Name, err)
		}
		if artifacts != 0 {
			t.Fatalf("%d artifacts are named %s after the refused first upload, want none", artifacts, c.File.Name)
		}
		if c.Memory != nil && c.Memory.Len() != 0 {
			t.Fatalf("the file store holds %d objects after the refused first upload, want none", c.Memory.Len())
		}
	})
}

func TestAFileVersionStoredWithNoHashCarriesNoToken(t *testing.T) {
	t.Parallel()
	testserver.ForEachFileUpload(t, func(t *testing.T, c testserver.FileUpload) {
		artifactID, token := c.Create(t)
		if _, err := c.Database.Pool.Exec(context.Background(),
			`update artifact_versions set sha256 = null where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("clear the version's hash: %v", err)
		}
		if versions := apitest.ReadVersions(t, c.Handler, artifactID); len(versions) != 1 || versions[0].Token != nil {
			t.Fatalf("the read states versions %+v, want version 1 carrying no token", versions)
		}
		refused := c.Upload(t, c.File.Second, token)
		if refused.Code != http.StatusConflict ||
			!strings.Contains(refused.Body.String(), "has no token for an upload to name: send it again naming no token") {
			t.Fatalf("an upload naming a token for a version with no hash = %d %s, want 409 asking for none", refused.Code, refused.Body.String())
		}
		if count := apitest.UploadedVersionCount(t, c.Database, artifactID); count != 1 {
			t.Fatalf("%s holds %d versions after the refused upload, want 1", c.File.Name, count)
		}
		if taken := c.Upload(t, c.File.Second, ""); taken.Code != http.StatusCreated {
			t.Fatalf("an upload naming no token = %d (want 201), body=%s", taken.Code, taken.Body.String())
		}
	})
}

func TestADocumentVersionCarriesNoFileToken(t *testing.T) {
	t.Parallel()
	// The document service runs on a fake clock nothing moves, so no settlement runs beside the test.
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	before := apitest.ReadDocumentPrecondition(t, handler, artifactID)
	if _, err := database.Pool.Exec(context.Background(),
		`update artifact_versions set sha256 = $2 where artifact_id = $1`, artifactID, strings.Repeat("a", 64)); err != nil {
		t.Fatalf("give the document's version row a hash: %v", err)
	}
	for _, version := range apitest.ReadVersions(t, handler, artifactID) {
		if version.Token != nil {
			t.Fatalf("the document's version %d states token %s, want none", version.Number, *version.Token)
		}
	}
	if after := apitest.ReadDocumentPrecondition(t, handler, artifactID); after.Token != before.Token {
		t.Fatalf("the document's token moved from %s to %s, want it unchanged", before.Token, after.Token)
	}
}

func TestReferenceReadsStateAFileVersionsToken(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateArtifactIssue(t, handler)
	file := apitest.UploadedFiles[0]
	c := testserver.FileUpload{Handler: handler, File: file, Owner: testserver.UploadOwners[0], Issue: issue}
	_, token := c.Create(t)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Citing issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the citing issue: status=%d body=%s", created.Code, created.Body.String())
	}
	citingIssue := apitest.DecodeBody[model.Issue](t, created)
	citing := testserver.SeedUploadedDocument(t, handler, citingIssue.Key, "cites.md", "# Cites\n\nSee dispatch://"+issue.Key+"/artifact/notes-txt for the notes.\n")

	for _, route := range []string{
		"/api/v1/artifacts/" + citing + "/references",
		"/api/v1/issues/" + citingIssue.Key + "/references",
	} {
		read := apitest.DispatchRequest(t, handler, http.MethodGet, route, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", route, read.Code, read.Body.String())
		}
		if !strings.Contains(read.Body.String(), `"sha256":"`+strings.TrimPrefix(token, "sha256:")+`"`) {
			t.Fatalf("GET %s does not list %s's version: %s", route, file.Name, read.Body.String())
		}
		if !strings.Contains(read.Body.String(), `"token":"`+token+`"`) {
			t.Fatalf("GET %s lists %s's version with no token %s: %s", route, file.Name, token, read.Body.String())
		}
	}
}

func TestFileUploadNamingABlocksBaseIsRefused(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now())})
	issue := apitest.CreateArtifactIssue(t, handler)
	file := apitest.UploadedFiles[0]
	path := "/api/v1/issues/" + issue.Key + "/artifacts"
	if created := apitest.MultipartRequest(t, handler, path, map[string]string{"name": file.Name}, file.Name, file.ContentType, file.First, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("first upload of %s = %d (want 201), body=%s", file.Name, created.Code, created.Body.String())
	}

	refused := apitest.MultipartRequest(t, handler, path,
		map[string]string{"name": file.Name, "precondition": `{"blocks":[{"id":"b1","token":"sha256:` + strings.Repeat("a", 64) + `"}]}`},
		file.Name, file.ContentType, file.Second, "alice")
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("a file upload naming a blocks base = %d (want 400), body=%s", refused.Code, refused.Body.String())
	}
	if code := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, refused).Code; code != "INVALID_PRECONDITION" {
		t.Fatalf("the refusal's code = %q, want INVALID_PRECONDITION: %s", code, refused.Body.String())
	}
}

func TestFileReplacementWithNoTokenIsTakenCountedAndLogged(t *testing.T) {
	t.Parallel()
	logs, logger := apitest.ServerLog()
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DocumentClock: clocktest.New(time.Now()), Metrics: registry, Logger: logger})
	issue := apitest.CreateArtifactIssue(t, handler)
	c := testserver.FileUpload{Handler: handler, Database: database, File: apitest.UploadedFiles[0], Owner: testserver.UploadOwners[0], Issue: issue}
	artifactID, token := c.Create(t)
	if sample := apitest.CounterSampleLine(t, registry, documents.UnguardedFileReplacementsMetricForTest); sample != "" {
		t.Fatalf("after a first upload the counter reads %q, want no replacement counted", sample)
	}
	if guarded := c.Upload(t, c.File.Second, token); guarded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming the standing token = %d (want 201), body=%s", guarded.Code, guarded.Body.String())
	}
	if unguarded := c.Upload(t, c.File.Third, ""); unguarded.Code != http.StatusCreated {
		t.Fatalf("the replacement naming no token = %d (want 201), body=%s", unguarded.Code, unguarded.Body.String())
	}
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedFileReplacementsMetricForTest), documents.UnguardedFileReplacementsMetricForTest+" 1"; sample != want {
		t.Fatalf("the file counter reads %q, want %q: the one replacement naming no token", sample, want)
	}
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 0"; sample != want {
		t.Fatalf("the documents' counter reads %q, want %q: no document replacement counted", sample, want)
	}
	logged := logs.Lines(core.UnguardedFileReplacementMessageForTest)
	if strings.Count(logged, "\n") != 1 || !strings.Contains(logged, "artifact="+artifactID) || !strings.Contains(logged, "file="+issue.Key+"/notes-txt") {
		t.Fatalf("the lines logging the replacement naming no token = %q, want one naming artifact %s and file %s/notes-txt", logged, artifactID, issue.Key)
	}
}
