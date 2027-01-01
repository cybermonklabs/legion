//go:build testhooks

package checks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type unreadableRig struct {
	handler  http.Handler
	database *store.Store
	clock    *resultRetryClock
}

func plainCheck(id, words string) string { return fmt.Sprintf(":::check{#%s}\n%s\n:::\n\n", id, words) }

func checkReference(issue, id string) string {
	return "dispatch://" + issue + "/artifact/verification-md#b-" + id
}

func (r *unreadableRig) upload(t *testing.T, issue, text string) string {
	t.Helper()
	return apitest.UploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", text).Artifact.ID
}

// breakVersion leaves a stored version with markdown in place of its text, or with no text where markdown is nil.
func (r *unreadableRig) breakVersion(t *testing.T, document string, version int, markdown *string) (restore func()) {
	t.Helper()
	var text string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select coalesce(markdown, artifact_version_text(artifact_id, number)) from artifact_versions where artifact_id = $1 and number = $2
	`, document, version).Scan(&text); err != nil {
		t.Fatalf("read version %d: %v", version, err)
	}
	if markdown == nil {
		if _, err := r.database.Pool.Exec(t.Context(), `
			delete from artifact_version_forms f using artifact_versions v
			where f.version_id = v.id and v.artifact_id = $1 and v.number = $2
		`, document, version); err != nil {
			t.Fatalf("delete the form of version %d: %v", version, err)
		}
	}
	write := func(markdown *string) {
		t.Helper()
		if _, err := r.database.Pool.Exec(t.Context(), `
			update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2
		`, document, version, markdown); err != nil {
			t.Fatalf("write the text of version %d: %v", version, err)
		}
	}
	write(markdown)
	return func() { write(&text) }
}

func (r *unreadableRig) stored(t *testing.T) (rows int) {
	t.Helper()
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from check_results`).Scan(&rows); err != nil {
		t.Fatalf("count the results: %v", err)
	}
	return rows
}

func (r *unreadableRig) requireTaken(t *testing.T, issue, login, named, checkIssue string) *httptest.ResponseRecorder {
	t.Helper()
	response := postResult(t, r.handler, r.clock, issue, login, named)
	if response.Code != http.StatusCreated {
		t.Fatalf("a result of %q by %s: status=%d body=%s, want 201", named, login, response.Code, response.Body)
	}
	if got := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.CheckIssueKey; got != checkIssue {
		t.Errorf("a result of %q by %s is of the check of %s, want %s", named, login, got, checkIssue)
	}
	return response
}

func (r *unreadableRig) requireRefused(t *testing.T, issue, login, named, code string, words ...string) {
	t.Helper()
	before := r.stored(t)
	response := postResult(t, r.handler, r.clock, issue, login, named)
	got, message := testserver.RefusalOf(t, response)
	if response.Code != http.StatusConflict || got != code {
		t.Fatalf("a result of %q by %s: status=%d body=%s, want 409 %s", named, login, response.Code, response.Body, code)
	}
	if wait := response.Header().Get("Retry-After"); (wait != "") != (code == "BLOCK_INDEX_OWED") {
		t.Errorf("a result of %q by %s answers %s with Retry-After %q", named, login, code, wait)
	}
	for _, word := range words {
		if !strings.Contains(message, word) {
			t.Errorf("a result of %q by %s answers %q, want it to name %q", named, login, message, word)
		}
	}
	if after := r.stored(t); after != before {
		t.Errorf("a refused result of %q by %s left %d results, want %d", named, login, after, before)
	}
}

