package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// docsTestOptions holds the docs module's part of testServerOptions.
type docsTestOptions struct {
	// deferBlockIndexBlocks is the docs.Deps.DeferBlockIndexBlocks the server's document service is
	// built with; zero is production's.
	deferBlockIndexBlocks int
	// persistence is an optional document-store seam for API handlers that need the document
	// service to observe a persistence boundary condition.
	persistence func(*store.Store) docs.VersionedStore
	// documentSocket gives the document service the header identity, so a browser peer
	// (connectBrowserPeer) can open a document's socket as alice, as a person's editor does; false
	// is every test that edits no document through its socket.
	documentSocket bool
	// documentLogger is where the document service writes its lines (docs.Deps.Logger): nil is the
	// default logger, and a test that reads the service's lines passes one of its own, so it runs
	// beside the others.
	documentLogger *slog.Logger
	// browserPeers admits a browser peer to the document service's rooms (connectBrowserPeer),
	// which dials with the X-Dispatch-User header its Identity reads: a test that writes as a
	// person's own editor does. Without it the service holds no identity and admits no peer.
	browserPeers bool
}

func docsTestService(options docsTestOptions, database *store.Store, deps *docs.Deps) {
	if options.persistence != nil {
		deps.Persistence = options.persistence(database)
	}
	if options.documentSocket || options.browserPeers {
		deps.Identity = headerIdentity(database)
	}
	deps.Logger = options.documentLogger
	deps.DeferBlockIndexBlocks = options.deferBlockIndexBlocks
}
