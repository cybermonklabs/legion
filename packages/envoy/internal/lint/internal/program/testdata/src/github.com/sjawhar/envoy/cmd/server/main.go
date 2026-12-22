package main // want package:`\Q") cmd/server (declares 1, imports internal/events internal/hooks internal/rooms internal/store): main.main {0 events.Append arg 0 "x", 1 hooks.Close after 0 arg 0 "x", 2 rooms.Open after 0 1 arg 0 "x"} | internal/events (declares 2, imports internal/store): events.Log.Write {event}; events.Append {returns 0 (result 0 of call 0), 0 store.Record arg 1 unread}; type events.Log {Write} | internal/hooks (declares 3): hooks.Registry.Add {uses 0 unfollowed}; hooks.Close {0 OnClose -> rooms.settle arg 0 unread}; hooks.Apply {returns 0 (result 0 of a call of stored internal/hooks.Options.Write), 0 o.Write -> rooms.func@19 arg 0 unread}; type hooks.Registry {Add}; store internal/hooks.entry.run {param 0 of hooks.Registry.Add} | internal/rooms (declares 11, imports internal/hooks): rooms.init {changes internal/hooks.OnClose}; rooms.settle {pending}; rooms.func@19 {event}; rooms.Open {returns 0 (result 0 of call 0), 0 hooks.Apply arg 1 unread}; rooms.func@30 {event}; rooms.Cached {returns 0 (result 0 of a call of stored internal/rooms.cached), 0 cached -> rooms.func@30}; rooms.Opened {0 hooks.Registry.Add}; rooms.shareTransport {changes net/http.DefaultTransport}; rooms.init {0 sync.OnceValue passes rooms.func@30}; store internal/hooks.OnClose {rooms.settle}; store internal/hooks.Options.Write {rooms.func@19}; store internal/rooms.cached {rooms.func@30} | internal/store (declares 2): store.Record {returns 0 (result 0 of call 0), 0 store.Writer.Write -> events.Log.Write arg 0 unread}}\E$`

import (
	"github.com/sjawhar/envoy/internal/events"
	"github.com/sjawhar/envoy/internal/hooks"
	"github.com/sjawhar/envoy/internal/rooms"
	"github.com/sjawhar/envoy/internal/store"
)

func main() {
	_ = events.Append("x")
	_ = store.Quiet("x")
	hooks.Close("x")
	_ = rooms.Open("x")
}
