package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func placementLine(node model.GraphNode) string {
	return parentLine(node) + ", version " + versionLine(node) + ", key " + keyLine(node)
}

func placementReads(t *testing.T, database *store.Store, reader referencedByReader, issue, kind, id string, node bool) map[string]model.GraphNode {
	t.Helper()
	ctx := context.Background()
	whole, err := Closure(ctx, database.Pool, reader.actor(), issue, closureOrigins)
	if err != nil {
		t.Fatalf("read the references of %s: %v", issue, err)
	}
	nodes := map[string]model.GraphNode{"the whole read": linkedFromNode(t, whole, id)}
	for surface, size := range map[ReferencedBySurface]int{ReferencedByHeader: 1, ReferencedByDetails: 20} {
		joined, _ := joinPages(t, ctx, database.Pool, reader.actor(), referencedByQueryFor(issue, surface, reader), size)
		at := slices.IndexFunc(joined, func(edge Edge) bool { return edge.Node.ID == id })
		if at < 0 {
			t.Fatalf("the %s pages of %d rows of %s omit %s", surface, size, issue, id)
		}
		nodes[fmt.Sprintf("the %s pages of %d rows", surface, size)] = joined[at].Node
	}
	if node {
		single, found, err := Node(ctx, database.Pool, reader.actor(), kind, id, true)
		if err != nil || !found {
			t.Fatalf("read the %s %s: found %t, error %v", kind, id, found, err)
		}
		nodes["the node read"] = single
	}
	return nodes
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

func TestAPlacementTakesNoParentFromAnOldBlockRowItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	for _, key := range []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "PRIV-1"} {
		s.issue(key, nil, s.at(0))
	}
	movedAway := func(slug, from, to string, minute int) string {
		moved, _ := s.indexedDocument(from, slug, s.at(minute), "A note that moved.\n")
		execFixture(t, s.tx, "move "+slug+" to "+to, `
			update artifacts set issue_key = $2, project_key = (select project_key from issues where key = $2) where id = $1::uuid`, moved, to)
		s.indexedBlockLinks(moved, 2, s.at(minute+1), "A note that moved, indexed again.\n")
		s.document(from, slug, s.at(minute+2))
		return moved
	}
	s.reserveDocument(movedAway("document-md", "ACME-1", "ACME-2", 1))
	s.reserveBlock(movedAway("block-md", "ACME-3", "ACME-4", 11), "b1")
	movedAway("project-md", "ACME-5", "PRIV-1", 21)

	type placedNode struct{ name, issue, kind, id, ref, key string }
	var placed []placedNode
	number := 0
	for _, hidden := range []struct{ name, block, ref, key string }{
		{"a document reserved for alice", "ACME-1/document-md#b1", "dispatch://ACME-2/artifact/document-md#b-b1", "ACME-1"},
		{"a block reserved for alice", "ACME-3/block-md#b1", "dispatch://ACME-4/artifact/block-md#b-b1", "ACME-3"},
		{"a document of a private project", "ACME-5/project-md#b1", "dispatch://PRIV-1/artifact/project-md#b-b1", "ACME-5"},
	} {
		for _, kind := range []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock} {
			number++
			issue := fmt.Sprintf("ACME-%d", 100+number)
			s.issue(issue, nil, s.at(0))
			placed = append(placed, placedNode{kind + " on the old address of " + hidden.name, issue, kind, s.placedReasoning(kind, number, hidden.block, issue), hidden.ref, hidden.key})
		}
	}
	s.commit()

	for _, one := range placed {
		for _, read := range []struct {
			reader referencedByReader
			parent string
		}{{referencedByAlice, one.ref}, {referencedByBob, ""}} {
			t.Run(one.name+"/"+read.reader.name, func(t *testing.T) {
				who := read.reader.actor()
				nodes := map[string]model.GraphNode{}
				references, err := Closure(ctx, database.Pool, who, one.issue, closureOrigins)
				if err != nil {
					t.Fatalf("read the references of %s: %v", one.issue, err)
				}
				nodes["the whole read"] = linkedFromNode(t, references, one.id)
				for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
					page, err := ReferencedByRows(ctx, database.Pool, who, referencedByQueryFor(one.issue, surface, read.reader), 0, 20)
					if err != nil || len(page.Edges) != 1 {
						t.Fatalf("the %s page of %s holds %d rows, error %v; want one", surface, one.issue, len(page.Edges), err)
					}
					nodes["the "+string(surface)+" page"] = page.Edges[0].Node
				}
				node, found, err := Node(ctx, database.Pool, who, one.kind, one.id, true)
				if err != nil || !found {
					t.Fatalf("read the %s %s: found %t, error %v", one.kind, one.id, found, err)
				}
				nodes["the node read"] = node
				for what, node := range nodes {
					ref := ""
					if node.Parent != nil {
						ref = node.Parent.Ref
					}
					if ref != read.parent || node.ParentVersion != nil || node.IssueKey == nil || *node.IssueKey != one.key {
						t.Errorf("%s gives the parent %q, version %v and key %v; want %q, no version and %s", what, ref, node.ParentVersion, node.IssueKey, read.parent, one.key)
					}
				}
			})
		}
	}
}

