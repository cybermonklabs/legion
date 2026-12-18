package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// ownByUpkeep records project's partition in the index upkeep's record of the tables it holds
// (index_upkeep_tables), as the upkeep's pass after the partition's first graph does, so a pass's
// want of a rebuild of it is recorded (store.WantIndexUpkeep).
func ownByUpkeep(t *testing.T, database *store.Store, project string) {
	t.Helper()
	seedExec(t, database, "record "+project+"'s partition as the index upkeep's",
		`insert into index_upkeep_tables (table_name, first_seen_option_off)
		 values ('public.' || public.meaning_vectors_partition_name($1), false) on conflict (table_name) do nothing`, project)
}

// partitionWants is how many wants of a rebuild of project's partition index_upkeep_wants holds.
func partitionWants(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var n int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from index_upkeep_wants
		where table_name = 'public.' || public.meaning_vectors_partition_name($1)`, project).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// meaningVectorClusterWait bounds the waits of these tests on the oldest transaction running in
// the cluster, a pass's own among them (xminPastMark, and the loops that run passes until one asks
// for a rebuild). pg_snapshot_xmin is the cluster's, so any parallel test of this package that
// holds a write open, a held test's in-flight transaction or a long statement, holds every other
// test's wait with it: a minute is not enough when the package runs in parallel. A wrong pass
// fails these tests at once rather than late, so the bound costs time only where the code is right.
const meaningVectorClusterWait = 4 * time.Minute

// xminPastMark waits, within meaningVectorClusterWait, until the oldest transaction in the cluster
// is at or past the newest mark of project's dirty rows (none waits for nothing), and answers that
// snapshot xmin, the horizon of a rebuild or a first build begun then.
func xminPastMark(t *testing.T, database *store.Store, project string) string {
	t.Helper()
	for deadline := time.Now().Add(meaningVectorClusterWait); ; time.Sleep(50 * time.Millisecond) {
		var xmin string
		var past bool
		if err := database.Pool.QueryRow(context.Background(), `select pg_snapshot_xmin(pg_current_snapshot())::text,
			pg_snapshot_xmin(pg_current_snapshot()) >= coalesce((select max(clean_after) from meaning_vectors_dirty where project_key = $1), '0'::xid8)`,
			project).Scan(&xmin, &past); err != nil {
			t.Fatal(err)
		}
		if past {
			return xmin
		}
		if time.Now().After(deadline) {
			t.Fatalf("the oldest running transaction stayed at %s, below %s's mark", xmin, project)
		}
	}
}

// rebuildPastMark stands in for the index upkeep serving a want of project's partition, its
// rebuild statement and the horizon it records: it owns the partition for the upkeep and, once the
// oldest transaction in the cluster is at or past the newest mark of the project's dirty rows
// (xminPastMark), rebuilds the graph with REINDEX INDEX CONCURRENTLY and records that xmin as the
// rebuild's horizon on the new graph's OID and file node in index_upkeep, as the upkeep records the
// snapshot xmin it reads just before its own REINDEX (store.IndexUpkeepCleanHorizon).
func rebuildPastMark(t *testing.T, database *store.Store, project string) {
	t.Helper()
	ownByUpkeep(t, database, project)
	partition := "meaning_vectors_p_" + strings.ToLower(project)
	horizon := xminPastMark(t, database, project)
	seedExec(t, database, "rebuild "+project+"'s graph", `reindex index concurrently public.`+partition+store.MeaningVectorGraphSuffix)
	seedExec(t, database, "record the rebuild of "+project+"'s graph",
		`insert into index_upkeep (index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, baseline_at, rebuild_horizon, rebuild_filenode)
		 select 'public.' || c.relname, 'public.' || $1, c.oid, 0, 0, 0, 0, now(), $2::text::xid8, c.relfilenode
		   from pg_class c where c.oid = ('public.' || $1 || '`+store.MeaningVectorGraphSuffix+`')::regclass
		 on conflict (index_name) do update set index_oid = excluded.index_oid, rebuild_horizon = excluded.rebuild_horizon,
		   rebuild_filenode = excluded.rebuild_filenode`, partition, horizon)
}

// Warm is the projects whose partitions this process holds warm, sorted.
func (r *MeaningVectorResidency) Warm() []string {
	if r == nil {
		return nil
	}
	warm := r.warm.Load()
	if warm == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(warm.projects))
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
// their walk, the defence behind the writes that keep a walked partition's copies readable: a
// window whose source text changed since it was embedded (embedded_hash is not content_hash), whose
// owner moved to another project after its vector was copied, and of a project the reader may not
// read (the arms' access test, held here at the statement, since meaningVectorProjects binds no
// project the reader may not read). A text change hides no owner, so its copy stays walked until
// its new vector replaces it. A move writes a dirty row that takes the graph out of search and
// queues the repair that removes the copies (migration 20261215200438), so the moved subtest
// disables both, as a write they missed would leave the graph walked over the copies; each of the
// two holds its search to the walk (+vectors). Each has a control: the same read before the
// change, or as a reader who may read the project, finds the window.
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
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || !strings.HasSuffix(shape, searchShapeVectors) {
			t.Errorf("the arm answered the stale comments %v and documents %v with the shape %q, want none through a walk", comments, documents, shape)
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
		seedExec(t, w.database, "disable the moves' repairs and dirty rows",
			`alter table issues disable trigger meaning_vectors_issue_changed; alter table artifacts disable trigger meaning_vectors_artifact_changed;
			 alter table issues disable trigger meaning_vectors_issue_hidden; alter table artifacts disable trigger meaning_vectors_artifact_hidden`)
		seedExec(t, w.database, "move the comment's issue to VDST", `update issues set project_key = 'VDST', number = 1000 where key = $1`, w.issue)
		seedExec(t, w.database, "move the notes to VDST", `update artifacts set project_key = 'VDST' where id = $1::uuid`, w.document)
		var stale int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
			where project_key = 'VMOV' and (kind = 'comment_block' and owner_id = $1 or kind = 'document_block' and owner_id = $2)`,
			w.comment, w.document).Scan(&stale); err != nil || stale < 2 {
			t.Fatalf("the moved comment's or notes' vectors left the old partition before any repair (rows %d, error %v), so this reads nothing", stale, err)
		}
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || !strings.HasSuffix(shape, searchShapeVectors) {
			t.Errorf("a search of VMOV answered the comments %v and documents %v, whose owners moved to VDST, with the shape %q; want none through a walk",
				comments, documents, shape)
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

// staleCopies is how many windows TestAHideAtTheCapTakesItsGraphOutOfSearchUntilARebuildPassesIt
// gives the owner it hides, each nearer the query than any readable window: past
// store.MeaningVectorHiddenCopiesCap, so the hide takes the graph out of search, and more than the
// walk's depth (meaningVectorWalkDepth), so a walk forced through the graph cannot reach the readable
// windows while their entries stand.
const staleCopies = meaningVectorWalkDepth + 100

// publishedAnswer is target's answer from handler to alice as its JSON, without the fields that
// differ between two runs of one statement (took_ms, search_id), and the id of its search record.
func publishedAnswer(t *testing.T, handler http.Handler, target string) (answer, record string) {
	t.Helper()
	response := serveSearch(handler, searchAs(target, "alice", ""))
	record = searchIDOf(t, target, response)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s's answer: %v", target, err)
	}
	delete(body, "took_ms")
	delete(body, "search_id")
	out, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), record
}

