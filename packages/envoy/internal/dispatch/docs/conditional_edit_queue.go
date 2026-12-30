package docs

import (
	"context"
	"sync"
)

const maxQueuedConditionalEdits = 32

type conditionalEditGate struct {
	turn   chan struct{}
	mu     sync.Mutex
	queued int
}

func (s *Service) AcquireConditionalEdit(ctx context.Context, artifactID string) (func(), error) {
	gate, err := s.joinConditionalGate(artifactID)
	if s.afterConditionalEditAdmission != nil {
		s.afterConditionalEditAdmission(artifactID)
	}
	if err != nil {
		return nil, err
	}
	select {
	case <-gate.turn:
		return func() {
			s.leaveConditionalGate(artifactID, gate)
			gate.turn <- struct{}{}
		}, nil
	case <-ctx.Done():
		s.leaveConditionalGate(artifactID, gate)
		return nil, ctx.Err()
	}
}

func (s *Service) joinConditionalGate(artifactID string) (*conditionalEditGate, error) {
	for {
		created := &conditionalEditGate{turn: make(chan struct{}, 1)}
		created.turn <- struct{}{}
		value, _ := s.conditionalGates.LoadOrStore(artifactID, created)
		gate := value.(*conditionalEditGate)
		if joined, err := s.joinCurrentGate(artifactID, gate); joined || err != nil {
			return gate, err
		}
	}
}

func (s *Service) joinCurrentGate(artifactID string, gate *conditionalEditGate) (joined bool, err error) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if current, present := s.conditionalGates.Load(artifactID); !present || current != gate {
		return false, nil
	}
	if gate.queued >= maxQueuedConditionalEdits {
		return false, ErrPreconditionBusy
	}
	gate.queued++
	return true, nil
}

func (s *Service) leaveConditionalGate(artifactID string, gate *conditionalEditGate) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	gate.queued--
	if gate.queued == 0 {
		s.conditionalGates.CompareAndDelete(artifactID, gate)
	}
}
