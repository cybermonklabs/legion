package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func (s *referencedBySeed) placedReasoning(kind string, number int, block, issue string) string {
	s.t.Helper()
	id, at := fmt.Sprintf("55555555-5555-4555-8555-%012d", number), s.at(100+number)
	stored := kind
	if kind == graphstore.KindLensBlock {
		s.storeNode(graphstore.KindLens, id, "ACME", at)
		stored, id = StoredKindOf(kind), graphstore.FindingID(id, "f1")
	}
	s.storeNode(stored, id, "ACME", at)
	s.storeTuple(stored, id, graphstore.TuplePartOf, BlockNodeKind, block, at)
	s.mention(kind, id, issue, at)
	return id
}

func TestAReasoningNodeOnAMovedBlockHasMain2847aebbsParentForAReaderOfEveryRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5"} {
		s.issue(key, nil, s.at(0))
	}
	again, _ := s.indexedDocument("ACME-1", "again-md", s.at(1), "A note that moved.\n")
	s.moveDocument(again, "ACME-2")
	s.indexedBlockLinks(again, 2, s.at(2), "A note that moved, indexed again.\n")
	s.document("ACME-1", "again-md", s.at(3))
	once, _ := s.indexedDocument("ACME-3", "once-md", s.at(4), "A note that moved.\n")
	s.moveDocument(once, "ACME-4")
	s.indexedDocument("ACME-5", "stays-md", s.at(5), "A note that stays.\n")
	const againBlock, onceBlock, staysBlock = "ACME-1/again-md#b1", "ACME-3/once-md#b1", "ACME-5/stays-md#b1"

	type placedList struct {
		name, issue, moved string
		parent             bool
	}
	var lists []placedList
	number := 0
	for _, kind := range []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock} {
		for _, shape := range []struct {
			name, block string
			beside      bool
		}{
			{"indexed again since it moved, alone", againBlock, false},
			{"indexed again since it moved, beside another block", againBlock, true},
			{"not indexed since it moved, alone", onceBlock, false},
			{"not indexed since it moved, beside another block", onceBlock, true},
		} {
			number += 2
			list := placedList{name: kind + " on a block " + shape.name, issue: fmt.Sprintf("ACME-%d", 100+number), parent: !shape.beside}
			s.issue(list.issue, nil, s.at(0))
			list.moved = s.placedReasoning(kind, number, shape.block, list.issue)
			if shape.beside {
				s.placedReasoning(kind, number+1, staysBlock, list.issue)
			}
			lists = append(lists, list)
		}
	}
	s.commit()

	who := recordedReader(t, database.Pool, privateAuthor)
	for _, list := range lists {
		t.Run(list.name, func(t *testing.T) {
			want, err := main2847aebbClosure(t, ctx, database.Pool, who, list.issue, closureOrigins)
			if err != nil {
				t.Fatalf("read the references of %s as main 2847aebb: %v", list.issue, err)
			}
			if parent := linkedFromNode(t, want, list.moved).Parent; (parent != nil) != list.parent {
				t.Fatalf("main 2847aebb gives %s the parent %+v; the seed means one %t", list.moved, parent, list.parent)
			}
			got, err := Closure(ctx, database.Pool, who, list.issue, closureOrigins)
			if err != nil {
				t.Fatalf("read the references of %s: %v", list.issue, err)
			}
			if got, want := marshalReferences(t, got), marshalReferences(t, want); got != want {
				t.Errorf("the references of %s are\n%s\nmain 2847aebb's are\n%s", list.issue, got, want)
			}
		})
	}
}

func linkedFromNode(t *testing.T, references References, id string) model.GraphNode {
	t.Helper()
	for _, link := range references.LinkedFrom {
		if link.Node.ID == id {
			return link.Node
		}
	}
	t.Fatalf("the references hold no link from %s", id)
	return model.GraphNode{}
}
