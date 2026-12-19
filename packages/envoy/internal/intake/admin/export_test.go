package admin

import (
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// These hooks change only a test binary's handler, before it starts serving.
func SetClockForTest(s *Server, clk clock.Clock) { s.clock = clk }

func SetRecordWriteTimeoutForTest(s *Server, timeout time.Duration) {
	s.recordWriteTimeout = timeout
}
