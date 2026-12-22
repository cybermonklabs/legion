package rooms // want package:`\Q") internal/hooks (declares 3): hooks.Registry.Add {uses 0 unfollowed}; hooks.Close {0 OnClose -> rooms.settle arg 0 unread}; hooks.Apply {returns 0 (result 0 of a call of stored internal/hooks.Options.Write), 0 o.Write -> rooms.func@19 arg 0 unread}; type hooks.Registry {Add}; store internal/hooks.entry.run {param 0 of hooks.Registry.Add} | internal/rooms (declares 11, imports internal/hooks): rooms.init {changes internal/hooks.OnClose}; rooms.settle {pending}; rooms.func@19 {event}; rooms.Open {returns 0 (result 0 of call 0), 0 hooks.Apply arg 1 unread}; rooms.func@30 {event}; rooms.Cached {returns 0 (result 0 of a call of stored internal/rooms.cached), 0 cached -> rooms.func@30}; rooms.Opened {0 hooks.Registry.Add}; rooms.shareTransport {changes net/http.DefaultTransport}; rooms.init {0 sync.OnceValue passes rooms.func@30}; store internal/hooks.OnClose {rooms.settle}; store internal/hooks.Options.Write {rooms.func@19}; store internal/rooms.cached {rooms.func@30}}\E$`

import (
	"sync"

	"github.com/sjawhar/envoy/internal/hooks"
)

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

// cached holds what sync.OnceValue makes of a literal: a function that runs the literal.
var cached = sync.OnceValue(func() error {
	_ = "insert into events (id) values ('once')"
	return nil
})

// Cached runs cached's literal.
func Cached() error {
	return cached()
}

// Opened stores noted through hooks.Registry.Add. Neither runs anything a rule reads, so only
// Add's store keeps the call.
func Opened(registry *hooks.Registry) {
	registry.Add(noted)
}

func noted(string) {}
