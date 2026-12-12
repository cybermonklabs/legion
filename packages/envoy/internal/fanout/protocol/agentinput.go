package protocol

// RecoveryLink is one recovery record of the source stream: a restore that replaced the stream of
// identity From with the stream of identity To, whose last sequence before writers resumed was
// RestoredThrough.
type RecoveryLink struct {
	RecoveryID      string
	From, To        string
	RestoredThrough uint64
}

// RecoveryChain is the source stream's recovery records, which the owner reads before writers
// resume. The recovery record's stored form is a pending agreement, so the core reads the chain
// through this interface, which the store fills from the stored records once a restore writes
// them.
type RecoveryChain interface {
	// LinkTo is the recovery record whose restore produced the stream of identity, and false when
	// no record did.
	LinkTo(identity string) (RecoveryLink, bool)
}

// MapCut is the agent-input cut under the source stream of identity: the cut mapped through each
// recovery record from the cut's identity to identity, at the lower of its sequence and each
// link's restored_through, so a retained family source above the cut is rebuilt in order and a new
// one above the restored tail is routed. It is false when no chain of records links identity to
// the cut's, and then no family source of identity is routed until a new cut.
func MapCut(cut Position, identity string, chain RecoveryChain) (Position, bool) {
	seq := cut.Seq
	seen := map[string]bool{}
	for id := identity; id != cut.StreamID; {
		if chain == nil || seen[id] {
			return Position{}, false
		}
		seen[id] = true
		link, ok := chain.LinkTo(id)
		if !ok || link.To != id {
			return Position{}, false
		}
		seq = min(seq, link.RestoredThrough)
		id = link.From
	}
	return Position{StreamID: identity, Seq: seq}, true
}

// aboveCut reports whether the family source src is above the agent-input cut, by its source
// identity and sequence alone, never its stored time, and keeps the cut it mapped to src's
// identity for the checkpoint.
func (p *Partition) aboveCut(src Source) bool {
	if p.cfg.AgentInputAfter == nil {
		return false
	}
	cut, ok := MapCut(*p.cfg.AgentInputAfter, src.StreamID, p.cfg.Recovery)
	if !ok {
		p.state.Cut = nil
		return false
	}
	p.state.Cut = &cut
	return src.Seq > cut.Seq
}