// answerIn is statement's answer, bound to arguments, on tx, after settings: readStatementAnswer
// on a transaction the caller holds, so the answer is read in its snapshot.
func answerIn(t *testing.T, ctx context.Context, tx pgx.Tx, statement string, arguments []any, settings []string) statementAnswer {
	t.Helper()
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		t.Fatalf("set the statement's settings: %v", err)
	}
	answer := statementAnswer{rows: []string{}}
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run the statement: %v", err)
	}
	if _, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) { return struct{}{}, answer.read(row) }); err != nil {
		t.Fatalf("read the statement's answer: %v", err)
	}
	return answer
}

// otherLoginSnapshot connects to database as a login of its own, which it makes and drops at the
// test's end (a role that may only connect, as production's read-only login is to the dispatch
// login), and answers a repeatable-read transaction of it that has taken its snapshot and its
// transaction ID, as a write in flight holds one. Only such a transaction holds a partition's
// clean: a rebuild builds from its own MVCC snapshot, so a copy whose delete committed before it is
// in no graph it makes, whatever read-only snapshots stay open; but a transaction with an ID below
// the mark keeps pg_snapshot_xmin, the clean's reading and a rebuild's horizon, below the mark until
// it ends.
func otherLoginSnapshot(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	role := "meaning_other_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	seedExec(t, database, "make another login", `create role `+role+` login password 'other'`)
	config := database.Pool.Config().ConnConfig.Copy()
	config.User, config.Password = role, "other"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect as %s: %v", role, err)
	}
	testcleanup.Add(t, func() {
		_ = conn.Close(context.Background())
		_, _ = database.Pool.Exec(context.Background(), `drop role if exists `+role)
	})
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take %s's snapshot and transaction ID: %v", role, err)
	}
	return tx
}

