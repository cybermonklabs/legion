//go:build linux

package testnats

import (
	"strconv"
	"strings"
	"testing"
)

// A memory root with fewer free bytes than its stores need is refused, naming the root, its free
// bytes and the need; one with the room is taken, and answers the free bytes it read.
func TestAMemoryRootWithLessRoomThanItsStoresNeedIsRefused(t *testing.T) {
	t.Parallel()
	requireMemoryFilesystem(t, memoryRoot)
	free, err := memoryRoom(memoryRoot, 1)
	if err != nil {
		t.Fatalf("a need of 1 byte at %s was refused: %v", memoryRoot, err)
	}
	if free == 0 {
		t.Fatalf("%s answered 0 bytes free, yet met a need of 1", memoryRoot)
	}
	need := free + 1<<40
	_, err = memoryRoom(memoryRoot, need)
	if err == nil {
		t.Fatalf("a need of %d bytes at %s, which had %d free, was met", need, memoryRoot, free)
	}
	for _, want := range []string{memoryRoot, " bytes free", strconv.FormatUint(need, 10)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %q", err, want)
		}
	}
}
