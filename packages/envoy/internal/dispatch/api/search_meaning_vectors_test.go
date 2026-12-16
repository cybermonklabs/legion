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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// staleCopies is how many windows TestAStaleGraphEntryTakesNoPlaceInTheWalk gives the owner it
// hides, each nearer the query than any readable window: more than the walk's depth
// (meaningVectorWalkDepth), and enough that, left in the partition as rows or as dead graph
// entries, they end pgvector's walk before it reaches the readable windows at all, whatever the
// re-check does.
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
// login), and answers a repeatable-read transaction of it that has taken its snapshot: VACUUM keeps
// every row deleted after it until it ends, whoever deleted the row.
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
	if _, err := tx.Exec(ctx, `select 1`); err != nil {
		t.Fatalf("take %s's snapshot: %v", role, err)
	}
	return tx
}

// TestAStaleGraphEntryTakesNoPlaceInTheWalk holds every write that hides an owner from the readers
// of its project (an owner moved to another project, a comment soft-deleted, a document marked
// deleted) to taking that project's graph out of search in its own transaction, so rows outside a
// reader's access change no answer: the write writes a dirty row (migration 20261215200438), and a
// search walks no partition of a project whose dirty row its snapshot sees, until a prewarm pass
// has VACUUMed the partition after the owner's repair. The hidden owner has 3,100 windows, each
// nearer the query than any readable one, so left in the partition, as live rows or as the dead
// graph entries of deleted ones, they end the walk before it reaches the readable windows. Four
// proofs, each with its control:
//
//   - Right after the write, the search's answer is the fallback's exactly: that of a server with
//     no residency on the same database, which runs the statement of before the arms. The control
//     disables the trigger that writes the dirty row: the search walks the partition, with the
//     owner's copies still in it, and answers otherwise.
//   - A search whose snapshot predates the write sees neither the write nor its dirty row: its read
//     of the graphs still finds the partition walkable, and its walk answers as before the write.
//     The control is the same read in a snapshot after the write, which finds the partition dirty.
//   - After the owner's repair deletes its copies, their dead graph entries still end a walk: the
//     walk's answer is not the exact one (the control for the VACUUM). After the pass that cleans
//     the partition, the walk answers exactly what a scan that reads no graph answers, and the
//     search walks the partition again.
//   - With a repeatable-read snapshot of another login open from before the write through the
//     repair and the pass ("another login's snapshot"), VACUUM cannot remove the deleted copies, so
//     the pass leaves the partition dirty and the search keeps the fallback's answer; once that
//     snapshot ends, the next pass cleans it and the walk answers the exact answer. The control is
//     that second pass, after the snapshot ends.
//
// The world holds a comment that shares the query's word, whose meaning the fallback reads through
// its own windows and a walk through the graph: a walk the hidden copies end leaves it ranked by
// its words alone, so the control's answer differs from the fallback's.
func TestAStaleGraphEntryTakesNoPlaceInTheWalk(t *testing.T) {
	t.Parallel()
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
		{"deleted comment, another login's snapshot", "VSOL", "comment", "comments", "meaning_vectors_comment_hidden",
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
				// pass's VACUUM is the only one.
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
				defer old.Rollback(ctx)
				if !walkable(old) {
					t.Fatalf("before the write a search's read finds %s's graph not walkable", project)
				}
				var held pgx.Tx
				if row.held {
					held = otherLoginSnapshot(t, w.database)
					defer held.Rollback(ctx)
				}
				if control {
					seedExec(t, w.database, "disable "+row.trigger, `alter table `+row.table+` disable trigger `+row.trigger)
				}
				seedExec(t, w.database, "hide the owner", row.hide, other)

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
					t.Errorf("control: with the copies' dead entries in the graph the walk answered the exact answer %v, so this cannot tell the VACUUM", truth.items)
				}
				if row.held {
					w.residency.Prewarm(ctx, w.database, time.Minute)
					if slices.Contains(w.residency.Warm(), project) {
						t.Errorf("with another login's snapshot open the pass published %s warm", project)
					}
					fresh, err := w.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
					if err != nil {
						t.Fatal(err)
					}
					if walkable(fresh) {
						t.Errorf("with another login's snapshot open a search finds %s's graph walkable after the pass", project)
					}
					_ = fresh.Rollback(ctx)
					answered, record := publishedAnswer(t, w.handler, target)
					if fallen, _ := publishedAnswer(t, fallback, target); strings.HasSuffix(shape(record), searchShapeVectors) || answered != fallen {
						t.Errorf("with another login's snapshot open, after the pass the search ran the shape %q and answered\n%s\nwhere the fallback answered\n%s",
							shape(record), answered, fallen)
					}
					if err := held.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				}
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

// TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash holds the arms to the graphs the
// database records as read into shared buffers (meaning_vectors_residency): a project whose
// partition has no valid graph, a graph built and not prewarmed, a graph rebuilt since its prewarm
// concurrently (another OID) or in place (the same OID and another file), a partition rewritten in
// place (VACUUM FULL), the record emptied as crash recovery empties every unlogged table, and an
// epoch of an earlier server start, which a clean restart leaves, each keep the statement of before
// the arms, which finds neither the comment nor the document by meaning alone and names its shape
// alone. The process's own state still holds the partition warm through each, so each is read off
// the database. Each has its control, the prewarm pass after it, after which the search finds both
// and names +vectors.
func TestASearchWalksNoGraphThatIsMissingColdRebuiltOrEmptiedByACrash(t *testing.T) {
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
	for _, change := range []struct{ why, statement string }{
		{"the graph rebuilt concurrently since its prewarm", `reindex index concurrently meaning_vectors_p_vcld_hnsw`},
		{"the graph rebuilt in place since its prewarm", `reindex index meaning_vectors_p_vcld_hnsw`},
		{"the partition rewritten in place since its prewarm", `vacuum full meaning_vectors_p_vcld`},
		{"the record emptied as crash recovery empties it", `truncate meaning_vectors_residency, meaning_vectors_residency_epochs`},
		{"an epoch of an earlier server start", `update meaning_vectors_residency_epochs set server_started = server_started - interval '1 hour'`},
	} {
		seedExec(t, w.database, change.why, change.statement)
		if warm := w.residency.Warm(); !slices.Equal(warm, []string{"VCLD"}) {
			t.Fatalf("%s: the process holds %v warm, want VCLD, so the search would not read the database", change.why, warm)
		}
		falls(t, change.why)
		w.prewarm(t, "VCLD")
		walks(t, "the pass after "+change.why)
	}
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
	if err != nil || len(read) != 1 {
		t.Fatalf("read VROW's graph: %v, %v", read, err)
	}
	evict()
	if _, err := w.database.PrewarmMeaningVectorPartition(ctx, read[0]); err != nil {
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

// TestAVectorArmLeavesOutADeletedDocument holds the document vector arm to the delete rule every
// other search path applies (the arm over embeddings, the keyword arms' owner filter): once
// DELETE /api/v1/artifacts/{id} marks the notes deleted in artifact_deletions, a search with the
// arms on no longer answers them. The mark's write marks the partition dirty, so the search falls
// back to the statement of before the arms until a pass cleans it ("dirty"); with the mark's
// triggers disabled, as a write they missed would leave the partition walked over the notes'
// copies, the arm's re-check still leaves the notes out of its walk ("re-check"). The control is
// the same search before the delete, which answers the notes by meaning alone;
// TestTheSearchArmsLeaveOutADeletedDocument, which runs no residency, never reaches this arm.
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
				t.Fatalf("control: before the delete the arm answered the documents %v with shape %q, want %s by meaning", documents, shape, w.document)
			}
			if row.disable {
				seedExec(t, w.database, "disable the mark's dirty row and repair", `alter table artifact_deletions disable trigger meaning_vectors_document_marked;
					alter table artifact_deletions disable trigger meaning_vectors_document_mark_changed`)
			}
			removedDocument(t, w.handler, w.document)
			var copies int
			if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
				where project_key = $1 and kind = 'document_block' and owner_id = $2`, row.project, w.document).Scan(&copies); err != nil || copies == 0 {
				t.Fatalf("before any repair the deleted notes left %d copies in the partition (error %v), so this reads nothing", copies, err)
			}
			_, documents, shape := w.meaningHits(t, target)
			if slices.Contains(documents, w.document) {
				t.Errorf("after its delete the search (shape %q) answered the deleted notes %s among %v", shape, w.document, documents)
			}
			if walked := strings.HasSuffix(shape, searchShapeVectors); walked != row.disable {
				t.Errorf("after the delete the search ran the shape %q; want a walk: %t", shape, row.disable)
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

// TestAColdPartitionLeavesTheWarmOnesUnreadUntilTheRefresh holds a pass to reading a warm
// partition again only at the refresh cadence (meaningVectorRefreshEvery), whatever stays cold. The
// passes run as a login that owns VWRA's partition and not VCLX's: pg_prewarm reads a relation only
// for a login that may select from it, and a partition's graph and TOAST table only for their
// owner, so every pass warms VWRA and leaves VCLX cold. Once the first pass has read VWRA, its
// partition and graph are evicted from shared buffers; the next pass leaves them there unread. The
// control moves the last refresh back past the cadence, after which the next pass reads VWRA again
// and its graph's pages are back.
func TestAColdPartitionLeavesTheWarmOnesUnreadUntilTheRefresh(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWRA")
	other := createInteractionIssue(t, w.handler, "VCLX", "Rig the ketch", "The other plan.")
	otherComment := decodeBody[model.Comment](t, asOfWrite(t, w.handler, "POST", "/api/v1/issues/"+other.Key+"/comments",
		map[string]any{"body": "The hull needs fresh tar."}, "alice")).ID
	w.embedPost(t, "comment", otherComment, angledVector(0.95, 7))
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "install pg_prewarm and pg_buffercache", `create extension if not exists pg_prewarm; create extension if not exists pg_buffercache`)
	role := "meaning_prewarm_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	var owner string
	if err := w.database.Pool.QueryRow(ctx, `select current_user`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.database, "make the prewarm's login", `create role `+role+` login password '`+password+`'`)
	testcleanup.Add(t, func() {
		for _, statement := range []string{
			`alter table meaning_vectors_p_vwra owner to ` + owner,
			`revoke all on all tables in schema public from ` + role,
			`revoke usage on schema public from ` + role,
			`drop role ` + role,
		} {
			if _, err := w.database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	seedExec(t, w.database, "let the login read every table and write the residency record",
		`grant usage on schema public to `+role+`; grant select, insert, update on all tables in schema public to `+role)
	seedExec(t, w.database, "give the login VWRA's partition", `alter table meaning_vectors_p_vwra owner to `+role)
	limited := storetest.Reopened(t, w.database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
	residency := NewMeaningVectorResidency()
	pass := func(want ...string) {
		t.Helper()
		residency.Prewarm(ctx, limited, time.Minute)
		if got := residency.Warm(); !slices.Equal(got, want) {
			t.Fatalf("the pass holds %v warm, want %v", got, want)
		}
	}
	graphPages := func() int {
		t.Helper()
		var pages int
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from pg_buffercache
			where reldatabase = (select oid from pg_database where datname = current_database())
			  and relfilenode = pg_relation_filenode('meaning_vectors_p_vwra_hnsw')`).Scan(&pages); err != nil {
			t.Fatal(err)
		}
		return pages
	}
	evict := func() {
		t.Helper()
		seedExec(t, w.database, "evict VWRA's partition and graph",
			`select pg_buffercache_evict_relation('meaning_vectors_p_vwra'), pg_buffercache_evict_relation('meaning_vectors_p_vwra_hnsw')`)
		if pages := graphPages(); pages != 0 {
			t.Fatalf("after the eviction %d pages of VWRA's graph are in shared buffers, so this reads nothing", pages)
		}
	}
	pass("VWRA")
	evict()
	pass("VWRA")
	if pages := graphPages(); pages != 0 {
		t.Errorf("a pass with VCLX still cold read VWRA's warm graph again (%d pages), before the refresh cadence", pages)
	}
	residency.refreshed = time.Now().Add(-meaningVectorRefreshEvery - time.Minute)
	pass("VWRA")
	if pages := graphPages(); pages == 0 {
		t.Errorf("control: the pass after the refresh cadence read none of VWRA's graph")
	}
}

