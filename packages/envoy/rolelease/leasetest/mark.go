package leasetest

import "github.com/sjawhar/envoy/rolelease"

// NoMark is the evidence of a decision's own fence that session has no suspend mark.
func NoMark(session string) rolelease.MarkEvidence {
	return rolelease.MarkEvidence{Session: session, State: rolelease.MarkAbsentConfirmed, Basis: rolelease.MarkDecisionFence}
}

// NoMarkOf is NoMark for the holder of the lease that read holds, unknown where it holds none.
func NoMarkOf(read rolelease.LeaseRead) rolelease.MarkEvidence {
	record, err := read.Record()
	if err != nil || record.State != rolelease.RecordActive || record.Lease.Active.Holder == nil {
		return rolelease.MarkEvidence{}
	}
	return NoMark(record.Lease.Active.Holder.Session)
}
