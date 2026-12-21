package docs

import "github.com/sjawhar/envoy/internal/dispatch/creationhold"

// RebuildDocument reads the hold only after it raised the floor.
func (s *Service) RebuildDocument() error {
	if err := s.persistence.RaiseReadFloorTx(); err != nil {
		return err
	}
	return creationhold.Read()
}

// plantedRaise is the plant: it reads the hold and raises the floor, and no entry names it.
func (s *Service) plantedRaise() error {
	if err := creationhold.Read(); err != nil {
		return err
	}
	return s.persistence.RaiseReadFloorTx()
}