func TestAResultWhileADocumentInScopeCannotBeRead(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	rig := &unreadableRig{handler: handler, database: database, clock: clock}
	newer := new(apitest.TourNewerContentVersion)
	for index, row := range []struct {
		name                   string
		parent, approved, owed bool
		markdown               *string
	}{
		{name: "the child's newest version, owed", owed: true, markdown: newer},
		{name: "the child's newest version, its text lost, owed", owed: true},
		{name: "the child's newest version, indexed", markdown: newer},
		{name: "the child's approved version, its draft owed", approved: true, owed: true, markdown: newer},
		{name: "the child's approved version, its draft indexed", approved: true, markdown: newer},
		{name: "the parent's newest version, owed", parent: true, owed: true, markdown: newer},
		{name: "the parent's newest version, indexed", parent: true, markdown: newer},
		{name: "the parent's approved version, its draft owed", parent: true, approved: true, owed: true, markdown: newer},
		{name: "the parent's approved version, its draft indexed", parent: true, approved: true, markdown: newer},
	} {
		t.Run(row.name, func(t *testing.T) {
			project := fmt.Sprintf("RESU%c", 'A'+index)
			parent := apitest.CreateInteractionIssue(t, handler, project, "The parent", "A spec\n").Key
			child := apitest.CreatedIssue(t, "the child", apitest.CreateIssueUnder(t, handler, project, "The child", parent, map[string]any{"spec": "A spec\n"})).Key
			readable, unreadable := parent, child
			if row.parent {
				readable, unreadable = child, parent
			}
			if row.approved {
				apitest.PublishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
			}
			rig.upload(t, readable, plainCheck("both", "The check of the document that can be read."))
			items := strings.Repeat("- item\n", blockBound)
			document, broken := rig.upload(t, unreadable, plainCheck("own", "The first words.")+items), 2
			if row.approved {
				apitest.ApproveVersion(t, handler, document, "alice", 1)
				broken = 1
			}
			rig.upload(t, unreadable, plainCheck("own", "The second words.")+items)
			if !row.owed {
				testserver.ReconcileBlockIndexPass(t, deps)
				apitest.RequireIndexedAt(t, database, document, 2)
			} else if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
				t.Fatalf("the document is indexed at v%d, want its index owed", *indexed)
			}
			restore := rig.breakVersion(t, document, broken, row.markdown)

			if row.owed {
				rig.requireRefused(t, child, "alice", "both", "BLOCK_INDEX_OWED", checkReference(readable, "both"), checkReference(unreadable, "both"))
				rig.requireTaken(t, child, "alice", checkReference(readable, "both"), readable)
				if !row.approved {
					rig.requireRefused(t, child, "alice", checkReference(unreadable, "own"), "BLOCK_INDEX_OWED", checkReference(unreadable, "own"), "new request")
				} else {
					rig.requireRefused(t, child, "alice", checkReference(unreadable, "own"), "DOC_NEWER_CONTENT")
				}
				restore()
				testserver.ReconcileBlockIndexPass(t, deps)
				apitest.RequireIndexedAt(t, database, document, 2)
			}
			rig.requireTaken(t, child, "alice", "both", readable)
		})
	}
}

func TestAResultPinnedToAVersionThatCannotBeRead(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	rig := &unreadableRig{handler: handler, database: database, clock: clock}
	issue := apitest.CreateInteractionIssue(t, handler, "RESU", "A pin to a version of a newer build", "A spec\n").Key
	document := rig.upload(t, issue, plainCheck("own", "The first words."))
	words := plainCheck("own", "The second words.")
	rig.upload(t, issue, words)
	apitest.RequireIndexedAt(t, database, document, 2)
	rig.breakVersion(t, document, 1, new(apitest.TourNewerContentVersion))

	pinned := checkReference(issue, "own") + "@v1"
	for range 2 {
		rig.requireRefused(t, issue, "alice", pinned, "DOC_NEWER_CONTENT")
	}
	rig.upload(t, issue, words+strings.Repeat("- item\n", blockBound))
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("the document is indexed at v%d, want its index owed", *indexed)
	}
	rig.requireRefused(t, issue, "alice", pinned, "BLOCK_INDEX_OWED", pinned)
}

func TestAnUnseenDocumentThatCannotBeReadStopsNoResult(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: clock, DeferBlockIndexBlocks: blockBound})
	rig := &unreadableRig{handler: handler, database: database, clock: clock}
	parent := apitest.CreateInteractionIssue(t, handler, "SECRET", "The parent", "A spec\n").Key
	apitest.CreateInteractionIssue(t, handler, "OPEN", "Another issue", "A spec\n")
	child := apitest.CreatedIssue(t, "the child", apitest.CreateIssueUnder(t, handler, "OPEN", "The child", parent, map[string]any{"spec": "A spec\n"})).Key
	rig.upload(t, child, plainCheck("both", "The child's check."))
	items := strings.Repeat("- item\n", blockBound)
	rig.upload(t, parent, plainCheck("own", "The first words.")+items)
	document := rig.upload(t, parent, plainCheck("own", "The second words.")+items)
	if indexed := apitest.BlockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("the parent's document is indexed at v%d, want its index owed", *indexed)
	}
	rig.breakVersion(t, document, 2, new(apitest.TourNewerContentVersion))
	testserver.MakeProjectPrivate(t, database, deps, "SECRET")

	if answer := rig.requireTaken(t, child, "bob", "both", child).Body.String(); strings.Contains(answer, parent) || strings.Contains(answer, document) {
		t.Errorf("the answer to bob, who may not see %s, names it: %s", parent, answer)
	}
	rig.requireRefused(t, child, "alice", "both", "BLOCK_INDEX_OWED", checkReference(parent, "both"))
}
