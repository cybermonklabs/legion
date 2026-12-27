package refs

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A readable risk placed on a block of a readable document, where the block is reserved for alice
// and the document's third version removed it, is pinned to that block at the document's second
// version for alice alone. Every other reader's whole read of the issue the risk cites, pages of
// both surfaces and node reads give the risk no parent and no parent version.
func TestAReadableRiskOnAReservedRemovedBlockIsPinnedForItsAuthorAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-10", "ACME-101"} {
		s.issue(key, nil, s.at(0))
	}
	const block, risk = "ACME-101/kept-md#b1", "55555555-5555-4555-8555-555555555610"
	document, _ := s.indexedDocument("ACME-101", "kept-md", s.at(40), "A note reserved for alice.\n")
	if address := s.blockNode(document, "b1"); address != block {
		t.Fatalf("the document's first block is %s; the seed means %s", address, block)
	}
	s.reserveBlock(document, "b1")
	s.indexedBlockLinks(document, 2, s.at(41), "A note reserved for alice, changed.\n")
	s.indexedBlockLinks(document, 3, s.at(42))
	s.placedRisk(risk, block, "ACME-10", 43)
	s.commit()

	ctx := context.Background()
	pinned := "parent block " + block + " at dispatch://ACME-101/artifact/kept-md#b-b1@v2, version 2"
	for _, want := range []struct {
		reader referencedByReader
		pin    string
	}{
		{referencedByAlice, pinned},
		{referencedByAllAlice, pinned},
		{referencedByBob, "parent none, version none"},
		{referencedByAllBob, "parent none, version none"},
	} {
		t.Run(want.reader.name, func(t *testing.T) {
			for _, read := range readRisk(t, ctx, database.Pool, want.reader, "ACME-10", risk) {
				if got := parentLine(read.node) + ", version " + versionLine(read.node); got != want.pin {
					t.Errorf("%s gives the risk %s, want %s", read.what, got, want.pin)
				}
			}
		})
	}
}

type riskRead struct {
	what string
	node model.GraphNode
}

func readRisk(t *testing.T, ctx context.Context, q BatchQueryer, reader referencedByReader, issue, risk string) []riskRead {
	t.Helper()
	who := reader.actor()
	row := func(what string, edges []Edge) riskRead {
		t.Helper()
		for _, edge := range edges {
			if edge.Node.Kind == graphstore.KindRisk && edge.Node.ID == risk {
				return riskRead{what, edge.Node}
			}
		}
		t.Fatalf("%s of %s holds no row from the risk %s", what, issue, risk)
		return riskRead{}
	}
	edges, err := Edges(ctx, q, who, Query{Origins: referencedByOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: issue})
	if err != nil {
		t.Fatalf("read the whole list of %s: %v", issue, err)
	}
	reads := []riskRead{row("the whole read", edges)}
	for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
		what := "the first page of the " + string(surface) + " surface"
		page, err := ReferencedByRows(ctx, q, who, referencedByQueryFor(issue, surface, reader), 0, 20)
		if err != nil {
			t.Fatalf("read %s of %s: %v", what, issue, err)
		}
		reads = append(reads, row(what, page.Edges))
	}
	node, found, err := Node(ctx, q, who, graphstore.KindRisk, risk, true)
	if err != nil || !found {
		t.Fatalf("read the risk %s: found %t, error %v", risk, found, err)
	}
	target := Target{Kind: graphstore.KindRisk, ID: risk}
	batch, err := Nodes(ctx, q, who, []Target{target})
	if err != nil {
		t.Fatalf("read the risk %s in a batch: %v", risk, err)
	}
	batched, held := batch[target]
	if !held {
		t.Fatalf("the batched node read omits the risk %s", risk)
	}
	return append(reads, riskRead{"the node read", node}, riskRead{"the batched node read", batched})
}

func parentLine(node model.GraphNode) string {
	if node.Parent == nil {
		return "parent none"
	}
	return "parent " + node.Parent.Kind + " " + node.Parent.ID + " at " + node.Parent.Ref
}

func versionLine(node model.GraphNode) string {
	if node.ParentVersion == nil {
		return "none"
	}
	return strconv.Itoa(*node.ParentVersion)
}

func keyLine(node model.GraphNode) string {
	if node.IssueKey == nil {
		return "none"
	}
	return *node.IssueKey
}

