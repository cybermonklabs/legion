package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var referencedByOrigins = text.NewOrigins("https://dispatch.example")

var referencedByEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

type referencedByReader struct {
	name   string
	who    model.Actor
	viewer model.Viewer
}

func (reader referencedByReader) actor() model.Actor {
	who := reader.who
	who.Viewer = &reader.viewer
	return who
}

var (
	referencedByAlice = referencedByReader{"alice, who reads PRIV", privateAuthor,
		model.Viewer{Person: "alice", Open: true, Sees: []string{"ACME", "PRIV"}, AnyPrivate: true}}
	referencedByBob = referencedByReader{"bob, who does not read PRIV", privateReader,
		model.Viewer{Person: "bob", Open: true, Sees: []string{"ACME"}, AnyPrivate: true}}
	referencedByListingSession = referencedByReader{"a proven session whose list names PRIV",
		model.Actor{Kind: "session", ID: "session-referenced-by", Proven: true},
		model.Viewer{Session: "session-referenced-by", Open: true, Sees: []string{"ACME", "PRIV"}, Lists: []string{"PRIV"}, AnyPrivate: true}}
	referencedByUnlistedSession = referencedByReader{"a proven session whose list does not name PRIV",
		model.Actor{Kind: "session", ID: "session-referenced-by-public", Proven: true},
		model.Viewer{Session: "session-referenced-by-public", Open: true, Sees: []string{"ACME"}, AnyPrivate: true}}
	referencedByAllAlice = referencedByReader{"alice, whose viewer reads every row", privateAuthor,
		model.Viewer{Person: "alice", Open: true, All: true, AnyPrivate: true}}
	referencedByAllBob = referencedByReader{"bob, whose viewer reads every row", privateReader,
		model.Viewer{Person: "bob", Open: true, All: true, AnyPrivate: true}}
	referencedByReaders = []referencedByReader{
		referencedByAlice, referencedByBob, referencedByListingSession, referencedByUnlistedSession, referencedByAllAlice, referencedByAllBob,
	}
	referencedBySurfaces     = []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails}
	referencedByFirstReaders = []referencedByReader{referencedByAlice, referencedByUnlistedSession, referencedByAllBob}
	referencedByOtherReaders = []referencedByReader{referencedByBob, referencedByListingSession, referencedByAllAlice}
)

var (
	referencedByDrawnEdgeKinds = append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
	referencedByDrawnNodeKinds = []string{
		"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue",
		"lens", "lens_block", "lens_kind", "message", "message_block", "page", "person", "result", "risk", "role", "session",
	}
)

func referencedByQueryFor(issue string, surface ReferencedBySurface, reader referencedByReader) ReferencedByQuery {
	return ReferencedByQuery{
		Origins: referencedByOrigins, Issue: issue, Surface: surface,
		EdgeKinds: drawnKinds(ReferencedByEdgeKinds, referencedByDrawnEdgeKinds), NodeKinds: drawnKinds(ReferencedByNodeKinds, referencedByDrawnNodeKinds),
		Viewer: reader.viewer,
	}
}

func drawnKinds(parse func([]string) (ReferencedByKinds, bool), listed []string, without ...string) ReferencedByKinds {
	drawn := slices.DeleteFunc(slices.Clone(listed), func(kind string) bool { return slices.Contains(without, kind) })
	kinds, _ := parse(drawn)
	for _, kind := range drawn {
		if !kinds.held[kind] {
			panic("the test draws " + kind + ", which this build does not read")
		}
	}
	return kinds
}

