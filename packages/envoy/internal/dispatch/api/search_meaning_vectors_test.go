package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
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
// built or prewarmed: warm does that. Its server walks every graph the database records as read,
// whatever its size (forceMeaningVectorWalk), so the arms' walk runs on the world's small
// partitions as it runs on production's; newVectorArmWorldWith takes the server's options.
func newVectorArmWorld(t *testing.T, project string) *vectorArmWorld {
	t.Helper()
	return newVectorArmWorldWith(t, project, testServerOptions{forceMeaningVectorWalk: true})
}

// newVectorArmWorldWith is newVectorArmWorld on a server of options, its residency set.
func newVectorArmWorldWith(t *testing.T, project string, options testServerOptions) *vectorArmWorld {
	t.Helper()
	return buildVectorArmWorld(t, project, options, NewMeaningVectorResidency())
}

// buildVectorArmWorld is newVectorArmWorld on a server of options with residency, nil for a server
// the deployment builds with DISPATCH_MEANING_VECTOR_ARMS off (cmd/dispatch's appContextOptions).
func buildVectorArmWorld(t *testing.T, project string, options testServerOptions, residency *MeaningVectorResidency) *vectorArmWorld {
	t.Helper()
	options.meaningVectors = residency
	const title, spec = "Rig the schooner", "The rigging plan."
	w := &vectorArmWorld{searchAtCutWorld: newSearchAtCutWorldWith(t, options, project, title, spec),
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
	if _, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{}); err != nil {
		t.Fatalf("build the meaning vector graphs: %v", err)
	}
}

// meaningItemOf is the statement of the item of kind that the world's server's meaning queue runs
// for arm's slice of project in a search like parameters of the present, with the arguments it
// binds, the query embedded to queryVector by the world's embedder (meaningQueue.statement,
// itemArguments), and the settings its batch runs it under: the meaning scan's and, for a walk, its
// graph's hnsw.ef_search and sorts off (meaningQueue.runItem).
func (w *vectorArmWorld) meaningItemOf(t *testing.T, parameters searchParameters, arm *meaningVectorArmKind, kind meaningItemKind, project string) (explaintest.Statement, []string) {
	t.Helper()
	q := w.served.newMeaningQueue(parameters, []*meaningVectorArmKind{arm}, nil, false,
		parameters.boundClock().Now().Add(searchStatementBound), w.embedder.Identity(), nil)
	q.setVector(t.Context(), queryVector())
	item := &meaningItem{kind: kind, arm: arm, project: project}
	statement := q.statement(item)
	settings := searchScanSettings(searchMeaningScan, searchStatementBound)
	if kind == meaningWalkItem {
		settings = append(settings, "set local hnsw.ef_search = "+q.walkSearch(arm), "set local enable_sort = off")
	}
	return explaintest.Statement{SQL: statement.sql, Args: q.itemArguments(statement, item)}, settings
}

// runMeaningItem runs item under settings in a REPEATABLE READ transaction of its own, and answers
// its flag and the rows it handed up.
func runMeaningItem(t *testing.T, database *store.Store, item explaintest.Statement, settings []string) (bool, []meaningRow) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, presentSearchTx)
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
	var rows []meaningRow
	if err := json.Unmarshal([]byte(answer), &rows); err != nil {
		t.Fatalf("read the meaning item's rows %s: %v", answer, err)
	}
	return flag, rows
}

// residentProjects is the projects of which the database records a graph resident
// (store.ReadMeaningVectorIndexes), sorted: the record a search reads its slices' states from.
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

// prewarm runs one prewarm pass of the world's residency and fails t unless want is the projects
// the database then records a graph of resident.
func (w *vectorArmWorld) prewarm(t *testing.T, want ...string) {
	t.Helper()
	w.residency.Prewarm(context.Background(), w.database, time.Minute)
	if got := residentProjects(t, w.database); !slices.Equal(got, want) {
		t.Fatalf("the prewarm records %v resident, want %v", got, want)
	}
}

