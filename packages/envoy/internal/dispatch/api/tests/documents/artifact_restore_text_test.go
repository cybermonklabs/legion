//go:build testhooks

package documents_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRestoreAnswersRestoreNotAvailable(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Restores withheld", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := apitest.UploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	marked := apitest.UploadDocument(t, handler, owner, "Marked notes", "# Marked\n\nWritten in.\n").Artifact
	picture := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact
	apitest.SeedExec(t, database, "a delete mark an earlier build wrote", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1::uuid, '2026-12-10T00:00:00Z', '{"kind":"user","id":"bob"}', 1)
	`, marked.ID)
	apitest.SeedExec(t, database, "an ask the delete withdrew", `
		insert into asks (issue_key, author, question, block_artifact_id, block_id, state, resolution)
		values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1', 'resolved',
			'{"kind":"document_deleted","reason":"Withdrawn by the delete of Marked notes.","actor":{"kind":"user","id":"bob"},"at":"2026-12-10T00:00:00Z"}')
	`, issue.Key, marked.ID)
	state := func() string {
		var read string
		if err := database.Pool.QueryRow(context.Background(), `
			select concat_ws(E'\n',
				(select string_agg(to_jsonb(a)::text, ',' order by a.id) from artifacts a where a.id = any($1::uuid[])),
				(select string_agg(n.id || ':' || n.state, ',' order by n.id) from graph_nodes n
				 where n.kind = 'artifact' and n.id in (select ref_key from artifacts where id = any($1::uuid[]))),
				(select string_agg(to_jsonb(d)::text, ',' order by d.artifact_id) from artifact_deletions d),
				(select string_agg(to_jsonb(k)::text, ',' order by k.id) from asks k where k.issue_key = $2),
				(select count(*)::text from artifact_versions),
				(select count(*)::text from doc_updates),
				(select count(*)::text from events))
		`, []string{marked.ID, live.ID}, issue.Key).Scan(&read); err != nil {
			t.Fatalf("read what a restore could write: %v", err)
		}
		return read
	}
	before := state()

	for _, version := range []string{"v1", "v2"} {
		for _, restore := range []struct {
			what     string
			id       string
			status   int
			code     string
			sentence string
		}{
			{what: "a document a mark names", id: marked.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not restored: this Dispatch does not restore documents yet", marked.Slug, marked.Name)},
			{what: "a live document", id: live.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE",
				sentence: fmt.Sprintf("artifact %s (%s) is not restored: this Dispatch does not restore documents yet", live.Slug, live.Name)},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+restore.id+"/restores", nil, "alice")
			code, text := testserver.RefusalOf(t, response)
			if response.Code != restore.status || code != restore.code || text != restore.sentence {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s %q", restore.what, version, response.Code,
					response.Body.String(), restore.status, restore.code, restore.sentence)
			}
		}
		for _, control := range []struct {
			what   string
			id     string
			status int
			code   string
		}{
			{what: "an id Dispatch does not hold", id: "00000000-0000-4000-8000-000000000000", status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
			{what: "a picture", id: picture.ID, status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH"},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+control.id+"/restores", nil, "alice")
			if code, _ := testserver.RefusalOf(t, response); response.Code != control.status || code != control.code {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s", control.what, version, response.Code,
					response.Body.String(), control.status, control.code)
			}
		}
	}

	if after := state(); after != before {
		t.Fatalf("the refused restores changed the marked document from %s to %s, want nothing written", before, after)
	}
	requireNoDeletionRow(t, database, live.ID)
}

func TestByIdTextOfAMissingDocumentAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Texts read by id", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := apitest.UploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	removed := apitest.EmptyDocument(t, handler, issue.Key, "Removed notes")
	apitest.RemovedDocument(t, handler, removed.ID)

	for _, missing := range []struct{ what, id string }{
		{what: "an id no document had", id: "00000000-0000-4000-8000-000000000000"},
		{what: "a removed document", id: removed.ID},
		{what: "a short id no document carries", id: "ffffffff"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+missing.id+"/text", nil, "alice")
		code, text := testserver.RefusalOf(t, response)
		const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
		if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
			t.Fatalf("the by-id text of %s: status=%d body=%s, want 404 ARTIFACT_TEXT_NOT_FOUND %q", missing.what, response.Code, response.Body.String(), kept)
		}
	}
	for _, other := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/artifacts/" + removed.ID},
		{http.MethodGet, "/api/v2/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v1/artifacts/" + removed.ID},
		{http.MethodDelete, "/api/v2/artifacts/" + removed.ID},
	} {
		response := apitest.DispatchRequest(t, handler, other.method, other.path, nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
			t.Fatalf("%s %s of the removed document: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", other.method, other.path, response.Code, response.Body.String())
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+live.ID+"/text", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the by-id text of a live document: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	bySlug := apitest.DispatchRequest(t, handler, http.MethodGet, owner+"/artifacts/"+removed.Slug+"/text", nil, "alice")
	if code, _ := testserver.RefusalOf(t, bySlug); bySlug.Code != http.StatusNotFound || code != "ARTIFACT_NOT_FOUND" {
		t.Fatalf("the text of the removed document by its slug: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND", bySlug.Code, bySlug.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestAByIdTextReadWhoseDocumentGoesMidReadAnswersTextNotFound(t *testing.T) {
	t.Parallel()
	gone := fmt.Errorf("read the document's count of deletes: %w", pgx.ErrNoRows)
	byID := httptest.NewRequest(http.MethodGet, "/api/v1/artifacts/0193b4c2-7d1e-7a00-8000-000000000001/text", nil)
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest((&api.ServerForTest{Server: &core.Server{}}), response, byID, documents.TextNotFoundForTest(gone))
	code, text := testserver.RefusalOf(t, response)
	const kept = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
	if response.Code != http.StatusNotFound || code != "ARTIFACT_TEXT_NOT_FOUND" || text != kept {
		t.Fatalf("the by-id read of a document whose row went mid-read answered %d %s, want 404 ARTIFACT_TEXT_NOT_FOUND %q",
			response.Code, response.Body.String(), kept)
	}
	other := errors.New("the database went away")
	if err := documents.TextNotFoundForTest(other); err != other {
		t.Fatalf("an error that is no missing row became %v, want it as it was", err)
	}
}

func TestARestoreIsAnsweredWhileTheDocumentsOwnerLockIsHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Restores beside a held lock", "# Spec\n")
	owner := "/api/v1/issues/" + issue.Key
	live := apitest.UploadDocument(t, handler, owner, "Live notes", "# Live\n\nWritten in.\n").Artifact
	untouched := apitest.EmptyDocument(t, handler, issue.Key, "Untouched notes")

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
	}
	defer holder.Rollback(context.Background())
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	removal := apitest.StartRequest(func() *httptest.ResponseRecorder { return apitest.RemoveDocument(t, handler, untouched.ID) })

	for _, version := range []string{"v1", "v2"} {
		for _, restore := range []struct {
			what, id, code string
			status         int
		}{
			{what: "a live document", id: live.ID, status: http.StatusConflict, code: "RESTORE_NOT_AVAILABLE"},
			{what: "an id Dispatch does not hold", id: "00000000-0000-4000-8000-000000000000", status: http.StatusNotFound, code: "ARTIFACT_NOT_FOUND"},
		} {
			pending := apitest.StartRequest(func() *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+restore.id+"/restores", nil, "alice")
			})
			testwait.Receive(t, fmt.Sprintf("the restore of %s at /api/%s, while the issue's owner lock is held", restore.what, version), pending.Done)
			if code, _ := testserver.RefusalOf(t, pending.Response); pending.Response.Code != restore.status || code != restore.code {
				t.Fatalf("restore %s at /api/%s: status=%d body=%s, want %d %s", restore.what, version,
					pending.Response.Code, pending.Response.Body.String(), restore.status, restore.code)
			}
		}
	}
	if removal.Finished() {
		t.Fatalf("the removal answered %s while the issue's owner lock was held, want it waiting on the lock", removal)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the issue's owner lock go: %v", err)
	}
	testwait.Receive(t, "the removal's answer, once the issue's owner lock went", removal.Done)
	if removal.Response.Code != http.StatusNoContent {
		t.Fatalf("the removal after the lock went: %s, want 204", removal)
	}
}
