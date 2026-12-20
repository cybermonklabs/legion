package hooks // want package:`\Q") internal/hooks (declares 2): hooks.Close {0 OnClose -> nothing arg 0 unread}; hooks.Apply {returns 0 (result 0 of a call of stored internal/hooks.Options.Write), 0 o.Write -> nothing arg 0 unread}}\E$`

// OnClose runs when a room closes. Package rooms, which imports this one, stores the function.
var OnClose func(id string)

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
