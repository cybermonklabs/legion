package api

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// vectorArmWorld is a searchAtCutWorld whose server walks the meaning vector graphs residency
// holds warm, over a corpus whose comment and document windows are the nearest to the query of any
// and share no word with it (searchAtCutQuery), so a search finds them by meaning or not at all.
type vectorArmWorld struct {
	*searchAtCutWorld
	residency *MeaningVectorResidency
	project   string
	comment   string
	document  string
}

// newVectorArmWorld writes project's issue, a comment and an issue document on it, each embedded
// near the query (angledVector), and a message, and labels the embeddings' projects. No graph is
// built or prewarmed: warm does that.
func newVectorArmWorld(t *testing.T, project string) *vectorArmWorld {
	t.Helper()
	residency := NewMeaningVectorResidency()
	const title, spec = "Rig the schooner", "The rigging plan."
	w := &vectorArmWorld{searchAtCutWorld: newSearchAtCutWorldWith(t, testServerOptions{meaningVectors: residency}, project, title, spec),
		residency: residency, project: project}
	w.embedder.vectors[issueEmbeddingText(title, spec)] = angledVector(0.8, 2)
	w.comment = w.searchAtCutWorld.comment(t, "The keel needs fresh varnish.")
	w.embedPost(t, "comment", w.comment, angledVector(0.95, 3))
	w.document = asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n").ID
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, "document_block", w.document, angledVector(0.95, 4))
	processAllPending(t, w.database, w.embedder)
	recordEmbeddingProjectKeyFill(t, w.database, true)
	return w
}

// graphs makes every project's partition and builds each partition's graph, as the boot's index
// pass does (runMeaningVectorIndexPass).
func graphs(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the meaning vector partitions: %v", err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatalf("build the meaning vector graphs: %v", err)
	}
}

// prewarm runs one prewarm pass of the world's residency and fails t unless want is what it then
// holds warm.
func (w *vectorArmWorld) prewarm(t *testing.T, want ...string) {
	t.Helper()
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	if got := w.residency.Warm(); !slices.Equal(got, want) {
		t.Fatalf("the prewarm holds %v warm, want %v", got, want)
	}
}

// meaningHits is the comments and documents a search of the present of target answers, and the
// shape its record names.
func (w *vectorArmWorld) meaningHits(t *testing.T, target string) (comments, documents []string, shape string) {
	t.Helper()
	answer := searchUnindexedKinds(t, w.handler, target)
	if answer.degraded != "" {
		t.Fatalf("%s answered degraded %q: its meaning statement did not answer", target, answer.degraded)
	}
	w.served.detached.Wait()
	return answer.hits["comment"], answer.hits["document"], oneSearchRecord(t, w.database, "id = $1::uuid", answer.record).Shape
}

// TestAVectorArmFindsACommentAndADocumentByMeaningAlone holds the document and comment arms over
// meaning_vectors to finding, by meaning alone, a comment and a document that share no word with
// the query, in every shape of the present's meaning statement, and to naming the shape followed
// by +vectors. The control is the same searches on the same corpus with the graph built but not
// prewarmed: they run the statement of before the arms, which finds neither (searchOwnWindowLegs
// reads the windows of keyword candidates alone), and name the shape alone.
func TestAVectorArmFindsACommentAndADocumentByMeaningAlone(t *testing.T) {
	t.Parallel()
	const project = "VARM"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	v1 := func(query url.Values) string { return "/api/v1/search/results?" + query.Encode() }
	v2 := func(query url.Values) string { return "/api/v2/search-results?" + query.Encode() }
	several := []string{project, "OTHER"}
	rows := []struct{ name, target, shape string }{
		{"every project", v1(url.Values{"q": {searchAtCutQuery}}), searchShapeMeaningEvery},
		{"one project, the fill done", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}}), searchShapeMeaningScoped},
		{"one project, narrowed by an author", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}, "author": {"alice"}}), searchShapeMeaningJoined},
		{"several projects", v2(url.Values{"q": {searchAtCutQuery}, "project": several}), searchShapeMeaningScoped},
		{"one project to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": {project}, "to": {end}}), searchShapeMeaningJoined},
		{"comments and documents alone", v1(url.Values{"q": {searchAtCutQuery}, "kind": {"comment", "document"}}), searchShapeMeaningEvery},
	}
	for _, row := range rows {
		comments, documents, shape := w.meaningHits(t, row.target)
		if len(comments) != 0 || len(documents) != 0 || shape != row.shape {
			t.Fatalf("control: %s with no warm graph answered the comments %v and documents %v with shape %q, want none and %q",
				row.target, comments, documents, shape, row.shape)
		}
	}
	w.prewarm(t, project)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			comments, documents, shape := w.meaningHits(t, row.target)
			if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
				t.Errorf("%s answered the comments %v and documents %v, want %s and %s by meaning", row.target, comments, documents, w.comment, w.document)
			}
			if want := row.shape + searchShapeVectors; shape != want {
				t.Errorf("%s ran the shape %q, want %q", row.target, shape, want)
			}
		})
	}
}

