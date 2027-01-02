//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func settleDocumentVersion(database *store.Store, documents docs.API, artifactID string, actor model.Actor) (docs.VersionResult, error) {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return docs.VersionResult{}, err
	}
	defer tx.Rollback(ctx)
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	version, err := documents.SnapshotVersion(joined, artifactID, actor)
	if err != nil {
		return version, err
	}
	return version, ledger.Commit(ctx)
}

func assertRemovalRefused(t *testing.T, handler http.Handler, contract *testserver.TourContract, removeV2 core.ApiRouteForTest, database *store.Store, what string, document model.Artifact, status int, code, sentence string) {
	t.Helper()
	before, err := json.Marshal(readArtifact(t, handler, document.ID))
	if err != nil {
		t.Fatalf("encode %s before its refusal: %v", what, err)
	}
	for _, version := range []string{"v1", "v2"} {
		response := removalAt(t, handler, version, document.ID)
		refusal := apitest.DecodeBody[core.ErrorBody](t, response)
		if response.Code != status || refusal.Code != code || refusal.Error != sentence {
			t.Fatalf("remove %s at /api/%s: status=%d body=%s, want %d %s %q", what, version, response.Code, response.Body.String(), status, code, sentence)
		}
		if version == "v2" {
			contract.Hold(t, removeV2, response)
		}
	}
	after, err := json.Marshal(readArtifact(t, handler, document.ID))
	if err != nil {
		t.Fatalf("encode %s after its refusal: %v", what, err)
	}
	if string(after) != string(before) {
		t.Fatalf("%s after the refusal is\n%s\nand before it was\n%s", what, after, before)
	}
	requireNoDeletionRow(t, database, document.ID)
}

