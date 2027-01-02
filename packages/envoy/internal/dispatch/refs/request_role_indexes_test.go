//go:build testhooks

package refs

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheReadsOfLinksKeepTheirIndexesUnderRowPolicies reads the links of an issue, and of a document, a comment, an ask and a
// message, as the tables' owner and as the role of requests, which the row policies hold. Both get the same answer, and no
// statement of the second reads a table whole, or without a column, that the owner's plan searches by. What a function that runs
// as the owner reads is judged once for each function, not here.
func TestTheReadsOfLinksKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	fixture := newReferencedByArmsFixture(t)
	type node struct{ kind, in, out string }
	nodes := []node{{"issue", fixture.issue, fixture.issue}}
	for kind, named := range map[string]string{
		"artifact": `ref_key, id::text from artifacts`, "comment": `id::text, id::text from comments`, "ask": `id::text, id::text from asks`, "message": `id::text, id::text from messages`,
	} {
		one := node{kind: kind}
		if err := fixture.database.Pool.QueryRow(t.Context(), `select `+named+` order by 1 limit 1`).Scan(&one.in, &one.out); err != nil {
			t.Fatalf("name one %s: %v", kind, err)
		}
		nodes = append(nodes, one)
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
		"the links of an issue set on purpose": func(ctx context.Context, q *store.Pool) (any, error) {
			out, in, err := ClosureDeliberate(ctx, q, who, fixture.issue, everyProject, referencedByOrigins)
			return [][]SummaryLink{out, in}, err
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
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
