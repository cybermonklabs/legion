//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type endedKeywordReads struct {
	*storetest.StatementRecorder
	embedded atomic.Pointer[chan struct{}]
}

func newEndedKeywordReads() *endedKeywordReads {
	return &endedKeywordReads{StatementRecorder: &storetest.StatementRecorder{}}
}

func (d *endedKeywordReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if embedded := d.embedded.Load(); embedded != nil && isBM25ReadSQL(data.SQL) {
		<-*embedded
		_, _ = conn.PgConn().Exec(ctx, "set local "+keywordReadSleeps+" = '"+keywordReadEnds+"'").ReadAll()
	}
	return d.StatementRecorder.TraceQueryStart(ctx, conn, data)
}

func (d *endedKeywordReads) nextSearch(served *api.ServerForTest, keywordsOnly bool) {
	embedded := make(chan struct{})
	end := sync.OnceFunc(func() { close(embedded) })
	if keywordsOnly {
		end()
	}
	(*api.ServerQueryEmbeddingEndedForTest(served)) = end
	d.embedded.Store(&embedded)
}

const lostKeywordsReader = "reader@example.com"

type lostKeywordsWorld struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	reads    *endedKeywordReads
	comments map[string]string
}

func newLostKeywordsWorld(t *testing.T, hedgeAfter time.Duration) *lostKeywordsWorld {
	t.Helper()
	w := &lostKeywordsWorld{reads: newEndedKeywordReads(), comments: map[string]string{}}
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"aurora": apitest.QueryVector()}}
	var deps core.Deps
	w.handler, w.database, deps, w.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: w.reads, Embedder: embedder, SearchHedgeAfter: hedgeAfter})
	(*api.ServerSearchFallbackBudgetForTest(w.served)) = apitest.PastTheRun
	home := apitest.CreateInteractionIssue(t, w.handler, "HOME", "Harbour watch", "").Key
	vault := apitest.CreateInteractionIssue(t, w.handler, "VAULT", "Vault watch", "").Key
	near := map[string]float64{}
	for _, comment := range []struct {
		name, issue, author, body string
		similarity                float64
	}{
		{"word", home, "alice", "The aurora stands over the harbour.", 0.9},
		{"no word", home, "alice", "Green light moved above the pier.", 0.8},
		{"bob's", home, "bob", "Nobody photographed the aurora.", 0.7},
		{"hidden", vault, "alice", "The aurora above the vault.", 0.99},
		{"carol's", vault, "carol", "Carol saw the aurora from the vault.", 0.98},
	} {
		w.comments[comment.name] = apitest.SearchComment(t, w.handler, comment.issue, comment.author, comment.body)
		near[w.comments[comment.name]] = comment.similarity
	}
	testserver.WindowOwedOwners(t, deps)
	axis := 1
	for id, similarity := range near {
		axis++
		apitest.EmbedWindowsAs(t, w.database, embedder, "comment_block", "comment/"+id, apitest.AngledVector(similarity, axis))
	}
	apitest.ProcessAllPending(t, w.database, embedder)
	testserver.SeedMember(t, w.database, deps, lostKeywordsReader, "full", "")
	testserver.MakeProjectPrivate(t, w.database, deps, "VAULT")
	testserver.AwaitBackgroundWrites(t, w.served)
	apitest.DrainSearchItems(t, t.Context(), w.database)
	slowKeywordReads(t, w.database)
	return w
}

func (w *lostKeywordsWorld) search(t *testing.T, reader string, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	query.Set("q", "aurora")
	w.reads.nextSearch(w.served, query.Get("keywords_only") == "true")
	return apitest.ServeSearch(w.handler, apitest.SearchAs("/api/v1/search/results?"+query.Encode(), reader, ""))
}