// The pages of the header surface, read one after the other until one says no row follows, join
// to the rows of the surface's list of the whole read, in its order, and each page names the
// sources its rows are of, in page order, with each source's key and the count of distinct citing
// nodes among all of its listed rows. Each reader of referencedByFirstReaders (alice, a proven
// session whose list does not name PRIV, and bob whose viewer reads every row) and a page of 20
// rows and of 3 are read over one seed (newReferencedByFixture): links with one created_at from
// different sources and from one ask's two parts, two sources whose links interleave in time, a
// document whose links stand on both sides of the first page's end, the issue's own comment, ask
// and message, a document attached to the issue that also cites it from a block, and a lens and
// a constraint reserved for alice, which her pages hold and every other reader's pages do not
// (requireNamesAReaderMayNotRead). A read by bob that draws fewer edge kinds lists only the edges
// of those kinds. Each page holds the issue's node as the seed wrote it.
// TestReferencedByHeaderPagesOfTheOtherReadersJoinToTheWholeRead holds
// the header surface alike for referencedByOtherReaders, and
// TestReferencedByDetailsPagesJoinToTheRowsOfTheWholeRead and
// TestReferencedByDetailsPagesOfTheOtherReadersJoinToTheWholeRead the details surface.
func TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx := context.Background()
	requireSurfacePagesJoin(t, fixture, ReferencedByHeader, referencedByFirstReaders)
	t.Run("fewer edge kinds", func(t *testing.T) {
		query := referencedByQueryFor(fixture.issue, ReferencedByHeader, referencedByBob)
		query.EdgeKinds = drawnKinds(ReferencedByEdgeKinds, referencedByDrawnEdgeKinds, "child_of", "attached_to")
		want := fixture.oracle(t, referencedByBob, query)
		for _, edge := range want.edges {
			if edge.Kind == "child_of" || edge.Kind == "attached_to" {
				t.Fatalf("the oracle lists a %s edge the read does not draw", edge.Kind)
			}
		}
		requirePagesJoinTo(t, ctx, fixture.database.Pool, referencedByBob.who, query, 20, want)
	})
	t.Run("the issue's node", func(t *testing.T) {
		page, err := ReferencedByRows(ctx, fixture.database.Pool, referencedByBob.who, referencedByQueryFor(fixture.issue, ReferencedByDetails, referencedByBob), 0, 20)
		if err != nil {
			t.Fatalf("read the first page: %v", err)
		}
		madeAt := referencedByEpoch
		alice := []model.Actor{{Kind: "user", ID: "alice"}}
		want := model.GraphNode{
			Kind: "issue", ID: "ACME-1", IssueKey: new("ACME-1"), Project: "ACME", Ref: "dispatch://ACME-1",
			MadeBy: alice, MadeAt: &madeAt, ChangedBy: alice, ChangedAt: &madeAt,
			State: graphstore.StateLive, Visibility: graphstore.VisibilityProject,
		}
		got := page.Node
		inUTC := func(at *time.Time) *time.Time {
			if at == nil {
				return nil
			}
			utc := at.UTC()
			return &utc
		}
		got.MadeAt, got.ChangedAt = inUTC(got.MadeAt), inUTC(got.ChangedAt)
		if !reflect.DeepEqual(got, want) {
			shown := func(node model.GraphNode) string {
				encoded, _ := json.Marshal(node)
				return string(encoded)
			}
			t.Errorf("the page holds the node\n  %s\nthe seed wrote\n  %s", shown(got), shown(want))
		}
		missing, err := ReferencedByRows(ctx, fixture.database.Pool, referencedByBob.who, referencedByQueryFor("ACME-404", ReferencedByDetails, referencedByBob), 0, 20)
		if err != nil {
			t.Fatalf("read the first page of an issue that does not exist: %v", err)
		}
		if missing.Node.Kind != "" || len(missing.Edges) != 0 || missing.More {
			t.Errorf("an issue that does not exist answers the page %+v; want no node and no row", missing)
		}
	})
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByHeader, referencedByFirstReaders)
}

// The pages of the header surface join to the rows of its list of the whole read, as
// TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead holds them for its readers, for each
// reader of referencedByOtherReaders (bob, a proven session whose list names PRIV, and alice whose
// viewer reads every row), at 20 rows and at 3, over the same seed (newReferencedByFixture), and
// answer no name the reader may not read (requireNamesAReaderMayNotRead).
func TestReferencedByHeaderPagesOfTheOtherReadersJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	requireSurfacePagesJoin(t, fixture, ReferencedByHeader, referencedByOtherReaders)
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByHeader, referencedByOtherReaders)
}

// The pages of the details surface join to the rows of its list of the whole read, as
// TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead holds the header's, for each reader of
// referencedByFirstReaders (alice, a proven session whose list does not name PRIV, and bob whose
// viewer reads every row), at 20 rows and at 3, over the same seed (newReferencedByFixture), and
// answer no name the reader may not read (requireNamesAReaderMayNotRead).
func TestReferencedByDetailsPagesJoinToTheRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	requireSurfacePagesJoin(t, fixture, ReferencedByDetails, referencedByFirstReaders)
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByDetails, referencedByFirstReaders)
}

// The pages of the details surface join to the rows of its list of the whole read, as
// TestReferencedByDetailsPagesJoinToTheRowsOfTheWholeRead holds them for its readers, for each
// reader of referencedByOtherReaders (bob, a proven session whose list names PRIV, and alice whose
// viewer reads every row), at 20 rows and at 3, over the same seed (newReferencedByFixture), and
// answer no name the reader may not read (requireNamesAReaderMayNotRead).
func TestReferencedByDetailsPagesOfTheOtherReadersJoinToTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	requireSurfacePagesJoin(t, fixture, ReferencedByDetails, referencedByOtherReaders)
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByDetails, referencedByOtherReaders)
}

