package githubtest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func RequestDeadlineAtTheGiveUp(t testing.TB) clock.Deadline {
	return clock.DeadlineAt(testwait.GiveUpAt(t))
}
