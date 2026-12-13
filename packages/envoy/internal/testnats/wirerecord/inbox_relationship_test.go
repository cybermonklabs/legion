//go:build unix

package wirerecord_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

func TestCompareStorePreservesSharedInboxTokens(t *testing.T) {
	t.Parallel()
	store := func(first, second string) wirerecord.StoreSnapshot {
		snapshot := syntheticStore(syntheticConsumer("first", time.Unix(10, 0), 1, first, 1, 1))
		snapshot.Streams[0].Consumers = append(snapshot.Streams[0].Consumers, syntheticConsumer("second", time.Unix(11, 0), 1, second, 1, 1))
		return snapshot
	}
	before := store("_INBOX.Shared.One", "_INBOX.Shared.Two")
	if differences := wirerecord.CompareStore(before, before, store("_INBOX.Renamed.First", "_INBOX.Renamed.Second"), wirerecord.StoreStarts{Head: captureWithInboxes("_INBOX.Renamed.First", "_INBOX.Renamed.Second")}); len(differences) != 0 {
		t.Fatalf("a consistent inbox renaming differs: %v", differences)
	}
	if differences := wirerecord.CompareStore(before, before, store("_INBOX.First.One", "_INBOX.Second.Two"), wirerecord.StoreStarts{Head: captureWithInboxes("_INBOX.First.One", "_INBOX.Second.Two")}); len(differences) == 0 {
		t.Fatal("one shared inbox token replaced by two compared equal")
	}
}