func requirePlacementsOnABlockTwoReadableDocumentsHeld(t *testing.T, kind string, movedSortsFirst bool) {
	t.Helper()
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	s.issue("ACME-1", nil, s.at(0))
	s.indexedDocument("ACME-1", "beside-md", s.at(1), "A note beside.\n")

	type placedList struct {
		issue, id, ref string
		held           []string
	}
	type placedCase struct {
		name, kind                  string
		alone, beside, both, hidden placedList
	}
	var cases []placedCase
	number, address := 0, 0
	for _, order := range []struct {
		name                      string
		indexedFirst, indexedLast bool
	}{
		{"moved, address reused", false, false},
		{"moved, indexed again, address reused", true, false},
		{"moved, address reused, then indexed again", false, true},
		{"moved, indexed again, address reused, indexed again", true, true},
	} {
		address++
		from, to := fmt.Sprintf("ACME-%d", 10+2*address), fmt.Sprintf("ACME-%d", 11+2*address)
		s.issue(from, nil, s.at(0))
		s.issue(to, nil, s.at(0))
		low, high := fmt.Sprintf("00000000-0000-4000-8000-%012d", address), fmt.Sprintf("ffffffff-ffff-4fff-bfff-%012d", address)
		moved, standing := high, low
		if movedSortsFirst {
			moved, standing = low, high
		}
		s.indexedDocumentWithID(moved, from, "two-md", 1, "A note that moved.\n")
		s.moveDocument(moved, to)
		version := 1
		if order.indexedFirst {
			version++
			s.indexedBlockLinks(moved, version, s.at(2), "A note that moved, indexed again.\n")
		}
		s.indexedDocumentWithID(standing, from, "two-md", 3, "A note at the reused address.\n")
		if order.indexedLast {
			version++
			s.indexedBlockLinks(moved, version, s.at(4), "A note that moved, indexed since.\n")
		}
		movedRef, standingRef := "dispatch://"+to+"/artifact/two-md#b-b1", "dispatch://"+from+"/artifact/two-md#b-b1"
		place := func(ref, besideBlock string, held ...string) (placedList, string) {
			number += 2
			list := placedList{issue: fmt.Sprintf("ACME-%d", 100+number), ref: ref, held: held}
			s.issue(list.issue, nil, s.at(0))
			list.id = s.placedReasoning(kind, number, from+"/two-md#b1", list.issue)
			if besideBlock == "" {
				return list, ""
			}
			return list, s.placedReasoning(kind, number+1, besideBlock, list.issue)
		}
		placed := placedCase{name: order.name, kind: kind}
		placed.alone, _ = place(movedRef, "", movedRef, standingRef)
		placed.beside, _ = place(standingRef, "ACME-1/beside-md#b1", standingRef)
		placed.both, _ = place(standingRef, to+"/two-md#b1", movedRef, standingRef)
		var hidden string
		placed.hidden, hidden = place(movedRef, to+"/two-md#b1")
		reserveForAuthor(t, s.tx, StoredKindOf(kind), hidden)
		cases = append(cases, placed)
	}
	s.commit()

	reads := func(t *testing.T, reader referencedByReader, kind string, list placedList, node bool) map[string]model.GraphNode {
		t.Helper()
		return placementReads(t, database, reader, list.issue, kind, list.id, node)
	}
	for _, placed := range cases {
		for _, one := range []struct {
			name string
			list placedList
		}{
			{"alone", placed.alone},
			{"beside another block", placed.beside},
			{"beside a block at the moved document's address", placed.both},
		} {
			t.Run(placed.name+"/"+one.name, func(t *testing.T) {
				main, err := main2847aebbClosure(t, ctx, database.Pool, recordedReader(t, database.Pool, privateAuthor), one.list.issue, closureOrigins)
				if err != nil {
					t.Fatalf("read the references of %s as main 2847aebb: %v", one.list.issue, err)
				}
				want := linkedFromNode(t, main, one.list.id)
				if want.Parent == nil || !slices.Contains(one.list.held, want.Parent.Ref) {
					t.Fatalf("main 2847aebb gives %s; the seed means one of %v", placementLine(want), one.list.held)
				}
				t.Logf("main 2847aebb names %s, the order %s", want.Parent.Ref, one.list.ref)
				parent := *want.Parent
				parent.Ref = one.list.ref
				want.Parent = &parent
				for what, got := range reads(t, referencedByAlice, placed.kind, one.list, one.name == "alone") {
					if placementLine(got) != placementLine(want) {
						t.Errorf("%s gives %s; want %s", what, placementLine(got), placementLine(want))
					}
				}
			})
		}
		t.Run(placed.name+"/beside an item bob may not read at the moved document's address", func(t *testing.T) {
			alone := reads(t, referencedByBob, placed.kind, placed.alone, true)
			for what, got := range reads(t, referencedByBob, placed.kind, placed.hidden, true) {
				if placementLine(got) != placementLine(alone[what]) || got.Parent == nil || got.Parent.Ref != placed.hidden.ref {
					t.Errorf("%s gives %s; without that item it gives %s, and the seed means %s", what, placementLine(got), placementLine(alone[what]), placed.hidden.ref)
				}
			}
		})
	}
}

