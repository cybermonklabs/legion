//go:build leanlink

package linktest

import "testing"

func TestTheLinkedLeanArchiveAnswers(t *testing.T) {
	for n, want := range map[uint32]uint32{0: 41, 1: 42, 100: 141} {
		if got := Answer(n); got != want {
			t.Errorf("Answer(%d) = %d, want %d", n, got, want)
		}
	}
}
