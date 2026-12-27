package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestExplainSearchExplainsTheStatementTheSearchSends(t *testing.T) {
	t.Parallel()
	const title, spec, words = "Celestial navigation device maintenance", "Celestial navigation upkeep notes.", "celestial navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		words:                           queryVector(),
	}}
	residency := NewMeaningVectorResidency()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, meaningVectors: residency})
	served.meaningArmsInline = true
	// The server reads the fill's record once and keeps a done answer; read here, before the issue's
	// create, whose related-item check would read it under the check's own deadline, and a read that
	// deadline cut off answers not done for a second, in which a search would take the statements of
	// before the fill while ExplainSearch, reading the record itself, takes the filled ones.
	if !served.meaningVectorsFilled(t.Context()) {
		t.Fatal("the server reads the meaning vector fill not done on a database whose fill is done")
	}
	createInteractionIssue(t, handler, "PLAN", title, spec)
	processAllPending(t, database, embedder)
	// Settled first, so nothing writes the issue or its spec between a search and its explain, and
	// the BM25 read the explain makes answers what the search's read answered.
	awaitSettledDocuments(t, database)

	for _, row := range []struct {
		name    string
		query   url.Values
		request SearchPlanRequest
		// arm is the arm whose exact projects must hold PLAN, nil for a search by keywords alone; warm
		// is whether a pass has read PLAN's graphs before the search. PLAN holds fewer copies of a
		// kind than its kind's bound, so its arms read it exactly, warm or not.
		arm  *meaningVectorArmKind
		warm bool
	}{
		{"issues by meaning", url.Values{"q": {words}, "kind": {"issue"}},
			SearchPlanRequest{Words: words, Kind: "issue", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, meaningVectorIssueArm, false},
		{"issues by keywords alone", url.Values{"q": {words}, "kind": {"issue"}, "keywords_only": {"true"}},
			SearchPlanRequest{Words: words, Kind: "issue", KeywordsOnly: true, MeaningVectorArms: true}, nil, false},
		{"documents by meaning", url.Values{"q": {words}, "kind": {"document"}},
			SearchPlanRequest{Words: words, Kind: "document", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, &meaningVectorDocumentArm, false},
		{"documents by meaning, PLAN's graphs warm", url.Values{"q": {words}, "kind": {"document"}},
			SearchPlanRequest{Words: words, Kind: "document", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, &meaningVectorDocumentArm, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			vectors := row.arm != nil
			if row.warm {
				graphs(t, database)
				residency.Prewarm(t.Context(), database, time.Minute)
				if resident := residentProjects(t, database); !slices.Contains(resident, "PLAN") {
					t.Fatalf("the pass records %v resident, not PLAN", resident)
				}
			}
			target := "/api/v2/search-results?" + row.query.Encode()
			id := searchIDOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
			served.detached.Wait()

			plan, err := ExplainSearch(t.Context(), database.Pool, row.request)
			if err != nil {
				t.Fatalf("ExplainSearch of the search %s: %v", target, err)
			}
			answer := plan.Arguments
			if strings.Contains(plan.Statement, "meaning_vector_graphs as") {
				bound := len(meaningVectorFormArms)
				if strings.Contains(plan.Statement, meaningVectorIssueArm.name+" as (\n  select * from jsonb_to_recordset(") {
					bound = len(meaningVectorArmKinds)
				}
				reached := 2*len(meaningVectorArmKinds) + 1
				if len(answer) < reached+1+bound {
					t.Fatalf("ExplainSearch binds %d arguments, fewer than what the arms reach and their rows", len(answer))
				}
				reach, p := answer[len(answer)-reached-1-bound:], meaningVectorParams{first: 1}
				if exact, _ := reach[p.exact(row.arm)-1].([]string); vectors && !slices.Contains(exact, "PLAN") {
					t.Fatalf("ExplainSearch binds the %s arm's exact projects %s, without PLAN", row.arm.name, searchPlanValue(reach[p.exact(row.arm)-1]))
				}
				answer = answer[:len(answer)-reached-1-bound]
			} else if vectors {
				t.Fatalf("ExplainSearch answers a statement that binds no queue's rows, where the search runs its queue: %s", plan.Statement)
			}
			if vectors && len(plan.Items) == 0 {
				t.Errorf("ExplainSearch answers no item of the search's meaning queue")
			}
			for _, item := range plan.Items {
				if !strings.Contains(string(item.Plan), "Actual Rows") {
					t.Errorf("ExplainSearch answers the %s item of %s's %s slice with no executed plan: %s", item.Kind, item.Project, item.Graph, item.Plan)
				}
			}
			if len(answer) > 0 {
				if _, counted := answer[len(answer)-1].(int64); counted {
					answer = answer[:len(answer)-1]
				}
			}
			if len(answer) == 0 {
				t.Fatal("ExplainSearch binds no issue-placement setting")
			}
			if added, ok := answer[len(answer)-1].(bool); !ok || added {
				t.Fatalf("ExplainSearch binds issue placement %v, want false for the default server", answer[len(answer)-1])
			}
			answer = answer[:len(answer)-1]
			if len(answer) < 4 {
				t.Fatalf("ExplainSearch binds %d arguments, fewer than the BM25 read's answer alone", len(plan.Arguments))
			}
			if ids, _ := answer[len(answer)-2].([]string); len(ids) == 0 {
				t.Fatalf("the BM25 read found no candidate for %q, so no read's answer is compared", words)
			}
			if record := oneSearchRecord(t, database, "id = $1::uuid", id); plan.Shape != record.Shape {
				t.Errorf("ExplainSearch answers the shape %q, and the search's record names %q", plan.Shape, record.Shape)
			}
			if vectors := strings.HasSuffix(plan.Shape, searchShapeVectors); vectors != (row.arm != nil) {
				t.Errorf("ExplainSearch answers the shape %q, which runs the queue: %t; want %t", plan.Shape, vectors, row.arm != nil)
			}
			var root map[string]json.RawMessage
			if err := json.Unmarshal(explaintest.OnePlan(t, plan.Plan), &root); err != nil {
				t.Fatalf("decode the plan's root: %v", err)
			}
			if _, analyzed := root["Actual Rows"]; !analyzed {
				t.Errorf("the plan's root holds no Actual Rows, so the statement was not executed:\n%s", plan.Plan)
			}
		})
	}
	// A server with the arms off (DISPATCH_MEANING_VECTOR_ARMS off) sends the set's own forms for a
	// search of documents, and runs no queue, so ExplainSearch asked for such a server explains them,
	// on the same database where the rows above explained the queue's forms: the same request with
	// MeaningVectorArms set is the control.
	t.Run("documents by meaning, the arms off", func(t *testing.T) {
		request := SearchPlanRequest{Words: words, Kind: "document", Vector: queryVector(), Embedder: embedder.Identity()}
		off, err := ExplainSearch(t.Context(), database.Pool, request)
		if err != nil {
			t.Fatalf("ExplainSearch with the arms off: %v", err)
		}
		request.MeaningVectorArms = true
		on, err := ExplainSearch(t.Context(), database.Pool, request)
		if err != nil {
			t.Fatalf("ExplainSearch with the arms on: %v", err)
		}
		documents, _ := parseSearchKinds([]string{"document"})
		own, _ := meaningStatementFor(&documents.statements().searchMeaningForms, "", false, false)
		if off.Shape != searchShapeMeaningEvery || off.Statement != own || len(off.Items) != 0 {
			t.Errorf("with the arms off ExplainSearch answers the shape %q, the set's own form %t and %d items, want %q, the own form and none",
				off.Shape, off.Statement == own, len(off.Items), searchShapeMeaningEvery)
		}
		if on.Shape != searchShapeMeaningEvery+searchShapeVectors || on.Statement == own || len(on.Items) == 0 {
			t.Errorf("control: with the arms on ExplainSearch answers the shape %q, the set's own form %t and %d items, want %q, a form that binds the queue's rows and its items",
				on.Shape, on.Statement == own, len(on.Items), searchShapeMeaningEvery+searchShapeVectors)
		}
	})
}

// TestExplainSearchRefusesARequestNoSearchTakes holds ExplainSearch to refusing, before it opens a
// transaction, a request whose search the route would not take or whose statement binds no such
// value: a vector or an embedder beside keywords alone, a search by meaning with no vector or no
// embedder, a kind the search index does not hold, and words the route refuses. The controls are
// requests it takes, and each goes as far as opening its transaction, so a check that refuses every
// request fails them.
func TestExplainSearchRefusesARequestNoSearchTakes(t *testing.T) {
	t.Parallel()
	const words = "celestial navigation"
	identity := (&fakeEmbedder{}).Identity()
	for _, row := range []struct {
		name    string
		request SearchPlanRequest
		takes   bool
	}{
		{"keywords alone beside a vector", SearchPlanRequest{Words: words, KeywordsOnly: true, Vector: queryVector()}, false},
		{"keywords alone beside an embedder", SearchPlanRequest{Words: words, KeywordsOnly: true, Embedder: identity}, false},
		{"meaning with no vector", SearchPlanRequest{Words: words, Embedder: identity}, false},
		{"meaning with an empty vector", SearchPlanRequest{Words: words, Vector: []float32{}, Embedder: identity}, false},
		{"meaning with no embedder", SearchPlanRequest{Words: words, Vector: queryVector()}, false},
		{"a kind the index does not hold", SearchPlanRequest{Words: words, Kind: "party", KeywordsOnly: true}, false},
		{"no words", SearchPlanRequest{KeywordsOnly: true}, false},
		{"blank words", SearchPlanRequest{Words: "   ", KeywordsOnly: true}, false},
		{"one letter", SearchPlanRequest{Words: "a", KeywordsOnly: true}, false},
		{"the control: meaning of every kind", SearchPlanRequest{Words: words, Vector: queryVector(), Embedder: identity}, true},
		{"the control: keywords alone of one kind", SearchPlanRequest{Words: words, Kind: "issue", KeywordsOnly: true}, true},
		{"the control: an issue number", SearchPlanRequest{Words: "7", KeywordsOnly: true}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := &countedBegins{}
			_, err := ExplainSearch(t.Context(), db, row.request)
			switch {
			case row.takes && (db.begins != 1 || !errors.Is(err, errSearchPlanNoDatabase)):
				t.Errorf("ExplainSearch began %d transactions and answered %v, want it to begin one and answer the refusal of that begin", db.begins, err)
			case !row.takes && (db.begins != 0 || err == nil || errors.Is(err, errSearchPlanNoDatabase)):
				t.Errorf("ExplainSearch began %d transactions and answered %v, want it to begin none and refuse the request", db.begins, err)
			}
		})
	}
}

