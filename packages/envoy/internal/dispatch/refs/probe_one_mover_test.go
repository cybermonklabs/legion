package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProbeOneMoverWithRealTransactions(t *testing.T) {
	ctx := context.Background()
	for _, separate := range []bool{true} {
		database := storetest.Open(t)
		s := beginReferencedBySeed(t, database)
		next := func() {
			if !separate {
				return
			}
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
			order, ids, lookup, kind, issue, id string
			names                               map[string]string
		}
		type shape struct{ order, ids, from, to string }
		var shapes []shape
		number, address, minute := 0, 0, 2
		issue := func() string {
			address++
			key := fmt.Sprintf("ACME-%d", 900+address)
			s.issue(key, nil, s.at(0))
			return key
		}
		step := func() int { minute++; return minute }
		for _, order := range []string{"moved, reused", "moved, indexed again, reused", "moved, reused, indexed again", "moved, indexed again, reused, indexed again", "moved, reused, address's document indexed again"} {
			for _, movedFirst := range []bool{false, true} {
				from, to := issue(), issue()
				number += 2
				low, high := fmt.Sprintf("00000000-0000-4000-8000-%012d", number), fmt.Sprintf("ffffffff-ffff-4fff-bfff-%012d", number)
				moved, standing, ids := high, low, "moved id last"
				if movedFirst {
					moved, standing, ids = low, high, "moved id first"
				}
				version := 1
				next()
				s.indexedDocumentWithID(moved, from, "two-md", step(), "A note that moved.\n")
				next()
				s.moveDocument(moved, to)
				if strings.HasPrefix(order, "moved, indexed again") {
					version++
					next()
					s.indexedBlockLinks(moved, version, s.at(step()), "A note that moved, indexed again.\n")
				}
				next()
				s.indexedDocumentWithID(standing, from, "two-md", step(), "A note at the reused address.\n")
				if strings.HasSuffix(order, "reused, indexed again") {
					version++
					next()
					s.indexedBlockLinks(moved, version, s.at(step()), "A note that moved, indexed since.\n")
				}
				if strings.HasSuffix(order, "address's document indexed again") {
					next()
					s.indexedBlockLinks(standing, 2, s.at(step()), "A note at the reused address, indexed again.\n")
				}
				shapes = append(shapes, shape{order, ids, from, to})
			}
		}
		next()
		ref := func(key string) string { return "dispatch://" + key + "/artifact/two-md#b-b1" }
		var lists []probed
		for _, one := range shapes {
			names := map[string]string{ref(one.to): "moved", ref(one.from): "at the address"}
			for _, lookup := range []struct{ name, beside string }{{"alone", ""}, {"beside another block", "ACME-900/beside-md#b1"}, {"beside the moved document's address", one.to + "/two-md#b1"}} {
				for _, kind := range []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock} {
					number += 4
					key := fmt.Sprintf("ACME-%d", 2000+number)
					s.issue(key, nil, s.at(0))
					id := s.placedReasoning(kind, number, one.from+"/two-md#b1", key)
					if lookup.beside != "" {
						s.placedReasoning(kind, number+1, lookup.beside, key)
					}
					lists = append(lists, probed{one.order, one.ids, lookup.name, kind, key, id, names})
				}
			}
		}
		s.commit()
		who := recordedReader(t, database.Pool, privateAuthor)
		read := func(stage string) {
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
				t.Logf("ONE separate %t | %s | %s | %s | %s | %s | %s", separate, stage, one.order, one.ids, one.lookup, one.kind, named(linkedFromNode(t, main, one.id)))
			}
		}
		read("as written")
		recorders := map[string]*statementRecorder{"alone": {Queryer: database.Pool}, "several": {Queryer: database.Pool}}
		for form, at := range map[string]int{"alone": 0, "several": 6} {
			if _, err := main2847aebbClosure(t, ctx, recorders[form], who, lists[at].issue, closureOrigins); err != nil {
				t.Fatal(err)
			}
		}
		plan := func(stage string) {
			for form, recorder := range recorders {
				for _, statement := range recorder.statements {
					if !strings.Contains(statement.sql, "from document_blocks d") {
						continue
					}
					rows, err := database.Pool.Query(ctx, "explain (costs off) "+statement.sql, statement.args...)
					if err != nil {
						t.Fatal(err)
					}
					for rows.Next() {
						var line string
						if err := rows.Scan(&line); err != nil {
							t.Fatal(err)
						}
						if strings.Contains(line, "document_blocks") {
							t.Logf("PLAN %s | %s | %s", form, stage, strings.TrimSpace(line))
						}
					}
					rows.Close()
				}
			}
		}
		plan("as written")
		if _, err := database.Pool.Exec(ctx, `vacuum analyze document_blocks`); err != nil {
			t.Fatal(err)
		}
		plan("after vacuum analyze")
		read("after vacuum analyze")
		if _, err := database.Pool.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, created_at)
			select a.id, 'f' || n, a.ref_key || '#f' || n, 'paragraph', 'sha', repeat('filler ', 20), 1, now(), now()
			from artifacts a cross join generate_series(1, 63560) n where a.ref_key = 'ACME-900/beside-md'`); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, `vacuum analyze document_blocks`); err != nil {
			t.Fatal(err)
		}
		plan("63,560 more blocks, vacuum analyze")
		read("63,560 more blocks, vacuum analyze")
	}
}
