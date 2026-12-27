package refs

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const wholeReadListsHiddenRows = false

type blockHolders struct{ alice, bob []string }

func (h blockHolders) of(reader referencedByReader) []string {
	if reservedForAlice(reader) {
		return h.bob
	}
	return h.alice
}

type heldBlockCase struct {
	name, issue, address string
	beside               []string
	backlinks            string
	holders              blockHolders
	hiddenHolder         bool
	outOf, outKind       string
	sizes                []int
}

type heldBlockWorld struct {
	database *store.Store
	registry map[string]nodeKind
	items    []referencedByItem
}

func requireBlocksSeveralReadableDocumentsHeld(t *testing.T, movedSortsFirst bool, takes func(heldBlockCase) bool) {
	t.Helper()
	t.Parallel()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	world := heldBlockWorld{database: database, registry: main2847aebbRegistry(refstest.Main2847aebbClosure(t))}
	reserve := func(document string) {
		world.items = append(world.items, referencedByItem{name: "the rows of refs from the blocks of " + document, hidden: reservedForAlice,
			removal: []referencedByRemoval{{`
				delete from refs r using document_blocks held
				where held.artifact_id = $1::uuid and r.from_kind = 'block' and r.from_id = held.node_id`, []any{document}}}}, s.reserveDocument(document))
	}
	var cases []heldBlockCase
	number := 1
	issue := func() string {
		number++
		key := fmt.Sprintf("ACME-%d", number)
		s.issue(key, nil, s.at(0))
		return key
	}
	on := func(issues ...string) string { return "dispatch://" + strings.Join(issues, " and dispatch://") }
	block := func(address string) string {
		document, id, _ := strings.Cut(address, "#")
		owner, slug, _ := strings.Cut(document, "/")
		return "dispatch://" + owner + "/artifact/" + slug + "#b-" + id
	}
	aged := func(document string, minute int) string {
		execFixture(t, s.tx, "date the blocks written of "+document, `
			update document_blocks set created_at = $2 where artifact_id = $1::uuid and created_at = now()`, document, s.at(minute))
		return document
	}
	documents := 0
	first, last := "ffffffff-ffff-4fff-bfff-%012d", "00000000-0000-4000-8000-%012d"
	if movedSortsFirst {
		first, last = last, first
	}
	document := func(id, issue, slug string, minute int, paragraphs ...string) string {
		documents++
		return aged(s.indexedDocumentWithID(fmt.Sprintf(id, documents), issue, slug, minute, paragraphs...), minute)
	}
	add := func(one heldBlockCase) {
		if one.sizes == nil {
			one.sizes = []int{1, 20}
		}
		if one.outOf == "" {
			one.backlinks = issue()
			for _, from := range append([]string{one.address}, one.beside...) {
				s.mention(BlockNodeKind, from, one.backlinks, s.at(30))
			}
		}
		cases = append(cases, one)
	}
	both := func(holders ...string) blockHolders { return blockHolders{holders, holders} }

	beside := issue()
	besideBlock := beside + "/beside-md#b1"
	hiddenAt := issue()
	hiddenBlock := hiddenAt + "/hidden-md#b1"

	at, to := issue(), issue()
	alone, several, besideHidden, long := issue(), issue(), issue(), issue()
	unreachedSeveral := issue()
	moved := document(first, at, "two-md", 1, "A note[^1] that moved, on "+on(alone, several, besideHidden, long)+".\n")
	s.moveDocument(moved, to)
	standing := document(last, at, "two-md", 2, "A note at the reused address, on "+on(alone, several, besideHidden, long)+".\n")
	address := at + "/two-md#b1"
	add(heldBlockCase{name: "one address, a moved document and one at the address", issue: alone, address: address, holders: both(moved, standing)})
	add(heldBlockCase{name: "several addresses, a moved document none names and one at the address", issue: several, address: address, beside: []string{besideBlock}, holders: both(standing)})
	for range referencedByFirstChecks {
		s.mention(graphstore.KindIssue, issue(), long, s.at(17))
	}
	add(heldBlockCase{name: "several addresses, each in a batch of its own on the page", issue: long, address: address,
		beside: []string{besideBlock}, holders: both(standing), sizes: []int{20}})
	add(heldBlockCase{name: "one address beside a block reserved for alice", issue: besideHidden, address: address, beside: []string{hiddenBlock},
		holders: blockHolders{alice: []string{standing}, bob: []string{moved, standing}}})

	reachedAt, reachedTo, reached := issue(), issue(), issue()
	reachedMoved := document(first, reachedAt, "reached-md", 3, "A note[^1] that moved.\n")
	s.moveDocument(reachedMoved, reachedTo)
	reachedStanding := document(last, reachedAt, "reached-md", 4, "A note at the reused address, on "+on(reached)+".\n")
	s.indexedBlockLinks(reachedMoved, 2, s.at(5), "A note[^1] that moved, indexed again.\n", "A second note, on "+on(reached)+".\n")
	aged(reachedMoved, 5)
	add(heldBlockCase{name: "several addresses, a moved document one of them names and one at the address", issue: reached,
		address: reachedAt + "/reached-md#b1", beside: []string{reachedTo + "/reached-md#b2"}, holders: both(reachedStanding, reachedMoved)})

	leftAt, left := issue(), issue()
	older := document(first, leftAt, "left-md", 6, "The older note[^1], on "+on(left, unreachedSeveral)+".\n")
	s.moveDocument(older, issue())
	newer := document(last, leftAt, "left-md", 7, "The newer note, on "+on(left, unreachedSeveral)+".\n")
	s.moveDocument(newer, issue())
	add(heldBlockCase{name: "one address two documents left", issue: left, address: leftAt + "/left-md#b1", holders: both(older, newer)})
	add(heldBlockCase{name: "several addresses, none names a document that left", issue: unreachedSeveral, address: leftAt + "/left-md#b1", beside: []string{besideBlock}})

	passedAt, passedTo, passed := issue(), issue(), issue()
	unreached := document(first, passedAt, "passed-md", 8, "The older note[^1], on "+on(passed)+".\n")
	s.moveDocument(unreached, issue())
	follower := document(last, passedAt, "passed-md", 9, "The newer note.\n")
	s.moveDocument(follower, passedTo)
	s.indexedBlockLinks(follower, 2, s.at(10), "The newer note, indexed again.\n", "A second note, on "+on(passed)+".\n")
	aged(follower, 10)
	add(heldBlockCase{name: "several addresses, one names the newer of two documents that left", issue: passed,
		address: passedAt + "/passed-md#b1", beside: []string{passedTo + "/passed-md#b2"}, holders: both(follower)})

	hiddenMovedAt, hiddenMoved := issue(), issue()
	reservedMoved := document(first, hiddenMovedAt, "reserved-md", 11, "A note[^1] that moved, on "+on(hiddenMoved)+".\n")
	s.moveDocument(reservedMoved, issue())
	reserve(reservedMoved)
	openStanding := document(last, hiddenMovedAt, "reserved-md", 12, "A note at the reused address, on "+on(hiddenMoved)+".\n")
	add(heldBlockCase{name: "one address, a moved document reserved for alice", issue: hiddenMoved, address: hiddenMovedAt + "/reserved-md#b1", hiddenHolder: true,
		holders: blockHolders{alice: []string{reservedMoved, openStanding}, bob: []string{openStanding}}})

	hiddenStandingAt, hiddenStanding, hiddenStandingSeveral := issue(), issue(), issue()
	openMoved := document(first, hiddenStandingAt, "taken-md", 13, "A note[^1] that moved, on "+on(hiddenStanding, hiddenStandingSeveral)+".\n")
	s.moveDocument(openMoved, issue())
	reservedStanding := document(last, hiddenStandingAt, "taken-md", 14, "A note at the reused address, on "+on(hiddenStanding, hiddenStandingSeveral)+".\n")
	reserve(reservedStanding)
	add(heldBlockCase{name: "one address, a document at it reserved for alice", issue: hiddenStanding, address: hiddenStandingAt + "/taken-md#b1", hiddenHolder: true,
		holders: blockHolders{alice: []string{openMoved, reservedStanding}, bob: []string{openMoved}}})
	add(heldBlockCase{name: "several addresses, a document at one reserved for alice", issue: hiddenStandingSeveral, address: hiddenStandingAt + "/taken-md#b1", beside: []string{besideBlock}, hiddenHolder: true,
		holders: blockHolders{alice: []string{reservedStanding}}})

	hiddenBlockAt, hiddenMovedBlock := issue(), issue()
	blockMoved := document(first, hiddenBlockAt, "block-md", 15, "A note[^1] that moved.\n")
	s.moveDocument(blockMoved, issue())
	s.indexedBlockLinks(blockMoved, 2, s.at(16), "A note[^1] that moved, indexed again.\n")
	aged(blockMoved, 16)
	world.items = append(world.items, s.reserveBlock(blockMoved, "b1"))
	blockStanding := document(last, hiddenBlockAt, "block-md", 17, "A note at the reused address, on "+on(hiddenMovedBlock)+".\n")
	add(heldBlockCase{name: "one address, a moved block reserved for alice", issue: hiddenMovedBlock, address: hiddenBlockAt + "/block-md#b1",
		holders: blockHolders{alice: []string{blockMoved, blockStanding}, bob: []string{blockStanding}}})

	document(last, beside, "beside-md", 18, "A note beside, on "+on(several, unreachedSeveral, hiddenStandingSeveral, long)+".\n")
	reserve(document(last, hiddenAt, "hidden-md", 19, "A hidden note, on "+on(besideHidden)+".\n"))

	target := func(name string, holders blockHolders, address string, others ...string) {
		from := issue()
		cited := block(address)
		for _, other := range others {
			cited += " and " + block(other)
		}
		add(heldBlockCase{name: name, issue: from, address: address, holders: holders, outKind: graphstore.KindArtifact,
			outOf: document(last, from, "cites-md", 20, "A note on "+cited+".\n")})
	}
	add(heldBlockCase{name: "the block a lens stands on", address: address, holders: both(moved, standing), outKind: graphstore.KindLens,
		outOf: s.placedReasoning(graphstore.KindLens, documents, address, issue())})
	target("a link's target", both(standing), address)
	target("a link's target beside another", both(standing), address, besideBlock)
	target("a link's target beside a hidden one", both(standing), address, hiddenBlock)
	target("a link's target, two documents left and a looked-up address names neither", both(), leftAt+"/left-md#b1")
	target("a link's target, a looked-up address names the newer of two that left", both(follower), passedAt+"/passed-md#b1", passedTo+"/passed-md#b2")
	target("a link's target, a moved document reserved for alice", both(openStanding), hiddenMovedAt+"/reserved-md#b1")
	target("a link's target, a document at it reserved for alice", blockHolders{alice: []string{reservedStanding}}, hiddenStandingAt+"/taken-md#b1")
	s.commit()
	cases = slices.DeleteFunc(cases, func(one heldBlockCase) bool { return !takes(one) })

	for _, one := range cases {
		for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
			t.Run(one.name+"/"+reader.name, func(t *testing.T) {
				if one.outOf != "" {
					world.requireEdges(t, reader, one, Query{Origins: closureOrigins, Direction: "out", Kind: one.outKind, ID: one.outOf}, one.holders.of(reader))
					return
				}
				world.requireBacklinks(t, reader, one)
				world.requireEdges(t, reader, one, Query{Origins: closureOrigins, Direction: "in", Kind: graphstore.KindIssue, ID: one.issue}, one.holders.of(reader))
				for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
					query := referencedByQueryFor(one.issue, surface, reader)
					whole := referencedByOracle(t, database.Pool, reader.actor(), query)
					want := referencedByR3(t, database.Pool, reader, query, 16, world.items...)
					for _, size := range one.sizes {
						if !wholeReadListsHiddenRows || !reservedForAlice(reader) {
							requirePagesJoinTo(t, context.Background(), database.Pool, reader.actor(), query, size, whole)
						}
						requireR3(t, context.Background(), database.Pool, reader, query, size, 16, want)
					}
				}
			})
		}
	}
	lookedUpAlone := slices.DeleteFunc(slices.Clone(cases), func(one heldBlockCase) bool {
		return one.outOf != "" || !strings.HasPrefix(one.name, "one address")
	})
	if len(lookedUpAlone) == 0 {
		return
	}
	for _, reader := range []referencedByReader{referencedByAlice, referencedByBob} {
		t.Run("a block read alone/"+reader.name, func(t *testing.T) {
			for _, one := range lookedUpAlone {
				holders := one.holders.of(reader)
				if strings.Contains(one.name, "beside a block reserved") {
					holders = one.holders.bob
				}
				got, found, err := Node(context.Background(), database.Pool, reader.actor(), BlockNodeKind, one.address, true)
				if err != nil || !found {
					t.Fatalf("read the block %s: found %t, error %v", one.address, found, err)
				}
				world.without(t, reader, func(tx pgx.Tx) {
					if want := world.holder(t, tx, reader, one.address, holders[0]).GraphNode; !reflect.DeepEqual(got, want) {
						t.Errorf("the block %s is of %s; want %s\n%#v\n%#v", one.address, got.Ref, want.Ref, got, want)
					}
				})
			}
		})
	}
}

