package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var referencedByOrigins = text.NewOrigins("https://dispatch.example")

var referencedByEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

type referencedByReader struct {
	name   string
	who    model.Actor
	viewer model.Viewer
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
		EdgeKinds: referencedByDrawnEdgeKinds, NodeKinds: referencedByDrawnNodeKinds, Viewer: reader.viewer,
	}
}

// The pages of the header surface, read one after the other until one says no row follows, join
// to the rows of the surface's list of the whole read, in its order, and each page names the
// sources its rows are of, in page order, with each source's key and the count of distinct citing
// nodes among all of its listed rows. Each reader and a page of 20 rows and of 3 are read over one
// seed (newReferencedByFixture): links with one created_at from different sources and from one
// ask's two parts, two sources whose links interleave in time, a document whose links stand on both
// sides of the first page's end, the issue's own comment, ask and message, a document attached to
// the issue that also cites it from a block, a comment reserved for alice, blocks of a document and
// of a comment, an ask and a message reserved for her, a lens, a lens finding, a constraint and a
// risk reserved for her, the page of a session reserved for her in a project every reader here
// reads, and readable rows whose parent or issue is reserved for her - among them a lens finding
// whose lens is, and a risk pinned to a block since removed from a document reserved for her -
// which every other reader's pages hold with no parent and no such issue, and hers with that
// parent (requireNamesAReaderMayNotRead). A read that draws fewer edge kinds lists only the edges
// of those kinds. Each page holds the issue's node as the seed wrote it.
// TestReferencedByDetailsPagesJoinToTheRowsOfTheWholeRead holds the details surface alike.
func TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx := context.Background()
	requireSurfacePagesJoin(t, fixture, ReferencedByHeader)
	t.Run("fewer edge kinds", func(t *testing.T) {
		query := referencedByQueryFor(fixture.issue, ReferencedByHeader, referencedByBob)
		query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "child_of" || kind == "attached_to" })
		want := referencedByOracleWithout(t, fixture.database.Pool, referencedByBob.who, query, fixture.withheld(referencedByBob.who, referencedByBob.viewer))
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
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByHeader)
}

// The pages of the details surface join to the rows of its list of the whole read, as
// TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead holds the header's, for each reader, at
// 20 rows and at 3, over the same seed (newReferencedByFixture), and answer no name the reader may
// not read (requireNamesAReaderMayNotRead).
func TestReferencedByDetailsPagesJoinToTheRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	requireSurfacePagesJoin(t, fixture, ReferencedByDetails)
	requireNamesAReaderMayNotRead(t, fixture, ReferencedByDetails)
}

func requireSurfacePagesJoin(t *testing.T, fixture referencedByFixture, surface ReferencedBySurface) {
	t.Helper()
	for _, reader := range referencedByReaders {
		for _, size := range []int{20, 3} {
			t.Run(fmt.Sprintf("%s/%s/%d", surface, reader.name, size), func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, surface, reader)
				want := referencedByOracleWithout(t, fixture.database.Pool, reader.who, query, fixture.withheld(reader.who, reader.viewer))
				requirePagesJoinTo(t, context.Background(), fixture.database.Pool, reader.who, query, size, want)
			})
		}
	}
}

