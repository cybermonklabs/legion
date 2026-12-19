package docs

import (
	"context"
	"fmt"
	"math"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// settlementSpellingRounds is how many spelling repairs one settlement writes into its room before
// it defers (repairSpellings).
const settlementSpellingRounds = 2

// repairSpellings brings the room to the tree the nearest spelling of read, the read its version is
// rendered from, reads back as: each shape of the five writers that write their
// text as it stands that no markdown spells, and, where the rendering passes the document byte
// bound and the fallbacks bring it within, each node a fallback took (settlementSpelling).
// Settlement weighs nothing, so a rendering the fallbacks cannot bring within the bound is stored
// in its faithful spelling, as the base stores its own past the bound. A read that holds no loss is
// the read the version is rendered from. Otherwise the repair is computed, checked and written in
// one transaction of the room's document (repairSpelling), stored, broadcast, and the room read
// again, at an exact commit position, which a peer's edit can land in: that read is checked in turn.
// Where the repair's update would pass the decode cap, it writes nothing, and the settlement
// versions the read's spelling within the byte bound, the tree unchanged (capped, cappedSpelling).
// A round that finds a commit landed after the state it read writes nothing and starts again from a
// read (restart). After settlementSpellingRounds rounds whose following read still holds a loss, the
// settlement defers: it versions nothing, commits the repairs it wrote, leaves the document owing a
// settlement and arms one once it has committed (commitVersion).
func (st *settlement) repairSpellings(ctx context.Context, read settlementRead) (settlementRead, error) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	for round := 0; ; round++ {
		// A tree the renderer refuses is the version's own refusal (commitVersion).
		if spelling, err := settlementSpelling(read.tree); err != nil || len(spelling.Losses) == 0 {
			return read, nil
		}
		if round == settlementSpellingRounds {
			st.deferred = true
			return read, nil
		}
		var repair spellingRepair
		slot, update, err := s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
			var repairErr error
			repair, repairErr = st.repairSpelling(doc, origin)
			return repairErr
		})
		st.keep(slot, update)
		if err != nil {
			return read, fmt.Errorf("write a document's spelling: %w", err)
		}
		if slot == nil && repair.capped {
			// A tree the renderer refuses is the version's own refusal, and one that holds no shape
			// of the five writers any more is versioned as rendered.
			if spelling, err := cappedSpelling(st.versioned); err == nil && spelling.Rendered {
				st.capped = &spelling
			}
			return read, nil
		}
		if slot != nil {
			if err := ledger.storeRepair(ctx, tx, room, st.cursor, update); err != nil {
				return read, fmt.Errorf("store a document's spelling: %w", err)
			}
			if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
				return read, fmt.Errorf("broadcast a document's spelling: %w", err)
			}
			st.repaired = append(st.repaired, repair.written...)
		}
		if read, err = s.readSettlementTree(st.state, st.doc, room, s.afterSettleAuthorsTake, true); err != nil {
			return read, err
		}
		if err := ledger.flushThrough(ctx, tx, room, read.point); err != nil {
			return read, fmt.Errorf("store the room's updates through the settlement's spelled read: %w", err)
		}
		st.versioned = read.tree
	}
}

// settlementSpelling is tree as settlement stores it (pmdoc.Spell): within the document byte bound
// where the fallbacks bring it there, and in its faithful spelling otherwise.
func settlementSpelling(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes).Spell(tree)
}

// cappedSpelling is what a settlement versions of tree, the read it versions with no repair because
// the repair's update would pass the decode cap: tree's rendering within the document byte bound,
// tree unchanged (pmdoc.Form.Unspelled), as the base versions the room in its own bytes, which fit,
// while the room and the history keep the written tree. Its losses are what that rendering stores
// otherwise than written, each shape no markdown spells with CauseDecodeCap and each fallback with
// CauseBoundAndDecodeCap.
func cappedSpelling(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return pmdoc.Form{}.Unspelled().Within(pmdoc.MaxDocumentBytes).Spell(tree)
}

// spellingRepair is what one round of a settlement's spelling repair (repairSpelling) did: wrote
// the repair (written, its losses), skipped it because its update would pass the decode cap
// (capped), found a commit after the state it read and so wrote nothing and starts again
// (restart), or found nothing to repair.
type spellingRepair struct {
	written []pmdoc.Loss
	capped  bool
	restart bool
}