// TestAHideAtTheCapTakesItsGraphOutOfSearchUntilARebuildPassesIt holds a write that hides an owner
// whose copies reach store.MeaningVectorHiddenCopiesCap in their partition (an owner moved to
// another project, a comment soft-deleted, a document marked deleted) to taking that project's
// graph out of search in its own transaction: the write writes a dirty row counting them (migration
// 20261215200438), and a search walks no partition of a project whose dirty rows its snapshot sees
// reach the cap, until the index upkeep has rebuilt the partition's graph past them and a prewarm
// pass has read it. The hidden owner has 3,100 windows (staleCopies) beside a handful of readable
// ones, each nearer the query than any readable one. Four proofs, each with its control:
//
//   - Right after the write, the search's answer is the fallback's exactly: that of a server with
//     no residency on the same database, which runs the statement of before the arms, so the arms
//     are off. The control disables the trigger that writes the dirty row: the search walks the
//     partition (+vectors) and its answer is not the fallback's, as it is not in this world with no
//     copy at all, so the comparison can tell the arms on from off.
//   - A search whose snapshot predates the write sees neither the write nor its dirty row: its read
//     of the graphs still finds the partition walkable, and its walk answers as before the write.
//     The control is the same read in a snapshot after the write, which finds it out of search.
//   - After the owner's repair deletes its copies, a walk forced through the graph does not answer
//     the exact answer (the control for the rebuild); after a pass marks the row and asks for a
//     rebuild, the rebuild past the mark, and the pass that then reads the partition, it answers
//     exactly what a scan that reads no graph answers, through the graph, and the search walks the
//     partition again.
//   - With a transaction of another login that took its ID before the write open through the repair
//     and the pass ("another login's transaction"), a rebuild then could record no horizon past the
//     mark, so the pass leaves the partition out of search, asking for none, and the search keeps
//     the fallback's answer; once it ends, the pass asks for the rebuild, and after it the forced
//     walk answers the exact answer. The control is that pass, after the transaction ends.
//
// The walks here are forced through the graph (enable_sort off), since the planner reads a
// partition this small without it and answers exactly at every phase, and a graph of 3,100
// near-duplicate copies holds a forced walk off the readable windows at any walk setting: the
// store's README ("Hidden owners and their dirty rows") records that probe of 2026-12-17. So this
// test holds the cap's lifecycle against a graph its copies do crowd; the recall the cap protects
// in production is measured on the INFRA partition (store.MeaningVectorHiddenCopiesCap's comment).
func TestAHideAtTheCapTakesItsGraphOutOfSearchUntilARebuildPassesIt(t *testing.T) {
	t.Parallel()
	if staleCopies < store.MeaningVectorHiddenCopiesCap {
		t.Fatalf("staleCopies %d is below the cap %d, so the hide takes no graph out of search", staleCopies, store.MeaningVectorHiddenCopiesCap)
	}
	near := `(select array_agg(case when d = 1 then 0.99 when d = 2 + g % 1000 then 0.1 when d = 1002 + g / 1000 then 0.0995 else 0 end order by d)
	           from generate_series(1, 1536) d)::vector`
	for _, row := range []struct {
		name, project, kind, table, trigger, hide string
		held                                      bool
	}{
		{"moved", "VSMV", "comment", "issues", "meaning_vectors_issue_hidden", `update issues set project_key = 'VSDS', number = 1000 where key = $1`, false},
		{"deleted comment", "VSDL", "comment", "comments", "meaning_vectors_comment_hidden", `update comments set deleted_at = now() where issue_key = $1`, false},
		{"deleted document", "VSDD", "document", "artifact_deletions", "meaning_vectors_document_marked",
			`insert into artifact_deletions (artifact_id, deleted_at, deleted_by)
			select a.id, now(), '{"kind":"user","id":"alice"}' from artifacts a where a.issue_key = $1 and a.slug = 'stale'`, false},
		{"deleted comment, another login's transaction in flight", "VSOL", "comment", "comments", "meaning_vectors_comment_hidden",
			`update comments set deleted_at = now() where issue_key = $1`, true},
	} {
		for _, control := range []bool{false, true} {
			if row.held && control {
				continue
			}
			name := row.name
			if control {
				name += ", control: " + row.trigger + " disabled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				project := row.project
				if control {
					project += "C"
				}
				w := newVectorArmWorld(t, project)
				fallback, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: w.database, embedder: w.embedder})
				worded := w.searchAtCutWorld.comment(t, "The "+searchAtCutQuery+" stays aboard.")
				w.embedPost(t, "comment", worded, angledVector(0.9, 7))
				processAllPending(t, w.database, w.embedder)
				createInteractionIssue(t, w.handler, "VSDS", "Another subject", "Its text.")
				other := createSearchIssue(t, w.handler, project, "Trim the jib", "The sail plan.")
				ctx := context.Background()
				var stale, windowKind, windowOwner string
				if row.kind == "document" {
					stale = asOfUpload(t, w.handler, "/api/v1/issues/"+other, "stale.md", "# Stale\n\nThe sheet plan.\n").ID
					windowKind, windowOwner = refs.DocumentWindowKind, stale
					seedExec(t, w.database, "name the stale document", `update artifacts set slug = 'stale' where id = $1::uuid`, stale)
				} else {
					stale = decodeBody[model.Comment](t, asOfWrite(t, w.handler, "POST", "/api/v1/issues/"+other+"/comments",
						map[string]any{"body": "The jib needs a new sheet."}, "alice")).ID
					windowKind, windowOwner = refs.ItemComment.WindowKind(), "comment/"+stale
				}
				// Each window's vector is at a cosine of 0.99 from the query (queryVector, the first
				// axis), nearer than the world's windows at 0.95 and less, and no two are equal: each
				// leans on a pair of axes of its own within the prefix. A graph of many equal vectors
				// leaves some of them unreachable, and a walk that cannot reach a copy is not held to
				// passing over it.
				seedExec(t, w.database, "embed the hidden owner's windows near the query",
					`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					 select $1, $2 || '#s' || g, 'stale window', 'h' || g, 'h' || g, `+near+`, $3, now()
					   from generate_series(1, $4::int) g`, windowKind, windowOwner, w.embedder.Identity(), staleCopies)
				graphs(t, w.database)
				warm := []string{project, "VSDS"}
				slices.Sort(warm)
				w.prewarm(t, warm...)
				// Autovacuum would remove the deleted copies' entries on a timer of its own, so the
				// rebuild is the only thing that does.
				seedExec(t, w.database, "keep autovacuum off the partition",
					`alter table meaning_vectors_p_`+strings.ToLower(project)+` set (autovacuum_enabled = false)`)
				copies := func() int {
					t.Helper()
					var n int
					if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2`,
						project, stale).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				if n := copies(); n != staleCopies {
					t.Fatalf("before the write the partition holds %d of the hidden owner's %d copies, so this reads nothing", n, staleCopies)
				}
				target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
				shape := func(record string) string {
					t.Helper()
					w.served.detached.Wait()
					return oneSearchRecord(t, w.database, "id = $1::uuid", record).Shape
				}
				if _, record := publishedAnswer(t, w.handler, target); !strings.HasSuffix(shape(record), searchShapeVectors) {
					t.Fatalf("before the write the search ran the shape %q, which walks no graph, so this reads nothing", shape(record))
				}
				parameters := searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
				arguments := append(presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity()), []string{project})
				statement := parameters.kinds.statements().vectors.meaningScoped
				walk := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local enable_sort = off")
				exact := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local enable_indexscan = off")
				before := readStatementAnswer(t, ctx, w.database, statement, arguments, walk)
				walkable := func(tx pgx.Tx) bool {
					t.Helper()
					read, err := store.ReadMeaningVectorIndexes(ctx, tx, []string{project})
					if err != nil || len(read) != 1 {
						t.Fatalf("read %s's graph: %v, %v", project, read, err)
					}
					return read[0].Resident
				}
				old, err := w.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = old.Rollback(ctx) }()
				if !walkable(old) {
					t.Fatalf("before the write a search's read finds %s's graph not walkable", project)
				}
				var held pgx.Tx
				if row.held {
					held = otherLoginSnapshot(t, w.database)
					defer func() { _ = held.Rollback(ctx) }()
				}
				if control {
					seedExec(t, w.database, "disable "+row.trigger, `alter table `+row.table+` disable trigger `+row.trigger)
				}
				seedExec(t, w.database, "hide the owner", row.hide, other)
				if !control {
					read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{project})
					if err != nil || len(read) != 1 || !read[0].OutOfSearch || read[0].HiddenCopies < staleCopies {
						t.Fatalf("after the write %s's graph reads %+v (error %v); want its dirty rows counting the %d hidden copies at least, at or past the cap %d",
							project, read, err, staleCopies, store.MeaningVectorHiddenCopiesCap)
					}
				}

				// A search whose snapshot predates the write.
				if !control {
					if !walkable(old) {
						t.Errorf("a search whose snapshot predates the write finds %s's graph not walkable", project)
					}
					if during := answerIn(t, ctx, old, statement, arguments, walk); !slices.Equal(during.rows, before.rows) {
						t.Errorf("a search whose snapshot predates the write answered %v, before the write %v", during.items, before.items)
					}
					fresh, err := w.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
					if err != nil {
						t.Fatal(err)
					}
					if walkable(fresh) {
						t.Errorf("control: a search whose snapshot follows the write finds %s's graph walkable", project)
					}
					_ = fresh.Rollback(ctx)
				}
				if err := old.Rollback(ctx); err != nil {
					t.Fatal(err)
				}

				// Right after the write: the fallback's answer exactly.
				answered, record := publishedAnswer(t, w.handler, target)
				fallen, _ := publishedAnswer(t, fallback, target)
				walked := strings.HasSuffix(shape(record), searchShapeVectors)
				if control {
					if !walked || answered == fallen {
						t.Errorf("control: with %s disabled the search ran the shape %q and answered the fallback's answer: %t, want a walk and another answer",
							row.trigger, shape(record), answered == fallen)
					}
					return
				}
				if walked || answered != fallen {
					t.Errorf("right after the write the search ran the shape %q and answered\n%s\nwhere the fallback answered\n%s", shape(record), answered, fallen)
				}

				// After the repair, its dead entries; after the pass, the exact answer.
				queued := func() int {
					t.Helper()
					var n int
					if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				// The moved owner's repair copies its 3,100 windows into VSDS's graph 100 a step.
				for deadline := time.Now().Add(5 * time.Minute); copies() != 0 || queued() != 0; time.Sleep(100 * time.Millisecond) {
					if _, err := store.RepairMeaningVectorOwners(ctx, w.database.Pool, store.MeaningVectorOwnerRepairBatch); err != nil {
						t.Fatal(err)
					}
					if time.Now().After(deadline) {
						t.Fatalf("the owner's repair left %d of its copies in the partition and %d repairs queued", copies(), queued())
					}
				}
				truth := readStatementAnswer(t, ctx, w.database, statement, arguments, exact)
				for _, want := range []string{"comment/" + w.comment, "document/" + w.document, "comment/" + worded} {
					if !slices.Contains(truth.items, want) {
						t.Fatalf("the exact answer %v holds no %s, so this reads nothing", truth.items, want)
					}
				}
				if dead := readStatementAnswer(t, ctx, w.database, statement, arguments, walk); slices.Equal(dead.rows, truth.rows) {
					t.Errorf("control: with the copies' entries in the graph the forced walk answered the exact answer %v, so this cannot tell the rebuild", truth.items)
				}
				ownByUpkeep(t, w.database, project)
				if row.held {
					w.residency.Prewarm(ctx, w.database, time.Minute)
					if slices.Contains(w.residency.Warm(), project) {
						t.Errorf("with another login's transaction in flight the pass published %s warm", project)
					}
					if wants := partitionWants(t, w.database, project); wants != 0 {
						t.Errorf("with another login's transaction in flight the pass asked for %d rebuilds of %s, want none", wants, project)
					}
					fresh, err := w.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
					if err != nil {
						t.Fatal(err)
					}
					if walkable(fresh) {
						t.Errorf("with another login's transaction in flight a search finds %s's graph walkable after the pass", project)
					}
					_ = fresh.Rollback(ctx)
					answered, record := publishedAnswer(t, w.handler, target)
					if fallen, _ := publishedAnswer(t, fallback, target); strings.HasSuffix(shape(record), searchShapeVectors) || answered != fallen {
						t.Errorf("with another login's transaction in flight, after the pass the search ran the shape %q and answered\n%s\nwhere the fallback answered\n%s",
							shape(record), answered, fallen)
					}
					if err := held.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
				for deadline := time.Now().Add(meaningVectorClusterWait); partitionWants(t, w.database, project) == 0; time.Sleep(50 * time.Millisecond) {
					w.residency.Prewarm(ctx, w.database, time.Minute)
					if time.Now().After(deadline) {
						t.Fatalf("control: once no older transaction is open no pass asked for a rebuild of %s", project)
					}
				}
				rebuildPastMark(t, w.database, project)
				w.prewarm(t, warm...)
				if cleaned := readStatementAnswer(t, ctx, w.database, statement, arguments, walk); !slices.Equal(cleaned.rows, truth.rows) {
					t.Errorf("after the pass the walk answered %v (total %d, reachable %d), the exact answer %v (total %d, reachable %d)",
						cleaned.items, cleaned.total, cleaned.reachable, truth.items, truth.total, truth.reachable)
				}
				index := "meaning_vectors_p_" + strings.ToLower(project) + "_hnsw"
				var through float64
				for _, node := range explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, ctx, w.database.Pool, statement, walk, arguments...)) {
					if node.Index == index {
						through += node.Rows * node.Loops
					}
				}
				if through == 0 {
					t.Errorf("after the pass the statement read no row through %s: its walk is no graph walk, or the graph's entries still end it", index)
				}
				if _, record := publishedAnswer(t, w.handler, target); !strings.HasSuffix(shape(record), searchShapeVectors) {
					t.Errorf("after the pass the search ran the shape %q, which walks no graph", shape(record))
				}
			})
		}
	}
}

// TestAHiddenOwnersNearestCopyIsInNoAnswerBelowTheCap holds access exact where a hide leaves its
// partition walked (condition 3 of dispatch://INFRA-8556/artifact/meaning-arm-threshold-decision-md):
// VACC's comment arm and document arm each find, nearest the query of any window, a copy of an
// owner hidden from every reader, a comment soft-deleted and a document marked deleted, whose few
// copies stay below store.MeaningVectorHiddenCopiesCap. After the hides, with the copies live, and
// after their repair, with the copies deleted and their graph entries left (autovacuum is off and
// no rebuild runs), the search still walks VACC's graph (+vectors), and neither hidden owner is in
// its answer, in the statement's rows, or in its count (total), which is the two owners' items
// fewer than before the hides. The statement's own reads are forced through the graph (enable_sort
// off), where the planner would read a partition this small without it. The rule of every hide
// taking the graph out of search fails it, as the search no longer walks. Its control runs in the
// test, with the copies live: the walk with both arms' live-row re-checks of their owners written
// true (meaningVectorDocumentLive, meaningVectorCommentLive) answers both hidden owners.
func TestAHiddenOwnersNearestCopyIsInNoAnswerBelowTheCap(t *testing.T) {
	t.Parallel()
	const project = "VACC"
	w := newVectorArmWorld(t, project)
	ctx := context.Background()
	hiddenComment := w.searchAtCutWorld.comment(t, "The mast needs a new stay.")
	w.embedPost(t, "comment", hiddenComment, angledVector(0.99, 5))
	hiddenDocument := asOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "# Rigging\n\nThe shrouds are slack.\n").ID
	windowOwedOwners(t, w.served.deps)
	embedWindowsAs(t, w.database, w.embedder, "document_block", hiddenDocument, angledVector(0.99, 6))
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	seedExec(t, w.database, "keep autovacuum off the partition, so the deleted copies' entries stay",
		`alter table meaning_vectors_p_`+strings.ToLower(project)+` set (autovacuum_enabled = false)`)
	w.prewarm(t, project)
	parameters := searchParameters{text: searchAtCutQuery, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := append(presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity()), []string{project})
	statement := parameters.kinds.statements().vectors.meaningScoped
	walk := append(searchScanSettings(searchMeaningScan, searchStatementBound), "set local enable_sort = off")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	hidden := []string{"comment/" + hiddenComment, "document/" + hiddenDocument}
	before := readStatementAnswer(t, ctx, w.database, statement, arguments, walk)
	for _, item := range hidden {
		if !slices.Contains(before.items, item) {
			t.Fatalf("before the hides the walk's answer %v holds no %s, so this reads nothing", before.items, item)
		}
	}
	if comments, documents, shape := w.meaningHits(t, target); !slices.Contains(comments, hiddenComment) || !slices.Contains(documents, hiddenDocument) ||
		shape != searchShapeMeaningScoped+searchShapeVectors {
		t.Fatalf("before the hides the search answered the comments %v and the documents %v with the shape %q; want both owners, found by a walk", comments, documents, shape)
	}
	seedExec(t, w.database, "soft-delete the comment", `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`, hiddenComment)
	seedExec(t, w.database, "mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, hiddenDocument)
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, []string{project})
	if err != nil || len(read) != 1 || read[0].OutOfSearch || read[0].HiddenCopies == 0 || !read[0].Resident {
		t.Fatalf("after the hides %s's graph reads %+v (error %v); want the hidden copies counted, below the cap, and the graph resident", project, read, err)
	}
	answers := func(phase string) {
		t.Helper()
		comments, documents, shape := w.meaningHits(t, target)
		if shape != searchShapeMeaningScoped+searchShapeVectors {
			t.Errorf("%s the search ran the shape %q; want it to walk %s's graph", phase, shape, project)
		}
		if slices.Contains(comments, hiddenComment) || slices.Contains(documents, hiddenDocument) {
			t.Errorf("%s the search answered the comments %v and the documents %v, a hidden owner among them", phase, comments, documents)
		}
		answer := readStatementAnswer(t, ctx, w.database, statement, arguments, walk)
		for _, item := range hidden {
			if slices.Contains(answer.items, item) {
				t.Errorf("%s the walk's answer %v holds the hidden %s", phase, answer.items, item)
			}
		}
		if answer.total != before.total-int64(len(hidden)) {
			t.Errorf("%s the walk counts %d items, before the hides %d; want the hidden owners' %d fewer", phase, answer.total, before.total, len(hidden))
		}
	}
	answers("with the hidden copies live,")
	// The control, in the suite, while the hidden copies are live: the same walk with each arm's
	// live-row re-check of its owner written true, planted in the statement as
	// search_project_access_plan_test.go plants its own
	// fault, answers both hidden owners. The re-checks bind the acting credential at the statement's
	// own parameter, so the control finds the one placeholder at which both arms' re-checks stand,
	// each once; a rewritten arm fails here rather than passing an unplanted control.
	var predicates []string
	for number := 1; number <= len(arguments); number++ {
		document, comment := meaningVectorDocumentLive(searchParam(number)), meaningVectorCommentLive(searchParam(number))
		if strings.Count(statement, document) == 1 && strings.Count(statement, comment) == 1 {
			predicates = append(predicates, document, comment)
		}
	}
	if len(predicates) != 2 {
		t.Fatalf("the walk's statement holds both arms' live-row re-checks, each once, at %d of its %d parameters, want one: the control plants no fault",
			len(predicates)/2, len(arguments))
	}
	planted := statement
	for _, predicate := range predicates {
		planted = strings.Replace(planted, predicate, "true", 1)
	}
	without := readStatementAnswer(t, ctx, w.database, planted, arguments, walk)
	for _, item := range hidden {
		if !slices.Contains(without.items, item) {
			t.Errorf("control: with the live-row re-checks written true the walk answered %v, which holds no %s; the re-check is what keeps the hidden owners out", without.items, item)
		}
	}
	copies := func() int {
		t.Helper()
		var n int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id in ($2, $3)`,
			project, hiddenComment, hiddenDocument).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(time.Minute); copies() != 0; time.Sleep(100 * time.Millisecond) {
		if _, err := store.RepairMeaningVectorOwners(ctx, w.database.Pool, store.MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hidden owners' repairs left %d copies in %s", copies(), project)
		}
	}
	answers("with the hidden copies deleted and their graph entries left,")
}

// TestAProjectWithNoWarmGraphKeepsItsMeaningHalfBesideOneWithIt holds a search of every project
// to walking the graphs of the warm projects alone: VWRM's comment and document are found by
// meaning, and VCOL's, whose partition the database no longer records as read though this process
// still holds it warm, are not, as before the arms. The control prewarms VCOL again, after which the
// same search finds its comment and document as well.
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
	w.prewarm(t, "VCOL", "VWRM")
	seedExec(t, w.database, "forget that VCOL's partition was read",
		`delete from meaning_vectors_residency where partition_oid = 'meaning_vectors_p_vcol'::regclass`)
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

// TestNoVectorWalkPlansAnAntiJoin holds each vector arm's walk, planned under the statement's own
// settings, to no anti join: an anti join in the walk, over a table without statistics, is the
// estimate that made the planner give up the document arm's graph walk for a read of every window
// of the partition, sorted, on the production-shaped seeded corpus of 2026-12-09
// (meaningVectorDocumentLive). The control writes the document arm's deleted test as a bare not
// exists, as it stood before, and its walk plans an anti join.
func TestNoVectorWalkPlansAnAntiJoin(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VANT")
	graphs(t, w.database)
	ctx := context.Background()
	parameters := searchParameters{text: "index test", project: "VANT", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := append(presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity()), []string{"VANT"})
	settings := searchScanSettings(searchMeaningScan, searchStatementBound)
	antiJoinIn := func(statement, arm string) (bool, string) {
		t.Helper()
		root, planJSON := planTreeOf(t, w.database, statement, arguments, settings...)
		alias := "meaning_" + arm + "_walk"
		walk := root.find(func(node planNode) bool { return node.SubplanName == "CTE "+alias || node.Alias == alias })
		if walk == nil {
			t.Fatalf("the plan has no %s walk:\n%s", arm, planString(t, planJSON))
		}
		return walk.find(func(node planNode) bool { return node.JoinType == "Anti" }) != nil, planString(t, planJSON)
	}
	statement := parameters.kinds.statements().vectors.meaningScoped
	deleted := "not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)"
	if neutral := meaningVectorTestNeutral(deleted); strings.Count(statement, neutral) != 1 {
		t.Fatalf("the statement holds the document arm's neutral deleted test %d times, want 1", strings.Count(statement, neutral))
	}
	bare := strings.Replace(statement, meaningVectorTestNeutral(deleted), deleted, 1)
	if anti, plan := antiJoinIn(bare, "document"); !anti {
		t.Fatalf("control: with the deleted test written bare the document walk plans no anti join:\n%s", plan)
	}
	for _, arm := range []string{"document", "comment"} {
		if anti, plan := antiJoinIn(statement, arm); anti {
			t.Errorf("the %s arm's walk plans an anti join:\n%s", arm, plan)
		}
	}
}

// TestAWarmProjectsKeywordCandidateReadsNoneOfItsOwnWindows holds the own-window legs to leaving a
// warm project's documents and comments that the vector arms can find to those arms
// (searchOwnWindowLegs): a search whose words the comment and the document hold reads none of their
// windows through embeddings_window_owner in the statement's vector form, where the arms give their
// meaning, and the search still finds both. The legs test that the arms can find each candidate by
// its copies in the partition and their source rows by key, not by its windows through their owner,
// so the count holds under that test. The control is the statement of before the arms over the same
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

// TestAWalkedCandidateTheVectorArmCannotFindKeepsItsOwnWindowsMeaning holds the own-window legs to
// giving a keyword candidate of a walked project the meaning of its own windows exactly where its
// kind's vector arm cannot find it (searchOwnWindowLegs), and to one meaning row for it either way.
// The comment and the notes hold the query's words, and their windows mean the query. Before any
// change the arm finds both, and each has one meaning row, the arm's: the legs give neither one. In
// "text changed" their windows' text changes after they were embedded, which hides no owner, so the
// graph stays walked and the walk leaves the windows out (embedded_hash is not content_hash). In
// "moved in" the issue and the notes move from another warm project into the searched one, whose
// partition holds no copy of them until their repair, which no loop runs here, copies them. The
// issue's move queues its comments', messages' and asks' rows of search_items in its own
// transaction, so the worker relabels them with the new project, as every move must since a
// scoped search tests that label (searchBM25Label, TestNothingMovesASearchItemToAnotherProject);
// the notes' own row is queued by the artifact's move. In
// each the search still walks the graph (+vectors), and each of the two has one meaning row, its
// own windows' (own_window_comment, own_window_document): the legs before this rule, which left
// every candidate of a walked project to the arm, gave them none.
func TestAWalkedCandidateTheVectorArmCannotFindKeepsItsOwnWindowsMeaning(t *testing.T) {
	t.Parallel()
	const query = "varnish almanac"
	for _, row := range []struct{ name, from, to string }{{"text changed", "VOTX", "VOTX"}, {"moved in", "VOMF", "VOMT"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.from)
			w.embedder.vectors[query] = queryVector()
			warm := []string{row.from}
			if row.to != row.from {
				createInteractionIssue(t, w.handler, row.to, "Another subject", "Its text.")
				warm = append(warm, row.to)
			}
			graphs(t, w.database)
			w.prewarm(t, warm...)
			items := []string{"comment/" + w.comment, "document/" + w.document}
			if meaning, own := w.ownWindowMeaningRows(t, query, row.from, items); !slices.Equal(meaning, items) || len(own) != 0 {
				t.Fatalf("control: before any change the meaning rows of %v are %v, %v of them the legs', want one each, the arm's", items, meaning, own)
			}
			ctx := context.Background()
			if row.to == row.from {
				seedExec(t, w.database, "change the comment's and the notes' text after they were embedded",
					`update embeddings set content_hash = content_hash || '-edited'
					  where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1
					     or kind = 'document_block' and split_part(id, '#', 1) = $2`, w.comment, w.document)
			} else {
				seedExec(t, w.database, "move the comment's issue to "+row.to+", queueing its posts' search rows for relabelling",
					`with moved as (update issues set project_key = $2, number = 1000 where key = $1 returning key)
					 insert into search_items_queue (kind, item_id)
					 select 'comment', c.id::text from comments c join moved on c.issue_key = moved.key
					 union all select 'message', m.id::text from messages m join moved on m.issue_key = moved.key
					 union all select 'ask', k.id::text from asks k join moved on k.issue_key = moved.key`, w.issue, row.to)
				seedExec(t, w.database, "move the notes to "+row.to, `update artifacts set project_key = $2 where id = $1::uuid`, w.document, row.to)
				drainSearchItems(t, ctx, w.database)
				var copied int
				if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors
					where project_key = $1 and (kind = 'comment_block' and owner_id = $2 or kind = 'document_block' and owner_id = $3)`,
					row.to, w.comment, w.document).Scan(&copied); err != nil || copied != 0 {
					t.Fatalf("%s holds %d copies of the moved comment and notes before any repair (error %v), so this reads nothing", row.to, copied, err)
				}
			}
			target := "/api/v1/search/results?" + url.Values{"q": {query}, "project": {row.to}}.Encode()
			if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Contains(documents, w.document) ||
				shape != searchShapeMeaningScoped+searchShapeVectors {
				t.Errorf("the search of %s answered the comments %v and documents %v with shape %q, want %s and %s among the documents through a walk",
					row.to, comments, documents, shape, w.comment, w.document)
			}
			if meaning, own := w.ownWindowMeaningRows(t, query, row.to, items); !slices.Equal(meaning, items) || !slices.Equal(own, items) {
				t.Errorf("the meaning rows of %v are %v, %v of them the legs', want one each, the legs'", items, meaning, own)
			}
		})
	}
}

// ownWindowMeaningRows reads the vector form of the scoped meaning statement for query in project,
// walking project's graph as runMeaningSearch binds it, and answers each of its meaning rows of
// items ("kind/id") that legs holds (meaning) and each that the own-window legs gave (own), sorted.
func (w *vectorArmWorld) ownWindowMeaningRows(t *testing.T, query, project string, items []string) (meaning, own []string) {
	t.Helper()
	parameters := searchParameters{text: query, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := append(presentMeaningArguments(t, t.Context(), w.database, parameters, queryVector(), w.embedder.Identity()), []string{project})
	read := cutReadArrays(t, w.database, cutReading(t, explaintest.Statement{SQL: parameters.kinds.statements().vectors.meaningScoped, Args: arguments},
		`select array(select kind || '/' || id from legs where list = 'meaning' order by 1),
		        array(select kind || '/' || id from (select kind, id from own_window_comment union all select kind, id from own_window_document) o order by 1)`), 2)
	of := func(rows []string) []string {
		return slices.DeleteFunc(rows, func(row string) bool { return !slices.Contains(items, row) })
	}
	return of(read[0]), of(read[1])
}

// TestAVectorArmLeavesOutADeletedDocument holds the document vector arm to the delete rule every
// other search path applies (the arm over embeddings, the keyword arms' owner filter): once the
// database holds the notes marked deleted in artifact_deletions, as a build of the marked delete
// leaves them in a database this build serves (markDeleted: no route of this build writes the
// mark), a search with the arms on no longer answers them. This build's removal deletes the
// document's windows, and with them their copies (TestARemovalLeavesNoMeaningVectorCopyOfTheDocumentsWindows),
// and its artifact row in one transaction, whose delete trigger (meaning_vectors_artifact_hidden_delete)
// marks the partition dirty in that transaction: the store holds that hiding write
// (TestAWriteThatHidesAnOwnerMarksItsPartitionDirty, "a document deleted"). The mark's write marks
// the partition dirty counting the notes' copies, below store.MeaningVectorHiddenCopiesCap, so the
// search still walks the graph and the arm's re-check leaves the notes out of its walk ("dirty");
// with the mark's triggers disabled, as a write they missed would leave the partition with no dirty
// row, the re-check leaves them out just the same ("re-check"). The control is the same search
// before the mark, which answers the notes by meaning alone; TestTheSearchArmsLeaveOutADeletedDocument,
// which runs no residency, never reaches this arm.
func TestAVectorArmLeavesOutADeletedDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		disable       bool
	}{{"dirty", "VDEL", false}, {"re-check", "VDER", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			w.prewarm(t, row.project)
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			if _, documents, shape := w.meaningHits(t, target); !slices.Equal(documents, []string{w.document}) || shape != searchShapeMeaningScoped+searchShapeVectors {
				t.Fatalf("control: before the mark the arm answered the documents %v with shape %q, want %s by meaning", documents, shape, w.document)
			}
			if row.disable {
				seedExec(t, w.database, "disable the mark's dirty row and repair", `alter table artifact_deletions disable trigger meaning_vectors_document_marked;
					alter table artifact_deletions disable trigger meaning_vectors_document_mark_changed`)
			}
			markDeleted(t, w.database, w.document, 1)
			var copies int
			if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
				where project_key = $1 and kind = 'document_block' and owner_id = $2`, row.project, w.document).Scan(&copies); err != nil || copies == 0 {
				t.Fatalf("before any repair the deleted notes left %d copies in the partition (error %v), so this reads nothing", copies, err)
			}
			if !row.disable {
				read, err := store.ReadMeaningVectorIndexes(context.Background(), w.database.Pool, []string{row.project})
				if err != nil || len(read) != 1 || read[0].HiddenCopies != int64(copies) || read[0].OutOfSearch {
					t.Fatalf("after the mark %s's graph reads %+v (error %v); want its dirty row counting the notes' %d copies, below the cap", row.project, read, err, copies)
				}
			}
			_, documents, shape := w.meaningHits(t, target)
			if slices.Contains(documents, w.document) {
				t.Errorf("after its delete the search (shape %q) answered the deleted notes %s among %v", shape, w.document, documents)
			}
			if !strings.HasSuffix(shape, searchShapeVectors) {
				t.Errorf("after the delete the search ran the shape %q; want a walk below the cap", shape)
			}
		})
	}
}