func heldBlockLinkedAlone(one heldBlockCase) bool { return one.outOf == "" && len(one.beside) == 0 }

func heldBlockLinkedWithOthers(one heldBlockCase) bool { return one.outOf == "" && len(one.beside) > 0 }

func heldBlockLinkedTo(one heldBlockCase) bool { return one.outOf != "" }

// Several readable documents can hold one block address: a block keeps the address it was first
// indexed at when its document moves, and another document can take that address. Every read that
// resolves the block names one of them, as the source of a link and as its target. One address
// looked up takes a document that moved away before the one at the address. Several take the one at
// the address, or else a moved one whose own address is looked up too, so a moved document that no
// looked-up address reaches is no holder there. The oldest block row is first among moved ones.
//
// The backlinks read lists a document in place of its blocks, so it resolves one only as the source
// of a row of refs that names the block itself. Such a row names no writer, so a document hidden from
// the reader at its address hides it. The whole read out of a document looks up the
// document's own blocks with its targets, so it always looks up several.
//
// The page checks a list in batches and names what its whole list names.
//
// main 2847aebb states no order. Each case reads its answer in the reader's world without the rows
// hidden from him, holds the document it names to be one of the holders, in that same lookup, and
// then requires the answer to be main's with the first holder in that document's place: its ref,
// issue key, excerpt and grouping. Where no holder qualifies, neither answer has the row. Where
// wholeReadListsHiddenRows, the whole read and the backlinks read still list a row their reader may
// not read: it keeps main's answer, and decides no other row's.
func TestALinkFromABlockSeveralReadableDocumentsHeldNamesOneOfThem(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, false, heldBlockLinkedAlone)
}