func requireSurfacePagesJoin(t *testing.T, fixture referencedByFixture, surface ReferencedBySurface, readers []referencedByReader) {
	t.Helper()
	for _, reader := range readers {
		for _, size := range []int{20, 3} {
			t.Run(fmt.Sprintf("%s/%s/%d", surface, reader.name, size), func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, surface, reader)
				want := fixture.oracle(t, reader, query)
				requirePagesJoinTo(t, context.Background(), fixture.database.Pool, reader.who, query, size, want)
			})
		}
	}
}

func requireNamesAReaderMayNotRead(t *testing.T, fixture referencedByFixture, surface ReferencedBySurface, readers []referencedByReader) {
	t.Helper()
	ctx := context.Background()
	for _, reader := range readers {
		t.Run("the names a reader may not read/"+string(surface)+"/"+reader.name, func(t *testing.T) {
			author := reader.who == privateAuthor
			query := referencedByQueryFor(fixture.issue, surface, reader)
			joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
			for _, row := range fixture.reservedRows {
				if held := slices.ContainsFunc(joined, func(edge Edge) bool { return edge.Node.Kind == row.kind && edge.Node.ID == row.id }); held != author {
					t.Errorf("the pages hold %s %t; want %t", row.what, held, author)
				}
			}
			count, err := ReferencedByCount(ctx, fixture.database.Pool, reader.who, query)
			if err != nil {
				t.Fatalf("count the list: %v", err)
			}
			if count != len(joined) {
				t.Errorf("the count is %d; the pages hold %d rows", count, len(joined))
			}
		})
	}
}

// Three links of one created_at, each from a source of its own, are paged one at a time in the
// order today's read gives them, by kind, the citing node's kind and its id: the page at offset
// i holds today's row i.
func TestReferencedByPageBreaksTiesInTodaysOrder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	at := seed.at(10)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", new("ACME-1"), at)
	seed.issue("ACME-3", nil, seed.at(1))
	execFixture(t, seed.tx, "block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-3', 'blocked_by', 'ACME-1', $1)`, at)
	seed.issue("ACME-4", nil, seed.at(2))
	comment := seed.comment("ACME-4", nil, seed.at(3))
	seed.itemBlockLink(ItemComment, comment, "b1", 0, "ACME-1", at)
	seed.commit()

	query := referencedByQueryFor("ACME-1", ReferencedByHeader, referencedByBob)
	whole, err := Edges(ctx, database.Pool, referencedByBob.actor(), Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "ACME-1"})
	if err != nil {
		t.Fatalf("read the whole list: %v", err)
	}
	if len(whole) != 3 {
		t.Fatalf("the whole read holds %d edges; the seed wrote 3", len(whole))
	}
	for _, edge := range whole {
		if !edge.CreatedAt.Equal(at) {
			t.Fatalf("the edge %s %s/%s stands at %s; the seed gave all three %s", edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt, at)
		}
	}
	for offset, want := range whole {
		page, err := ReferencedByRows(ctx, database.Pool, referencedByBob.who, query, offset, 1)
		if err != nil {
			t.Fatalf("read the page at %d: %v", offset, err)
		}
		if len(page.Edges) != 1 || !reflect.DeepEqual(page.Edges[0], want) {
			t.Errorf("the page at %d holds %s; today's row %d is %s", offset, edgeNames(page.Edges), offset, edgeNames([]Edge{want}))
		}
		if wantMore := offset < len(whole)-1; page.More != wantMore {
			t.Errorf("the page at %d says more %v, want %v", offset, page.More, wantMore)
		}
	}
}

func referencedByArmNames() []string {
	var names []string
	for _, arm := range graphViewArms {
		if entry, registered := nodeRegistry[arm.fromKind]; registered && entry.countTest == nil && arm.fromKind != BlockNodeKind {
			continue
		}
		if arm.toKind == "" || arm.toKind == "issue" {
			names = append(names, arm.String())
		}
	}
	for _, arm := range backlinkArms["issue"] {
		for _, kind := range arm.storedFrom {
			names = append(names, referencedByStoredArmName(arm.kind, kind))
		}
	}
	return names
}

func referencedByStoredArmName(kind, fromKind string) string {
	return "the store's " + kind + " out of a " + fromKind
}

