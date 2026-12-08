package logtest_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
)

func TestResetDropsThePartialLineAndKeepsCompleteStreamHistory(t *testing.T) {
	t.Parallel()
	var log logtest.Buffer
	if _, err := log.Write([]byte("before reset\nunfinished before reset")); err != nil {
		t.Fatal(err)
	}
	stream := log.Stream()
	log.Reset()
	if got := log.String(); got != "" {
		t.Fatalf("String after Reset is %q, want empty", got)
	}
	if got := log.Len(); got != 0 {
		t.Fatalf("Len after Reset is %d, want zero", got)
	}
	if _, err := log.Write([]byte("after reset\n")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"before reset", "after reset"} {
		got := testwait.Next(t, "the next complete line across Reset", stream, func(string) bool { return true })
		if got != want {
			t.Fatalf("the stream's next line is %q, want %q", got, want)
		}
	}
	if got, want := log.String(), "after reset\n"; got != want {
		t.Fatalf("String after the next write is %q, want %q", got, want)
	}
}
