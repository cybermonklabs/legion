package id_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
)

func TestNewIsThirtyTwoLowercaseHexCharacters(t *testing.T) {
	t.Parallel()
	got := id.New()
	if len(got) != 32 {
		t.Fatalf("id.New() = %q, %d characters; want 32", got, len(got))
	}
	for i, c := range []byte(got) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Fatalf("id.New() = %q: byte %d is %q, outside 0-9a-f", got, i, c)
		}
	}
}

func TestTwoCallsOfNewDiffer(t *testing.T) {
	t.Parallel()
	if first, second := id.New(), id.New(); first == second {
		t.Fatalf("two calls of id.New() both returned %q", first)
	}
}