// A search whose keyword read ran out of time answers the hits that it finds by meaning, in the order of their
// similarity, and marks them keyword_timeout. Its counts are those hits alone. Where meaning finds nothing that the
// reader may read, the search stays a 503: a search by carol, who wrote in VAULT alone, answers a reader without VAULT
// what a search by nobody does. Control: each of these searches by keywords alone ends in a 503, so its keyword read ends.
func TestASearchWhoseKeywordReadRanOutOfTimeAnswersByMeaning(t *testing.T) {
	t.Parallel()
	w := newLostKeywordsWorld(t, 0)
	for _, one := range []bool{false, true} {
		for _, row := range []struct {
			name, reader string
			query        url.Values
			want         []string
			total        int
		}{
			{"each author", lostKeywordsReader, url.Values{}, []string{"word", "no word", "bob's"}, 3},
			{"one author", lostKeywordsReader, url.Values{"author": {"alice"}}, []string{"word", "no word"}, 2},
			{"one author in one project", lostKeywordsReader, url.Values{"author": {"alice"}, "project": {"HOME"}}, []string{"word", "no word"}, 2},
			{"one author, the second page", lostKeywordsReader, url.Values{"author": {"alice"}, "limit": {"1"}, "offset": {"1"}}, []string{"no word"}, 2},
			{"one author, by a reader of both projects", "alice", url.Values{"author": {"alice"}}, []string{"hidden", "word", "no word"}, 3},
			{"an author of what the reader may not read", lostKeywordsReader, url.Values{"author": {"carol"}}, nil, 0},
			{"an author of nothing", lostKeywordsReader, url.Values{"author": {"nobody"}}, nil, 0},
		} {
			name := row.name + ", a list for each kind"
			if one {
				name = row.name + ", one list"
			}
			t.Run(name, func(t *testing.T) {
				w.served.Deps.SearchOneKeywordList = one
				row.query.Set("kind", "comment")
				row.query.Set("keywords_only", "true")
				if control := w.search(t, row.reader, row.query); control.Code != http.StatusServiceUnavailable || !strings.Contains(control.Body.String(), `"SEARCH_TIMEOUT"`) {
					t.Fatalf("the search by keywords alone answered %d %s, want 503 SEARCH_TIMEOUT: its keyword read ends", control.Code, control.Body)
				}
				row.query.Del("keywords_only")
				response := w.search(t, row.reader, row.query)
				if len(row.want) == 0 {
					if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"SEARCH_TIMEOUT"`) {
						t.Fatalf("the search that meaning finds nothing for answered %d %s, want 503 SEARCH_TIMEOUT", response.Code, response.Body)
					}
					return
				}
				if response.Code != http.StatusOK {
					t.Fatalf("the search answered %d %s, want its hits by meaning", response.Code, response.Body)
				}
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				var got, want []string
				for _, result := range answer.Results {
					got = append(got, result.ID)
				}
				for _, comment := range row.want {
					want = append(want, w.comments[comment])
				}
				if !slices.Equal(got, want) || answer.Total != row.total || answer.Reachable != row.total {
					t.Errorf("the search answered the comments %v of %d, %d reachable; want %v of %d", got, answer.Total, answer.Reachable, want, row.total)
				}
				if answer.Degraded != contracts.SearchDegradedKeywordTimeout || answer.Query.Broadened {
					t.Errorf("the search answered degraded %q, broadened %t; want %q, not broadened", answer.Degraded, answer.Query.Broadened, contracts.SearchDegradedKeywordTimeout)
				}
			})
		}
	}
}

// The record of such a search names the vector set that answered it and no fallback_reason, and its meaning_fallback step
// follows the keyword read that ended. A server that hedges starts no second keyword read for it.
func TestASearchThatAnsweredByMeaningAloneRecordsItsLostKeywordRead(t *testing.T) {
	t.Parallel()
	for name, hedgeAfter := range map[string]time.Duration{"on a server with no hedge": 0, "on a server that hedges": time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newLostKeywordsWorld(t, hedgeAfter)
			response := w.search(t, lostKeywordsReader, url.Values{})
			id := apitest.SearchIDOf(t, "the search", response)
			api.ServerDetachedForTest(w.served).Wait()
			record := oneSearchRecord(t, w.database, "id = $1::uuid", id)
			if response.Code != http.StatusOK || record.Status != core.SearchOutcomeOKForTest || record.FallbackReason != nil || record.Embedder == nil {
				t.Errorf("the search answered %d and its record holds the status %s, the fallback reason %q and a vector set: %t; want 200, ok, none and true",
					response.Code, record.Status, core.DerefForTest(record.FallbackReason), record.Embedder != nil)
			}
			marks := searchRecordThroughAPI(t, w.handler, id)
			if core.DerefForTest(marks.Degraded) != contracts.SearchDegradedKeywordTimeout || marks.DegradedCause != nil {
				t.Errorf("the record holds degraded %q and cause %q, want %q and none", core.DerefForTest(marks.Degraded), core.DerefForTest(marks.DegradedCause), contracts.SearchDegradedKeywordTimeout)
			}
			var steps []string
			for _, step := range record.Steps {
				steps = append(steps, step.Name+" "+step.Outcome)
			}
			want := []string{"keys ok", "numnode ok", "embed ok", "bm25_read timed_out", "statement timed_out", "embed_wait ok", "statement_page ok", "meaning_fallback ok", "post_marks ok", "display ok"}
			if !slices.Equal(steps, want) {
				t.Errorf("the record lists the steps %q, want %q", steps, want)
			}
			requireStepsWithinTotal(t, "a search that answered by meaning alone", record)
		})
	}
}
