// Package asks stands for the changes of an ask's answer state.
package asks

// Change is a change of an ask's answer state.
type Change struct{ State string }

// Restored restores a retracted ask to the state it held.
func Restored(state string) Change { return Change{State: state} }

// Answered answers an ask.
func Answered() Change { return Change{State: "answered"} }