// meaningHits is the comments and documents a search of the present of target answers, and the
// shape its record names. An answer marked meaning_partial, an arm that skipped the project, is
// still its meaning statement's answer; any other mark fails t.
func (w *vectorArmWorld) meaningHits(t *testing.T, target string) (comments, documents []string, shape string) {
	t.Helper()
	comments, documents, shape, _ = w.meaningMarked(t, target)
	return comments, documents, shape
}

// meaningMarked is meaningHits with the answer's degraded mark, "" or meaning_partial.
func (w *vectorArmWorld) meaningMarked(t *testing.T, target string) (comments, documents []string, shape, degraded string) {
	t.Helper()
	return w.markedAnswer(t, target, searchUnindexedKinds(t, w.handler, target))
}

// markedAnswer is target's answer as meaningMarked reads it: its comments and documents, the
// shape its record names and its degraded mark, "" or meaning_partial; any other mark fails t. It
// waits for the search's detached work first, so the record is written.
func (w *vectorArmWorld) markedAnswer(t *testing.T, target string, answer unindexedKindsAnswer) (comments, documents []string, shape, degraded string) {
	t.Helper()
	if answer.degraded != "" && answer.degraded != contracts.SearchDegradedMeaningPartial {
		t.Fatalf("%s answered degraded %q: its meaning statement did not answer", target, answer.degraded)
	}
	w.served.detached.Wait()
	return answer.hits["comment"], answer.hits["document"], oneSearchRecord(t, w.database, "id = $1::uuid", answer.record).Shape, answer.degraded
}

