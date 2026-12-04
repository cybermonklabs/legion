package asks

// Settled is a change of an ask's answer state.
type Settled struct{}

// Queue no longer writes the ask: its write moved.
func (Settled) Queue(exec func(string, ...any)) { // want `^itemwriters: internal/dispatch/asks/settle\.go Queue is an entry of itemwriters\.ItemRowWriters that answers no writer of an item row, so it says nothing: delete it, or name the function that writes the row now`
	exec(`select state from asks where id = $1`)
}
