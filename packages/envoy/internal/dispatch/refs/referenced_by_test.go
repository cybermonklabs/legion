package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The cases below hold the paged Referenced by list (referenced_by.go) to today's whole read of
// an issue's links, refs.Edges for Query{Direction: "in", Kind: "issue"}, as the web draws it:
// the edges listedEdges keeps (packages/dispatch/web/src/features/refs/ReferencedBy.tsx;
// drawsEdge, referenced-by-kinds.ts; citesFromIssueConversation, referenced-by-keys.ts) and
// the sources groupBySource makes of them (ReferencedBy.tsx; edgesBySource and sourceKey,
// referenced-by-keys.ts), each source in the place of its newest row and its rows in today's
// order, less the rows the reader's access rule withholds. referencedByOracle below is that
// reading written out on its own, from the web's code, apart from the code under test.

// referencedByOrigins are the server's origins every read of the cases is made under.
var referencedByOrigins = text.NewOrigins("https://dispatch.example")

// referencedByEpoch is the time of minute 0 of a seed; each link stands at a minute of its own
// past it, unless a case gives two links one time on purpose.
var referencedByEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// referencedByReader is a reader of the cases: the actor the graph's visibility rule reads, and
// what it reads of the projects and conversations (ReferencedByQuery.Viewer).
type referencedByReader struct {
	name   string
	who    model.Actor
	viewer model.Viewer
}

// The readers of the cases. alice wrote the comment the main seed reserves for its author and reads
// the private project PRIV; bob may not see that comment and does not read PRIV; two sessions
// the broker proved, one whose list names PRIV and one whose list does not; and alice and bob
// each through a viewer that reads every project and conversation (Viewer.All).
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

// referencedByDrawnEdgeKinds and referencedByDrawnNodeKinds are the kinds drawsEdge draws
// (packages/dispatch/web/src/features/refs/referenced-by-kinds.ts: RENDERED_EDGE_KINDS,
// MANIFEST_EDGE_KINDS and the keys of NODE_LABELS): every structural kind, the kinds the block
// schema's block[] attributes make, and the node kinds NODE_LABELS names.
var (
	referencedByDrawnEdgeKinds = append(slices.Clone(model.GraphEdgeKinds), pmdoc.LinkKinds()...)
	referencedByDrawnNodeKinds = []string{
		"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue",
		"lens", "lens_block", "lens_kind", "message", "message_block", "page", "person", "result", "risk", "role", "session",
	}
)

// referencedByQueryFor is the page read of the surface of issue for reader, drawing every kind
// the page draws.
func referencedByQueryFor(issue string, surface ReferencedBySurface, reader referencedByReader) ReferencedByQuery {
	return ReferencedByQuery{
		Origins: referencedByOrigins, Issue: issue, Surface: surface,
		EdgeKinds: referencedByDrawnEdgeKinds, NodeKinds: referencedByDrawnNodeKinds, Viewer: reader.viewer,
	}
}

