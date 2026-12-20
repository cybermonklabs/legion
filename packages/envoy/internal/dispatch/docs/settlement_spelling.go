package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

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
// the read the version is rendered from. Otherwise the repair is counted on the room's state and
// written in one transaction of the room's document (repairSpelling), stored, broadcast, and the
// room read again, at an exact commit position, which a peer's edit can land in: that read is
// checked in turn. Where the room's encode with the repair would pass the decode cap, it writes
// nothing, and the settlement versions the read's spelling within the byte bound, the tree
// unchanged (capped, cappedSpelling).
// A round that finds a commit landed after the state it read writes nothing and starts again from a
// read. A read after a repair that holds the very tree the repair wrote, where the repair's bytes
// read back as that tree, is versioned in the spelling the repair wrote and spelled no more:
// spelled again, its blocks that the stored version does not hold would start at their first
// choice, and could lose where that spelling did not. After settlementSpellingRounds rounds whose
// following read still holds a loss, the settlement defers: it versions nothing, commits the
// repairs it wrote, leaves the document owing a settlement and arms one once it has committed
// (commitVersion).
func (st *settlement) repairSpellings(ctx context.Context, read settlementRead) (settlementRead, error) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	for round := 0; ; round++ {
		// A tree the renderer refuses is the version's own refusal (commitVersion).
		if spelling, err := st.spelling(read.tree); err != nil || len(spelling.Losses) == 0 {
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
			if repair.wrote != nil {
				st.repaired = append(st.repaired, repair.wrote.Losses...)
			}
		}
		if read, err = s.readSettlementTree(st.state, st.doc, room, s.afterSettleAuthorsTake, true); err != nil {
			return read, err
		}
		if err := ledger.flushThrough(ctx, tx, room, read.point); err != nil {
			return read, fmt.Errorf("store the room's updates through the settlement's spelled read: %w", err)
		}
		st.versioned = read.tree
		if wrote := repair.wrote; wrote != nil && wrote.ReadBack.Tree != nil &&
			read.tree.EqualWithBlockIDs(wrote.Tree) && read.tree.Equal(wrote.ReadBack.Tree) {
			spelling := *wrote
			spelling.Tree, spelling.Losses = read.tree, nil
			st.repairedRead = &spelling
		}
	}
}

// settlementForm is the form settlement stores a document in: this build's own, within the
// document byte bound.
var settlementForm = pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes)

// settlementSpelling is tree as settlement stores it (pmdoc.Spell): within the document byte bound
// where the fallbacks bring it there, and in its faithful spelling otherwise.
func settlementSpelling(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return settlementForm.Spell(tree)
}

// spelling is settlementSpelling of tree, spelled once in this settlement: a tree it spelled
// already, unchanged, is given that spelling again (pmdoc.Spellings), and the read that holds the
// tree a repair wrote is given that repair's spelling (repairSpellings). Every other tree starts at
// the latest version's spelling of each block that version holds unchanged (storedSeeds).
func (st *settlement) spelling(tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	if st.repairedRead != nil && tree == st.repairedRead.Tree {
		return *st.repairedRead, nil
	}
	if err := st.seeds.seed(tree); err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	spelled := st.spellings.Spelled()
	spelling, err := st.spellings.Spell(settlementForm, tree)
	if st.spellings.Spelled() > spelled {
		countDocumentSpelling(spelling.Markdown)
	}
	return spelling, err
}

