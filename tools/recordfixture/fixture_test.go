package recordfixture

import (
	"sync"
	"testing"
)

func TestReached(t *testing.T) {
	if Reached() != 1 {
		t.Fatalf("Reached() = %d, want 1", Reached())
	}
	if Shared() != 3 {
		t.Fatalf("Shared() = %d, want 3", Shared())
	}
}

func TestEmbedded(t *testing.T) {
	if got := Embedded(); got != "embedded\n" {
		t.Fatalf("Embedded() = %q, want the text of embedded.txt", got)
	}
}

func TestAlsoReached(t *testing.T) {
	t.Parallel()
	if AlsoReached() != 2 {
		t.Fatalf("AlsoReached() = %d, want 2", AlsoReached())
	}
}

func TestWorkerGoroutine(t *testing.T) {
	var counter Counter
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		InWorker(&counter)
	}()
	wg.Wait()
	if counter.Count() != 1 {
		t.Fatalf("Count() = %d, want 1", counter.Count())
	}
}

func TestSubtests(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"one", 1},
		{"two", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Reached()
			if tc.want == 2 {
				got = AlsoReached()
			}
			if got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}