// Every arm of graph_edges that can point at an issue feeds the list: each arm of the view whose
// to_kind is a column or an issue (graphViewArms, which
// TestTheGraphViewGainsNoArmTheBacklinkCountDoesNotKnow holds to the view's own text), and each
// arm of the store alone backlinkArms declares for an issue, by each kind it reads. An arm out of a
// kind the count neither tests nor counts by its documents is left out: no write links that kind to an issue. The seed
// writes one edge of each (newReferencedByArmsFixture), and each is a row of the joined pages; an
// arm either list gains with no edge seeded there fails the case, naming the arm.
func TestEveryArmThatPointsAtAnIssueFeedsTheReferencedByCandidates(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	ctx := context.Background()
	arms := referencedByArmNames()
	joined, _ := joinPages(t, ctx, fixture.database.Pool, referencedByBob.who, referencedByQueryFor(fixture.issue, ReferencedByHeader, referencedByBob), 3)
	listed := map[referencedByArmRow]bool{}
	for _, edge := range joined {
		listed[referencedByArmRow{edge.Kind, edge.Node.Kind, edge.Node.ID}] = true
	}
	for _, arm := range arms {
		want, ok := fixture.arms[arm]
		if !ok {
			t.Errorf("graph_edges' arm %s points at an issue, and the case seeds no edge of it: seed one in newReferencedByArmsFixture and name it there", arm)
			continue
		}
		if !listed[want] {
			t.Errorf("the edge of arm %s, %s from %s %s, is no row of the joined pages: %s", arm, want.kind, want.nodeKind, want.nodeID, edgeNames(joined))
		}
	}
	if len(joined) != len(arms) {
		t.Errorf("the joined pages hold %d rows for the %d arms: %s", len(joined), len(arms), edgeNames(joined))
	}
}

