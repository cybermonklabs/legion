package main

import (
	"testing"
	"time"
)

const serverLogLongRate = 45 * time.Second

func TestServerLogLosesNothingFor45SecondsAtTheRunsRate(t *testing.T) {
	runServerLogRate(t, serverLogRate{LinesPerSecond: 3340, For: serverLogLongRate})
}

func TestServerLogLosesNothingFor45SecondsAtThreeTimesTheRunsRate(t *testing.T) {
	runServerLogRate(t, serverLogRate{LinesPerSecond: 10020, For: serverLogLongRate})
}

func TestServerLogLosesNothingFor45SecondsBesideAServerThatTakesEveryCPU(t *testing.T) {
	runServerLogRate(t, serverLogRate{LinesPerSecond: 10020, For: serverLogLongRate, Busy: true})
}