func requireNamesAReaderMayNotRead(t *testing.T, fixture referencedByFixture, surface ReferencedBySurface) {
	t.Helper()
	ctx := context.Background()
	for _, reader := range referencedByReaders {
		t.Run("the names a reader may not read/"+string(surface)+"/"+reader.name, func(t *testing.T) {
			author := reader.who == privateAuthor
			query := referencedByQueryFor(fixture.issue, surface, reader)
			joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
			for _, reply := range fixture.replies {
				at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.Kind == reply.kind && edge.Node.ID == reply.id })
				if at < 0 {
					t.Errorf("the pages hold no row of %s: %s", reply.what, edgeNames(joined))
					continue
				}
				node := joined[at].Node
				named := node.Parent != nil && node.Parent.Kind == reply.parent.Kind && node.Parent.ID == reply.parent.ID
				switch {
				case author && !named:
					t.Errorf("the pages answer %s with the parent %+v; want %s %s", reply.what, node.Parent, reply.parent.Kind, reply.parent.ID)
				case !author && (node.Parent != nil || node.ParentVersion != nil):
					t.Errorf("the pages answer %s with the parent %+v (a version %t); want none", reply.what, node.Parent, node.ParentVersion != nil)
				}
				if reply.issue != "" && (node.IssueKey != nil) != author {
					t.Errorf("the pages answer %s with an issue key %t; want one %t", reply.what, node.IssueKey != nil, author)
				}
			}
			for _, row := range fixture.reservedRows {
				if held := slices.ContainsFunc(joined, func(edge Edge) bool { return edge.Node.Kind == row.kind && edge.Node.ID == row.id }); held != author {
					t.Errorf("the pages hold %s %t; want %t", row.what, held, author)
				}
			}
			for _, edge := range joined {
				node := edge.Node
				if !author && (fixture.reserved.holds(node) || node.Parent != nil && slices.Contains(fixture.reserved.names, node.Parent.ID) ||
					node.IssueKey != nil && slices.Contains(fixture.reserved.names, *node.IssueKey)) {
					t.Errorf("the pages answer %s %s, which is or names a node reserved for alice", node.Kind, node.ID)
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
	whole, err := Edges(ctx, database.Pool, referencedByBob.who, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "ACME-1"})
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

// The count of each surface's list, for each reader, is the number of rows its pages hold
// joined, which is the number of rows of the surface's list of the whole read, and it is one
// statement, which reads no node. Each surface, each reader and a read of every kind the page
// draws, of fewer edge kinds, of no depends_on, of fewer node kinds and of no node kind an ask, a
// comment, a message or a block of one resolves to (referencedByCountDrawn) are counted over the
// main seed (newReferencedByFixture), less the rows of the blocks reserved for alice for every
// other reader. TestReferencedByCountOfEveryArmAndOfRowsANodeReadDecidesIsTheRowsItsPagesHold
// counts the arms' seed and the rows a node read decides alike, and
// TestReferencedByCountOfAListWithAMovedDocumentIsTheRowsItsPagesHold the lists with a document
// that moved.
func TestReferencedByCountIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newReferencedByFixture(t, false)
	requireCountsAreTheRowsTheirPagesHold(t, referencedByCountSeed{"main", fixture.database, fixture.issue, fixture.withheld})
	t.Run("one statement, which reads no node", func(t *testing.T) {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			recorder := &recordingQueryer{inner: fixture.database.Pool}
			if _, err := ReferencedByCount(ctx, recorder, referencedByBob.who, referencedByQueryFor(fixture.issue, surface, referencedByBob)); err != nil {
				t.Fatalf("count the list on the %s: %v", surface, err)
			}
			if len(recorder.statements) != 1 || !strings.Contains(recorder.statements[0], "count(*)") ||
				!strings.Contains(recorder.statements[0], "from graph_edges g where g.to_kind = 'issue'") {
				t.Errorf("the count of the list on the %s sent %d statements; want the one statement that counts the whole read's edges:\n%s",
					surface, len(recorder.statements), strings.Join(recorder.statements, "\n----\n"))
			}
		}
	})
	t.Run("a test for each kind the registry resolves", func(t *testing.T) {
		if tested := registryKinds(func(entry nodeKind) bool { return entry.countTest != nil }); !slices.Equal(tested, nodeKinds) {
			t.Errorf("the count tests that a source resolves to a node for the kinds %v, and nodeRegistry resolves %v: "+
				"give each resolved kind's entry the test of its loader (asSource)", tested, nodeKinds)
		}
	})
}

// The count of each surface's list is the rows its pages hold, as
// TestReferencedByCountIsTheRowsItsPagesHold holds it, for each reader and each read of
// referencedByCountDrawn, over one edge of each arm of graph_edges that can point at an issue
// (newReferencedByArmsFixture), and over the links whose rows a count decided from a row's ids
// rather than from its resolved node could count otherwise than the pages
// (newReferencedByCountFixture): a source of each kind the registry resolves that names no node,
// sources a loader finds and still leaves out, deleted posts, and the issue's own comment, ask and
// message in their own text. Each source of that seed meant to name no node is a row of the
// statement and no edge of the whole read.
func TestReferencedByCountOfEveryArmAndOfRowsANodeReadDecidesIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	armsFixture, countFixture := newReferencedByArmsFixture(t), newReferencedByCountFixture(t)
	requireCountsAreTheRowsTheirPagesHold(t,
		referencedByCountSeed{"every arm", armsFixture.database, armsFixture.issue, nil},
		referencedByCountSeed{"rows a node read decides", countFixture.database, countFixture.issue, nil})
	t.Run("the count seed's sources that resolve to no node", func(t *testing.T) {
		rows, err := readEdgeRows(ctx, countFixture.database.Pool, privateReader, Query{Direction: "in", Kind: "issue", ID: countFixture.issue})
		if err != nil {
			t.Fatalf("read the statement's rows: %v", err)
		}
		edges, err := Edges(ctx, countFixture.database.Pool, privateReader, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: countFixture.issue})
		if err != nil {
			t.Fatalf("read the whole list: %v", err)
		}
		for _, source := range countFixture.dropped {
			stated := slices.ContainsFunc(rows, func(row edgeRow) bool {
				return row.kind == source.kind && row.otherKind == source.fromKind && row.otherID == source.fromID
			})
			resolved := slices.ContainsFunc(edges, func(edge Edge) bool {
				return edge.Kind == source.kind && edge.Node.Kind == resolvedNodeKind(source.fromKind) && edge.Node.ID == source.fromID
			})
			if !stated || resolved {
				t.Errorf("%s from %s %s: a row of the statement %v, an edge of the whole read %v; the seed means a row that resolves to no node",
					source.kind, source.fromKind, source.fromID, stated, resolved)
			}
		}
	})
}

