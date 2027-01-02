//go:build testhooks

package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestTheReadsOfLinksKeepTheirIndexesUnderRowPolicies reads the links of an issue, and of a document, a comment, an ask and a
// message, as the tables' owner and as the role of requests, which the row policies hold. Both get the same answer, and no
// statement of the second reads a table whole, or without a column, that the owner's plan searches by. What a function that runs
// as the owner reads is judged once for each function, not here. Two columns are excepted, each of a table that is
// searched by its document: madeThereSQL compares the version in each row of a document's indexed versions, and linkSources
// compares the block in each question of a document, by a function that a policy does not let an index answer.
func TestTheReadsOfLinksKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	type node struct{ kind, in, out string }
	nodes := []node{{"issue", fixture.issue, fixture.issue}}
	for kind, named := range map[string]string{
		"artifact": `ref_key, id::text from artifacts`, "comment": `id::text, id::text from comments`, "ask": `id::text, id::text from asks`, "message": `id::text, id::text from comments`,
	} {
		one := node{kind: kind}
		if err := fixture.database.Pool.QueryRow(t.Context(), `select `+named+` order by 1 limit 1`).Scan(&one.in, &one.out); err != nil {
			t.Fatalf("name one %s: %v", kind, err)
		}
		nodes = append(nodes, one)
	}
	document := nodes[slices.IndexFunc(nodes, func(one node) bool { return one.kind == "artifact" })].out
	post := nodes[slices.IndexFunc(nodes, func(one node) bool { return one.kind == "message" })].in
	if _, err := fixture.database.Pool.Exec(t.Context(), `
		with excerpted as (
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'excerpted', ref_key || '#excerpted', 'paragraph', 's', 'An excerpt.', 1, now() from artifacts where id = $1::uuid
			returning artifact_id, block_id
		)
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
		select 'artifact', artifact_id, block_id, 'mentions', to_kind, to_id, now(), 1
		from excerpted cross join (values ('issue', $2), ('message', $3)) target (to_kind, to_id)`,
		document, fixture.issue, post); err != nil {
		t.Fatalf("mention the issue and a former message in a block of a document: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), fixture.database.Pool, "vacuum (analyze) text_links"); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, fixture.database)
	judged, sent := storetest.WithOwnRequestStatements(t.Context())
	everyProject := func(string) bool { return true }
	reader := referencedByBob
	who := reader.actor()
	query := referencedByQueryFor(fixture.issue, ReferencedByDetails, reader)
	reads := map[string]func(ctx context.Context, q *store.Pool) (any, error){
		"the page of Referenced by": func(ctx context.Context, q *store.Pool) (any, error) {
			return ReferencedByRows(ctx, q, who, query, 0, 50)
		},
		"the count of Referenced by": func(ctx context.Context, q *store.Pool) (any, error) {
			return ReferencedByCount(ctx, q, who, query)
		},
		"the documents of the footnotes": func(ctx context.Context, q *store.Pool) (any, error) {
			return ReferencedByFootnoteDocuments(ctx, q, who, query, 50)
		},
		"the references of an issue": func(ctx context.Context, q *store.Pool) (any, error) {
			return Closure(ctx, q, who, fixture.issue, referencedByOrigins)
		},
		"the summary of an issue's references": func(ctx context.Context, q *store.Pool) (any, error) {
			out, in, err := ClosureSummary(ctx, q, who, fixture.issue, everyProject, 20, referencedByOrigins)
			return []DirectionSummary{out, in}, err
		},
		"the nodes of an issue's newest links": func(ctx context.Context, q *store.Pool) (any, error) {
			ends, err := readLinkEnds(ctx, q, fixture.issue, firstReach)
			return []int{len(ends.deliberate), len(ends.out), len(ends.in), len(ends.former)}, err
		},
		"the links out of an issue to some nodes": func(ctx context.Context, q *store.Pool) (any, error) {
			asked := nodeSet{}
			for _, one := range nodes[1:] {
				asked.add([2]string{one.kind, one.in})
			}
			rows, err := readAskedLinks(ctx, q, who, fixture.issue, asked, false)
			return len(rows), err
		},
		"the links of an issue set on purpose": func(ctx context.Context, q *store.Pool) (any, error) {
			out, in, err := ClosureDeliberate(ctx, q, who, fixture.issue, everyProject, referencedByOrigins)
			return [][]SummaryLink{out, in}, err
		},
		"the links within an issue": func(ctx context.Context, q *store.Pool) (any, error) {
			edges, err := Edges(ctx, q, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: "issue", ID: fixture.issue, Within: true, Kinds: WithinKinds})
			if err == nil && len(edges) == 0 {
				err = fmt.Errorf("no link within %s", fixture.issue)
			}
			return edges, err
		},
		"the excerpts of the documents that mention an issue": func(ctx context.Context, q *store.Pool) (any, error) {
			excerpts, err := StoredExcerptsOf(ctx, q, who, "issue", fixture.issue, []string{document})
			if err == nil && excerpts[document].Text == "" {
				err = fmt.Errorf("document %s has no excerpt: %v", document, excerpts)
			}
			return excerpts, err
		},
		"the mentions of an issue": func(ctx context.Context, q *store.Pool) (any, error) {
			links, total, err := ClosureMentions(ctx, q, who, fixture.issue, everyProject, true, 0, 50, referencedByOrigins)
			return []any{links, total}, err
		},
	}
	for _, one := range nodes {
		for direction, id := range map[string]string{"in": one.in, "out": one.out} {
			reads[fmt.Sprintf("the links %s of the %s", direction, one.kind)] = func(ctx context.Context, q *store.Pool) (any, error) {
				return Edges(ctx, q, who, Query{Origins: referencedByOrigins, Direction: direction, Kind: one.kind, ID: id})
			}
		}
	}
	asRequest := store.WithViewer(judged, store.Viewer{Person: reader.viewer.Person, Sees: reader.viewer.Sees, Open: reader.viewer.Open})
	for name, read := range reads {
		want, err := read(t.Context(), fixture.database.Pool)
		if err != nil {
			t.Fatalf("read %s as the owner: %v", name, err)
		}
		got, err := read(asRequest, request.Pool)
		if err != nil {
			t.Fatalf("read %s as the role of requests: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, as the role of requests: %+v, want the owner's answer, %+v", name, got, want)
		}
	}
	for _, fault := range sent.LostIndexes(t) {
		excepted := map[string]string{"document_indexed_versions": "version", "asks": "block_id"}[fault.Table]
		ofOneDocument := slices.Equal(fault.Without, []string{excepted}) && !fault.Whole && fault.Refused == nil
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" && !ofOneDocument {
			t.Error(fault)
		}
	}
}
