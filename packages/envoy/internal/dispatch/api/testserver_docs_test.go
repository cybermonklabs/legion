package api

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type docsTestOptions struct {
	documentTestHooks     bool
	deferBlockIndexBlocks int
	persistence           func(*store.Store) docs.VersionedStore
	documentSocket        bool
	documentLogger        *slog.Logger
	browserPeers          bool
}

func docsTestPersistence(options docsTestOptions, database *store.Store) docs.VersionedStore {
	if options.persistence == nil {
		return nil
	}
	return options.persistence(database)
}

func docsTestSocketIdentity(options docsTestOptions, database *store.Store) identity.Identity {
	if !options.documentSocket && !options.browserPeers {
		return nil
	}
	return headerIdentity(database)
}

func docsTestHooks(options docsTestOptions) bool {
	return options.documentTestHooks
}
