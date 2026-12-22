package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// errRoomChangedSinceRead is a settlement's repair that the room's commit after the settlement's
// read refused: the repair, spelled from that read, is no repair of the room as it stands, and no
// spelling is made inside the room's lock, so the settlement starts again from a new read
// (repairSpellings).
var errRoomChangedSinceRead = errors.New("docs: the room changed since the settlement's read")

// repairSpellings brings the room to the tree the nearest spelling of read, the read its version is
// rendered from, reads back as: each shape of the five writers that write their text as it stands
// that no markdown spells, and, where the rendering passes the document byte bound and the
// fallbacks bring it within, each node a fallback took (spelling). Settlement weighs nothing, so a
// rendering the fallbacks cannot bring within the bound is stored in its faithful spelling, as the
// base stores its own past the bound. A read that holds no loss is the read the version is rendered
// from, and so is one the hold path stored (pmdoc.DocumentSpelling.Held), which the room keeps as
// written. Otherwise the repair, the read's spelling made before the settlement's lock, is counted
// on the room's state and written in one transaction of the room's document (repairSpelling) where
// the room still holds the very tree read, stored, broadcast, and the room read again. A room
// that changed since the read takes no repair (errRoomChangedSinceRead). Where the room's encode
// with the repair would pass the decode cap, it writes nothing, and the settlement versions the
// read's spelling within the byte bound, the tree unchanged (capped, cappedSpelling). A read after
// the repair that holds the very tree the repair wrote, where the repair's bytes read back as that
// tree, is versioned in the spelling the repair wrote and spelled no more: spelled again, its
// blocks that the stored version does not hold would start at their first choice, and could lose
// where that spelling did not. One that holds an edit made after the repair defers: the settlement
// versions nothing, commits the repair, leaves the document owing a settlement and arms one once
// it has committed (commitVersion). A tree the settlement did not spell before its lock is
// errSpellBeforeLock.
func (st *settlement) repairSpellings(ctx context.Context, read settlementRead) (settlementRead, error) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	spelling, err := st.spelling(ctx, read.tree)
	if errors.Is(err, errSpellBeforeLock) {
		return read, err
	}
	// A tree the renderer refuses is the version's own refusal (commitVersion).
	if err != nil || len(spelling.Losses) == 0 || spelling.Held != nil {
		return read, nil
	}
	// A tree an earlier try of this settlement counted past the decode cap is not counted again:
	// that try started again only to spell the capped form before the lock (cappedAt).
	var repair spellingRepair
	var slot *suppressSlot
	var update []byte
	if st.cappedAt != nil && st.cappedAt.EqualWithBlockIDs(read.tree) {
		repair.capped = true
	} else {
		slot, update, err = s.applySuppressed(ctx, room, st.doc, func(doc *crdt.Doc, origin any) error {
			var repairErr error
			repair, repairErr = st.repairSpelling(doc, origin, read.tree, spelling)
			return repairErr
		})
		st.keep(slot, update)
		if err != nil {
			return read, fmt.Errorf("write a document's spelling: %w", err)
		}
	}
	if repair.changed {
		return read, errRoomChangedSinceRead
	}
	if slot == nil && repair.capped {
		st.cappedAt = read.tree
		// A tree the renderer refuses is the version's own refusal, and one that holds no shape
		// of the five writers any more is versioned as rendered.
		capped, err := st.cappedSpelling(ctx, st.versioned)
		if errors.Is(err, errSpellBeforeLock) {
			return read, err
		}
		if err == nil && capped.Rendered {
			st.capped = &capped
		}
		return read, nil
	}
	if slot == nil {
		return read, nil
	}
	if err := ledger.storeRepair(ctx, tx, room, st.cursor, update); err != nil {
		return read, fmt.Errorf("store a document's spelling: %w", err)
	}
	if err := s.srv.BroadcastUpdate(ctx, room, update); err != nil {
		return read, fmt.Errorf("broadcast a document's spelling: %w", err)
	}
	if repair.wrote != nil {
		st.repaired = append(st.repaired, repair.wrote.Losses...)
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
		return read, nil
	}
	st.deferred = true
	return read, nil
}

// settlementForm is the form a room's version stores its document in, a settlement's, a
// snapshot's and a named version's: this build's own, within the document byte bound. Each of
// those paths spells it as a room's version (heldForm), which past H stores the release before's
// bytes with no read-back where the hold path finds no rendering the reader takes, as that release
// versioned every room capture.
var settlementForm = pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes)

