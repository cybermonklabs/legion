// Package docs stands in for the document service: it takes the copy lock through the registry's
// take, and holds each function of docs that copylockorder.LockTakers and
// copylockorder.OwnTransactionFunctions name, each taking what the census says, and the plant.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

// exec stands in for a statement's run: what a function takes is read from the SQL its body holds.
func exec(statement string) error { return nil }

func lockProjectCopies() error { return advisorystore.LockProjectCopies("project").Exec() }

func markSettlementPending() error {
	return exec("insert into doc_settlements_pending (artifact_id) values ($1)")
}

func clearSettlementPending() error {
	return exec("delete from doc_settlements_pending where artifact_id = $1")
}

func appendEvent() error { return exec("insert into events (kind) values ($1)") }

// Service is the document service.
type Service struct{}

func (s *Service) SettleCopiesOf() error { return lockProjectCopies() }

func (s *Service) reconcileAskBlocks() error { return lockProjectCopies() }

func (s *Service) RestoreDecidedWordings() error {
	if err := lockProjectCopies(); err != nil {
		return err
	}
	return markSettlementPending()
}

func (s *Service) settleRoomWithin() error {
	if err := s.reconcileAskBlocks(); err != nil {
		return err
	}
	if err := markSettlementPending(); err != nil {
		return err
	}
	return appendEvent()
}

// settleOwedNow runs in a transaction of its own and commits it.
func (s *Service) settleOwedNow() error {
	if err := markSettlementPending(); err != nil {
		return err
	}
	return appendEvent()
}

// SettleOwed settles what is owed, then takes the copy lock: what settleOwedNow took is committed.
func (s *Service) SettleOwed() error {
	if err := s.settleOwedNow(); err != nil { // allowed: a function of OwnTransactionFunctions commits what it takes
		return err
	}
	return lockProjectCopies()
}

// PgVersioned appends a document's versions.
type PgVersioned struct{}

func (p *PgVersioned) appendUpdateTxClass() error { return markSettlementPending() }

// Ledger commits a write's settlements.
type Ledger struct{}

func (l *Ledger) Commit() error { return clearSettlementPending() }

// copiedAskSources is the plant: a pending row cleared before the
// copy lock, which each root that holds this package reports.
func copiedAskSources() error {
	if err := clearSettlementPending(); err != nil {
		return err
	}
	return lockProjectCopies()
}

// TakeCopyLock, MarkPending and AppendEvent take one lock each, for the callers of other packages.
func TakeCopyLock() error { return lockProjectCopies() }

func MarkPending() error { return markSettlementPending() }

func AppendEvent() error { return appendEvent() }

// Pender takes a pending row through an interface its callers declare.
type Pender struct{}

func (Pender) Pend() error { return markSettlementPending() }

// restoreDecidedWording restores one ask's wording in a transaction of its own.
func (s *Service) restoreDecidedWording() error {
	if err := lockProjectCopies(); err != nil {
		return err
	}
	return markSettlementPending()
}

type settlement struct{}

func (st *settlement) run() error {
	if err := lockProjectCopies(); err != nil {
		return err
	}
	return markSettlementPending()
}
