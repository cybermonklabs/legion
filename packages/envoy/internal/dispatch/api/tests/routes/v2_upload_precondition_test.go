//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestV2UploadReplacingADocumentChecksTheBaseItNames(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Metrics: registry})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v2/issues/" + issue.Key + "/artifacts"
	upload := func(body map[string]any) (int, string, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, target, body, "alice")
		if response.Code == http.StatusCreated {
			return response.Code, "", response.Body.String()
		}
		code, _ := testserver.RefusalOf(t, response)
		return response.Code, code, response.Body.String()
	}
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

	unchecked := "# Notes\n\nunchecked\n"
	if status, code, body := upload(map[string]any{"name": "notes.md", "content": unchecked}); status != http.StatusCreated {
		t.Fatalf("a v2 replacement naming no token = %d %s, want 201: %s", status, code, body)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the v2 replacement naming no token left %d versions, want %d", after, versionsBefore+1)
	}
	if read := apitest.ReadDocumentPrecondition(t, handler, artifactID); read.Markdown != unchecked {
		t.Fatalf("the document after the v2 replacement naming no token = %q, want %q", read.Markdown, unchecked)
	}
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 1"; sample != want {
		t.Fatalf("after the v2 replacement naming no token the counter reads %q, want %q", sample, want)
	}
	versionsBefore++
	base := apitest.UploadBase(t, handler, artifactID)

	blocks := apitest.ReadDocumentPreconditionBlocks(t, handler, artifactID)
	if status, code, body := upload(map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n",
		"precondition": map[string]any{"blocks": []map[string]string{{"id": blocks[0].ID, "token": blocks[0].Token}}},
	}); status != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("a v2 replacement naming blocks as its base = %d %s, want 400 INVALID_PRECONDITION: %s", status, code, body)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused v2 upload wrote: %d versions, want the %d standing before it", after, versionsBefore)
	}

	taken := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nafter\n", "precondition": base,
	}, "alice")
	if taken.Code != http.StatusCreated {
		t.Fatalf("a v2 replacement naming the live token = %d, want 201: %s", taken.Code, taken.Body.String())
	}
	if version := apitest.DecodeBody[apitest.UploadedArtifact](t, taken).Version; version.Number != versionsBefore+1 {
		t.Fatalf("the v2 replacement wrote version %d, want %d", version.Number, versionsBefore+1)
	}
	live := apitest.ReadDocumentPrecondition(t, handler, artifactID)

	behind := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{
		"name": "notes.md", "content": "# Notes\n\nagain\n", "precondition": base,
	}, "alice")
	if behind.Code != http.StatusConflict {
		t.Fatalf("a v2 replacement naming a token behind the document = %d, want 409: %s", behind.Code, behind.Body.String())
	}
	conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, behind)
	if conflict.Code != "PRECONDITION_FAILED" || conflict.Current.Document != live.Token ||
		conflict.Current.Version == nil || *conflict.Current.Version != versionsBefore+1 {
		t.Fatalf("the v2 refusal of a stale token = %s, want PRECONDITION_FAILED naming token %s at version %d",
			behind.Body.String(), live.Token, versionsBefore+1)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the refused v2 upload wrote: %d versions, want %d", after, versionsBefore+1)
	}
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 1"; sample != want {
		t.Fatalf("the counter reads %q, want %q: the one replacement naming no token, and none of the uploads naming a token", sample, want)
	}
}

