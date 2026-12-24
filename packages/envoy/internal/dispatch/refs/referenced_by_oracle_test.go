package refs

import (
	"context"
	"reflect"
	"slices"
	"testing"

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
	var names []string
	for _, item := range items {
		if !item.hidden(reader) {
			continue
		}
		names = append(names, item.names...)
		for _, removal := range item.removal {
			if _, err := tx.Exec(ctx, removal.sql, removal.args...); err != nil {
				t.Fatalf("take %s away for %s: %v\n%s", item.name, reader.name, err, removal.sql)
			}
		}
	}
	if _, err := tx.Exec(ctx, referencedByFirstHolders); err != nil {
		t.Fatalf("leave each address its first block row: %v", err)
	}
	whole := referencedByOracleWithout(t, tx, reader.who, query, names)
	list := referencedByList{edges: []Edge{}, named: whole.named}
	for at, edge := range whole.edges {
		if !slices.ContainsFunc(list.edges, func(kept Edge) bool { return reflect.DeepEqual(kept, edge) }) {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, whole.sources[at])
		}
	}
	excerpted := slices.Clone(list.edges)
	if err := SetDocumentMentionExcerpts(ctx, tx, reader.who, Query{Origins: query.Origins, Direction: "in", Kind: "issue", ID: query.Issue}, excerpted); err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", query.Issue, err)
	}
	answer := referencedByAnswer{list: list, excerpted: excerpted, count: len(list.edges)}
	if max > 0 {
		answer.footnotes = oracleFootnoteDocuments(t, tx, reader.who, query.Issue, max)
	}
	return answer
}

const referencedByFirstHolders = `
	update document_blocks d set node_id = d.node_id || '~'
	from (
		select held.artifact_id, held.block_id,
		       row_number() over (partition by held.node_id
		                          order by coalesce(held.node_address, held.node_id) = held.node_id desc, held.artifact_id, held.block_id) as place
		from document_blocks held
		where not exists (select 1 from artifact_deletions deleted where deleted.artifact_id = held.artifact_id)
	) ranked
	where ranked.artifact_id = d.artifact_id and ranked.block_id = d.block_id and ranked.place > 1`

func requireR3(t *testing.T, ctx context.Context, pool *store.Pool, reader referencedByReader, query ReferencedByQuery, size, max int, want referencedByAnswer) {
	t.Helper()
	count, err := ReferencedByCount(ctx, pool, reader.who, query)
	if err != nil {
		t.Fatalf("count the list: %v", err)
	}
	if count != want.count {
		t.Errorf("the count is %d; R3's list for %s holds %d: %s", count, reader.name, want.count, edgeNames(want.list.edges))
	}
	footnotes, err := ReferencedByFootnoteDocuments(ctx, pool, reader.who, query, max)
	if err != nil {
		t.Fatalf("read the footnote documents: %v", err)
	}
	if !slices.Equal(footnotes, want.footnotes) {
		t.Errorf("the footnote documents are %v; R3's for %s are %v", footnotes, reader.name, want.footnotes)
	}
	joined, pages := joinPages(t, ctx, pool, reader.who, query, size)
	if err := SetPageMentionExcerpts(ctx, pool, reader.who, query, joined); err != nil {
		t.Fatalf("read the stored excerpts of the joined pages: %v", err)
	}
	requireJoinedPages(t, joined, pages, size, referencedByList{edges: want.excerpted, sources: want.list.sources, named: want.list.named})
}
