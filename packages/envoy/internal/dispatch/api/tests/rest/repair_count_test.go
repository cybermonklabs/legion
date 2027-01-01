//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files/filestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func TestARepairIsCountedAndNoOtherUploadIs(t *testing.T) {
	t.Parallel()
	const repairs = "envoy_dispatch_document_repairs_total"
	registry := metrics.New()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Files: filestest.NewMemory(), Metrics: registry, Settle: apitest.PastTheRun})
	fileSample := apitest.CounterSampleLine(t, registry, documents.UnguardedFileReplacementsMetricForTest)
	counted := func(after string, wantRepairs int) {
		t.Helper()
		if sample, want := apitest.CounterSampleLine(t, registry, repairs), fmt.Sprintf("%s %d", repairs, wantRepairs); sample != want {
			t.Errorf("after %s the sample line of %s reads %q, want %q", after, repairs, sample, want)
		}
		if sample := apitest.CounterSampleLine(t, registry, documents.UnguardedFileReplacementsMetricForTest); sample != fileSample {
			t.Errorf("after %s the file counter reads %q, want %q as before any write", after, sample, fileSample)
		}
	}

	counted("the server's start", 0)
	issue := apitest.CreateInteractionIssue(t, handler, "COUNT", "Replacements and repairs", apitest.RoleDocumentSpec)
	counted("an issue's creation", 0)
	upload := func(what, name, content string, precondition map[string]string, status int, code string) {
		t.Helper()
		body := map[string]any{"name": name, "content": content}
		if precondition != nil {
			body["precondition"] = precondition
		}
		answer := apitest.PostUpload(t, handler, issue.Key, body)
		if answer.Code != status {
			t.Fatalf("%s: status=%d body=%s; want %d", what, answer.Code, answer.Body.String(), status)
		}
		if got := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, answer).Code; code != "" && got != code {
			t.Fatalf("%s: code %q, want %q: %s", what, got, code, answer.Body.String())
		}
	}
	notes := testserver.SeedUploadedDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nbefore\n")
	counted("a document's creation", 0)

	stale := apitest.UploadBase(t, handler, notes)
	upload("a replacement naming no token", "notes.md", "# Notes\n\nreplaced\n", nil, http.StatusBadRequest, "PRECONDITION_REQUIRED")
	counted("a replacement naming no token", 0)
	upload("a replacement naming the live token", "notes.md", "# Notes\n\nguarded\n", apitest.UploadBase(t, handler, notes), http.StatusCreated, "")
	counted("a replacement naming the live token", 0)
	upload("a replacement naming a stale token", "notes.md", "# Notes\n\nstale\n", stale, http.StatusConflict, "PRECONDITION_FAILED")
	counted("a replacement naming a stale token", 0)

	newer := testserver.SeedUploadedDocument(t, handler, issue.Key, "newer.md", "before\n")
	if err := deps.Docs.(*docs.Service).InjectUnknownElementForTest(context.Background(), newer); err != nil {
		t.Fatalf("write an element this build does not know: %v", err)
	}
	upload("an upload over newer content", "newer.md", "replaced\n", nil, http.StatusConflict, "DOC_NEWER_CONTENT")
	counted("an upload over newer content", 0)

	corrupt := docs.OutsideSchemaCorruptionsForTest[0].Corrupt
	rolled := testserver.SeedUploadedDocument(t, handler, issue.Key, "rolled.md", "before\n")
	rolledRepair := testserver.SeedUploadedDocument(t, handler, issue.Key, "rolled-repair.md", "before\n")
	testserver.CorruptDocument(t, database, deps, rolledRepair, corrupt)
	apitest.SeedExec(t, database, "a trigger that refuses the versions of rolled.md and rolled-repair.md", fmt.Sprintf(`
		create function dispatch_test_refuse_version() returns trigger language plpgsql as $$
		begin raise exception 'the version is refused, so its upload rolls back'; end $$;
		create trigger dispatch_test_refuse_version before insert on artifact_versions for each row
			when (new.artifact_id in ('%s', '%s')) execute function dispatch_test_refuse_version()`, rolled, rolledRepair))
	upload("a replacement whose write rolls back", "rolled.md", "replaced\n", apitest.UploadBase(t, handler, rolled), http.StatusInternalServerError, "")
	counted("a replacement whose write rolls back", 0)
	upload("a repair whose write rolls back", "rolled-repair.md", "repaired\n", nil, http.StatusInternalServerError, "")
	counted("a repair whose write rolls back", 0)

	repaired := 0
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []string{"/issues/" + issue.Key, "/projects/COUNT"} {
			target := "/api/" + version + owner + "/artifacts"
			send := func(content string) string {
				t.Helper()
				answer := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]any{"name": version + "-repair.md", "content": content}, "alice")
				if answer.Code != http.StatusCreated {
					t.Fatalf("the upload of %q to %s: status=%d body=%s; want 201", content, target, answer.Code, answer.Body.String())
				}
				return apitest.DecodeBody[apitest.UploadedArtifact](t, answer).Artifact.ID
			}
			document := send("before\n")
			testserver.CorruptDocument(t, database, deps, document, corrupt)
			send("repaired\n")
			repaired++
			counted("a repair through "+target, repaired)
			if read := apitest.ReadDocumentPrecondition(t, handler, document); read.Markdown != "repaired\n" {
				t.Errorf("the document repaired through %s reads %q, want the uploaded text", target, read.Markdown)
			}
		}
	}

	apitest.SeedRoleDocumentAsFile(t, database.Pool, issue.Key, "plan.md", "file", "text/plain; charset=utf-8", []byte("The plan.\n"))
	upload("the conversion of plan.md, stored as a file, into the plan", "plan.md",
		"# Plan\n\n"+apitest.PlanTaskServing("t1", "dispatch://"+issue.Key+"/spec#b-r1"), nil, http.StatusCreated, "")
	counted("a role file's conversion", repaired)
}