// Of the tuples of each relation the store holds (TupleKinds) into an issue, out of each kind of source the count counts,
// the list and its count hold the ones graph_edges answers. The candidates and the count state the view's
// classes of tuples by hand (edgeTuple, edgeTupleStands). A block is in a document and an ask is followed by a session,
// so neither relation ends at an issue, and the one relation the store states out of a document ends at an interaction.
// A link whose newest tuple withdraws it is in neither.
func TestEachTupleIntoAnIssueThatTheViewAnswersIsListedAndCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(1))
	document, refKey := seed.document("", "cites-md", seed.at(2))
	blockOf := map[string]string{BlockNodeKind: "b1", "ask": "b2"}
	for _, block := range blockOf {
		seed.oldBlockLink(document, refKey, block, "A block.", "ACME-2", seed.at(2))
	}
	comment, ask := seed.comment("ACME-2", nil, seed.at(3)), seed.ask("ACME-2", seed.at(4))
	sources := [][2]string{
		{"comment", comment}, {"ask", ask}, {"message", seed.message("ACME-2", seed.at(5))},
		{BlockNodeKind, refKey + "#b1"}, {graphstore.KindLens, referencedByLens}, {graphstore.KindConstraint, referencedByConstraint},
	}
	for at, source := range sources {
		if source[0] != "comment" && source[0] != "ask" {
			seed.storeNode(source[0], source[1], "ACME", seed.at(6+at))
		}
	}
	for _, table := range []string{"comments", "asks"} {
		execFixture(t, seed.tx, "name the nodes of "+table, `update `+table+` set node_kind = rtrim('`+table+`', 's'), node_address = id::text`)
	}
	kinds := slices.DeleteFunc(TupleKinds(), func(kind string) bool {
		return kind == graphstore.TupleInDocument || kind == graphstore.TupleFollowedBy
	})
	for kindAt, kind := range kinds {
		for sourceAt, source := range sources {
			at := seed.at(20 + len(sources)*kindAt + sourceAt)
			seed.storeTuple(source[0], source[1], kind, "issue", "ACME-1", at)
			if source[1] == refKey+"#b1" || source[0] == "ask" && kind == graphstore.TupleShaped {
				execFixture(t, seed.tx, "state the link "+kind+" of "+source[1], `
					insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, created_at)
					values ($1::uuid, $2, $3, $4, $5, 'issue', 'ACME-1', $6, 1, $7)`,
					document, blockOf[source[0]], refKey+"#"+blockOf[source[0]], source[0], source[1], kind, at)
			}
		}
	}
	const withdrawn = "66666666-6666-4666-8666-666666666669"
	seed.storeNode(graphstore.KindConstraint, withdrawn, "ACME", seed.at(1))
	seed.storeTuple(graphstore.KindConstraint, withdrawn, graphstore.TuplePartOf, "issue", "ACME-1", seed.at(1))
	execFixture(t, seed.tx, "withdraw a link", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select from_kind, from_id, kind, to_kind, to_id, at, who, source_event, false from graph_tuples where from_id = $1`, withdrawn)
	seed.commit()
	query := referencedByQueryFor("ACME-1", ReferencedByDetails, referencedByAllBob)
	want := referencedByR3(t, database.Pool, referencedByAllBob, query, 0).list
	if len(want.edges) < len(kinds) {
		t.Fatalf("the view answers %d of the links the seed wrote, fewer than one for each of %d relations: %s", len(want.edges), len(kinds), edgeNames(want.edges))
	}
	requirePagesJoinTo(t, ctx, database.Pool, referencedByAllBob.who, query, 20, want)
	requireCountIsTheRowsItsPagesHold(t, database, referencedByAllBob.who, query, want)
}

// The source key of each shape of link production's read of an issue answered
// (testdata/referenced-by-source-shapes.json), read from the resolved node by sourceKey's rule
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts), matches the fixture's
// recorded web key (`key`) and the oracle's key, and the key the candidate read gives a link from
// its ids names the same grouping: two shapes share a resolved key exactly where they share a
// candidate key. The document attached to the issue and its block are one source by both. The
// shape of a message's block is the web's alone to key: this build names such a block at the
// message's comment.
func TestReferencedBySourceKeysAreTheDrawnGroups(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/referenced-by-source-shapes.json")
	if err != nil {
		t.Fatal(err)
	}
	type fixtureEdge struct {
		Kind string          `json:"kind"`
		Node model.GraphNode `json:"node"`
	}
	var fixture struct {
		Shapes []struct {
			Shape string      `json:"shape"`
			To    string      `json:"to"`
			Key   string      `json:"key"`
			Edge  fixtureEdge `json:"edge"`
		} `json:"shapes"`
		SameSource struct {
			AttachedTo fixtureEdge `json:"attached_to"`
			Block      fixtureEdge `json:"block"`
		} `json:"same_source"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture: %v", err)
	}
	if len(fixture.Shapes) == 0 {
		t.Fatal("the fixture holds no shape")
	}
	type keyed struct{ name, resolved, candidate string }
	keyOf := func(name string, edge fixtureEdge) keyed {
		node := edge.Node
		fromKind, fromID, refKey := node.Kind, node.ID, ""
		switch {
		case node.Kind == "block" && node.Parent != nil && node.Parent.Kind == "artifact":
			fromKind = BlockNodeKind
		case node.Kind == "block" && node.Parent != nil:
			fromKind = ItemKind(node.Parent.Kind).BlockKind()
		case node.Kind == "artifact":
			ref, ok := text.ParseRef(node.Ref, referencedByOrigins)
			target, found := TargetOf(ref)
			if !ok || !found || target.Kind != "artifact" {
				t.Fatalf("%s: the document's reference %q names no document", name, node.Ref)
			}
			refKey = target.ID
		}
		resolved := referencedBySourceKey(node)
		if want := oracleSourceKey(node); resolved != want {
			t.Errorf("%s: the resolved node's source key is %q; groupBySource keys it %q", name, resolved, want)
		}
		return keyed{name: name, resolved: resolved, candidate: referencedByCandidateKey(fromKind, fromID, refKey)}
	}
	var all []keyed
	for _, shape := range fixture.Shapes {
		if shape.Key == "" {
			t.Fatalf("%s: fixture entry has no key", shape.Shape)
		}
		if parent := shape.Edge.Node.Parent; parent != nil && parent.Kind == string(ItemMessage) {
			continue
		}
		got := keyOf(shape.Shape, shape.Edge)
		if got.resolved != shape.Key {
			t.Errorf("%s: referencedBySourceKey = %q, want fixture key %q", shape.Shape, got.resolved, shape.Key)
		}
		all = append(all, got)
	}
	attached, block := keyOf("the attached document", fixture.SameSource.AttachedTo), keyOf("its block", fixture.SameSource.Block)
	all = append(all, attached, block)
	for _, left := range all {
		for _, right := range all {
			if (left.resolved == right.resolved) != (left.candidate == right.candidate) {
				t.Errorf("%s and %s: resolved keys %q and %q, candidate keys %q and %q; the two keys group them differently",
					left.name, right.name, left.resolved, right.resolved, left.candidate, right.candidate)
			}
		}
	}
	if attached.resolved != block.resolved || attached.candidate != block.candidate {
		t.Errorf("the attached document and its block are two sources: resolved %q and %q, candidate %q and %q",
			attached.resolved, block.resolved, attached.candidate, block.candidate)
	}
}

