package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	apartSeed     = int64(730243)
	apartReadable = 1280
	apartHidden   = 2560
	apartQueries  = 32
	apartBound    = 1000
)

var apartScan = []string{
	`set local enable_seqscan = off`,
	`set local enable_sort = off`,
	`set local hnsw.ef_search = 32`,
	`set local hnsw.max_scan_tuples = 256`,
}

func apartCone() func() []float32 {
	random := rand.New(rand.NewPCG(uint64(apartSeed), 1))
	return func() []float32 {
		vector := make([]float32, embed.Dimension)
		var residual [32]float64
		var squared float64
		for i := range residual {
			residual[i] = random.NormFloat64()
			squared += residual[i] * residual[i]
		}
		vector[0] = 0.8
		scale := 0.6 / math.Sqrt(squared)
		for i, value := range residual {
			vector[i+1] = float32(scale * value)
		}
		return vector
	}
}

type apartEmbedder struct {
	queries map[string][]float32
}

func (e *apartEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i, text := range texts {
		if vector, ok := e.queries[text]; ok {
			vectors[i] = vector
			continue
		}
		vectors[i] = make([]float32, embed.Dimension)
		vectors[i][embed.Dimension-1] = 1
	}
	return vectors, nil
}

func (e *apartEmbedder) Identity() string     { return embed.BedrockModel }
func (e *apartEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

type apartRead struct {
	walked []string
	plan   json.RawMessage
	err    error
}

type apartKey struct {
	query string
	atCut bool
}

type apartObserver struct {
	served *server
	mu     sync.Mutex
	reads  map[apartKey]apartRead
	paths  []map[string]store.MovedCommentVectorPath
}

func (o *apartObserver) recordPaths(paths map[string]store.MovedCommentVectorPath) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.paths = append(o.paths, paths)
}

func (o *apartObserver) takePaths() []map[string]store.MovedCommentVectorPath {
	o.mu.Lock()
	defer o.mu.Unlock()
	paths := o.paths
	o.paths = nil
	return paths
}

func (o *apartObserver) observe(ctx context.Context, tx pgx.Tx, statement string, arguments []any) {
	read := o.read(ctx, tx, statement, arguments)
	_, atCut := asof.CutFrom(ctx)
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.reads == nil {
		o.reads = make(map[apartKey]apartRead)
	}
	o.reads[apartKey{arguments[0].(string), atCut}] = read
}

func (o *apartObserver) read(ctx context.Context, tx pgx.Tx, statement string, arguments []any) apartRead {
	for _, setting := range apartScan {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return apartRead{err: fmt.Errorf("%s: %w", setting, err)}
		}
	}
	cut, atCut := asof.CutFrom(ctx)
	walk := `select id::text from meaning_moved_comment_walk order by distance, window_id`
	if atCut {
		walk = `select id::text from meaning_moved_comment_candidates order by distance, window_id`
	}
	rows, err := readSearchCTE(ctx, tx, statement, arguments, walk)
	if err != nil {
		return apartRead{err: fmt.Errorf("read the arm's walk: %w", err)}
	}
	var read apartRead
	for _, row := range rows {
		read.walked = append(read.walked, row[0])
	}
	explained, err := searchCTEStatement(statement, `select count(*) from meaning_moved_comment`)
	if err != nil {
		return apartRead{err: err}
	}
	plan, planned := tx, ctx
	if atCut {
		if explained, err = asof.Bind(explained, cut); err != nil {
			return apartRead{err: fmt.Errorf("bind the statement to the cut: %w", err)}
		}
		planned = context.Background()
		scan, err := o.served.beginMeaningScan(planned)
		if err != nil {
			return apartRead{err: fmt.Errorf("begin a meaning transaction for the plan: %w", err)}
		}
		defer func() { _ = scan.Rollback(context.Background()) }()
		for _, setting := range apartScan {
			if _, err := scan.Exec(planned, setting); err != nil {
				return apartRead{err: fmt.Errorf("%s: %w", setting, err)}
			}
		}
		plan = scan
	}
	savepoint, err := plan.Begin(planned)
	if err != nil {
		return apartRead{err: err}
	}
	defer func() { _ = savepoint.Rollback(context.WithoutCancel(planned)) }()
	if err := savepoint.QueryRow(planned, `explain (analyze, timing off, format json) `+explained, arguments...).Scan(&read.plan); err != nil {
		return apartRead{err: fmt.Errorf("explain the statement: %w", err)}
	}
	return read
}

