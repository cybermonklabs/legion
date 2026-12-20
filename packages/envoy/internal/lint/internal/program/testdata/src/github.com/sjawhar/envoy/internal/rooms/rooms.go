package rooms // want package:`\Q") internal/hooks (declares 2): hooks.Close {0 OnClose -> rooms.settle arg 0 unread}; hooks.Apply {returns 0 (result 0 of a call of stored internal/hooks.Options.Write), 0 o.Write -> rooms.func@15 arg 0 unread} | internal/rooms (declares 7, imports internal/hooks): rooms.init {changes internal/hooks.OnClose}; rooms.settle {pending}; rooms.func@15 {event}; rooms.Open {returns 0 (result 0 of call 0), 0 hooks.Apply arg 1 unread}; rooms.shareTransport {changes net/http.DefaultTransport}; store internal/hooks.OnClose {rooms.settle}; store internal/hooks.Options.Write {rooms.func@15}}\E$`

import "github.com/sjawhar/envoy/internal/hooks"

func init() {
	hooks.OnClose = settle
}

// settle clears the room's pending row.
func settle(id string) {
	_ = "delete from doc_settlements_pending where id = $1"
}

// options stores a literal in hooks.Options' Write field.
var options = hooks.Options{Write: func(id string) error {
	_ = "insert into events (id) values ($1)"
	return nil
}}

// Open applies the options.
func Open(id string) error {
	return hooks.Apply(options, id)
}
