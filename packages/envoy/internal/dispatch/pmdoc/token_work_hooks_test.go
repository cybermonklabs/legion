//go:build testhooks

package pmdoc

import (
	"strings"
	"testing"
)

//nolint:paralleltest // it counts the nodes that the whole process compares (CountTreeWorkForTest).
func TestComparingTwoTokensReadsEachBlockOnce(t *testing.T) {
	quoted := strings.Repeat("> ", 30)
	left, right := parseFixture(t, quoted+"Alpha.\n"), parseFixture(t, quoted+"Bravo.\n")
	nodes := 0
	Walk(left, func(*Node) bool {
		nodes++
		return true
	})
	read := 0
	stop := CountTreeWorkForTest(func(count int) { read += count })
	same, err := SameToken(left, right)
	stop()

	if err != nil || same {
		t.Fatalf("SameToken = %t, %v, want false", same, err)
	}
	if read != nodes {
		t.Errorf("the comparison of two documents of %d nodes reads %d, want each once", nodes, read)
	}
}