// rendering is tree's markdown and block offsets as the settlement versions them, from this
// settlement's spelling of tree (spelling): its rendering, which reads back as tree wherever it
// loses nothing, so that a room the fit brings within the bound by writing titles raw again is
// versioned within the bound, the bytes an upload of the same tree stores where the base's bytes
// fit (seedInForm). Where the bound brought it within (pmdoc.DocumentSpelling.Fitted) and the
// spelling holds a loss, which repairSpellings repairs, it is the rendering with no bound the
// spelling keeps (Unbound). A tree holding no candidate and a tree that does not spell are
// rendered.
func (st *settlement) rendering(tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	spelling, err := st.spelling(tree)
	if err != nil || !spelling.Rendered {
		return renderTreeWithOffsets(tree)
	}
	markdown, offsets := spelling.Markdown, spelling.Offsets
	if spelling.Fitted && len(spelling.Losses) > 0 {
		markdown, offsets = spelling.Unbound, spelling.UnboundOffsets
	}
	countDocumentRender(markdown)
	return markdown, offsets, nil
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
// the repair (wrote, the spelling it wrote, its losses among it), skipped it because the room's
// encode with it would pass the decode cap (capped), or wrote nothing, for a commit after the log
// opened or for nothing to repair.
type spellingRepair struct {
	wrote  *pmdoc.DocumentSpelling
	capped bool
}

// repairSpelling writes the spelling of doc's tree as it stands into doc (settlementSpelling), where
// the room's encode with the repair holds no more structs than one update may carry (maxUpdateItems).
//
// A room whose structs with its parked structs pass that cap already takes no count: one
// transaction reads its tree and spells it, and where the spelling records a loss the repair is
// skipped (capped).
//
// Otherwise an update log opens on doc before any read, and the repair is counted in a speculative
// transaction of the room's own client (crdt.Doc.Speculate): it reads the tree (treeOfTransaction),
// spells it, writes the spelling (pmdoc.Update) and reports the structs of the room's full encode
// once that write has run, parked structs and their skip structs included, and leaves doc as it
// was, its log untouched. A spelling that records no loss ends the round there. Otherwise the
// room's transaction drains the log, which takes no lock: an update there is a commit or a parked
// arrival that landed after the log opened, and the round writes nothing and the settlement starts
// again from its read, a round of its two (repairSpellings). An empty drain says the
// room holds the state the count was taken on, so the counted spelling is the repair: it is written
// where the count is within the cap and skipped (capped) where it passes it.
func (st *settlement) repairSpelling(doc *crdt.Doc, origin any) (repair spellingRepair, err error) {
	s, room := st.service, st.room
	s.spellingRepairs.rounds.Add(1)
	fragment := doc.GetXmlFragment(fragmentName)
	if doc.StructCount()+doc.PendingStats().Items > maxUpdateItems {
		err = doc.TransactE(func(txn *crdt.Transaction) error {
			live, err := treeOfTransaction(txn, fragment)
			if err != nil {
				return err
			}
			spelling, err := st.spelling(live)
			repair.capped = err == nil && len(spelling.Losses) > 0
			return nil
		}, origin)
		return repair, err
	}
	log := doc.OpenUpdateLog()
	defer log.Close()
	s.spellingRepairs.counts.Add(1)
	var spelling pmdoc.DocumentSpelling
	structs := 0
	_, err = doc.Speculate(doc.ClientID(), nil, func(txn *crdt.Transaction) error {
		live, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		// A tree the renderer refuses is the version's own refusal (commitVersion).
		read, err := st.spelling(live)
		if err != nil || len(read.Losses) == 0 {
			return nil
		}
		spelling = read
		return pmdoc.Update(txn, fragment, spelling.Tree)
	}, crdt.WithEncodeStructCount(func(count int) { structs = count }))
	if err != nil || len(spelling.Losses) == 0 {
		return repair, err
	}
	if s.afterSettleRepairCounted != nil {
		s.afterSettleRepairCounted(room)
	}
	err = doc.TransactE(func(txn *crdt.Transaction) error {
		if _, updates := log.Drain(); len(updates) > 0 {
			return nil
		}
		repair.capped = structs > maxUpdateItems
		if s.afterSettleRepairChecked != nil {
			s.afterSettleRepairChecked(room)
		}
		if repair.capped {
			return nil
		}
		repair.wrote = &spelling
		return pmdoc.Update(txn, fragment, spelling.Tree)
	}, origin)
	return repair, err
}
