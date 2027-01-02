//go:build testhooks

package architecture

import "github.com/jackc/pgx/v5"

// AfterFlightTakenForTest has the importer call taken each time a sync holds a run, its own or one
// that another caller started, and waits for its answer.
func (i *Importer) AfterFlightTakenForTest(taken func()) { i.afterFlightTaken = taken }

// AfterCalledAtForTest has the importer call stamped once a sync has the time of its call and
// before it looks for a run to join.
func (i *Importer) AfterCalledAtForTest(stamped func()) { i.afterCalledAt = stamped }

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
