package refs

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type referencedByAnswer struct {
	list      referencedByList
	excerpted []Edge
	footnotes []string
}

func referencedByR3(t *testing.T, pool *store.Pool, reader referencedByReader, query ReferencedByQuery, max int, items ...referencedByItem) referencedByAnswer {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read without what %s may not read: %v", reader.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	who := reader.actor()
	read := Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue}
	before, err := Edges(ctx, tx, who, read)
	if err != nil {
		t.Fatalf("read the whole list of %s before taking away what %s may not read: %v", query.Issue, reader.name, err)
	}
	parts := map[[2]string]model.GraphNode{}
	var throughs []edgeRow
	for _, edge := range before {
		parts[[2]string{edge.Node.Kind, edge.Node.ID}] = edge.Node
		if parent := edge.Node.Parent; parent != nil {
			through := referencedByThrough(parent.Kind, parent.ID)
			throughs = append(throughs, edgeRow{otherKind: through[0], otherID: through[1]})
		}
		if edge.Node.IssueKey != nil {
			throughs = append(throughs, edgeRow{otherKind: graphstore.KindIssue, otherID: *edge.Node.IssueKey})
		}
	}
	taken := referencedByResolved(t, tx, recordedReader(t, tx, privateAuthor), throughs)
	for _, item := range items {
		if !item.hidden(reader) {
			continue
		}
		for _, removal := range item.removal {
			if _, err := tx.Exec(ctx, removal.sql, removal.args...); err != nil {
				t.Fatalf("take %s away for %s: %v\n%s", item.name, reader.name, err, removal.sql)
			}
		}
	}
	for key := range referencedByResolved(t, tx, who, throughs) {
		delete(taken, key)
	}
	whole := referencedByOracleWithout(t, tx, who, query, parts, taken)
	list := referencedByList{edges: []Edge{}}
	for at, edge := range whole.edges {
		if !slices.ContainsFunc(list.edges, func(kept Edge) bool { return reflect.DeepEqual(kept, edge) }) {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, whole.sources[at])
		}
	}
	rows := map[string]int{}
	for _, source := range list.sources {
		rows[source.Key]++
	}
	for at := range list.sources {
		list.sources[at].Rows = rows[list.sources[at].Key]
	}
	excerpted := slices.Clone(list.edges)
	if err := SetDocumentMentionExcerpts(ctx, tx, who, read, excerpted); err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", query.Issue, err)
	}
	answer := referencedByAnswer{list: list, excerpted: excerpted}
	if max > 0 {
		answer.footnotes = oracleFootnoteDocuments(t, tx, who, query.Issue, max)
	}
	return answer
}

func referencedByResolved(t *testing.T, q store.Queryer, who model.Actor, rows []edgeRow) map[[2]string]bool {
	t.Helper()
	nodes, err := resolveNodes(context.Background(), q, who, false, allScopes, rows)
	if err != nil {
		t.Fatalf("resolve the items the rows are read through as %s: %v", who.ID, err)
	}
	resolved := map[[2]string]bool{}
	for key := range nodes {
		resolved[key] = true
	}
	return resolved
}
