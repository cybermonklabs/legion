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

// declaredAskText is a document holding an ask block, whose opener (`:ask{`) the text routes read
// a stored version back for even where they serve no blocks.
const declaredAskText = "Intro.\n\n:::ask{#count urgency=\"low\" multiple=\"false\"}\nWhich count goes first?\n\n- Heron: The first.\n- Egret: The second.\n:::\n"

// declaredVariant is one row of what a stored version holds and declares: known elements alone or
// beside an element this build does not know (declaredNewerElement), and the schema version the
// row declares, 0 for none (schema_version null). newer is whether the branch answers it as
// unknown content: by the admission where it declares a version this build does not read, by the
// parse where it holds the element.
type declaredVariant struct {
	name     string
	unknown  bool
	declares int
	newer    bool
}

// declaredVariants is the five rows every branch is walked with: known elements declaring
// nothing; known elements declaring this build's schema version, which the admission passes;
// known elements declaring the version after it, which only the admission refuses, since the
// parse reads them; and an element this build does not know declaring nothing and declaring this
// build's version, which the parse refuses either way.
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

// requireDeclaredOutcome holds response, the answer of a route that parses a stored version, to
// the outcome of v: 409 DOC_NEWER_CONTENT, which the route answers an element this build does not
// know, where v is newer, and otherwise a status of the class of known (a 2xx for 200).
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

// declaredIssue creates an issue of project whose spec is spec, past the duplicate check
// (`force`), since the issue of each variant holds the same spec as the others.
func declaredIssue(t *testing.T, handler http.Handler, project, spec string) model.Issue {
	t.Helper()
	response := createIssueRequest(t, handler, map[string]any{"project": project, "title": "A declared version", "spec": spec, "force": true})
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue of %s: status=%d body=%s", project, response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

// declaredWalkedBefore and declaredWalkedAfter are the words of the decision d1 that
// declaredWalkedDecision's document holds at its first version and from its second on.
const declaredWalkedBefore, declaredWalkedAfter = "The walk decides one way.", "The walk decides another way."

// declaredWalkedDecision builds, on a server of its own, the document the decisions read walks
// past where the block index stands, as TestADecisionsWordsAndVersionAreReadPastWhereTheBlockIndexStands
// builds it: an agent's walk.md indexed at its first version by its own write, holding the
// decision d1 in the words declaredWalkedBefore, then owed its index by version 2, which changes
// d1's words to declaredWalkedAfter, and version 3, which writes a reading under it. It answers
// the server, its store, the issue and walk.md.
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

// halfDonePrune leaves document artifactID's stored history as a prune its crash left half done
// (docs.PgVersioned.PruneAfter): a checkpoint committed at the head the room holds, and one update
// above it that the prune had still to delete. The document's stamp is the checkpoint's ceiling
// (headVersion), which the version the room's history stands at holds, while the stored head a
// read compares the room with is the greatest update (readStoredHead), which the room is behind.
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

// declaredBlockLink is the link the question of declaredRewriteRecord's decision block holds:
// the document holds it as markdown, and the ask's row its text alone.
const declaredBlockLink = "[the run](https://ci.test/runs/7)"

// declaredRewriteEnd waits for ask id's Rewrite to leave rewriting, its one state that is not
// final, and answers the state it ends in and its reason. waitAskRewrite waits for one final state,
// so a Rewrite that ends in the other would hold the wait to the test binary's deadline; this one
// lets the subtest's own comparison name the wrong end.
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

// decisionBlockText is the record's text a model request's text shows of a decision block
// (Record.input): from `<text kind="decision_block"` up to the `</text>` that closes it, which no
// text of the record holds unescaped; "" where request shows none.
func decisionBlockText(request string) string {
	start := strings.Index(request, `<text kind="decision_block"`)
	if start < 0 {
		return ""
	}
	text, _, _ := strings.Cut(request[start:], "</text>")
	return text
}
