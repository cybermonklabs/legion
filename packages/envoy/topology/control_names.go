package topology

// The control store, which holds fan-out's pass copies and partition 0's control fence and validation
// records, and catch-up's witness and confirmation records: its stream, and the subjects it captures
// under one prefix, which Stream does not capture.
const (
	ControlStream = "ENVOY_CONTROL"
	ControlPrefix = "notifications.envoy.control."
)

// ControlSubjects are the subjects the control store captures.
var ControlSubjects = []string{ControlPrefix + ">"}