type referencedByCountSeed struct {
	name     string
	database *store.Store
	issue    string
	withheld func(model.Actor, model.Viewer) referencedByWithheld
}

func requireCountsAreTheRowsTheirPagesHold(t *testing.T, seeds ...referencedByCountSeed) {
	t.Helper()
	for _, seed := range seeds {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			for _, reader := range referencedByReaders {
				for _, kinds := range referencedByCountDrawn {
					t.Run(seed.name+"/"+string(surface)+"/"+reader.name+"/"+kinds.name, func(t *testing.T) {
						query := kinds.query(referencedByQueryFor(seed.issue, surface, reader))
						var withheld referencedByWithheld
						if seed.withheld != nil {
							withheld = seed.withheld(reader.who, reader.viewer)
						}
						requireCountIsTheRowsItsPagesHold(t, seed.database, reader.who, query, referencedByOracleWithout(t, seed.database.Pool, reader.who, query, withheld))
					})
				}
			}
		}
	}
}

type referencedByDrawn struct {
	name  string
	query func(ReferencedByQuery) ReferencedByQuery
}

var (
	everyKindDrawn         = referencedByDrawn{"every kind", func(query ReferencedByQuery) ReferencedByQuery { return query }}
	noDependsOnDrawn       = referencedByDrawn{"no depends_on", withoutDependsOn}
	referencedByCountDrawn = []referencedByDrawn{
		everyKindDrawn,
		{"fewer edge kinds", func(query ReferencedByQuery) ReferencedByQuery {
			query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "child_of" || kind == "attached_to" })
			return query
		}},
		noDependsOnDrawn,
		{"fewer node kinds", func(query ReferencedByQuery) ReferencedByQuery {
			query.NodeKinds = slices.DeleteFunc(slices.Clone(query.NodeKinds), func(kind string) bool { return kind == "block" || kind == "comment" })
			return query
		}},
		{"no node kind of an item", func(query ReferencedByQuery) ReferencedByQuery {
			query.NodeKinds = slices.DeleteFunc(slices.Clone(query.NodeKinds), func(kind string) bool {
				return kind == "ask" || kind == "comment" || kind == "message" || kind == "block"
			})
			return query
		}},
	}
)

