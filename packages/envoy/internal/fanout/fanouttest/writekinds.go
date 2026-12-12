package fanouttest

import "github.com/sjawhar/envoy/listenerwire"

// WriteKinds is every kind of write fan-out makes, in one closed list: a session copy, a marker of
// each kind listenerwire.FanoutMarkerKinds names ("<kind> marker"), the copy-fence and
// mailbox-fence records, the control records of ENVOY_NOTIFICATIONS (an authority change, a pass
// record and an absent context's retirement request), and the registration confirmation, a
// conditional update of a context's head key in envoy_context_records. Each inventory of write
// kinds walks it and fails for a kind it has no row for: the id form and condition of each, and its
// admission class.
func WriteKinds() []string {
	kinds := []string{"session copy"}
	for _, kind := range listenerwire.FanoutMarkerKinds {
		kinds = append(kinds, kind+" marker")
	}
	return append(kinds, "copy-fence record", "mailbox-fence record", "authority change", "pass record", "retirement request", "registration confirmation")
}