// The pages of each surface, read one after the other until one says no row follows, join to
// the rows of the surface's list of the whole read, in its order, and each page names the sources
// its rows are of, in page order, with each source's key and the count of distinct citing nodes
// among all of its listed rows. Each surface, each reader and a page of 20 rows and of 3 are read
// over one seed (newReferencedByFixture): links with one created_at from different sources and
// from one ask's two parts, two sources whose links interleave in time, a document whose links
// stand on both sides of the first page's end, the issue's own comment, ask and message, a
// document attached to the issue that also cites it from a block, a comment reserved for alice,
// blocks of a document and of a comment reserved for her, and readable rows whose parent or issue
// is reserved for her, which every other reader's pages hold with no parent and no such issue. A
// read that draws fewer edge kinds lists only the edges of those kinds. Each page holds the
// issue's node as the seed wrote it.
func TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	ctx := context.Background()
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, reader := range referencedByReaders {
			for _, size := range []int{20, 3} {
				t.Run(fmt.Sprintf("%s/%s/%d", surface, reader.name, size), func(t *testing.T) {
					query := referencedByQueryFor(fixture.issue, surface, reader)
					want := referencedByOracleWithout(t, fixture.database.Pool, reader.who, query, fixture.withheld(reader.who, reader.viewer))
					requirePagesJoinTo(t, ctx, fixture.database.Pool, reader.who, query, size, want)
				})
			}
		}
	}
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
		// ACME-1 as the seed writes it (referencedBySeed.issue): of ACME, under no parent, made
		// by alice at minute 0 and changed by no event since, with no row of the store.
		madeAt := referencedByEpoch
		alice := []model.Actor{{Kind: "user", ID: "alice"}}
		want := model.GraphNode{
			Kind: "issue", ID: "ACME-1", IssueKey: new("ACME-1"), Project: "ACME", Ref: "dispatch://ACME-1",
			MadeBy: alice, MadeAt: &madeAt, ChangedBy: alice, ChangedAt: &madeAt,
			State: graphstore.StateLive, Visibility: graphstore.VisibilityProject,
		}
		got := page.Node
		// The database answers a time in the process's zone, the seed writes it in UTC.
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
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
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
// comment, a message or a block of one resolves to are counted over the main seed
// (newReferencedByFixture), less the rows of the blocks reserved for alice for every other reader,
// one edge of each arm of graph_edges that can point at an issue
// (newReferencedByArmsFixture), the links whose rows a count decided from a row's ids rather
// than from its resolved node could count otherwise than the pages (newReferencedByCountFixture):
// a source of each kind the registry resolves that names no node, sources a loader finds and still
// leaves out, deleted posts, and the issue's own comment, ask and message in their own text; and
// the blocks of a document that moved, which the whole read answers by every block of the list
// (newMovedDocumentSeeds), held to the whole read without the links of the blocks the reader may
// not read (movedDocumentOracle).
func TestReferencedByCountIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture, armsFixture, countFixture := newReferencedByFixture(t, false), newReferencedByArmsFixture(t), newReferencedByCountFixture(t)
	type countSeed struct {
		name     string
		database *store.Store
		issue    string
		readers  []referencedByReader
		moved    *movedDocumentSeed
		withheld func(model.Actor, model.Viewer) referencedByWithheld
	}
	seeds := []countSeed{
		{"main", fixture.database, fixture.issue, referencedByReaders, nil, fixture.withheld},
		{"every arm", armsFixture.database, armsFixture.issue, referencedByReaders, nil, nil},
		{"rows a node read decides", countFixture.database, countFixture.issue, referencedByReaders, nil, nil},
	}
	for _, moved := range newMovedDocumentSeeds(t) {
		seeds = append(seeds, countSeed{moved.name, moved.database, "MOV-1", movedDocumentReaders(), &moved, nil})
	}
	drawn := []struct {
		name  string
		query func(ReferencedByQuery) ReferencedByQuery
	}{
		{"every kind", func(query ReferencedByQuery) ReferencedByQuery { return query }},
		{"fewer edge kinds", func(query ReferencedByQuery) ReferencedByQuery {
			query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "child_of" || kind == "attached_to" })
			return query
		}},
		{"no depends_on", withoutDependsOn},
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
	for _, seed := range seeds {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			for _, reader := range seed.readers {
				for _, kinds := range drawn {
					t.Run(seed.name+"/"+string(surface)+"/"+reader.name+"/"+kinds.name, func(t *testing.T) {
						if seed.moved != nil {
							requireMovedShape(t, *seed.moved, reader.who)
						}
						query := kinds.query(referencedByQueryFor(seed.issue, surface, reader))
						count, err := ReferencedByCount(ctx, seed.database.Pool, reader.who, query)
						if err != nil {
							t.Fatalf("count the list: %v", err)
						}
						joined, _ := joinPages(t, ctx, seed.database.Pool, reader.who, query, 20)
						var withheld referencedByWithheld
						if seed.withheld != nil {
							withheld = seed.withheld(reader.who, reader.viewer)
						}
						want := referencedByOracleWithout(t, seed.database.Pool, reader.who, query, withheld)
						if seed.moved != nil {
							want = movedDocumentOracle(t, *seed.moved, reader, query)
						}
						if count != len(joined) || count != len(want.edges) {
							t.Errorf("the count is %d; the pages hold %d rows and the whole read's list %d: %s", count, len(joined), len(want.edges), edgeNames(want.edges))
						}
					})
				}
			}
		}
	}
	// Each source the count's seed writes for resolveNodes to leave out is a row of the whole read's
	// statement and no edge of the whole read, so the cases above count rows that only a node read,
	// or the test of its loader that the count carries, leaves out.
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