func requireCountIsTheRowsItsPagesHold(t *testing.T, database *store.Store, who model.Actor, query ReferencedByQuery, want referencedByList) {
	t.Helper()
	ctx := context.Background()
	count, err := ReferencedByCount(ctx, database.Pool, who, query)
	if err != nil {
		t.Fatalf("count the list: %v", err)
	}
	joined, _ := joinPages(t, ctx, database.Pool, who, query, 20)
	if count != len(joined) || count != len(want.edges) {
		t.Errorf("the count is %d; the pages hold %d rows and the whole read's list %d: %s", count, len(joined), len(want.edges), edgeNames(want.edges))
	}
}

func referencedByArmNames() []string {
	var names []string
	for _, arm := range graphViewArms {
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
// arm of the store alone backlinkArms declares for an issue, by each kind it reads. The seed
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

// The source key of each shape of link production's read of an issue answered
// (testdata/referenced-by-source-shapes.json), read from the resolved node by sourceKey's rule
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts), matches the fixture's
// recorded web key (`key`) and the oracle's key, and the key the candidate read gives a link from
// its ids names the same grouping: two shapes share a resolved key exactly where they share a
// candidate key. The document attached to the issue and its block are one source by both.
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
// gives them to (api's readGraphFootnotes, footnoteDocumentsMax): the first max documents, in
// the order of the whole read's edges of every kind, among the edges whose excerpt is cut from a
// document's block and calls a footnote (`[^`), a document's own mention carrying the excerpt the
// route stores on it (StoredExcerptsOf). The seed holds 21 such documents, past the bound of 16,
// their links interleaved in time with other sources', one of them a document's own mention, a
// newer one reserved for alice, which takes the first place for her and none for another reader,
// and the mention of a document that moved since its blocks were indexed, whose stored excerpt is
// cut from its block reserved for alice, which takes a place for her and none for another reader.
// On each reader's joined pages each document's mention carries the stored excerpt the whole read
// gives it (SetPageMentionExcerpts), but the moved document's, which carries none for another
// reader than alice.
func TestReferencedByFootnoteDocumentsAreTheWholeReadsFirstSixteen(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx := context.Background()
	for _, reader := range referencedByReaders {
		for _, max := range []int{16, 3, 40} {
			t.Run(fmt.Sprintf("%s/%d", reader.name, max), func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, ReferencedByDetails, reader)
				want := oracleFootnoteDocuments(t, fixture.database.Pool, reader.who, fixture.issue, max, fixture.withheld(reader.who, reader.viewer))
				author := reader.who == privateAuthor
				documents := referencedByFootnoteDocuments + 1
				if author {
					documents += 2
				}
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
				if slices.Contains(got, fixture.reservedDocument) != author {
					t.Errorf("the page read gives footnotes to the document reserved for alice %t; want %t", !author, author)
				}
				if slices.Contains(got, fixture.movedDocument) != author {
					t.Errorf("the page read gives footnotes to the moved document whose excerpt's block is reserved for alice %t; want %t", !author, author)
				}
			})
		}
		t.Run(reader.name+"/the stored excerpts of the joined pages", func(t *testing.T) {
			query := referencedByQueryFor(fixture.issue, ReferencedByDetails, reader)
			joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
			if err := SetPageMentionExcerpts(ctx, fixture.database.Pool, reader.who, query, joined); err != nil {
				t.Fatalf("read the stored excerpts of the joined pages: %v", err)
			}
			wholeQuery := Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: fixture.issue}
			whole, err := Edges(ctx, fixture.database.Pool, reader.who, wholeQuery)
			if err != nil {
				t.Fatalf("read the whole list: %v", err)
			}
			if err := SetDocumentMentionExcerpts(ctx, fixture.database.Pool, reader.who, wholeQuery, whole); err != nil {
				t.Fatalf("read the whole read's stored excerpts: %v", err)
			}
			stored := map[string]*model.GraphExcerpt{}
			for _, edge := range whole {
				if isDocumentMention(edge.GraphEdge) {
					stored[edge.Node.ID] = edge.Excerpt
				}
			}
			withheld := fixture.withheld(reader.who, reader.viewer)
			moved := false
			for _, edge := range joined {
				if !isDocumentMention(edge.GraphEdge) {
					continue
				}
				moved = moved || edge.Node.ID == fixture.movedDocument
				excerpt := edge.Excerpt
				switch {
				case slices.Contains(withheld.excerpts, edge.Node.ID):
					if excerpt != nil && (excerpt.BlockID != "" || strings.Contains(excerpt.Text, "[^")) {
						t.Errorf("the pages answer the mention of %s with the stored excerpt %+v of a block reserved for alice", edge.Node.ID, *excerpt)
					}
				case !reflect.DeepEqual(excerpt, stored[edge.Node.ID]):
					t.Errorf("the pages answer the mention of %s with the excerpt %+v; the whole read's is %+v", edge.Node.ID, excerpt, stored[edge.Node.ID])
				}
			}
			if !moved {
				t.Errorf("the pages hold no mention of the moved document %s: %s", fixture.movedDocument, edgeNames(joined))
			}
		})
	}
}