// main 2847aebb states no order between two documents that hold a placed block's old id, and names the row
// its scan ends at, which the write order, the documents' ids, the table's size and the plan each change. So
// the test logs main's row and holds it to be one of the two. The page and the whole read must name one and
// the same: a block looked up alone takes the document that moved away, and a block looked up with others,
// one of them at the moved document's address, takes the document at the old address. An item bob may not
// read adds no block to his lookup.
func TestARiskOnABlockTwoReadableDocumentsHeldNamesOneOfThem(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindRisk, false)
}

func TestARiskOnABlockTwoReadableDocumentsHeldNamesOneOfThemWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindRisk, true)
}

func TestALensOnABlockTwoReadableDocumentsHeldNamesOneOfThem(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindLens, false)
}

func TestALensOnABlockTwoReadableDocumentsHeldNamesOneOfThemWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindLens, true)
}

func TestAFindingOnABlockTwoReadableDocumentsHeldNamesOneOfThem(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindLensBlock, false)
}

func TestAFindingOnABlockTwoReadableDocumentsHeldNamesOneOfThemWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requirePlacementsOnABlockTwoReadableDocumentsHeld(t, graphstore.KindLensBlock, true)
}

// The page checks a list's rows in batches. A placement's block is looked up with every block the
// whole list's placed items stand on, not with those of its own batch: here the two risks stand
// further apart than the first batch reaches, so each batch alone would look up one block and name
// the document that moved away.
func TestAPlacementOnThePageIsLookedUpWithTheBlocksOfItsWholeList(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	const from, to, list = "ACME-1", "ACME-2", "ACME-3"
	for _, key := range []string{from, to, list} {
		s.issue(key, nil, s.at(0))
	}
	moved, _ := s.indexedDocument(from, "two-md", s.at(1), "A note that moved.\n")
	s.moveDocument(moved, to)
	s.indexedDocument(from, "two-md", s.at(2), "A note at the reused address.\n")
	s.indexedDocument(from, "beside-md", s.at(3), "A note beside.\n")
	placed := s.placedReasoning(graphstore.KindRisk, 1, from+"/two-md#b1", list)
	for at := range referencedByFirstChecks {
		citing := fmt.Sprintf("ACME-%d", 10+at)
		s.issue(citing, nil, s.at(0))
		s.mention(graphstore.KindIssue, citing, list, s.at(150))
	}
	s.placedReasoning(graphstore.KindRisk, 100, from+"/beside-md#b1", list)
	s.commit()

	want := "dispatch://" + from + "/artifact/two-md#b-b1"
	for what, got := range placementReads(t, database, referencedByAlice, list, graphstore.KindRisk, placed, false) {
		if got.Parent == nil || got.Parent.Ref != want {
			t.Errorf("%s gives %s; want the parent at %s", what, placementLine(got), want)
		}
	}
}

