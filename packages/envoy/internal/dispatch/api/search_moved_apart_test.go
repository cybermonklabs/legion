package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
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

// The shape of the shallow-walk measure of readable and hidden vectors that the meaning walk's
// settings were chosen on: its seed, its counts of readable and hidden vectors, its 32 queries and
// its walk.
const (
	apartSeed     = int64(730243)
	apartReadable = 1280
	apartHidden   = 2560
	apartQueries  = 32
	// apartBound is the test server's bound of an exact read, below both projects' sizes.
	apartBound = 1000
)

// apartScan is what each read of the measure sets in its meaning transaction before its statement
// runs: a walk of hnsw.ef_search 32 that stops near 256 tuples, and the two planner settings that
// keep a fixture this small on its HNSW index.
var apartScan = []string{
	`set local enable_seqscan = off`,
	`set local enable_sort = off`,
	`set local hnsw.ef_search = 32`,
	`set local hnsw.max_scan_tuples = 256`,
}

// apartCone is the measure's generator: unit vectors on one cone, 0.8 in the first dimension and
// 32 independent normal coordinates scaled to norm 0.6 after it, so any two are near.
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

// apartEmbedder answers each query text its vector and every other text one orthogonal to the
// cone, below the meaning floor, so the fixture's windows are the only meaning hits.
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

// apartRead is what the statement observer read of one search's meaning statement under the
// measure's settings: the ids the moved posts' arm's walk handed up, in its order, and the
// statement's executed plan.
type apartRead struct {
	walked []string
	plan   json.RawMessage
	err    error
}

// apartObserver sets the measure's settings in each meaning statement's transaction before the
// statement runs, and reads the arm's walk and the statement's executed plan there: at the present
// in that transaction, under a savepoint; at a cut, whose transaction binds every statement it
// sends and refuses EXPLAIN (asof.Bind), the plan of the statement bound to the cut in a meaning
// transaction of its own under the same settings.
type apartObserver struct {
	served *server
	mu     sync.Mutex
	last   apartRead
}

