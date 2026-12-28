package schemanodes

import "github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"

// RegisterWake registers the schema channel on the shared listener.
func RegisterWake(hub *pglisten.Hub) <-chan struct{} {
	return hub.Wake(Channel) // want `^schemawake: schemanodes makes 2 Wake registrations, and it makes one \(RegisterWake\), the one the server registers for the schema$`
}

// registerAgain is a second Wake.
func registerAgain(hub *pglisten.Hub) <-chan struct{} {
	return hub.Wake(Channel) // want `^schemawake: schemanodes makes 2 Wake registrations`
}

// listen registers a handler, which runs on the hub's goroutine.
func listen(hub *pglisten.Hub) {
	hub.Handle(Channel, func(string) {}) // want `^schemawake: schemanodes makes a Handle registration: a reinstall reads the store, and a Hub\.Handle handler runs on the hub's goroutine and must not block, so the package registers one Wake and no Handle$`
}

// router is a receiver of another type than the hub, with a Handle of its own.
type router struct{}

func (router) Handle(pattern string) {}

// route makes a Handle call on another receiver than a hub.
func route() {
	router{}.Handle("/schema") // want `^schemawake: schemanodes makes a Handle registration`
}
