package docs

import (
	"context"
	"sync"
)

const maxQueuedConditionalEdits = 32

type editGate struct {
	turn   chan struct{}
	mu     sync.Mutex
	users  int
	queued int
}

func (g *editGate) admit() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.queued >= maxQueuedConditionalEdits {
		return false
	}
	g.queued++
	return true
}

func (s *Service) acquireEditTurn(ctx context.Context, artifactID string, conditional bool) (func(), error) {
	gate := s.joinEditGate(artifactID)
	if conditional {
		admitted := gate.admit()
		if s.afterConditionalEditAdmission != nil {
			s.afterConditionalEditAdmission(artifactID)
		}
		if !admitted {
			s.leaveEditGate(artifactID, gate, false)
			return nil, ErrPreconditionBusy
		}
	}
	select {
	case <-gate.turn:
		return sync.OnceFunc(func() {
			s.leaveEditGate(artifactID, gate, conditional)
			gate.turn <- struct{}{}
		}), nil
	case <-ctx.Done():
		s.leaveEditGate(artifactID, gate, conditional)
		return nil, ctx.Err()
	}
}

func (s *Service) joinEditGate(artifactID string) *editGate {
	for {
		created := &editGate{turn: make(chan struct{}, 1)}
		created.turn <- struct{}{}
		value, _ := s.editGates.LoadOrStore(artifactID, created)
		gate := value.(*editGate)
		gate.mu.Lock()
		if current, present := s.editGates.Load(artifactID); present && current == gate {
			gate.users++
			gate.mu.Unlock()
			return gate
		}
		gate.mu.Unlock()
	}
}

func (s *Service) leaveEditGate(artifactID string, gate *editGate, admitted bool) {
	gate.mu.Lock()
	defer gate.mu.Unlock()
	if admitted {
		gate.queued--
	}
	gate.users--
	if gate.users == 0 {
		s.editGates.CompareAndDelete(artifactID, gate)
	}
}
