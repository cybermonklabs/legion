//go:build natslive

package scan

import (
	"maps"
	"testing"
)

// A timed window reads the largest count set within it, and the next window begins at the count
// the window ended with: a count raised and lowered within one window reads its peak; a window
// whose every count is below the one it began at reads the one it began at; a window in which no
// count is set reads the count held through it.
func TestAWindowReadsItsLargestCountAndTheNextBeginsAtTheCountItEndedWith(t *testing.T) {
	var w WindowMax
	for _, window := range []struct {
		name string
		set  []int
		want int
	}{
		{"a window before any count", nil, 0},
		{"a count raised and lowered within the window", []int{3, 7, 2}, 7},
		{"a window whose counts are all below the one it began at", []int{1}, 2},
		{"a window in which no count is set", nil, 1},
		{"a window raised above the one it began at", []int{4}, 4},
	} {
		for _, n := range window.set {
			w.Set(n)
		}
		if got := w.Take(); got != window.want {
			t.Fatalf("%s: the window read %d, want %d", window.name, got, window.want)
		}
	}
}

// The scan arm's window read takes the window of each partition it runs, under the partition, and
// begins each one's next window at its count then.
func TestTheScanArmsWindowReadTakesTheWindowOfEachPartitionItRuns(t *testing.T) {
	two, five := &Partition{partition: 2}, &Partition{partition: 5}
	a := &Arm{owned: map[uint32]*Partition{2: two, 5: five}}
	two.aboveCheckpoint.Set(6)
	two.aboveCheckpoint.Set(1)
	five.aboveCheckpoint.Set(3)
	if got, want := a.TakeWindowMaxAboveCheckpoint(), map[uint32]int{2: 6, 5: 3}; !maps.Equal(got, want) {
		t.Fatalf("the first window read %v, want %v", got, want)
	}
	if got, want := a.TakeWindowMaxAboveCheckpoint(), map[uint32]int{2: 1, 5: 3}; !maps.Equal(got, want) {
		t.Fatalf("the next window, in which no count was set, read %v, want %v", got, want)
	}
	if got := (&Arm{owned: map[uint32]*Partition{}}).TakeWindowMaxAboveCheckpoint(); len(got) != 0 {
		t.Fatalf("the window of an arm that runs no partition read %v, want none", got)
	}
}
