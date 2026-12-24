// version_schema_admission_test.go holds the routes' test of the admission by the stored schema
// version: a version that declares a schema version this build does not read is refused by that
// declaration before any parse, and each branch that parses a stored version then answers it as
// the branch answers an element this build does not know.
//
// The test reaches each branch only through a route, the browser editor's socket or a database
// write: it makes the table of the versions' forms itself (addVersionFormTable) and writes each
// declaration by SQL, in the version's form row.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const declaredAskText = "Intro.\n\n:::ask{#count urgency=\"low\" multiple=\"false\"}\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"

type declaredVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

func declaredVariants() []declaredVariant {
	reads := pmdoc.SchemaVersion()
	return []declaredVariant{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, newer: true},
		{name: "an unknown element declaring nothing", unknown: true, newer: true},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, newer: true},
	}
}

func requireDeclaredOutcome(t *testing.T, what string, v declaredVariant, response *httptest.ResponseRecorder, known int) {
	t.Helper()
	if v.newer {
		var refusal refusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		if response.Code != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
			t.Errorf("%s over %s answers %d %s, want 409 DOC_NEWER_CONTENT", what, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()))
		}
		return
	}
	if response.Code/100 != known/100 {
		t.Errorf("%s over %s answers %d %s, want %d", what, v.name, response.Code, abbreviateAnswer(response.Body.Bytes()), known)
	}
}

func declaredIssue(t *testing.T, handler http.Handler, project, spec string) model.Issue {
	t.Helper()
	response := createIssueRequest(t, handler, map[string]any{"project": project, "title": "A declared version", "spec": spec, "force": true})
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

const declaredWalkedBefore, declaredWalkedAfter = "The walk decides one way.", "The walk decides another way."

func declaredWalkedDecision(t *testing.T) (http.Handler, *store.Store, model.Issue, decisionDocument) {
	t.Helper()
	document := func(items int, words, reading string) string {
		var body strings.Builder
		for range items {
			body.WriteString("- x\n")
		}
		if reading == "" {
			body.WriteString("\n:::decision{#d1}\n" + words + "\n:::\n")
		} else {
			body.WriteString("\n::::decision{#d1}\n" + words + "\n\n:::reading{#g1}\n" + reading + "\n:::\n::::\n")
		}
		return body.String()
	}
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	addVersionFormTable(t, database)
	createReferenceAPIProject(t, handler, "SVD")
	issue := createSpecIssue(t, handler, "SVD", "A spec.\n")
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsUnderTheBlockBound-8, declaredWalkedBefore, ""), nil)
	walk := readDecisionDocument(t, database, issue.Key, "walk-md")
	if indexed := blockIndexVersion(t, database, walk.id); indexed == nil || *indexed != 1 {
		t.Fatalf("the first version of walk.md is indexed at %v, want 1, by its own write", indexed)
	}
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsOverTheBlockBound, declaredWalkedAfter, ""), nil)
	agentUploadAs(t, handler, issue.Key, "walk.md", document(itemsOverTheBlockBound, declaredWalkedAfter, "The agent reads it the other way."), nil)
	if indexed := blockIndexVersion(t, database, walk.id); indexed != nil {
		t.Fatalf("the later versions of walk.md left its blocks indexed at %d, want them owed", *indexed)
	}
	return handler, database, issue, walk
}

func halfDonePrune(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_checkpoints (artifact_id, ceiling)
		select artifact_id, max(version) from doc_updates where artifact_id = $1::uuid group by artifact_id
	`, artifactID); err != nil {
		t.Fatalf("checkpoint a prune of %s: %v", artifactID, err)
	}
	if written, err := database.Pool.Exec(context.Background(), `
		insert into doc_updates (artifact_id, version, update)
		select artifact_id, version + 1, update from doc_updates where artifact_id = $1::uuid order by version desc limit 1
	`, artifactID); err != nil || written.RowsAffected() != 1 {
		t.Fatalf("leave an update above the prune's ceiling of %s: %v", artifactID, err)
	}
}

const declaredBlockLink = "[the run](https://ci.test/runs/7)"

func declaredRewriteEnd(t *testing.T, database *store.Store, id string) (state, reason string) {
	t.Helper()
	testwait.Until(t, "ask "+id+"'s rewrite to end", func() (string, bool) {
		if err := database.Pool.QueryRow(context.Background(), `
			select state, coalesce(reason, '') from ask_rewrites where ask_id = $1::uuid`, id).Scan(&state, &reason); err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s (%q)", state, reason), state != model.RewriteRewriting
	})
	return state, reason
}

func decisionBlockText(request string) string {
	start := strings.Index(request, `<text kind="decision_block"`)
	if start < 0 {
		return ""
	}
	text, _, _ := strings.Cut(request[start:], "</text>")
	return text
}
