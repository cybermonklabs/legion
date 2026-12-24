package testpg

import (
	"strings"
	"testing"
)

func TestImageForTakesOnlyTheLoadedFixture(t *testing.T) {
	const want = "legion-built/bazel/images/postgres:postgres"
	for _, input := range []string{"", want} {
		if got, err := ImageFor(input); err != nil || got != want {
			t.Errorf("ImageFor(%q) = %q, %v; want %s", input, got, err, want)
		}
	}
	if _, err := ImageFor("other/postgres:postgres"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("ImageFor of another image answered %v; want a refusal naming %s", err, want)
	}
}
