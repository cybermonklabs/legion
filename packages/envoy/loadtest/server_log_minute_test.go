package main

import (
	"fmt"
	"testing"
	"time"
)

// TestServerLogLosesNothingInAMinuteOfTheRunsLines: a minute at the run's rate, one at three times it, and that
// one beside a server that takes every CPU.
func TestServerLogLosesNothingInAMinuteOfTheRunsLines(t *testing.T) {
	for _, rate := range []serverLogRate{
		{LinesPerSecond: 3340, For: time.Minute},
		{LinesPerSecond: 10020, For: time.Minute},
		{LinesPerSecond: 10020, For: time.Minute, Busy: true},
	} {
		t.Run(fmt.Sprintf("%d_%t", rate.LinesPerSecond, rate.Busy), func(t *testing.T) { runServerLogRate(t, rate) })
	}
}
