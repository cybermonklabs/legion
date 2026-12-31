//go:build testhooks

package search_test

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type vectorArmWorld struct {
	*searchAtCutWorld
	project  string
	comment  string
	document string
}

func newVectorArmWorld(t *testing.T, project string) *vectorArmWorld {
	t.Helper()
	return newVectorArmWorldWith(t, project, testserver.TestServerOptions{ForceMeaningVectorWalk: true})
}

func newVectorArmWorldWith(t *testing.T, project string, options testserver.TestServerOptions) *vectorArmWorld {
	t.Helper()
	options.MeaningVectorArms = true
	return buildVectorArmWorld(t, project, options)
}

func buildVectorArmWorld(t *testing.T, project string, options testserver.TestServerOptions) *vectorArmWorld {
	t.Helper()
	const title, spec = "Rig the schooner", "The rigging plan."
	w := &vectorArmWorld{searchAtCutWorld: newSearchAtCutWorldWith(t, options, project, title, spec), project: project}
	w.embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.8, 2)
	w.comment = w.searchAtCutWorld.Comment(t, "The keel needs fresh varnish.")
	w.embedPost(t, "comment", w.comment, apitest.AngledVector(0.95, 3))
	w.document = apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the tides.\n").ID
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", w.document, apitest.AngledVector(0.95, 4))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	return w
}

func graphs(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("make the meaning vector partitions: %v", err)
	}
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the meaning vector graphs: %v", err)
	}
}

func (w *vectorArmWorld) meaningItemOf(t *testing.T, parameters core.SearchParameters, arm *core.MeaningVectorArmKindForTest, kind core.MeaningItemKindForTest, project string) (explaintest.Statement, []string) {
	t.Helper()
	q := core.ServerNewMeaningQueueForTest(w.served.Server, parameters, []*core.MeaningVectorArmKindForTest{arm}, nil,
		core.SearchParametersBoundClockForTest(parameters).Now().Add(core.SearchStatementBoundForAPI), w.embedder.Identity(), nil)
	core.MeaningQueueSetVectorForTest(q, t.Context(), apitest.QueryVector())
	item := core.NewMeaningItemForTest(core.MeaningItemFieldsForTest{Kind: kind, Arm: arm, Project: project})
	statement := core.MeaningQueueStatementForTest(q, item)
	settings := core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, core.SearchStatementBoundForAPI)
	if kind == core.MeaningWalkItemForTest {
		settings = append(settings, "set local hnsw.ef_search = "+core.MeaningQueueWalkSearchForTest(q, arm), "set local enable_sort = off")
	}
	return explaintest.Statement{SQL: core.MeaningItemStatementSqlForTest(&statement), Args: core.MeaningQueueItemArgumentsForTest(q, statement, item)}, settings
}

func runMeaningItem(t *testing.T, database *store.Store, item explaintest.Statement, settings []string) (bool, []core.MeaningRowForTest) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, core.PresentSearchTxForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, strings.Join(settings, "; ")); err != nil {
		t.Fatalf("set the item's settings: %v", err)
	}
	var flag bool
	var answer string
	if err := tx.QueryRow(ctx, item.SQL, item.Args...).Scan(&flag, &answer); err != nil {
		t.Fatalf("run the meaning item: %v", err)
	}
	var rows []core.MeaningRowForTest
	if err := json.Unmarshal([]byte(answer), &rows); err != nil {
		t.Fatalf("read the meaning item's rows %s: %v", answer, err)
	}
	return flag, rows
}

func residentProjects(t *testing.T, database *store.Store) []string {
	t.Helper()
	indexes, err := store.ReadMeaningVectorIndexes(context.Background(), database.Pool, nil)
	if err != nil {
		t.Fatalf("read the meaning vector graphs: %v", err)
	}
	var projects []string
	for _, index := range indexes {
		if index.Resident {
			projects = append(projects, index.Project)
		}
	}
	slices.Sort(projects)
	return slices.Compact(projects)
}

func (w *vectorArmWorld) prewarm(t *testing.T, want ...string) {
	t.Helper()
	core.NewMeaningVectorResidency().Prewarm(context.Background(), w.database, time.Minute)
	if got := residentProjects(t, w.database); !slices.Equal(got, want) {
		t.Fatalf("the prewarm records %v resident, want %v", got, want)
	}
}

func (w *vectorArmWorld) meaningHits(t *testing.T, target string) (comments, documents []string, shape string) {
	t.Helper()
	comments, documents, shape, _ = w.meaningMarked(t, target)
	return comments, documents, shape
}

func (w *vectorArmWorld) meaningMarked(t *testing.T, target string) (comments, documents []string, shape, degraded string) {
	t.Helper()
	return w.markedAnswer(t, target, searchUnindexedKinds(t, w.handler, target))
}

func (w *vectorArmWorld) markedAnswer(t *testing.T, target string, answer unindexedKindsAnswer) (comments, documents []string, shape, degraded string) {
	t.Helper()
	if answer.degraded != "" && answer.degraded != contracts.SearchDegradedMeaningPartial {
		t.Fatalf("%s answered degraded %q: its meaning statement did not answer", target, answer.degraded)
	}
	return answer.hits["comment"], answer.hits["document"], w.recordedShape(t, answer), answer.degraded
}

func (w *vectorArmWorld) recordedShape(t *testing.T, answer unindexedKindsAnswer) string {
	t.Helper()
	return searchShapeOf(t, w.served, w.database, answer.record)
}

func searchShapeOf(t *testing.T, served *api.ServerForTest, database *store.Store, searchID string) string {
	t.Helper()
	api.ServerDetachedForTest(served).Wait()
	return oneSearchRecord(t, database, "id = $1::uuid", searchID).Shape
}

