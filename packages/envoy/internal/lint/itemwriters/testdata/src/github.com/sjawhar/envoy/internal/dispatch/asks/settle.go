// Package asks holds the one writer of an ask's answer state, a method the census names by its
// own name.
package asks

// Settled is a change of an ask's answer state.
type Settled struct{}

// Queue writes the change.
func (Settled) Queue(exec func(string, ...any)) {
	exec(`update asks set state = $2 where id = $1`) // allowed: a method itemwriters.ItemRowWriters names by its own name
}
