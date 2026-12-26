package protocol

import "github.com/sjawhar/envoy/listenerwire"

// mapCut is the agent-input cut under the source stream of identity: the cut itself under its own
// identity, and under chain's identity the cut mapped through chain's recovery records
// (listenerwire.RecoveryChain.Map), at the lower of its sequence and each restored_through on the
// way, so a retained family source above the cut is rebuilt in order and a new one above the
// restored tail is routed. It is false for any other identity, or when no chain of records links
// chain's identity to the cut's, and then no family source of identity is routed until a new cut.
func mapCut(cut Position, identity string, chain listenerwire.RecoveryChain) (Position, bool) {
	if identity == cut.StreamID {
		return cut, true
	}
	if identity != chain.Identity {
		return Position{}, false
	}
	seq, ok := chain.Map(cut.StreamID, cut.Seq)
	if !ok {
		return Position{}, false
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
	cut, ok := mapCut(*p.cfg.AgentInputAfter, src.StreamID, p.cfg.Recovery)
	if !ok {
		p.state.Cut = nil
		return false
	}
	p.state.Cut = &cut
	return src.Seq > cut.Seq
}
