//go:build testhooks && linux

package serverentry_test

import (
	"errors"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/serverentry"
)

func TestParsingEndMarker(t *testing.T) {
	got := runEntry(t, fixture(), "--port", "1")
	calls, err := serverentry.MarkerResult()
	if got.starts != 1 || calls != 1 || !errors.Is(err, syscall.EBADF) {
		t.Fatalf("start: %d starts, %d marker calls, marker error %v; want one start and one marker call that failed with EBADF", got.starts, calls, err)
	}
	serverentry.EndParsing()
	if calls, _ := serverentry.MarkerResult(); calls != 1 {
		t.Fatalf("a second EndParsing made marker call %d; want only the first", calls)
	}
	for _, args := range [][]string{{"--help"}, {"--version"}, {"serve"}, {"--nonsense"}} {
		runEntry(t, fixture(), args...)
		if calls, err := serverentry.MarkerResult(); calls != 0 || err != nil {
			t.Fatalf("%q: %d marker calls, marker error %v; want no marker call", args, calls, err)
		}
	}
}