// referencedByArmNames is the name of each arm of graph_edges that can point at an issue, as a
// failure names it: each arm of graphViewArms whose to_kind is a column or an issue, by its
// descriptor, and each arm of backlinkArms["issue"] of the store alone (storedFrom), by its kind
// and the kind it reads it out of.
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

// referencedByStoredArmName names an arm of the store alone of kind out of a node of fromKind.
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
			// The candidate read carries an artifact's ref_key, the id its reference names.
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
// their links interleaved in time with other sources', one of them a document's own mention, and
// a newer one reserved for alice, which takes the first place for her and none for another reader.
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
					documents++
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
			})
		}
	}
}

// On the main seed with links from the private project PRIV beside it - a child issue of PRIV, a
// document of PRIV, an ask, a comment and a message of PRIV in their own text, and a block of each,
// each the only link of its source - the reader who reads PRIV gets the whole read's list, those
// rows among it, and the reader who does not gets the same list without them and a count as many
// lower, on each surface, for a person and for a proven session; a comment of ACME-2 anchored to
// the document of PRIV is a row for both, and names that document only to the reader who reads
// PRIV. A reader whose viewer reads every row gets PRIV's rows and names, and is still held to what
// the seed reserves for alice. The child issue of PRIV is itself no issue to the reader who does
// not read PRIV: its page holds no node and no row, as an issue that does not exist, and reads none
// of its candidates; the reader who reads PRIV gets its node and reads them.
func TestReferencedByPagesAndCountLeaveOutAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, true)
	ctx := context.Background()
	private := fixture.privateRows
	privateReplyOf := func(joined []Edge) (model.GraphNode, bool) {
		at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.Kind == "comment" && edge.Node.ID == fixture.privateReply })
		if at < 0 {
			return model.GraphNode{}, false
		}
		return joined[at].Node, true
	}
	namesPrivateDocument := func(node model.GraphNode) bool {
		return node.Parent != nil && node.Parent.Kind == "artifact" && node.Parent.ID == fixture.privateDocument &&
			node.ParentVersion != nil && *node.ParentVersion == 1
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, pair := range [][2]referencedByReader{{referencedByAlice, referencedByBob}, {referencedByListingSession, referencedByUnlistedSession}} {
			reads, notReads := pair[0], pair[1]
			t.Run(string(surface)+"/"+notReads.name, func(t *testing.T) {
				readsQuery, notReadsQuery := referencedByQueryFor(fixture.issue, surface, reads), referencedByQueryFor(fixture.issue, surface, notReads)
				// Both read as alice, so the graph's visibility rule answers both alike and only
				// the access rule tells them apart.
				readsJoined, _ := joinPages(t, ctx, fixture.database.Pool, privateAuthor, readsQuery, 20)
				notReadsJoined, _ := joinPages(t, ctx, fixture.database.Pool, privateAuthor, notReadsQuery, 20)
				want := referencedByOracle(t, fixture.database.Pool, privateAuthor, readsQuery)
				if !reflect.DeepEqual(readsJoined, want.edges) {
					t.Fatalf("the pages %s joins hold\n  %s\nthe whole read's list is\n  %s", reads.name, edgeNames(readsJoined), edgeNames(want.edges))
				}
				for _, row := range private {
					if !slices.ContainsFunc(readsJoined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages %s joins hold no %s from %s %s: %s", reads.name, row.kind, row.nodeKind, row.nodeID, edgeNames(readsJoined))
					}
					if slices.ContainsFunc(notReadsJoined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages %s joins hold the %s from %s %s of PRIV", notReads.name, row.kind, row.nodeKind, row.nodeID)
					}
				}
				notReadsWant := referencedByOracleWithout(t, fixture.database.Pool, privateAuthor, notReadsQuery, fixture.withheld(privateAuthor, notReads.viewer))
				if !reflect.DeepEqual(notReadsWant.unaddressed(notReadsJoined), notReadsWant.unaddressed(notReadsWant.edges)) {
					t.Errorf("the pages %s joins hold\n  %s\nwant the list less PRIV's rows, naming no document of PRIV\n  %s",
						notReads.name, edgeNames(notReadsJoined), edgeNames(notReadsWant.edges))
				}
				for _, read := range []struct {
					reader referencedByReader
					joined []Edge
					named  bool
				}{{reads, readsJoined, true}, {notReads, notReadsJoined, false}} {
					node, found := privateReplyOf(read.joined)
					switch {
					case !found:
						t.Errorf("the pages %s joins hold no comment anchored to a document of PRIV: %s", read.reader.name, edgeNames(read.joined))
					case read.named && !namesPrivateDocument(node):
						t.Errorf("the pages %s joins answer the comment anchored to a document of PRIV with the parent %+v; want that document at version 1",
							read.reader.name, node.Parent)
					case !read.named && (node.Parent != nil || node.ParentVersion != nil):
						t.Errorf("the pages %s joins answer the comment anchored to a document of PRIV with the parent %+v (a version %t); want none",
							read.reader.name, node.Parent, node.ParentVersion != nil)
					}
				}
				readsCount, err := ReferencedByCount(ctx, fixture.database.Pool, privateAuthor, readsQuery)
				if err != nil {
					t.Fatalf("count the list for %s: %v", reads.name, err)
				}
				notReadsCount, err := ReferencedByCount(ctx, fixture.database.Pool, privateAuthor, notReadsQuery)
				if err != nil {
					t.Fatalf("count the list for %s: %v", notReads.name, err)
				}
				if readsCount != len(readsJoined) || notReadsCount != readsCount-len(private) {
					t.Errorf("the counts are %d for %s and %d for %s; want %d and %d", readsCount, reads.name, notReadsCount, notReads.name,
						len(readsJoined), len(readsJoined)-len(private))
				}
			})
		}
	}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, reader := range []referencedByReader{referencedByAllAlice, referencedByAllBob} {
			t.Run("a viewer that reads every row/"+string(surface)+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, surface, reader)
				joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
				for _, row := range private {
					if !slices.ContainsFunc(joined, func(edge Edge) bool { return rowOf(edge) == row }) {
						t.Errorf("the pages joined hold no %s from %s %s: %s", row.kind, row.nodeKind, row.nodeID, edgeNames(joined))
					}
				}
				if node, found := privateReplyOf(joined); !found || !namesPrivateDocument(node) {
					t.Errorf("the pages joined answer the comment anchored to a document of PRIV with the parent %+v (a row %t); want that document at version 1",
						node.Parent, found)
				}
				want := referencedByOracleWithout(t, fixture.database.Pool, reader.who, query, fixture.withheld(reader.who, reader.viewer))
				if !reflect.DeepEqual(want.unaddressed(joined), want.unaddressed(want.edges)) {
					t.Errorf("the pages joined hold\n  %s\nwant the whole read's list less what the seed reserves for alice from another reader\n  %s",
						edgeNames(joined), edgeNames(want.edges))
				}
				count, err := ReferencedByCount(ctx, fixture.database.Pool, reader.who, query)
				if err != nil {
					t.Fatalf("count the list: %v", err)
				}
				if count != len(want.edges) {
					t.Errorf("the count is %d; the whole read's list less what the reader may not read holds %d", count, len(want.edges))
				}
			})
		}
	}
	t.Run("an issue of a project the reader may not read", func(t *testing.T) {
		for _, read := range []struct {
			reader referencedByReader
			reads  bool
		}{{referencedByAlice, true}, {referencedByBob, false}, {referencedByListingSession, true}, {referencedByUnlistedSession, false}} {
			recorder := &statementRecorder{Queryer: fixture.database.Pool}
			page, err := ReferencedByRows(ctx, recorder, privateAuthor, referencedByQueryFor(fixture.privateIssue, ReferencedByDetails, read.reader), 0, 20)
			if err != nil {
				t.Fatalf("read the first page of %s for %s: %v", fixture.privateIssue, read.reader.name, err)
			}
			node := page.Node.ID == fixture.privateIssue
			walked := slices.ContainsFunc(recorder.statements, func(statement recordedStatement) bool { return statement.sql == candidatesStatement })
			if node != read.reads || walked != read.reads {
				t.Errorf("the page of %s for %s holds its node %v and read its candidates %v; want %v and %v",
					fixture.privateIssue, read.reader.name, node, walked, read.reads, read.reads)
			}
			if !read.reads && (page.Node.Kind != "" || len(page.Edges) != 0 || page.More) {
				t.Errorf("the page of %s for %s is %+v; want no node and no row", fixture.privateIssue, read.reader.name, page)
			}
		}
	})
}

