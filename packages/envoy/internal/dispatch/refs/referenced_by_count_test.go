package refs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// The count of each surface's list, for each reader, is the number of rows its pages hold
// joined, which is the number of rows of the surface's list of the whole read, and it is one
// statement, which reads no node. Each surface, each reader of referencedByFirstReaders (alice, a
// proven session whose list does not name PRIV, and bob whose viewer reads every row) and a read
// of every kind the page draws, of fewer edge kinds, of no depends_on, of fewer node kinds and of
// no node kind an ask, a comment, a message or a block of one resolves to (referencedByCountDrawn)
// are counted over the main seed (newReferencedByFixture), less the rows of the nodes reserved for
// alice for every other reader. TestReferencedByCountOfTheOtherReadersIsTheRowsItsPagesHold counts
// the same seed for referencedByOtherReaders, and
// TestReferencedByCountOfEveryArmAndOfRowsANodeReadDecidesIsTheRowsItsPagesHold the arms' seed and
// the rows a node read decides alike.
func TestReferencedByCountIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newReferencedByFixture(t, false)
	requireCountsAreTheRowsTheirPagesHold(t, referencedByFirstReaders, referencedByCountSeed{"main", fixture.database, fixture.issue, fixture.items})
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
	t.Run("a test for each kind the registry resolves that writes a link to an issue", func(t *testing.T) {
		var linksAnIssue []string
		for _, arm := range backlinkArms["issue"] {
			if len(arm.storedFrom) > 0 {
				linksAnIssue = append(linksAnIssue, arm.storedFrom...)
			} else {
				linksAnIssue = append(linksAnIssue, arm.fromKind)
			}
		}
		for _, kind := range nodeKinds {
			if _, err := sourceRead(kind, ""); err == nil {
				linksAnIssue = append(linksAnIssue, kind, blockKindAt(kind))
			}
		}
		writesNoLink := slices.DeleteFunc(slices.Clone(nodeKinds), func(kind string) bool { return slices.Contains(linksAnIssue, kind) })
		want := slices.DeleteFunc(slices.Clone(nodeKinds), func(kind string) bool { return slices.Contains(writesNoLink, kind) })
		if tested := registryKinds(func(entry nodeKind) bool { return entry.countTest != nil }); !slices.Equal(tested, want) {
			t.Errorf("the count tests that a source resolves to a node for the kinds %v; want %v, the kinds nodeRegistry resolves but %v, "+
				"which no arm of backlinkArms[\"issue\"] and no source sourceRead reads writes: give each of them the test of its loader (withCountTest)",
				tested, want, writesNoLink)
		}
	})
}

// The count of each surface's list is the rows its pages hold, as
// TestReferencedByCountIsTheRowsItsPagesHold holds it for its readers, for each reader of
// referencedByOtherReaders (bob, a proven session whose list names PRIV, and alice whose viewer
// reads every row) and each read of referencedByCountDrawn, over the same seed
// (newReferencedByFixture).
func TestReferencedByCountOfTheOtherReadersIsTheRowsItsPagesHold(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, false)
	requireCountsAreTheRowsTheirPagesHold(t, referencedByOtherReaders, referencedByCountSeed{"main", fixture.database, fixture.issue, fixture.items})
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
	requireCountsAreTheRowsTheirPagesHold(t, referencedByReaders,
		referencedByCountSeed{"every arm", armsFixture.database, armsFixture.issue, nil},
		referencedByCountSeed{"rows a node read decides", countFixture.database, countFixture.issue, nil})
	t.Run("the count seed's sources that resolve to no node", func(t *testing.T) {
		rows, err := readEdgeRows(ctx, countFixture.database.Pool, referencedByAllBob.actor(), Query{Direction: "in", Kind: "issue", ID: countFixture.issue})
		if err != nil {
			t.Fatalf("read the statement's rows: %v", err)
		}
		edges, err := Edges(ctx, countFixture.database.Pool, recordedReader(t, countFixture.database.Pool, privateReader), Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: countFixture.issue})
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
	items    []referencedByItem
}

func requireCountsAreTheRowsTheirPagesHold(t *testing.T, readers []referencedByReader, seeds ...referencedByCountSeed) {
	t.Helper()
	for _, seed := range seeds {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			for _, reader := range readers {
				for _, kinds := range referencedByCountDrawn {
					t.Run(seed.name+"/"+string(surface)+"/"+reader.name+"/"+kinds.name, func(t *testing.T) {
						query := kinds.query(referencedByQueryFor(seed.issue, surface, reader))
						requireCountIsTheRowsItsPagesHold(t, seed.database, reader.who, query, referencedByR3(t, seed.database.Pool, reader, query, 0, seed.items...).list)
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
			query.EdgeKinds = drawnKinds(ReferencedByEdgeKinds, referencedByDrawnEdgeKinds, "child_of", "attached_to")
			return query
		}},
		noDependsOnDrawn,
		{"fewer node kinds", func(query ReferencedByQuery) ReferencedByQuery {
			query.NodeKinds = drawnKinds(ReferencedByNodeKinds, referencedByDrawnNodeKinds, "block", "comment")
			return query
		}},
		{"no node kind of an item", func(query ReferencedByQuery) ReferencedByQuery {
			query.NodeKinds = drawnKinds(ReferencedByNodeKinds, referencedByDrawnNodeKinds, "ask", "comment", "message", "block")
			return query
		}},
	}
)

func withoutDependsOn(query ReferencedByQuery) ReferencedByQuery {
	query.EdgeKinds = drawnKinds(ReferencedByEdgeKinds, referencedByDrawnEdgeKinds, "depends_on")
	return query
}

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
