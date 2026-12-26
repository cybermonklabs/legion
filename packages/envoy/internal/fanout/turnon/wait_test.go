package turnon

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/service"
)

// objectSeries is three fan-out targets' envoy_fanout_marks_on_object, the third reading 0 until
// the poll ready, from which it reads 1; ready 0 keeps it at 0.
type objectSeries struct {
	mu    sync.Mutex
	polls int
	ready int
}

func (s *objectSeries) Select(_ context.Context, sel Selector) ([]Sample, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	targets := fanoutTargets()
	switch {
	case sel.String() == Selector{Name: "up", Labels: map[string]string{jobLabel: fanoutJob}}.String():
		s.polls++
		return up(fanoutJob, targets...), nil
	case sel.String() == Selector{Name: service.MarksOnObjectSeries, Labels: map[string]string{jobLabel: fanoutJob}}.String():
		third := 0.0
		if s.ready > 0 && s.polls >= s.ready {
			third = 1
		}
		return []Sample{target(fanoutJob, targets[0], 1), target(fanoutJob, targets[1], 1), target(fanoutJob, targets[2], third)}, nil
	}
	return nil, nil
}

func (s *objectSeries) Query(context.Context, string) ([]Sample, error) { return nil, nil }

func (s *objectSeries) pollCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.polls
}

// wait-object returns only once every fan-out target reads its marks-on series as 1, and at its
// deadline fails naming the target that does not.
func TestWaitObjectWaitsForEveryReplica(t *testing.T) {
	t.Parallel()
	t.Run("the third target reads 1 at the third poll", func(t *testing.T) {
		t.Parallel()
		series := &objectSeries{ready: 3}
		if err := WaitObject(t.Context(), series, testRelease, time.Now().Add(20*time.Second)); err != nil {
			t.Fatalf("WaitObject: %v", err)
		}
		if polls := series.pollCount(); polls < 3 {
			t.Errorf("WaitObject returned after %d polls, while the third target read 0 before the third", polls)
		}
	})
	t.Run("the third target stays at 0", func(t *testing.T) {
		t.Parallel()
		series := &objectSeries{}
		start := time.Now()
		err := WaitObject(t.Context(), series, testRelease, start.Add(2500*time.Millisecond))
		if err == nil {
			t.Fatalf("WaitObject returned with the third target at 0")
		}
		if !strings.Contains(err.Error(), fanoutTargets()[2]) || strings.Contains(err.Error(), fanoutTargets()[0]) {
			t.Errorf("WaitObject's error %q does not name the third target alone", err)
		}
		if elapsed := time.Since(start); elapsed < 2*time.Second {
			t.Errorf("WaitObject failed after %s, before its deadline", elapsed)
		}
	})
}
