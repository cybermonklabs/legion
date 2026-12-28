package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASearchPageReadsEachHitsWordVectorOnce holds the page of a search to a number of shared buffers for each word vector
// that it judges, for few hits and for as many as a kind lists. Each vector is stored outside its row, so a page that
// compares the vectors hit by hit reads each of them once for every hit. It plans as the server's connections do after some
// searches, without the search's values: with the values PostgreSQL finds a cheap plan for that form too, and the check
// would pass.
func TestASearchPageReadsEachHitsWordVectorOnce(t *testing.T) {
	t.Parallel()
	const (
		identity          = "page reads"
		buffersEachVector = 30
		buffersOfAPage    = 500
	)
	for _, written := range []int{20, 300} {
		t.Run(fmt.Sprintf("%d messages and %d questions", written, written), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "VECTORS", "Routine survey", "Routine notes")
			for _, row := range []struct{ table, column string }{{"messages", "body"}, {"asks", "question"}} {
				seedExec(t, database, row.table+" with a stored word vector each", `
					insert into `+row.table+` (issue_key, author, `+row.column+`)
					select $1, '{"kind":"user","id":"alice"}', $2 || ' ' || (select string_agg(md5(n || '-' || w), ' ') from generate_series(1, 200) w)
					  from generate_series(1, $3::int) n`, issue.Key, "astrolabium", written)
			}
			withEmbeddingsGraphsBuiltAfter(t, ctx, database, func() {
				seedExec(t, database, "one near vector for each", `
					insert into embeddings (kind, id, project_key, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
					select w.kind, w.id, 'VECTORS', 'Routine', 'routine', 'routine', $1, $2::vector, now(), array['b1']
					  from (select 'message_block' as kind, 'message/' || id || '#b1' as id from messages
					        union all select 'ask_part', 'ask/' || id || '#b1' from asks) w
					on conflict (kind, id) do update set model = excluded.model, embedding = excluded.embedding,
						embedded_at = excluded.embedded_at, embedded_hash = excluded.embedded_hash, covers = excluded.covers`,
					identity, embed.Literal(queryVector()))
			})
			drainThenAnalyze(t, ctx, database, "vacuum analyze")
			viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor("alice"))
			if err != nil {
				t.Fatalf("resolve what alice may read: %v", err)
			}
			statements := searchKinds(0).statements()
			listed := 2 * min(written, contracts.SearchKindDepth)
			// A search by meaning that excludes a word judges each near item before it lists any.
			for _, page := range []struct {
				name, sql, text string
				meaning         bool
				judged          []int
			}{
				{"keyword", statements.keyword, "astrolabium", false, []int{listed}},
				{"meaning", statements.meaningEvery, "astrolabium -zeppelin", true, []int{2 * written, listed}},
			} {
				connection, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire a connection for the %s page: %v", page.name, err)
				}
				defer connection.Release()
				parameters := searchParameters{text: page.text, limit: searchDefaultLimit, who: model.BrowserActor("alice"), viewer: viewer}
				arguments := searchQueryArguments(ctx, parameters)
				if page.meaning {
					arguments = searchMeaningQueryArguments(ctx, parameters, queryVector(), identity)
				}
				statement := planCorpusStatement{name: page.name, sql: page.sql, asSent: true,
					arguments: presentSearchArguments(t, ctx, database, parameters, arguments)}
				readPlanCorpusStatement(t, connection, page.name+" before its measured read", statement, page.sql, "generic")
				reads := readPlanCorpusStatement(t, connection, page.name, statement, page.sql, "generic")
				bound := buffersOfAPage
				for _, vectors := range page.judged {
					if !slices.ContainsFunc(reads.nodes, func(node planCorpusNodeRead) bool {
						return node.nodeType == "Function Scan" && node.rows >= float64(vectors)
					}) {
						t.Errorf("the %s page read no list of %d word vectors, so this says nothing of them", page.name, vectors)
					}
					bound += buffersEachVector * vectors
				}
				t.Logf("the %s page: %d shared buffers, at most %d", page.name, reads.buffers, bound)
				if reads.buffers > bound {
					t.Errorf("the %s page read %d shared buffers for %v word vectors, want at most %d", page.name, reads.buffers, page.judged, bound)
					for _, node := range reads.nodes {
						if node.own > 500 {
							t.Log(node.line)
						}
					}
				}
			}
		})
	}
}
