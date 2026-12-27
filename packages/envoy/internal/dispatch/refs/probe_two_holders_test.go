package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type probeHolder struct{ name, block string }

type probeList struct{ name, issue, node string }

func (s *referencedBySeed) probeHolders(holders []probeHolder, beside string, number int) []probeList {
	var lists []probeList
	for _, holder := range holders {
		for _, kind := range []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock} {
			for _, several := range []bool{false, true} {
				number += 2
				issue := fmt.Sprintf("ACME-%d", 1000+number)
				s.issue(issue, nil, s.at(0))
				node := s.placedReasoning(kind, number, holder.block, issue)
				form := "one-block"
				if several {
					form = "several-block"
					s.placedReasoning(kind, number+1, beside, issue)
				}
				lists = append(lists, probeList{holder.name + " " + kind + " " + form, issue, node})
			}
		}
	}
	return lists
}

func logProbes(t *testing.T, database *store.Store, lists []probeList) {
	t.Helper()
	ctx := context.Background()
	who := recordedReader(t, database.Pool, privateAuthor)
	named := func(node model.GraphNode) string {
		parent, version, key := "none", "none", "none"
		if node.Parent != nil {
			parent = node.Parent.Ref
		}
		if node.ParentVersion != nil {
			version = fmt.Sprint(*node.ParentVersion)
		}
		if node.IssueKey != nil {
			key = *node.IssueKey
		}
		return parent + " version " + version + " key " + key
	}
	for _, list := range lists {
		main, err := main2847aebbClosure(t, ctx, database.Pool, who, list.issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		whole, err := Closure(ctx, database.Pool, who, list.issue, closureOrigins)
		if err != nil {
			t.Fatal(err)
		}
		page, err := ReferencedByRows(ctx, database.Pool, referencedByAlice.actor(), referencedByQueryFor(list.issue, ReferencedByHeader, referencedByAlice), 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		paged := "no row"
		for _, edge := range page.Edges {
			if edge.Node.ID == list.node {
				paged = named(edge.Node)
			}
		}
		t.Logf("PROBE2 %s | main %s | whole %s | page %s", list.name, named(linkedFromNode(t, main, list.node)), named(linkedFromNode(t, whole, list.node)), paged)
	}
}

func TestProbeTwoReadableHolders(t *testing.T) {
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	s.issue("ACME-900", nil, s.at(0))
	s.indexedDocument("ACME-900", "beside-md", s.at(1), "A note beside.\n")
	var holders []probeHolder
	number := 0
	for _, order := range []string{"moved, reused", "moved, indexed again, reused", "moved, reused, indexed again", "moved, indexed again, reused, indexed again"} {
		for _, movedFirst := range []bool{false, true} {
			number++
			from, to := fmt.Sprintf("ACME-%d", 900+2*number), fmt.Sprintf("ACME-%d", 901+2*number)
			s.issue(from, nil, s.at(0))
			s.issue(to, nil, s.at(0))
			low, high := fmt.Sprintf("00000000-0000-4000-8000-%012d", 700+number), fmt.Sprintf("ffffffff-ffff-4fff-bfff-%012d", 700+number)
			moved, reused, ids := high, low, "moved id last"
			if movedFirst {
				moved, reused, ids = low, high, "moved id first"
			}
			s.indexedDocumentWithID(moved, from, "two-md", 1, "A note that moved.\n")
			s.moveDocument(moved, to)
			if order == "moved, indexed again, reused" || order == "moved, indexed again, reused, indexed again" {
				s.indexedBlockLinks(moved, 2, s.at(2), "A note that moved, indexed again.\n")
			}
			s.indexedDocumentWithID(reused, from, "two-md", 3, "A note at the reused address.\n")
			if order == "moved, reused, indexed again" {
				s.indexedBlockLinks(moved, 2, s.at(4), "A note that moved, indexed again.\n")
			}
			if order == "moved, indexed again, reused, indexed again" {
				s.indexedBlockLinks(moved, 3, s.at(4), "A note that moved, indexed a third time.\n")
			}
			holders = append(holders, probeHolder{"[" + order + "; " + ids + "; from " + from + " to " + to + "]", from + "/two-md#b1"})
		}
	}
	lists := s.probeHolders(holders, "ACME-900/beside-md#b1", 500)
	s.commit()
	rows, err := database.Pool.Query(context.Background(), `
		select d.node_id, a.ref_key, d.ctid::text, d.xmin::text, d.created_at, d.changed_at, d.changed_version, coalesce(d.node_address, '')
		from document_blocks d join artifacts a on a.id = d.artifact_id where d.node_id like '%/two-md#b1' order by d.node_id, a.ref_key`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("ROW %v", values)
	}
	logProbes(t, database, lists)
}
