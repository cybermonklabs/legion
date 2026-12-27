package refs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProbeTwoReadableHolders(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-6", "ACME-11", "ACME-12", "ACME-13", "ACME-21", "ACME-22", "ACME-23"} {
		s.issue(key, nil, s.at(0))
	}
	for index, shape := range []string{"moved, not indexed again, then the address reused", "moved, indexed again, then the address reused", "moved, the address reused, then indexed again"} {
		from, to := []string{"ACME-1", "ACME-3", "ACME-5"}[index], []string{"ACME-2", "ACME-4", "ACME-6"}[index]
		moved, _ := s.indexedDocument(from, "two-md", s.at(1), "A note that moved.\n")
		s.moveDocument(moved, to)
		if index == 1 {
			s.indexedBlockLinks(moved, 2, s.at(2), "A note that moved, indexed again.\n")
		}
		s.indexedDocument(from, "two-md", s.at(3), "A note at the reused address.\n")
		if index == 2 {
			s.indexedBlockLinks(moved, 2, s.at(4), "A note that moved, indexed again.\n")
		}
		s.placedReasoning(graphstore.KindRisk, 200+2*index, from+"/two-md#b1", "ACME-1"+[]string{"1", "2", "3"}[index])
		s.placedReasoning(graphstore.KindLens, 201+2*index, from+"/two-md#b1", "ACME-2"+[]string{"1", "2", "3"}[index])
		t.Logf("PROBE shape %d: %s", index+1, shape)
	}
	s.commit()
	who := recordedReader(t, database.Pool, privateAuthor)
	for _, issue := range []string{"ACME-11", "ACME-12", "ACME-13", "ACME-21", "ACME-22", "ACME-23"} {
		main, err := main2847aebbClosure(t, ctx, database.Pool, who, issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := Closure(ctx, database.Pool, who, issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		page, err := ReferencedByRows(ctx, database.Pool, referencedByAlice.actor(), referencedByQueryFor(issue, ReferencedByHeader, referencedByAlice), 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		ref := func(kind string, at int) string {
			var node = main.LinkedFrom[0].Node
			switch kind {
			case "whole":
				node = whole.LinkedFrom[at].Node
			case "page":
				node = page.Edges[at].Node
			}
			if node.Parent == nil {
				return "none"
			}
			return node.Parent.Ref
		}
		t.Logf("PROBE %s %s: main %s | our whole read %s | our page %s", issue, main.LinkedFrom[0].Node.Kind, ref("main", 0), ref("whole", 0), ref("page", 0))
	}
}
