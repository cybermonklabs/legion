//go:build linux

package testnats

import (
	"math"
	"strings"
	"testing"
)

// A filesystem with less room free than a start asks for is refused naming the bytes free, so a
// full /dev/shm fails a memory store's start by name (requireMemoryFilesystem) rather than leaving
// JetStream's store writes to fail and the start to wait out the test's give-up; one with the room
// is taken.
func TestAFilesystemWithTooLittleRoomFreeIsRefusedNamingItsFreeBytes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	err := memoryRoom(dir, math.MaxUint64)
	if err == nil || !strings.HasPrefix(err.Error(), "has ") || !strings.HasSuffix(err.Error(), " bytes free") {
		t.Fatalf("memoryRoom(%s, the most bytes a filesystem can hold) = %v, want a refusal naming the bytes free", dir, err)
	}
	if err := memoryRoom(dir, 0); err != nil {
		t.Fatalf("memoryRoom(%s, 0) = %v, want nil", dir, err)
	}
}