// TestTheRowsPrewarmReadsEveryWindowInBatches holds the rows prewarm (prewarmMeaningVectorRows) to
// reading the rows of every document and comment window of a partition across batches of its own
// transactions: a partition of more comment windows than one batch holds (meaningVectorRowsBatch)
// is read whole, its window count equal to the partition's. The control is a partition of fewer
// windows than one batch, read in one.
func TestTheRowsPrewarmReadsEveryWindowInBatches(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VBAT")
	ctx := context.Background()
	if err := w.database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	partition := func() int64 {
		t.Helper()
		var windows int64
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'VBAT' and kind in ($1, $2)`,
			refs.DocumentWindowKind, refs.ItemComment.WindowKind()).Scan(&windows); err != nil {
			t.Fatal(err)
		}
		return windows
	}
	if read, err := prewarmMeaningVectorRows(ctx, w.database, "VBAT"); err != nil || read != partition() || read >= meaningVectorRowsBatch {
		t.Fatalf("control: the rows prewarm read %d windows (error %v) of a partition of %d, want all in one batch", read, err, partition())
	}
	seedExec(t, w.database, "add more comment windows than one batch holds",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		 select 'comment_block', 'comment/' || $1 || '#x' || g, 'window', 'h' || g, 'h' || g,
		        (select array_agg(case when d = 1 then 0.5 when d = 2 + g % 1000 then 0.5 else 0 end order by d) from generate_series(1, 1536) d)::vector,
		        $2, now()
		   from generate_series(1, $3::int) g`, w.comment, w.embedder.Identity(), meaningVectorRowsBatch+500)
	windows := partition()
	if windows <= meaningVectorRowsBatch {
		t.Fatalf("the partition holds %d windows, not more than one batch of %d", windows, meaningVectorRowsBatch)
	}
	if read, err := prewarmMeaningVectorRows(ctx, w.database, "VBAT"); err != nil || read != windows {
		t.Errorf("the rows prewarm read %d windows (error %v) of a partition of %d", read, err, windows)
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
	for _, tool := range contracts.DispatchTools {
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

// TestAPassWaitsOnAHeldHorizonOnceAndStillReachesTheColdPartitionAfterIt holds a pass to waiting
// for the database's horizon at most once (store.MeaningVectorCleanWait): four small dirty
// partitions sort before VWOC, which is cold and clean, and another login's transaction took its xid
// before the pass read them, so each of the four is held. The first takes the wait and the other
// three read the cutoff once, so the pass, bounded at 40 s, ends well inside two waits and reads
// VWOC. Waiting once for each dirty partition, 60 s, the pass would end at its bound before VWOC.
// The control: once that transaction ends, the next pass cleans all four.
func TestAPassWaitsOnAHeldHorizonOnceAndStillReachesTheColdPartitionAfterIt(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWOC")
	dirty := []string{"VDA", "VDB", "VDC", "VDD"}
	for _, project := range dirty {
		createInteractionIssue(t, w.handler, project, "Coil the line", "A small plan.")
	}
	processAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	ctx := context.Background()
	seedExec(t, w.database, "mark the four small partitions dirty, and nothing else",
		`delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty;
		 insert into meaning_vectors_dirty (project_key) select unnest(array['VDA', 'VDB', 'VDC', 'VDD'])`)
	read, err := store.ReadMeaningVectorIndexes(ctx, w.database.Pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, index := range read {
		if index.RepairsPending {
			t.Fatalf("%s waits on a repair, so this reads nothing of the clean", index.Project)
		}
		order = append(order, index.Project)
	}
	if want := append(slices.Clone(dirty), "VWOC"); !slices.Equal(order, want) {
		t.Fatalf("the pass reads the partitions in the order %v; want the four dirty ones before VWOC, %v", order, want)
	}
	inFlight := otherLoginSnapshot(t, w.database)
	defer inFlight.Rollback(ctx)
	var xid string
	if err := inFlight.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&xid); err != nil {
		t.Fatalf("take the other login's xid: %v", err)
	}
	started := time.Now()
	w.residency.Prewarm(ctx, w.database, 40*time.Second)
	took := time.Since(started)
	if got := w.residency.Warm(); !slices.Equal(got, []string{"VWOC"}) {
		t.Errorf("with the horizon held by xid %s the pass took %s and holds %v warm; want VWOC alone, read after the four held partitions", xid, took, got)
	}
	if took >= 2*store.MeaningVectorCleanWait {
		t.Errorf("the pass took %s, two waits of %s or more: it waited for each held partition", took, store.MeaningVectorCleanWait)
	}
	if err := inFlight.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w.residency.Prewarm(ctx, w.database, time.Minute)
	if got, want := w.residency.Warm(), append(slices.Clone(dirty), "VWOC"); !slices.Equal(got, want) {
		t.Fatalf("control: once the other login's transaction ended the next pass holds %v warm, want %v", got, want)
	}
}