// TestAVectorArmFindsACommentAndADocumentByMeaningAlone holds the document and comment arms over
// meaning_vectors to finding, by meaning alone, a comment and a document that share no word with
// the query, in every shape of the present's meaning statement, and to naming the shape followed
// by +vectors. The control is the same searches on the same corpus with the graphs built but not
// recorded resident, on a server that reads no slice exactly (forceMeaningVectorWalk): each
// document and comment slice is cold and left out, so they find neither (searchOwnWindowLegs reads
// the windows of keyword candidates alone) and are marked meaning_partial, and still name +vectors,
// since the queue ran. A search narrowed by an author or a date finds both without a graph: its
// count pass reads the few windows that pass the filter exactly. Each search's total counts what
// it finds by meaning alone, whether the count reads its index or the hits.
func TestAVectorArmFindsACommentAndADocumentByMeaningAlone(t *testing.T) {
	t.Parallel()
	const project = "VARM"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	end := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	v1 := func(query url.Values) string { return "/api/v1/search/results?" + query.Encode() }
	v2 := func(query url.Values) string { return "/api/v2/search-results?" + query.Encode() }
	several := []string{project, "OTHER"}
	rows := []struct {
		name, target, shape string
		filtered            bool
	}{
		{"every project", v1(url.Values{"q": {searchAtCutQuery}}), core.SearchShapeMeaningEveryForTest, false},
		{"one project, the fill done", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}}), core.SearchShapeMeaningScopedForTest, false},
		{"one project, narrowed by an author", v1(url.Values{"q": {searchAtCutQuery}, "project": {project}, "author": {"alice"}}), core.SearchShapeMeaningJoinedForTest, true},
		{"several projects", v2(url.Values{"q": {searchAtCutQuery}, "project": several}), core.SearchShapeMeaningScopedForTest, false},
		{"one project to a date window's end", v2(url.Values{"q": {searchAtCutQuery}, "project": {project}, "to": {end}}), core.SearchShapeMeaningJoinedForTest, true},
		{"comments and documents alone", v1(url.Values{"q": {searchAtCutQuery}, "kind": {"comment", "document"}}), core.SearchShapeMeaningEveryForTest, false},
	}
	for _, row := range rows {
		wantShape, wantMark := row.shape+core.SearchShapeVectorsForTest, contracts.SearchDegradedMeaningPartial
		var wantComments, wantDocuments []string
		if row.filtered {
			wantComments, wantDocuments, wantMark = []string{w.comment}, []string{w.document}, ""
		}
		comments, documents, shape, degraded := w.meaningMarked(t, row.target)
		if !slices.Equal(comments, wantComments) || !slices.Equal(documents, wantDocuments) || shape != wantShape || degraded != wantMark {
			t.Fatalf("control: %s with no resident graph answered the comments %v and documents %v with shape %q marked %q, want %v, %v, %q and %q",
				row.target, comments, documents, shape, degraded, wantComments, wantDocuments, wantShape, wantMark)
		}
	}
	w.prewarm(t, project)
	read, err := core.ServerSearchReadForTest(w.served.Server, t.Context(), w.database.Pool)
	if err != nil {
		t.Fatalf("read how the server searches: %v", err)
	}
	for _, form := range countForms(t) {
		counted := read
		counted.Missing |= form.missing
		w.served.SearchReadSettled.Store(&counted)
		wantMark := ""
		if form.missing != 0 {
			wantMark = contracts.SearchDegradedIndexesBuilding
		}
		for _, row := range rows {
			t.Run(form.name+", "+row.name, func(t *testing.T) {
				answer := searchUnindexedKinds(t, w.handler, row.target)
				if answer.degraded != wantMark {
					t.Errorf("%s is marked %q, want %q", row.target, answer.degraded, wantMark)
				}
				comments, documents, shape := answer.hits["comment"], answer.hits["document"], w.recordedShape(t, answer)
				if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
					t.Errorf("%s answered the comments %v and documents %v, want %s and %s by meaning", row.target, comments, documents, w.comment, w.document)
				}
				if want := row.shape + core.SearchShapeVectorsForTest; shape != want {
					t.Errorf("%s ran the shape %q, want %q", row.target, shape, want)
				}
				hits := 0
				for _, ids := range answer.hits {
					hits += len(ids)
				}
				if answer.total != hits || answer.reachable != hits {
					t.Errorf("%s answered total %d and reachable %d with the %d hits %v, want both to count each", row.target, answer.total, answer.reachable, hits, answer.hits)
				}
			})
		}
	}
}