// TestExplainSearchRefusesWordsThatGivePostgresNoLexeme holds ExplainSearch to runSearch's branch
// for words that give Postgres no lexeme and name no issue: the search answers no hit and sends no
// statement, its record naming the shape none, so ExplainSearch has no statement to explain and
// refuses. The control is the same request with a word that gives one, which it explains.
func TestExplainSearchRefusesWordsThatGivePostgresNoLexeme(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	const target = "/api/v2/search-results?q=the&keywords_only=true"
	id := searchIDOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
	served.detached.Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", id); record.Shape != searchShapeNone {
		t.Fatalf("the search %s ran the shape %q, want %q: it sent a statement", target, record.Shape, searchShapeNone)
	}
	if plan, err := ExplainSearch(t.Context(), database.Pool, SearchPlanRequest{Words: "the", KeywordsOnly: true}); err == nil {
		t.Errorf("ExplainSearch of %q answered the shape %q and no error, want a refusal: the search sends no statement", "the", plan.Shape)
	}
	plan, err := ExplainSearch(t.Context(), database.Pool, SearchPlanRequest{Words: "the theodolite", KeywordsOnly: true})
	if err != nil || plan.Shape != searchShapeKeyword {
		t.Errorf("ExplainSearch of %q answered the shape %q and %v, want the shape %q", "the theodolite", plan.Shape, err, searchShapeKeyword)
	}
}

// errSearchPlanNoDatabase is what countedBegins refuses each BeginTx with.
var errSearchPlanNoDatabase = errors.New("this stand-in opens no transaction")

// countedBegins is a SearchPlanBeginner that counts each BeginTx and refuses it, so a test reads
// whether ExplainSearch went as far as the database.
type countedBegins struct{ begins int }

func (c *countedBegins) BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error) {
	c.begins++
	return nil, errSearchPlanNoDatabase
}

// searchPlanValue is value as a failure prints it, a byte string as its text, cut to 200 bytes.
func searchPlanValue(value any) string {
	text := fmt.Sprintf("%#v", value)
	if encoded, ok := value.([]byte); ok {
		text = fmt.Sprintf("%q", encoded)
	}
	if len(text) > 200 {
		text = text[:200] + "…"
	}
	return text
}