// TestAVectorArmLeavesOutAStaleAMovedAndAnUnreadableWindow holds each test the arms apply inside
// their walk: a window whose source text changed since it was embedded (embedded_hash is not
// content_hash), whose owner moved to another project after its vector was copied (the vector
// stays in the old partition until a repair moves it), and of a project the reader may not read
// (the arms' access test, held here at the statement, since meaningVectorProjects binds no project
// the reader may not read). Each has a control: the same read before the change, or as a reader
// who may read the project, finds the window.
func TestAVectorArmLeavesOutAStaleAMovedAndAnUnreadableWindow(t *testing.T) {
	t.Parallel()
	t.Run("stale", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VSTA")
		graphs(t, w.database)
		w.prewarm(t, "VSTA")
		target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VSTA"}}.Encode()
		if comments, documents, _ := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
			t.Fatalf("control: before any change the arm answered the comments %v and documents %v", comments, documents)
		}
		seedExec(t, w.database, "change the comment's and the document's text after they were embedded",
			`update embeddings set content_hash = content_hash || '-edited'
			  where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1
			     or kind = 'document_block' and split_part(id, '#', 1) = $2`, w.comment, w.document)
		if comments, documents, _ := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 {
			t.Errorf("the arm answered the stale comments %v and documents %v, want none", comments, documents)
		}
	})
	t.Run("moved", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VMOV")
		createInteractionIssue(t, w.handler, "VDST", "Another subject", "Its text.")
		graphs(t, w.database)
		w.prewarm(t, "VDST", "VMOV")
		target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VMOV"}}.Encode()
		if comments, documents, _ := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
			t.Fatalf("control: before the moves the arm answered the comments %v and documents %v", comments, documents)
		}
		seedExec(t, w.database, "move the comment's issue to VDST", `update issues set project_key = 'VDST', number = 1000 where key = $1`, w.issue)
		seedExec(t, w.database, "move the notes to VDST", `update artifacts set project_key = 'VDST' where id = $1::uuid`, w.document)
		var stale int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
			where project_key = 'VMOV' and (kind = 'comment_block' and owner_id = $1 or kind = 'document_block' and owner_id = $2)`,
			w.comment, w.document).Scan(&stale); err != nil || stale < 2 {
			t.Fatalf("the moved comment's or notes' vectors left the old partition before any repair (rows %d, error %v), so this reads nothing", stale, err)
		}
		if comments, documents, _ := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 {
			t.Errorf("a search of VMOV answered the comments %v and documents %v, whose owners moved to VDST", comments, documents)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VACC")
		graphs(t, w.database)
		ctx := context.Background()
		read := func(viewer model.Viewer) []string {
			parameters := searchParameters{text: searchAtCutQuery, project: "VACC", limit: searchDefaultLimit, viewer: viewer}
			arguments := append(presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity()), []string{"VACC"})
			return readStatementAnswer(t, ctx, w.database, parameters.kinds.statements().vectors.meaningScoped, arguments,
				searchScanSettings(searchMeaningScan, searchStatementBound)).items
		}
		want := []string{"comment/" + w.comment, "document/" + w.document}
		if items := read(everyProjectViewer); !containsAll(items, want) {
			t.Fatalf("control: a reader of every project read %v, want %v among them", items, want)
		}
		if items := read(model.Viewer{Sees: []string{"OTHER"}}); slices.ContainsFunc(want, func(item string) bool { return slices.Contains(items, item) }) {
			t.Errorf("a reader of OTHER alone read %v through a walk of VACC", items)
		}
	})
}

// TestAVectorArmRanksByThePartitionsFullVector holds the arms' re-rank to the window's full vector
// in meaning_vectors, and not the one in embeddings: with the
// comment's partition vector moved to a cosine of 0.1 from the query, below the floor
// (searchMeaningFloor), and its embeddings row left as it was, the search no longer finds the
// comment, and still finds the document. The control is the same search before the move, which
// finds both.
func TestAVectorArmRanksByThePartitionsFullVector(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VRRK")
	graphs(t, w.database)
	w.prewarm(t, "VRRK")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VRRK"}}.Encode()
	if comments, documents, _ := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
		t.Fatalf("control: before the move the arm answered the comments %v and documents %v", comments, documents)
	}
	seedExec(t, w.database, "move the comment's partition vector away from the query",
		`update meaning_vectors set embedding = $1::vector::halfvec(1536) where kind = 'comment_block' and owner_id = $2`,
		embed.Literal(angledVector(0.1, 3)), w.comment)
	if comments, documents, _ := w.meaningHits(t, target); len(comments) != 0 || !slices.Equal(documents, []string{w.document}) {
		t.Errorf("with its partition vector at 0.1 the search answered the comments %v and documents %v, want no comment and %s", comments, documents, w.document)
	}
}

// staleCopies is how many live copies TestAStaleGraphEntryTakesNoPlaceInTheWalk puts nearer the
// query than any readable window: more than the walk's depth (meaningVectorWalkDepth), so a walk
// that counted them toward its limit would never reach a readable window.
const staleCopies = meaningVectorWalkDepth + 100

// TestAStaleGraphEntryTakesNoPlaceInTheWalk holds the arms' re-check of each graph hit against its
// live rows inside the walk: 3,100 copies of the windows of one comment, each nearer the query
// than the world's comment and document, stay live in the walked partition after their owner moved
// to another project ("moved") or was deleted ("deleted"), as they do until an owner repair. The
// search's answer, its hits in order and its totals, equals its answer once those copies are
// deleted, and holds the world's comment and document. The controls are fault injections: without
// the owner-project test or the deleted test in the walk the stale comment is answered, and with
// the owner-project test moved above the walk's limit the copies fill the limit and the world's
// comment is not.
func TestAStaleGraphEntryTakesNoPlaceInTheWalk(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, hide string
	}{
		{"moved", "VSMV", `update issues set project_key = 'VSDS', number = 1000 where key = $1`},
		{"deleted", "VSDL", `update comments set deleted_at = now() where issue_key = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			createInteractionIssue(t, w.handler, "VSDS", "Another subject", "Its text.")
			other := createSearchIssue(t, w.handler, row.project, "Trim the jib", "The sail plan.")
			stale := decodeBody[model.Comment](t, asOfWrite(t, w.handler, "POST", "/api/v1/issues/"+other+"/comments",
				map[string]any{"body": "The jib needs a new sheet."}, "alice")).ID
			ctx := context.Background()
			if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			// Each copy's vector is at a cosine of 0.99 from the query (queryVector, the first axis),
			// nearer than the world's comment and document at 0.95, each on an axis of its own so the
			// graph holds no two equal prefixes.
			seedExec(t, w.database, "embed the stale comment's windows near the query",
				`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				 select 'comment_block', 'comment/' || $1 || '#s' || g, 'stale window', 'h' || g, 'h' || g,
				        (select array_agg(case when d = 1 then 0.99 when d = 2 + g % 1000 then 0.14106736 else 0 end order by d)
				           from generate_series(1, 1536) d)::vector,
				        $2, now()
				   from generate_series(1, $3::int) g`, stale, w.embedder.Identity(), staleCopies)
			seedExec(t, w.database, "hide the stale comment's owner", row.hide, other)
			var live int
			if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors
				where project_key = $1 and kind = 'comment_block' and owner_id = $2`, row.project, stale).Scan(&live); err != nil || live != staleCopies {
				t.Fatalf("the walked partition holds %d of the stale comment's %d copies (error %v), so this reads nothing", live, staleCopies, err)
			}
			graphs(t, w.database)
			w.prewarm(t, slices.Sorted(slices.Values([]string{"VSDS", row.project}))...)
			query := url.Values{"q": {searchAtCutQuery}, "project": {row.project}}
			answer := func() (items []string, total, reachable int) {
				response := w.searchNow(t, query)
				for _, result := range response.Results {
					items = append(items, result.Kind+"/"+result.ID)
				}
				return items, response.Total, response.Reachable
			}
			withStale, total, reachable := answer()
			for _, want := range []string{"comment/" + w.comment, "document/" + w.document} {
				if !slices.Contains(withStale, want) {
					t.Errorf("with the stale copies the search answered %v, want %s among them", withStale, want)
				}
			}
			if slices.Contains(withStale, "comment/"+stale) {
				t.Errorf("the search answered the stale comment %s: %v", stale, withStale)
			}
			seedExec(t, w.database, "delete the stale copies", `delete from meaning_vectors where project_key = $1 and owner_id = $2`, row.project, stale)
			without, totalWithout, reachableWithout := answer()
			if !slices.Equal(withStale, without) || total != totalWithout || reachable != reachableWithout {
				t.Errorf("with the stale copies the search answered %v (total %d, reachable %d), without them %v (total %d, reachable %d)",
					withStale, total, reachable, without, totalWithout, reachableWithout)
			}
		})
	}
}

// TestASearchWalksNoGraphThatIsMissingColdRebuiltOrFromBeforeARestart holds the arms to the
// graphs this process prewarmed: a project whose partition has no valid graph, a graph built and
// not prewarmed, a graph rebuilt since its prewarm (another OID), and every graph once the server
// has started since the prewarm each keep the statement of before the arms, which finds neither
// the comment nor the document by meaning alone and names its shape alone. Each has its control,
// the warm graph that finds both and names +vectors.
func TestASearchWalksNoGraphThatIsMissingColdRebuiltOrFromBeforeARestart(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VCLD")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VCLD"}}.Encode()
	falls := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || shape != searchShapeMeaningScoped {
			t.Errorf("%s: the search answered the comments %v and documents %v with shape %q, want none and %q", why, comments, documents, shape, searchShapeMeaningScoped)
		}
	}
	walks := func(t *testing.T, why string) {
		t.Helper()
		if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) ||
			shape != searchShapeMeaningScoped+searchShapeVectors {
			t.Fatalf("control, %s: the search answered the comments %v and documents %v with shape %q", why, comments, documents, shape)
		}
	}
	if err := w.database.EnsureMeaningVectorPartitions(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.prewarm(t)
	falls(t, "no graph")
	graphs(t, w.database)
	falls(t, "a graph built and not prewarmed")
	w.prewarm(t, "VCLD")
	walks(t, "the graph prewarmed")
	seedExec(t, w.database, "rebuild the graph", `reindex index concurrently meaning_vectors_p_vcld_hnsw`)
	falls(t, "the graph rebuilt since its prewarm")
	w.prewarm(t, "VCLD")
	walks(t, "the rebuilt graph prewarmed")
	warm := w.residency.warm.Load()
	w.residency.publish(warm.serverStarted.Add(-time.Hour), warm.graphs)
	falls(t, "a server started since the prewarm")
	w.residency.publish(warm.serverStarted, warm.graphs)
	walks(t, "the prewarm's own server start")
}

// TestAPrewarmReadsTheRowsAWalkReads holds the prewarm to reading into shared buffers the rows a
// search with the arms reads beside the partition (prewarmMeaningVectorRows): with every buffer of
// the owner, source and search tables evicted, a prewarm pass leaves the page of the comment, of
// the notes' artifact, of the notes' document_search row, of the comment window's embeddings row
// and of the comment's search_items row in shared buffers.
// The control is the partition and graph prewarm alone (store.PrewarmMeaningVectorPartition) after
// the same eviction, which leaves none of them there.
func TestAPrewarmReadsTheRowsAWalkReads(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VROW")
	graphs(t, w.database)
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	seedExec(t, w.database, "read the shared buffers", `create extension if not exists pg_buffercache`)
	tables := []string{"comments", "artifacts", "document_search", "embeddings", "issues", "graph_nodes", "search_items"}
	evict := func() {
		t.Helper()
		for _, table := range tables {
			seedExec(t, w.database, "evict "+table, `select pg_buffercache_evict_relation(i.indexrelid::regclass) from pg_index i where i.indrelid = $1::regclass
				union all select pg_buffercache_evict_relation($1::regclass)`, table)
		}
	}
	// Each row's block is read before any eviction: a read of the row itself would put its page
	// back in shared buffers.
	rows := []struct {
		table, where, key string
		block             int64
	}{
		{table: "comments", where: "id = $1::uuid", key: w.comment},
		{table: "artifacts", where: "id = $1::uuid", key: w.document},
		{table: "document_search", where: "artifact_id = $1::uuid", key: w.document},
		{table: "embeddings", where: "kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1", key: w.comment},
		{table: "search_items", where: "kind = 'comment' and id = $1", key: w.comment},
	}
	for i, row := range rows {
		if err := w.database.Pool.QueryRow(ctx, `select (ctid::text::point)[0]::bigint from `+row.table+` where `+row.where+` limit 1`,
			row.key).Scan(&rows[i].block); err != nil {
			t.Fatalf("read the block of %s's row: %v", row.table, err)
		}
	}
	resident := func() (in []string) {
		t.Helper()
		for _, row := range rows {
			var held bool
			if err := w.database.Pool.QueryRow(ctx, `select exists (select from pg_buffercache b
				 where b.reldatabase = (select oid from pg_database where datname = current_database())
				   and b.relfilenode = pg_relation_filenode($1::regclass) and b.relblocknumber = $2)`,
				row.table, row.block).Scan(&held); err != nil {
				t.Fatalf("read whether %s's row is in shared buffers: %v", row.table, err)
			}
			if held {
				in = append(in, row.table)
			}
		}
		return in
	}
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{"VROW"})
	if err != nil || len(read.Indexes) != 1 {
		t.Fatalf("read VROW's graph: %v, %v", read.Indexes, err)
	}
	evict()
	if _, err := w.database.PrewarmMeaningVectorPartition(ctx, read.Indexes[0]); err != nil {
		t.Fatal(err)
	}
	if in := resident(); len(in) != 0 {
		t.Fatalf("control: after the partition's prewarm alone the rows of %v are in shared buffers, so this reads nothing", in)
	}
	evict()
	w.prewarm(t, "VROW")
	if in, want := resident(), []string{"comments", "artifacts", "document_search", "embeddings", "search_items"}; !slices.Equal(in, want) {
		t.Errorf("after a prewarm pass the rows of %v are in shared buffers, want %v", in, want)
	}
}

// TestAProjectWithNoWarmGraphKeepsItsMeaningHalfBesideOneWithIt holds a search of every project
// to walking the graphs of the warm projects alone: VWRM's comment and document are found by
// meaning, and VCOL's, whose partition has a graph this process has not prewarmed, are not, as
// before the arms. The control prewarms VCOL too, after which the same search finds its comment
// and document as well.
func TestAProjectWithNoWarmGraphKeepsItsMeaningHalfBesideOneWithIt(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWRM")
	cold := createInteractionIssue(t, w.handler, "VCOL", "Rig the ketch", "The other plan.")
	coldComment := decodeBody[model.Comment](t, asOfWrite(t, w.handler, "POST", "/api/v1/issues/"+cold.Key+"/comments",
		map[string]any{"body": "The hull needs fresh tar."}, "alice")).ID
	w.embedPost(t, "comment", coldComment, angledVector(0.95, 7))
	processAllPending(t, w.database, w.embedder)
	recordEmbeddingProjectKeyFill(t, w.database, true)
	graphs(t, w.database)
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	warm := w.residency.warm.Load()
	graphsWarm := map[string]uint32{"VWRM": warm.graphs["VWRM"]}
	w.residency.publish(warm.serverStarted, graphsWarm)
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}}.Encode()
	comments, documents, shape := w.meaningHits(t, target)
	if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || shape != searchShapeMeaningEvery+searchShapeVectors {
		t.Errorf("with VWRM warm alone the search answered the comments %v and documents %v with shape %q, want %s and %s with %q",
			comments, documents, shape, w.comment, w.document, searchShapeMeaningEvery+searchShapeVectors)
	}
	w.prewarm(t, "VCOL", "VWRM")
	if comments, _, _ := w.meaningHits(t, target); !containsAll(comments, []string{w.comment, coldComment}) {
		t.Fatalf("control: with both warm the search answered the comments %v, want %s and %s", comments, w.comment, coldComment)
	}
}

// TestTheVectorArmsWalkTheirProjectsGraph holds each vector arm's walk to the partition's HNSW
// index, as TestSearchMeaningLegsUseTheHNSWIndexNotASequentialScan holds the other arms to theirs:
// the plan of the scoped statement's vector form names meaning_vectors_p_vpln_hnsw under each
// arm's walk and no sequential scan of meaning_vectors. Sequential scans and sorts are off for the
// reason that test gives. The control is the same check of the statement of before the arms,
// whose plan names no such index under any walk.
func TestTheVectorArmsWalkTheirProjectsGraph(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VPLN")
	graphs(t, w.database)
	ctx := context.Background()
	parameters := searchParameters{text: "index test", project: "VPLN", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity())
	const index = "meaning_vectors_p_vpln_hnsw"
	walkOf := func(root planNode, arm string) *planNode {
		alias := "meaning_" + arm + "_walk"
		return root.find(func(node planNode) bool { return node.SubplanName == "CTE "+alias || node.Alias == alias })
	}
	plain, _ := planTreeOf(t, w.database, searchKinds(0).statements().meaningScoped, arguments, "set local enable_seqscan = off", "set local enable_sort = off")
	for _, arm := range []string{"document", "comment"} {
		if walk := walkOf(plain, arm); walk != nil && walk.find(func(node planNode) bool { return node.IndexName == index }) != nil {
			t.Fatalf("control: the statement of before the arms walks %s in its %s arm", index, arm)
		}
	}
	root, planJSON := planTreeOf(t, w.database, searchKinds(0).statements().vectors.meaningScoped, append(arguments, []string{"VPLN"}),
		"set local enable_seqscan = off", "set local enable_sort = off")
	for _, arm := range []string{"document", "comment"} {
		t.Run(arm, func(t *testing.T) {
			walk := walkOf(root, arm)
			if walk == nil {
				t.Fatalf("the plan has no %s walk:\n%s", arm, planString(t, planJSON))
			}
			if walk.find(func(node planNode) bool { return node.IndexName == index }) == nil {
				t.Errorf("the %s arm's walk never names %s:\n%s", arm, index, planString(t, planJSON))
			}
			if walk.find(func(node planNode) bool {
				return node.NodeType == "Seq Scan" && node.Relation == "meaning_vectors_p_vpln"
			}) != nil {
				t.Errorf("the %s arm's walk reads meaning_vectors_p_vpln whole:\n%s", arm, planString(t, planJSON))
			}
		})
	}
}

// TestAWarmProjectsKeywordCandidateReadsNoneOfItsOwnWindows holds the own-window legs to leaving a
// warm project's documents and comments to the vector arms (searchOwnWindowLegs): a search whose
// words the comment and the document hold reads none of their windows through
// embeddings_window_owner in the statement's vector form, where the arms give their meaning, and
// the search still finds both. The control is the statement of before the arms over the same
// search, whose legs read their windows.
func TestAWarmProjectsKeywordCandidateReadsNoneOfItsOwnWindows(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VOWN")
	graphs(t, w.database)
	w.prewarm(t, "VOWN")
	ctx := context.Background()
	parameters := searchParameters{text: "varnish almanac", project: "VOWN", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity())
	settings := searchScanSettings(searchMeaningScan, searchStatementBound)
	ownReads := func(statement string, arguments []any) float64 {
		plan := explaintest.AnalyzedPlanUnder(t, ctx, w.database.Pool, statement, settings, arguments...)
		var read float64
		for _, kind := range []string{refs.ItemComment.WindowKind(), refs.DocumentWindowKind} {
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index == "embeddings_window_owner" && strings.Contains(node.IndexCond, kind) {
					read += (node.Rows + node.RowsRemovedByFilter) * node.Loops
				}
			}
		}
		return read
	}
	if read := ownReads(searchKinds(0).statements().meaningScoped, arguments); read == 0 {
		t.Fatal("control: the statement of before the arms read no comment or document window through its owner, so this reads nothing")
	}
	if read := ownReads(searchKinds(0).statements().vectors.meaningScoped, append(slices.Clone(arguments), []string{"VOWN"})); read != 0 {
		t.Errorf("the vector form read %.0f windows of a warm project's keyword candidates through their owner, want none", read)
	}
	// The issue's own spec document can rank beside the notes, so the hits are held to holding the
	// comment and the notes, not to being them alone.
	target := "/api/v1/search/results?" + url.Values{"q": {"varnish almanac"}, "project": {"VOWN"}}.Encode()
	if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Contains(documents, w.document) ||
		shape != searchShapeMeaningScoped+searchShapeVectors {
		t.Errorf("the search answered the comments %v and documents %v with shape %q, want %s among the documents", comments, documents, shape, w.document)
	}
}