func TestV2MultipartUploadNamesItsBaseInItsForm(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Metrics: registry})
	issue := apitest.CreateArtifactIssue(t, handler)
	artifactID := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	target := "/api/v2/issues/" + issue.Key + "/artifacts"
	versionsBefore := apitest.UploadedVersionCount(t, database, artifactID)

	malformed := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "notes.md", "precondition": "not json"},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if code, _ := testserver.RefusalOf(t, malformed); malformed.Code != http.StatusBadRequest {
		t.Fatalf("a v2 multipart upload whose base is no JSON = %d %s, want 400", malformed.Code, code)
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore {
		t.Fatalf("the refused v2 multipart upload wrote: %d versions, want %d", after, versionsBefore)
	}

	replaced := apitest.MultipartRequest(t, handler, target,
		map[string]string{"name": "notes.md", "precondition": apitest.UploadBaseField(t, handler, artifactID)},
		"notes.md", "text/markdown", []byte("# Notes\n\nafter\n"), "alice")
	if replaced.Code != http.StatusCreated {
		t.Fatalf("a v2 multipart upload naming the live token = %d, want 201: %s", replaced.Code, replaced.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+1 {
		t.Fatalf("the v2 multipart upload left %d versions, want %d", after, versionsBefore+1)
	}

	unchecked := apitest.MultipartRequest(t, handler, target, map[string]string{"name": "notes.md"},
		"notes.md", "text/markdown", []byte("# Notes\n\nunchecked\n"), "alice")
	if unchecked.Code != http.StatusCreated {
		t.Fatalf("a v2 multipart upload naming no token = %d, want 201: %s", unchecked.Code, unchecked.Body.String())
	}
	if after := apitest.UploadedVersionCount(t, database, artifactID); after != versionsBefore+2 {
		t.Fatalf("the v2 multipart upload naming no token left %d versions, want %d", after, versionsBefore+2)
	}

	first := apitest.MultipartRequest(t, handler, target,
		map[string]string{"name": "fresh.md", "precondition": apitest.EncodeUploadBase(t, map[string]string{"document": "sha256:nothing"})},
		"fresh.md", "text/markdown", []byte("# Fresh\n"), "alice")
	if code, _ := testserver.RefusalOf(t, first); first.Code != http.StatusConflict || code != "PRECONDITION_FAILED" {
		t.Fatalf("a v2 first upload naming a token = %d %s, want 409 PRECONDITION_FAILED: %s", first.Code, code, first.Body.String())
	}
	if sample, want := apitest.CounterSampleLine(t, registry, documents.UnguardedReplacementsMetricForTest), documents.UnguardedReplacementsMetricForTest+" 1"; sample != want {
		t.Fatalf("the counter reads %q, want %q: the one multipart replacement naming no token", sample, want)
	}
}

func TestV2FileReplacementNamesTheTokenTheVersionsListAnswers(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateArtifactIssue(t, handler)
	target := "/api/v2/issues/" + issue.Key + "/artifacts"
	newestVersion := func(t *testing.T, artifactID string) model.Version {
		t.Helper()
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifactID+"/versions?sort=-number&limit=1", nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read the newest version of %s: status=%d body=%s", artifactID, read.Code, read.Body.String())
		}
		listed := apitest.DecodeBody[core.PageForTest[model.Version]](t, read).Items
		if len(listed) != 1 {
			t.Fatalf("the versions list of %s answered %d versions under limit=1: %s", artifactID, len(listed), read.Body.String())
		}
		return listed[0]
	}
	for _, file := range apitest.UploadedFiles {
		t.Run(file.Name, func(t *testing.T) {
			upload := func(content []byte, token string) *httptest.ResponseRecorder {
				t.Helper()
				fields := map[string]string{"name": file.Name}
				if token != "" {
					fields["precondition"] = apitest.EncodeUploadBase(t, map[string]string{"document": token})
				}
				return apitest.MultipartRequest(t, handler, target, fields, file.Name, file.ContentType, content, "alice")
			}
			created := upload(file.First, "")
			if created.Code != http.StatusCreated {
				t.Fatalf("the first v2 upload of %s = %d, want 201: %s", file.Name, created.Code, created.Body.String())
			}
			artifactID := apitest.DecodeBody[struct {
				Artifact struct {
					ID string `json:"id"`
				} `json:"artifact"`
			}](t, created).Artifact.ID

			first := newestVersion(t, artifactID)
			if first.Number != 1 || first.Token == nil || *first.Token != apitest.FileVersionTokenOf(file.First) {
				t.Fatalf("the versions list answered %+v, want version 1 carrying the token %s", first, apitest.FileVersionTokenOf(file.First))
			}
			if replaced := upload(file.Second, *first.Token); replaced.Code != http.StatusCreated {
				t.Fatalf("a v2 replacement naming the token the versions list answered = %d, want 201: %s", replaced.Code, replaced.Body.String())
			}
			second := newestVersion(t, artifactID)
			if second.Number != 2 || second.Token == nil || *second.Token != apitest.FileVersionTokenOf(file.Second) {
				t.Fatalf("the versions list answered %+v, want version 2 carrying the token %s", second, apitest.FileVersionTokenOf(file.Second))
			}

			stale := upload(file.Third, *first.Token)
			if stale.Code != http.StatusConflict {
				t.Fatalf("a v2 replacement naming the token of a replaced version = %d, want 409: %s", stale.Code, stale.Body.String())
			}
			conflict := apitest.DecodeBody[apitest.UploadPreconditionConflict](t, stale)
			if conflict.Code != "PRECONDITION_FAILED" || conflict.Current.Document != *second.Token ||
				conflict.Current.Version == nil || *conflict.Current.Version != 2 {
				t.Fatalf("the v2 refusal of a stale token = %s, want PRECONDITION_FAILED naming version 2 and its token %s", stale.Body.String(), *second.Token)
			}
			if count := apitest.UploadedVersionCount(t, database, artifactID); count != 2 {
				t.Fatalf("%s holds %d versions after the refused replacement, want 2", file.Name, count)
			}
		})
	}

	document := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	if version := newestVersion(t, document); version.Token != nil {
		t.Fatalf("the versions list gave a document's version the token %q, want none: a document's token is its live text's", *version.Token)
	}
}
