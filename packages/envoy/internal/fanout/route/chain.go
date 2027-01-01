package route

type reach int

const (
	reached reach = iota
	noEntry
	oldPath
)

// End is the session at the end of id's chain for mail stored at at. ok is false where the chain ends at a
// name without an entry that counts, or at one that is back on the old path.
func (s *State) End(id string, at int64) (end string, ok bool) {
	end, _, how := s.chainEnd(id, at)
	return end, how == reached
}

func (s *State) chainEnd(id string, at int64) (end string, judge *ListEntry, how reach) {
	own := s.inForce(id, at)
	if own == nil {
		return id, nil, noEntry
	}
	switch own.Kind {
	case EntryList, EntryOwnEnd:
		return id, own, reached
	case EntryMoveBackEnd:
		return id, nil, oldPath
	}
	link := own
	for steps := 0; steps <= len(s.sessions); steps++ {
		next := s.inForce(link.Successor, at)
		switch {
		case next == nil:
			return link.Successor, nil, noEntry
		case next.Kind == EntryList || next.Kind == EntryOwnEnd:
			return link.Successor, next, reached
		case next.Kind == EntryMoveBackEnd || firstSeq(next) <= firstSeq(link):
			return id, own, reached
		}
		link = next
	}
	return id, own, reached
}
