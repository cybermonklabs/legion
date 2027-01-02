package model

import (
	"strings"
	"testing"
)

//nolint:paralleltest // testing.AllocsPerRun refuses a parallel test.
func TestHandoffWaitsForWorkStaysBounded(t *testing.T) {
	for _, shape := range []struct{ name, before, each, after string }{
		{"numbers in the list", `{"waits_for":[`, `1.5,`, `1.5]}`},
		{"numbers in a list within it", `{"waits_for":["VLX-1",[`, `1.5,`, `1.5]]}`},
		{"numbers under a name", `{"waits_for":[{"name":[`, `1.5,`, `1.5]}]}`},
		{"numbers under other names", `{`, `"other":1.5,`, `"waits_for":[1.5]}`},
	} {
		t.Run(shape.name, func(t *testing.T) {
			allocations := func(numbers int) float64 {
				body := shape.before + strings.Repeat(shape.each, numbers) + shape.after
				return testing.AllocsPerRun(20, func() {
					if waits := HandoffWaitsFor(body); waits != nil {
						t.Fatalf("a list that holds numbers waits for %v", waits)
					}
				})
			}
			few, many := allocations(10), allocations(10_000)
			if many > few+100 {
				t.Fatalf("10,000 numbers take %.0f allocations and 10 take %.0f, want the same work", many, few)
			}
		})
	}
}