const (
	firstPageDocuments = 129
	firstPageBlocks    = 24
	firstPageRemoved   = 897
)

// On an issue of 3,096 block links and 4,890 tuples written by SQL, each document's blocks
// interleaved in time with every other's, ReferencedByRows' first page of 20 rows checks at most
// the candidates of the sources its page holds and one batch (referencedByFirstChecks) on each
// surface, counted from the candidates each check names to the whole read's statement
// (Query.onlyEdges) as the statement recorder sees them; and ReferencedByCount's plan, run, reads
// each link table and graph_tuples through an index keyed by the link's target, but for the tuple
// arm's probe of block_refs, which is keyed by the block's node, and the view's arm of the
// block_refs rows that name no node, which reads no more rows than the seed holds of those. It
// logs each read's time and asserts none.
func TestReferencedByFirstPageChecksOnlyItsOwnCandidates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFirstPageSeed(t, database.Pool)
	var unnoded float64
	if err := database.Pool.QueryRow(ctx, `select count(*) from block_refs where node_kind is null`).Scan(&unnoded); err != nil {
		t.Fatalf("count the block links that name no node: %v", err)
	}
	candidates, err := readReferencedByCandidates(ctx, database.Pool, candidatesStatement, "ACME-1")
	if err != nil {
		t.Fatalf("read the candidates: %v", err)
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		recorder := &statementRecorder{Queryer: database.Pool}
		started := time.Now()
		page, err := ReferencedByRows(ctx, recorder, referencedByBob.who, referencedByQueryFor("ACME-1", surface, referencedByBob), 0, 20)
		if err != nil {
			t.Fatalf("read the first page on the %s: %v", surface, err)
		}
		elapsed := time.Since(started)
		checked := 0
		for _, statement := range recorder.statements {
			if len(statement.args) > 0 && statement.args[0] == pgx.QueryExecModeDescribeExec &&
				strings.Contains(statement.sql, "from graph_edges g where g.to_kind = 'issue'") {
				named, _ := statement.args[len(statement.args)-1].([]string)
				checked += len(named)
			}
		}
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
		t.Logf("the first page on the %s: %s, %d statements, %d of %d candidates checked, %d of them of its sources",
			surface, elapsed, len(recorder.statements), checked, len(candidates), ofOwn)
		if len(page.Edges) != 20 || !page.More {
			t.Fatalf("the first page on the %s holds %d rows and says more %v; want 20 and more", surface, len(page.Edges), page.More)
		}
		if checked == 0 || checked > ofOwn+referencedByFirstChecks {
			t.Errorf("the first page on the %s checked %d candidates; want at most the %d of its sources and a batch of %d",
				surface, checked, ofOwn, referencedByFirstChecks)
		}
	}
	recorder := &statementRecorder{Queryer: database.Pool}
	started := time.Now()
	count, err := ReferencedByCount(ctx, recorder, referencedByBob.who, referencedByQueryFor("ACME-1", ReferencedByDetails, referencedByBob))
	if err != nil {
		t.Fatalf("count the list: %v", err)
	}
	t.Logf("the count of the list on the details: %s", time.Since(started))
	if count != firstPageDocuments*firstPageBlocks {
		t.Errorf("the count is %d; the seed wrote %d block links", count, firstPageDocuments*firstPageBlocks)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, recorder.statements[0].sql, []string{"set local jit = off"}, recorder.statements[0].args...)
	requireLinksReadByTarget(t, plan, unnoded)
}