// The documents whose excerpts a page read gives footnotes to are the ones today's whole read
// gives them to (core's ReadGraphFootnotes, FootnoteDocumentsMax): the first max documents, in
// the order of the whole read's edges of every kind, among the edges whose excerpt is cut from a
// document's block and calls a footnote (`[^`), a document's own mention carrying the excerpt the
// route stores on it (StoredExcerptsOf). The seed holds 21 such documents, past the bound of 16,
// their links interleaved in time with other sources', one of them a document's own mention. On
// each reader's joined pages each document's mention carries the stored excerpt R3 gives it.
func TestReferencedByFootnoteDocumentsAreTheWholeReadsFirstSixteen(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx := context.Background()
	for _, reader := range referencedByReaders {
		for _, max := range []int{16, 3, 40} {
			t.Run(fmt.Sprintf("%s/%d", reader.name, max), func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, ReferencedByDetails, reader)
				want := referencedByR3(t, fixture.database.Pool, reader, query, max, fixture.items...).footnotes
				documents := referencedByFootnoteDocuments + 1
				if max == 40 && len(want) != documents {
					t.Fatalf("the whole read gives footnotes to %d documents; the seed wrote %d", len(want), documents)
				}
				got, err := ReferencedByFootnoteDocuments(ctx, fixture.database.Pool, reader.who, query, max)
				if err != nil {
					t.Fatalf("read the footnote documents: %v", err)
				}
				if !slices.Equal(got, want) {
					t.Errorf("the page read's footnote documents are %v; the whole read's first %d are %v", got, max, want)
				}
			})
		}
		t.Run(reader.name+"/the stored excerpts of the joined pages", func(t *testing.T) {
			query := referencedByQueryFor(fixture.issue, ReferencedByDetails, reader)
			joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
			if err := SetDocumentMentionExcerpts(ctx, fixture.database.Pool, reader.who, Query{Kind: "issue", ID: query.Issue}, joined); err != nil {
				t.Fatalf("read the stored excerpts of the joined pages: %v", err)
			}
			stored := map[string]*model.GraphExcerpt{}
			for _, edge := range referencedByR3(t, fixture.database.Pool, reader, query, 0, fixture.items...).excerpted {
				if isDocumentMention(edge.GraphEdge) {
					stored[edge.Node.ID] = edge.Excerpt
				}
			}
			for _, edge := range joined {
				if isDocumentMention(edge.GraphEdge) && !reflect.DeepEqual(edge.Excerpt, stored[edge.Node.ID]) {
					t.Errorf("the pages answer the mention of %s with the excerpt %+v; R3's is %+v", edge.Node.ID, edge.Excerpt, stored[edge.Node.ID])
				}
			}
		})
	}
}

const (
	firstPageDocuments = 129
	firstPageBlocks    = 24
	firstPageRemoved   = 897
	firstPageComments  = 30
)

// On an issue of 3,126 block links and 4,890 tuples written by SQL, whose newest links are those of 30 comments,
// ReferencedByRows' first page of 20 rows sends one check on each surface, of no more than the candidates of the
// sources its page holds and one batch (referencedByFirstChecks), counted from the candidates the check names to the
// whole read's statement (checkRead) as the statement recorder sees them; and ReferencedByCount counts every link.
// Each comment links the issue twice, itself and from its block, and only the block's link is a row, so a page passes
// two candidates for each row. When the newest links are instead each document's own, which its blocks' links replace as
// rows, the page passes them without a check of the later links of each document. The test logs each read's time and
// asserts none.
func TestReferencedByFirstPageChecksOnlyItsOwnCandidates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFirstPageSeed(t, database.Pool)
	candidates, err := readReferencedByCandidates(ctx, database.Pool, candidatesStatement(), "ACME-1")
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	firstPage := func(surface ReferencedBySurface) (page ReferencedByPage, checked, checks int) {
		t.Helper()
		recorder := &statementRecorder{Queryer: database.Pool}
		started := time.Now()
		page, err := ReferencedByRows(ctx, recorder, referencedByBob.who, referencedByQueryFor("ACME-1", surface, referencedByBob), 0, 20)
		if err != nil {
			t.Fatalf("read the first page on the %s: %v", surface, err)
		}
		elapsed := time.Since(started)
		for _, statement := range recorder.statements {
			if len(statement.args) > 0 && statement.args[0] == pgx.QueryExecModeDescribeExec &&
				strings.Contains(statement.sql, "from graph_edges g where g.to_kind = 'issue'") {
				named, _ := statement.args[len(statement.args)-1].([]string)
				checked += len(named)
				checks++
			}
		}
		t.Logf("the first page on the %s: %s, %d statements, %d of %d candidates checked", surface, elapsed, len(recorder.statements), checked, len(candidates))
		if len(page.Edges) != 20 || !page.More {
			t.Fatalf("the first page on the %s holds %d rows and says more %v; want 20 and more", surface, len(page.Edges), page.More)
		}
		return page, checked, checks
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		page, checked, checks := firstPage(surface)
		own := map[string]bool{}
		for _, edge := range page.Edges {
			own[firstPageCandidateKey(edge.Node)] = true
		}
		ofOwn := 0
		for _, candidate := range candidates {
			if own[candidate.source] {
				ofOwn++
			}
		}
		if checked == 0 || checked > ofOwn+referencedByFirstChecks {
			t.Errorf("the first page on the %s checked %d candidates; want at most the %d of its sources and a batch of %d",
				surface, checked, ofOwn, referencedByFirstChecks)
		}
		if checks != 1 {
			t.Errorf("the first page on the %s sent %d checks; half the candidates of its sources are rows, so one check fills it", surface, checks)
		}
	}
	started := time.Now()
	count, err := ReferencedByCount(ctx, database.Pool, referencedByBob.who, referencedByQueryFor("ACME-1", ReferencedByDetails, referencedByBob))
	if err != nil {
		t.Fatalf("count the list: %v", err)
	}
	t.Logf("the count of the list on the details: %s", time.Since(started))
	if links := firstPageDocuments*firstPageBlocks + firstPageComments; count != links {
		t.Errorf("the count is %d; the seed wrote %d block links", count, links)
	}
	if _, err := database.Pool.Exec(ctx, `update refs set created_at = $1::timestamptz + interval '1 year' where from_kind = 'artifact'`, referencedByEpoch); err != nil {
		t.Fatal(err)
	}
	if _, checked, _ := firstPage(ReferencedByDetails); checked > 4*firstPageDocuments {
		t.Errorf("behind the own links of %d documents, the first page checked %d candidates", firstPageDocuments, checked)
	}
}

