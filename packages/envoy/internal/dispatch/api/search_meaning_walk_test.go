package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// meaningWalkOf is the walk a process that reads database now takes (meaningWalkNow's read of the
// catalog, uncached).
func meaningWalkOf(t *testing.T, database *store.Store) meaningWalk {
	t.Helper()
	ready, err := database.MeaningIndexesReady(context.Background())
	if err != nil {
		t.Fatalf("read whether the binary graphs are built: %v", err)
	}
	if ready {
		return meaningWalkBinary
	}
	return meaningWalkFloat
}

// dropMeaningGraphs drops both binary graphs of database, as a database holds them while the
// background build has not reached them (store.BuildSearchIndexes builds them last).
func dropMeaningGraphs(t *testing.T, database *store.Store) {
	t.Helper()
	for _, index := range store.MeaningIndexes() {
		if _, err := database.Pool.Exec(context.Background(), "drop index "+index.Name); err != nil {
			t.Fatalf("drop %s: %v", index.Name, err)
		}
	}
	if walk := meaningWalkOf(t, database); walk != meaningWalkFloat {
		t.Fatal("the catalog reads the binary graphs built after both were dropped")
	}
}

// sentSince is every statement the counter recorded since mark, in order.
func (c *statementCounter) sentSince(mark int) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	sent := make([]string, 0, len(c.sent)-mark)
	for _, statement := range c.sent[mark:] {
		sent = append(sent, statement.sql)
	}
	return sent
}

// A process runs the comment and document meaning arms on the float graph until both binary
// graphs are built, on the binary graphs within meaningGraphsRecheck of their build, and on the
// float graph again within meaningGraphsRecheck of one graph's drop, without a restart. The
// server's clock is a fake that stands still, so the recheck passes only when the test moves it.
// The binary graphs are dropped before the server's first meaning statement, as a database holds
// them while the background build has not reached them; the search indexes stand, so every search
// answers 200 throughout: their readiness waits for no graph.
//
// Each phase sends every request whose statement holds those arms: a search of every project, of
// one project once the fill is done, a filtered one (the joined statement), one of several
// projects on /api/v2, one that names the date window's end (the joined statement's Until form),
// and the related-item check, whose statements hold the same arms. For each the test reads the
// statement the server sent (a statement tracer) against the statements of the walk the phase
// expects, and the shape the search's record stores: the name of its statement with
// searchShapeBinary after it once the arms walk the binary graphs, and with nothing after it
// before. Then the graphs are built, and every request within the recheck still runs the float
// statements: the process has read the catalog once and reads it again only after
// meaningGraphsRecheck. Once the clock passes the recheck, every request runs the binary
// statements. Then the document windows' graph is dropped, as an operator's drop or an interrupted
// concurrent build leaves a database without a valid graph, and every request within the recheck
// still runs the binary statements; once the clock passes it again, every request runs the float
// statements. A process that read the catalog no more once it had found the graphs built would
// keep the binary statements, each then sorting every window of its kind.
func TestTheMeaningArmsFollowTheBinaryGraphsWithinTheRecheck(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	statements := &statementCounter{}
	fake := clocktest.New(time.Now())
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: statements, clock: fake})
	dropMeaningGraphs(t, database)
	issue := createInteractionIssue(t, handler, "WALK", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	createInteractionIssue(t, handler, "WALKB", "Harbour pilot roster", "The pilot logs the tide at dusk.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, true)

	type request struct {
		name, path string
		query      url.Values
		shape      string
		statement  func(walk meaningWalk) []string
	}
	present := searchKinds(0).statements()
	requests := []request{
		{"every project", "/api/v1/search", url.Values{}, searchShapeMeaningEvery,
			func(walk meaningWalk) []string { return []string{present.meaning[walk].meaningEvery} }},
		{"one project", "/api/v1/search", url.Values{"project": {"WALK"}}, searchShapeMeaningScoped,
			func(walk meaningWalk) []string { return []string{present.meaning[walk].meaningScoped} }},
		{"filtered", "/api/v1/search/results", url.Values{"author": {"alice"}}, searchShapeMeaningJoined,
			func(walk meaningWalk) []string { return []string{present.meaning[walk].meaningJoined} }},
		{"several projects", "/api/v2/search-results", url.Values{"project": {"WALK", "WALKB"}}, searchShapeMeaningScoped,
			func(walk meaningWalk) []string { return []string{present.meaning[walk].meaningSeveral} }},
		{"the window's end", "/api/v2/search-results", url.Values{"to": {"2100-01-01T00:00:00Z"}}, searchShapeMeaningJoined,
			func(walk meaningWalk) []string { return []string{present.meaning[walk].meaningJoinedUntil} }},
		{"the related-item check", "/api/v1/projects/WALK/related", url.Values{}, "",
			func(walk meaningWalk) []string {
				scopes := relatedMeaningStatements[walk]
				return []string{scopes.every.plain, scopes.every.excluding, scopes.scoped.plain, scopes.scoped.excluding,
					scopes.joined.plain, scopes.joined.excluding}
			}},
	}
	sent := 0
	phase := func(t *testing.T, name string, walk meaningWalk) {
		t.Helper()
		for _, row := range requests {
			sent++
			words := fmt.Sprintf("lighthouse tide %d", sent)
			query := url.Values{}
			for key, values := range row.query {
				query[key] = values
			}
			if row.shape == "" {
				query.Set("title", words)
			} else {
				query.Set("q", words)
			}
			mark := statements.mark()
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, aliceSearch(context.Background(), row.path, query.Encode()))
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s, %s answered %d %s; want 200", name, row.name, recorder.Code, recorder.Body.String())
			}
			ran := statements.sentSince(mark)
			for _, other := range meaningWalks {
				want := other == walk
				found := slices.ContainsFunc(row.statement(other), func(statement string) bool { return slices.Contains(ran, statement) })
				if found != want {
					t.Errorf("%s, %s: ran a statement over walk %d = %t, want %t", name, row.name, other, found, want)
				}
			}
			if row.shape == "" {
				continue
			}
			served.detached.wait()
			if record := oneSearchRecord(t, database, "words = $1", words); record.Shape != walk.shape(row.shape) {
				t.Errorf("%s, %s: the search's record names the shape %q, want %q", name, row.name, record.Shape, walk.shape(row.shape))
			}
		}
	}

	phase(t, "before the build", meaningWalkFloat)
	built, err := database.BuildSearchIndexes(context.Background())
	if want := meaningIndexNames(); err != nil || !slices.Equal(built, want) {
		t.Fatalf("the build built %q, %v; want the binary graphs alone: %q", built, err, want)
	}
	phase(t, "within the recheck of the build", meaningWalkFloat)
	fake.Advance(meaningGraphsRecheck)
	phase(t, "a recheck after the build", meaningWalkBinary)
	dropped := store.MeaningIndexes()[1].Name
	if _, err := database.Pool.Exec(context.Background(), "drop index "+dropped); err != nil {
		t.Fatalf("drop %s: %v", dropped, err)
	}
	if walk := meaningWalkOf(t, database); walk != meaningWalkFloat {
		t.Fatalf("the catalog reads the binary graphs built after %s was dropped", dropped)
	}
	phase(t, "within the recheck of a graph's drop", meaningWalkBinary)
	fake.Advance(meaningGraphsRecheck)
	phase(t, "a recheck after a graph's drop", meaningWalkFloat)
}

