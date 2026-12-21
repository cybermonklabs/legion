package model

// Event is an event of the log; this tree has no Type field, so no package sets one.
type Event struct {
	Kind string
}