func (o *apartObserver) observe(ctx context.Context, tx pgx.Tx, statement string, arguments []any) {
	read := o.read(ctx, tx, statement, arguments)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.last = read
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
	plan, explained, planned := tx, statement, ctx
	if atCut {
		if explained, err = asof.Bind(statement, cut); err != nil {
			return apartRead{err: fmt.Errorf("bind the statement to the cut: %w", err)}
		}
		// The search's context names the connection its transaction holds, and the pool refuses
		// that caller a second one.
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
	if err := savepoint.QueryRow(planned, `explain (analyze, format json) `+explained, arguments...).Scan(&read.plan); err != nil {
		return apartRead{err: fmt.Errorf("explain the statement: %w", err)}
	}
	return read
}

// take is the observer's read of the last meaning statement, which fails t where it could not
// read it.
func (o *apartObserver) take(t *testing.T) (walked []string, plan []explaintest.Node) {
	t.Helper()
	o.mu.Lock()
	read := o.last
	o.last = apartRead{}
	o.mu.Unlock()
	if read.err != nil {
		t.Fatalf("read the meaning statement under the measure's settings: %v", read.err)
	}
	var explained []struct{ Plan json.RawMessage }
	if err := json.Unmarshal(read.plan, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("decode the executed plan %s: %v", read.plan, err)
	}
	return read.walked, explaintest.Nodes(t, explained[0].Plan)
}

// movedIndexScans is the HNSW index of a partition of moved_comment_vectors each executed index
// scan of plan walks.
func movedIndexScans(plan []explaintest.Node) []string {
	var walked []string
	for _, node := range plan {
		if node.Type == "Index Scan" && node.Loops > 0 && strings.HasPrefix(node.Index, "moved_comment_vectors_") && strings.HasSuffix(node.Index, "_hnsw") {
			walked = append(walked, node.Index)
		}
	}
	return walked
}

// apartPostID is the uuid of the n-th fixture post, as the measure numbers its comments.
func apartPostID(n int) string { return fmt.Sprintf("73020000-0000-4000-8000-%012x", n) }

// apartSeedPosts writes a moved post of issue for each of vectors, numbered from first, by SQL as
// the base writes one: the message, which the mirror carries to the comment with its id and marks
// moved, and the version of it the base's keyword fill wrote; then one window of the comment
// embedded with its vector, which embeddings_moved_mark marks and the copies trigger copies into
// project's partition of moved_comment_vectors. It answers their ids.
func apartSeedPosts(t *testing.T, database *store.Store, issue, project string, first int, vectors [][]float32) []string {
	t.Helper()
	ids := make([]string, len(vectors))
	literals := make([]string, len(vectors))
	for i, vector := range vectors {
		ids[i], literals[i] = apartPostID(first+i), embed.Literal(vector)
	}
	for start := 0; start < len(ids); start += 256 {
		end := min(start+256, len(ids))
		seedExec(t, database, "the base's messages", `
			insert into messages (id, issue_key, author, body)
			select id::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Routine fixture remark.' from unnest($1::text[]) id`,
			ids[start:end], issue)
		seedExec(t, database, "the base's versions of the messages", `
			insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'message', m.id::text, m.issue_key, $2, 0, 0, m.created_at, m.body, 'event', search_vector('', search_text(m.body))
			  from messages m where m.id = any($1::uuid[])`, ids[start:end], project)
		seedExec(t, database, "the windows of the moved posts", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
			select 'comment_block', 'comment/' || w.id || '#b1', 'Routine fixture remark.', md5(w.id), md5(w.id), $3, w.vector::vector, now(),
			       array['b1'], $4
			  from unnest($1::text[], $2::text[]) w(id, vector)`, ids[start:end], literals[start:end], embed.BedrockModel, project)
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

// apartAnswer is a search's answer as the rounds compare it: each hit's kind and id in rank order,
// then the counts.
func apartAnswer(answer displaymodel.SearchResponse) string {
	var hits []string
	for _, hit := range answer.Results {
		hits = append(hits, hit.Kind+" "+hit.ID)
	}
	return strings.Join(hits, ", ") + " | total " + strconv.Itoa(answer.Total) + " reachable " + strconv.Itoa(answer.Reachable)
}

// TestTheMovedPostsArmReadsEachProjectApart holds the moved posts' arm to reading each project
// apart, in the shape of that shallow-walk measure (apartSeed): the reader's project holds 1,280 moved
// posts of the measure's cone and a body found by meaning alone, and is walked through its own
// partition's HNSW index under the measure's walk (hnsw.ef_search 32, hnsw.max_scan_tuples 256,
// enable_seqscan and enable_sort off), with one of the 32 queries the body's own vector. Each
// search, at the present and at a cut, by a reader who may not read the second project, runs
// first; then 2,560 moved posts of that second project, from the same generator and cone, are
// written by SQL and its index is built; and the same searches, on the same reader index (its OID
// and file node unchanged), give the same hits, counts and ranks, and the same walk. Each read's
// executed plan walks the reader's partition's index, its walk is not empty, and the body's query
// walks and finds the body. At the default bound, a reader of both projects reads both exactly,
// and the executed plan walks no index of the moved posts.
//
// Production change that fails it: one index holding every project's copies, walked for the
// reader's project (the second project's copies take places of the walk, and a readable hit
// changes); or a project above the bound read exactly while its index is valid (the recorded path,
// and no index walked).
func TestTheMovedPostsArmReadsEachProjectApart(t *testing.T) {
	t.Parallel()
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
		embedder: embedder, movedVectorExactBound: apartBound, movedVectorPaths: rig.recordPaths, statementObserved: observer.observe,
	})
	observer.served = rig.served
	rig.database.TextVersionsReachMargin = asOfReachMargin
	// No graph of meaning_vectors is this test's, and each would make every window the fixture
	// writes a graph insert of its own.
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

	type key struct {
		query string
		atCut bool
	}
	round := func(name string) (answers map[key]string, walks map[key][]string) {
		t.Helper()
		answers, walks = map[key]string{}, map[key][]string{}
		for at, query := range queries {
			for _, when := range []*asof.Cut{nil, &cut} {
				what := name + ", " + query + " at the present"
				if when != nil {
					what = name + ", " + query + " at " + when.String()
				}
				answer := movedArmSearch(t, rig.handler, query, "bob", "", when)
				walked, plan := observer.take(t)
				requireDegraded(t, what, answer, "")
				requireMovedPath(t, rig, what, reader, store.MovedCommentVectorIndex)
				requireMovedPath(t, rig, what, hidden, "")
				if scans := movedIndexScans(plan); len(scans) == 0 || slices.ContainsFunc(scans, func(index string) bool { return index != readerIndexName }) {
					t.Errorf("%s: the executed plan walks %v, want %s alone", what, scans, readerIndexName)
				}
				if len(walked) == 0 {
					t.Errorf("%s: the walk handed up no window", what)
				}
				if at == 0 {
					if !slices.Contains(walked, body) {
						t.Errorf("%s: the walk of the body's own vector does not hand up the body %s: %v", what, body, walked)
					}
					requireFoundByMeaning(t, what, answer, body)
				}
				answers[key{query, when != nil}], walks[key{query, when != nil}] = apartAnswer(answer), walked
			}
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
			at := key{query, atCut}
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
	_, plan := both.take(t)
	const what = "alice's search of both projects at the default bound"
	requireMovedPath(t, everyBound, what, reader, store.MovedCommentVectorExact)
	requireMovedPath(t, everyBound, what, hidden, store.MovedCommentVectorExact)
	if scans := movedIndexScans(plan); len(scans) != 0 {
		t.Errorf("%s: the executed plan walks %v, want no index of the moved posts", what, scans)
	}
	requireFoundByMeaning(t, what, answer, body)
	phase("the default-bound read")
}