// Every meaning statement of the present that holds the comment and document arms, in each of the
// 32 sets of kinds and each scope and form searchKinds.statements builds, and every one of the
// related-item check's, takes those arms' candidates over its walk, and its issue, ask and message
// arms are the same text over both. Over the binary graphs, each of the two arms the set ranks is
// a materialized walk ordered by the Hamming distance of the binary keys
// (store.MeaningGraphOrder) that computes no float distance, with the windows it kept rescored by
// exact cosine (the walk's tuple address, embedding_row, and `embedding <=> $9::vector`). Over the
// float graph, each is the one ordered scan of `e.embedding <=> $9::vector` its release ran, and
// the statement orders by no binary key at all. The arm of a kind a set leaves out is held to the
// same where the statement holds it.
func TestEveryMeaningStatementTakesItsCommentAndDocumentWindowsOverItsWalk(t *testing.T) {
	t.Parallel()
	order := store.MeaningGraphOrder("e.embedding", "$9::vector")
	type named struct{ name, binary, float string }
	var checked []named
	for set := range searchKinds(len(searchStatementsByKinds)) {
		statements := set.statements()
		binary, float := &statements.meaning[meaningWalkBinary], &statements.meaning[meaningWalkFloat]
		for _, field := range []struct {
			name string
			of   func(*searchMeaningStatements) string
		}{
			{"every", func(s *searchMeaningStatements) string { return s.meaningEvery }},
			{"scoped", func(s *searchMeaningStatements) string { return s.meaningScoped }},
			{"joined", func(s *searchMeaningStatements) string { return s.meaningJoined }},
			{"several", func(s *searchMeaningStatements) string { return s.meaningSeveral }},
			{"several joined", func(s *searchMeaningStatements) string { return s.meaningSeveralJoined }},
			{"joined until", func(s *searchMeaningStatements) string { return s.meaningJoinedUntil }},
			{"several joined until", func(s *searchMeaningStatements) string { return s.meaningSeveralJoinedUntil }},
		} {
			checked = append(checked, named{fmt.Sprintf("set %d %s", set, field.name), field.of(binary), field.of(float)})
		}
	}
	for _, scope := range []struct {
		name string
		of   func(relatedMeaningScopes) relatedStatement
	}{
		{"every", func(s relatedMeaningScopes) relatedStatement { return s.every }},
		{"scoped", func(s relatedMeaningScopes) relatedStatement { return s.scoped }},
		{"joined", func(s relatedMeaningScopes) relatedStatement { return s.joined }},
	} {
		binary, float := scope.of(relatedMeaningStatements[meaningWalkBinary]), scope.of(relatedMeaningStatements[meaningWalkFloat])
		checked = append(checked, named{"related " + scope.name, binary.plain, float.plain},
			named{"related " + scope.name + " excluding", binary.excluding, float.excluding})
	}
	if len(checked) != 32*7+6 {
		t.Fatalf("checked %d statements; want every one of 32 sets' seven and the related-item check's six", len(checked))
	}
	for _, statement := range checked {
		// A set that ranks neither comments nor documents holds neither arm, and so one text over
		// both walks; every other statement differs between them.
		holdsAnArm := strings.Contains(statement.float, "meaning_comment_candidates as (") ||
			strings.Contains(statement.float, "meaning_document_candidates as (")
		if (statement.binary == statement.float) == holdsAnArm {
			t.Errorf("%s holds a comment or document arm %t, and is one text over both walks %t", statement.name, holdsAnArm, statement.binary == statement.float)
			continue
		}
		if strings.Contains(statement.float, "<~>") {
			t.Errorf("%s over the float graph orders by a binary key", statement.name)
		}
		walks := 0
		for _, kind := range []string{"comment", "document"} {
			walk, found := cutBetween(statement.binary, "meaning_"+kind+"_walk as materialized (", "\n),")
			if !found {
				if strings.Contains(statement.float, "meaning_"+kind+"_candidates as (") {
					t.Errorf("%s over the binary graphs holds no binary walk of the %s windows, where over the float graph it holds the arm", statement.name, kind)
				}
				continue
			}
			walks++
			if !strings.Contains(walk, "order by "+order) {
				t.Errorf("%s: the %s walk does not order by the binary key: %s", statement.name, kind, walk)
			}
			if strings.Contains(walk, "embedding <=>") {
				t.Errorf("%s: the %s walk computes float distances before its limit: %s", statement.name, kind, walk)
			}
			if !strings.Contains(statement.binary, "meaning_"+kind+"_rescored as materialized (\n  select w.*, (select v.embedding <=> $9::vector from embeddings v where v.ctid = w.embedding_row) as distance") {
				t.Errorf("%s: the %s walk's windows are not rescored by exact cosine", statement.name, kind)
			}
			scan, found := cutBetween(statement.float, "meaning_"+kind+"_candidates as (", "\n),")
			if !found || !strings.Contains(scan, "e.embedding <=> $9::vector as distance") || !strings.Contains(scan, "order by distance\n   "+searchWindowLimit) {
				t.Errorf("%s over the float graph does not take the %s windows by `e.embedding <=> $9` under %s: %s", statement.name, kind, searchWindowLimit, scan)
			}
		}
		if got := strings.Count(statement.binary, "<~>"); got != walks {
			t.Errorf("%s over the binary graphs orders by a binary key %d times; want once in each of its %d binary walks", statement.name, got, walks)
		}
		for _, kind := range []string{"issue", "ask", "message"} {
			binaryArm, inBinary := cutBetween(statement.binary, "meaning_"+kind+"_walk as materialized (", "meaning_"+kind+"_candidates as (")
			floatArm, inFloat := cutBetween(statement.float, "meaning_"+kind+"_walk as materialized (", "meaning_"+kind+"_candidates as (")
			if inBinary != inFloat || binaryArm != floatArm {
				t.Errorf("%s: the %s arm is not one text over both walks", statement.name, kind)
			}
		}
	}
}

// cutBetween is the text of s from the first start up to the first end after it, and whether s
// holds both.
func cutBetween(s, start, end string) (string, bool) {
	_, rest, found := strings.Cut(s, start)
	if !found {
		return "", false
	}
	between, _, found := strings.Cut(rest, end)
	return between, found
}