func firstPageCandidateKey(node model.GraphNode) string {
	fromKind := node.Kind
	if node.Kind == BlockNodeKind && node.Parent != nil && node.Parent.Kind != "artifact" {
		fromKind = ItemKind(node.Parent.Kind).BlockKind()
	}
	return referencedByCandidateKey(fromKind, node.ID, "")
}

func requirePagesJoinTo(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, size int, want referencedByList) {
	t.Helper()
	joined, pages := joinPages(t, ctx, q, who, query, size)
	requireJoinedPages(t, joined, pages, size, want)
}

func requireJoinedPages(t *testing.T, joined []Edge, pages []ReferencedByPage, size int, want referencedByList) {
	t.Helper()
	if !reflect.DeepEqual(joined, want.edges) {
		t.Fatalf("the pages joined hold\n  %s\nthe whole read's list is\n  %s%s", edgeNames(joined), edgeNames(want.edges), firstDifferingRow(joined, want.edges))
	}
	keys := map[string]bool{}
	for _, source := range want.sources {
		keys[source.Key] = true
	}
	for index, page := range pages {
		start := index * size
		var sources []ReferencedBySource
		for at := start; at < start+len(page.Edges); at++ {
			source := want.sources[at]
			if !slices.Contains(sources, source) {
				sources = append(sources, source)
			}
		}
		if named := slices.DeleteFunc(slices.Clone(page.Sources), func(source ReferencedBySource) bool { return !keys[source.Key] }); !slices.Equal(named, sources) {
			t.Errorf("page %d names the sources %v; its rows are of %v", index, page.Sources, sources)
		}
		if index < len(pages)-1 && len(page.Edges) != size {
			t.Errorf("page %d of %d holds %d rows, want %d", index, len(pages), len(page.Edges), size)
		}
	}
	if len(want.edges) > 0 && len(pages) != (len(want.edges)+size-1)/size {
		t.Errorf("the list of %d rows took %d pages of %d", len(want.edges), len(pages), size)
	}
}

func firstDifferingRow(got, wanted []Edge) string {
	for at := range min(len(got), len(wanted)) {
		if !reflect.DeepEqual(got[at], wanted[at]) {
			gotRow, _ := json.Marshal(got[at].GraphEdge)
			wantedRow, _ := json.Marshal(wanted[at].GraphEdge)
			return fmt.Sprintf("\nrow %d is\n  %s\nthe whole read's is\n  %s", at, gotRow, wantedRow)
		}
	}
	return ""
}

func joinPages(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, size int) ([]Edge, []ReferencedByPage) {
	t.Helper()
	joined := []Edge{}
	who.Viewer = &query.Viewer
	var pages []ReferencedByPage
	for offset := 0; ; offset += size {
		page, err := ReferencedByRows(ctx, q, who, query, offset, size)
		if err != nil {
			t.Fatalf("read the page at %d of %d: %v", offset, size, err)
		}
		pages = append(pages, page)
		joined = append(joined, page.Edges...)
		if !page.More {
			return joined, pages
		}
		if len(page.Edges) != size {
			t.Fatalf("the page at %d holds %d rows of %d and says more follow", offset, len(page.Edges), size)
		}
		if offset > 10000 {
			t.Fatalf("the pages ran past %d rows", offset)
		}
	}
}

type referencedByList struct {
	edges   []Edge
	sources []ReferencedBySource
}

func rowOf(edge Edge) referencedByArmRow {
	return referencedByArmRow{edge.Kind, edge.Node.Kind, edge.Node.ID}
}

func referencedByOracle(t *testing.T, q BatchQueryer, who model.Actor, query ReferencedByQuery) referencedByList {
	t.Helper()
	return referencedByOracleWithout(t, q, who, query, nil, nil)
}

func referencedByThrough(kind, id string) [2]string {
	addressed := graphstore.AddressKind(kind, id)
	if item, _, _, ok := ParseItemBlockNode(id); ok && addressed == BlockNodeKind {
		addressed = item.BlockKind()
	}
	return [2]string{addressed, id}
}

