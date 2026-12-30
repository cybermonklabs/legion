package run_test

import (
	"testing"

	"example.com/legion/run"
)

func TestMapped(t *testing.T) {
	each(t, "one")
}

func each(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			if got := run.Map([]int{1}, func(n int) int { return n + 1 }); got[0] != 2 {
				t.Fatalf("Map = %v, want [2]", got)
			}
		})
	}
}

func TestOrder(t *testing.T) {
	if got := run.Order(); len(got) != 1 || got[0] != "init" {
		t.Fatalf("Order = %v, want [init]", got)
	}
	if got := run.Started(); got != 1 {
		t.Fatalf("Started = %d, want 1", got)
	}
}