func notUntouchedSentence(document model.Artifact, reason string) string {
	return fmt.Sprintf("artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		document.Slug, document.Name, reason)
}

func assertCitedFromAnAskPartAlone(t *testing.T, database *store.Store, document model.Artifact) {
	t.Helper()
	var parts, others int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*)::int from ask_block_refs where to_kind = 'artifact' and to_id = $1),
		       (select count(*)::int from refs where to_kind = 'artifact' and to_id = $1)
		     + (select count(*)::int from block_refs where to_kind = 'artifact' and to_id = $1)
	`, document.RefKey).Scan(&parts, &others); err != nil {
		t.Fatalf("read what cites %s: %v", document.Slug, err)
	}
	if parts != 1 || others != 0 {
		t.Fatalf("%s is cited by %d ask parts and %d rows of refs and block_refs, want one ask part and nothing else",
			document.Slug, parts, others)
	}
}

func TestAnUntouchedDocumentIsRemovedWholeAndATouchedOneIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	spec := apitest.CreateInteractionIssue(t, handler, "TEST", "A spec of its own", "# Spec\n\nA passage.\n")
	ctx := context.Background()
	contract, removeV2 := testserver.NewTourContract(t), apptest.TableRoute(t, "DELETE /api/v2/artifacts/{id}")

	for _, version := range []string{"v1", "v2"} {
		t.Run("the document goes whole at /api/"+version+" and the issue keeps its record of it", func(t *testing.T) {
			issue := apitest.TitleIssue(t, handler, "A document made by mistake at "+version)
			owner := "/api/v1/issues/" + issue.Key
			document := apitest.EmptyDocument(t, handler, issue.Key, "Lauch notes")
			reference := "dispatch://" + issue.Key + "/artifact/" + document.Slug

			removed := removalAt(t, handler, version, document.ID)
			if removed.Code != http.StatusNoContent || removed.Body.Len() != 0 {
				t.Fatalf("remove the untouched document at /api/%s: status=%d body=%s, want 204 and no body",
					version, removed.Code, removed.Body.String())
			}
			if version == "v2" {
				contract.Hold(t, removeV2, removed)
			}

			for _, path := range []string{owner + "/artifacts", owner + "/artifacts?include_deleted=true"} {
				list := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
				if list.Code != http.StatusOK {
					t.Fatalf("list the issue's documents (%s): status=%d body=%s", path, list.Code, list.Body.String())
				}
				for _, listed := range apitest.DecodeBody[[]documentkit.ArtifactRead](t, list) {
					if listed.ID == document.ID {
						t.Fatalf("%s still holds %s: %s", path, document.ID, list.Body.String())
					}
				}
			}
			for _, gone := range []struct{ what, path string }{
				{what: "the read by id", path: "/api/v2/artifacts/" + document.ID},
				{what: "the read by slug", path: owner + "/artifacts/" + document.Slug},
			} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, gone.path, nil, "alice")
				if refusal := apitest.DecodeBody[core.ErrorBody](t, response); response.Code != http.StatusNotFound || refusal.Code != "ARTIFACT_NOT_FOUND" {
					t.Fatalf("%s of the removed document: status=%d body=%s, want 404 ARTIFACT_NOT_FOUND",
						gone.what, response.Code, response.Body.String())
				}
			}
			if node := apitest.GraphRequest(t, handler, url.Values{"to": {reference}}); node.Code == http.StatusOK {
				t.Fatalf("%s still answers a node: %s", reference, node.Body.String())
			}

			var removals []model.ArtifactRemovalEventPayload
			types := map[string]int{}
			for _, event := range readIssueEvents(t, handler, issue.Key) {
				types[event.Type]++
				if event.Type == "artifact.removed" {
					removals = append(removals, servedPayload[model.ArtifactRemovalEventPayload](t, event))
				}
			}
			if len(removals) != 1 || removals[0].Artifact.Name != "Lauch notes" || removals[0].Artifact.Slug != document.Slug ||
				removals[0].Artifact.ID != document.ID {
				t.Fatalf("the issue's artifact.removed events = %#v, want one carrying the name and slug of %s", removals, document.ID)
			}
			if types["artifact.created"] == 0 || types["artifact.restored"] != 0 {
				t.Fatalf("the issue's log holds the event types %v, want artifact.created and no artifact.restored", types)
			}
			bare := document
			bare.Versions, bare.Approval = nil, nil
			want, err := json.Marshal(map[string]any{"artifact": bare})
			if err != nil {
				t.Fatalf("encode the removed document: %v", err)
			}
			var stored []byte
			if err := database.Pool.QueryRow(ctx, `
				select payload from events where issue_key = $1 and type = 'artifact.removed'
			`, issue.Key).Scan(&stored); err != nil {
				t.Fatalf("read the stored artifact.removed payload: %v", err)
			}
			if !apitest.SameJSON(t, stored, want) {
				t.Fatalf("the stored artifact.removed payload = %s, want %s", stored, want)
			}
			var ownRows int
			if err := database.Pool.QueryRow(ctx, `
				select count(*)::int from events
				where issue_key = $1 and type in ('artifact.created', 'artifact.removed')
				  and payload->'artifact'->>'id' = $2 and artifact_id is null
			`, issue.Key, document.ID).Scan(&ownRows); err != nil {
				t.Fatalf("count the removed document's own events: %v", err)
			}
			if ownRows != 2 {
				t.Fatalf("the issue holds %d issue-owned events of %s carrying no artifact id, want 2", ownRows, document.ID)
			}

			assertNoRowNamesTheDocument(t, database, document.ID)
		})
	}

	t.Run("a document that holds something, or that something names, is refused", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "Refused removals")
		owner := "/api/v1/issues/" + issue.Key

		written := apitest.UploadDocument(t, handler, owner, "Written notes", "# Notes\n\nA passage.\n").Artifact
		typed := apitest.EmptyDocument(t, handler, issue.Key, "Typed notes")
		if _, err := apitest.ReplaceDocumentText(database, deps.Docs, typed.ID, "# Typed\n\nA passage.\n",
			model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("type into the document's room: %v", err)
		}
		commented := apitest.EmptyDocument(t, handler, issue.Key, "Commented notes")
		asked := apitest.EmptyDocument(t, handler, issue.Key, "Asked notes")
		approved := apitest.EmptyDocument(t, handler, issue.Key, "Approved notes")
		reviewed := apitest.EmptyDocument(t, handler, issue.Key, "Reviewed notes")
		checked := apitest.EmptyDocument(t, handler, issue.Key, "Checked notes")
		read := apitest.EmptyDocument(t, handler, issue.Key, "Read notes")
		cited := apitest.EmptyDocument(t, handler, issue.Key, "Cited notes")
		plan := apitest.UploadDocument(t, handler, owner, "plan.md", "# Plan\n").Artifact
		picture := apitest.UploadImage(t, handler, issue.Key, "diagram.png", "pixels").Artifact

		apitest.SeedExec(t, database, "a comment anchored in a document", `
			insert into comments (issue_key, author, body, anchor)
			values ($1, '{"kind":"user","id":"alice"}', 'A remark on the notes.', jsonb_build_object('artifact_id', $2::text))
		`, issue.Key, commented.ID)
		apitest.SeedExec(t, database, "an ask written back as a question block", `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ($1, '{"kind":"user","id":"alice"}', 'Which way?', $2::uuid, 'q1')
		`, issue.Key, asked.ID)
		if requested := apitest.SessionRequest(t, handler, http.MethodPost,
			"/api/v2/artifacts/"+approved.ID+"/approval-requests", map[string]any{"actor": apitest.SessionActor()}); requested.Code != http.StatusCreated {
			t.Fatalf("request approval of the empty document: status=%d body=%s", requested.Code, requested.Body.String())
		}
		apitest.SeedExec(t, database, "a review of a document", `
			insert into artifact_reviews (artifact_id, version, state, actor)
			values ($1::uuid, 1, 'approved', '{"kind":"user","id":"alice"}')
		`, reviewed.ID)
		apitest.SeedExec(t, database, "a check result naming a document", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			                           check_version, check_sha256, role, commit_sha, verdict, actor)
			values ($1, $1, $2::uuid, 'c-removal', 1, repeat('0', 64), 'implementer', repeat('a', 40), 'pass',
			        '{"kind":"user","id":"alice"}')
		`, issue.Key, checked.ID)
		if marked := apitest.DispatchRequest(t, handler, http.MethodPut,
			"/api/v1/me/documents/"+read.ID+"/read", map[string]any{"version": 1}, "alice"); marked.Code != http.StatusOK &&
			marked.Code != http.StatusNoContent {
			t.Fatalf("mark the document read: status=%d body=%s", marked.Code, marked.Body.String())
		}
		apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
			"body": "See dispatch://" + issue.Key + "/artifact/" + cited.Slug + " for the rest.",
		}, "alice")

		blockCited := apitest.EmptyDocument(t, handler, issue.Key, "Block cited notes")
		apitest.UploadDocument(t, handler, owner, "Citing notes",
			"# Citing\n\nSee dispatch://"+issue.Key+"/artifact/"+blockCited.Slug+".\n")

		askCited := apitest.EmptyDocument(t, handler, issue.Key, "Ask cited notes")
		opened := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "Which way?",
			"options": []map[string]string{
				{"label": "The notes' way", "description": "As dispatch://" + issue.Key + "/artifact/" + askCited.Slug + " has it."},
				{"label": "Another way"},
			},
		}, "alice")
		if opened.Code != http.StatusCreated {
			t.Fatalf("open the ask citing %s: status=%d body=%s", askCited.Slug, opened.Code, opened.Body.String())
		}
		assertCitedFromAnAskPartAlone(t, database, askCited)

		named := apitest.EmptyDocument(t, handler, issue.Key, "Named notes")
		if version := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+named.ID+"/versions",
			map[string]any{"summary": "The notes as they stand"}, "alice"); version.Code != http.StatusCreated {
			t.Fatalf("name a version of the empty document: status=%d body=%s", version.Code, version.Body.String())
		}

		var versionlessID string
		if err := database.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'TEST', 'versionless-md', 'versionless.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text
		`, issue.Key).Scan(&versionlessID); err != nil {
			t.Fatalf("write a document row holding no version: %v", err)
		}
		versionless := apitest.ReadDocument(t, handler, versionlessID)

		for _, refused := range []struct {
			what     string
			document model.Artifact
			reason   string
		}{
			{what: "a document whose version holds words", document: written, reason: "its first version is not empty"},
			{what: "a document that holds a named version as well", document: named, reason: "it holds more than one version"},
			{what: "a document row that holds no version", document: versionless, reason: "it holds no version at all"},
			{what: "a document whose edit has not settled", document: typed, reason: "an edit of it has not settled"},
			{what: "a document a comment points at", document: commented, reason: "a comment points at it"},
			{what: "a document an ask points at", document: asked, reason: "an ask points at it"},
			{what: "a document an approval request points at", document: approved, reason: "an approval request points at it"},
			{what: "a document a review points at", document: reviewed, reason: "a review points at it"},
			{what: "a document a check result points at", document: checked, reason: "a check result points at it"},
			{what: "a document a person has read", document: read, reason: "a person has read it"},
			{what: "a document a comment cites", document: cited, reason: "something in Dispatch links to it"},
			{what: "a document another document's block cites", document: blockCited, reason: "something in Dispatch links to it"},
			{what: "a document an ask's option cites", document: askCited, reason: "something in Dispatch links to it"},
			{what: "a document that plays a role", document: plan, reason: "it plays the " + model.ArtifactRolePlan + " role"},
			{what: "a picture", document: picture, reason: "it is a " + picture.Kind + " and not a document"},
		} {
			assertRemovalRefused(t, handler, contract, removeV2, database, refused.what, refused.document, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED",
				notUntouchedSentence(refused.document, refused.reason))
		}

		specDocument := apitest.ReadDocument(t, handler, spec.PrimaryArtifactID)
		assertRemovalRefused(t, handler, contract, removeV2, database, "the issue's spec", specDocument,
			http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED", notUntouchedSentence(specDocument, "it is the issue's spec"))
	})

	t.Run("an append in flight while the removal runs refuses it", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A document written in mid-removal")
		document := apitest.EmptyDocument(t, handler, issue.Key, "Raced notes")

		appending, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append in flight: %v", err)
		}
		defer appending.Rollback(context.Background())
		if _, err := appending.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, document.ID); err != nil {
			t.Fatalf("hold the document's room lock: %v", err)
		}
		appended, err := appending.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select $1::uuid, max(version) + 1, (array_agg(update order by version desc))[1], true
			from doc_updates where artifact_id = $1::uuid
		`, document.ID)
		if err != nil {
			t.Fatalf("append to the document while the removal runs: %v", err)
		}
		if appended.RowsAffected() != 1 {
			t.Fatalf("the append in flight stored %d rows, want the one row a browser's keystroke stores", appended.RowsAffected())
		}

		removals := make(chan *httptest.ResponseRecorder, 1)
		go func() { removals <- apitest.RemoveDocument(t, handler, document.ID) }()
		apitest.WaitForDatabaseLocks(t, appending, 1)
		select {
		case answered := <-removals:
			t.Fatalf("the removal answered status=%d body=%s while an append of the document was in flight; it answers only once the append has committed or rolled back",
				answered.Code, answered.Body.String())
		default:
		}

		if err := appending.Commit(ctx); err != nil {
			t.Fatalf("commit the append in flight: %v", err)
		}
		response := apitest.AwaitResponse(t, removals)
		refusal := apitest.DecodeBody[core.ErrorBody](t, response)
		sentence := notUntouchedSentence(document, "an edit of it has not settled")
		if response.Code != http.StatusConflict || refusal.Code != "ARTIFACT_NOT_UNTOUCHED" || refusal.Error != sentence {
			t.Fatalf("the removal after the append committed: status=%d body=%s, want 409 ARTIFACT_NOT_UNTOUCHED %q",
				response.Code, response.Body.String(), sentence)
		}
		if held := readArtifact(t, handler, document.ID); held.ID != document.ID {
			t.Fatalf("the document after the refused removal = %#v, want %s", held, document.ID)
		}
		requireNoDeletionRow(t, database, document.ID)
	})

	t.Run("a project's document is not removed", func(t *testing.T) {
		document := testserver.CreateProjectDocument(t, handler, "TEST", "A project runbook", "# Runbook\n")
		assertRemovalRefused(t, handler, contract, removeV2, database, "a project's document", document, http.StatusBadRequest, "ARTIFACT_PROJECT_DOCUMENT",
			fmt.Sprintf("artifact %s (%s) belongs to project %s; a project's document is not removed",
				document.Slug, document.Name, document.Project))
	})

	t.Run("the owner's refusals and the person scope come first", func(t *testing.T) {
		issue := apitest.TitleIssue(t, handler, "A closed issue's document")
		closed := apitest.EmptyDocument(t, handler, issue.Key, "Closed notes")
		open := apitest.TitleIssue(t, handler, "Who removes a document")
		scoped := apitest.EmptyDocument(t, handler, open.Key, "Scoped notes")

		for _, version := range []string{"v1", "v2"} {
			want := apicode.OAuthScopeRequired.V1Name()
			if version == "v2" {
				want = apicode.OAuthScopeRequired.Name()
			}
			for _, id := range []string{scoped.ID, "00000000-0000-4000-8000-000000000000"} {
				shared := apitest.SessionRequest(t, handler, http.MethodDelete, "/api/"+version+"/artifacts/"+id, nil)
				if version == "v2" {
					contract.HoldStatusOrDefault(t, removeV2, shared)
				}
				if refusal := apitest.DecodeBody[core.ErrorBody](t, shared); shared.Code != http.StatusForbidden || refusal.Code != want {
					t.Fatalf("a shared token's removal of %s at /api/%s: status=%d body=%s, want 403 %s", id, version, shared.Code, shared.Body.String(), want)
				}
			}
		}
		if held := readArtifact(t, handler, scoped.ID); held.ID != scoped.ID {
			t.Fatalf("the document after the refused removal = %#v, want %s", held, scoped.ID)
		}
		requireNoDeletionRow(t, database, scoped.ID)

		apitest.CloseIssue(t, handler, issue.Key)
		for _, version := range []string{"v1", "v2"} {
			response := removalAt(t, handler, version, closed.ID)
			if refusal := apitest.DecodeBody[core.ErrorBody](t, response); response.Code != http.StatusConflict || refusal.Code != "ISSUE_CLOSED" {
				t.Fatalf("a removal at /api/%s on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", version, response.Code, response.Body.String())
			}
			if version == "v2" {
				contract.Hold(t, removeV2, response)
			}
		}
		if held := readArtifact(t, handler, closed.ID); held.ID != closed.ID {
			t.Fatalf("the closed issue's document after the refusal = %#v, want %s", held, closed.ID)
		}
		requireNoDeletionRow(t, database, closed.ID)
	})

	t.Run("the removal closes the document's room", func(t *testing.T) {
		roomClock, logs := clocktest.New(time.Now()), &storetest.LockedLog{}
		roomHandler, roomDatabase, deps := testserver.NewTestServer(t, testserver.TestServerOptions{
			DocumentClock: roomClock, DocumentLogger: slog.New(slog.NewTextHandler(logs, nil)),
		})
		documents, ok := deps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
		}
		issue := apitest.CreateInteractionIssue(t, roomHandler, "ROOM", "A room of its own", "# Spec\n")
		document := apitest.EmptyDocument(t, roomHandler, issue.Key, "Room notes")

		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}
		version, err := settleDocumentVersion(roomDatabase, documents, document.ID, model.Actor{Kind: "user", ID: "alice"})
		if err != nil || version.Wrote {
			t.Fatalf("the settlement pass over the untouched document wrote %#v (%v); want nothing written", version, err)
		}
		if rooms := documents.ResidentRooms(); !slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds the rooms %v, and not %s, whose room the removal must close", rooms, document.ID)
		}

		apitest.RemovedDocument(t, roomHandler, document.ID)
		from := logs.Len()

		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process still holds the room of the removed document %s: %v", document.ID, rooms)
		}
		apitest.SettleArmed(t, "the settlements the room's service had armed at the removal to run", roomClock)
		if said := apitest.LoggedSince(logs, from, document.ID); slices.Contains(documents.ResidentRooms(), document.ID) || said != "" {
			t.Fatalf("the service read the removed document %s again: rooms=%v log=%s",
				document.ID, documents.ResidentRooms(), said)
		}
		assertNoRowNamesTheDocument(t, roomDatabase, document.ID)
	})

	t.Run("a settlement queued behind the removal finds the document gone and says nothing", func(t *testing.T) {
		logs := &storetest.LockedLog{}
		queueHandler, queueDatabase, queueDeps := testserver.NewTestServer(t, testserver.TestServerOptions{
			Settle: apitest.PastTheRun, DocumentLogger: slog.New(slog.NewTextHandler(logs, nil)),
		})
		documents, ok := queueDeps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the test server's document service is %T, which holds no rooms to settle", queueDeps.Docs)
		}
		issue := apitest.CreateInteractionIssue(t, queueHandler, "QUEUE", "A document settled as it goes", "# Spec\n")
		document := apitest.EmptyDocument(t, queueHandler, issue.Key, "Queued notes")
		if text, err := documents.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("read the live document = %q, %v; want the empty document it was made as", text, err)
		}

		holder, err := queueDatabase.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction holding the issue's owner lock: %v", err)
		}
		defer holder.Rollback(context.Background())
		if err := store.LockOwner(ctx, holder, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}
		from := logs.Len()
		removal := apitest.StartRequest(func() *httptest.ResponseRecorder { return apitest.RemoveDocument(t, queueHandler, document.ID) })
		awaitLockWaits(t, ctx, queueDatabase, "the removal never queued for the issue's owner lock", func(waiting func(string) int) bool {
			return waiting(store.OwnerLockStatement) == 1
		})
		documents.SettleNow(document.ID)
		if _, early := storetest.AwaitWriterInMemory(t, queueDatabase, "the settlement behind the removal", removal.Done); early {
			t.Fatalf("the removal answered %s while another transaction held the issue", removal)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the issue's owner lock go: %v", err)
		}
		testwait.Receive(t, "the removal's answer, once the issue's owner lock went", removal.Done)
		if removal.Response.Code != http.StatusNoContent {
			t.Fatalf("remove the document: %s, want 204 and no body", removal)
		}
		if err := documents.Quiesce(ctx); err != nil {
			t.Fatalf("wait for the settlements under way: %v", err)
		}
		if before := logs.String()[:from]; !strings.Contains(before, "dispatch: document rooms' limits") {
			t.Fatalf("the log read holds no line the document service wrote before the removal of %s, so it is not the service's log; it read:\n%s",
				document.ID, logs.String())
		}
		if said := apitest.LoggedSince(logs, from, document.ID); said != "" {
			t.Fatalf("the settlement queued behind the removal of %s went on against the row that has gone:\n%s", document.ID, said)
		}
		if rooms := documents.ResidentRooms(); slices.Contains(rooms, document.ID) {
			t.Fatalf("this process holds a room of the removed document %s: %v", document.ID, rooms)
		}
		assertNoRowNamesTheDocument(t, queueDatabase, document.ID)
	})
}