type leftBlockSeed struct{ again, oneTime, reused, firstReserved, standingPrivate bool }

func requirePlacementsOnABlockSeveralDocumentsLeft(t *testing.T, seed leftBlockSeed) {
	t.Helper()
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	s.issue("ACME-1", nil, s.at(0))
	s.indexedDocument("ACME-1", "beside-md", s.at(1), "A note beside.\n")
	commit := func() {
		s.commit()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the next write: %v", err)
		}
		s.tx = tx
	}

	const first, second, standing, none = "the first to move", "the second to move", "the document at the address", "none"
	type placedCase struct {
		name, issue, kind, id string
		alone                 bool
		reader                referencedByReader
		want                  string
		held                  map[string]string
	}
	var cases []placedCase
	kinds := []string{graphstore.KindRisk, graphstore.KindLens, graphstore.KindLensBlock}
	number, address, minute := 0, 10, 1
	issue := func() string {
		address++
		key := fmt.Sprintf("ACME-%d", address)
		s.issue(key, nil, s.at(0))
		return key
	}
	next := func() int { minute++; return minute }
	for _, firstSortsFirst := range []bool{false, true} {
		from, toFirst, toSecond := issue(), issue(), issue()
		low, high := fmt.Sprintf("00000000-0000-4000-8000-%012d", address), fmt.Sprintf("ffffffff-ffff-4fff-bfff-%012d", address)
		one, two, ids := high, low, "the first's id last"
		if firstSortsFirst {
			one, two, ids = low, high, "the first's id first"
		}
		commit()
		s.indexedDocumentWithID(one, from, "two-md", next(), "A note that moved first.\n")
		s.moveDocument(one, toFirst)
		if !seed.oneTime {
			commit()
		}
		s.indexedDocumentWithID(two, from, "two-md", next(), "A note that moved second.\n")
		s.moveDocument(two, toSecond)
		commit()
		if seed.again {
			s.indexedBlockLinks(one, 2, s.at(next()), "A note that moved first, indexed again.\n")
		}
		if seed.reused {
			s.indexedDocument(from, "two-md", s.at(next()), "A note at the reused address.\n")
		}
		if seed.standingPrivate {
			there, _ := s.indexedDocument(from, "two-md", s.at(next()), "A private note at the reused address.\n")
			execFixture(t, s.tx, "move the document at the reused address into PRIV", `update artifacts set project_key = 'PRIV' where id = $1::uuid`, there)
		}
		if seed.firstReserved {
			s.reserveDocument(one)
		}
		oldest, reader, atAddress := first, referencedByAlice, none
		switch {
		case seed.oneTime && !firstSortsFirst:
			oldest = second
		case seed.firstReserved:
			oldest, reader = second, referencedByBob
		case seed.standingPrivate:
			reader = referencedByBob
		case seed.reused:
			atAddress = standing
		}
		held := map[string]string{
			"dispatch://" + toFirst + "/artifact/two-md#b-b1":  first,
			"dispatch://" + toSecond + "/artifact/two-md#b-b1": second,
			"dispatch://" + from + "/artifact/two-md#b-b1":     standing,
		}
		reached := func(mover string) string {
			if atAddress != none {
				return atAddress
			}
			return mover
		}
		firstReached := first
		if seed.firstReserved {
			firstReached = second
		}
		for _, lookup := range []struct {
			name   string
			beside []string
			want   string
		}{
			{"alone", nil, oldest},
			{"beside another block", []string{"ACME-1/beside-md#b1"}, atAddress},
			{"beside a block at the first's address", []string{toFirst + "/two-md#b1"}, reached(firstReached)},
			{"beside a block at the second's address", []string{toSecond + "/two-md#b1"}, reached(second)},
			{"beside a block at each one's address", []string{toFirst + "/two-md#b1", toSecond + "/two-md#b1"}, reached(oldest)},
		} {
			number += 3
			one := placedCase{
				name: ids + "/" + lookup.name, issue: fmt.Sprintf("ACME-%d", 1000+number), kind: kinds[len(cases)%len(kinds)],
				alone: lookup.beside == nil, reader: reader, want: lookup.want, held: held,
			}
			s.issue(one.issue, nil, s.at(0))
			one.id = s.placedReasoning(one.kind, number, from+"/two-md#b1", one.issue)
			for at, block := range lookup.beside {
				s.placedReasoning(one.kind, number+1+at, block, one.issue)
			}
			cases = append(cases, one)
		}
	}
	s.commit()

	for _, one := range cases {
		t.Run(one.name, func(t *testing.T) {
			named := func(node model.GraphNode) string {
				if node.Parent == nil {
					return none
				}
				if name, known := one.held[node.Parent.Ref]; known {
					return name
				}
				return node.Parent.Ref
			}
			main, err := main2847aebbClosure(t, ctx, database.Pool, recordedReader(t, database.Pool, privateAuthor), one.issue, closureOrigins)
			if err != nil {
				t.Fatalf("read the references of %s as main 2847aebb: %v", one.issue, err)
			}
			mains := named(linkedFromNode(t, main, one.id))
			if !seed.standingPrivate && (mains == none) != (one.want == none) {
				t.Fatalf("main 2847aebb names %s where the order names %s", mains, one.want)
			}
			t.Logf("main 2847aebb names %s, the order %s", mains, one.want)
			for what, node := range placementReads(t, database, one.reader, one.issue, one.kind, one.id, one.alone) {
				if got := named(node); got != one.want {
					t.Errorf("%s gives the %s the parent %s, want %s", what, one.kind, got, one.want)
				}
			}
		})
	}
}

