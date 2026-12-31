package full

import (
	"fmt"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(m.Run()) }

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

func TestUnnamed(*testing.T) {}

func TestBlank(_ *testing.T) {}

func BenchmarkValue(b *testing.B) {
	for b.Loop() {
		b.Run("value", func(b *testing.B) { New(2).Value() })
	}
}

func FuzzAdd(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) {
		c := New(0)
		c.Add(n)
		if c.Value() != n {
			t.Fatalf("Add(%d) = %d", n, c.Value())
		}
	})
}

func ExampleNew() {
	fmt.Println(New(3).Value())
	// Output: 3
}
