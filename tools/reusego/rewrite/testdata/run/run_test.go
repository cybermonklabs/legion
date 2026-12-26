package run

import "testing"

func TestValue(t *testing.T) {
	if got := New(2).Value(); got != 2 {
		t.Fatalf("Value = %d, want 2", got)
	}
}

func TestTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		add  int
		want int
	}{
		{name: "one", add: 1, want: 3},
		{name: "two", add: 2, want: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := New(2)
			c.Add(tc.add)
			if got := c.Value(); got != tc.want {
				t.Errorf("Value = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestRefused runs a declaration the rewriter refuses, which therefore marks nothing: the record
// of this test names less than the test ran, and the package's line says so with its count of the
// declarations that carry no mark.
func TestRefused(t *testing.T) {
	if got := Tight(2); got != 2 {
		t.Fatalf("Tight = %d, want 2", got)
	}
}