func referencedByUnnamed(node model.GraphNode, whole map[[2]string]model.GraphNode, taken map[[2]string]bool) model.GraphNode {
	parent := node.Parent
	if read, found := whole[[2]string{node.Kind, node.ID}]; found && node.Kind != BlockNodeKind && read.Parent != nil {
		parent = read.Parent
	}
	if parent != nil && taken[referencedByThrough(parent.Kind, parent.ID)] {
		throughItem := parent.Kind != BlockNodeKind || slices.ContainsFunc(itemKinds, func(kind ItemKind) bool {
			return strings.HasPrefix(parent.ID, string(kind)+"/")
		})
		node.Parent, node.ParentVersion = nil, nil
		if throughItem && (node.Kind == graphstore.KindLens || node.Kind == graphstore.KindRisk || node.Kind == graphstore.KindConstraint) {
			node.IssueKey = nil
		}
	}
	if node.IssueKey != nil && taken[[2]string{graphstore.KindIssue, *node.IssueKey}] {
		node.IssueKey = nil
	}
	return node
}

func referencedByOracleWithout(t *testing.T, q BatchQueryer, who model.Actor, query ReferencedByQuery, whole map[[2]string]model.GraphNode, taken map[[2]string]bool) referencedByList {
	t.Helper()
	who.Viewer = &query.Viewer
	edges, err := Edges(context.Background(), q, who, Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", query.Issue, err)
	}
	var listed []Edge
	for _, edge := range edges {
		if !query.EdgeKinds.held[edge.Kind] || !query.NodeKinds.held[edge.Node.Kind] {
			continue
		}
		if query.Surface == ReferencedByDetails {
			item := edge.Node.Kind
			if parent := oracleBlockItem(edge.Node); parent != nil {
				item = parent.Kind
			}
			if (item == "ask" || item == "comment" || item == "message") && edge.Node.IssueKey != nil && *edge.Node.IssueKey == query.Issue {
				continue
			}
		}
		edge.Node = referencedByUnnamed(edge.Node, whole, taken)
		listed = append(listed, edge)
	}
	var order []string
	groups := map[string][]Edge{}
	nodes := map[string]map[string]bool{}
	for _, edge := range listed {
		key := oracleSourceKey(edge.Node)
		if _, ok := groups[key]; !ok {
			order = append(order, key)
			nodes[key] = map[string]bool{}
		}
		groups[key] = append(groups[key], edge)
		nodes[key][edge.Node.Kind+":"+edge.Node.ID] = true
	}
	list := referencedByList{edges: []Edge{}}
	for _, key := range order {
		for _, edge := range groups[key] {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, ReferencedBySource{Key: key, Nodes: len(nodes[key]), Rows: len(groups[key])})
		}
	}
	return list
}

func oracleSourceKey(node model.GraphNode) string {
	switch item := oracleBlockItem(node); {
	case node.Document != "":
		return node.Document
	case item != nil && item.Ref != "":
		return item.Ref
	case node.Ref != "":
		return node.Ref
	}
	return node.Kind + ":" + node.ID
}

func oracleBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == "block" && node.Document == "" && node.Parent != nil &&
		(node.Parent.Kind == "ask" || node.Parent.Kind == "comment" || node.Parent.Kind == "message") {
		return node.Parent
	}
	return nil
}

func oracleFootnoteDocuments(t *testing.T, q BatchQueryer, who model.Actor, issue string, max int) []string {
	t.Helper()
	if who.Viewer == nil {
		who = recordedReader(t, q, who)
	}
	ctx := context.Background()
	query := Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: issue}
	whole, err := Edges(ctx, q, who, query)
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", issue, err)
	}
	if err := SetDocumentMentionExcerpts(ctx, q, who, query, whole); err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", issue, err)
	}
	documents := []string{}
	for _, edge := range whole {
		excerpt := edge.Excerpt
		if excerpt == nil || !strings.Contains(excerpt.Text, "[^") {
			continue
		}
		var document string
		switch {
		case edge.Node.Kind == "block" && edge.Node.Parent != nil && edge.Node.Parent.Kind == "artifact":
			document = edge.Node.Parent.ID
		case edge.Node.Kind == "artifact" && excerpt.BlockID != "":
			document = edge.Node.ID
		default:
			continue
		}
		if len(documents) < max && !slices.Contains(documents, document) {
			documents = append(documents, document)
		}
	}
	return documents
}

func edgeNames(edges []Edge) string {
	names := make([]string, len(edges))
	for index, edge := range edges {
		names[index] = fmt.Sprintf("%s %s/%s %s", edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt.Format("15:04"))
	}
	return "[" + strings.Join(names, ", ") + "]"
}
