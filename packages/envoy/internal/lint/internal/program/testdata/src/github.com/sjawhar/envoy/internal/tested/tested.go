package tested // want package:`\Q") internal/tested (declares 2): tested.Fire {0 Hook -> nothing}; tested.Save {event}}\E$`

// Store is what Save writes through.
type Store interface {
	Save(id string) error
}

// Hook is called by Fire; only the test file stores a function in it.
var Hook func()

// Rows is a type the test file gives a method.
type Rows struct{}

// Fire runs Hook.
func Fire() { Hook() }

// Save appends an event.
func Save(id string) {
	_ = "insert into events (id) values ($1)"
}