func TestALinkFromABlockSeveralReadableDocumentsHeldNamesOneOfThemWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, true, heldBlockLinkedAlone)
}

func TestALinkFromABlockSeveralReadableDocumentsHeldNamesOneOfThemBesideOtherBlocks(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, false, heldBlockLinkedWithOthers)
}

func TestALinkFromABlockSeveralReadableDocumentsHeldNamesOneOfThemBesideOtherBlocksWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, true, heldBlockLinkedWithOthers)
}

func TestALinkToABlockSeveralReadableDocumentsHeldNamesOneOfThem(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, false, heldBlockLinkedTo)
}

func TestALinkToABlockSeveralReadableDocumentsHeldNamesOneOfThemWhereTheMovedOnesIDIsFirst(t *testing.T) {
	requireBlocksSeveralReadableDocumentsHeld(t, true, heldBlockLinkedTo)
}

// An address bob may not read, since its document is of a private project, decides nothing about the
// address beside it: he gets the document that moved away, as in a list of that one address, where
// alice, who looks up both, gets the one at the address. The addresses are the sources of two links
// into an issue, on the whole read, the page and, for rows of refs, the backlinks read, and the two
// targets of a lens, one that it stands on and one that its text links. A private document that
// moved away from an address is no holder of it for bob, and one that its text alone links counts
// for him, as the address of a block no document holds does.
func TestAnAddressOfAPrivateProjectDecidesNoOtherAddressesHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	s := beginReferencedBySeed(t, database)
	createReferenceProject(t, s.tx, "ACME")
	createPrivateReferenceProject(t, s.tx, "PRIV")
	const at, to, list, backlinks, owner, linkedFrom, left = "ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5", "ACME-6", "ACME-7"
	for _, key := range []string{at, to, list, backlinks, owner, linkedFrom, left, "PRIV-1"} {
		s.issue(key, nil, s.at(0))
	}
	cites := "on dispatch://" + list + ".\n"
	moved, _ := s.indexedDocument(at, "two-md", s.at(1), "A note that moved, "+cites)
	s.moveDocument(moved, to)
	s.indexedDocument(at, "two-md", s.at(2), "A note at the reused address, "+cites)
	private, _ := s.documentIn("PRIV", "PRIV-1", "private-md", s.at(3))
	s.indexedBlockLinks(private, 1, s.at(3), "A private note, "+cites)
	const address, hidden = at + "/two-md#b1", "PRIV-1/private-md#b1"
	s.mention(BlockNodeKind, address, backlinks, s.at(4))
	s.mention(BlockNodeKind, hidden, backlinks, s.at(4))
	lens := s.placedReasoning(graphstore.KindLens, 1, hidden, owner)
	textLink := func(kind, id, target string) {
		execFixture(t, s.tx, "link "+target+" from "+id, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ($1, $2, 'block', $3, 'mentions', $4)`, kind, id, target, s.at(5))
	}
	textLink(graphstore.KindLens, lens, address)
	linking := s.comment(linkedFrom, nil, s.at(5))
	textLink("comment", linking, address)
	textLink("comment", linking, hidden)

	gone, _ := s.indexedDocument(at, "left-md", s.at(6), "A private note that moved, on dispatch://"+left+".\n")
	execFixture(t, s.tx, "move left-md to PRIV-1", `update artifacts set issue_key = 'PRIV-1', project_key = 'PRIV' where id = $1::uuid`, gone)
	s.indexedDocument(at, "left-md", s.at(7), "A note at the address it left, on dispatch://"+left+".\n")
	s.commit()

	const movedRef, standingRef = "dispatch://" + to + "/artifact/two-md#b-b1", "dispatch://" + at + "/artifact/two-md#b-b1"
	const goneRef, leftRef = "dispatch://PRIV-1/artifact/left-md#b-b1", "dispatch://" + at + "/artifact/left-md#b-b1"
	for _, read := range []struct {
		reader                               referencedByReader
		source, target, textTarget, reserved string
	}{
		{referencedByAlice, standingRef, standingRef, standingRef, goneRef},
		{referencedByBob, movedRef, movedRef, standingRef, leftRef},
	} {
		t.Run(read.reader.name, func(t *testing.T) {
			who := read.reader.actor()
			edges := func(direction, kind, id string) []Edge {
				t.Helper()
				edges, err := Edges(ctx, database.Pool, who, Query{Origins: closureOrigins, Direction: direction, Kind: kind, ID: id})
				if err != nil {
					t.Fatalf("read the edges %s %s %s: %v", direction, kind, id, err)
				}
				return edges
			}
			require := func(what, id, want string, edges []Edge) {
				t.Helper()
				at := slices.IndexFunc(edges, func(edge Edge) bool { return edge.Node.ID == id })
				if at < 0 {
					t.Fatalf("%s holds no row of %s: %s", what, id, edgeNames(edges))
				}
				if got := edges[at].Node.Ref; got != want {
					t.Errorf("%s gives the block %s of %s; want %s", what, id, got, want)
				}
			}
			require("the whole read into an issue", address, read.source, edges("in", graphstore.KindIssue, list))
			require("the whole read into an issue", at+"/left-md#b1", read.reserved, edges("in", graphstore.KindIssue, left))
			require("the whole read out of a lens", address, read.target, edges("out", graphstore.KindLens, lens))
			require("the whole read out of a comment", address, read.textTarget, edges("out", "comment", linking))
			for _, surface := range []ReferencedBySurface{ReferencedByHeader, ReferencedByDetails} {
				page, _ := joinPages(t, ctx, database.Pool, who, referencedByQueryFor(list, surface, read.reader), 1)
				require("the "+string(surface)+" page", address, read.source, page)
			}
			references, err := Closure(ctx, database.Pool, who, backlinks, closureOrigins)
			if err != nil {
				t.Fatalf("read the references of %s: %v", backlinks, err)
			}
			if got := linkedFromNode(t, references, address).Ref; got != read.source {
				t.Errorf("the backlinks read gives the block %s of %s; want %s", address, got, read.source)
			}
		})
	}
}

func (w heldBlockWorld) without(t *testing.T, reader referencedByReader, read func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the world without what %s may not read: %v", reader.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, item := range w.items {
		if !item.hidden(reader) {
			continue
		}
		for _, removal := range item.removal {
			execFixture(t, tx, "take away "+item.name, removal.sql, removal.args...)
		}
	}
	read(tx)
}

func (w heldBlockWorld) holder(t *testing.T, tx pgx.Tx, reader referencedByReader, address, document string) resolvedNode {
	t.Helper()
	ctx := context.Background()
	alone, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the world with one holder of %s: %v", address, err)
	}
	defer func() { _ = alone.Rollback(ctx) }()
	execFixture(t, alone, "leave "+address+" one holder", `delete from document_blocks where node_id = $1 and artifact_id <> $2::uuid`, address, document)
	nodes, err := main2847aebbResolve(ctx, alone, reader.actor(), true, []edgeRow{{otherKind: BlockNodeKind, otherID: address}}, w.registry)
	if err != nil {
		t.Fatalf("read %s of its one holder as main 2847aebb: %v", address, err)
	}
	node, found := nodes[[2]string{BlockNodeKind, address}]
	if !found {
		t.Fatalf("main 2847aebb resolves no block at %s of its one holder %s", address, document)
	}
	return node
}

func (w heldBlockWorld) first(t *testing.T, tx pgx.Tx, reader referencedByReader, what, address string, holders []string, main *model.GraphNode) *resolvedNode {
	t.Helper()
	if len(holders) == 0 {
		if main != nil {
			t.Fatalf("%s: main 2847aebb names %s; the seed means no holder", what, main.Ref)
		}
		return nil
	}
	refs := make([]string, len(holders))
	for at, document := range holders {
		refs[at] = w.holder(t, tx, reader, address, document).Ref
	}
	if main == nil || !slices.Contains(refs, main.Ref) {
		t.Fatalf("%s: main 2847aebb names %+v; the seed means one of %v", what, main, refs)
	}
	t.Logf("%s: main 2847aebb names %s, the order %s", what, main.Ref, refs[0])
	winner := w.holder(t, tx, reader, address, holders[0])
	return &winner
}

func (w heldBlockWorld) listing(without pgx.Tx) BatchQueryer {
	if wholeReadListsHiddenRows {
		return w.database.Pool
	}
	return without
}

func (w heldBlockWorld) requireBacklinks(t *testing.T, reader referencedByReader, one heldBlockCase) {
	t.Helper()
	ctx := context.Background()
	got, err := Closure(ctx, w.database.Pool, reader.actor(), one.backlinks, closureOrigins)
	if err != nil {
		t.Fatalf("read the references of %s: %v", one.backlinks, err)
	}
	w.without(t, reader, func(tx pgx.Tx) {
		answer := func(q store.Queryer) (References, int) {
			t.Helper()
			references, err := main2847aebbClosure(t, ctx, q, reader.actor(), one.backlinks, closureOrigins)
			if err != nil {
				t.Fatalf("read the references of %s as main 2847aebb: %v", one.backlinks, err)
			}
			return references, slices.IndexFunc(references.LinkedFrom, func(link model.ReferenceLink) bool { return link.Node.ID == one.address })
		}
		holders := one.holders.of(reader)
		unwritten := one.hiddenHolder && reservedForAlice(reader)
		if unwritten {
			holders = nil
		}
		main, at := answer(tx)
		var named *model.GraphNode
		if at >= 0 {
			named = &main.LinkedFrom[at].Node
		}
		winner := w.first(t, tx, reader, "the backlinks read", one.address, holders, named)
		if unwritten && wholeReadListsHiddenRows && len(one.holders.of(reader)) > 0 {
			readable := w.holder(t, tx, reader, one.address, one.holders.of(reader)[0])
			winner = &readable
		}
		want, at := answer(w.listing(tx))
		if winner != nil {
			want.LinkedFrom[at].Node, want.LinkedFrom[at].Name = winner.GraphNode, winner.name(closureOrigins)
		}
		if got, want := marshalReferences(t, got), marshalReferences(t, want); got != want {
			t.Errorf("the backlinks read of %s is\n%s\nwant\n%s", one.backlinks, got, want)
		}
	})
}

func (w heldBlockWorld) requireEdges(t *testing.T, reader referencedByReader, one heldBlockCase, query Query, holders []string) {
	t.Helper()
	ctx := context.Background()
	got, err := Edges(ctx, w.database.Pool, reader.actor(), query)
	if err != nil {
		t.Fatalf("read the edges %s %s: %v", query.Direction, query.ID, err)
	}
	w.without(t, reader, func(tx pgx.Tx) {
		answer := func(q BatchQueryer) ([]edgeRow, map[[2]string]resolvedNode) {
			t.Helper()
			rows, err := readEdgeRows(ctx, q, reader.actor(), query)
			if err != nil {
				t.Fatalf("read the edge rows %s %s: %v", query.Direction, query.ID, err)
			}
			lookups := slices.Clone(rows)
			for _, row := range rows {
				if row.atBlock != nil {
					lookups = append(lookups, edgeRow{otherKind: BlockNodeKind, otherID: *row.atBlock})
				}
			}
			nodes, err := main2847aebbResolve(ctx, q, reader.actor(), query.Direction == "out", lookups, w.registry)
			if err != nil {
				t.Fatalf("resolve the edges %s %s as main 2847aebb: %v", query.Direction, query.ID, err)
			}
			return rows, nodes
		}
		key := [2]string{BlockNodeKind, one.address}
		_, main := answer(tx)
		var named *model.GraphNode
		if node, found := main[key]; found {
			named = &node.GraphNode
		}
		winner := w.first(t, tx, reader, "the whole read", one.address, holders, named)
		rows, nodes := answer(w.listing(tx))
		if winner != nil {
			nodes[key] = *winner
		}
		want := []Edge{}
		for _, row := range rows {
			node, found := nodes[[2]string{row.otherKind, row.otherID}]
			if !found {
				continue
			}
			edge := Edge{GraphEdge: model.GraphEdge{Kind: row.kind, Direction: query.Direction, Node: node.GraphNode, CreatedAt: row.createdAt, SourceSeq: row.sourceSeq}}
			if row.atBlock != nil {
				at := nodes[[2]string{BlockNodeKind, *row.atBlock}].GraphNode
				edge.Block = &at
			}
			if excerpt := excerptOf(node, query.Origins); excerpt != nil {
				edge.ReplaceExcerpt(excerpt, excerptSourceOf(node))
			}
			want = append(want, edge)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the whole read %s %s is\n%s\nwant\n%s", query.Direction, query.ID, edgeRefs(got), edgeRefs(want))
		}
	})
}

func edgeRefs(edges []Edge) string {
	lines := make([]string, len(edges))
	for at, edge := range edges {
		lines[at] = fmt.Sprintf("%s %s %s %+v %+v", edge.Kind, edge.Node.ID, edge.Node.Ref, edge.Node, edge.Excerpt)
	}
	return strings.Join(lines, "\n")
}