// repairSpelling writes the spelling of doc's tree as it stands into doc, in one transaction, which
// holds the document's lock that a peer's update takes too, so no peer lands between the read, the
// check and the write: the tree is read inside it (treeOfTransaction) and spelled
// (settlementSpelling).
//
// Before the transaction it opens an update log on doc (crdt.Doc.OpenUpdateLog) and then reads
// doc's state vector and how many structs doc holds; inside it, it drains the log, which takes no
// lock. The first transaction to commit after the log opened recorded doc's whole state just
// before it as the log's base, and the log holds every update committed after it. A drain holding
// any update says a commit landed after those reads, whose splits of runs the room already held no
// count of its own structs shows: the round writes nothing and the settlement starts again from its
// read (restart), a round of its two (repairSpellings). An empty drain says the reads are the
// room's state at this transaction's start, the base itself, so the estimate is taken on that
// state: the sum of its clocks, of twice the structs it holds parked, which no clock counts and the
// room's encode writes each with at most one skip struct before it, and of the clocks a fresh write
// of each block the repair replaces takes (pmdoc.ItemCount). Each struct of the store takes at
// least one clock, so the sum bounds from above the structs the room's encode holds after the
// repair: where it is within the decode cap, the repair is written (pmdoc.Update). Where it passes
// the cap, the repair is judged by a sound bound of the structs the room's next encode holds
// (repairBound) and written only where that is within the cap; otherwise it writes nothing. The
// estimate never authorizes a loss: it only decides whether the bound is computed. The log is
// closed as the round ends.
func (st *settlement) repairSpelling(doc *crdt.Doc, origin any) (repair spellingRepair, err error) {
	s, room := st.service, st.room
	s.spellingRepairs.rounds.Add(1)
	log := doc.OpenUpdateLog()
	defer log.Close()
	var clocks uint64
	for _, clock := range doc.StateVector() {
		clocks += clock
	}
	// The structs the room's own encoding writes: a whole V1 encode writes one struct for each the
	// store holds (crdt encodeV1Locked), and merges each parked struct in beside it, with at most
	// one skip struct before it.
	parked := 2 * doc.PendingStats().Items
	structs := doc.StructCount() + parked
	if s.afterSettleStateRead != nil {
		s.afterSettleStateRead(room)
	}
	fragment := doc.GetXmlFragment(fragmentName)
	err = doc.TransactE(func(txn *crdt.Transaction) error {
		live, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		spelling, err := settlementSpelling(live)
		if err != nil || len(spelling.Losses) == 0 {
			return nil
		}
		base, updates := log.Drain()
		if len(updates) > 0 {
			repair.restart = true
			return nil
		}
		replaced := 0
		for index, block := range spelling.Tree.Children {
			if index < len(live.Children) && block == live.Children[index] {
				continue
			}
			items, err := pmdoc.ItemCount(block)
			if err != nil {
				return err
			}
			replaced += items
		}
		if clocks+uint64(parked)+uint64(replaced) > maxUpdateItems {
			s.spellingRepairs.bounds.Add(1)
			bound, err := repairBound(base, structs, spelling.Tree)
			if err != nil {
				return err
			}
			repair.capped = bound > maxUpdateItems
		}
		if s.afterSettleRepairChecked != nil {
			s.afterSettleRepairChecked(room)
		}
		if repair.capped {
			return nil
		}
		repair.written = spelling.Losses
		return pmdoc.Update(txn, fragment, spelling.Tree)
	}, origin)
	return repair, err
}

// repairBound is a sound bound of the structs the room's next encode holds once the repair writing
// tree is written, judged on base, the log's record of the room's own encoding at the repair's
// transaction's start (crdt.UpdateLog), which an empty drain makes the room's state. It is the sum
// of:
//   - structs, the structs that encoding writes: the groups the decoder counts in it, which are
//     the room's own and never a replay's - a replay joins runs the live document keeps apart (ygo
//     crdt/clone.go);
//   - the structs of the one update the repair writes into a probe holding base (newDocumentCopy),
//     the same diff of the same tree on the same state the room's write makes (pmdoc.Update). The
//     room writes it with its own client, which merges at least as many of those structs as the
//     probe's fresh one does;
//   - two for each range that update deletes, since a deletion inside a run splits it into at most
//     three structs, and the update's delete set holds each range the repair deletes;
//   - one for each place it inserts at (readRepairUpdate), since an insertion inside a run splits
//     it once, and the probe's runs join the room's, so an insertion inside one of the room's runs
//     lies inside one of the probe's, and the origin of its first item is a clock base holds.
//
// Neither a deleted range nor a place is checked for lying inside a run: ygo exposes no struct of a
// document, so each is taken as splitting one, which the bound's slack holds.
//
// A base of more structs than one update may carry is one ygo refuses to apply (crdt.ApplyUpdateV1):
// the room's encode passes the cap already, and no probe is built for it. A base a probe does not
// load leaves no state to write the repair on. Either takes the only bound left, the largest count,
// which passes the cap.
func repairBound(base []byte, structs int, tree *pmdoc.Node) (uint64, error) {
	if structs > maxUpdateItems {
		return math.MaxUint64, nil
	}
	probe := newDocumentCopy()
	if crdt.ApplyUpdateV1(probe, base, nil) != nil {
		return math.MaxUint64, nil
	}
	before := probe.StateVector()
	var update []byte
	stop := probe.OnUpdate(func(written []byte, _ any) { update = written })
	fragment := probe.GetXmlFragment(fragmentName)
	err := probe.TransactE(func(txn *crdt.Transaction) error {
		return pmdoc.Update(txn, fragment, tree)
	})
	stop()
	if err != nil {
		return 0, fmt.Errorf("write the repair into its probe: %w", err)
	}
	if update == nil {
		return uint64(structs), nil
	}
	read, err := readRepairUpdate(update, before)
	if err != nil {
		return 0, err
	}
	return uint64(structs) + read.structs + 2*read.deleted + read.places, nil
}