func TestARiskOnAReusedAddressTakesItsVersionFromTheOldBlockRowsItsReaderMayRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	for _, key := range []string{"ACME-1", "ACME-11", "ACME-12", "ACME-2", "ACME-21", "ACME-22", "ACME-3", "ACME-31", "ACME-32",
		"ACME-4", "ACME-41", "ACME-42", "ACME-5", "ACME-51", "ACME-52", "ACME-6", "ACME-61", "ACME-62"} {
		s.issue(key, nil, s.at(0))
	}
	movedAway := func(from, to string, minute int) string {
		moved, _ := s.indexedDocument(from, "note-md", s.at(minute), "A note that moved.\n")
		s.moveDocument(moved, to)
		s.indexedBlockLinks(moved, 2, s.at(minute+1), "A note that moved, indexed again.\n")
		return moved
	}
	retire := func(document string) {
		execFixture(t, s.tx, "version "+document+" twice", `
			insert into artifact_versions (artifact_id, number, authors) values ($1::uuid, 1, '[]'), ($1::uuid, 2, '[]')`, document)
		execFixture(t, s.tx, "retire "+document, `insert into artifact_retirements (artifact_id) values ($1::uuid)`, document)
	}

	movedAway("ACME-11", "ACME-12", 1)
	reused, _ := s.document("ACME-11", "note-md", s.at(3))
	retire(reused)
	s.reserveDocument(reused)

	dropped := movedAway("ACME-21", "ACME-22", 11)
	s.indexedBlockLinks(dropped, 3, s.at(13))
	neverHeld, _ := s.document("ACME-21", "note-md", s.at(14))
	retire(neverHeld)
	s.reserveDocument(neverHeld)

	droppedToo := movedAway("ACME-31", "ACME-32", 21)
	s.indexedBlockLinks(droppedToo, 3, s.at(23))
	removed, _ := s.indexedDocument("ACME-31", "note-md", s.at(24), "A note its document removes.\n")
	s.indexedBlockLinks(removed, 2, s.at(25))
	retire(removed)
	s.reserveDocument(removed)

	movedAway("ACME-41", "ACME-42", 31)
	s.document("ACME-41", "note-md", s.at(33))

	retire(movedAway("ACME-51", "ACME-52", 41))

	hidden := s.reserveDocument(movedAway("ACME-61", "ACME-62", 51))
	readable, _ := s.document("ACME-61", "note-md", s.at(53))
	retire(readable)

	risk := func(list int) string { return "55555555-5555-4555-8555-55555555580" + strconv.Itoa(list) }
	for list, block := range []string{"ACME-11/note-md#b1", "ACME-21/note-md#b1", "ACME-31/note-md#b1", "ACME-41/note-md#b1",
		"ACME-52/note-md#b1", "ACME-61/note-md#b1"} {
		s.placedRisk(risk(list+1), block, "ACME-"+strconv.Itoa(list+1), 60+list)
	}
	s.commit()

	ctx := context.Background()
	alices, bobs := []referencedByReader{referencedByAlice, referencedByAllAlice}, []referencedByReader{referencedByBob, referencedByAllBob}
	pinnedAt := func(issue, version string) string {
		return "parent block " + issue + "/note-md#b1 at dispatch://" + issue + "/artifact/note-md#b-b1@v" + version + ", version " + version + ", key " + issue
	}
	const nothing = "parent none, version none, key none"
	for _, list := range []struct {
		name    string
		number  int
		readers []referencedByReader
		want    string
	}{
		{"a moved document's old row under a retired document reserved for alice", 1, alices, pinnedAt("ACME-11", "2")},
		{"a moved document's old row under a retired document reserved for alice", 1, bobs, nothing},
		{"no old row, under a retired document that never held the block", 2, alices, "parent none, version none, key ACME-21"},
		{"no old row, under a retired document that never held the block", 2, bobs, nothing},
		{"no old row, under a retired document that removed the block", 3, alices, pinnedAt("ACME-31", "1")},
		{"no old row, under a retired document that removed the block", 3, bobs, nothing},
		{"a reserved document's old row under a readable retired document", 6, alices, pinnedAt("ACME-61", "2")},
	} {
		for _, reader := range list.readers {
			t.Run(list.name+"/"+reader.name, func(t *testing.T) {
				for _, read := range readRisk(t, ctx, database.Pool, reader, "ACME-"+strconv.Itoa(list.number), risk(list.number)) {
					if got := parentLine(read.node) + ", version " + versionLine(read.node) + ", key " + keyLine(read.node); got != list.want {
						t.Errorf("%s gives the risk %s, want %s", read.what, got, list.want)
					}
				}
			})
		}
	}
	for _, list := range []struct {
		name   string
		number int
	}{
		{"a live document takes no version from a moved document's old row", 4},
		{"a retired document takes no version at the address it moved to", 5},
	} {
		for _, reader := range append(slices.Clone(alices), bobs...) {
			t.Run(list.name+"/"+reader.name, func(t *testing.T) {
				for _, read := range readRisk(t, ctx, database.Pool, reader, "ACME-"+strconv.Itoa(list.number), risk(list.number)) {
					if got := versionLine(read.node); got != "none" {
						t.Errorf("%s gives the risk %s and the version %s, want no version", read.what, parentLine(read.node), got)
					}
				}
			})
		}
	}
	for _, reader := range bobs {
		t.Run("an old row its reader may not read decides nothing/"+reader.name, func(t *testing.T) {
			with := readRisk(t, ctx, database.Pool, reader, "ACME-6", risk(6))
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the read without the reserved document: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, removal := range hidden.removal {
				execFixture(t, tx, "take "+hidden.name+" away", removal.sql, removal.args...)
			}
			for at, without := range readRisk(t, ctx, tx, reader, "ACME-6", risk(6)) {
				if !reflect.DeepEqual(with[at].node, without.node) {
					t.Errorf("%s gives the risk %s, version %s, key %s; without the reserved document it gives %s, version %s, key %s", without.what,
						parentLine(with[at].node), versionLine(with[at].node), keyLine(with[at].node),
						parentLine(without.node), versionLine(without.node), keyLine(without.node))
				}
			}
		})
	}
}