// TestAVectorArmLeavesOutAStaleAMovedAndAnUnreadableWindow holds each test the arms apply inside
// their walk, the defence behind the writes that keep a walked partition's copies readable: a
// window whose source text changed since it was embedded (embedded_hash is not content_hash), whose
// owner moved to another project after its vector was copied, and of a project the reader may not
// read (the arms' access test, held here at the walk item, since the reach reads no project the
// reader may not read). A text change hides no owner, so its copy stays walked until
// its new vector replaces it. No route moves an item between projects; a move made by hand queues
// the owner repair that removes the copies (meaning_vectors_owner_changed), so the moved subtest
// disables the repair's triggers, as a write they missed would leave the copies walked; each of
// the two holds its search to the walk (+vectors). Each has a control: the same read before the
// change, or as a reader who may read the project, finds the window.
//
// The rows of "a right of the reader" hold each of those tests in each arm alone, at the walk item,
// since a later test of the search can cover one: an owner whose copy stays in the walked partition
// after a write that takes it from the reader, with the triggers that would delete the copy
// disabled. Before the writes the same reader's walks find every one, and after them they still
// find the world's own issue, comment and document.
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
		apitest.SeedExec(t, w.database, "change the comment's and the document's text after they were embedded",
			`update embeddings set content_hash = content_hash || '-edited'
			  where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1
			     or kind = 'document_block' and split_part(id, '#', 1) = $2`, w.comment, w.document)
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
			t.Errorf("the arm answered the stale comments %v and documents %v with the shape %q, want none through a walk", comments, documents, shape)
		}
	})
	t.Run("moved", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VMOV")
		apitest.CreateInteractionIssue(t, w.handler, "VDST", "Another subject", "Its text.")
		graphs(t, w.database)
		w.prewarm(t, "VDST", "VMOV")
		target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {"VMOV"}}.Encode()
		if comments, documents, _ := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) {
			t.Fatalf("control: before the moves the arm answered the comments %v and documents %v", comments, documents)
		}
		apitest.SeedExec(t, w.database, "disable the moves' repairs",
			`alter table issues disable trigger meaning_vectors_issue_changed; alter table artifacts disable trigger meaning_vectors_artifact_changed`)
		apitest.SeedExec(t, w.database, "turn off the key-prefix guard, which refuses the move of an issue's project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
		apitest.SeedExec(t, w.database, "move the comment's issue to VDST", `update issues set project_key = 'VDST', number = 1000 where key = $1`, w.issue)
		apitest.SeedExec(t, w.database, "move the notes to VDST", `update artifacts set project_key = 'VDST' where id = $1::uuid`, w.document)
		var stale int
		if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
			where project_key = 'VMOV' and (kind = 'comment_block' and owner_id = $1 or kind = 'document_block' and owner_id = $2)`,
			w.comment, w.document).Scan(&stale); err != nil || stale < 2 {
			t.Fatalf("the moved comment's or notes' vectors left the old partition before any repair (rows %d, error %v), so this reads nothing", stale, err)
		}
		if comments, documents, shape := w.meaningHits(t, target); len(comments) != 0 || len(documents) != 0 || !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
			t.Errorf("a search of VMOV answered the comments %v and documents %v, whose owners moved to VDST, with the shape %q; want none through a walk",
				comments, documents, shape)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		w := newVectorArmWorld(t, "VACC")
		graphs(t, w.database)
		read := func(viewer model.Viewer) []string {
			parameters := core.SearchParameters{Text: searchAtCutQuery, Project: "VACC", Limit: core.SearchDefaultLimit, Viewer: viewer}
			var owners []string
			for _, arm := range core.MeaningVectorFormArmsForTest {
				item, settings := w.meaningItemOf(t, parameters, arm, core.MeaningWalkItemForTest, "VACC")
				_, rows := runMeaningItem(t, w.database, item, settings)
				for _, row := range rows {
					owners = append(owners, row.Owner)
				}
			}
			return owners
		}
		want := []string{w.comment, w.document}
		if owners := read(apitest.EveryProjectViewer); !apitest.ContainsAll(owners, want) {
			t.Fatalf("control: a reader of every project walked the owners %v, want %v among them", owners, want)
		}
		if owners := read(model.Viewer{Sees: []string{"OTHER"}}); slices.ContainsFunc(want, func(owner string) bool { return slices.Contains(owners, owner) }) {
			t.Errorf("a reader of OTHER alone walked the owners %v in VACC's graphs", owners)
		}
	})
	t.Run("a right of the reader", func(t *testing.T) {
		t.Parallel()
		const project, other, block = "VRGT", "VRGO", "vprivate"
		w := newVectorArmWorld(t, project)
		apitest.CreateInteractionIssue(t, w.handler, other, "Another subject", "Its text.")
		moved := apitest.DecodeBody[model.Issue](t, apitest.AsOfWrite(t, w.handler, "POST", "/api/v1/issues",
			map[string]any{"project": project, "title": "Splice the hawser", "spec": "The splicing plan."}, "alice")).Key
		movedAsk := apitest.CreateSearchAsk(t, w.handler, moved, "Which hawser do we splice?", "Hemp", "Wire")
		movedMessage := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, w.handler, "POST", "/api/v1/issues/"+moved+"/messages",
			map[string]any{"body": "The hawser is frayed."}, "alice")).ID
		hiddenDocument := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "ballast.md", "# Ballast\n\nThe ballast list.\n")
		hiddenComment := w.searchAtCutWorld.Comment(t, "The bilge is dry.")
		coveringComment := w.searchAtCutWorld.Comment(t, "The mast is cracked.")
		deletedComment := w.searchAtCutWorld.Comment(t, "The deck is wet.")
		deletedMessage := w.Message(t, "The anchor is aweigh.")
		testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
		apitest.ProcessAllPending(t, w.database, w.embedder)
		graphs(t, w.database)

		parameters := core.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: core.SearchDefaultLimit,
			Viewer: model.Viewer{Person: "bob", Sees: []string{project}}, Who: model.Actor{Kind: "user", ID: "bob"}}
		walked := func() map[string][]string {
			t.Helper()
			owners := map[string][]string{}
			for _, arm := range *core.MeaningVectorArmKindsForTest() {
				item, settings := w.meaningItemOf(t, parameters, arm, core.MeaningWalkItemForTest, project)
				_, rows := runMeaningItem(t, w.database, item, settings)
				for _, row := range rows {
					owners[core.MeaningVectorArmKindGraphForTest(arm).Key] = append(owners[core.MeaningVectorArmKindGraphForTest(arm).Key], row.Owner)
				}
			}
			return owners
		}
		rows := []struct{ name, kind, owner string }{
			{"an issue moved to another project", "issue", moved},
			{"an ask moved to another project", "ask", movedAsk},
			{"a message moved to another project", "message", movedMessage},
			{"a deleted message", "message", deletedMessage},
			{"a deleted comment", "comment", deletedComment},
			{"a comment reserved for its author", "comment", hiddenComment},
			{"a comment whose window covers a block reserved for its author", "comment", coveringComment},
			{"a document reserved for its author", "document", hiddenDocument.ID},
		}
		before := walked()
		for _, row := range rows {
			if !slices.Contains(before[row.kind], row.owner) {
				t.Fatalf("control: before the writes the %s walk found the owners %v, want %s, %s, among them", row.kind, before[row.kind], row.owner, row.name)
			}
		}

		storetest.StopMeaningVectorSync(t, w.database)
		apitest.SeedExec(t, w.database, "disable the hides' deletes of the copies", `alter table comments disable trigger meaning_vectors_comment_hidden;
			alter table messages disable trigger meaning_vectors_message_hidden`)
		apitest.SeedExec(t, w.database, "turn off the key-prefix guard, which refuses the move of an issue's project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
		apitest.SeedExec(t, w.database, "move the issue, with its ask and its message", `update issues set project_key = $2, number = 1000 where key = $1`, moved, other)
		apitest.SeedExec(t, w.database, "delete a comment and a message", `with c as (update comments set deleted_at = now() where id = $1::uuid)
			update messages set deleted_at = now() where id = $2::uuid`, deletedComment, deletedMessage)
		apitest.SeedExec(t, w.database, "make a comment's window cover the reserved block", `update embeddings set covers = array[$2::text]
			where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1`, coveringComment, block)
		alice := model.Actor{Kind: "user", ID: "alice"}
		at := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
		tx, err := w.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := graphseedtest.SeedAuthorOnly(t.Context(), tx,
			graphstore.Node{Kind: graphstore.KindArtifact, ID: hiddenDocument.RefKey, Supertag: graphstore.SupertagDocument, State: graphstore.StateLive, MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent},
			graphstore.Node{Kind: graphstore.KindComment, ID: hiddenComment, Supertag: graphstore.KindComment, State: graphstore.StateLive, MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent},
			graphstore.Node{Kind: refs.StoredKindOf(refs.ItemComment.BlockKind()), ID: "comment/" + coveringComment + "#" + block, Supertag: "block", State: graphstore.StateLive, MadeAt: at, MadeBy: alice, SourceEvent: graphstore.NoEvent},
		); err != nil {
			t.Fatalf("reserve the document, the comment and the block for alice: %v", err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}

		after := walked()
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				if slices.Contains(after[row.kind], row.owner) {
					t.Errorf("the %s walk found %s, %s, among %v", row.kind, row.owner, row.name, after[row.kind])
				}
			})
		}
		for kind, owner := range map[string]string{"issue": w.issue, "comment": w.comment, "document": w.document} {
			if !slices.Contains(after[kind], owner) {
				t.Errorf("control: after the writes the %s walk found %v, without the world's own %s", kind, after[kind], owner)
			}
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
	apitest.SeedExec(t, w.database, "move the comment's partition vector away from the query",
		`update meaning_vectors set embedding = $1::vector::halfvec(1536) where kind = 'comment_block' and owner_id = $2`,
		embed.Literal(apitest.AngledVector(0.1, 3)), w.comment)
	if comments, documents, _ := w.meaningHits(t, target); len(comments) != 0 || !slices.Equal(documents, []string{w.document}) {
		t.Errorf("with its partition vector at 0.1 the search answered the comments %v and documents %v, want no comment and %s", comments, documents, w.document)
	}
}

// TestAProjectWithNoWarmGraphKeepsItsMeaningHalfBesideOneWithIt holds a search of every project
// to walking the graphs the database records resident alone: VWRM's comment and document are
// found by meaning, and VCOL's, whose graphs the database no longer records as read, are not: their
// slices are cold and left out, as before the arms. The control prewarms VCOL again, after which the
// same search finds its comment and document as well. It holds the database's record of what was
// read (store.ReadMeaningReach), which every search reads in its own snapshot.
func TestAProjectWithNoWarmGraphKeepsItsMeaningHalfBesideOneWithIt(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VWRM")
	cold := apitest.CreateInteractionIssue(t, w.handler, "VCOL", "Rig the ketch", "The other plan.")
	coldComment := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.handler, "POST", "/api/v1/issues/"+cold.Key+"/comments",
		map[string]any{"body": "The hull needs fresh tar."}, "alice")).ID
	w.embedPost(t, "comment", coldComment, apitest.AngledVector(0.95, 7))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	w.prewarm(t, "VCOL", "VWRM")
	apitest.SeedExec(t, w.database, "forget that VCOL's partition was read",
		`delete from meaning_vectors_residency where partition_oid = 'meaning_vectors_p_vcol'::regclass`)
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}}.Encode()
	comments, documents, shape := w.meaningHits(t, target)
	if !slices.Equal(comments, []string{w.comment}) || !slices.Equal(documents, []string{w.document}) || shape != core.SearchShapeMeaningEveryForTest+core.SearchShapeVectorsForTest {
		t.Errorf("with VWRM warm alone the search answered the comments %v and documents %v with shape %q, want %s and %s with %q",
			comments, documents, shape, w.comment, w.document, core.SearchShapeMeaningEveryForTest+core.SearchShapeVectorsForTest)
	}
	w.prewarm(t, "VCOL", "VWRM")
	if comments, _, _ := w.meaningHits(t, target); !apitest.ContainsAll(comments, []string{w.comment, coldComment}) {
		t.Fatalf("control: with both warm the search answered the comments %v, want %s and %s", comments, w.comment, coldComment)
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
// scoped search tests that label (searchBM25Label);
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
			w.embedder.Vectors[query] = apitest.QueryVector()
			warm := []string{row.from}
			if row.to != row.from {
				apitest.CreateInteractionIssue(t, w.handler, row.to, "Another subject", "Its text.")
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
				apitest.SeedExec(t, w.database, "change the comment's and the notes' text after they were embedded",
					`update embeddings set content_hash = content_hash || '-edited'
					  where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1
					     or kind = 'document_block' and split_part(id, '#', 1) = $2`, w.comment, w.document)
			} else {
				apitest.SeedExec(t, w.database, "turn off the key-prefix guard, which refuses the move of an issue's project under its old key", `alter table issues disable trigger issues_key_has_project_prefix`)
				apitest.SeedExec(t, w.database, "move the comment's issue to "+row.to+", queueing its posts' search rows for relabelling",
					`with moved as (update issues set project_key = $2, number = 1000 where key = $1 returning key)
					 insert into search_items_queue (kind, item_id)
					 select 'comment', c.id::text from comments c join moved on c.issue_key = moved.key
					 union all select 'message', m.id::text from messages m join moved on m.issue_key = moved.key
					 union all select 'ask', k.id::text from asks k join moved on k.issue_key = moved.key`, w.issue, row.to)
				apitest.SeedExec(t, w.database, "move the notes to "+row.to, `update artifacts set project_key = $2 where id = $1::uuid`, w.document, row.to)
				apitest.DrainSearchItems(t, ctx, w.database)
				var copied int
				if err := w.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors
					where project_key = $1 and (kind = 'comment_block' and owner_id = $2 or kind = 'document_block' and owner_id = $3)`,
					row.to, w.comment, w.document).Scan(&copied); err != nil || copied != 0 {
					t.Fatalf("%s holds %d copies of the moved comment and notes before any repair (error %v), so this reads nothing", row.to, copied, err)
				}
			}
			target := "/api/v1/search/results?" + url.Values{"q": {query}, "project": {row.to}}.Encode()
			if comments, documents, shape := w.meaningHits(t, target); !slices.Equal(comments, []string{w.comment}) || !slices.Contains(documents, w.document) ||
				shape != core.SearchShapeMeaningScopedForTest+core.SearchShapeVectorsForTest {
				t.Errorf("the search of %s answered the comments %v and documents %v with shape %q, want %s and %s among the documents through a walk",
					row.to, comments, documents, shape, w.comment, w.document)
			}
			if meaning, own := w.ownWindowMeaningRows(t, query, row.to, items); !slices.Equal(meaning, items) || !slices.Equal(own, items) {
				t.Errorf("the meaning rows of %v are %v, %v of them the legs', want one each, the legs'", items, meaning, own)
			}
		})
	}
}

