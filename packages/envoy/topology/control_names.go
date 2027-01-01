package topology

// The control store's stream and the prefix of its subjects. No row declares the store, and no stream
// of the table captures the prefix: the grants and the account layout still name both.
const (
	ControlStream = "ENVOY_CONTROL"
	ControlPrefix = "notifications.envoy.control."
)

// ControlSubjects are the subjects the control store captures.
var ControlSubjects = []string{ControlPrefix + ">"}