// The same order over any number of documents that held one address and moved away. A block looked up
// alone takes the one whose row is oldest, before the document at the address. Looked up with other blocks
// it takes the document at the address, or where none stands there the oldest of those that a looked-up
// address reaches. Rows of one time go by document id. A document bob may not read is no row of his,
// however old. main 2847aebb names the row its scan ends at, which the test logs.
func TestAPlacementOnABlockSeveralDocumentsLeftNamesTheOldestRow(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{})
}

func TestAPlacementOnABlockSeveralDocumentsLeftNamesTheOldestRowThoughIndexedAgain(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{again: true})
}

func TestAPlacementOnABlockSeveralDocumentsLeftTakesTheirIDsWhereTheRowsAreOfOneTime(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{oneTime: true})
}

func TestAPlacementOnABlockSeveralDocumentsLeftBesideTheDocumentAtItsAddress(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{reused: true})
}

// Main 2847aebb is read by the reader of every row, who reads the private document as well, so what
// it names says nothing of what bob is owed here: the answer he gets with no document at the address.
func TestAPlacementOnABlockSeveralDocumentsLeftPassesThePrivateOneAtItsAddress(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{standingPrivate: true})
}

func TestAPlacementOnABlockSeveralDocumentsLeftPassesTheReservedOne(t *testing.T) {
	requirePlacementsOnABlockSeveralDocumentsLeft(t, leftBlockSeed{firstReserved: true})
}