// spelling is tree as settlement stores it, within the document byte bound where the fallbacks
// bring it there and in its faithful spelling otherwise: the spelling the settlement made before
// its lock (readBeforeLock, spellInRun), which a spelling under the lock only reuses; the read after
// the settlement's own writes into the room is given the spelling spliced from it
// (splicedSpelling), and the read that holds the tree a repair wrote that repair's spelling
// (repairSpellings). A tree the settlement did not spell before its lock is errSpellBeforeLock.
// Every tree starts at the latest version's spelling of each block that version holds unchanged
// (storedSeeds).
func (st *settlement) spelling(ctx context.Context, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	if st.repairedRead != nil && tree == st.repairedRead.Tree {
		return *st.repairedRead, nil
	}
	if st.spliced != nil && tree == st.splicedFor {
		return *st.spliced, nil
	}
	if err := st.seeds.seed(tree); err != nil {
		return pmdoc.DocumentSpelling{}, err
	}
	return st.service.spellInRun(ctx, st.room, pathSettlement, settlementForm, tree)
}

// splicedSpelling is the spelling of tree, the room read after the settlement's own writes into it
// (its stamp, its reconciliation's repairs), made under the lock with no search: the spelling of
// the read it made before its lock (readSpelling), with each top-level block that tree changed or
// inserted written at its nodes' seeds or first choices and read back at its first reading
// (pmdoc.Layout.SpliceUnsearched), so the settlement versions what it wrote in the same try. A
// block a repair wrote counts as changed although the reconciliation wrote the same repair into
// the read, which it reconciles in place. Nil where tree needs none, spelled before the lock or
// holding no candidate, and where none is made without a search: the read's spelling holds a loss,
// stopped at the work bound, reached H or took a fallback to fit; the blocks of the two do not
// match by id in order (blockRunsBetween); a block written does not read back; or the rendering
// passes the byte bound. Such a tree is not spelled before the lock, and the settlement commits
// what it wrote and starts again (commitRepairs).
func (st *settlement) splicedSpelling(ctx context.Context, tree *pmdoc.Node) *pmdoc.DocumentSpelling {
	if !pmdoc.HoldsCandidate(tree) || st.seeds.seed(tree) != nil {
		return nil
	}
	if _, ok := spellRunFrom(ctx).made(pathSettlement, settlementForm, tree); ok {
		return nil
	}
	base := st.readSpelling
	if !base.Rendered || base.Layout == nil || len(base.Losses) > 0 || base.Stopped || base.Held != nil || base.Fitted {
		return nil
	}
	read := st.first.tree
	if st.stamped != nil {
		read = st.stamped
	}
	repaired := make(map[string]bool, len(st.reconciliation.repairs))
	for _, repair := range st.reconciliation.repairs {
		repaired[repair.blockID] = true
	}
	runs, ok := blockRunsBetween(read, tree, repaired)
	if !ok {
		return nil
	}
	blocks := tree.Children
	markdown, offsets, layout, ok, readsBack := base.Layout.SpliceUnsearched(base.Markdown, base.Offsets, runs, func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(blocks) {
			return nil, pmdoc.ErrSchema
		}
		return blocks[index], nil
	})
	if !ok || !readsBack || len(markdown) > pmdoc.MaxDocumentBytes {
		return nil
	}
	return &pmdoc.DocumentSpelling{Tree: tree, Rendered: true, Markdown: markdown, Offsets: offsets, Layout: layout, Fits: true}
}

// blockRunsBetween is the change from before to after, as the runs of top-level blocks Splice reads
// (pmdoc.BlockRun): blocks matched by block id in document order, kept where equal and holding no
// block whose id touched names, changed otherwise, a block of before whose id after does not hold
// deleted and one of after whose id before does not hold inserted. False where a block holds no id
// or an id twice, or the blocks the two share stand in another order.
func blockRunsBetween(before, after *pmdoc.Node, touched map[string]bool) ([]pmdoc.BlockRun, bool) {
	inBefore, ok := topLevelIDs(before)
	if !ok {
		return nil, false
	}
	inAfter, ok := topLevelIDs(after)
	if !ok {
		return nil, false
	}
	old, current := before.Children, after.Children
	var runs []pmdoc.BlockRun
	for i, j := 0, 0; i < len(old) || j < len(current); {
		switch {
		case i < len(old) && !inAfter[old[i].ID()]:
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockDeleted, 1)
			i++
		case j < len(current) && !inBefore[current[j].ID()]:
			runs = pmdoc.AppendBlockRun(runs, pmdoc.BlockInserted, 1)
			j++
		case i < len(old) && j < len(current) && old[i].ID() == current[j].ID():
			edit := pmdoc.BlockChanged
			if old[i].EqualWithBlockIDs(current[j]) && !holdsBlockOf(current[j], touched) {
				edit = pmdoc.BlockKept
			}
			runs = pmdoc.AppendBlockRun(runs, edit, 1)
			i, j = i+1, j+1
		default:
			return nil, false
		}
	}
	return runs, true
}

// holdsBlockOf reports whether block, or a block inside it, carries an id ids names.
func holdsBlockOf(block *pmdoc.Node, ids map[string]bool) bool {
	held := false
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		held = held || ids[node.ID()]
		return !held
	})
	return held
}