// repairUpdate is what repairBound reads of the update a repair writes into its probe
// (readRepairUpdate): the structs it holds, the ranges its delete set holds, and the places it
// inserts at.
type repairUpdate struct {
	structs, deleted, places uint64
}

// The fields of a V1 struct's info byte (crdt encodeItem): whether an origin, a right origin and a
// key follow, and the kind of its content, where 0 is a GC struct and 10 a skip struct.
const (
	structHasOrigin      = 0x80
	structHasRightOrigin = 0x40
	structHasKey         = 0x20
	structContent        = 0x1f
)

// readRepairUpdate reads update, a V1 update of one local transaction on a state whose state vector
// is before: its structs, its delete set's ranges, and its places. A place is a run of items the
// update inserts with one origin, and the origin of its first item is a clock before holds. Every
// other item's origin is one of the update's own, as the next of a run or in a type the update
// makes, or it has none, at the start of its parent or as a key's first value: it lands inside no
// struct the state held. ygo exposes no item of an update with its origin
// (crdt.ContentIDsFromUpdateV1 gives its ranges alone), so the update is read with ygo's decoder,
// each item's content skipped as crdt decodeContent reads it.
func readRepairUpdate(update []byte, before crdt.StateVector) (repairUpdate, error) {
	var read repairUpdate
	r := updateReader{Decoder: encoding.NewDecoder(update)}
	for clients := r.varUint(); clients > 0 && r.err == nil; clients-- {
		structs := r.varUint()
		read.structs += structs
		r.varUint() // the group's client
		r.varUint() // its first clock
		for ; structs > 0 && r.err == nil; structs-- {
			if r.opensPlace(before) {
				read.places++
			}
		}
	}
	for clients := r.varUint(); clients > 0 && r.err == nil; clients-- {
		r.varUint() // the client
		ranges := r.varUint()
		read.deleted += ranges
		for ; ranges > 0 && r.err == nil; ranges-- {
			r.varUint() // the range's clock
			r.varUint() // its length
		}
	}
	if r.err != nil {
		return repairUpdate{}, fmt.Errorf("read the repair's update: %w", r.err)
	}
	return read, nil
}

// updateReader reads the fields of a V1 update, keeping the first error its decoder gives, after
// which every read gives nothing.
type updateReader struct {
	*encoding.Decoder
	err error
}

func (r *updateReader) varUint() uint64 {
	if r.err != nil {
		return 0
	}
	value, err := r.ReadVarUint()
	r.err = err
	return value
}

func (r *updateReader) octet() byte {
	if r.err != nil {
		return 0
	}
	value, err := r.ReadUint8()
	r.err = err
	return value
}

func (r *updateReader) skipString() {
	if r.err == nil {
		_, r.err = r.ReadVarString()
	}
}

func (r *updateReader) skipAny() {
	if r.err == nil {
		_, r.err = r.ReadAny()
	}
}

// opensPlace reads one struct, and reports whether it is an item whose origin is a clock before
// holds, the first of a place (readRepairUpdate).
func (r *updateReader) opensPlace(before crdt.StateVector) bool {
	info := r.octet()
	content := info & structContent
	if content == 0 || content == 10 {
		r.varUint() // its length
		return false
	}
	opens := false
	if info&structHasOrigin != 0 {
		client, clock := r.varUint(), r.varUint()
		opens = clock < before.Clock(crdt.ClientID(client))
	}
	if info&structHasRightOrigin != 0 {
		r.varUint()
		r.varUint()
	}
	// An item with neither origin names its parent, a root by its name or a type by its item's id,
	// and its key.
	if info&(structHasOrigin|structHasRightOrigin) == 0 {
		if r.octet() == 1 {
			r.skipString()
		} else {
			r.varUint()
			r.varUint()
		}
		if info&structHasKey != 0 {
			r.skipString()
		}
	}
	r.skipContent(content)
	return opens && r.err == nil
}

// skipContent skips an item's content of kind, as crdt decodeContent reads it.
func (r *updateReader) skipContent(kind byte) {
	switch kind {
	case 1: // deleted: its length
		r.varUint()
	case 2: // JSON: a count, then that many texts
		for count := r.varUint(); count > 0 && r.err == nil; count-- {
			r.skipString()
		}
	case 3: // binary
		if r.err == nil {
			_, r.err = r.ReadVarBytes()
		}
	case 4, 5: // a string, an embed's JSON text
		r.skipString()
	case 6: // a format's key and its JSON value
		r.skipString()
		r.skipString()
	case 7: // a type's class, and an element's or a hook's name
		if class := r.octet(); class == 3 || class == 5 {
			r.skipString()
		}
	case 8: // a count, then that many values
		for count := r.varUint(); count > 0 && r.err == nil; count-- {
			r.skipAny()
		}
	case 9: // a subdocument's guid and options
		r.skipString()
		r.skipAny()
	case 11: // a move's target client, clock and length
		r.varUint()
		r.varUint()
		r.varUint()
	default:
		if r.err == nil {
			r.err = fmt.Errorf("a struct of unknown content %d", kind)
		}
	}
}
