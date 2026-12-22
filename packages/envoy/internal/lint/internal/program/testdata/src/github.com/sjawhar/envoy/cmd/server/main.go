package main // want package:`\Q") cmd/server (declares 1, imports internal/events internal/hooks internal/rooms internal/store): main.main {0 events.Append arg 0 "x", 1 hooks.Close after 0 arg 0 "x", 2 rooms.Open after 0 1 arg 0 "x"} | internal/events (declares 2, imports internal/store): events.Log.Write {event}; events.Append {0 store.Record arg 1 unread}; type events.Log {Write} | internal/hooks (declares 2): hooks.Close {0 OnClose -> rooms.settle arg 0 unread}; hooks.Apply {0 o.Write -> rooms.func@15 arg 0 unread} | internal/rooms (declares 4, imports internal/hooks): rooms.settle {pending}; rooms.func@15 {event}; rooms.Open {0 hooks.Apply arg 1 unread}; store internal/hooks.OnClose {rooms.settle}; store internal/hooks.Options.Write {rooms.func@15} | internal/store (declares 2): store.Record {0 store.Writer.Write -> events.Log.Write arg 0 unread}}\E$`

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
