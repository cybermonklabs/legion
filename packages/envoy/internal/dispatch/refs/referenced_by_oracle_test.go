package refs

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type referencedByAnswer struct {
	list      referencedByList
	excerpted []Edge
	count     int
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
	listedBlocks := []string{}
	var throughs []edgeRow
	for _, edge := range before {
		if edge.Node.Kind == BlockNodeKind {
			listedBlocks = append(listedBlocks, edge.Node.ID)
		}
		parts[[2]string{edge.Node.Kind, edge.Node.ID}] = edge.Node
		if parent := edge.Node.Parent; parent != nil {
			through := referencedByThrough(parent.Kind, parent.ID)
			throughs = append(throughs, edgeRow{otherKind: through[0], otherID: through[1]})
		}
		if edge.Node.IssueKey != nil {
			throughs = append(throughs, edgeRow{otherKind: graphstore.KindIssue, otherID: *edge.Node.IssueKey})
		}
	}
	observation := newReferencedByRiskObservation(t, reader, query, before, throughs)
	taken := referencedByResolved(t, tx, recordedReader(t, tx, privateAuthor), throughs, observation, "author-before-removal")
	observation.taken("taken-before-subtraction", taken)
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
	if _, err := tx.Exec(ctx, referencedByFirstHolders, listedBlocks); err != nil {
		t.Fatalf("leave each address its first block row: %v", err)
	}
	observation.fixture(ctx, tx)
	resolvedAfter := referencedByResolved(t, tx, who, throughs, observation, "reader-after-removal")
	for key := range resolvedAfter {
		delete(taken, key)
	}
	observation.taken("taken-after-subtraction", taken)
	riskEvidence := readR3RiskBlockParentEvidence(ctx, t, tx, who, query, throughs)
	whole := referencedByOracleWithout(t, tx, who, query, parts, taken, riskEvidence)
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
	answer := referencedByAnswer{list: list, excerpted: excerpted, count: len(list.edges)}
	if max > 0 {
		answer.footnotes = oracleFootnoteDocuments(t, tx, who, query.Issue, max)
	}
	return answer
}

func referencedByResolved(t *testing.T, q store.Queryer, who model.Actor, rows []edgeRow, observation *referencedByRiskObservation, stage string) map[[2]string]bool {
	t.Helper()
	nodes, err := resolveNodes(context.Background(), q, who, false, allScopes, rows)
	if err != nil {
		t.Fatalf("resolve the items the rows are read through as %s: %v", who.ID, err)
	}
	observation.resolved(stage, who, rows, nodes)
	resolved := map[[2]string]bool{}
	for key := range nodes {
		resolved[key] = true
	}
	return resolved
}

const referencedByFirstHolders = `
	update document_blocks d set node_id = d.node_id || '~'
	from (
		select held.artifact_id, held.block_id,
		       row_number() over (partition by held.node_id
		                          order by coalesce(held.node_address, held.node_id) = held.node_id desc, held.artifact_id, held.block_id) as place
		from document_blocks held
		where not exists (select 1 from artifact_deletions deleted where deleted.artifact_id = held.artifact_id)
			and (held.node_id = any($1::text[]) or not exists (
				select 1 from graph_tuples placed where placed.kind = 'part_of' and placed.to_kind = 'block' and placed.to_id = held.node_id
					and (placed.from_kind in ('risk', 'lens') or placed.from_id like 'lens/%')))
	) ranked
	where ranked.artifact_id = d.artifact_id and ranked.block_id = d.block_id and ranked.place > 1`

func requireR3(t *testing.T, ctx context.Context, pool *store.Pool, reader referencedByReader, query ReferencedByQuery, size, max int, want referencedByAnswer) {
	t.Helper()
	count, err := ReferencedByCount(ctx, pool, reader.actor(), query)
	if err != nil {
		t.Fatalf("count the list: %v", err)
	}
	if count != want.count {
		t.Errorf("the count is %d; R3's list for %s holds %d: %s", count, reader.name, want.count, edgeNames(want.list.edges))
	}
	footnotes, err := ReferencedByFootnoteDocuments(ctx, pool, reader.actor(), query, max)
	if err != nil {
		t.Fatalf("read the footnote documents: %v", err)
	}
	if !slices.Equal(footnotes, want.footnotes) {
		t.Errorf("the footnote documents are %v; R3's for %s are %v", footnotes, reader.name, want.footnotes)
	}
	joined, pages := joinPages(t, ctx, pool, reader.actor(), query, size)
	if err := SetPageMentionExcerpts(ctx, pool, reader.actor(), query, joined); err != nil {
		t.Fatalf("read the stored excerpts of the joined pages: %v", err)
	}
	requireJoinedPages(t, joined, pages, size, referencedByList{edges: want.excerpted, sources: want.list.sources})
}
