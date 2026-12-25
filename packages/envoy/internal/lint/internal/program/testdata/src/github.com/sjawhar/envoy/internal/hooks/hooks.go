package hooks // want package:`\Q") internal/hooks (declares 3): hooks.Registry.Add {uses 0 unfollowed}; hooks.Close {0 OnClose -> nothing arg 0 unread}; hooks.Apply {returns 0 (result 0 of a call of stored internal/hooks.Options.Write), 0 o.Write -> nothing arg 0 unread}; type hooks.Registry {Add}; store internal/hooks.entry.run {param 0 of hooks.Registry.Add}}\E$`

// OnClose runs when a room closes. Package rooms, which imports this one, stores the function.
var OnClose func(id string)

// Registry keeps each function Add stores, in a field of an entry.
type Registry struct{ entries []*entry }

type entry struct{ run func(id string) }

// Add stores fn and runs nothing itself: a summary that calls it keeps the call for the store.
func (r *Registry) Add(fn func(id string)) { r.entries = append(r.entries, &entry{run: fn}) }

// Options is how a caller says what Apply writes with.
type Options struct {
	Write func(id string) error
}

// Close runs OnClose: a call through a variable reaches every function stored in it.
func Close(id string) {
	OnClose(id)
}

// Apply runs o.Write: a call through a field reaches every function stored in it.
func Apply(o Options, id string) error {
	return o.Write(id)
}
