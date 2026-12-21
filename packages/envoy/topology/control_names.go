package topology

// The control store, which no row of Declared makes yet: its stream, and the subjects it captures,
// spelled as a prefix and the filter under it so that a reader of the prefix and the capture share
// one spelling.
const (
	ControlStream = "ENVOY_CONTROL"
	ControlPrefix = "notifications.envoy.control."
)

// ControlSubjects are the subjects the control store captures.
var ControlSubjects = []string{ControlPrefix + ">"}
