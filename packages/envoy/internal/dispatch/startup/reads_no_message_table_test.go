package startup

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestReleaseOneAnnouncesItReadsNoMessageTable: the announcement a build of release 1 inserts
// records that it reads no message table, which the release that drops those tables reads before
// it drops them. Leaving the record out of the insert leaves the column null, and the row fails.
func TestReleaseOneAnnouncesItReadsNoMessageTable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	announcer := New(serving(database.Pool, &recordingPublisher{}, c1))
	register(t, database, c1)
	announcer.pass(context.Background())
	var announced int
	var readsNoMessageTable *bool
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) over (), reads_no_message_table from server_build_announcements where commit = $1`, c1,
	).Scan(&announced, &readsNoMessageTable); err != nil {
		t.Fatalf("read the announcement of %s: %v", c1, err)
	}
	if announced != 1 || readsNoMessageTable == nil || !*readsNoMessageTable {
		t.Fatalf("the announcement of %s records reads_no_message_table %v (%d rows), want true", c1, readsNoMessageTable, announced)
	}
}
