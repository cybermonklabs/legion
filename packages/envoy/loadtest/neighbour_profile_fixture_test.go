package main

import (
	"math"
	"testing"
)

func profileWriteOp(t *testing.T, d neighbourDatabase, op string) neighbourWriteOp {
	t.Helper()
	if d.Writes != nil {
		for _, o := range d.Writes.Operations {
			if o.Operation == op {
				return o
			}
		}
	}
	t.Fatalf("%s holds no %s writes: %+v", d.Name, op, d.Writes)
	return neighbourWriteOp{}
}

func nearRel(a, b float64) bool { return math.Abs(a-b) <= 1e-6*max(1, math.Abs(b)) }

func nearNeighbourMinutes(got, want neighbourMinutes) bool {
	for m := range got {
		if !nearRel(got[m], want[m]) {
			return false
		}
	}
	return true
}

func everyNeighbourMinute(v float64) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = v
	}
	return out
}
