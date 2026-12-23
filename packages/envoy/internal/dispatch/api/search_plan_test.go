package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestExplainSearchExplainsTheStatementTheSearchSends holds ExplainSearch to the search it names,
// sent through GET /api/v2/search-results: a search of issues by meaning, the same search by
// keywords alone, and a search of documents, a kind whose meaning arm over embeddings the present
// leaves out (searchMeaningUnindexedKinds), which still sends its meaning statement while a meaning
// slot is free; then the same search of documents once a pass has read PLAN's graphs, which still
// reads PLAN exactly, since PLAN holds fewer copies than its kind's exact-read bound. Each search by
// meaning runs its meaning queue, so its statement binds what the arms reached and each arm's rows
// after the BM25 read's arrays. For each, the statement ExplainSearch answers is the one the
// search's transaction ran last, the settings it answers are the ones that transaction opened with,
// its shape is the one the search's record names, its plan is an executed one, and each item of a
// queue it answers carries an executed plan. Its arguments are the ones the search bound, the BM25
// read's answer, the capped count's, what the arms reach and their rows among them, but for the
// credential and the viewer: the search's caller is a person, alice, and ExplainSearch reads as a
// caller who sees every project. The server runs its queue on conn 0 alone
// (server.meaningArmsInline), as ExplainSearch runs it on its one transaction. Last, the same search
// of documents explained for a server with the arms off (SearchPlanRequest.MeaningVectorArms false)
// answers the set's own form and no item, and the request with MeaningVectorArms set, the control,
// a form that binds the queue's rows and its items.
func TestExplainSearchExplainsTheStatementTheSearchSends(t *testing.T) {
	t.Parallel()
	const title, spec, words = "Celestial navigation device maintenance", "Celestial navigation upkeep notes.", "celestial navigation"
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		words:                           queryVector(),
	}}
	trace := &searchPlanTrace{}
	residency := NewMeaningVectorResidency()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: trace, meaningVectors: residency})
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
		// seen is the parameter the statement binds the acting credential at; the viewer follows it.
		seen int
		// arm is the arm whose exact projects must hold PLAN, nil for a search by keywords alone; warm
		// is whether a pass has read PLAN's graphs before the search. PLAN holds fewer copies of a
		// kind than its kind's bound, so its arms read it exactly, warm or not.
		arm  *meaningVectorArmKind
		warm bool
	}{
		{"issues by meaning", url.Values{"q": {words}, "kind": {"issue"}},
			SearchPlanRequest{Words: words, Kind: "issue", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, searchMeaningSeenParam, meaningVectorIssueArm, false},
		{"issues by keywords alone", url.Values{"q": {words}, "kind": {"issue"}, "keywords_only": {"true"}},
			SearchPlanRequest{Words: words, Kind: "issue", KeywordsOnly: true, MeaningVectorArms: true}, searchSeenParam, nil, false},
		{"documents by meaning", url.Values{"q": {words}, "kind": {"document"}},
			SearchPlanRequest{Words: words, Kind: "document", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, searchMeaningSeenParam, &meaningVectorDocumentArm, false},
		{"documents by meaning, PLAN's graphs warm", url.Values{"q": {words}, "kind": {"document"}},
			SearchPlanRequest{Words: words, Kind: "document", Vector: queryVector(), Embedder: embedder.Identity(), MeaningVectorArms: true}, searchMeaningSeenParam, &meaningVectorDocumentArm, true},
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
			mark := trace.mark()
			id := searchIDOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
			served.detached.Wait()
			sent := trace.since(mark)

			plan, err := ExplainSearch(t.Context(), database.Pool, row.request)
			if err != nil {
				t.Fatalf("ExplainSearch of the search %s: %v", target, err)
			}
			statement, opened := searchPlanSent(t, sent, plan.Statement)
			if len(opened) == 0 || !searchPlanSameOpening(opened[0], strings.Join(plan.Settings, "; ")) {
				t.Errorf("the search's transaction ran %q first, want the settings ExplainSearch answers, %q, with no longer a statement_timeout", opened, plan.Settings)
			}
			requireSearchPlanArguments(t, statement.arguments, plan.Arguments, row.seen)
			// The BM25 read's answer is four arrays after the statement's own arguments, the capped
			// count's answer follows them where the count ran (countBM25,
			// searchBM25StatementArguments), and a statement that binds the queue's rows binds after
			// them what the arms reached (meaningVectorBindings: each registered arm's walked and exact
			// projects, and whether the arms read the rows of no project), the gate, and each bound
			// arm's rows (meaningArmsBoundSQL). A read that found nothing binds four empty arrays, which
			// would hold neither read to the other.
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

// searchPlanSameOpening reports whether the search's opening sets ExplainSearch's settings in their
// order, its statement_timeout no longer than ExplainSearch's (statementTimeoutWithin): the search's
// transaction opens with what is left of its one deadline, a millisecond or more short of the whole
// bound ExplainSearch answers.
func searchPlanSameOpening(search, explain string) bool {
	return slices.EqualFunc(strings.Split(search, "; "), strings.Split(explain, "; "), func(setting, wanted string) bool {
		return setting == wanted || statementTimeoutWithin(setting, wanted)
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

// searchPlanStatement is one statement searchPlanTrace saw start: the backend it ran on, its text
// and the arguments it bound.
type searchPlanStatement struct {
	pid       uint32
	sql       string
	arguments []any
}

// searchPlanTrace records each statement the server's pool starts (testServerOptions.tracer), in
// the order its connections start them, with the arguments it binds, which statementTrace does
// not keep.
type searchPlanTrace struct {
	mu      sync.Mutex
	started []searchPlanStatement
}

func (s *searchPlanTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.started = append(s.started, searchPlanStatement{pid: conn.PgConn().PID(), sql: data.SQL, arguments: slices.Clone(data.Args)})
	return ctx
}

func (s *searchPlanTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// mark is how many statements s has recorded so far, which since reads from.
func (s *searchPlanTrace) mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.started)
}

// since is a copy of what s has recorded from mark on.
func (s *searchPlanTrace) since(mark int) []searchPlanStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.started[mark:])
}

// searchPlanSent is the one statement of text sql in sent, with the statements its transaction ran
// before it, from the first after its begin. It fails t unless sent holds exactly one statement of
// that text, the begin of its transaction, and the rollback of that transaction as the next
// statement of its backend, so the statement is the last its transaction ran.
func searchPlanSent(t *testing.T, sent []searchPlanStatement, sql string) (searchPlanStatement, []string) {
	t.Helper()
	at := -1
	for index, statement := range sent {
		if statement.sql != sql {
			continue
		}
		if at >= 0 {
			t.Fatalf("the search sent the statement ExplainSearch answered twice, %d and %d of its %d statements", at, index, len(sent))
		}
		at = index
	}
	if at < 0 {
		t.Fatalf("the search sent no statement of the text ExplainSearch answered; it sent:\n%s", searchPlanList(sent))
	}
	pid := sent[at].pid
	began := -1
	for index := at - 1; index >= 0; index-- {
		if sent[index].pid == pid && strings.HasPrefix(strings.ToLower(strings.TrimSpace(sent[index].sql)), "begin") {
			began = index
			break
		}
	}
	if began < 0 {
		t.Fatalf("the search sent the statement ExplainSearch answered on backend %d outside any transaction it began; it sent:\n%s", pid, searchPlanList(sent))
	}
	var opened []string
	for _, statement := range sent[began+1 : at] {
		if statement.pid == pid {
			opened = append(opened, statement.sql)
		}
	}
	next := slices.IndexFunc(sent[at+1:], func(statement searchPlanStatement) bool { return statement.pid == pid })
	if next < 0 || !strings.EqualFold(strings.TrimSpace(sent[at+1+next].sql), "rollback") {
		t.Fatalf("the search's transaction on backend %d ran more after the statement ExplainSearch answered, or never rolled back; it sent:\n%s", pid, searchPlanList(sent))
	}
	return sent[at], opened
}

// requireSearchPlanArguments fails t for each argument ExplainSearch binds that the search did not,
// but at seen, the acting credential, and after it, the viewer: there it binds what a caller who
// sees every project binds, a credential that proves no author and the server's own viewer.
func requireSearchPlanArguments(t *testing.T, sent, explained []any, seen int) {
	t.Helper()
	if len(explained) != len(sent) {
		t.Fatalf("ExplainSearch binds %d arguments, and the search bound %d", len(explained), len(sent))
	}
	for index := range sent {
		want := sent[index]
		switch index {
		case seen - 1:
			want = refs.VisibilityArg(model.Actor{})
		case seen:
			want = access.VisibilityArgument(everyProjectViewer)
		}
		if !reflect.DeepEqual(explained[index], want) {
			t.Errorf("$%d: ExplainSearch binds %s, want %s", index+1, searchPlanValue(explained[index]), searchPlanValue(want))
		}
	}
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

// searchPlanList is sent as a failure prints it: each statement's backend and the first 80 bytes
// of its text, one a line.
func searchPlanList(sent []searchPlanStatement) string {
	var list strings.Builder
	for _, statement := range sent {
		text := strings.Join(strings.Fields(statement.sql), " ")
		if len(text) > 80 {
			text = text[:80] + "…"
		}
		fmt.Fprintf(&list, "  %d: %s\n", statement.pid, text)
	}
	return list.String()
}