// Of 17 documents that each cite an issue from a block whose excerpt calls a footnote, the second
// newest of the private project PRIV, the reader who reads PRIV gets the first sixteen as the
// documents its page gives footnotes to, and the reader who does not gets the first and the third
// to the seventeenth: the withheld document takes no place among the sixteen.
func TestReferencedByFootnoteDocumentsLeaveOutAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	createReferenceProject(t, seed.tx, "ACME")
	createPrivateReferenceProject(t, seed.tx, "PRIV")
	seed.issue("ACME-1", nil, seed.at(0))
	var documents []string
	for number := range 17 {
		project := "ACME"
		if number == 1 {
			project = "PRIV"
		}
		at := seed.at(100 - number)
		document, _ := seed.documentIn(project, "", "note-"+strconv.Itoa(number+1)+"-md", at)
		seed.indexedBlockLinks(document, 1, at, "Cites dispatch://ACME-1 with a note[^1].\n", "[^1]: The note.\n")
		documents = append(documents, document)
	}
	seed.commit()
	for _, read := range []struct {
		reader referencedByReader
		want   []string
	}{
		{referencedByAlice, documents[:16]},
		{referencedByBob, append([]string{documents[0]}, documents[2:17]...)},
	} {
		got, err := ReferencedByFootnoteDocuments(ctx, database.Pool, privateAuthor, referencedByQueryFor("ACME-1", ReferencedByDetails, read.reader), 16)
		if err != nil {
			t.Fatalf("read the footnote documents for %s: %v", read.reader.name, err)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("the footnote documents for %s are %v; want %v", read.reader.name, got, read.want)
		}
	}
}