// TestAVectorArmFindsACommentAndADocumentByMeaningAlone holds the document and comment arms over
// meaning_vectors to finding, by meaning alone, a comment and a document that share no word with
// the query, in every shape of the present's meaning statement, and to naming the shape followed
// by +vectors. The control is the same searches on the same corpus with the graphs built but not
// recorded resident, on a server that reads no slice exactly (forceMeaningVectorWalk): each
// document and comment slice is cold and left out, so they find neither (searchOwnWindowLegs reads
// the windows of keyword candidates alone) and are marked meaning_partial, and still name +vectors,
// since the queue ran.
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
		want := row.shape + searchShapeVectors
		comments, documents, shape, degraded := w.meaningMarked(t, row.target)
		if len(comments) != 0 || len(documents) != 0 || shape != want || degraded != contracts.SearchDegradedMeaningPartial {
			t.Fatalf("control: %s with no resident graph answered the comments %v and documents %v with shape %q marked %q, want none, %q and meaning_partial",
				row.target, comments, documents, shape, degraded, want)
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
// read (the arms' access test, held here at the walk item, since the reach reads no project the
// reader may not read). A text change hides no owner, so its copy stays walked until
// its new vector replaces it. No route moves an item between projects; a move made by hand queues
// the owner repair that removes the copies (meaning_vectors_owner_changed), so the moved subtest
// disables the repair's triggers, as a write they missed would leave the copies walked; each of
// the two holds its search to the walk (+vectors). Each has a control: the same read before the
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
		seedExec(t, w.database, "disable the moves' repairs",
			`alter table issues disable trigger meaning_vectors_issue_changed; alter table artifacts disable trigger meaning_vectors_artifact_changed`)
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
		read := func(viewer model.Viewer) []string {
			parameters := searchParameters{text: searchAtCutQuery, project: "VACC", limit: searchDefaultLimit, viewer: viewer}
			var owners []string
			for _, arm := range meaningVectorFormArms {
				item, settings := w.meaningItemOf(t, parameters, arm, meaningWalkItem, "VACC")
				_, rows := runMeaningItem(t, w.database, item, settings)
				for _, row := range rows {
					owners = append(owners, row.Owner)
				}
			}
			return owners
		}
		want := []string{w.comment, w.document}
		if owners := read(everyProjectViewer); !containsAll(owners, want) {
			t.Fatalf("control: a reader of every project walked the owners %v, want %v among them", owners, want)
		}
		if owners := read(model.Viewer{Sees: []string{"OTHER"}}); slices.ContainsFunc(want, func(owner string) bool { return slices.Contains(owners, owner) }) {
			t.Errorf("a reader of OTHER alone walked the owners %v in VACC's graphs", owners)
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

// meaningVectorParams places what each arm of meaningVectorArmKinds reaches where
// meaningVectorBindings binds it, both reading the table in its order (the table sets each
// row's params from its place), and meaningVectorArmOf maps each row's search kind back to it. The
// comment arm's walked projects and the read of no project are read back from the arguments where
// meaningVectorParams places them. The control is the document arm's walked place, which must hold
// none of the comment arm's projects, so a check that read every place alike would fail.
//
// Each statement written as the package initializes that binds a vector arm's reach takes as many
// parameters as its arguments' builder gives now, with every arm in meaningVectorArmKinds: the
// cross-project leg's (relatedOtherProjectsArguments) and the related-item check's meaning
// statements' (relatedSearch, given the reach and meaning as relatedMeaningSearch gives them, and
// for the form that binds its meaning queue's rows the gate and an empty jsonb array for each of
// the issue, ask and message arms after the reach). A statement written while the list held only
// some arms takes fewer.
func TestTheVectorArmKindsBindTheirParametersInTheirOrder(t *testing.T) {
	t.Parallel()
	for _, arm := range meaningVectorArmKinds {
		if meaningVectorArmOf[arm.search] != arm {
			t.Errorf("meaningVectorArmOf maps %s's search kind %d to %v", arm.name, arm.search, meaningVectorArmOf[arm.search])
		}
	}
	reach := meaningVectorReach{walked: map[int][]string{searchCommentKind: {"PCOM"}}, noProject: true}
	arguments, p := meaningVectorBindings(reach), meaningVectorParams{first: 1}
	if walked, _ := arguments[p.walked(&meaningVectorCommentArm)-1].([]string); !slices.Equal(walked, []string{"PCOM"}) {
		t.Errorf("the comment arm's walked projects bind at $%d, which holds %v; the arguments are %v", p.walked(&meaningVectorCommentArm), walked, arguments)
	}
	if none, _ := arguments[p.noProject()-1].(bool); !none || len(arguments) != p.noProject() {
		t.Errorf("the read of no project binds at $%d, the last of %d arguments, which hold %v", p.noProject(), len(arguments), arguments)
	}
	if walked, _ := arguments[p.walked(&meaningVectorDocumentArm)-1].([]string); len(walked) != 0 {
		t.Errorf("control: the document arm's walked projects bind at $%d, which holds %v, want none: the reach walks only the comment arm", p.walked(&meaningVectorDocumentArm), walked)
	}
	viewer, identity := model.Viewer{Open: true}, (&fakeEmbedder{}).Identity()
	leg := len(relatedOtherProjectsArguments(meaningVectorReach{}, queryVector(), "LOAD", identity, viewer))
	loaded := map[string]string{"relatedOtherProjectsBeforeFillSQL": relatedOtherProjectsBeforeFillSQL}
	given := map[string]int{"relatedOtherProjectsBeforeFillSQL": leg}
	inline := meaningVectorBindings(meaningVectorReach{})
	bound := append(slices.Clone(inline), true)
	for range searchMeaningVectorArms {
		bound = append(bound, "[]")
	}
	related := func(statement relatedStatement, excluded []string, vectors []any) int {
		q := &argumentsQueryer{}
		if _, err := (&server{}).relatedSearch(t.Context(), q, statement, "LOAD", viewer, relatedTerms{}, relatedMatches{}, excluded, false,
			vectors, embed.Literal(queryVector()), searchMeaningFloor, identity); !errors.Is(err, errStatementSent) {
			t.Fatalf("the related-item check's meaning statement sent nothing: %v", err)
		}
		return len(q.arguments)
	}
	for name, statement := range map[string]relatedStatement{
		"relatedMeaningScopedBeforeFillStatement": relatedMeaningScopedBeforeFillStatement,
		"relatedMeaningJoinedBeforeFillStatement": relatedMeaningJoinedBeforeFillStatement,
		"relatedMeaningBoundStatement":            relatedMeaningBoundStatement,
	} {
		vectors := inline
		if name == "relatedMeaningBoundStatement" {
			vectors = bound
		}
		loaded[name+".plain"], given[name+".plain"] = statement.plain, related(statement, nil, vectors)
		loaded[name+".excluding"], given[name+".excluding"] = statement.excluding, related(statement, []string{"LOAD-1"}, vectors)
	}
	for _, name := range slices.Sorted(maps.Keys(loaded)) {
		if takes := highestParameter(loaded[name]); takes != given[name] {
			t.Errorf("%s, written as the package initialized, takes %d parameters, and its arguments' builder gives %d with the %d arms of meaningVectorArmKinds",
				name, takes, given[name], len(meaningVectorArmKinds))
		}
	}
}

// errStatementSent is what argumentsQueryer answers every statement it is sent.
var errStatementSent = errors.New("the statement was sent and not run")

// argumentsQueryer is a queryer that keeps the arguments of the statement sent to it and runs none.
type argumentsQueryer struct {
	noRows
	arguments []any
}

func (q *argumentsQueryer) Query(_ context.Context, _ string, arguments ...any) (pgx.Rows, error) {
	q.arguments = arguments
	return nil, errStatementSent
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

// TestTheVectorArmsWalkTheirProjectsGraph holds each vector arm's walk item to its kind's graph of
// the partition, as TestEveryWalkedSliceReadsItsKindsGraph holds the other arms' walk items to
// theirs: the plan of the document and comment walk items of VPLN, under their batch's settings,
// names the partition's document and comment graph and no sequential scan of the partition. The
// control is the same check of the statement of before the arms, whose plan names no such graph
// under any walk.
func TestTheVectorArmsWalkTheirProjectsGraph(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VPLN")
	graphs(t, w.database)
	ctx := context.Background()
	parameters := searchParameters{text: "index test", project: "VPLN", limit: searchDefaultLimit, viewer: everyProjectViewer}
	arguments := presentMeaningArguments(t, ctx, w.database, parameters, queryVector(), w.embedder.Identity())
	const partition = "meaning_vectors_p_vpln"
	walkOf := func(root planNode, arm *meaningVectorArmKind) *planNode {
		alias := arm.name + "_walk"
		return root.find(func(node planNode) bool { return node.SubplanName == "CTE "+alias || node.Alias == alias })
	}
	plain, _ := planTreeOf(t, w.database, searchKinds(0).statements().meaningScoped, arguments, "set local enable_seqscan = off", "set local enable_sort = off")
	for _, arm := range meaningVectorFormArms {
		index := store.MeaningGraphName(partition, arm.graph.Key)
		if walk := walkOf(plain, arm); walk != nil && walk.find(func(node planNode) bool { return node.IndexName == index }) != nil {
			t.Fatalf("control: the statement of before the arms walks %s in its %s arm", index, arm.name)
		}
	}
	for _, arm := range meaningVectorFormArms {
		t.Run(arm.name, func(t *testing.T) {
			index := store.MeaningGraphName(partition, arm.graph.Key)
			item, settings := w.meaningItemOf(t, parameters, arm, meaningWalkItem, "VPLN")
			root, planJSON := planTreeOf(t, w.database, item.SQL, item.Args, settings...)
			walk := walkOf(root, arm)
			if walk == nil {
				t.Fatalf("the plan has no %s walk:\n%s", arm.name, planString(t, planJSON))
			}
			if walk.find(func(node planNode) bool { return node.IndexName == index }) == nil {
				t.Errorf("the %s walk never names %s:\n%s", arm.name, index, planString(t, planJSON))
			}
			if walk.find(func(node planNode) bool { return node.NodeType == "Seq Scan" && node.Relation == partition }) != nil {
				t.Errorf("the %s walk reads %s whole:\n%s", arm.name, partition, planString(t, planJSON))
			}
		})
	}
}

// TestNoVectorWalkPlansAnAntiJoin holds each vector arm's walk item, planned under its batch's
// settings, to no anti join: an anti join in the walk, over a table without statistics, is the
// estimate that made the planner give up the document arm's graph walk for a read of every window
// of the partition, sorted, on the production-shaped seeded corpus of 2026-12-09
// (meaningVectorDocumentLive). The control writes the document arm's deleted test as a bare not
// exists, as it stood before, and its walk plans an anti join.
func TestNoVectorWalkPlansAnAntiJoin(t *testing.T) {
	t.Parallel()
	w := newVectorArmWorld(t, "VANT")
	graphs(t, w.database)
	parameters := searchParameters{text: "index test", project: "VANT", limit: searchDefaultLimit, viewer: everyProjectViewer}
	antiJoinIn := func(arm *meaningVectorArmKind, rewrite func(string) string) (bool, string) {
		t.Helper()
		item, settings := w.meaningItemOf(t, parameters, arm, meaningWalkItem, "VANT")
		root, planJSON := planTreeOf(t, w.database, rewrite(item.SQL), item.Args, settings...)
		alias := arm.name + "_walk"
		walk := root.find(func(node planNode) bool { return node.SubplanName == "CTE "+alias || node.Alias == alias })
		if walk == nil {
			t.Fatalf("the plan has no %s walk:\n%s", arm.name, planString(t, planJSON))
		}
		return walk.find(func(node planNode) bool { return node.JoinType == "Anti" }) != nil, planString(t, planJSON)
	}
	deleted := "not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)"
	bare := func(statement string) string {
		if held := strings.Count(statement, meaningVectorTestNeutral(deleted)); held != 1 {
			t.Fatalf("the document walk holds its neutral deleted test %d times, want 1", held)
		}
		return inVectorWalk(t, statement, "document", meaningVectorTestNeutral(deleted), deleted)
	}
	if anti, plan := antiJoinIn(&meaningVectorDocumentArm, bare); !anti {
		t.Fatalf("control: with the deleted test written bare the document walk plans no anti join:\n%s", plan)
	}
	for _, arm := range meaningVectorFormArms {
		if anti, plan := antiJoinIn(arm, func(statement string) string { return statement }); anti {
			t.Errorf("the %s walk plans an anti join:\n%s", arm.name, plan)
		}
	}
}

// inVectorWalk is statement with the first old in the vector walk of arm (meaning_<arm>_walk, a
// walk item's) written as new, so a control changes the walk and not a read beside it. It fails t
// where the walk holds no old.
func inVectorWalk(t *testing.T, statement, arm, old, new string) string {
	t.Helper()
	opener := "meaning_" + arm + "_walk as materialized ("
	start := strings.Index(statement, opener)
	if start < 0 {
		t.Fatalf("the statement opens no %s walk", arm)
	}
	end := strings.Index(statement[start:], "\n),\n")
	if end < 0 {
		t.Fatalf("the %s walk of the statement does not end", arm)
	}
	at := strings.Index(statement[start:start+end], old)
	if at < 0 {
		t.Fatalf("the %s walk holds no %q", arm, old)
	}
	at += start
	return statement[:at] + new + statement[at+len(old):]
}

// inNoProjectRead is statement with old in arm's read of its rows of no project (<name>_none, its
// none item's) written as new. Each arm with such a read writes it in the same text, so a control of
// one arm's read changes it there and not another arm's. It fails t unless the statement holds that
// read once and the read holds old once.
func inNoProjectRead(t *testing.T, statement string, arm *meaningVectorArmKind, old, new string) string {
	t.Helper()
	opener := arm.name + "_none as materialized ("
	if held := strings.Count(statement, opener); held != 1 {
		t.Fatalf("the statement opens %s's read of no project %d times, want 1", arm.name, held)
	}
	start := strings.Index(statement, opener)
	end := strings.Index(statement[start:], "\n),\n")
	if end < 0 {
		t.Fatalf("%s's read of no project does not end", arm.name)
	}
	read := statement[start : start+end]
	if held := strings.Count(read, old); held != 1 {
		t.Fatalf("%s's read of no project holds %q %d times, want 1", arm.name, old, held)
	}
	return statement[:start] + strings.Replace(read, old, new, 1) + statement[start+end:]
}

// inNoProjectItem is a rewrite of the queue's item statements (server.meaningItemRewrite) that
// plants inNoProjectRead's change in arm's none item and leaves every other item as it is.
func inNoProjectItem(t *testing.T, arm *meaningVectorArmKind, old, new string) func(string) string {
	return func(statement string) string {
		if !strings.HasPrefix(statement, "/* meaning "+meaningItemMarker[meaningNoneItem]+" "+arm.graph.Key+" ") {
			return statement
		}
		return inNoProjectRead(t, statement, arm, old, new)
	}
}

// TestAWarmProjectsKeywordCandidateReadsNoneOfItsOwnWindows holds the own-window legs to leaving a
// warm project's documents and comments that the vector arms can find to those arms
// (searchOwnWindowLegs): a search whose words the comment and the document hold reads none of their
// windows through embeddings_window_owner in the page that binds the queue's rows, where the arms
// give their meaning, and the search still finds both. The legs test that the arms can find each
// candidate by its copies in the partition and their source rows by key, not by its windows through
// their owner, so the count holds under that test. The control is the statement of before the arms
// over the same search, whose legs read their windows.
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
	bound := searchKinds(0).statements().bound.meaningScoped
	if read := ownReads(bound, presentQueueArguments(t, ctx, w.served, w.database, parameters, bound, queryVector(), w.embedder.Identity())); read != 0 {
		t.Errorf("the page bound to the queue's rows read %.0f windows of a warm project's keyword candidates through their owner, want none", read)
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

// ownWindowMeaningRows reads the scoped meaning statement that binds every arm's rows for query in
// project, its meaning queue run as runMeaningSearch runs it (presentQueueArguments), and answers
// each of its meaning rows of items ("kind/id") that legs holds (meaning) and each that the
// own-window legs gave (own), sorted.
func (w *vectorArmWorld) ownWindowMeaningRows(t *testing.T, query, project string, items []string) (meaning, own []string) {
	t.Helper()
	parameters := searchParameters{text: query, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
	statement := parameters.kinds.statements().bound.meaningScoped
	arguments := presentQueueArguments(t, t.Context(), w.served, w.database, parameters, statement, queryVector(), w.embedder.Identity())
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
// which runs no residency, never reaches this arm.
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
			if _, documents, shape := w.meaningHits(t, target); !slices.Equal(documents, []string{w.document}) || shape != searchShapeMeaningScoped+searchShapeVectors {
				t.Fatalf("control: before the mark the arm answered the documents %v with shape %q, want %s by meaning", documents, shape, w.document)
			}
			if row.disable {
				seedExec(t, w.database, "disable the mark's delete of the copies", `alter table artifact_deletions disable trigger meaning_vectors_document_marked`)
			}
			markDeleted(t, w.database, w.document, 1)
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
			if !strings.HasSuffix(shape, searchShapeVectors) {
				t.Errorf("after the delete the search ran the shape %q; want a walk", shape)
			}
		})
	}
}

// TestAMeaningSearchOfEveryProjectFindsNoDirectPost holds the comment arm's read of the comments of
// no project (meaningVectorCommentArm's none) to leaving out a direct post: a comments row with
// neither an issue nor a document, which a later release writes for each message it moves into a
// comment (INFRA-9373's release 1), and which this build may serve beside that release while it
// rolls out. The post's windows are the nearest the query of any, and the reader is open, so the
// post passes the owner rule of a row on no file (access.OwnedRowClause: a conversation that names
// no party passes an open viewer while no project is private). The post holds the no-project
// fixture's word and not the query's, so no keyword arm reaches it and the meaning arm is the one
// path the search can find it by.
//
// Two controls. A comment on a conversation's file, a document of no project, is still found by the
// same search, so the read keeps the comments of no project that have an owner. And the same search
// with the read's test that the comment has a document taken out finds the post, so the post passes
// every other test of the read for this reader, and that test is what keeps it out.
func TestAMeaningSearchOfEveryProjectFindsNoDirectPost(t *testing.T) {
	t.Parallel()
	const project = "VDPO"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	w.prewarm(t, project)
	// comments_one_owner, check ((issue_key is null) <> (artifact_id is null))
	// (store/migrations/0009_project_artifacts.up.sql:45), refuses a comment with neither owner, with
	// 23514. The release that writes direct posts drops it; this database drops it the same way, so
	// that it can hold one.
	seedExec(t, w.database, "drop comments_one_owner, as the release that writes direct posts does",
		`alter table comments drop constraint comments_one_owner`)
	const post = "00000000-0000-4000-8000-000000000931"
	seedExec(t, w.database, "a direct post: a comment of no issue and no document",
		`insert into comments (id, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')`, post)
	file := seedConversationFileComment(t, w.database)
	for _, seed := range []struct {
		comment    string
		similarity float64
		windows    int
	}{{post, 0.99, 3}, {file, 0.97, 1}} {
		seedExec(t, w.database, "embed the comment of no project "+seed.comment+", nearer the query than every readable window",
			`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers)
			 select 'comment_block', 'comment/' || $1 || '#b1~' || g, 'Zebraquill wording here.', 'h', 'h', $2::vector, $3, now(), array['b1']
			   from generate_series(1, $4::int) g`, seed.comment, embed.Literal(angledVector(seed.similarity, 5)), w.embedder.Identity(), seed.windows)
	}
	reader := model.Viewer{Open: true, Sees: []string{project}}
	answer := twinRead(t, w.database, w, reader, "", nil)
	if !slices.Contains(answer.items, "comment/"+file) {
		t.Errorf("control: a search of every project answered %v, without the comment %s on a conversation's file, a document of no project", answer.items, file)
	}
	if slices.Contains(answer.items, "comment/"+post) {
		t.Errorf("a search of every project answered the direct post %s, a comment of no issue and no document, among %v", post, answer.items)
	}
	// Control: the read without its test that the comment has a document.
	where := meaningVectorCommentArm.none.where(searchParam(searchMeaningSeenParam))
	unguarded := strings.Replace(where, "c.artifact_id is not null and ", "", 1)
	without := func(statement string) string {
		if !strings.HasPrefix(statement, "/* meaning "+meaningItemMarker[meaningNoneItem]+" comment ") {
			return statement
		}
		if count := strings.Count(statement, where); count != 1 {
			t.Fatalf("control: the no-project item holds the read's tests %d times, want 1", count)
		}
		return strings.Replace(statement, where, unguarded, 1)
	}
	if unread := twinRead(t, w.database, w, reader, "", without); !slices.Contains(unread.items, "comment/"+post) {
		t.Errorf("control: without the read's test that a comment has a document the search answered %v, without the direct post %s, so the post fails another test and the check reads nothing", unread.items, post)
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