// topLevelIDs is the set of the block ids of tree's top-level blocks; false where one holds none or
// two hold the same.
func topLevelIDs(tree *pmdoc.Node) (map[string]bool, bool) {
	ids := make(map[string]bool, len(tree.Children))
	for _, block := range tree.Children {
		id := block.ID()
		if id == "" || ids[id] {
			return nil, false
		}
		ids[id] = true
	}
	return ids, true
}

// rendering is tree's markdown and block offsets as the settlement versions them, from this
// settlement's spelling of tree (spelling): its rendering, which reads back as tree wherever it
// loses nothing, so that a room the fit brings within the bound by writing titles raw again is
// versioned within the bound, the bytes an upload of the same tree stores where the base's bytes
// fit (seedInForm). Where the bound brought it within (pmdoc.DocumentSpelling.Fitted) and the
// spelling holds a loss, which repairSpellings repairs, it is the rendering with no bound the
// spelling keeps (Unbound). A tree holding no candidate and a tree that does not spell are
// rendered; a tree not spelled before the lock is errSpellBeforeLock.
func (st *settlement) rendering(ctx context.Context, tree *pmdoc.Node) (string, []pmdoc.BlockOffset, error) {
	spelling, err := st.spelling(ctx, tree)
	if errors.Is(err, errSpellBeforeLock) {
		return "", nil, err
	}
	if err != nil || !spelling.Rendered {
		return st.service.searchesOf(ctx).renderTreeWithOffsets(tree)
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
// CauseBoundAndDecodeCap. It is spelled before the settlement's lock as every spelling is: under
// the lock a form the settlement has not spelled is errSpellBeforeLock.
func (st *settlement) cappedSpelling(ctx context.Context, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return st.service.spellInRun(ctx, st.room, pathSettlement, pmdoc.Form{}.Unspelled().Within(pmdoc.MaxDocumentBytes), tree)
}

// spellingRepair is what one settlement's spelling repair (repairSpelling) did: wrote the repair
// (wrote, the spelling it wrote, its losses among it), skipped it because the room's encode with
// it would pass the decode cap (capped), or wrote nothing because the room changed since the
// settlement's read (changed).
type spellingRepair struct {
	wrote   *pmdoc.DocumentSpelling
	capped  bool
	changed bool
}

// repairSpelling writes spelling, the settlement's spelling of read made before its lock, into doc,
// where doc's tree is still read and the room's encode with the repair holds no more structs than
// one update may carry (maxUpdateItems). It spells nothing: the room's lock holds every peer's
// keystroke, so the repair only writes the spelling's tree (pmdoc.Update).
//
// A room whose structs with its parked structs pass that cap already takes no count: the repair is
// skipped (capped).
//
// Otherwise an update log opens on doc before any read, and the repair is counted in a speculative
// transaction of the room's own client (crdt.Doc.Speculate): it reads the tree (treeOfTransaction),
// and where that is not read the room changed since the settlement's read and nothing is written
// (changed); otherwise it writes the spelling and reports the structs of the room's full encode
// once that write has run, parked structs and their skip structs included, and leaves doc as it
// was, its log untouched. Then the room's transaction drains the log, which takes no lock: an
// update there is a commit or a parked arrival that landed after the log opened, and the repair
// writes nothing (changed). An empty drain says the room holds the state the count was taken on,
// so the counted spelling is the repair: it is written where the count is within the cap and
// skipped (capped) where it passes it.
func (st *settlement) repairSpelling(doc *crdt.Doc, origin any, read *pmdoc.Node, spelling pmdoc.DocumentSpelling) (repair spellingRepair, err error) {
	s, room := st.service, st.room
	s.spellingRepairs.rounds.Add(1)
	fragment := doc.GetXmlFragment(fragmentName)
	if doc.StructCount()+doc.PendingStats().Items > maxUpdateItems {
		repair.capped = true
		return repair, nil
	}
	log := doc.OpenUpdateLog()
	defer log.Close()
	s.spellingRepairs.counts.Add(1)
	structs := 0
	_, err = doc.Speculate(doc.ClientID(), nil, func(txn *crdt.Transaction) error {
		live, err := treeOfTransaction(txn, fragment)
		if err != nil {
			return err
		}
		if !live.EqualWithBlockIDs(read) {
			repair.changed = true
			return nil
		}
		return pmdoc.Update(txn, fragment, spelling.Tree)
	}, crdt.WithEncodeStructCount(func(count int) { structs = count }))
	if err != nil || repair.changed {
		return repair, err
	}
	if s.afterSettleRepairCounted != nil {
		s.afterSettleRepairCounted(room)
	}
	err = doc.TransactE(func(txn *crdt.Transaction) error {
		if _, updates := log.Drain(); len(updates) > 0 {
			repair.changed = true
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
