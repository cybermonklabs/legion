package refs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProbeBothMovedAway(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	next := func() {
		s.commit()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.tx = tx
	}
	createReferenceProject(t, s.tx, "ACME")
	s.issue("ACME-900", nil, s.at(0))
	s.indexedDocument("ACME-900", "beside-md", s.at(1), "A note beside.\n")

	type probed struct {
		state, order, ids, lookup, kind, issue, id string
		names                                      map[string]string
	}
	type shape struct {
		state, order, ids, from, one, two string
		oneID, twoID, thirdID             string
	}
	var shapes []shape
	number, address, minute := 0, 0, 2
	issue := func() string {
		address++
		key := fmt.Sprintf("ACME-%d", 900+address)
		s.issue(key, nil, s.at(0))
		return key
	}
	step := func() int { minute++; return minute }
	for _, third := range []bool{false, true} {
		for _, order := range []string{"each indexed once at the address", "first mover indexed again before the second took the address", "first mover indexed again after the second took the address", "both indexed again after both moved"} {
			for _, firstSortsFirst := range []bool{false, true} {
				from, toOne, toTwo := issue(), issue(), issue()
				number += 2
				low, high := fmt.Sprintf("00000000-0000-4000-8000-%012d", number), fmt.Sprintf("ffffffff-ffff-4fff-bfff-%012d", number)
				one, two, ids := high, low, "first mover's id last"
				if firstSortsFirst {
					one, two, ids = low, high, "first mover's id first"
				}
				next()
				s.indexedDocumentWithID(one, from, "two-md", step(), "A note that moved first.\n")
				next()
				s.moveDocument(one, toOne)
				if order == "first mover indexed again before the second took the address" {
					next()
					s.indexedBlockLinks(one, 2, s.at(step()), "A note that moved first, indexed again.\n")
				}
				next()
				s.indexedDocumentWithID(two, from, "two-md", step(), "A note that moved second.\n")
				if order == "first mover indexed again after the second took the address" {
					next()
					s.indexedBlockLinks(one, 2, s.at(step()), "A note that moved first, indexed again.\n")
				}
				next()
				s.moveDocument(two, toTwo)
				if order == "both indexed again after both moved" {
					next()
					s.indexedBlockLinks(one, 2, s.at(step()), "A note that moved first, indexed again.\n")
					next()
					s.indexedBlockLinks(two, 2, s.at(step()), "A note that moved second, indexed again.\n")
				}
				state, thirdID := "none at the address", ""
				if third {
					next()
					state = "a third at the address"
					thirdID, _ = s.indexedDocument(from, "two-md", s.at(step()), "A note at the reused address.\n")
				}
				shapes = append(shapes, shape{state, order, ids, from, toOne, toTwo, one, two, thirdID})
			}
		}
	}
	next()
	ref := func(key string) string { return "dispatch://" + key + "/artifact/two-md#b-b1" }
	var lists []probed
	for _, one := range shapes {
		names := map[string]string{ref(one.one): "first mover", ref(one.two): "second mover", ref(one.from): "at the address"}
		for _, lookup := range []struct {
			name   string
			beside []string
		}{
			{"alone", nil},
			{"beside another block", []string{"ACME-900/beside-md#b1"}},
			{"beside the first mover's address", []string{one.one + "/two-md#b1"}},
			{"beside the second mover's address", []string{one.two + "/two-md#b1"}},
			{"beside both movers' addresses", []string{one.one + "/two-md#b1", one.two + "/two-md#b1"}},
		} {
			for _, kind := range []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock} {
				number += 4
				key := fmt.Sprintf("ACME-%d", 2000+number)
				s.issue(key, nil, s.at(0))
				id := s.placedReasoning(kind, number, one.from+"/two-md#b1", key)
				for at, beside := range lookup.beside {
					s.placedReasoning(kind, number+1+at, beside, key)
				}
				lists = append(lists, probed{one.state, one.order, one.ids, lookup.name, kind, key, id, names})
			}
		}
	}
	s.commit()

	for _, one := range shapes {
		var first, second time.Time
		var third *time.Time
		if err := database.Pool.QueryRow(ctx, `select
			(select created_at from document_blocks where artifact_id = $1::uuid), (select created_at from document_blocks where artifact_id = $2::uuid),
			(select created_at from document_blocks where artifact_id = nullif($3, '')::uuid)`, one.oneID, one.twoID, one.thirdID).Scan(&first, &second, &third); err != nil {
			t.Fatal(err)
		}
		t.Logf("CREATED %s | %s | %s | first before second %t | second before third %t", one.state, one.order, one.ids, first.Before(second), third == nil || second.Before(*third))
	}
	who := recordedReader(t, database.Pool, privateAuthor)
	for _, one := range lists {
		named := func(node model.GraphNode) string {
			if node.Parent == nil {
				return "none"
			}
			if name, known := one.names[node.Parent.Ref]; known {
				return name
			}
			return node.Parent.Ref
		}
		main, err := main2847aebbClosure(t, ctx, database.Pool, who, one.issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := Closure(ctx, database.Pool, who, one.issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		joined, _ := joinPages(t, ctx, database.Pool, referencedByAlice.actor(), referencedByQueryFor(one.issue, ReferencedByHeader, referencedByAlice), 1)
		page := "no row"
		for _, edge := range joined {
			if edge.Node.ID == one.id {
				page = named(edge.Node)
			}
		}
		t.Logf("BOTH %s | %s | %s | %s | %s | %s | %s | %s", one.state, one.order, one.ids, one.lookup, one.kind, named(linkedFromNode(t, main, one.id)), named(linkedFromNode(t, whole, one.id)), page)
	}
}
