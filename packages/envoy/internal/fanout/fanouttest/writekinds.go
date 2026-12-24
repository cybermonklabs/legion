package fanouttest

import "github.com/sjawhar/envoy/listenerwire"

// WriteKinds is every kind of write fan-out makes, in one closed list: a session copy, a marker of
// each kind listenerwire.FanoutMarkerKinds names ("<kind> marker") but those of NotWrittenYet, the
// copy-fence and mailbox-fence records, the control records of ENVOY_NOTIFICATIONS (a key's
// authority record, the validation record of an authority subject, the authority index, a pass
// record and an absent context's retirement request), the registration confirmation and the
// witness record, each a conditional update of a context's head key in envoy_context_records,
// partition 0's writes of ENVOY_CONTROL (its control-fence record, a leading pass copy and the
// validation record of its pass subject), the mark's writes (the copy markcopy.<sid>, the record
// mark.<sid>, held.<sid>, markheld.<sid>, an answered.* key, fanout-fence, reconcile-gen, wake-key,
// marks-identity, fanout-identity, the ends-identity of each of envoy_session_marks and envoy_fanout,
// marks-reconciled, marks-repair.<partition> and marks-repair), the marked wakes on an owner's lane
// (a copy wake, a re-wake and a lapse wake), the restore wake partition 0 stores on each owner's lane
// for a mark store's new identity, and the repair copy a takeover stores in
// ENVOY_NOTIFICATIONS. Each inventory of write kinds walks it and fails for a kind it has no row
// for: the id form and condition of each, and its admission class. The repair copy is last: its row
// takes partition 0 over.
func WriteKinds() []string {
	kinds := []string{"session copy"}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		if _, later := NotWrittenYet[kind]; !later {
			kinds = append(kinds, kind+" marker")
		}
	}
	return append(kinds, "copy-fence record", "mailbox-fence record", "authority change", "validation record", "authority index", "pass record", "retirement request", "registration confirmation",
		"witness record", "control-fence record", "pass copy", "control validation record",
		"mark copy", "mark record", "held key", "markheld key", "answered key", "fanout-fence", "reconcile-gen", "wake-key", "marks-identity", "fanout-identity",
		"ends-identity of envoy_session_marks", "ends-identity of envoy_fanout", "marks-reconciled", "marks-repair of a partition", "marks-repair",
		"copy wake", "re-wake", "lapse wake", "restore wake",
		"repair copy")
}

// NotWrittenYet are the marker kinds of listenerwire.FanoutMarkerKinds that no code of fan-out
// writes yet, each with the requirement whose build brings its writer, which takes the kind out of
// this list and adds its rows to each inventory.
var NotWrittenYet = map[string]string{
	"context_unknown": "R9, the session hold",
}