func (w *vectorArmWorld) ownWindowMeaningRows(t *testing.T, query, project string, items []string) (meaning, own []string) {
	t.Helper()
	parameters := core.SearchParameters{Text: query, Project: project, Limit: core.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	statement := core.SearchMeaningFormsMeaningScopedForTest(core.SearchStatementsBoundForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters)))))
	arguments := testserver.PresentQueueArguments(t, t.Context(), w.served, w.database, parameters, statement, apitest.QueryVector(), w.embedder.Identity())
	read := cutReadArrays(t, w.database, cutReading(t, explaintest.Statement{SQL: statement, Args: arguments},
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
// mark), a search with the arms on no longer answers them. The mark's write deletes the notes'
// copies at its commit (meaning_vectors_document_marked), so the walk finds none ("deleted"); with
// the mark's trigger disabled, as a write it missed would leave the copies, the arm's live-row
// re-check leaves them out just the same ("re-check"). The control is the same search before the
// mark, which answers the notes by meaning alone; TestTheSearchArmsLeaveOutADeletedDocument,
// whose server has the arms off, never reaches this arm.
func TestAVectorArmLeavesOutADeletedDocument(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		disable       bool
	}{{"deleted", "VDEL", false}, {"re-check", "VDER", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVectorArmWorld(t, row.project)
			graphs(t, w.database)
			w.prewarm(t, row.project)
			target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {row.project}}.Encode()
			if _, documents, shape := w.meaningHits(t, target); !slices.Equal(documents, []string{w.document}) || shape != core.SearchShapeMeaningScopedForTest+core.SearchShapeVectorsForTest {
				t.Fatalf("control: before the mark the arm answered the documents %v with shape %q, want %s by meaning", documents, shape, w.document)
			}
			if row.disable {
				apitest.SeedExec(t, w.database, "disable the mark's delete of the copies", `alter table artifact_deletions disable trigger meaning_vectors_document_marked`)
			}
			apitest.MarkDeleted(t, w.database, w.document, 1)
			var copies int
			if err := w.database.Pool.QueryRow(context.Background(), `select count(*) from meaning_vectors
				where project_key = $1 and kind = 'document_block' and owner_id = $2`, row.project, w.document).Scan(&copies); err != nil {
				t.Fatal(err)
			}
			if row.disable == (copies == 0) {
				t.Fatalf("after the mark the partition holds %d copies of the notes, with the mark's trigger disabled: %t", copies, row.disable)
			}
			_, documents, shape := w.meaningHits(t, target)
			if slices.Contains(documents, w.document) {
				t.Errorf("after its delete the search (shape %q) answered the deleted notes %s among %v", shape, w.document, documents)
			}
			if !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
				t.Errorf("after the delete the search ran the shape %q; want a walk", shape)
			}
		})
	}
}

