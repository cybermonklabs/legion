package refs

import (
	"context"
	"reflect"
	"testing"
)

// TestReferencedByPagesOfManyTextsJoinToTheWholeList reads an issue that more texts link to than a page looks
// for: the newest are the issue's own or of a private project, many have one time, and one document and two
// asks have links that are far apart. Each reader's pages join to the list that one page of every row holds,
// and the count is its length. A first page reads few of the links.
func TestReferencedByPagesOfManyTextsJoinToTheWholeList(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByFixture(t, true)
	ctx := context.Background()
	pool := fixture.database.Pool
	seedInOneTransaction(t, ctx, pool, "many texts", []struct{ what, statement string }{
		{"the comments", `insert into comments (id, issue_key, author, body, created_at)
			select ('f' || lpad(side::text, 7, '0') || '-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, key, '` + decodableAuthor + `', 'many',
			       '2026-01-01T00:00:00Z'::timestamptz + minutes * interval '1 minute' - (n / 4) * interval '3 minutes'
			from (values (1, 'ACME-2', 200), (2, 'PRIV-2', 3000), (3, 'ACME-1', 4000)) source (side, key, minutes), generate_series(1, 120) n`},
		{"the documents", `insert into artifacts (id, project_key, slug, name, kind, created_by)
			select ('f0000009-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'ACME', 'many-' || n, 'many', 'doc', '` + decodableAuthor + `' from generate_series(1, 3) n`},
		{"their blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b' || n, a.ref_key || '#b' || n, 'paragraph', 'sha', 'A block.', 1, now() from artifacts a, generate_series(1, 30) n where a.name = 'many'`},
		{"two asks in them", `insert into asks (id, artifact_id, author, question, block_id, block_artifact_id)
			select ('f0000008-0000-4000-8000-' || right(a.id::text, 12))::uuid, a.id, '` + decodableAuthor + `', 'shaped?', 'b1', a.id from artifacts a where a.name = 'many' and a.slug <> 'many-1'`},
		{"the links", `insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_version, created_at)
			select 'comment', c.id, '', 'mentions', 'issue', 'ACME-1', null::integer, c.created_at from comments c where c.body = 'many'
			union all
			select 'artifact', b.artifact_id, b.block_id, 'mentions', 'issue', 'ACME-1', 1,
			       '2026-01-01T00:00:00Z'::timestamptz + case b.block_id when 'b2' then interval '1 year' else interval '1 minute' end
			from document_blocks b join artifacts a on a.id = b.artifact_id where a.slug = 'many-1'
			union all
			select 'artifact', k.artifact_id, 'b1', 'shaped', 'issue', 'ACME-1', 1, '2026-01-01T00:00:00Z'::timestamptz + case right(k.id::text, 1) when '2' then interval '1 year' else interval '1 minute' end
			from asks k where k.question = 'shaped?'
			union all
			select 'ask', k.id, '', 'mentions', 'issue', 'ACME-1', null, '2026-01-01T00:00:00Z'::timestamptz + case right(k.id::text, 1) when '2' then interval '2 minutes' else interval '1 year' end
			from asks k where k.question = 'shaped?'`},
	})
	lengths := map[int]bool{}
	for _, reader := range append(append([]referencedByReader{}, referencedByFirstReaders...), referencedByOtherReaders...) {
		for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
			query := referencedByQueryFor(fixture.issue, surface, reader)
			whole, err := ReferencedByRows(ctx, pool, reader.who, query, 0, 2*referencedByMostChecks)
			if err != nil || whole.More {
				t.Fatalf("%s on the %s: read every row in one page: %v (more: %t)", reader.name, surface, err, whole.More)
			}
			lengths[len(whole.Edges)] = true
			if count, err := ReferencedByCount(ctx, pool, reader.who, query); err != nil || count != len(whole.Edges) {
				t.Errorf("%s on the %s: the count is %d (%v) of %d rows", reader.name, surface, count, err, len(whole.Edges))
			}
			for _, size := range []int{7, 20} {
				if joined, _ := joinPages(t, ctx, pool, reader.who, query, size); !reflect.DeepEqual(joined, whole.Edges) {
					t.Errorf("%s on the %s: the pages of %d join to\n  %s\nthe list is\n  %s%s", reader.name, surface, size, edgeNames(joined), edgeNames(whole.Edges), firstDifferingRow(joined, whole.Edges))
				}
			}
			statement, args, err := newestCandidatesStatement(query.reading(reader.who), query, 21+referencedByFirstChecks)
			if err != nil {
				t.Fatal(err)
			}
			if candidates, placeable, err := readNewestCandidates(ctx, pool, statement, args); err != nil || placeable < 21 || len(candidates) > 250 {
				t.Errorf("%s on the %s: a first page reads %d links and can place %d (%v), want at most 250 of %d and at least 21",
					reader.name, surface, len(candidates), placeable, err, len(whole.Edges))
			}
		}
	}
	if len(lengths) < 3 {
		t.Errorf("the lists of all readers have the lengths %v, so they tell few readers apart", lengths)
	}
}
