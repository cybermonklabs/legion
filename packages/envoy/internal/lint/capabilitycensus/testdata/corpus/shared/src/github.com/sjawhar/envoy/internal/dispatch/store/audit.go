package store

// Auditor's Later starts its record on a goroutine of its own: a method of another package than
// api, which a method that renders or unwraps a value in api calls.
type Auditor struct{}

func (a *Auditor) Later(reason string) {
	go a.record(reason)
}

func (a *Auditor) record(reason string) {}
