package api

import (
	"cmp"
	"log/slog"
	"time"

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
	noCompactionQueue     bool
	documentRoomIdle      time.Duration

	afterConditionalEditAdmission func(artifactID string)
	afterSettleVersionWrite       func(room string) error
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

func docsTestServiceDeps(options docsTestOptions, deps docs.Deps) docs.Deps {
	deps.Logger = cmp.Or(options.documentLogger, deps.Logger)
	deps.DeferBlockIndexBlocks = options.deferBlockIndexBlocks
	deps.NoCompactionQueue = options.noCompactionQueue
	deps.TestHooks = options.documentTestHooks
	deps.RoomIdleTimeout = options.documentRoomIdle
	return deps
}

func docsTestServiceHooks(options docsTestOptions, service *docs.Service) {
	if options.afterConditionalEditAdmission != nil {
		service.AfterConditionalEditAdmissionForTest(options.afterConditionalEditAdmission)
	}
	if options.afterSettleVersionWrite != nil {
		service.AfterSettleVersionWriteForTest(options.afterSettleVersionWrite)
	}
}
