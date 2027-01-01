//go:build testhooks

package architecture

import "github.com/jackc/pgx/v5"

type importerHooks struct {
	afterCalledAt      func()
	afterFlightTaken   func()
	afterSyncRefusal   func()
	afterRead          func(*readClaim, error)
	afterSourcesLocked func(tx pgx.Tx)
}

func (h *importerHooks) runAfterCalledAt() {
	if h.afterCalledAt != nil {
		h.afterCalledAt()
	}
}

func (h *importerHooks) runAfterFlightTaken() {
	if h.afterFlightTaken != nil {
		h.afterFlightTaken()
	}
}

func (h *importerHooks) runAfterSyncRefusal() {
	if h.afterSyncRefusal != nil {
		h.afterSyncRefusal()
	}
}

func (h *importerHooks) runAfterRead(claim *readClaim, err error) {
	if h.afterRead != nil {
		h.afterRead(claim, err)
	}
}

func (h *importerHooks) runAfterSourcesLocked(tx pgx.Tx) {
	if h.afterSourcesLocked != nil {
		h.afterSourcesLocked(tx)
	}
}