// TestADocumentThatOnlyADirectPostNamesIsRemoved: a direct post, a comment of no issue and no
// document, counts as no reference of what it names, so an empty document that such a post alone
// links to, whole and at a block, is untouched, and DELETE removes it at each version. Once a comment
// of an issue names such a document too, each version refuses the removal, as something links to it.
func TestADocumentThatOnlyADirectPostNamesIsRemoved(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An issue with empty documents", "# Spec\n\nA passage.\n")
	post := apitest.SeedDirectPost(t, database)
	named := func(name string) model.Artifact {
		t.Helper()
		document := apitest.EmptyDocument(t, handler, issue.Key, name)
		apitest.SeedPostLink(t, database, post, "artifact", document.RefKey)
		apitest.SeedPostLink(t, database, post, "block", document.RefKey+"#b1")
		return document
	}

	for _, version := range []string{"v1", "v2"} {
		if removed := removalAt(t, handler, version, named("Notes of "+version).ID); removed.Code != http.StatusNoContent {
			t.Errorf("remove a document that a direct post alone names at /api/%s: status=%d body=%s, want 204", version, removed.Code, removed.Body.String())
		}
	}

	cited := named("Cited notes")
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "See dispatch://" + issue.Key + "/artifact/" + cited.Slug + " for the rest.",
	}, "alice")
	assertRemovalRefused(t, handler, testserver.NewTourContract(t), apptest.TableRoute(t, "DELETE /api/v2/artifacts/{id}"), database,
		"a document that a direct post and a comment name", cited, http.StatusConflict, "ARTIFACT_NOT_UNTOUCHED",
		notUntouchedSentence(cited, "something in Dispatch links to it"))
}
