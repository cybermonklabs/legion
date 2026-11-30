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
)

// The cases below hold the paged Referenced by list (referenced_by.go) to today's whole read of
// an issue's links, refs.Edges for Query{Direction: "in", Kind: "issue"}, as the web draws it:
// the edges listedEdges keeps (web/src/features/refs/ReferencedBy.tsx:100-128) and the sources
// groupBySource makes of them (:220-246), each source in the place of its newest row and its
// rows in today's order. referencedByOracle below is that reading written out on its own, from
// the web's code, apart from the code under test.

// referencedByOrigins are the server's origins every read of the cases is made under.
var referencedByOrigins = text.NewOrigins("https://dispatch.example")

// referencedByEpoch is the time of minute 0 of a seed; each link stands at a minute of its own
// past it, unless a case gives two links one time on purpose.
var referencedByEpoch = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// referencedByReaders are the readers of the cases: alice, who wrote the comment the seed
// reserves for its author; bob, who may not see it; and a session the broker proved, which sees
// what every reader of the project sees.
var referencedByReaders = []struct {
	name string
	who  model.Actor
}{
	{"alice", privateAuthor},
	{"bob", privateReader},
	{"a proven session", model.Actor{Kind: "session", ID: "session-referenced-by", Proven: true}},
}

// referencedByDrawnEdgeKinds and referencedByDrawnNodeKinds are the kinds drawsEdge draws
// (ReferencedBy.tsx:32-105): every structural kind, the kinds the block schema's block[]
// attributes make, and the node kinds NODE_LABELS names.
var (
	referencedByDrawnEdgeKinds = append(slices.Clone(model.GraphEdgeKinds), pmdoc.LinkKinds()...)
	referencedByDrawnNodeKinds = []string{"artifact", "ask", "block", "comment", "component", "issue", "message", "page", "person", "role", "session"}
)

// referencedByQueryFor is the page read of the surface of issue, drawing every kind the page draws.
func referencedByQueryFor(issue string, surface ReferencedBySurface) ReferencedByQuery {
	return ReferencedByQuery{
		Origins: referencedByOrigins, Issue: issue, Surface: surface,
		EdgeKinds: referencedByDrawnEdgeKinds, NodeKinds: referencedByDrawnNodeKinds,
	}
}

// The pages of each surface, read one after the other until one says no row follows, join to
// the rows of the surface's list of the whole read, in its order, and each page names the sources
// its rows are of, in page order, with each source's key and the count of distinct citing nodes
// among all of its listed rows. Each surface, each reader and a page of 20 rows and of 3 are read
// over one seed (newReferencedByFixture): links with one created_at from different sources and
// from one ask's two parts, two sources whose links interleave in time, a document whose links
// stand on both sides of the first page's end, the issue's own comment, ask and message, a
// document attached to the issue that also cites it from a block, and a comment reserved for
// alice. A read that draws fewer edge kinds lists only the edges of those kinds.
func TestReferencedByPagesJoinToEachSurfacesRowsOfTheWholeRead(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t)
	ctx := context.Background()
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, reader := range referencedByReaders {
			for _, size := range []int{20, 3} {
				t.Run(fmt.Sprintf("%s/%s/%d", surface, reader.name, size), func(t *testing.T) {
					query := referencedByQueryFor(fixture.issue, surface)
					want := referencedByOracle(t, fixture.database.Pool, reader.who, query)
					requirePagesJoinTo(t, ctx, fixture.database.Pool, reader.who, query, size, want)
				})
			}
		}
	}
	t.Run("fewer edge kinds", func(t *testing.T) {
		query := referencedByQueryFor(fixture.issue, ReferencedByHeader)
		query.EdgeKinds = slices.DeleteFunc(slices.Clone(query.EdgeKinds), func(kind string) bool { return kind == "child_of" || kind == "attached_to" })
		want := referencedByOracle(t, fixture.database.Pool, privateReader, query)
		for _, edge := range want.edges {
			if edge.Kind == "child_of" || edge.Kind == "attached_to" {
				t.Fatalf("the oracle lists a %s edge the read does not draw", edge.Kind)
			}
		}
		requirePagesJoinTo(t, ctx, fixture.database.Pool, privateReader, query, 20, want)
	})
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
	seed.project("ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", new("ACME-1"), at)
	seed.issue("ACME-3", nil, seed.at(1))
	seed.exec("block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-3', 'blocked_by', 'ACME-1', $1)`, at)
	seed.issue("ACME-4", nil, seed.at(2))
	comment := seed.comment("ACME-4", nil, seed.at(3))
	seed.itemBlockLink(ItemComment, comment, "b1", 0, "ACME-1", at)
	seed.commit()

	query := referencedByQueryFor("ACME-1", ReferencedByHeader)
	whole, err := Edges(ctx, database.Pool, privateReader, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: "ACME-1"})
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
		page, err := ReferencedByRows(ctx, database.Pool, privateReader, query, offset, 1)
		if err != nil {
			t.Fatalf("read the page at %d: %v", offset, err)
		}
		if len(page.Edges) != 1 || !reflect.DeepEqual(page.Edges[0], want) {
			t.Errorf("the page at %d holds %s; today's row %d is %s", offset, edgeNames(page.Edges), offset, edgeNames([]model.GraphEdge{want}))
		}
		if wantMore := offset < len(whole)-1; page.More != wantMore {
			t.Errorf("the page at %d says more %v, want %v", offset, page.More, wantMore)
		}
	}
}

