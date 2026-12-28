package markcheck

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

// sleepers is the record of an owner with many agents, and the owner's keys. Once each agent sleeps, every read of
// the record and every look takes delay, and the next pass is timed.
type sleepers struct {
	*markstore.Owner
	delay time.Duration

	mu                sync.Mutex
	rows              map[string]sleeper
	asleep, reads     int
	slowSince, passed time.Time
	failures          []error
}

type sleeper struct {
	agent   marks.Agent
	version int
	at      time.Time
}

type sleeperRow struct {
	*sleepers
	session string
	sleeper
}

func (s *sleepers) Sessions(context.Context) (sessions []string, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for session := range s.rows {
		sessions = append(sessions, session)
	}
	return sessions, nil
}

func (s *sleepers) Load(ctx context.Context, session string) (markowner.Row, bool, error) {
	s.takesTime(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	row, isKnown := s.rows[session]
	return sleeperRow{s, session, row}, isKnown, nil
}

func (s *sleepers) Look(ctx context.Context, kind, session string) (markstore.Look, error) {
	s.takesTime(ctx)
	return s.Owner.Look(ctx, kind, session)
}

func (s *sleepers) takesTime(ctx context.Context) {
	s.mu.Lock()
	isSlow := !s.slowSince.IsZero()
	if isSlow {
		s.reads++
	}
	s.mu.Unlock()
	if isSlow {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
		}
	}
}

func (r sleeperRow) Agent() marks.Agent      { return r.agent }
func (r sleeperRow) Label() (string, string) { return "host", r.session }

func (r sleeperRow) Save(_ context.Context, agent marks.Agent, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.rows[r.session]
	if now.version != r.version {
		return markowner.ErrChanged
	}
	if agent.State == marks.AgentSuspended && now.agent.State != agent.State {
		r.asleep++
	} else if now.agent.State == marks.AgentSuspended && agent.State != now.agent.State {
		r.asleep--
	}
	r.rows[r.session] = sleeper{agent, now.version + 1, time.Now()}
	return nil
}

func (s *sleepers) hasPassed(err error) {
	s.fails(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slowSince.IsZero() && s.asleep == len(s.rows) {
		s.slowSince = time.Now()
	} else if !s.slowSince.IsZero() && s.passed.IsZero() {
		s.passed = time.Now()
	}
}

func (s *sleepers) fails(err error) {
	if err != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.failures = append(s.failures, err)
	}
}

func (s *sleepers) see(session string) sleeper {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[session]
}

// timed returns how long the pass took that began when each agent slept, or 0 while it runs, and how many looks and
// reads were begun in it so far.
func (s *sleepers) timed() (took time.Duration, reads int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.passed.IsZero() {
		took = s.passed.Sub(s.slowSince)
	}
	return took, s.reads
}
