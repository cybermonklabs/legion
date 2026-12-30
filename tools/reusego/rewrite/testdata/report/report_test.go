package report

import (
	"fmt"
	"runtime"
	"testing"
)

func check(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("got %d, want %d", got, want)
	}
	t.Log("checked")
}

func each(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			t.Helper()
			check(t, One(), 2)
		})
	}
}

func named(t *testing.T) {
	t.Helper()
	t.Log("logged by a named function that is a helper")
}

func TestPasses(t *testing.T) { check(t, One(), 1) }

func TestFails(t *testing.T) {
	t.Helper()
	t.Log("logged by a test that is a helper")
	t.Error("fails")
	check(t, One(), 2)
}

func TestFailsInACleanup(t *testing.T) {
	t.Cleanup(func() {
		t.Helper()
		check(t, One(), 2)
	})
}

func TestSkips(t *testing.T) { t.Skip("skips") }

func TestSubtests(t *testing.T) {
	t.Run("logs", func(t *testing.T) { t.Log("logged by a subtest") })
	t.Run("logs as a helper", func(t *testing.T) {
		t.Helper()
		t.Log("logged by a subtest that is a helper")
	})
	t.Run("named", named)
	t.Run("fails through a helper", func(t *testing.T) { check(t, One(), 2) })
	t.Run("fails as a helper", func(t *testing.T) {
		t.Helper()
		check(t, One(), 2)
	})
	t.Run("holds", func(t *testing.T) {
		t.Helper()
		t.Run("a failure", func(t *testing.T) {
			t.Helper()
			check(t, One(), 2)
		})
		t.Run("a skip", func(t *testing.T) {
			t.Helper()
			t.Skip("skips")
		})
	})
	t.Run("is parallel", func(t *testing.T) {
		t.Parallel()
		t.Helper()
		check(t, One(), 2)
	})
	t.Run("stops", func(t *testing.T) {
		t.Helper()
		t.Fatal("stops")
	})
	if t.Run("is asked for", func(t *testing.T) { t.Fail() }) {
		t.Error("a subtest that failed passed")
	}
}

func TestEach(t *testing.T) {
	each(t, "one", "two")
}

func TestNamesItsOwnLine(t *testing.T) {
	t.Run("in a subtest", func(t *testing.T) {
		_, _, line, _ := runtime.Caller(0)
		t.Logf("line %d", line)
	})
}

func FuzzSeeds(f *testing.F) {
	f.Add(1)
	f.Add(2)
	f.Fuzz(func(t *testing.T, n int) {
		t.Helper()
		check(t, n, 1)
	})
}

func ExampleOne() {
	fmt.Println(One())
	// Output: 1
}

func Example_wrong() {
	fmt.Println(One())
	// Output: 2
}