// The count of each surface's list, for each reader, is the number of rows its pages hold
// joined, which is the number of rows of the surface's list of the whole read.
func TestReferencedByCountIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t)
	ctx := context.Background()
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		for _, reader := range referencedByReaders {
			t.Run(string(surface)+"/"+reader.name, func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, surface)
				count, err := ReferencedByCount(ctx, fixture.database.Pool, reader.who, query)
				if err != nil {
					t.Fatalf("count the list: %v", err)
				}
				joined, _ := joinPages(t, ctx, fixture.database.Pool, reader.who, query, 20)
				want := referencedByOracle(t, fixture.database.Pool, reader.who, query)
				if count != len(joined) || count != len(want.edges) {
					t.Errorf("the count is %d; the pages hold %d rows and the whole read's list %d", count, len(joined), len(want.edges))
				}
			})
		}
	}
}

// Every arm of graph_edges that can point at an issue feeds the list: the structural arms
// backlinkArms declares for an issue and each of the mention arms mentionBacklinkArms reads. The
// seed writes one edge of each, as TestBacklinkCountsReadArmByArmAgreeWithTheView's fixture
// writes them, and each is a row of the joined pages; an arm either table gains with no edge
// seeded here fails the case, naming the arm.
func TestEveryArmThatPointsAtAnIssueFeedsTheReferencedByCandidates(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := beginReferencedBySeed(t, database)
	seed.project("ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", new("ACME-1"), seed.at(1))
	seed.issue("ACME-3", nil, seed.at(2))
	seed.exec("block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-3', 'blocked_by', 'ACME-1', $1)`, seed.at(3))
	attached, _ := seed.document("ACME-1", "attached-md", seed.at(4))
	mentioning := seed.comment("ACME-3", nil, seed.at(5))
	seed.mention("comment", mentioning, "ACME-1", seed.at(5))
	oldDocument, oldRefKey := seed.document("", "old-md", seed.at(6))
	seed.oldBlockLink(oldDocument, oldRefKey, "b1", "An old block.", "ACME-1", seed.at(6))
	storeDocument, storeRefKey := seed.document("", "store-md", seed.at(7))
	seed.indexedBlockLinks(storeDocument, 1, seed.at(7), "Cites dispatch://ACME-1.\n")
	citingComment := seed.comment("ACME-3", nil, seed.at(8))
	seed.itemBlockLink(ItemComment, citingComment, "b1", 0, "ACME-1", seed.at(8))
	citingMessage := seed.message("ACME-3", seed.at(9))
	seed.itemBlockLink(ItemMessage, citingMessage, "b1", 0, "ACME-1", seed.at(9))
	citingAsk := seed.ask("ACME-3", seed.at(10))
	seed.itemBlockLink(ItemAsk, citingAsk, "b1", 0, "ACME-1", seed.at(10))
	seed.commit()

	// What each arm's edge is in the list: its kind and its citing node, kind and id.
	type row struct{ kind, nodeKind, nodeID string }
	seeded := map[string]row{
		"child_of":           {"child_of", "issue", "ACME-2"},
		"blocked_by":         {"blocked_by", "issue", "ACME-3"},
		"attached_to":        {"attached_to", "artifact", attached},
		"refs":               {"mentions", "comment", mentioning},
		"block_refs":         {"mentions", "block", oldRefKey + "#b1"},
		"graph_tuples":       {"mentions", "block", storeRefKey + "#b1"},
		"comment_block_refs": {"mentions", "block", "comment/" + citingComment + "#b1"},
		"message_block_refs": {"mentions", "block", "message/" + citingMessage + "#b1"},
		"ask_block_refs":     {"mentions", "block", "ask/" + citingAsk + "#b1"},
	}
	var arms []string
	for _, arm := range backlinkArms["issue"] {
		arms = append(arms, arm.kind)
	}
	for _, arm := range mentionBacklinkArms(backlinkTarget{kind: "issue"}, nil) {
		match := regexp.MustCompile(`\bfrom (\w+)`).FindStringSubmatch(arm)
		if match == nil {
			t.Fatalf("a mention arm names no table: %s", arm)
		}
		arms = append(arms, match[1])
	}
	joined, _ := joinPages(t, ctx, database.Pool, privateReader, referencedByQueryFor("ACME-1", ReferencedByHeader), 3)
	listed := map[row]bool{}
	for _, edge := range joined {
		listed[row{edge.Kind, edge.Node.Kind, edge.Node.ID}] = true
	}
	for _, arm := range arms {
		want, ok := seeded[arm]
		if !ok {
			t.Errorf("graph_edges' arm %s points at an issue, and the case seeds no edge of it: seed one and name it here", arm)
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
// (testdata/referenced-by-source-shapes.json), read from the resolved node by groupBySource's rule,
// and the key the candidate read gives a link from its ids, name the same grouping: two shapes
// share a resolved key exactly where they share a candidate key. The resolved key is the oracle's
// groupBySource key. The document attached to the issue and its block are one source by both.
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
		all = append(all, keyOf(shape.Shape, shape.Edge))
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
// route stores on it (StoredExcerpts). The seed holds 21 such documents, past the bound of 16,
// their links interleaved in time with other sources', one of them a document's own mention.
func TestReferencedByFootnoteDocumentsAreTheWholeReadsFirstSixteen(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t)
	ctx := context.Background()
	for _, reader := range referencedByReaders {
		for _, max := range []int{16, 3, 40} {
			t.Run(fmt.Sprintf("%s/%d", reader.name, max), func(t *testing.T) {
				query := referencedByQueryFor(fixture.issue, ReferencedByDetails)
				want := oracleFootnoteDocuments(t, fixture.database.Pool, reader.who, fixture.issue, max)
				if max == 40 && len(want) != referencedByFootnoteDocuments+1 {
					t.Fatalf("the whole read gives footnotes to %d documents; the seed wrote %d", len(want), referencedByFootnoteDocuments+1)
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
	}
}

// requirePagesJoinTo holds the pages of query, size rows each, to want: the rows joined, in order,
// each page's sources, and more on each page but the last.
func requirePagesJoinTo(t *testing.T, ctx context.Context, q Queryer, who model.Actor, query ReferencedByQuery, size int, want referencedByList) {
	t.Helper()
	joined, pages := joinPages(t, ctx, q, who, query, size)
	if !reflect.DeepEqual(joined, want.edges) {
		t.Fatalf("the pages joined hold\n  %s\nthe whole read's list is\n  %s", edgeNames(joined), edgeNames(want.edges))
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
		if !slices.Equal(page.Sources, sources) {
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
func joinPages(t *testing.T, ctx context.Context, q Queryer, who model.Actor, query ReferencedByQuery, size int) ([]model.GraphEdge, []ReferencedByPage) {
	t.Helper()
	joined := []model.GraphEdge{}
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
	edges   []model.GraphEdge
	sources []ReferencedBySource
}

// referencedByOracle is query's surface of who's whole read, as the web draws it: refs.Edges'
// answer for the issue, kept by drawsEdge for the read's kinds and by listedEdges for the
// surface, then grouped by groupBySource, each group in the place of its first row and its rows
// in the whole read's order, the groups flattened.
func referencedByOracle(t *testing.T, q Queryer, who model.Actor, query ReferencedByQuery) referencedByList {
	t.Helper()
	whole, err := Edges(context.Background(), q, who, Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", query.Issue, err)
	}
	var listed []model.GraphEdge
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
		listed = append(listed, edge)
	}
	var order []string
	groups := map[string][]model.GraphEdge{}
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
	list := referencedByList{edges: []model.GraphEdge{}}
	for _, key := range order {
		for _, edge := range groups[key] {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, ReferencedBySource{Key: key, Nodes: len(nodes[key])})
		}
	}
	return list
}

// oracleSourceKey is groupBySource's key of a row's node (ReferencedBy.tsx:223-227): its
// document, else the reference of the ask, comment or message a block of one belongs to, else its
// own reference, else its kind and id. An empty field is one the JSON leaves out, which `??` reads
// past.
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

// oracleBlockItem is blockItem (ReferencedBy.tsx:161-165): the parent of a block node that names
// no document and whose parent is an ask, a comment or a message, else nil.
func oracleBlockItem(node model.GraphNode) *model.NodeParent {
	if node.Kind == "block" && node.Document == "" && node.Parent != nil &&
		(node.Parent.Kind == "ask" || node.Parent.Kind == "comment" || node.Parent.Kind == "message") {
		return node.Parent
	}
	return nil
}

// oracleFootnoteDocuments is the documents today's whole read of issue gives footnotes to, for
// who, at a bound of max: in the order of refs.Edges' answer, each document's own mention given
// the excerpt the route stores on it (api's documentMentionExcerpts, StoredExcerpts), the
// documents of the edges whose excerpt is cut from a document's block (api's graphDocumentBlock)
// and calls a footnote, each once, the first max of them (api's readGraphFootnotes and
// calledFootnotes).
func oracleFootnoteDocuments(t *testing.T, q Queryer, who model.Actor, issue string, max int) []string {
	t.Helper()
	ctx := context.Background()
	whole, err := Edges(ctx, q, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", issue, err)
	}
	stored, err := StoredExcerpts(ctx, q, who, "issue", issue)
	if err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", issue, err)
	}
	documents := []string{}
	for _, edge := range whole {
		excerpt := edge.Excerpt
		if edge.Kind == "mentions" && edge.Node.Kind == "artifact" {
			if found, ok := stored[edge.Node.ID]; ok {
				excerpt = &found
			}
		}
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

// edgeNames is each of edges as a failure names it: its kind, its node and its time.
func edgeNames(edges []model.GraphEdge) string {
	names := make([]string, len(edges))
	for index, edge := range edges {
		names[index] = fmt.Sprintf("%s %s/%s %s", edge.Kind, edge.Node.Kind, edge.Node.ID, edge.CreatedAt.Format("15:04"))
	}
	return "[" + strings.Join(names, ", ") + "]"
}

// referencedByFootnoteDocuments is how many documents of the main seed cite its issue from a
// block whose excerpt calls a footnote; one more document cites it in its own text, its stored
// excerpt calling one too.
const referencedByFootnoteDocuments = 20

// referencedByFixture is the main seed: the issue ACME-1 and every link into it.
type referencedByFixture struct {
	database *store.Store
	issue    string
}

// newReferencedByFixture writes the main seed, each link at a minute of its own past
// referencedByEpoch but where two share one on purpose. Newest first, the issue is cited by:
//
//   - a child issue (minute 130), a blocking issue (128) and a document attached to the issue
//     (126), which also cites it from a block (60): one source whose rows stand apart;
//   - a document of 25 blocks (120 down to 24, every four minutes), whose rows stand on both
//     sides of the first page's end and interleave with every other source;
//   - a block of a document no current version holds (115), and a source of a node kind this
//     build does not know (114), neither of which is a row;
//   - a comment reserved for alice, in its own text (111);
//   - an ask's two parts, at one minute (110);
//   - the issue's own message (109), comment (108) and ask's part (107), which the new page leaves
//     out;
//   - two documents whose blocks interleave, at 101, 103, 105 and at 102, 104, 106, and beside the
//     block at 105 a comment's block of the same minute;
//   - another issue's message (100);
//   - ten comments, each from a block (minutes 20 to 92, every eight) and in its own text, which
//     the block's link hides;
//   - referencedByFootnoteDocuments documents, each from a block whose excerpt calls a footnote
//     (14 to 90, every four) through the store's tuples, and in its own text, which the block's
//     link hides;
//   - and one document in its own text alone (50), whose stored excerpt calls a footnote.
func newReferencedByFixture(t *testing.T) referencedByFixture {
	t.Helper()
	database := storetest.Open(t)
	seed := beginReferencedBySeed(t, database)
	seed.project("ACME")
	seed.issue("ACME-1", nil, seed.at(0))
	seed.issue("ACME-2", nil, seed.at(1))
	seed.issue("ACME-5", nil, seed.at(2))

	seed.issue("ACME-3", new("ACME-1"), seed.at(130))
	seed.issue("ACME-4", nil, seed.at(3))
	seed.exec("block ACME-1", `insert into issue_links (issue_key, kind, target_key, created_at) values ('ACME-4', 'blocked_by', 'ACME-1', $1)`, seed.at(128))
	plan, _ := seed.document("ACME-1", "plan-md", seed.at(126))
	seed.indexedBlockLinks(plan, 1, seed.at(60), "The plan of dispatch://ACME-1.\n")

	wide, wideRefKey := seed.document("", "wide-md", seed.at(4))
	for block := range 25 {
		seed.oldBlockLink(wide, wideRefKey, "w"+strconv.Itoa(block), "A wide block.", "ACME-1", seed.at(120-4*block))
	}
	gone, goneRefKey := seed.document("", "gone-md", seed.at(5))
	seed.exec("cite from a block no version holds", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
		values ($1::uuid, 'b1', $2, 'issue', 'ACME-1', 'mentions', 1, $3)`, gone, goneRefKey+"#b1", seed.at(115))
	seed.mention("future", "x#y", "ACME-1", seed.at(114))

	reserved := seed.comment("ACME-2", nil, seed.at(111))
	seed.mention("comment", reserved, "ACME-1", seed.at(111))
	reserveForAuthor(t, seed.tx, "comment", reserved)

	parted := seed.ask("ACME-2", seed.at(6))
	seed.itemBlockLink(ItemAsk, parted, "b1", 0, "ACME-1", seed.at(110))
	seed.itemBlockLink(ItemAsk, parted, "b2", 1, "ACME-1", seed.at(110))

	ownMessage := seed.message("ACME-1", seed.at(7))
	seed.itemBlockLink(ItemMessage, ownMessage, "b1", 0, "ACME-1", seed.at(109))
	ownComment := seed.comment("ACME-1", nil, seed.at(8))
	seed.itemBlockLink(ItemComment, ownComment, "b1", 0, "ACME-1", seed.at(108))
	ownAsk := seed.ask("ACME-1", seed.at(9))
	seed.itemBlockLink(ItemAsk, ownAsk, "b1", 0, "ACME-1", seed.at(107))

	first, firstRefKey := seed.document("", "first-md", seed.at(10))
	second, secondRefKey := seed.document("", "second-md", seed.at(11))
	for block := range 3 {
		seed.oldBlockLink(first, firstRefKey, "b"+strconv.Itoa(block+1), "First's block.", "ACME-1", seed.at(101+2*block))
		seed.oldBlockLink(second, secondRefKey, "b"+strconv.Itoa(block+1), "Second's block.", "ACME-1", seed.at(102+2*block))
	}
	tie := seed.comment("ACME-5", nil, seed.at(12))
	seed.itemBlockLink(ItemComment, tie, "b1", 0, "ACME-1", seed.at(105))

	otherMessage := seed.message("ACME-2", seed.at(13))
	seed.itemBlockLink(ItemMessage, otherMessage, "b1", 0, "ACME-1", seed.at(100))

	for number := range 10 {
		at := seed.at(20 + 8*number)
		comment := seed.comment("ACME-2", nil, at)
		seed.itemBlockLink(ItemComment, comment, "b1", 0, "ACME-1", at)
		seed.mention("comment", comment, "ACME-1", at)
	}
	for number := range referencedByFootnoteDocuments {
		at := seed.at(14 + 4*number)
		document, _ := seed.document("", "note-"+strconv.Itoa(number+1)+"-md", at)
		seed.indexedBlockLinks(document, 1, at, "Cites dispatch://ACME-1 with a note[^1].\n", "[^1]: The note.\n")
		seed.mention("artifact", document, "ACME-1", at)
	}
	mentioning, _ := seed.document("", "mentioning-md", seed.at(50))
	seed.exec("cite ACME-1 in the mentioning document's text", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, excerpt_block_id, excerpt_text, excerpt_version)
		values ('artifact', $1, 'issue', 'ACME-1', 'mentions', $2, 'b1', 'Its own note[^2] cites dispatch://ACME-1.', 1)`, mentioning, seed.at(50))

	var footnoted int
	if err := seed.tx.QueryRow(seed.ctx, `
		select count(*) from document_blocks d join block_refs r on r.from_node = d.node_id
		where r.to_kind = 'issue' and r.to_id = 'ACME-1' and strpos(d.excerpt, '[^') > 0`).Scan(&footnoted); err != nil {
		t.Fatalf("count the footnoted blocks: %v", err)
	}
	if footnoted != referencedByFootnoteDocuments {
		t.Fatalf("%d blocks citing ACME-1 hold an excerpt that calls a footnote; the seed wrote %d", footnoted, referencedByFootnoteDocuments)
	}
	seed.commit()
	return referencedByFixture{database: database, issue: "ACME-1"}
}

// referencedBySeed writes a seed's rows in one transaction.
type referencedBySeed struct {
	t   *testing.T
	ctx context.Context
	tx  pgx.Tx
}

func beginReferencedBySeed(t *testing.T, database *store.Store) *referencedBySeed {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	return &referencedBySeed{t: t, ctx: ctx, tx: tx}
}

func (s *referencedBySeed) at(minute int) time.Time {
	return referencedByEpoch.Add(time.Duration(minute) * time.Minute)
}

func (s *referencedBySeed) exec(what, statement string, args ...any) {
	s.t.Helper()
	if _, err := s.tx.Exec(s.ctx, statement, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *referencedBySeed) scan(what, statement string, args ...any) string {
	s.t.Helper()
	var id string
	if err := s.tx.QueryRow(s.ctx, statement, args...).Scan(&id); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
	return id
}

func (s *referencedBySeed) commit() {
	s.t.Helper()
	if err := s.tx.Commit(s.ctx); err != nil {
		s.t.Fatalf("commit the seed: %v", err)
	}
}

func (s *referencedBySeed) project(key string) {
	s.t.Helper()
	s.exec("create project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
}

// issue writes issue key of project ACME, under parent when it names one, made at at, which is
// when its child_of edge stands.
func (s *referencedBySeed) issue(key string, parent *string, at time.Time) {
	s.t.Helper()
	number, _ := strconv.Atoi(strings.TrimPrefix(key, "ACME-"))
	s.exec("create "+key, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank, created_at, updated_at)
		values ($1, 'ACME', $2, 'Issue '||$1, $3, '{"kind":"user","id":"alice"}', 'U', $4, $4)`, key, number, parent, at)
}

// document writes a document of issue, or of project ACME where issue is "", made at at, which is
// when its attached_to edge stands, and answers its uuid and ref_key.
func (s *referencedBySeed) document(issue, slug string, at time.Time) (string, string) {
	s.t.Helper()
	var id, refKey string
	if err := s.tx.QueryRow(s.ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
		values (nullif($1, ''), 'ACME', $2, $2, 'doc', '{"kind":"user","id":"alice"}', $3)
		returning id::text, ref_key`, issue, slug, at).Scan(&id, &refKey); err != nil {
		s.t.Fatalf("create document %s: %v", slug, err)
	}
	return id, refKey
}

// indexedBlockLinks indexes version of the document whose uuid is document, at at, with a block
// for each of paragraphs, b1 on, as the block index writes it: the blocks' nodes and rows, each
// link its block holds as a block_refs row naming that node and a tuple of the store, at at.
func (s *referencedBySeed) indexedBlockLinks(document string, version int, at time.Time, paragraphs ...string) {
	s.t.Helper()
	markdown := strings.Join(paragraphs, "\n")
	var blocks []model.ArtifactBlock
	from := 0
	for index, paragraph := range paragraphs {
		blocks = append(blocks, model.ArtifactBlock{ID: "b" + strconv.Itoa(index+1), Type: "paragraph", From: from, To: from + len(paragraph)})
		from += len(paragraph) + 1
	}
	located := text.ExtractAt(markdown, referencedByOrigins)
	_, won, write, err := IndexBlocks(s.ctx, s.tx, document, version, at, markdown, blocks, located, nil, referencedByOrigins)
	if err != nil || !won {
		s.t.Fatalf("index version %d of %s (won %v): %v", version, document, won, err)
	}
	if err := graphstore.Caused(s.ctx, s.tx, write, graphstore.NoEvent); err != nil {
		s.t.Fatalf("append what version %d of %s stated: %v", version, document, err)
	}
}

// oldBlockLink writes block blockID of a document, current, and its link to issue at at as a
// release before the store wrote it: a block_refs row that names no node, which graph_edges'
// block_refs arm answers.
func (s *referencedBySeed) oldBlockLink(document, refKey, blockID, excerpt, issue string, at time.Time) {
	s.t.Helper()
	s.exec("index block "+blockID+" of "+refKey, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
		values ($1::uuid, $2, $3, 'paragraph', 'sha', $4, 1, $5, $5)
		on conflict do nothing`, document, blockID, refKey+"#"+blockID, excerpt, at)
	s.exec("cite "+issue+" from block "+blockID+" of "+refKey, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, created_at)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', 1, $5)`, document, blockID, refKey+"#"+blockID, issue, at)
}

// mention writes a mention of issue in the text of the node fromKind fromID, at at.
func (s *referencedBySeed) mention(fromKind, fromID, issue string, at time.Time) {
	s.t.Helper()
	s.exec("cite "+issue+" from "+fromKind+" "+fromID, `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ($1, $2, 'issue', $3, 'mentions', $4)`,
		fromKind, fromID, issue, at)
}

func (s *referencedBySeed) comment(issue string, artifact *string, at time.Time) string {
	s.t.Helper()
	return s.scan("create a comment of "+issue, `
		insert into comments (issue_key, artifact_id, author, body, created_at)
		values ($1, $2::uuid, '{"kind":"user","id":"alice"}', 'A comment.', $3) returning id::text`, issue, artifact, at)
}

func (s *referencedBySeed) message(issue string, at time.Time) string {
	s.t.Helper()
	return s.scan("create a message of "+issue, `
		insert into messages (issue_key, author, body, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'A message.', $2) returning id::text`, issue, at)
}

func (s *referencedBySeed) ask(issue string, at time.Time) string {
	s.t.Helper()
	return s.scan("create an ask of "+issue, `
		insert into asks (issue_key, author, question, created_at)
		values ($1, '{"kind":"user","id":"alice"}', 'Which?', $2) returning id::text`, issue, at)
}

// itemBlockLink writes block blockID of the item, current at position, and its link to issue at
// at, as graph_edges' arm over the item's block links answers it.
func (s *referencedBySeed) itemBlockLink(kind ItemKind, item, blockID string, position int, issue string, at time.Time) {
	s.t.Helper()
	tables, _ := kind.tables()
	node := string(kind) + "/" + item + "#" + blockID
	switch kind {
	case ItemMessage:
		s.exec("index block "+node, `
			insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'A block.', $5, $5)`, item, blockID, node, position, at)
	default:
		s.exec("index block "+node, `
			insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_revision, changed_at)
			values ($1::uuid, $2, $3, $4, 'paragraph', 'sha', 'A block.', $5, 1, $5)`, item, blockID, node, position, at)
	}
	s.exec("cite "+issue+" from "+node, `
		insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind, created_at)
		values ($1::uuid, $2, $3, 'issue', $4, 'mentions', $5)`, item, blockID, node, issue, at)
}
