package pmdoc

import "testing"

type spellWork struct {
	rendered uint64
	parsed   uint64
	scanned  uint64
	copied   uint64
}

func spellWorkSnapshot() spellWork {
	return spellWork{
		rendered: spellRenderWork.Load(),
		parsed:   spellParseWork.Load(),
		scanned:  ParseWork() + RenderWork() + ScanWork() + spellScanWork.Load(),
		copied:   spellCopyWork.Load(),
	}
}

func (after spellWork) minus(before spellWork) spellWork {
	return spellWork{
		rendered: after.rendered - before.rendered,
		parsed:   after.parsed - before.parsed,
		scanned:  after.scanned - before.scanned,
		copied:   after.copied - before.copied,
	}
}

func (work spellWork) total() uint64 {
	return work.rendered + work.parsed + work.scanned + work.copied
}

// spellingWork is work, what the process's counters counted over the spelling s of tree, less the
// first-choice render s made where a check needed its exact bound (spellBudget.measured), which is
// no part of the spelling's own work: a spelling renders it only where its search passes the floor
// of the first choice its first pass measured, so a size whose search does so would count one whole
// render of the document more than a size whose search does not.
func spellingWork(t testing.TB, work spellWork, s *documentSpeller, tree *Node) spellWork {
	t.Helper()
	if s == nil || !s.budget.measured {
		return work
	}
	before := spellWorkSnapshot()
	if _, err := firstChoice(tree); err != nil {
		t.Fatal(err)
	}
	return work.minus(spellWorkSnapshot().minus(before))
}
