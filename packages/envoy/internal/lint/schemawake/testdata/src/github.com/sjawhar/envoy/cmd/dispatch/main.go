// Command dispatch registers handlers.
package main

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
)

// documents closes the document sockets.
type documents struct{}

func (documents) CloseDocumentSockets() {}

func main() {
	listenerHub := &pglisten.Hub{}
	documentService := documents{}
	schemaWake := registerWakes(listenerHub)
	_ = listenerHub.Wake(schemanodes.Channel)                            // allowed: a Wake is no handler
	listenerHub.Handle(schemanodes.Channel, func(string) {})             // want `^schemawake: main\.go registers the block schema's channel as a notification handler: the reinstall would then run on the hub's goroutine, which must not block; register it through schemanodes\.RegisterWake$`
	listenerHub.RegisterHandle("dispatch_block_schema", func(string) {}) // want `^schemawake: main\.go registers the block schema's channel as a notification handler`
	listenerHub.Handle(`dispatch_block_schema`, func(string) {})         // want `^schemawake: main\.go registers the block schema's channel as a notification handler`
	listenerHub.Handle("dispatch_other", func(string) {})                // allowed: another channel
	http.Handle("GET /healthz", http.NotFoundHandler())                  // allowed: a route, not the schema's channel
	startStoreLoops(schemaWake, documentService)
}