// TestAWindowOverABlockTheReaderMayNotSeeGivesThemNoVectorHit holds the arms to the test the
// own-window legs make of a window's covered blocks (TestAWindowCoveringABlockTheReaderMayNotSeeGivesThemNoMeaning):
// the notes' one window is made to cover only a block its author, alice, keeps to herself, so bob,
// who may read the notes but not that block, is not answered the notes by meaning alone. The
// control is alice's same search, which may see the block and is answered the notes.
func TestAWindowOverABlockTheReaderMayNotSeeGivesThemNoVectorHit(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VPRB")
	ctx := context.Background()
	var refKey string
	if err := w.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, w.document).Scan(&refKey); err != nil {
		t.Fatal(err)
	}
	const hidden = "vprivate"
	seedExec(t, w.database, "make the notes' windows cover the hidden block alone",
		`update embeddings set covers = array[$2::text] where kind = 'document_block' and split_part(id, '#', 1) = $1`, w.document, hidden)
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "block", ID: refKey + "#" + hidden, Supertag: "block", State: graphstore.StateLive,
		MadeAt: time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("keep the hidden block to alice: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	graphs(t, w.database)
	w.prewarm(t, "VPRB")
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VPRB"}}.Encode()
	documentsAs := func(login string) []string {
		return unindexedKindsAnswerOf(t, target, serveSearch(w.handler, searchAs(target, login, ""))).hits["document"]
	}
	if documents := documentsAs("alice"); !slices.Contains(documents, w.document) {
		t.Fatalf("control: alice, who may see the hidden block, was answered the documents %v, want %s", documents, w.document)
	}
	if documents := documentsAs("bob"); slices.Contains(documents, w.document) {
		t.Errorf("bob, who may not see the one block the notes' window covers, was answered the notes %s by meaning alone: %v", w.document, documents)
	}
}

