package pmdoc

import "strings"

func (s *splicer) recordTaskIDs(index int, own string) {
	if s.next.tasks == nil {
		return
	}
	if !strings.Contains(own, "plan_task") {
		return
	}
	s.taskIDs.unshare(index)
	ids, refused := s.taskContext.readStoredBlockTaskIDs(own, index == 0, s.footnotes.keys)
	s.next.tasks.blocks = append(s.next.tasks.blocks, blockTaskIDs{block: int32(index), ids: ids, refused: refused})
}

func (s *splicer) carryTaskIDs(old int, index int32, markdown string) {
	if s.next.tasks == nil {
		return
	}
	if (old == 0) != (index == 0) {
		s.taskIDs.unshare(old)
		s.taskIDs.take(old)
		s.recordTaskIDs(int(index), markdown)
		return
	}
	for _, entry := range s.taskIDs.take(old) {
		s.next.tasks.blocks = append(s.next.tasks.blocks, blockTaskIDs{block: index, ids: entry.ids, refused: entry.refused})
	}
}
