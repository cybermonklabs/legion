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
