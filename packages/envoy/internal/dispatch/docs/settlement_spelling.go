package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var errRoomChangedSinceRead = errors.New("docs: the room changed since the settlement's read")

func (st *settlement) repairSpellings(ctx context.Context, read settlementRead) (settlementRead, error) {
	s, room, tx, ledger := st.service, st.room, st.tx, st.ledger
	spelling, err := st.spelling(ctx, read.tree)
	if errors.Is(err, errSpellBeforeLock) {
		return read, err
	}
	if err != nil || len(spelling.Losses) == 0 || spelling.Held != nil {
		return read, nil
	}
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
	// A read after the repair that holds the very tree the repair wrote is versioned in the
	// spelling the repair wrote and spelled no more: spelled again, its blocks that the stored
	// version does not hold would start at their first choice, and could lose where that spelling
	// did not.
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

var settlementForm = pmdoc.Form{}.Within(pmdoc.MaxDocumentBytes)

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

func holdsBlockOf(block *pmdoc.Node, ids map[string]bool) bool {
	held := false
	pmdoc.Walk(block, func(node *pmdoc.Node) bool {
		held = held || ids[node.ID()]
		return !held
	})
	return held
}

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

func (st *settlement) cappedSpelling(ctx context.Context, tree *pmdoc.Node) (pmdoc.DocumentSpelling, error) {
	return st.service.spellInRun(ctx, st.room, pathSettlement, pmdoc.Form{}.Unspelled().Within(pmdoc.MaxDocumentBytes), tree)
}

type spellingRepair struct {
	wrote   *pmdoc.DocumentSpelling
	capped  bool
	changed bool
}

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
		// An update in the log is a commit or a parked arrival that landed after the log opened,
		// before any read; an empty drain says the room holds the state the count was taken on, so
		// the counted spelling is the repair.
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