func (o *apartObserver) take(t *testing.T, query string, atCut bool) (walked []string, plan []explaintest.Node) {
	t.Helper()
	key := apartKey{query, atCut}
	o.mu.Lock()
	read, ok := o.reads[key]
	delete(o.reads, key)
	o.mu.Unlock()
	if !ok {
		t.Fatalf("no observed meaning statement for %q (at a cut %t)", query, atCut)
	}
	if read.err != nil {
		t.Fatalf("read the meaning statement under the measure's settings: %v", read.err)
	}
	var explained []struct{ Plan json.RawMessage }
	if err := json.Unmarshal(read.plan, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("decode the executed plan %s: %v", read.plan, err)
	}
	return read.walked, explaintest.Nodes(t, explained[0].Plan)
}

func movedIndexScans(plan []explaintest.Node) []string {
	var walked []string
	for _, node := range plan {
		if node.Type == "Index Scan" && node.Loops > 0 && strings.HasPrefix(node.Index, "moved_comment_vectors_") && strings.HasSuffix(node.Index, "_hnsw") {
			walked = append(walked, node.Index)
		}
	}
	return walked
}

func apartPostID(n int) string { return fmt.Sprintf("73020000-0000-4000-8000-%012x", n) }

func apartSeedPosts(t *testing.T, database *store.Store, issue, project string, first int, vectors [][]float32) []string {
	t.Helper()
	ids := make([]string, len(vectors))
	literals := make([]string, len(vectors))
	for i, vector := range vectors {
		ids[i], literals[i] = apartPostID(first+i), embed.Literal(vector)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture posts: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, arguments ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("seed the fixture posts: %v", err)
		}
	}
	exec(`set local statement_timeout = 0`)
	exec(`set local dispatch.mirroring = 'on'`)
	exec(`alter table embeddings disable trigger meaning_vectors_insert`)
	exec(`
		insert into comments (id, issue_key, author, body, moved, created_at)
		select id::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Routine fixture remark.', true, now()
		  from unnest($1::text[]) id`, ids, issue)
	exec(`
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'message', c.id::text, c.issue_key, $2, 0, 0, c.created_at, c.body, 'event', c.search
		  from comments c where c.id = any($1::uuid[])`, ids, project)
	exec(`
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select 'comment_block', 'comment/' || w.id || '#b1', 'Routine fixture remark.', md5(w.id), md5(w.id), $3, w.vector::vector, now(),
		       array['b1'], $4
		  from unnest($1::text[], $2::text[]) w(id, vector)`, ids, literals, embed.BedrockModel, project)
	exec(`
		insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select e.project_key, e.kind, e.id, c.id::text, c.author->>'kind', e.model, e.embedding::halfvec(1536)
		  from embeddings e join comments c on e.id = 'comment/' || c.id || '#b1'
		 where e.kind = 'comment_block' and c.id = any($1::uuid[])`, ids)
	exec(`alter table embeddings enable trigger meaning_vectors_insert`)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture posts: %v", err)
	}
	var copies int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from moved_comment_vectors where project_key = $1 and comment_id = any($2::uuid[])`, project, ids).Scan(&copies); err != nil {
		t.Fatalf("count the copies of %s's fixture posts: %v", project, err)
	}
	if copies != len(ids) {
		t.Fatalf("%s's %d fixture posts hold %d copies, want one each", project, len(ids), copies)
	}
	return ids
}

func apartAnswer(answer displaymodel.SearchResponse) string {
	var hits []string
	for _, hit := range answer.Results {
		hits = append(hits, hit.Kind+" "+hit.ID)
	}
	return strings.Join(hits, ", ") + " | total " + strconv.Itoa(answer.Total) + " reachable " + strconv.Itoa(answer.Reachable)
}

// TestTheMovedPostsArmReadsEachProjectApart detects hidden projects displacing readable moved
// posts in a shared HNSW walk, and valid project indexes being bypassed for an exact read.
// Its seeded cone, sizes, queries and scan settings preserve the shallow-walk comparison;
// direct comment seeding and a bulk meaning-vector projection avoid exercising the mirror
// and its per-row projections, whose correctness has separate tests.
//
//nolint:paralleltest // it keeps many processors busy, so beside a shard's other heavy tests it can pass its case's time limit.
func TestTheMovedPostsArmReadsEachProjectApart(t *testing.T) {
	phaseStart := time.Now()
	phase := func(name string) {
		t.Logf("phase %s: %s", name, time.Since(phaseStart).Round(time.Millisecond))
		phaseStart = time.Now()
	}
	const reader, hidden = "MREAD", "MHIDE"
	next := apartCone()
	bodyVector := next()
	readable := make([][]float32, apartReadable)
	for i := range readable {
		readable[i] = next()
	}
	hiddenVectors := make([][]float32, apartHidden)
	for i := range hiddenVectors {
		hiddenVectors[i] = next()
	}
	embedder := &apartEmbedder{queries: map[string][]float32{}}
	queries := make([]string, apartQueries)
	for i := range queries {
		vector := next()
		if i == 0 {
			vector = slices.Clone(bodyVector)
		}
		queries[i] = fmt.Sprintf("walkprobe%02d", i)
		embedder.queries[queries[i]] = vector
	}

	observer := &apartObserver{}
	rig := &movedMeaningRig{bound: apartBound, project: reader}
	rig.handler, rig.database, rig.deps, rig.served = newRegisteredTestServer(t, testServerOptions{
		embedder: embedder, movedVectorExactBound: apartBound, movedVectorPaths: observer.recordPaths, statementObserved: observer.observe,
	})
	observer.served = rig.served
	if connections := rig.database.Pool.Config().MaxConns; connections < 8 {
		t.Fatalf("the searches need eight connections for four searches and their cut plans, have %d", connections)
	}
	rig.database.TextVersionsReachMargin = asOfReachMargin
	seedExec(t, rig.database, "pause the meaning vector fill", `update meaning_vectors_fill set paused = true`)
	rig.issue = createInteractionIssue(t, rig.handler, reader, "Survey gear", "Notes of the survey.").Key
	hiddenIssue := createInteractionIssue(t, rig.handler, hidden, "Vault gear", "Notes of the vault.").Key
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	makeProjectPrivate(t, rig.database, rig.deps, hidden)
	phase("server and projects")

	body := baseIssueMessage(t, rig.database, rig.issue, "alice", "The bobcat crossed the survey line at dawn.")
	embedMovedPostAs(t, rig.database, body, embed.BedrockModel, reader, bodyVector)
	apartSeedPosts(t, rig.database, rig.issue, reader, 1, readable)
	rig.copyDone(t)
	phase("the reader's project's seeds and copy")
	rig.indexPass(t)
	phase("the reader's index pass")
	readerIndex := readMovedIndex(t, rig.database, reader)
	if !readerIndex.usable {
		t.Errorf("%s, above the bound, holds %+v after the index pass, want a valid index", reader, readerIndex)
	}
	if index := readMovedIndex(t, rig.database, hidden); !index.partition || index.present {
		t.Errorf("%s holds %+v before its posts, want its partition and no index", hidden, index)
	}
	cut := rig.cutAfter(t)
	readerIndexName := movedPartitionName(t, rig.database, reader) + "_hnsw"

	round := func(name string) (answers map[apartKey]string, walks map[apartKey][]string) {
		t.Helper()
		answers, walks = map[apartKey]string{}, map[apartKey][]string{}
		observer.takePaths()
		type result struct {
			key      apartKey
			response *httptest.ResponseRecorder
		}
		results := make(chan result, 2*len(queries))
		limit := make(chan struct{}, 4)
		var searching sync.WaitGroup
		for _, query := range queries {
			for _, when := range []*asof.Cut{nil, &cut} {
				target := "/api/v1/search/results?" + url.Values{"q": {query}, "limit": {"50"}}.Encode()
				if when != nil {
					target = withAsOf(t, target, *when)
				}
				request := newDispatchRequest(t, http.MethodGet, target, nil, "bob")
				searching.Add(1)
				go func() {
					defer searching.Done()
					limit <- struct{}{}
					defer func() { <-limit }()
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					results <- result{apartKey{query, when != nil}, response}
				}()
			}
		}
		searching.Wait()
		close(results)
		for result := range results {
			query, atCut := result.key.query, result.key.atCut
			what := name + ", " + query + " at the present"
			if atCut {
				what = name + ", " + query + " at " + cut.String()
			}
			if result.response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", what, result.response.Code, result.response.Body.String())
			}
			answer := decodeBody[displaymodel.SearchResponse](t, result.response)
			walked, plan := observer.take(t, query, atCut)
			requireDegraded(t, what, answer, "")
			if scans := movedIndexScans(plan); len(scans) == 0 || slices.ContainsFunc(scans, func(index string) bool { return index != readerIndexName }) {
				t.Errorf("%s: the executed plan walks %v, want %s alone", what, scans, readerIndexName)
			}
			if len(walked) == 0 {
				t.Errorf("%s: the walk handed up no window", what)
			}
			if query == queries[0] {
				if !slices.Contains(walked, body) {
					t.Errorf("%s: the walk of the body's own vector does not hand up the body %s: %v", what, body, walked)
				}
				requireFoundByMeaning(t, what, answer, body)
			}
			answers[result.key], walks[result.key] = apartAnswer(answer), walked
		}
		paths := observer.takePaths()
		if len(paths) != 2*len(queries) {
			t.Errorf("%s: recorded %d paths, want one for each of %d searches", name, len(paths), 2*len(queries))
		}
		for i, paths := range paths {
			recorded := &movedMeaningRig{paths: paths}
			what := fmt.Sprintf("%s, search %d", name, i)
			requireMovedPath(t, recorded, what, reader, store.MovedCommentVectorIndex)
			requireMovedPath(t, recorded, what, hidden, "")
		}
		return answers, walks
	}
	alone, aloneWalks := round("the reader's project alone")
	phase("the round of the reader's project alone")

	apartSeedPosts(t, rig.database, hiddenIssue, hidden, 1+apartReadable, hiddenVectors)
	phase("the second project's seeds")
	rig.indexPass(t)
	phase("the second project's index pass")
	if index := readMovedIndex(t, rig.database, hidden); !index.usable {
		t.Errorf("%s, above the bound, holds %+v after the index pass, want a valid index", hidden, index)
	}
	if index := readMovedIndex(t, rig.database, reader); index.oid != readerIndex.oid || index.filenode != readerIndex.filenode {
		t.Errorf("the reader's index is %+v after the second project's posts, want it as it was: %+v", index, readerIndex)
	}
	beside, besideWalks := round("beside the second project")
	phase("the round beside the second project")
	for _, query := range queries {
		for _, atCut := range []bool{false, true} {
			at := apartKey{query, atCut}
			if beside[at] != alone[at] {
				t.Errorf("%s (at a cut %t): with the second project's posts the answer is\n%s\nwhere alone it was\n%s", query, atCut, beside[at], alone[at])
			}
			if !slices.Equal(besideWalks[at], aloneWalks[at]) {
				t.Errorf("%s (at a cut %t): with the second project's posts the walk handed up\n%v\nwhere alone it handed up\n%v",
					query, atCut, besideWalks[at], aloneWalks[at])
			}
		}
	}

	both := &apartObserver{}
	everyBound := &movedMeaningRig{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, embedder: embedder, movedVectorPaths: everyBound.recordPaths, statementObserved: both.observe,
	})
	both.served = served
	answer := movedArmSearch(t, handler, queries[0], "alice", "", nil)
	_, plan := both.take(t, queries[0], false)
	const what = "alice's search of both projects at the default bound"
	requireMovedPath(t, everyBound, what, reader, store.MovedCommentVectorExact)
	requireMovedPath(t, everyBound, what, hidden, store.MovedCommentVectorExact)
	if scans := movedIndexScans(plan); len(scans) != 0 {
		t.Errorf("%s: the executed plan walks %v, want no index of the moved posts", what, scans)
	}
	requireFoundByMeaning(t, what, answer, body)
	phase("the default-bound read")
}