func firstPageCandidateKey(node model.GraphNode) string {
	fromKind := node.Kind
	if node.Kind == BlockNodeKind && node.Parent != nil && node.Parent.Kind != "artifact" {
		fromKind = ItemKind(node.Parent.Kind).BlockKind()
	}
	return referencedByCandidateKey(fromKind, node.ID, "")
}

var firstPageLinkTables = []string{"refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs", "graph_tuples"}

var projectedAlias = regexp.MustCompile(`^projected(_[0-9]+)?$`)

const nullNodeKey = "(node_kind IS NULL)"

func requireLinksReadByTarget(t *testing.T, plan json.RawMessage, unnoded float64) {
	t.Helper()
	holdNullNodeRead := func(scan explaintest.Node, keyed string) {
		if read := scan.Loops * (scan.Rows + scan.RowsRemovedByFilter + scan.RowsRemovedByIndexRecheck); read > unnoded {
			t.Errorf("the count reads %.0f rows of %s (alias %s, loops %g) %s, more than the %.0f block_refs rows that name no node:\n%s",
				read, scan, scan.Alias, scan.Loops, keyed, unnoded, explaintest.Outline(t, plan))
		}
	}
	for _, node := range explaintest.Nodes(t, plan) {
		if !slices.Contains(firstPageLinkTables, node.Relation) || node.Loops == 0 || projectedAlias.MatchString(node.Alias) ||
			node.Type == "Bitmap Heap Scan" {
			continue
		}
		if node.Relation == "block_refs" && (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.IndexCond == nullNodeKey {
			holdNullNodeRead(node, fmt.Sprintf("with Index Cond %q", node.IndexCond))
			continue
		}
		if (node.Type != "Index Scan" && node.Type != "Index Only Scan") || !condKeysToID.MatchString(node.IndexCond) {
			t.Errorf("the count reads %s (alias %s, loops %g) with Index Cond %q, not by its target:\n%s",
				node, node.Alias, node.Loops, node.IndexCond, explaintest.Outline(t, plan))
		}
	}
	for _, relation := range firstPageLinkTables {
		for _, scan := range explaintest.BitmapHeapScans(t, plan, relation) {
			if scan.Scan.Loops == 0 || projectedAlias.MatchString(scan.Scan.Alias) {
				continue
			}
			if relation == "block_refs" && len(scan.BitmapIndexScans) > 0 &&
				!slices.ContainsFunc(scan.BitmapIndexScans, func(index explaintest.Node) bool { return index.IndexCond != nullNodeKey }) {
				holdNullNodeRead(scan.Scan, fmt.Sprintf("through a bitmap keyed by %q alone", nullNodeKey))
				continue
			}
			if !slices.ContainsFunc(scan.BitmapIndexScans, func(index explaintest.Node) bool { return condKeysToID.MatchString(index.IndexCond) }) {
				t.Errorf("the count reads %s through a bitmap keyed by none of its targets:\n%s", scan.Scan, explaintest.Outline(t, plan))
			}
		}
	}
}

func requirePagesJoinTo(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, size int, want referencedByList) {
	t.Helper()
	joined, pages := joinPages(t, ctx, q, who, query, size)
	if !reflect.DeepEqual(want.unaddressed(joined), want.unaddressed(want.edges)) {
		t.Fatalf("the pages joined hold\n  %s\nthe whole read's list is\n  %s", edgeNames(joined), edgeNames(want.edges))
	}
	keys := map[string]bool{}
	for at, source := range want.sources {
		if !want.named[rowOf(want.edges[at])] {
			keys[source.Key] = true
		}
	}
	for index, page := range pages {
		start := index * size
		var sources []ReferencedBySource
		for at := start; at < start+len(page.Edges); at++ {
			source := want.sources[at]
			if !want.named[rowOf(want.edges[at])] && !slices.Contains(sources, source) {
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

func joinPages(t *testing.T, ctx context.Context, q BatchQueryer, who model.Actor, query ReferencedByQuery, size int) ([]Edge, []ReferencedByPage) {
	t.Helper()
	joined := []Edge{}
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
	named   map[referencedByArmRow]bool
}

func rowOf(edge Edge) referencedByArmRow {
	return referencedByArmRow{edge.Kind, edge.Node.Kind, edge.Node.ID}
}

func (l referencedByList) unaddressed(edges []Edge) []Edge {
	edges = slices.Clone(edges)
	for index, edge := range edges {
		if l.named[rowOf(edge)] {
			edges[index].Node.Ref, edges[index].Node.BlockID = "", ""
		}
	}
	return edges
}

func referencedByOracle(t *testing.T, q BatchQueryer, who model.Actor, query ReferencedByQuery) referencedByList {
	t.Helper()
	return referencedByOracleWithout(t, q, who, query, referencedByWithheld{})
}

type referencedByWithheld struct {
	rows, documents, names, excerpts []string
}

func (w referencedByWithheld) holds(node model.GraphNode) bool {
	return slices.Contains(w.rows, node.ID) || node.Document != "" && slices.Contains(w.documents, node.Document)
}

func (w referencedByWithheld) unnamed(node model.GraphNode) model.GraphNode {
	if node.Parent != nil && slices.Contains(w.names, node.Parent.ID) {
		node.Parent, node.ParentVersion = nil, nil
	}
	if node.IssueKey != nil && slices.Contains(w.names, *node.IssueKey) {
		node.IssueKey = nil
	}
	return node
}

func referencedByOracleWithout(t *testing.T, q BatchQueryer, who model.Actor, query ReferencedByQuery, withheld referencedByWithheld) referencedByList {
	t.Helper()
	whole, err := Edges(context.Background(), q, who, Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", query.Issue, err)
	}
	var listed []Edge
	named := map[referencedByArmRow]bool{}
	for _, edge := range whole {
		if !slices.Contains(query.EdgeKinds, edge.Kind) || !slices.Contains(query.NodeKinds, edge.Node.Kind) {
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
		if withheld.holds(edge.Node) {
			continue
		}
		if node := withheld.unnamed(edge.Node); node.Parent != edge.Node.Parent || node.IssueKey != edge.Node.IssueKey {
			named[rowOf(edge)] = true
			edge.Node = node
		}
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
	list := referencedByList{edges: []Edge{}, named: named}
	for _, key := range order {
		for _, edge := range groups[key] {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, ReferencedBySource{Key: key, Nodes: len(nodes[key])})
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

func oracleFootnoteDocuments(t *testing.T, q BatchQueryer, who model.Actor, issue string, max int, withheld referencedByWithheld) []string {
	t.Helper()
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
		if excerpt == nil || !strings.Contains(excerpt.Text, "[^") || withheld.holds(edge.Node) ||
			isDocumentMention(edge.GraphEdge) && slices.Contains(withheld.excerpts, edge.Node.ID) {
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