// TestAMeaningSearchOfEveryProjectFindsNoDirectPost holds a meaning search of every project to
// leaving out a direct post: a comments row with neither an issue nor a document, which a later
// release writes and which this build may serve beside that release while it rolls out. The post's
// windows are the nearest the query of any, the reader is open, and the post holds none of the
// query's words, so the meaning arm is the one path the search could find it by. The control is the
// world's comment, farther from the query, which the same search finds by meaning alone.
func TestAMeaningSearchOfEveryProjectFindsNoDirectPost(t *testing.T) {
	t.Parallel()
	const project = "VDPO"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	w.prewarm(t, project)
	apitest.SeedExec(t, w.database, "the drop of comments_one_owner_or_session",
		`alter table comments drop constraint comments_one_owner_or_session`)
	const post = "00000000-0000-4000-8000-000000000931"
	apitest.SeedExec(t, w.database, "a direct post: a comment of no issue and no document",
		`insert into comments (id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')`, post)
	apitest.SeedExec(t, w.database, "embed the direct post nearer the query than every readable window",
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
		 select 'comment_block', 'comment/' || $1 || '#b1~' || g, 'Zebraquill wording here.', 'h', 'h', $2::vector, $3, now(), array['b1']
		   from generate_series(1, 3) g`, post, embed.Literal(apitest.AngledVector(0.99, 5)), w.embedder.Identity())
	reader := model.Viewer{Open: true, Sees: []string{project}}
	answer := twinRead(t, w.database, w, reader, "", nil)
	if !slices.Contains(answer.Items, "comment/"+w.comment) {
		t.Errorf("control: a search of every project answered %v, without the comment %s", answer.Items, w.comment)
	}
	if slices.Contains(answer.Items, "comment/"+post) {
		t.Errorf("a search of every project answered the direct post %s, a comment of no issue and no document, among %v", post, answer.Items)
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
	apitest.SeedExec(t, w.database, "make the notes' windows cover the hidden block alone",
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
		return unindexedKindsAnswerOf(t, target, apitest.ServeSearch(w.handler, apitest.SearchAs(target, login, ""))).hits["document"]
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
	const stale, arms = "vector indexes of their own", "meaning vector arms"
	described := map[string]string{}
	for _, document := range []struct {
		version core.ApiVersion
		paths   []string
	}{
		{core.ApiV1, []string{"/api/v1/search", "/api/v1/search/results", "/api/v1/projects/{key}/related"}},
		{core.ApiV2, []string{"/api/v2/search-results"}},
	} {
		var read struct {
			Paths map[string]map[string]struct {
				Description string `json:"description"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(testserver.CommittedOpenAPIOf(t, document.version), &read); err != nil {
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
	if related := described["GET /api/v1/projects/{key}/related"]; !strings.Contains(related, core.RelatedVectorArmsLead) {
		t.Fatalf("control: the related-item route's description does not say its check finds comments and documents by their words: %q", related)
	}
	delete(described, "GET /api/v1/projects/{key}/related")
	if len(described) != 4 {
		t.Fatalf("read the descriptions of %v, want four", slices.Sorted(maps.Keys(described)))
	}
	for name, description := range described {
		if strings.Contains(description, stale) || !strings.Contains(description, arms) {
			t.Errorf("%s's description says comments and documents wait for %q, or never names the %s that find them by meaning: %q", name, stale, arms, description)
		}
	}
}

func requireLookedUpByKey(tb testing.TB, relation, what string, plan json.RawMessage) {
	tb.Helper()
	lookups := 0
	for _, scan := range explaintest.IndexScans(tb, plan) {
		if scan.Relation != relation {
			continue
		}
		lookups++
		if scan.Index != relation+"_pkey" || !strings.Contains(scan.Cond, "id = ") {
			tb.Errorf("%s reads %s by %s on %s, want by %s_pkey on an id", what, relation, scan, scan.Cond, relation)
		}
	}
	if lookups == 0 {
		tb.Fatalf("%s looks up no row by an index of %s:\n%s", what, relation, explaintest.Outline(tb, plan))
	}
}

// TestAMeaningItemLooksItsSourcesUpByTheirKeyWithoutStatistics reads the plans of the items of
// each arm over an embeddings table that nothing has analyzed. The planner then takes any one model
// for rare, and the index of the models looks as cheap to it as the primary key, though a lookup by
// that index reads every row of the model. The control is the message arm's exact item with its
// model test in the open, which must take that index.
func TestAMeaningItemLooksItsSourcesUpByTheirKeyWithoutStatistics(t *testing.T) {
	t.Parallel()
	const project, hidden, open = "VKEY", "(nullif(e.model = $11, false) is not null)", "e.model = $11"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "keep autovacuum from analyzing embeddings", `alter table embeddings set (autovacuum_enabled = false)`)
	apitest.SeedExec(t, w.database, "drop the graph of embeddings that no arm over meaning_vectors reads", `drop index public.embeddings_cosine_message_block`)
	setEmbeddingsTriggers(t, t.Context(), w.database, "disable", "meaning_vectors_insert")
	apitest.SeedExec(t, w.database, "many rows of the search's model", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'message_block', 'message/other-' || n || '#w1', 'Another message', md5(n::text), md5(n::text), $1, $2::vector, now()
		from generate_series(1, 3000) n`, w.embedder.Identity(), embed.Literal(apitest.AngledVector(0.9, 5)))
	var columns int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from pg_stats where schemaname = 'public' and tablename = 'embeddings'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("control: embeddings has statistics of %d columns (error %v), want none", columns, err)
	}
	parameters := core.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: core.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	for _, arm := range *core.MeaningVectorArmKindsForTest() {
		for name, kind := range map[string]core.MeaningItemKindForTest{"walk": core.MeaningWalkItemForTest, "exact": core.MeaningExactItemForTest} {
			item, settings := w.meaningItemOf(t, parameters, arm, kind, project)
			key := core.MeaningVectorArmKindGraphForTest(arm).Key
			requireLookedUpByKey(t, "embeddings", "the "+key+" arm's "+name+" item", explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...))
			if key != "message" || kind != core.MeaningExactItemForTest {
				continue
			}
			control := strings.ReplaceAll(item.SQL, hidden, open)
			if control == item.SQL {
				t.Fatalf("the item holds no %q to put in the open:\n%s", hidden, item.SQL)
			}
			plan := explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, control, settings, item.Args...)
			explaintest.RequireControlFails(t, "the item with its model test in the open", "the control", "a lookup by the key from one by the model", plan,
				func(tb testing.TB) { requireLookedUpByKey(tb, "embeddings", "the control", plan) })
		}
	}
}

// TestAMeaningItemLooksAWaitingTextUpByItsKey reads the plans of the items of each arm, and of an
// arm at a past time, over an embedding_queue of 1,000 waiting texts, before anything has analyzed
// it and after. Each copy an item reads takes one lookup there, so a plan that reads the queue by
// its kind alone, or whole, would read it once for each copy.
func TestAMeaningItemLooksAWaitingTextUpByItsKey(t *testing.T) {
	t.Parallel()
	const project = "VQUE"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "keep autovacuum from analyzing the queue", `alter table embedding_queue set (autovacuum_enabled = false)`)
	apitest.SeedExec(t, w.database, "1,000 waiting texts", `insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select (array['issue', 'document_block', 'comment_block', 'ask_part', 'message_block'])[1 + n % 5], 'waiting/' || n || '#w1', repeat('waiting ', 40), md5(n::text)
		from generate_series(1, 1000) n`)
	parameters := core.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: core.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	settings := core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, core.SearchStatementBoundForAPI)
	kinds := map[string]core.MeaningItemKindForTest{"walk": core.MeaningWalkItemForTest, "exact": core.MeaningExactItemForTest}
	require := func(statistics string) {
		t.Helper()
		for name, kind := range kinds {
			for _, arm := range *core.MeaningVectorArmKindsForTest() {
				item, settings := w.meaningItemOf(t, parameters, arm, kind, project)
				requireLookedUpByKey(t, "embedding_queue", "the "+core.MeaningVectorArmKindGraphForTest(arm).Key+" arm's "+name+" item "+statistics,
					explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...))
			}
		}
		past := map[string]explaintest.Statement{
			"walk":  vectorPartsItem(t, vectorPartsProbeArm("probe"), core.MeaningWalkItemForTest, vectorPartsCut, w.embedder.Identity(), vectorPartsWalk(project, 10)...),
			"exact": vectorPartsItem(t, vectorPartsProbeArm("probe"), core.MeaningExactItemForTest, vectorPartsCut, w.embedder.Identity(), []string{project}),
		}
		for name, item := range past {
			requireLookedUpByKey(t, "embedding_queue", "the "+name+" item at a past time "+statistics,
				explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, item.SQL, settings, item.Args...))
		}
	}
	require("without statistics")
	apitest.SeedExec(t, w.database, "the queue's statistics", `analyze embedding_queue`)
	require("with statistics")
}

// waitingTextWorld is a world of one item of each kind, found by its vector alone. Its texts were
// edited after their vectors were stored, and with the kept triggers dropped each new text went into
// embedding_queue alone.
type waitingTextWorld struct {
	*vectorArmWorld
	items map[string][]string
}

func newWaitingTextWorld(t *testing.T, project string, walked bool) waitingTextWorld {
	t.Helper()
	w := waitingTextWorld{vectorArmWorld: newVectorArmWorldWith(t, project, testserver.TestServerOptions{ForceMeaningVectorWalk: walked})}
	ask := apitest.CreateSearchAsk(t, w.handler, w.issue, "Which sextant do we keep?", "Brass")
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "ask_part", "ask/"+ask, apitest.AngledVector(0.9, 5))
	message := w.Message(t, "The mast needs new rope.")
	w.embedPost(t, "message", message, apitest.AngledVector(0.9, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	apitest.SeedExec(t, w.database, "drop the triggers that write a changed text into embeddings", kepttriggers.DropSQL)
	w.items = map[string][]string{"issue": {w.issue}, "comment": {w.comment}, "document": {w.document}, "ask": {ask}, "message": {message}}
	graphs(t, w.database)
	if walked {
		w.prewarm(t, project)
	}

	patch := func(path string, fields map[string]any) {
		t.Helper()
		apitest.AsOfWrite(t, w.handler, http.MethodPatch, path, fields, "alice")
	}
	patch("/api/v1/issues/"+w.issue, map[string]any{"title": "Rig the sloop"})
	patch("/api/v1/asks/"+ask, map[string]any{"question": "Which compass do we keep?"})
	w.Edit(t, "/api/v1/comments/"+w.comment, "The hull needs fresh tar.")
	w.Edit(t, "/api/v1/messages/"+message, "The mast needs a new stay.")
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "notes.md", "# Notes\n\nThe almanac lists the stars.\n")
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.WindowOwedItems(t, w.database)
	apitest.ApplySearchUpkeep(t, w.database)
	var vectors, waiting int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*), count(q.id) from embeddings e
		left join embedding_queue q on q.kind = e.kind and q.id = e.id and q.content_hash <> e.embedded_hash
		where e.embedding is not null and e.embedded_hash = e.content_hash`).Scan(&vectors, &waiting); err != nil || vectors != len(w.items) || waiting != vectors {
		t.Fatalf("after the edits %d vectors stand as before and %d of them have a new text waiting (error %v), want %d and all", vectors, waiting, err, len(w.items))
	}
	return w
}

func requireWaitingTextsLeftOut(t *testing.T, project string, walked, past bool, kinds ...string) {
	t.Helper()
	w := newWaitingTextWorld(t, project, walked)
	target := "/api/v1/search/results?" + url.Values{"q": {searchAtCutQuery}, "project": {project}}.Encode()
	if past {
		cut := w.Cut(t)
		w.Fill(t, cut)
		target = testserver.WithAsOf(t, target, cut)
	}
	every := map[string][]string{}
	for _, kind := range kinds {
		every[kind] = w.items[kind]
	}
	require := func(queue string, want map[string][]string) {
		t.Helper()
		answer := searchUnindexedKinds(t, w.handler, target)
		if shape := w.recordedShape(t, answer); !maps.EqualFunc(answer.hits, want, slices.Equal[[]string]) || answer.degraded != "" || !strings.HasSuffix(shape, core.SearchShapeVectorsForTest) {
			t.Errorf("with %s the search finds %v by the old texts' vectors, marked %q, with the shape %q; want %v, unmarked, by the arms",
				queue, answer.hits, answer.degraded, shape, want)
		}
	}
	require("the edits' texts waiting", map[string][]string{})
	apitest.SeedExec(t, w.database, "empty the queue", `delete from embedding_queue`)
	require("an empty queue", every)
	apitest.SeedExec(t, w.database, "each vector's own text waiting", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select kind, id, text_snapshot, embedded_hash, covers, project_key from embeddings where embedding is not null`)
	require("each vector's own text waiting", every)
}

// TestASearchFindsNoTextByAVectorItsEditOutdated edits an item of each kind while its new text
// waits in embedding_queue alone: embeddings still holds the old text's vector with
// embedded_hash = content_hash. A search near that vector must find none of the items, by a walk
// and by an exact read. Its controls are the same search with an empty queue, and with a waiting
// text of the vector's own hash, as a change of model queues it: both find every item.
func TestASearchFindsNoTextByAVectorItsEditOutdated(t *testing.T) {
	t.Parallel()
	for name, walked := range map[string]bool{"walked": true, "read exactly": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWaitingTextsLeftOut(t, "VWAI", walked, false, "issue", "comment", "document", "ask", "message")
		})
	}
}

// TestAPastTimeSearchFindsNoTextByAVectorItsEditOutdated holds what
// TestASearchFindsNoTextByAVectorItsEditOutdated does, for a search at a time after the edits and
// the kinds that such a search finds by meaning.
func TestAPastTimeSearchFindsNoTextByAVectorItsEditOutdated(t *testing.T) {
	t.Parallel()
	for name, walked := range map[string]bool{"walked": true, "read exactly": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireWaitingTextsLeftOut(t, "VWAP", walked, true, "issue", "ask", "message")
		})
	}
}

// TestAnOutdatedWindowShowsNoRemovedPassage edits the middle paragraph out of a comment and of a
// document whose new texts then wait, so the stored window still covers it. A search for a word that
// the removed paragraph held most often finds both by their present words, ranked with the outdated
// vector too, and must point at the paragraph that holds the word now.
func TestAnOutdatedWindowShowsNoRemovedPassage(t *testing.T) {
	t.Parallel()
	const project, before, after = "VPAS", "The keel is oak.\n\nRope, rope, rope and more rope.\n\nThe mast has a rope.\n", "The keel is oak.\n\nThe mast has a rope.\n"
	w := newVectorArmWorld(t, project)
	w.embedder.Vectors["rope"] = apitest.QueryVector()
	comment := w.Comment(t, before)
	w.embedPost(t, "comment", comment, apitest.AngledVector(0.95, 5))
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", before).ID
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.EmbedWindowsAs(t, w.database, w.embedder, "document_block", document, apitest.AngledVector(0.95, 6))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	graphs(t, w.database)
	w.prewarm(t, project)
	apitest.SeedExec(t, w.database, "drop the triggers that write a changed text into embeddings", kepttriggers.DropSQL)
	w.Edit(t, "/api/v1/comments/"+comment, after)
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", after)
	w.Settle(t)
	testserver.WindowOwedOwners(t, (*api.ServerDepsForTest(w.served)))
	apitest.WindowOwedItems(t, w.database)
	apitest.ApplySearchUpkeep(t, w.database)
	const lastBlock = `select block_id from (select block_id, position from comment_blocks where comment_id::text = $1
		union all select block_id, position from document_blocks where artifact_id::text = $1) b where position is not null order by position desc limit 1`
	answer := searchAnswer{SearchResponse: w.searchNow(t, url.Values{"q": {"rope"}, "project": {project}})}
	for kind, id := range map[string]string{"comment": comment, "document": document} {
		var want string
		var stale int
		if err := w.database.Pool.QueryRow(t.Context(), lastBlock, id).Scan(&want); err != nil {
			t.Fatalf("read the %s's paragraph with the word: %v", kind, err)
		}
		if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from embeddings e join embedding_queue q using (kind, id)
			where e.id like '%' || $1 || '%' and cardinality(e.covers) = cardinality(q.covers) + 1`, id).Scan(&stale); err != nil || stale != 1 {
			t.Fatalf("control: %d stored windows of the %s cover its removed paragraph (error %v), want 1", stale, kind, err)
		}
		hit := answer.hit(kind, id)
		if hit == nil || hit.BlockID == nil || *hit.BlockID != want || strings.Contains(hit.Snippet, "more") {
			t.Errorf("the %s's hit is %+v, want it at its block %s, with a snippet of its present text", kind, hit, want)
		}
	}
}
