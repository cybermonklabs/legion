//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var tupleArmAlias = regexp.MustCompile(`^tuple(?:_\d+)?$`)

const currentInIndex = "graph_tuples_current_in"

// If this test fails because it is brittle, delete it.
func TestTheEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex(t *testing.T) {
	t.Parallel()
	seed := seedLinkedIntoIssue(t, 40, 500)
	t.Run("TheReferencesInStatementLeavesTheIssuesOwnNodesOutByAHashedRead", func(t *testing.T) {
		checkReferencesInStatementLeavesTheIssuesOwnNodesOutByAHashedRead(t, seed)
	})
	t.Run("TheEdgeReadIntoANodeOfEveryKind", func(t *testing.T) {
		checkEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex(t, seed)
	})
	t.Run("TheReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin", func(t *testing.T) {
		checkReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin(t, seed)
	})
}

func checkEdgeReadIntoANodeOfEveryKindReadsTheTupleLogThroughItsInDirectionIndex(t *testing.T, seed linkedIntoIssue) {
	t.Helper()
	ctx := context.Background()
	var document, slug, block string
	if err := seed.served.Pool.QueryRow(ctx, `
		select a.ref_key, a.slug,
		       (select min(d.node_id) from document_blocks d
		        where d.artifact_id = a.id and exists (select 1 from block_refs r where r.to_kind = 'block' and r.to_id = d.node_id))
		from artifacts a
		where a.issue_key = $1 and exists (
			select 1 from document_blocks d join block_refs r on r.to_kind = 'block' and r.to_id = d.node_id
			where d.artifact_id = a.id)
		order by a.ref_key limit 1`, seed.key).Scan(&document, &slug, &block); err != nil {
		t.Fatalf("read a document of %s that blocks link into, and one of those blocks: %v", seed.key, err)
	}

	type edgeRead struct {
		name      string
		statement explaintest.Statement
		filled    bool
	}
	held := map[string]string{"artifact": document, "block": block, "issue": seed.key}
	absent := uuid.NewString()
	var reads []edgeRead
	var resolved, unresolved []string
	recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		for _, kind := range refs.VisibilityKinds() {
			node := "the seed's " + kind + " " + held[kind]
			id := held[kind]
			if id == "" {
				id, node = absent, "the "+kind+" "+absent+" that the seed does not hold"
			}
			sent := len(recorded.Sent)
			if _, err := refs.Edges(ctx, recorded, who, refs.Query{Direction: "in", Kind: kind, ID: id}); err != nil {
				t.Fatalf("read the edges into %s: %v", node, err)
			}
			var statements []explaintest.Statement
			for _, statement := range recorded.Sent[sent:] {
				if strings.HasPrefix(statement.SQL, "select "+refs.EdgesTag) {
					statements = append(statements, statement)
				}
			}
			switch len(statements) {
			case 0:
				unresolved = append(unresolved, kind)
			case 1:
				resolved = append(resolved, kind)
				reads = append(reads, edgeRead{"readEdgeRows' statement as Edges sends it for the in read of " + node, statements[0], kind == "artifact"})
			default:
				t.Fatalf("refs.Edges sent %d statements opening with select and then refs.EdgesTag for the in read of %s, want one", len(statements), node)
			}
		}
	})
	if counted := refstest.BacklinkKinds(); !slices.Equal(resolved, counted) {
		t.Fatalf("readEdgeRows sends a statement for the in read of a node of the kinds %v and none for %v, and the kinds the graph counts links into are %v (refstest.BacklinkKinds): a kind's in read is not held to %s here",
			resolved, unresolved, counted, currentInIndex)
	}
	t.Logf("readEdgeRows reads into a node of %d kinds, %v, and sends no statement for %v", len(resolved), resolved, unresolved)

	query, _, _, err := graph.ReferencesQueryForForTest("dispatch://"+seed.key+"/artifact/"+slug, "", "", text.Origins{})
	if err != nil {
		t.Fatalf("build the Query of GET /api/v1/references?to= for %s: %v", document, err)
	}
	if query.Direction != "in" || query.Kind != "artifact" || query.ID != document {
		t.Fatalf("the Query of GET /api/v1/references?to= for %s is %+v, want the in read of the artifact %s", document, query, document)
	}
	route := recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Edges(ctx, recorded, who, query); err != nil {
			t.Fatalf("read the edges into %s: %v", document, err)
		}
	})
	referencedBy := recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.ReferencedBy(ctx, recorded, who, document, text.Origins{}); err != nil {
			t.Fatalf("read what references %s: %v", document, err)
		}
	})
	reads = append(reads,
		edgeRead{"readEdgeRows' statement as GET /api/v1/references?to= sends it for the seed's artifact " + document, route.Holding(t, "select "+refs.EdgesTag), true},
		edgeRead{"readEdgeRows' statement as ReferencedBy sends it for the seed's artifact " + document, referencedBy.Holding(t, "select "+refs.EdgesTag), false})

	testwait.Until(t, "every page of graph_tuples all-visible", func() (string, bool) {
		if _, err := seed.served.Pool.Exec(ctx, `vacuum graph_tuples`); err != nil {
			t.Fatalf("vacuum graph_tuples: %v", err)
		}
		var pages, visible int
		if err := seed.served.Pool.QueryRow(ctx, `select relpages, relallvisible from pg_class where oid = 'graph_tuples'::regclass`).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of graph_tuples: %v", err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
	})

	keys := explaintest.NewIndexKeys(seed.served.Pool)
	for _, read := range reads {
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, seed.served.Pool, read.statement, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			var keyed int
			var walked float64
			var scans, unjudged, unkeyed, fetching, sorted []string
			for at, node := range nodes {
				if node.Relation != "graph_tuples" {
					continue
				}
				if !tupleArmAlias.MatchString(node.Alias) {
					unjudged = append(unjudged, node.Alias+": "+indexRead(node))
					continue
				}
				scans = append(scans, fmt.Sprintf("%s, %g rows in %g loops, %g heap fetches", node, node.Rows, node.Loops, node.HeapFetches))
				if (node.Type == "Index Scan" || node.Type == "Index Only Scan") && node.Index == currentInIndex &&
					explaintest.CondNamesFirstKey(node.IndexCond, keys.FirstKey(t, currentInIndex)) &&
					explaintest.CondNamesFirstKey(node.IndexCond, "to_id") {
					keyed++
					walked += node.Rows * node.Loops
					if node.Type != "Index Only Scan" || node.HeapFetches != 0 {
						fetching = append(fetching, fmt.Sprintf("  %s: %s, %g heap fetches", node.Alias, node, node.HeapFetches))
					}
					switch sorts, picked := sortsBelowThePick(nodes, at); {
					case !picked:
						sorted = append(sorted, "  "+node.Alias+": no Unique stands over it")
					case len(sorts) > 0:
						sorted = append(sorted, "  "+node.Alias+": "+strings.Join(sorts, " over ")+" between it and the Unique over it")
					}
					continue
				}
				described := []string{indexRead(node)}
				for _, under := range explaintest.Subtree(nodes, at) {
					if nodes[under].Type == "Bitmap Index Scan" {
						described = append(described, indexRead(nodes[under]))
					}
				}
				unkeyed = append(unkeyed, "  "+node.Alias+": "+strings.Join(described, "; "))
			}
			t.Logf("under %s, %s reads graph_tuples %d times in the view's tuple arms, %d of them through %s by to_kind and to_id: %s; and %d times elsewhere, unjudged: %s",
				mode, read.name, len(scans), keyed, currentInIndex, strings.Join(scans, "; "), len(unjudged), strings.Join(unjudged, "; "))
			if len(scans) == 0 {
				t.Errorf("under %s, %s holds no scan of graph_tuples in the view's tuple arms (alias tuple)", mode, read.name)
			}
			if read.filled && keyed > 0 && walked == 0 {
				t.Errorf("under %s, %s reads no tuple through %s in the view's tuple arms, so it reads an empty range of it, which says nothing of the index a read of the document's tuples takes",
					mode, read.name, currentInIndex)
			}
			if len(unkeyed) > 0 {
				t.Errorf("under %s, %s reads graph_tuples in the view's tuple arms otherwise than through %s by to_kind and to_id:\n%s",
					mode, read.name, currentInIndex, strings.Join(unkeyed, "\n"))
			}
			if len(fetching) > 0 {
				t.Errorf("under %s, %s reads graph_tuples through %s otherwise than by an Index Only Scan that fetches no row from the table, every page of it all-visible:\n%s",
					mode, read.name, currentInIndex, strings.Join(fetching, "\n"))
			}
			if len(sorted) > 0 {
				t.Errorf("under %s, %s sorts what it reads through %s before the tuple arm picks the newest tuple of each relation:\n%s",
					mode, read.name, currentInIndex, strings.Join(sorted, "\n"))
			}
		}
	}
}

func sortsBelowThePick(nodes []explaintest.Node, at int) (sorts []string, picked bool) {
	for above := nodes[at].Parent; above >= 0; above = nodes[above].Parent {
		switch nodes[above].Type {
		case "Unique":
			return sorts, true
		case "Sort", "Incremental Sort":
			sorts = append(sorts, nodes[above].Type)
		}
	}
	return sorts, false
}
