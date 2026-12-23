package topology

// The control store: its stream, and the subjects it captures under one prefix.
const (
	ControlStream = "ENVOY_CONTROL"
	ControlPrefix = "notifications.envoy.control."
)

// ControlSubjects are the subjects the control store captures.
var ControlSubjects = []string{ControlPrefix + ">"}