// TestNoPublishedSearchDescriptionSaysCommentsAndDocumentsAreFoundByWordsAlone holds every
// description a client reads of search to what search does since the vector arms: the committed
// OpenAPI documents' GET /api/v1/search, GET /api/v1/search/results and GET /api/v2/search-results,
// and the dispatch_search tool, each say comments and documents are found by meaning where their
// project's meaning vector graph is read, and none says they are found by their words alone until
// those kinds have vector indexes of their own (c-coverage-restored). The control is the
// related-item routes' description, which still says the related-item check finds them by their
// words, as its statement walks no graph.
func TestNoPublishedSearchDescriptionSaysCommentsAndDocumentsAreFoundByWordsAlone(t *testing.T) {
	t.Parallel()
	const stale, current = "vector indexes of their own", "meaning vector graph"
	described := map[string]string{}
	for _, document := range []struct {
		version apiVersion
		paths   []string
	}{
		{apiV1, []string{"/api/v1/search", "/api/v1/search/results", "/api/v1/projects/{key}/related"}},
		{apiV2, []string{"/api/v2/search-results"}},
	} {
		var read struct {
			Paths map[string]map[string]struct {
				Description string `json:"description"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(committedOpenAPIOf(t, document.version), &read); err != nil {
			t.Fatal(err)
		}
		for _, path := range document.paths {
			described["GET "+path] = read.Paths[path]["get"].Description
		}
	}
	for _, tool := range toolspec.DispatchTools {
		if tool.Name == "dispatch_search" {
			described["tool dispatch_search"] = tool.Description
		}
	}
	if related := described["GET /api/v1/projects/{key}/related"]; !strings.Contains(related, relatedVectorArmsLead) {
		t.Fatalf("control: the related-item route's description does not say its check finds comments and documents by their words: %q", related)
	}
	delete(described, "GET /api/v1/projects/{key}/related")
	if len(described) != 4 {
		t.Fatalf("read the descriptions of %v, want four", slices.Sorted(maps.Keys(described)))
	}
	for name, description := range described {
		if strings.Contains(description, stale) || !strings.Contains(description, current) {
			t.Errorf("%s's description says comments and documents wait for %q, or never names the %s they are found through: %q", name, stale, current, description)
		}
	}
}
