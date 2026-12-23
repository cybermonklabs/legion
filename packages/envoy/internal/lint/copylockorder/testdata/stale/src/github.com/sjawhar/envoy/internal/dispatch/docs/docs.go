// Package docs holds stale census entries: lockProjectCopies renamed (the control's plant),
// settleOwedNow and settlement.try gone, settleRoomWithin appending no event, Ledger.Commit idle.
package docs

const projectCopiesLock = `select pg_advisory_xact_lock($1, hashtext($2))`

func exec(statement string) error { return nil }

func lockCopies() error { return exec(projectCopiesLock) }

func markSettlementPending() error {
	return exec("insert into doc_settlements_pending (artifact_id) values ($1)")
}

type Service struct{}

func (s *Service) SettleCopiesOf() error { return lockCopies() }

func (s *Service) reconcileAskBlocks() error { return lockCopies() }

func (s *Service) RestoreDecidedWordings() error {
	if err := lockCopies(); err != nil {
		return err
	}
	return markSettlementPending()
}

func (s *Service) settleRoomWithin() error {
	if err := s.reconcileAskBlocks(); err != nil {
		return err
	}
	return markSettlementPending()
}

type PgVersioned struct{}

func (p *PgVersioned) appendUpdateTxClass() error { return markSettlementPending() }

type Ledger struct{}

func (l *Ledger) Commit() error { return nil }

func Settle() error { return (&Service{}).settleRoomWithin() }

// restoreDecidedWording restores one ask's wording in a transaction of its own.
func (s *Service) restoreDecidedWording() error {
	if err := lockCopies(); err != nil {
		return err
	}
	return markSettlementPending()
}