// The size of the first page's seed: firstPageDocuments documents of firstPageBlocks blocks, each
// block citing ACME-1 once as the block index writes a link whose block names its node, and
// firstPageRemoved links the store asserted and then retracted, each two tuples: 3,096 block links
// and 4,890 tuples into one issue, the size of the issue with the most links in production's
// read of Referenced by.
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

// firstPageCandidateKey is the candidate source key of a row whose citing node is node
// (referencedByCandidateKey): a document's block by its document, a block of an item by its item.
func firstPageCandidateKey(node model.GraphNode) string {
	fromKind := node.Kind
	if node.Kind == BlockNodeKind && node.Parent != nil && node.Parent.Kind != "artifact" {
		fromKind = ItemKind(node.Parent.Kind).BlockKind()
	}
	return referencedByCandidateKey(fromKind, node.ID, "")
}

// firstPageLinkTables are the tables a link into an issue is read from, each by an index keyed
// by the link's target.
var firstPageLinkTables = []string{"refs", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs", "graph_tuples"}

// projectedAlias is the name a plan gives the probe's block_refs, `projected` or the planner's
// numbered form of it.
var projectedAlias = regexp.MustCompile(`^projected(_[0-9]+)?$`)

// nullNodeKey is the Index Cond of a read of block_refs keyed by the null node: the view's arm of
// the rows that name no node.
const nullNodeKey = "(node_kind IS NULL)"

// requireLinksReadByTarget holds every scan plan ran of a table of firstPageLinkTables to an index
// whose condition names to_id, but the tuple arm's probe of block_refs (projectedAlias) and a read
// of block_refs by nullNodeKey alone, through an index scan or a bitmap, which may read at most
// unnoded rows, the block_refs rows that name no node.
func requireLinksReadByTarget(t *testing.T, plan json.RawMessage, unnoded float64) {
	t.Helper()
	// A read keyed by the null node reads only the rows that name none, which no target bounds, so
	// it is held to their number instead.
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

// requirePagesJoinTo holds the pages of query, size rows each, to want: the rows joined, in order,
// each page's sources, and more on each page but the last.
func requirePagesJoinTo(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery, size int, want referencedByList) {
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

// joinPages reads query's pages of size rows from offset 0 on, each at the offset the rows
// before it end at, until a page says no row follows it, and answers their rows joined and the
// pages. A page that says a row follows and holds fewer than size rows fails the case, and so does
// a list that runs past any seed's size.
func joinPages(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, query ReferencedByQuery, size int) ([]Edge, []ReferencedByPage) {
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

// referencedByList is a surface's list as the web draws it: its rows in order, and for each row
// the source it is of, with the source's key and its count of distinct citing nodes.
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

// referencedByOracle is query's surface of who's whole read, as the web draws it: refs.Edges'
// answer for the issue, kept by drawsEdge for the read's kinds and by listedEdges for the
// surface, then grouped by groupBySource, each group in the place of its first row and its rows
// in the whole read's order, the groups flattened.
func referencedByOracle(t *testing.T, q store.Queryer, who model.Actor, query ReferencedByQuery) referencedByList {
	t.Helper()
	return referencedByOracleWithout(t, q, who, query, referencedByWithheld{})
}

type referencedByWithheld struct {
	rows, documents, names []string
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

func referencedByOracleWithout(t *testing.T, q store.Queryer, who model.Actor, query ReferencedByQuery, withheld referencedByWithheld) referencedByList {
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

// oracleSourceKey is sourceKey's key of a row's node
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts): its document, else the
// reference of the ask, comment or message a block of one belongs to, else its own reference,
// else its kind and id. An empty field is one the JSON leaves out, which `??` reads past.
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

// oracleBlockItem is blockItem
// (packages/dispatch/web/src/features/refs/referenced-by-keys.ts): the parent of a block node
// that names no document and whose parent is an ask, a comment or a message, else nil.
func oracleBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == "block" && node.Document == "" && node.Parent != nil &&
		(node.Parent.Kind == "ask" || node.Parent.Kind == "comment" || node.Parent.Kind == "message") {
		return node.Parent
	}
	return nil
}

// oracleFootnoteDocuments is the documents today's whole read of issue gives footnotes to, for
// who, at a bound of max: in the order of refs.Edges' answer, each document's own mention given
// the excerpt the route stores on it (SetDocumentMentionExcerpts), the documents of the edges
// whose excerpt is cut from a document's block and calls a footnote, each once, the first max of
// them (api's readGraphFootnotes and calledFootnotes).
func oracleFootnoteDocuments(t *testing.T, q store.Queryer, who model.Actor, issue string, max int, withheld referencedByWithheld) []string {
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
		if excerpt == nil || !strings.Contains(excerpt.Text, "[^") || withheld.holds(edge.Node) {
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

// edgeNames is each of edges as a failure names it: its kind, its node and its time.
func edgeNames(edges []Edge) string {
	names := make([]string, len(edges))
	for index, edge := range edges {
		names[index] = fmt.Sprintf("%s %s/%s %s", edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt.Format("15:04"))
	}
	return "[" + strings.Join(names, ", ") + "]"
}
