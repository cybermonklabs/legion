package docs

import "github.com/sjawhar/envoy/internal/dispatch/creationhold"

// applyLiveOperation reads the creation hold, then records the write, whose record raises the
// floor: the declaration recordLiveOperation's entry names as its hold read.
func (s *Service) applyLiveOperation() error {
	if err := creationhold.Read(); err != nil {
		return err
	}
	return s.recordLiveOperation()
}

// recordLiveOperation raises the floor after applyLiveOperation's read of the hold.
func (s *Service) recordLiveOperation() error {
	return s.persistence.RaiseReadFloorTx()
}

// SeedText raises the floor with no read of the hold, which its entry names it as making.
func (s *Service) SeedText() error {
	if err := s.persistence.AppendUpdateTx(); err != nil {
		return err
	}
	return s.persistence.RaiseReadFloorTx()
}
