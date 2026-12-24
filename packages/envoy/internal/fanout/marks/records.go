package marks

import (
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// unkeptEndCase is the case fan-out reports wherever it keeps no end that names one: (b), the end a
// binding's deletion puts.
const unkeptEndCase = native.MarkEndCaseB

// nextVersion is the version of a record written over cur: one above the version it replaces.
func nextVersion(cur Current) uint64 {
	switch c := cur.(type) {
	case Record:
		return c.Version + 1
	case Tombstone:
		return c.Version + 1
	}
	return 1
}

func endEntry(rec native.MarkRecord) native.MarkPriorEnd {
	e := rec.Ended
	return native.MarkPriorEnd{Owner: rec.Owner, BindingGeneration: rec.BindingGeneration, Case: e.Case, N: e.N, Snapshot: e.Snapshot, At: e.At}
}

// supersedes is whether end e of owner and binding replaces the earlier entry: an end (a) or (b)
// replaces its owner's earlier end of that case, whose end key it was written over, and an end (c)
// or (m) its binding's earlier end of that case.
func supersedes(owner string, binding uint64, endCase string, entry native.MarkPriorEnd) bool {
	if entry.Owner != owner || entry.Case != endCase {
		return false
	}
	return endCase == native.MarkEndCaseA || endCase == native.MarkEndCaseB || entry.BindingGeneration == binding
}

// prune drops each entry an end of endCase by owner and binding supersedes.
func prune(ends []native.MarkPriorEnd, owner string, binding uint64, endCase string) []native.MarkPriorEnd {
	var kept []native.MarkPriorEnd
	for _, e := range ends {
		if !supersedes(owner, binding, endCase, e) {
			kept = append(kept, e)
		}
	}
	return kept
}

// withEntry is ends with entry last, the entries it supersedes gone, and the oldest dropped past
// native.MarkPriorEndsMax.
func withEntry(ends []native.MarkPriorEnd, entry native.MarkPriorEnd) []native.MarkPriorEnd {
	kept := append(prune(ends, entry.Owner, entry.BindingGeneration, entry.Case), entry)
	if len(kept) > native.MarkPriorEndsMax {
		kept = kept[len(kept)-native.MarkPriorEndsMax:]
	}
	return kept
}

// ended is rec ended by endCase at n, applied at position and at, with the context records'
// snapshot, its superseded entries gone.
func ended(rec native.MarkRecord, endCase string, n uint64, position native.MarkPosition, at time.Time, snapshot native.MarkPosition) native.MarkRecord {
	rec.PriorEnds = prune(rec.PriorEnds, rec.Owner, rec.BindingGeneration, endCase)
	rec.Ended = &native.MarkEnded{Case: endCase, N: n, Applied: position, At: at, Snapshot: snapshot}
	return rec
}

// pendingRecord is the record the written-back mark p writes over cur, standing, with term.
func pendingRecord(cur Current, p native.MarkPending, term native.MarkTerm) native.MarkRecord {
	rec := native.MarkRecord{
		Owner: p.Owner, Actor: p.Actor, BindingGeneration: p.BindingGeneration, N: p.N, PublicationID: p.PublicationID,
		Lane: p.Lane, Source: p.Source, MarkedAt: p.MarkedAt, Version: nextVersion(cur), Term: term,
	}
	if r, ok := cur.(Record); ok {
		rec.PriorEnds = r.PriorEnds
		if r.Ended != nil {
			rec.PriorEnds = withEntry(r.PriorEnds, endEntry(r.MarkRecord))
		}
	}
	return rec
}

func endAnswer(sid, key, endCase string, binding, n uint64) native.EndAnswer {
	return native.EndAnswer{Session: sid, Echo: native.EndEcho{Key: key, BindingGeneration: binding, N: n, Case: endCase}}
}
