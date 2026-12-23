package githubtest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func RequestDeadlineAtTheGiveUp(t testing.TB) clock.Deadline {
	return clock.DeadlineAt(testwait.GiveUpAt(t))
}
